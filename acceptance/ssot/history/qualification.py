"""Check real runtime outcomes through the pinned floor, CI and read-only stored."""
from contextlib import contextmanager
import json
import os
import re
from pathlib import Path
import shutil
import subprocess

from harness import Blocked, require, sha256


def retain(rig, path):
    rig.current_evidence.append(str(path.relative_to(rig.run.root)))


def save(rig, name, data):
    path = rig.root / name
    path.write_text(json.dumps(data, indent=2) + '\n', encoding='utf-8')
    retain(rig, path)


def external(rig, name, argv, cwd):
    argv = list(map(str, argv))
    env = dict(rig.env, GOPROXY='off', GOTOOLCHAIN='local', GOWORK='off')
    p = subprocess.run(argv, cwd=cwd, env=env, text=True, capture_output=True, timeout=120)
    save(rig, name + '.json', dict(argv=argv, cwd=str(cwd), exit=p.returncode, stdout=p.stdout, stderr=p.stderr))
    return p


def pin(rig):
    path = getattr(rig.run.args, 'standard', None)
    if not path or not Path(path).is_file():
        raise Blocked('Supply the actual --standard built alongside the gate')
    standard = Path(path).resolve()
    (rig.home / 'floor.json').write_text(json.dumps(dict(cmd=[str(standard)], sha256=[sha256(standard)])))
    retain(rig, rig.home / 'floor.json')
    return standard


@contextmanager
def fixture(run, H, name):
    r = H(run, name, admitted=False)
    try:
        yield r
    finally:
        r.close()


def compile_at(r, sha):
    answer = r.ci('compile', '--commit', sha, timeout=150)
    require(answer.value.get('commit') == sha and not r.git('status', '--porcelain'),
            'Gate did not preserve the selected commit and clean caller checkout')
    return answer


def stored_at(r, sha, ws):
    return r.stored('compile', '--commit', sha, '--workspace', ws)


def go_outcomes(run, H):
    with fixture(run, H, 'go-required-test') as r:
        product = 'twice' + ('.exe' if os.name == 'nt' else '')
        commands = ['go vet ./...', 'go test -count=1 ./...']
        ws = dict(id='app', kind='go', dir='app', toolchain=run.go_version, reads=['app'],
                  build=[dict(cmd='go build .', outputs=[product])])
        r.write('app/go.mod', 'module local.test/example\n\ngo 1.21\n')
        r.write('app/twice_test.go', '''package main
import "testing"
func TestTwice(t *testing.T) {if Twice(2) != 4 { t.Fatal("twice failed") }}
''')

        def configure(label, multiplier, tests):
            r.write('app/main.go', 'package main\nfunc Twice(n int) int { return n * %d }\nfunc main() {}\n' % multiplier)
            r.config([dict(ws, tests=tests)])
            sha = r.commit(label)
            plan = external(r, label + '-plan', [standard, 'plan', r.repo, sha], r.repo)
            data = json.loads(plan.stdout)
            if tests == commands:
                require(plan.returncode == 0 and data['ok'] and data['plan']['source']['commit'] == sha and
                        data['plan']['standard'] == dict(identity=sha256(standard), revision=run.args.candidate_commit),
                        'Active test plan missing or unbound to selected source and checker')
            else:
                require(plan.returncode != 0 and data['ok'] is False and data['work_started'] is False and
                        [e['code'] for e in data['errors']] == ['MISSING_REQUIRED_OUTCOME'],
                        'Vet-only plan accepted or refused for an unrelated reason')
            return sha

        def admitted(sha):
            reply = compile_at(r, sha)
            r.pass_reply(reply)
            require([s['status'] for s in reply.value['go_qa']] == ['pass', 'pass'], 'Vet and test did not both pass')
            log = Path(reply.value['go_qa'][1]['log'])
            events = [json.loads(line) for line in log.read_text().splitlines() if line.startswith('{')]
            actions = [(e.get('Test'), e['Action']) for e in events
                       if e.get('Package') == 'local.test/example' and e['Action'] != 'output']
            require(actions == [(None, 'start'), ('TestTwice', 'run'), ('TestTwice', 'pass'), (None, 'pass')],
                    'Expected one completed application test and its package pass')
            retain(r, log)
            stored = stored_at(r, sha, 'app')
            require(stored.code == 0, 'Valid application not admitted')
            entry, = stored.value['workspaces']['app']['stored']
            require(sha256(Path(entry['folder']) / product) == entry['sha256'][product], 'Stored executable changed')

        with r.case('go-vet-only', 'positive'):
            if not run.go:
                raise Blocked('Go required for product qualification')
            standard = pin(r)
            admitted(configure('valid', 2, commands))

        with r.case('go-vet-only', 'negative') as detail:
            if not run.go:
                raise Blocked('Go required for product qualification')
            standard = pin(r)
            sha = configure('vet-only', 3, commands[:1])
            tree = r.git('rev-parse', 'HEAD:app')
            vet = external(r, 'direct-vet', [run.go, 'vet', './...'], r.repo / 'app')
            test = external(r, 'direct-test', [run.go, 'test', '-count=1', './...'], r.repo / 'app')
            require(vet.returncode == 0 and test.returncode != 0 and 'twice failed' in test.stdout,
                    'Fault must pass vet and fail the real application test')
            reply = compile_at(r, sha)
            require(reply.code == 2 and reply.value['status'] == 'bad-config' and
                    'at least one test on this system' in reply.text and not reply.value['jobs'] and
                    not reply.value.get('go_qa'), 'Vet-only request reached work or escaped the test requirement')
            decision = stored_at(r, sha, 'app')
            require(decision.code != 0 and 'at least one test on this system' in decision.text,
                    'Stored accepted vet-only or refused for the wrong reason')
            failed = configure('failing', 3, commands)
            require(tree == r.git('rev-parse', 'HEAD:app'), 'Application changed during the declaration comparison')
            reply = compile_at(r, failed)
            require(reply.code == 1 and [x['status'] for x in reply.value['go_qa']] == ['pass','fail'] and
                    'twice failed' in Path(reply.value['go_qa'][1]['log']).read_text(),
                    'Required application failure was not observed')
            decision = stored_at(r, failed, 'app')
            require(decision.code != 0 and 'go-qa' in decision.value['workspaces']['app']['not_stored'],
                    'Failed Go QA did not block the product')
            fixed = configure('repaired', 2, commands)
            admitted(fixed)
            detail.update(vet_only=sha, application_tree=tree, with_test=failed, repaired=fixed)


def node_outcomes(run, H):
    """Exercise the same real suite both as preflight and as output-free QA."""
    with fixture(run, H, 'node-required-suites') as r:
        required, second = 'required.test.mjs', 'independent.test.mjs'
        valid = "test('required', () => {});"
        prefix = "import {test} from 'node:test';\n"
        r.write(second, prefix + "test('independent', () => {});\n")
        direct = 'node --test ' + required
        chain = direct + ' && node --test ' + second
        marker = 'gate: required Node tests skipped, missing, empty or incomplete (command exit 0)'

        def exercise(site, name, command, body, reason=None):
            r.write(required, prefix + body + '\n')
            step = dict(cmd=command, reads=[required, second])
            checks, tests = [], [step]
            if site == 'check':
                checks = [dict(step, id='required-qa', kind='node', dir='.')]
                tests = [dict(cmd='node --test ' + second, reads=[second])]
            r.config([dict(id='app', kind='node', dir='.', reads=[required, second], tests=tests)], checks)
            sha = r.commit(site + ' ' + name)
            answer = compile_at(r, sha)
            decision = stored_at(r, sha, 'app')
            if site == 'check':
                result, = [c for c in answer.value['class_a']['checks'] if c['id'] == 'required-qa']
            else:
                result, = answer.value['results'][0]['steps']
            retain(r, Path(result['log']))
            log = Path(result['log']).read_text(encoding='utf-8')
            if reason is None:
                r.pass_reply(answer)
                require(decision.code == 0 and result['status'] == 'pass' and 'required' in log and
                        (command != chain or 'independent' in log), 'Clean declared Node suites did not run')
            else:
                require(answer.code == 1 and answer.value['final'] == 'fail' and result['status'] == 'fail' and
                        marker in log and reason in log, site + ' ' + name + ' did not fail for the intended reason: ' + log[-800:])
                require(decision.code != 0 and (decision.value['class_a'] == 'fail' if site == 'check'
                        else 'test:1' in decision.value['workspaces']['app']['not_stored']),
                        'Stored accepted a missing or incomplete Node suite')
                if site == 'check':
                    require(not answer.value['jobs'], 'Failed preflight admitted work')
                if name == 'unreached':
                    require(re.fullmatch(r'v\d+\.\d+\.\d+(?:[-+][^\s]+)?', log.splitlines()[1]) and
                            log.splitlines()[2:] == [marker], 'Expected only the Node version and refusal')
                if command == chain:
                    require('independent' in log and 'pass 1' in log, 'Second suite did not pass after the first')
            return dict(site=site, change=name, commit=sha, command=command, ci=answer.code, stored=decision.code)

        for polarity in ('positive','negative'):
            with r.case('node-suites', polarity) as detail:
                if not shutil.which('node'):
                    raise Blocked('Real Node test runner unavailable')
                pin(r)
                rows = detail['decisions'] = []
                for site in ('check', 'test'):
                    if polarity == 'positive':
                        rows.append(exercise(site, 'two-suites', chain, valid))
                        rows.append(exercise(site, 'tap', 'node --test --test-reporter=tap ' + required, valid))
                        continue
                    for name, cmd, body, cause in [
                        ('mixed', direct, "test.skip('required',()=>{}); test('other',()=>{});", 'skipped 1'),
                        ('masked', chain, "test.skip('required',()=>{});", 'skipped 1'),
                        ('empty', direct, '// No registered tests', 'tests '),
                        ('todo', direct, "test.todo('required');", 'todo 1'),
                        ('unreached', 'node --version || ' + direct, valid, '\nv'),
                    ]:
                        rows.append(exercise(site, name, cmd, body, cause))
                    rows.append(exercise(site, 'repaired', chain, valid + ' // repaired'))


def staged_repair(run, H):
    """A real declared input lives in the producer archive, distinct from its working copy."""
    with fixture(run, H, 'staged-input-repair') as r:
        r.write('host/value', 'input-A\n')
        r.write('other/value', 'unrelated\n')
        r.write('qa/go.mod', 'module example.invalid/checkinput\n\ngo 1.21\n')
        log = r.root / 'consumed.txt'
        r.env['ACCEPTANCE_QA_WITNESS'] = str(log)
        r.write('qa/read_test.go', r'''package qa
import ("testing";"os")
func TestInput(t *testing.T) {
    data,err:=os.ReadFile(".gate-inputs/host/verified.dat")
    if err!=nil {t.Fatal(err)}
    out,err:=os.OpenFile(os.Getenv("ACCEPTANCE_QA_WITNESS"),os.O_CREATE|os.O_WRONLY|os.O_APPEND,0600)
    if err!=nil {t.Fatal(err)}
    defer out.Close()
    if _,err=out.Write(data);err!=nil {t.Fatal(err)}
    if string(data)!="input-A\n" && string(data)!="input-B\n" {t.Fatalf("Unexpected input %q",data)}
}
''')
        spaces = [dict(id=w, dir=w, kind='node', reads=[w], b=[r.producer(w, 'value', 'verified.dat', [w])])
                  for w in ('host','other')]
        spaces.append(dict(id='qa', dir='qa', kind='go', reads=['qa'], toolchain=run.go_version,
                           inputs=[dict(workspace='host', output='verified.dat')], tests=['go test -count=1 .']))
        r.config(spaces)
        sha = r.commit('producer and staged consumer with an independent producer')
        names = ['host', 'other', 'qa']

        def snapshot(label, commit, damaged=None):
            def contents(path):
                stat = path.stat()
                return dict(path=str(path), bytes=stat.st_size, mtime_ns=stat.st_mtime_ns,
                            sha256=sha256(path), text=path.read_text())

            def current():
                return dict(starts=[r.count(w) for w in names[:2]], consumed=log.read_text().splitlines(),
                            **{w: contents(Path(r.events(w, 'product')[-1]['path'])) for w in names[:2]})

            state = current()
            answers = {w: stored_at(r, commit, w) for w in names}
            require(current() == state, 'Read-only admission modified work')
            if damaged:
                path = damaged
            else:
                entry, = answers['host'].value['workspaces']['host']['stored']
                path = Path(entry['folder']) / 'verified.dat'
                require(str(path) != state['host']['path'] and sha256(path) == state['host']['sha256'] ==
                        entry['sha256'][path.name], 'Stored output missing or disconnected from producer')
            state.update(commit=commit, archive=contents(path), stored={w: a.code for w,a in answers.items()})
            save(r, label + '.json', state)
            retain(r, log)
            require(state['stored'] == ({'host':1, 'other':0, 'qa':1} if damaged else dict.fromkeys(names, 0)),
                    'Wrong admission scope on ' + label + ': ' + str(state['stored']))
            if damaged:
                for w in ('host','qa'):
                    require(answers[w].value['workspaces'][w]['not_stored'], 'Refusal missed affected workspace ' + w)
            return state

        with r.case('staged-repair', 'positive'):
            if not run.go:
                raise Blocked('Go required for a real declared input consumer')
            pin(r)
            for _ in range(2):
                r.pass_reply(compile_at(r, sha))
            warm = snapshot('warm', sha)
            require(warm['starts'] == [1,1] and warm['consumed'] == ['input-A'] * 2,
                    'Warm producers ran twice or Go did not consume the staged output on both requests')

        with r.case('staged-repair', 'negative') as detail:
            if not run.go:
                raise Blocked('Go required for a real declared input consumer')
            pin(r)
            retain(r, r.root / 'warm.json')
            path = Path(warm['archive']['path'])
            before = path.stat()
            path.write_bytes(b'TAMPER!\n')
            os.utime(path, ns=(before.st_atime_ns, before.st_mtime_ns))
            bad = snapshot('corrupt', sha, path)
            require(all(bad['archive'][key] == warm['archive'][key] for key in ['bytes','mtime_ns']) and
                    bad['archive']['sha256'] != warm['archive']['sha256'], 'Fault did not preserve archive size and timestamp')
            require(all(bad[k] == warm[k] for k in ['starts','consumed','host','other']), 'Unexpected work or collateral change')
            r.pass_reply(compile_at(r, sha))
            fixed = snapshot('repaired', sha)
            require(fixed['starts'] == [2,1] and fixed['consumed'] == ['input-A'] * 3 and
                    fixed['archive']['sha256'] == warm['archive']['sha256'] and fixed['other'] == warm['other'],
                    'Repair failed to restore the producer and consumer in isolation')
            r.write('host/value','input-B\n')
            edited = r.commit('change only the declared input')
            r.pass_reply(compile_at(r, edited))
            changed = snapshot('edited', edited)
            require(changed['starts'] == [3,1] and changed['consumed'] == ['input-A'] * 3 + ['input-B'] and
                    changed['other'] == warm['other'], 'Real input edit missed the consumer or repeated unrelated work')
            detail.update(starts=changed['starts'], observed_inputs=changed['consumed'])
