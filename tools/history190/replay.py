"""Run revision-specific Gate regression probes without changing a release checkout."""
import argparse
import concurrent.futures
import contextlib
import threading
import csv
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
import zipfile

HERE = Path(__file__).resolve().parent
MODULE = Path('qualification-gate/src')
WIN = os.name == 'nt'
BASE = Path(os.environ.get('GATE_REPLAY_PROJECTS', 'D:/Claude' if WIN else '/Volumes/D/claude'))
HOST = 'Dell' if WIN else 'Mac' if sys.platform == 'darwin' else 'Linux'


# Reject failures of unrelated setup steps, hangs and absent subtests.
DIAGNOSTICS = {
    'H102': r'the part after it: \[b:1 pass b:2 not-run build:1 not-run\]',
    'H050a': r'over the 5 s wall-clock cap',
    'H116a': r'the lint of clean files, twice: \[pass pass\]',
    'H118a': r'H118a: held workspace hit its step limit',
    'H121a': r'journey_queue_test[.]go:\d+:\d+: "errors" imported and not used',
    'H136': r'journey_runs_test[.]go:\d+:\d+: j.startReading undefined',
    'H113a': r'journey_checks_test[.]go:\d+:\d+: undefined: sort',
    'H339': r'it compiled while another project held the line|waiting for the machine.s compile lane',
    'H340': r'compiled beside the units that one had left half made',
    'H341': r'the lint error of web is not what stopped|a workspace that reads neither',
    'H342': r'gate \[build\]: exit 2, want 1',
    'H343': r'gate wait: no such run:',
    'H344': r'the cancel said the build was ended, and it was not',
    'H345': r'run [\w-]+: refused .*build',
    'H346': r'gate remote stood behind a build',
}


def git(root, *args):
    return subprocess.check_output(['git', '-C', str(root), *args], text=True).strip()


def export(repo, sha, dest, module_only):
    files = [str(MODULE)] if module_only else []
    data = subprocess.check_output(['git', '-C', str(repo), 'archive', '--format=zip', sha, *files])
    with zipfile.ZipFile(io.BytesIO(data)) as archive:
        archive.extractall(dest)


def probe_file(folder, case, role):
    ext = '.go.txt' if case['mode'] == 'go' else '.journey' if case['mode']=='journey' else '.py'
    for variant in ([role, 'old', ''] if role != 'current' else [role, '']):
        file = folder / (case['id'] + ('.' + variant if variant else '') + ext)
        if file.exists():
            return file
    raise FileNotFoundError(case['id'])


def command(args, folder, timeout, *, home=None):
    # A Python probe may itself start Gate. Give it the same isolation as a
    # native probe. Never redirect the machine's fixed Cargo folder or lane.
    with tempfile.TemporaryDirectory(prefix='rrj-') as tmp:
        env = dict(os.environ, TMP=tmp, TEMP=tmp, TMPDIR=tmp,
                   GATE_HOME=str(home or Path(tmp) / 'home'))
        return invoke(args, folder, timeout, env)


def invoke(args, folder, timeout, env):
    run = subprocess.run(args, cwd=folder, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                         encoding='utf-8', errors='replace', timeout=timeout)
    return run.returncode, run.stdout


# Each Gate request gets its own ten-minute budget, including the build.
TEST_SECONDS = 550
BUILD_SECONDS = 600


def gated_command(args, root, timeout, home):
    if WIN:
        import msvcrt
        while True:
            for i in range(3):
                with open(Path(tempfile.gettempdir()) / f"rustright-replay-{i}.lock", "a+b") as slot:
                    slot.seek(0)
                    try:
                        msvcrt.locking(slot.fileno(), msvcrt.LK_NBLCK, 1)
                    except OSError:
                        continue
                    return command(args, root, timeout, home=home)
            time.sleep(2)
    if sys.platform != "darwin":
        return command(args, root, timeout, home=home)
    # Independent replay processes share the machine's build queue.
    import fcntl
    while True:
        for i in range(3):
            with open(Path(tempfile.gettempdir()) / f"rustright-replay-{i}.lock", "a") as slot:
                try:
                    fcntl.flock(slot, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    continue
                return command(args, root, timeout, home=home)
        time.sleep(2)


def gate(root, probes, full=False):
    # The Windows-only refusal fixture predated execute's callback argument.
    # Apply only dbd0456b's one test-line edit, only for the affected snapshots.
    if WIN and any(key.startswith('H145') or key in ('H143','H144') for key, _ in probes):
        fixture = root / MODULE / 'proc_windows_test.go'
        if fixture.exists():
            body = fixture.read_bytes().replace(b'\r\n', b'\n')
            if (hashlib.sha256(body).hexdigest() == 'ca7767da305111f252301fa1e9a185f407d578bbbfe687ba4b8ff9e277ce4084'
                    and b'func execute(' in (root / MODULE / 'broker.go').read_bytes()
                    and re.search(rb'func execute\([^\n]*func\(\)', (root / MODULE / 'broker.go').read_bytes())):
                fixture.write_bytes(body.replace(b'"to": "b"}, dir)', b'"to": "b"}, dir, func() {})'))
                print('Windows fixture compatibility: dbd0456b', flush=True)
    if 'H136' in dict(probes):
        fixture = root / MODULE / 'e2e/journey_checks_test.go'
        body = fixture.read_bytes().replace(b'\r\n', b'\n')
        if hashlib.sha256(body).hexdigest() == '7b9931664916f36c62ea8d0d157fbbb1ed8cfa397f7b6eade9899b436f08229b':
            # 4fd96514 removed an unrelated unused import six seconds after fd8beba1.
            fixture.write_bytes(body.replace(b'\t"time"\n', b''))
            print('Journey fixture compatibility: 4fd96514', flush=True)
    if 'H158' in dict(probes):
        # Delay the test caller after launch, keeping the real detached check
        # alive until its run id has been observed. Only touch the private copy.
        folder = root / MODULE / 'e2e'
        fixture = next(folder / name for name in ('detach_test.go', 'journey_runs_test.go')
                       if (folder / name).exists() and 'func detached(' in (folder / name).read_text(encoding='utf-8'))
        source = fixture.read_text(encoding='utf-8')
        call = 'code, doc := gateJSON(t, b, append(args, "--detach", "--json")...)'
        if source.count(call) != 1:
            raise ValueError('cannot identify the detached caller')
        fixture.write_text(source.replace(call,call+'\n\tslowDetachCallerH158()'), encoding='utf-8')
    if 'H118a' in dict(probes):
        # Inject only the slow-caller stimulus into a private journey copy. The
        # workspace, timeout, binary, cancellation & fixture are the revision's.
        fixture = root / MODULE / 'e2e/journey_queue_test.go'
        source = fixture.read_text(encoding='utf-8')
        next_build = 'killed := begin("C", c)'
        if source.count(next_build) != 1:
            raise ValueError('cannot identify the held B2 build')
        delay = r'''
        select {
        case <-cancelled.ended:
            reason := cancelled.out()+cancelled.err()
            if strings.Contains(reason,"over the 5 s wall-clock cap") {
                t.Fatalf("H118a: held workspace hit its step limit: %s",reason)
            }
            t.Fatalf("held build ended unexpectedly: %s",reason)
        case <-time.After(8*time.Second):
        }
        '''
        fixture.write_text(source.replace(next_build,delay+next_build),encoding='utf-8')
    if 'H050a' in dict(probes):
        # Exercise the snapshot's own step limit with six seconds of measured
        # work. Start the delay only after the queued build begins its step.
        fixture = root / MODULE / 'e2e/journey_queue_test.go'
        source = fixture.read_text(encoding='utf-8')
        needle = '\tj.step("a whole line of builds, checks beside them, and tests outside the line",'
        if source.count(needle) != 1:
            raise ValueError('cannot locate H050a queue fixture')
        stimulus = '''
    j.step("six_seconds_of_work", func(t *testing.T) {
        b := others["B"]
        hold := j.held(filepath.Join(j.tmp, "h050a-hold"))
        b.plan(cfg("B", hold, noHold))
        r := begin("B", b)
        j.awaits("B-build")
        time.Sleep(6 * time.Second)
        _ = os.Remove(hold)
        r.passes("B after six seconds of work")
    })
'''
        fixture.write_text(source.replace(needle, stimulus + needle), encoding='utf-8')
    paths = set()
    names = []
    for case, path in probes:
        if path.suffix == '.journey':
            paths.add('./e2e')
            names.append(path.read_text().strip())
            continue
        body = path.read_text(encoding='utf-8')
        package = re.search(r'(?m)^package (\w+)', body)[1]
        subdir = {'main': '.', 'discover': './internal/discover', 'e2e_test': './e2e'}[package]
        paths.add(subdir)
        name = 'Test' + case
        names.append(name)
        (root / MODULE / subdir / ('history_' + case.lower() + '_test.go')).write_text(body, encoding='utf-8')
    target = r'%GATE_TARGET_DIR%\gate.exe' if WIN else '$GATE_TARGET_DIR/gate'
    # A real build & an uncached, explicitly selected test invocation via published Gate.
    pattern = '^(' + '|'.join(names) + ')$'
    if all(path.suffix == '.journey' for _, path in probes):
        # Select existing subtests by their complete journey & step names.
        parent, child = zip(*(n.split('/',1) for n in names))
        def regex(parts):
            return '^('+'|'.join(sorted({re.sub(r'[^a-zA-Z0-9_]', '.', p) for p in parts}))+')$'
        if "H345" in dict(probes):
            child += ("what_a_killed_build_had_started_is_ended_before_the_next_build_compiles",)
        pattern = regex(parent) if full else regex(parent)+"/"+regex(child)
    (root / '.gate.toml').write_text(f"""[workspace.qualification-gate-src]
toolchain = "go1.27.5"
timeout_s = {BUILD_SECONDS}
build = ['go build -trimpath -buildvcs=false -o "{target}" .']
tests = ['go test -count=1 -timeout={TEST_SECONDS}s -v -run "{pattern}" {' '.join(sorted(paths))}']
""", encoding='utf-8')
    git(root, 'init', '-q')
    git(root, 'remote', 'add', 'origin', root.as_uri())
    git(root, '-c', 'core.autocrlf=false', 'add', '-f', '.')
    git(root, '-c', 'user.name=Gate replay', '-c', 'user.email=gate@example.invalid',
        'commit', '-qm', 'Historical regression project')
    return run_build(['gate', 'build', '.', '--workspace', 'qualification-gate-src',
                      '--commit', git(root, 'rev-parse', 'HEAD')], root, BUILD_SECONDS + 30)


def run_build(args, root, timeout):
    # Save the named result before the private receipt directory is removed.
    with tempfile.TemporaryDirectory(prefix='rrh-home-') as tmp:
        code, output = gated_command(args, root, timeout, tmp)
        matches = re.findall(r'(?m)^qualification-gate-src test:1 runs, log (.+)$', output)
        if not matches:
            return code, output, '', ''
        log = Path(matches[-1].strip()).resolve()
        if not log.is_relative_to(Path(tmp).resolve()):
            raise RuntimeError('Gate test output escaped the replay home')
        return code, output, log.parent.name, log.read_text(encoding='utf-8', errors='replace')


def run_group(repo, out, sha, role, group, full=False):
    start = time.monotonic()
    is_go = group[0][0]['mode'] in ('go','journey')
    probes = [(case['id'], file) for case,file in group]
    digests = {key: hashlib.sha256(file.read_bytes()).hexdigest() for key, file in probes}
    label = role + '-' + sha[:10] + '-' + probes[0][0]
    results = []
    def record(key, state, job, message):
        if hashlib.sha256(dict(probes)[key].read_bytes()).hexdigest() != digests[key]:
            state, message = 'error', 'probe changed during replay'
        row = dict(id=key, host=HOST, revision=sha, role=role, state=state, job=job,
                   seconds=round(time.monotonic()-start,2), probe=digests[key])
        (out / (key+'-'+role+'.json')).write_text(json.dumps(row), encoding='utf-8')
        print(key, role, state, job, message[:170] if state not in ('caught','pass') else '', flush=True)
        results.append(state)
    try:
        with tempfile.TemporaryDirectory(prefix='rrh-', dir=BASE if is_go else None) as temp:
            root = Path(temp)
            export(repo, sha, root, is_go)
            if is_go:
                code, output, job, log = gate(root, probes, full)
                (out/(label+'.log')).write_text(output+'\n'+log, encoding='utf-8')
                for key, file in probes:
                    passed = re.search(r'(?m)^--- PASS: Test'+key+r' \(',log)
                    failed = re.search(r'(?m)^--- FAIL: Test'+key+r' \(',log)
                    marker = re.search(r'(?m)^\s*history_'+key.lower()+r'_test[.]go:\d+: [^\n]*?(?<!\w)'+key+':', log)
                    if file.suffix == '.journey':
                        target = re.escape(file.read_text().strip())
                        passed = re.search(r'(?m)^ +--- PASS: '+target+r' \(',log)
                        failed = re.search(r'(?m)^ +--- FAIL: '+target+r' \(',log)
                        marker = bool(failed and re.search(DIAGNOSTICS[key], log))
                    if (key in ('H136','H121a') and role == 'broken' and code == 1
                            and re.search(DIAGNOSTICS[key], log) and '[build failed]' in log):
                        state = 'caught'
                    elif (key == 'H113a' and role == 'broken' and code == 1
                            and re.search(DIAGNOSTICS[key], log) and '[build failed]' in log
                            and not re.search(r'(?m)^.*[.]go:\d+:\d+: (?!undefined: sort$)', log)):
                        state = 'caught'
                    elif 'panic: test timed out' in log:
                        state = 'error'
                    elif code in (0,1) and passed and not failed and (code == 0 or role == 'broken'):
                        state = 'miss' if role=='broken' else 'pass'
                    elif code==1 and failed and marker and role=='broken':
                        state = 'caught'
                    else:
                        state = 'error'
                    record(key,state,job,(log or output)[-400:])
            else:
                for key,file in probes:
                    code, output = command([sys.executable, str(file)], root, 120)
                    (out/(role+'-'+sha[:10]+'-'+key+'.log')).write_text(output,encoding='utf-8')
                    state = 'error'
                    if code == 0:
                        state = 'miss' if role=='broken' else 'pass'
                    elif role=='broken' and code==1 and key+':' in output and 'Traceback (' not in output:
                        state = 'caught'
                    record(key,state,'',output[-400:])
    except Exception as exc:
        for key,_ in probes[len(results):]:
            record(key,'error','',str(exc))
    return results


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repo',type=Path,default=Path.cwd())
    parser.add_argument('--out',type=Path,required=True)
    parser.add_argument('--cases',type=Path,nargs='+')
    parser.add_argument('--current',default='HEAD')
    parser.add_argument('--jobs',type=int,choices=range(1,4),default=3)
    parser.add_argument('--only',nargs='+')
    parser.add_argument('--roles',nargs='+',choices=['broken','fixed','current'],default=['broken','fixed','current'])
    parser.add_argument('--full-journeys', action='store_true',
                        help='run complete parent journeys including setup and sibling steps')
    parser.add_argument('--single',action='store_true')
    args=parser.parse_args()
    if args.cases is None:
        folder = 'journeys' if args.full_journeys else 'probes'
        args.cases = [HERE / folder / 'cases.csv']
    out=args.out.resolve()
    out.mkdir(parents=True,exist_ok=True)
    groups={}
    cache={}
    seen=set()
    for manifest in args.cases:
        with manifest.open(newline='',encoding='utf-8-sig') as f:
            for case in csv.DictReader(f):
                key=case['id']
                if args.full_journeys and case['mode'] != 'journey':
                    continue
                if args.only and key not in args.only:
                    continue
                if key in seen or not re.fullmatch(r'H[0-9]{3}[a-zA-Z0-9_]*',key):
                    raise ValueError(key)
                seen.add(key)
                if case.get('platform', 'any') not in ('any', sys.platform):
                    print(key, 'outside platform', sys.platform)
                    continue
                if case['mode'] in ('unknown', 'unresolved'):
                    print(key,'unresolved',case['reason'])
                    continue
                for role in args.roles:
                    ref=args.current if role=='current' else case[role]
                    if ref not in cache:
                        cache[ref]=git(args.repo,'rev-parse','--verify',ref+'^{commit}')
                    file=probe_file(manifest.parent.resolve(),case,role)
                    kind = case['mode']
                    if kind == 'go' and 'package e2e_test' in file.read_text(encoding='utf-8'):
                        kind = 'e2e'
                    scope = key if args.single else ''
                    if args.full_journeys:
                        scope = file.read_text(encoding='utf-8').split('/', 1)[0]
                    groups.setdefault((cache[ref],role,kind,scope),[]).append((case,file))
    if not groups or (args.only and seen != set(args.only)):
        raise ValueError('missing cases')
    # ownCrate derives the cache namespace from the test name. Overlapping
    # revisions of one case can replace a previous run's test executable.
    locks = {key: threading.Lock() for key in seen}

    def replay_one(item):
        (sha, role, _, _), group = item
        with contextlib.ExitStack() as stack:
            for key in sorted(c['id'] for c, _ in group):
                stack.enter_context(locks[key])
            return run_group(args.repo, out, sha, role, group, args.full_journeys)

    ordered = sorted(groups.items(), key=lambda item: args.roles.index(item[0][1]))
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.jobs) as pool:
        futures=[pool.submit(replay_one, item) for item in ordered]
        results=[state for f in futures for state in f.result()]
    return int(any(s not in ('pass','caught') for s in results))


if __name__=='__main__':
    sys.exit(main())
