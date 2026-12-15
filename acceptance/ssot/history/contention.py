"""Linux cross-home Cargo scheduling observed from the kernel and from real workloads."""
from contextlib import ExitStack, contextmanager
import ctypes
import json
import os
from pathlib import Path
import shutil
import subprocess
import time

from harness import Blocked, require, sha256
from qualification import external, fixture, pin, retain, save, stored_at


BARRIER = r'''
use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;
fn point(name: &str) -> PathBuf { Path::new(ROOT_PATH).join(name) }
fn signal(name: &str, data: &str) { fs::write(point(name), data).unwrap(); }
fn wait_for(name: &str) {
    for _ in 0..7200 {
        if point(name).exists() { return; }
        std::thread::sleep(Duration::from_millis(25));
    }
    panic!("timeout at {}",name);
}
'''
HIDDEN = r'''
let child=std::process::Command::new("rustc")
    .args(["--crate-type=rlib","src/extra.rs","-o"]).arg(point("unexpected.rlib"))
    .output().unwrap();
signal("child-code",&child.status.code().unwrap_or(-1).to_string());
signal("child-err",&String::from_utf8_lossy(&child.stderr));
// Deliberately do not propagate the child's exit. The gate must retain the refusal itself.
'''


def cargo_fixture(r, root, role, hidden):
    r.write('Cargo.toml', f'[workspace]\nresolver="2"\n[package]\nname="qa_{role}"\nversion="0.1.0"\nedition="2021"\n[profile.release]\nstrip = "symbols"\n')
    r.write('rust-toolchain.toml', '[toolchain]\nchannel="1.100.1"\ncomponents=["rustfmt","clippy"]\n')
    reads = ['Cargo.toml','Cargo.lock','rust-toolchain.toml','src']
    helpers = BARRIER.replace('ROOT_PATH', json.dumps(str(root), ensure_ascii=False))
    if role == 'held':
        r.write('src/extra.rs', 'pub fn main() {}\n')
        r.write('src/main.rs', 'fn main() {}\n#[cfg(test)]\nmod exercise {\n' + helpers + '''
#[test] fn required() {
    signal("started",&std::process::id().to_string());
    wait_for("building");
''' + (HIDDEN if hidden else '') + '''
    signal("answered","child returned");
    wait_for("release");
    signal("finished","test exits");
}
}
''')
    else:
        r.write('src/main.rs', 'fn main(){println!("built");}\n#[test] fn works(){assert_eq!(1+1,2);}\n')
        # A build script writes only into Cargo's declared output directory.
        trigger = helpers.replace('fs::write(point(name),', 'fs::write(Path::new(&std::env::var("OUT_DIR").unwrap()).join(name),')
        release = 'answered' if role == 'other' else 'release-' + role
        r.write('build.rs', trigger + '''
fn main() {
    println!("cargo:rerun-if-changed=build.rs");
    signal("building",&std::process::id().to_string());
    wait_for("RELEASE");
    signal("build-continues","ok");
}
'''.replace('RELEASE',release))
        reads.append('build.rs')
    for args in (['generate-lockfile','--offline'], ['fmt','--all']):
        result = external(r, args[0], ['cargo', *args], r.repo)
        require(result.returncode == 0, 'Cargo fixture preparation failed: ' + result.stderr)
    flags = ' --workspace --release --locked --offline'
    r.config([dict(id=role,dir='.',reads=reads,kind='cargo',
                   b=['cargo clippy'+flags+' --all-targets -- -D warnings','cargo test'+flags+' --no-run'],
                   build=['cargo build'+flags], tests=['cargo test'+flags+' --no-fail-fast --bins --tests'])],
             [dict(id='lock',dir='.',reads=reads,cmd='cargo metadata --locked --offline --format-version 1')])


def go_fixture(r, root):
    r.write('go.mod','module example.invalid/qa\n\ngo 1.21\n')
    r.env['ACCEPTANCE_QA_WITNESS'] = str(root / 'go-executed')
    r.write('required_test.go', '''package qa
import ("os"; "testing")
func TestRequired(t *testing.T) {
    if err:=os.WriteFile(os.Getenv("ACCEPTANCE_QA_WITNESS"),[]byte("ran"),0600); err!=nil {t.Fatal(err)}
}
''')
    r.config([dict(id='tests',kind='go',dir='.',toolchain=r.run.go_version,reads=['go.mod','required_test.go'],
                   tests=['go test -count=1 .'])])


def ancestors(pid):
    result = []
    while pid > 1 and pid != os.getpid():
        folder = Path('/proc',str(pid))
        parent = int(next(s for s in (folder/'status').read_text().splitlines() if s.startswith('PPid:')).split()[1])
        result.append(dict(pid=pid, exe=os.readlink(folder/'exe'), parent=parent))
        pid = parent
    return result


def locks(path):
    stat = path.stat()
    key = (os.major(stat.st_dev), os.minor(stat.st_dev), stat.st_ino)
    result = []
    for line in Path('/proc/locks').read_text().splitlines():
        parts = line.split()
        if len(parts) < 6 or parts[1:4] != ['FLOCK', 'ADVISORY', 'WRITE']:
            continue
        major, minor, inode = parts[5].split(':')
        if (int(major,16), int(minor,16), int(inode)) == key:
            result.append(line)
    return result


def owner(path):
    rows = locks(path)
    require(len(rows) == 1, 'Expected exactly one kernel owner of the shared compile lock: ' + str(rows))
    return int(rows[0].split()[4])


def read_marker(path, process, timeout=90):
    until = time.monotonic() + timeout
    while time.monotonic() < until and process.poll() is None:
        if path.exists() and path.stat().st_size:
            return path.read_text()
        time.sleep(.025)
    raise AssertionError(f'Missing live workload barrier {path}, exit={process.poll()}')


class Experiment:
    def __init__(self, evidence, H, negative):
        self.evidence, self.H, self.negative = evidence, H, negative
        self.root = evidence.root
        self.roles = {}
        self.processes = {}
        self.lock = None
        self.transcript = self.root / 'timeline.jsonl'

    def record(self, event, **values):
        with self.transcript.open('a') as log:
            print(json.dumps(dict(event=event, monotonic_ns=time.monotonic_ns(), **values)), file=log)
        retain(self.evidence, self.transcript)

    def prepare(self, stack, role):
        run = self.evidence.run
        r = self.H(run, self.evidence.name + '/' + role, admitted=False, cache_root=self.evidence.cache_root)
        stack.callback(r.close)
        stack.callback(self.evidence.current_evidence.extend, r.current_evidence)
        pin(r)
        if role == 'go':
            go_fixture(r, self.root)
        else:
            cargo_fixture(r, self.root, role, self.negative)
        sha = r.commit('isolated ' + role)
        if role != 'go':
            r.pass_reply(r.ci('preflight','--commit',sha,timeout=90))
        paths = r.call('paths','--json').value
        lock = Path(paths['compile_lane_lock'])
        require(lock.is_relative_to(r.cache_root) and (self.lock is None or lock == self.lock),
                'Machines did not share the intended private compile lock')
        self.lock = lock
        require(all(r.home != other.home and r.repo != other.repo for other,_,_ in self.roles.values()),
                'The experiment must use independent repositories and gate homes')
        self.roles[role] = r, sha, Path(paths['build_dir'])
        self.record('prepared', role=role, home=str(r.home), repo=str(r.repo), commit=sha, lock=str(lock))
        for file in r.git('ls-files').splitlines():
            retain(r, r.repo / file)

    def start(self, role):
        r, sha, _ = self.roles[role]
        argv = [str(r.run.gate),'ci',str(r.repo),'--commit',sha,'--to','compile','--json','--timeout','240']
        out, err = r.root/'ci.json', r.root/'ci.stderr'
        with out.open('w') as stdout, err.open('w') as stderr:
            p = subprocess.Popen(argv,cwd=r.repo,env=r.env,stdout=stdout,stderr=stderr)
        self.processes[role] = p
        retain(r, out)
        retain(r, err)
        self.record('submitted', role=role, pid=p.pid, argv=argv)
        return p

    def build_markers(self, role):
        build = self.roles[role][2] / 'release' / 'build'
        return [f for f in (build / ('qa_' + role)).glob('*/out/building') if f.is_file() and f.stat().st_size]

    def building(self, role):
        p = self.processes[role]
        deadline = time.monotonic() + 90
        while time.monotonic() < deadline and p.poll() is None:
            hits = self.build_markers(role)
            if hits:
                marker, = hits
                pid = int(marker.read_text())
                chain = ancestors(pid)
                holder = owner(self.lock)
                self.record('build script active',role=role,ancestry=chain,lock=locks(self.lock),owner=holder)
                require({p.pid,holder}.issubset(v['pid'] for v in chain) and
                        any(Path(v['exe']).name == 'cargo' for v in chain), 'Compiler owner is outside the real Cargo build')
                return pid, holder, marker
            time.sleep(.025)
        raise AssertionError(f'No active Cargo build script in {role}, exit={p.poll()}')

    def finish(self, role, failure=False):
        r, sha, _ = self.roles[role]
        code = self.processes[role].wait(timeout=150)
        data = json.loads((r.root/'ci.json').read_bytes())
        self.record('terminal',role=role,exit=code,commit=data.get('commit'),final=data.get('final'))
        require(data['commit']==sha and (code,data['final']) == ((1,'fail') if failure else (0,'pass')),
                'Unexpected result for ' + role + ': ' + str(data)[-1000:])
        require(not r.git('status','--porcelain'), 'Gate changed the caller checkout')
        for job in data['results']:
            for step in job['steps']:
                if step.get('log'):
                    retain(r, Path(step['log']))
        if role not in ('held','go'):
            binary = Path(data['results'][0]['target']) / ('release/qa_'+role)
            product = external(r,'product',[binary],r.repo)
            require(product.returncode == 0 and product.stdout.strip() == 'built','Independent product did not execute')
            self.record('product executed',role=role,sha256=sha256(binary))
        return data

    @contextmanager
    def active(self, roles):
        with ExitStack() as stack:
            for role in roles:
                self.prepare(stack, role)
            try:
                yield
            finally:
                for name in ('building','answered','release','release-left','release-right'):
                    (self.root/name).touch()
                for p in self.processes.values():
                    if p.poll() is None:
                        try:
                            p.wait(timeout=60)
                        except subprocess.TimeoutExpired:
                            p.terminate()
                            p.wait(timeout=30)

    def contends(self, first_owner):
        # Watch only this fixture's lock. The first job already holds its open file.
        libc = ctypes.CDLL(None,use_errno=True)
        fd = libc.inotify_init1(os.O_NONBLOCK | os.O_CLOEXEC)
        if fd < 0:
            raise Blocked('Linux inotify unavailable for independent contention observation')
        try:
            if libc.inotify_add_watch(fd, os.fsencode(self.lock), 0x20) < 0:  # IN_OPEN
                raise Blocked('Cannot observe the account lock with inotify')
            second = self.start('right')
            opens = 0
            deadline = time.monotonic() + 45
            while time.monotonic() < deadline and opens < 2:
                require(owner(self.lock)==first_owner and second.poll() is None, 'First owner lost or second request died')
                try:
                    opens += len(os.read(fd,8192)) // 16  # watched file has no variable-length name
                except BlockingIOError:
                    time.sleep(.025)
            require(opens >= 2 and not self.build_markers('right'), 'Second gate did not contend before building')
            self.record('second request contending',opens=opens,owner=owner(self.lock),lock=locks(self.lock))
        finally:
            os.close(fd)

    def lease(self):
        with self.active(('left','right','go')):
            self.start('left')
            first, holder, marker = self.building('left')
            if self.negative:
                self.contends(holder)
            self.start('go')
            qa = self.finish('go')
            require([x['status'] for x in qa['go_qa']]==['pass'] and (self.root/'go-executed').read_text()=='ran',
                    'Independent Go preflight and test did not progress')
            retain(self.evidence, self.root/'go-executed')
            require(owner(self.lock)==holder and Path('/proc',str(first),'exe').exists() and
                    not self.build_markers('right'), 'Compile ownership or workload changed before release')
            if self.negative:
                require(self.processes['right'].poll() is None, 'Waiting request exited during unrelated Go QA')
            self.record('Go completed while first held',owner=holder,lock=locks(self.lock))
            self.record('first build release requested', pid=first, owner=holder)
            (self.root/'release-left').touch()
            if not self.negative:
                self.finish('left')
                self.start('right')
            second, successor, _ = self.building('right')
            completed = marker.with_name('build-continues')
            require(first != second and holder != successor and not Path('/proc',str(first),'exe').exists()
                    and completed.read_text() == 'ok' and owner(self.lock) == successor,
                    'Second build overlapped with the first or had no verifiable takeover')
            self.record('second holds lock after first build script exited', previous_pid=first, pid=second,
                        previous_owner=holder, owner=successor, lock=locks(self.lock), marker=completed.read_text())
            (self.root/'release-right').touch()
            if self.negative:
                self.finish('left')
            self.finish('right')
            require(not locks(self.lock), 'Compile lock still held after both requests')
            self.record('compile lock released')

    def held(self):
        with self.active(('held','other')):
            a = self.start('held')
            pid = int(read_marker(self.root/'started', a))
            chain = ancestors(pid)
            require(a.pid in [v['pid'] for v in chain] and not locks(self.lock), 'Test is outside the held job or still owns the lane')
            self.record('prebuilt test active',ancestry=chain)
            self.start('other')
            build, holder, marker = self.building('other')
            (self.root/'building').write_text(str(build))
            read_marker(self.root/'answered', a)
            self.finish('other')
            require(marker.with_name('build-continues').exists() and a.poll() is None and
                    not (self.root/'finished').exists() and Path('/proc',str(pid),'exe').exists(),
                    'Unrelated product did not finish while test was held')
            self.record('independent build finished before test release',owner=holder,held_pid=pid)
            (self.root/'release').touch()
            result = self.finish('held', self.negative)
            steps = result['results'][0]['steps']
            require([s['status'] for s in steps[:-1]] == ['pass']*3 and steps[-1]['name']=='test:1' and
                    (self.root/'finished').exists(), 'Failure did not reach the prebuilt test')
            log = Path(steps[-1]['log']).read_text()
            require('test result: ok. 1 passed' in log, 'Held test did not complete normally')
            r, sha, _ = self.roles['held']
            stored = stored_at(r, sha, 'held')
            if self.negative:
                child = (self.root/'child-code').read_text()
                error = (self.root/'child-err').read_text()
                for name in ('child-code','child-err'):
                    retain(self.evidence,self.root/name)
                require(child == '1' and 'rustc is only allowed inside a gate step' in error and
                        not (self.root/'unexpected.rlib').exists(), 'Unleased direct library compilation escaped refusal')
                require(steps[-1]['status']=='fail' and 'compiler admission refused during this step: rustc:' in log and
                        stored.code != 0 and 'test:1' in stored.value['workspaces']['held']['not_stored'],
                        'Swallowed compiler refusal failed to invalidate required QA or storage')
            else:
                require(steps[-1]['status']=='pass' and stored.code == 0, 'Held clean test must be admitted')
            self.record('stored decision', exit=stored.code, hidden=self.negative)


def observe(run, H):
    for key, method in [('native-lease', 'lease'), ('native-held','held')]:
        for polarity in ('positive','negative'):
            with fixture(run,H,key+'-'+polarity) as r, r.case(key,polarity) as detail:
                if not run.native or not run.go or any(not shutil.which(t) for t in ['cargo','rustc','rustfmt','clippy-driver']):
                    raise Blocked('Select --native and supply actual Cargo, Rust, Clippy and Go')
                if not Path('/proc/locks').is_file():
                    raise Blocked('Linux kernel lock observation unavailable')
                experiment = Experiment(r,H,polarity == 'negative')
                getattr(experiment,method)()
                detail.update(roles=sorted(experiment.roles),shared_lock=str(experiment.lock))
