"""Paired Gate timings for one pinned RightKit tree on a fresh public runner."""

import collections
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

CANDIDATE = 'c13d3c66be5f8c55a0e3b2dad99f9f23a876afc7'
BASE = '199ce5445fd1f954ca93e9e392d1d7e39f2eac16'
KIT = '31558393d4c618dcb690980af71073f62ef48043'
TMP = Path(os.environ['RUNNER_TEMP'])
WORK = Path(os.environ['GITHUB_WORKSPACE'])
KIT_DIR = WORK / 'kit'
BASE_GATE = TMP / 'baseline/bin/gate'
RESULT = TMP / 'measurement.jsonl'


def emit(**row):
    line = json.dumps(row, sort_keys=True)
    print(line, flush=True)
    with RESULT.open('a', encoding='utf-8') as report:
        print(line, file=report)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def git(*args):
    return subprocess.check_output(['git', *args], cwd=KIT_DIR).strip().decode()


def invoke(binary, home, repo, *args):
    start = time.monotonic()
    cmd = [str(binary), args[0], '.', '--commit', CANDIDATE if repo.name == 'candidate' else KIT, *args[1:]]
    if args[0] != 'stored':
        cmd.append('--json')
    proc = subprocess.run(cmd, cwd=repo, env={**os.environ, 'GATE_HOME': str(home)}, capture_output=True)
    elapsed = time.monotonic() - start
    try:
        doc = json.loads(proc.stdout)
    except ValueError:
        doc = {}
    if proc.returncode or doc.get('status') != 'pass':
        checks = [c.get('id') for c in doc.get('checks', []) if c.get('status') == 'fail']
        failures = []
        for f in list((home / 'jobs').glob('*/*.log')) + list((home / 'logs/checks').glob('*/*/*.log')):
            for line in f.read_text(errors='replace').splitlines():
                if re.search(r'^\s*--- FAIL:|^\s*[\w]+_test\.go:\d+:|^error[:\[]|^fatal:|^FAIL\b|^--- FAIL:|^test .* FAILED|^✖ ', line):
                    if not re.search(r'(?i)://|token=|bearer|secret|password|authorization', line):
                        failures.append([f.name, line[:220]])
        problem = str(doc.get('error') or doc.get('why') or '')[:240]
        if re.search(r'(?i)://|token=|bearer|secret|password|authorization', problem):
            problem = 'see local diagnostics'
        emit(failure=args[0], repo=repo.name, seconds=elapsed, code=proc.returncode, checks=checks, problem=problem, errors=failures[:10])
        raise SystemExit(1)
    return doc, round(elapsed, 3)


def candidate():
    repo = WORK / 'candidate'
    home = TMP / 'tool-home'
    fields = ['--workspace', 'qualification-gate-src']
    built, wall = invoke(BASE_GATE, home, repo, 'build', *fields)
    proof, _ = invoke(BASE_GATE, home, repo, 'stored', '--to', 'build', *fields)
    assert proof['commit'] == built['commit'] == CANDIDATE
    assert proof['build_status'] == proof['tests_status'] == proof['class_a'] == 'pass'
    assert proof['build_digest'] == built['build_digest'] and proof['test_digest'] == built['test_digest']
    artifact, = proof['workspaces']['qualification-gate-src']['stored']
    path = Path(artifact['folder']) / 'gate'
    assert sha(path.read_bytes()) == artifact['sha256']['gate']
    emit(candidate=CANDIDATE, digest=artifact['sha256']['gate'], qualification=wall)
    return path


def measure(gate, engine, selection, turn):
    assert git('rev-parse', 'HEAD') == KIT and not git('status', '--porcelain')
    flags = [f for name in selection for f in ('--workspace', name)]
    home = TMP / f'run-{turn}'
    for name in selection:
        src = KIT_DIR / 'crates' / name / 'src/lib.rs'
        if src.is_file():
            os.utime(src, None)
    print(f'Start {engine} trial {turn}, {len(selection)} named crates', flush=True)
    verdict, wall = invoke(gate, home, KIT_DIR, 'build', *flags)
    assert git('rev-parse', 'HEAD') == KIT and not git('status', '--porcelain')
    result, = (home / 'results').glob('*/' + verdict['tree'] + '/build.json')
    build, test = result.read_bytes(), result.with_name('test.json').read_bytes()
    assert sha(build) == verdict['build_digest'] == json.loads(test)['build_digest']
    assert sha(test) == verdict['test_digest']
    rows = json.loads(build)['workspaces']
    assert all(rows[n]['status'] == 'pass' for n in selection)
    outcomes = json.loads(test)['outcomes']
    assert all(t['status'] == 'pass' for t in outcomes)
    programs = [f for f in (home / 'jobs').glob('*/*-test-*.log')]
    cases = sorted(case for f in programs for case in re.findall(rb'(?m)^test ([^\r\n]+?) \.\.\. (ok|FAILED|ignored)', f.read_bytes()))
    outputs = {}
    for name in selection:
        for path in (home / 'builds').glob('*/out/' + name + '/**/release/lib' + name.replace('-', '_') + '.rlib'):
            outputs[name] = sha(path.read_bytes())
    compiled = collections.Counter()
    groups = []
    for log in (home / 'jobs').glob('*/*.log'):
        raw = log.read_bytes()
        if log.name.startswith('cohort-'):
            groups.append(raw.splitlines()[0].decode(errors='replace')[:900])
        compiled.update(n.decode() for n in re.findall(rb'(?m)^\s*Compiling ([\w.-]+) ', raw))
    assert set(rows) == set(selection)
    assert set(t['workspace'] for t in outcomes) == set(selection)
    assert set(outputs) == set(selection)
    assert cases and compiled and outcomes
    assert all(case[1] != b'FAILED' for case in cases)
    phases = collections.Counter()
    for result in rows.values():
        for step in result.get('steps', []):
            phases[step['name'].split(':')[0]] += step.get('seconds') or 0
    emit(engine=engine, summed_step_seconds=phases, elapsed_build_test=verdict['seconds'],
         preflight_and_overhead=round(wall-verdict['seconds'], 3), compilation_events=sum(compiled.values()))
    emit(turn=turn, engine=engine, rightkit=KIT, tree=verdict['tree'], wall=wall,
         queue=verdict['in_line_seconds'], work=verdict['seconds'], names=selection,
         tests=len(cases), cases=sha(repr(cases).encode()), tests_run=len(outcomes),
         hashes=outputs, compiled=compiled, groups=sorted(groups), status='pass')
    if engine == 'b' and len(selection) == 2:
        assert any(all(' -p ' + n + ' ' in command + ' ' for n in selection) for command in groups)
    return outputs, cases, compiled


if __name__ == '__main__':
    size = sys.argv[1]
    assert BASE in subprocess.check_output([BASE_GATE, 'version']).decode()
    assert git('rev-parse', 'HEAD') == KIT
    began = time.monotonic()
    fetch = subprocess.run([BASE_GATE, 'fetch', '.', '--commit', KIT, '--workspace', 'host-tools', '--json'],
                           cwd=KIT_DIR, capture_output=True, env={**os.environ, 'GATE_HOME': str(TMP / 'fetch')})
    emit(fetch=fetch.returncode, seconds=round(time.monotonic()-began, 3))
    if fetch.returncode:
        raise SystemExit('Gate fetch failed')
    pilot = TMP / 'pilot' / 'gate'
    if size == 'prepare':
        checked = candidate()
        pilot.parent.mkdir()
        shutil.copyfile(checked, pilot)
        assert sha(checked.read_bytes()) == sha(pilot.read_bytes())
        with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as output:
            print('digest=' + sha(pilot.read_bytes()), file=output)
        sys.exit(0)
    assert size in ('compatible', 'thirty')
    names = ['rightkit-' + x for x in json.loads(Path(__file__).with_name('selection.json').read_text())[size]]
    assert len(set(names)) == len(names)
    assert sha(pilot.read_bytes()) == os.environ['PILOT_SHA256']
    pilot.chmod(0o700)
    pilots = {'a': BASE_GATE, 'b': pilot}
    assert CANDIDATE in subprocess.check_output([pilots['b'], 'version']).decode()
    results = []
    if size == 'thirty':
        # Each request retains Gate's usual time limit. Prepare the compiler cache
        # with smaller named builds. Discard their Gate receipts before timing.
        for start in range(0, len(names), 5):
            measure(pilots['a'], 'warmup', names[start:start+5], -start-1)
        order = 'ab'
    else:
        order = 'bbaab'
    for turn, key in enumerate(order, start=1 if size == 'thirty' else 0):
        results.append(measure(pilots[key], key, names, turn))
        if turn and turn % 2 == 0:
            x, y = results[-2:]
            emit(comparison=[turn - 1, turn], same_outputs=x[0] == y[0], same_tests=x[1] == y[1],
                 same_compiles=x[2] == y[2], complete=len(x[0]) == len(names))
            assert x[:2] == y[:2] and len(x[0]) == len(names)
            if size == 'compatible':
                assert x[2] == y[2]
