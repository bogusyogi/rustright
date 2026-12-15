"""Host and live process observations with deliberate, isolated observation faults."""
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import sys
import time

from harness import Blocked, require


def host_access(run, H):
    r = H(run, 'identity-and-access')
    path = r.root / 'owned'
    path.mkdir()
    try:
        def probe(expect):
            cmd = [sys.executable, '-c', 'from pathlib import Path; Path("probe").write_text("ok")']
            p = subprocess.run(cmd, cwd=path, capture_output=True, text=True)
            data = dict(pid=os.getpid(), os=sys.platform, method='write in owned directory',
                        identity=os.getuid() if hasattr(os, 'getuid') else os.environ.get('USERNAME'),
                        status=p.returncode, error=p.stderr)
            log = r.root / (expect + '.json')
            log.write_text(json.dumps(data))
            r.current_evidence.append(str(log.relative_to(run.root)))
            return p

        with r.case('host-access','positive'):
            require(probe('allowed').returncode == 0 and (path/'probe').read_text() == 'ok', 'Owned write failed')
            (path/'probe').unlink()
        with r.case('host-access','negative'):
            if os.name == 'nt':
                user = subprocess.check_output(['whoami'], text=True).strip()
                subprocess.run(['icacls',str(path),'/deny',user+':(W)'], check=True)
            else:
                path.chmod(0o500)
            try:
                p = probe('denied')
                if not p.returncode:
                    raise Blocked('This identity bypasses directory write permissions')
                require('PermissionError' in p.stderr and not (path/'probe').exists(),
                        'Expected denial specifically at this directory')
            finally:
                if os.name == 'nt':
                    subprocess.run(['icacls',str(path),'/remove:d',user],check=True)
                else:
                    path.chmod(0o700)
            require(probe('restored').returncode == 0, 'Write access was not restored')
    finally:
        r.close()


def progress(run, H):
    r = H(run, 'live-progress')
    ready, release = r.root / 'ready', r.root / 'release'
    try:
        r.write('input.txt','version 1')
        ws = dict(id='held', kind='node', dir='.', reads=['input.txt'],
                  b=[dict(cmd=r.command('hold','live',ready,release), reads=['input.txt']),
                     r.producer('broken','input.txt','artifact')])
        r.write('input.txt','FAIL after live progress')
        r.config([ws])
        r.commit('hold a build, then fail the next producer')
        def exercise(buffered):
            if buffered:
                r.write('input.txt','FAIL second held build')
                r.commit('force held phase for buffer fault')
            ready.unlink(missing_ok=True)
            release.unlink(missing_ok=True)
            trace = r.root / ('buffered.log' if buffered else 'public.log')
            r.current_evidence.append(str(trace.relative_to(run.root)))
            argv = [str(run.gate),'ci',str(r.repo),'--to','compile','--timeout','40']
            with trace.open('wb') as sink:
                p = subprocess.Popen(argv,cwd=r.repo,env=r.env,stdout=subprocess.PIPE if buffered else sink,
                                     stderr=subprocess.STDOUT)
                try:
                    r.wait_file(ready)
                    require(p.poll() is None, 'Gate exited before observation')
                    observed = trace.read_text(errors='replace')
                    visible = 'held' in observed and 'queued' in observed.lower()
                    log = trace.with_suffix('.json')
                    log.write_text(json.dumps(dict(argv=argv,before_release=observed,
                                                    at_ns=time.monotonic_ns(),pid=p.pid)))
                    r.current_evidence.append(str(log.relative_to(run.root)))
                finally:
                    release.touch()
                    output,_ = p.communicate(timeout=45)
                    if buffered:
                        sink.write(output)
            final = trace.read_text(errors='replace')
            require(p.returncode == 1 and 'fixture-producer-failed: broken' in final, 'Lost named reason: '+final[-900:])
            require('held' in final and 'queued' in final.lower(), 'Missing job progress in completed trace')
            return visible,final
        with r.case('progress-live','positive'):
            visible, final = exercise(False)
            require(visible, 'No work visible before terminal reply')
        with r.case('progress-live','negative'):
            visible, _ = exercise(True)
            require(not visible, 'Observer accepted buffered terminal-only progress')
        trace_path = r.root / 'public.log'
        def diagnose(trace):
            cause = re.search(r'^\s*fail\s+(b:\d+)\s+', trace, re.M)
            if not cause or cause[1] != 'b:2':
                return 'first failed step missing or incorrect'
            if 'fixture-producer-failed: broken' not in trace[cause.end():]:
                return 'producer reason missing after failing step'
            return ''
        with r.case('terminal-cause','positive'):
            r.current_evidence.append(str(trace_path.relative_to(run.root)))
            require(not diagnose(final), diagnose(final))
            job = re.search(r'queued: job (\S+)', final)[1]
            record = r.home / 'jobs' / job / 'result.json'
            result = json.loads(record.read_bytes())
            failed = next(s for s in result['steps'] if s['status'] == 'fail')
            require(result['job'] == job and result['status'] == 'fail' and failed['name'] == 'b:2'
                    and failed['exit'] == 23 and failed['log'] in final
                    and 'fixture-producer-failed: broken' in failed['tail']
                    and 'fixture-producer-failed: broken' in Path(failed['log']).read_text(),
                    'Failed step, status, reason or log evidence inconsistent')
            r.current_evidence.extend(str(f.relative_to(run.root)) for f in (record, Path(failed['log'])))
        with r.case('terminal-cause','negative') as detail:
            r.write('input.txt', 'FAIL under diagnostic-dropping launcher')
            sha = r.commit('real failing command under a lossy launcher')
            raw, public = r.root/'launcher-input.log', r.root/'missing-reason.log'
            release.touch()
            argv = [sys.executable, str(Path(__file__).with_name('fixture.py')), 'drop-terminal-reason',
                    'launcher', str(raw), str(run.gate), 'ci', str(r.repo), '--commit', sha,
                    '--to', 'compile', '--timeout', '40']
            before = r.count('broken')
            with public.open('wb') as sink:
                launcher = subprocess.run(argv, stdout=sink, stderr=subprocess.PIPE, env=r.env, cwd=r.repo, timeout=50)
            actual, changed = [p.read_text(errors='replace') for p in (raw, public)]
            exits = r.events('launcher','launcher-exit')
            require(len(exits) == 1 and exits[0]['code'] == launcher.returncode == 1 and not launcher.stderr and
                    r.count('broken') == before + 1 and not diagnose(actual), 'No single real producer failure')
            lines = actual.splitlines()
            kept = [line for line in lines if line.strip() != 'fixture-producer-failed: broken']
            require(len(kept) == len(lines) - 1 and changed.splitlines() == kept and
                    diagnose(changed) == 'producer reason missing after failing step',
                    'Missing reason was accepted or other diagnostics were lost')
            job = re.search(r'queued: job (\S+)', actual)[1]
            record = r.home / 'jobs' / job / 'result.json'
            result = json.loads(record.read_bytes())
            failed, = [s for s in result['steps'] if s['status'] == 'fail']
            require(result['commit'] == sha and result['job'] == job and result['status'] == 'fail' and
                    failed['name'] == 'b:2' and failed['exit'] == 23 and failed['log'] in changed and
                    'fixture-producer-failed: broken' in failed['tail'], 'Launcher lost the original job identity')
            detail.update(commit=sha, job=job, gate_exit=exits[0]['code'], launcher_exit=launcher.returncode,
                          diagnostic=diagnose(changed))
            r.current_evidence.extend(str(p.relative_to(run.root)) for p in [raw, public, record, Path(failed['log'])])
    finally:
        release.touch()
        r.close()


def cgo(run,H):
    r=H(run,'go-native-test')
    try:
        if not run.go or not run.native or not shutil.which('rustc') or not shutil.which('gcc'):
            raise Blocked('Native C, Go and Rust toolchains are required')
        witness = r.root/'cgo.json'
        target = r.root/'unexpected'
        r.env.update(ACCEPTANCE_QA_WITNESS=str(witness), CGO_ENABLED='1')
        r.write('qa/go.mod','module example.invalid/native\n\ngo 1.21\n')
        r.write('qa/native.go','package native\n// int value(){return 37;}\nimport "C"\nfunc value() int{return int(C.value())}\n')
        r.write('qa/unrelated.rs','fn main(){}\n')
        r.write('qa/child.py','import subprocess,sys\nsys.exit(subprocess.call(["rustc","unrelated.rs","-o",sys.argv[1]]))\n')
        r.write('qa/native_test.go','''package native
import ("testing"; "os"; "os/exec"; "fmt")
func TestNative(t *testing.T) {
 if value()!=37 { t.Fatal("C call failed") }
 path:=os.Getenv("ACCEPTANCE_QA_WITNESS")
 b,_:=os.ReadFile("mode")
 var out []byte; var err error
 if string(b)=="child" {
  out,err=exec.Command(PY,"child.py",DEST).CombinedOutput()
 }
 if e:=os.WriteFile(path,[]byte(fmt.Sprintf("value=37 child=%v %s",err,out)),0600); e!=nil {t.Fatal(e)}
}
'''.replace('PY',json.dumps(sys.executable)).replace('DEST',json.dumps(str(target))))
        ws = dict(id='qa',kind='go',dir='qa',toolchain=run.go_version,reads=['qa'],tests=['go test -count=1 .'])
        r.config([ws],env=['CGO_ENABLED','GOCACHE','GOMODCACHE','ACCEPTANCE_QA_WITNESS','ACCEPTANCE_LEDGER'])
        r.write('qa/mode','normal')
        r.commit('real C call from Go')
        with r.case('cgo-child','positive'):
            r.pass_reply(r.ci(timeout=120))
            require(witness.read_text()=='value=37 child=<nil> ', 'C library was not called')
            prior = r.root/'allowed.txt'
            witness.rename(prior)
            r.current_evidence.append(str(prior.relative_to(run.root)))
        r.write('qa/mode','child')
        r.commit('same C call then an indirect Rust compile')
        with r.case('cgo-child','negative'):
            ans = r.ci(timeout=120)
            observed = witness.read_text()
            r.current_evidence.append(str(witness.relative_to(run.root)))
            require('value=37 child=exit status' in observed and 'rustc is only allowed inside a gate step' in observed
                    and 'go-qa' in observed and not list(r.root.glob('unexpected*')),
                    'Unauthorized Rust compiler was not refused: ' + observed)
            require(ans.code != 0 and r.stored('compile','--workspace','qa').code != 0,
                    'Swallowed compiler refusal admitted by required QA')
    finally:
        r.close()

def gaps(start, end, intervals):
    """Return the holes in the union, so two overlapping checks count once."""
    current = start
    holes = []
    for name, first, last in sorted(intervals, key=lambda item: item[1]):
        require(start <= first <= last <= end, 'Invalid span for ' + name)
        if current < first:
            holes.append([current, first])
        current = max(current, last)
    if current < end:
        holes.append([current, end])
    return holes


def timeline(run, H):
    import threading
    r = H(run, 'phase-clock')
    release = r.root / 'release-owner'
    done = r.root / 'release-checks'
    try:
        r.env['GATE_CORE_SHARE'] = '1'
        ready = r.root / 'owner-start'
        r.write('held', 'A')
        r.write('source', 'v1')
        r.write('test', 'PASS')
        r.write('policy', 'v1')
        lock = dict(id='owner', kind='node', dir='.', reads=['held'],
                    b=[dict(cmd=r.command('hold','other', ready, release), reads=['held'])])
        target = dict(id='app', kind='node', dir='.', reads=['source','test'],
                      b=[r.producer('compile','source','built')],
                      tests=[dict(cmd=r.command('test','required','test'),reads=['test'])])
        r.config([lock, target])
        r.commit('hold unrelated compile slot')
        r.start_services()
        # Time the producer and test before asking either to queue behind another
        # owner. An untimed command may only be admitted alone.
        warm = r.run_request('app')
        r.wait_jobs(warm.value['jobs'][0]['job'])
        r.write('source', 'v2')
        r.write('test', 'PASS again')
        first = r.run_request('owner').value['jobs'][0]['job']
        r.wait_file(ready)
        checks = [dict(id=label,kind='node',cmd=r.command('hold',label,r.root/label,done),reads=['policy'])
                  for label in ['alpha','beta']]
        r.config([lock,target], checks)
        commit = r.commit('two checked dependencies with a waiting compile and required QA')
        def barrier():
            try:
                for label in ['alpha','beta']:
                    r.wait_file(r.root/label)
            finally:
                done.touch()
        with r.case('timeline','positive') as detail:
            waiter = threading.Thread(target=barrier,daemon=True)
            waiter.start()
            start = time.monotonic_ns()
            request = r.run_request('app')
            queued = time.monotonic_ns()
            require(request.code == 0 and request.value.get('status') == 'queued','Submit failed: '+request.text)
            job = request.value['jobs'][0]['job']
            require(r.call('status',job,'--json').value.get('status') == 'queued','Expected actual wait on occupied slot')
            require(r.count('compile') == 1, 'Compile escaped before the lock was released')
            released = time.monotonic_ns()
            release.touch()
            r.wait_jobs(first,job)
            end = time.monotonic_ns()
            waiter.join(2)
            events = [event for event in r.events() if event['commit'] == commit and event['label'] in ('alpha','beta','compile','required')]
            def span(label):
                group = [e for e in events if e['label'] == label and e['kind'] in ('start','end')]
                require([e['kind'] for e in group] == ['start','end'] and group[0]['pid'] == group[1]['pid'],
                        'Missing unique process interval for '+label)
                require(group[0]['ppid'] and group[0]['pid'] != group[0]['ppid'], 'No observed parent identity')
                return (label,group[0]['mono_ns'],group[1]['mono_ns'])
            a,b,build,test = (span(label) for label in ['alpha','beta','compile','required'])
            require(max(a[1],b[1]) < min(a[2],b[2]), 'No genuine overlap between checks')
            require(max(a[2],b[2]) <= queued < released <= build[1] <= build[2] <= test[1],
                    'Dependent work out of order')
            result_path = r.home/'jobs'/job/'result.json'
            job_result = json.loads(result_path.read_text())
            require(job_result['commit']==commit and job_result['status']=='pass' and
                    1 <= job_result['budget']['jobs'] <= job_result['budget']['cores'], 'Missing valid budget or commit')
            r.current_evidence.append(str(result_path.relative_to(run.root)))
            admission = ('submission and preflight',start,queued)
            delay = ('queue',queued,build[1])
            spans = [admission,a,b,delay,build,('transition to tests',build[2],test[1]),test,('finalization',test[2],end)]
            total = sum(last-first for _,first,last in spans)
            require(not gaps(start,end,spans) and total > end-start, 'Overlapped checks were double-counted')
            baseline = r.root/'complete.json'
            baseline.write_text(json.dumps(dict(job=job,blocking_job=first,events=events,spans=spans,
                released_ns=released,elapsed_ns=end-start,uncovered=[],sum_ns=total,
                configured_share=r.env['GATE_CORE_SHARE'],budget=job_result['budget']),indent=2))
            r.current_evidence.append(str(baseline.relative_to(run.root)))
            detail.update(observed=dict(job=job,elapsed_ns=end-start,queue_ns=delay[2]-delay[1],
                                        verified_wait_ns=released-queued,uncovered_ns=0))
        with r.case('timeline','negative'):
            shortened = [item for item in spans if item != delay]
            holes = gaps(start,end,shortened)
            require(holes == [list(delay[1:])], 'Missing wait span was not detected exactly')
            bad = r.root/'missing-queue.json'
            bad.write_text(json.dumps(dict(spans=shortened,uncovered=holes,elapsed_ns=end-start),indent=2))
            r.current_evidence.extend(str(p.relative_to(run.root)) for p in (baseline,bad))
    finally:
        release.touch()
        done.touch()
        r.close()
