"""Run the reviewed Go SSOT tests using the supplied gate and record exact phases."""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
SRC = ROOT.parents[1] / 'qualification-gate/src'
sys.path.insert(0, str(ROOT / 'tools'))
from packlib import SCHEMA, digest, suite_digest

def source_hashes():
    files = [SRC / 'go.mod', *(SRC / 'e2e').rglob('*.go')]
    return {p.relative_to(SRC).as_posix(): digest(p) for p in sorted(files)}


def inspect_sources(reviewed):
    for path in sorted((SRC / 'e2e').glob('*_test.go')):
        key = path.name[:-8]
        names = re.findall(r'^func (Test\w+)\(t \*testing.T\)', path.read_text(encoding='utf8'), re.M)
        names = [n for n in names if n != 'TestL151TheRunInside']
        if not path.name.startswith('ssot_'):
            names = [n for n in names if n in reviewed]
        if names:
            yield key, names, path


def case_definitions():
    reviewed = json.loads(Path(__file__).with_name('go_cases.json').read_text(encoding='utf8'))
    cases = []
    for key, names, path in inspect_sources(reviewed):
        for name in names:
            spec = reviewed[name]
            platforms = ['linux', 'macos', 'windows']
            if key.endswith('_unix'):
                platforms = ['linux', 'macos']
            elif key.endswith('_linux'):
                platforms = ['linux']
            cases.append(dict(id='GO-' + name, group_id=spec['group'], record_ids=spec['records'],
                              polarity=spec['polarity'], title=name,
                              execution_kind='go-regression', platforms=platforms,
                              setup='Isolated Git source, home and actual candidate supplied through GATE_E2E_BINS.',
                              action='Execute ' + name + ' from ' + path.name,
                              expected='All assertions in this named test complete successfully.',
                              oracle='Unique go test -json terminal event, no failed or skipped subtest.',
                              implementation=dict(file='history/run_go.py', function='run', status='implemented',
                                                  test_ids=[name], test_source='qualification-gate/src/e2e/' + path.name)))
    if {c['id'][3:] for c in cases} != set(reviewed):
        raise ValueError('Reviewed Go SSOT tests no longer match source')
    return cases


def run(a):
    out = a.out.resolve()
    out.mkdir(parents=True)
    start = datetime.now(timezone.utc)
    cases = case_definitions()
    os_name = {'darwin': 'macos'}.get(sys.platform, platform.system().lower())
    required = [c['id'][3:] for c in cases if os_name in c['platforms']]
    gate = a.gate.resolve()
    expected = digest(gate)
    identity = suite_digest(ROOT)
    events = {}
    logs = []
    def call(name, argv, cwd=SRC):
        p = subprocess.run(list(map(str, argv)), cwd=cwd, env=env, capture_output=True)
        log = name + '.jsonl'
        (out / log).write_bytes(p.stdout)
        (out / (name + '.stderr')).write_bytes(p.stderr)
        (out / (name + '.json')).write_text(json.dumps(dict(argv=p.args, code=p.returncode)), encoding='utf8')
        logs.extend([log, name + '.stderr', name + '.json'])
        return p
    reason = ''
    env = dict(os.environ, GOTOOLCHAIN='local', GOWORK='off', GOPROXY='off', GATE_E2E_BINS=str(out))
    reviewed = json.loads((ROOT / 'history/go_sources.json').read_text(encoding='utf8'))
    if reviewed != source_hashes():
        raise ValueError('Go acceptance source or harness changed after review')
    (out / 'source-check.json').write_text(json.dumps(reviewed, indent=2) + '\n', encoding='utf8')
    logs.append('source-check.json')
    if not a.native or not a.go:
        reason = 'Select --native and provide Go for the real SSOT tests'
    else:
        ext = '.exe' if os.name == 'nt' else ''
        binary = out / ('gate' + ext)
        shutil.copy2(gate, binary)
        rev = call('revision', ['git', 'rev-parse', 'HEAD'])
        clean = call('changes', ['git', 'status', '--porcelain'])
        if rev.returncode or rev.stdout.decode().strip() != a.candidate_commit or clean.returncode or clean.stdout:
            reason = 'The exact clean candidate is required'
        elif call('alternate', [a.go, 'build', '-trimpath', '-buildvcs=false', '-ldflags=-X main.version=9.9.9',
                                 '-o', out / ('gate-alt' + ext), '.']).returncode:
            reason = 'Alternate version could not build'
        elif call('helper', [a.go, 'build', '-trimpath', '-buildvcs=false', '-o', out / ('teststep' + ext),
                             './e2e/testdata/teststep/main.go']).returncode:
            reason = 'Teststep could not build'
        else:
            result = call('events', [a.go, 'test', '-json', '-count=1', '-timeout=45m', '-parallel', str(a.parallel),
                                     '-run', '^(' + '|'.join(required) + ')$', './e2e'])
            for line in result.stdout.splitlines():
                event = json.loads(line)
                name = event.get('Test', '')
                action = event.get('Action')
                if action in ('fail', 'skip', 'pass') and ('/' not in name or action != 'pass'):
                    events.setdefault(name.split('/')[0], []).append(action)
            if result.returncode and not any('fail' in events.get(n, []) for n in required):
                reason = 'Go test failed outside a named assertion'
            if digest(binary) != expected:
                raise ValueError('Candidate changed')
    if source_hashes() != reviewed:
        raise ValueError('Go test sources changed during this run')
    rows = []
    for case in cases:
        name = case['id'][3:]
        terminal = events.get(name, [])
        status = 'blocked' if name not in required or reason else (
            'pass' if terminal == ['pass'] else 'blocked' if 'skip' in terminal and 'fail' not in terminal else 'fail')
        rows.append(dict(case_id=case['id'], group_id=case['group_id'], polarity=case['polarity'], gate_mocked=False,
                         evidence=logs, status=status, observed=reason or f'{name} on {os_name}: {terminal}'))
    report = dict(schema=SCHEMA, run_id='go-' + start.isoformat(), results=rows, suite_digest=identity,
                  platform=dict(os=os_name, arch=platform.machine()), started_at=start.isoformat(),
                  finished_at=datetime.now(timezone.utc).isoformat(),
                  candidate=dict(commit=a.candidate_commit, binary_sha256=expected))
    (out / 'results.json').write_text(json.dumps(report, indent=2) + '\n', encoding='utf8')
    return 1 if any(r['status']=='fail' for r in rows) else 2 if reason else 0


if __name__ == '__main__':
    p = argparse.ArgumentParser()
    for key in ('gate','out','go'):
        p.add_argument('--'+key, type=Path, required=key!='go')
    p.add_argument('--candidate-commit', required=True)
    p.add_argument('--parallel', type=int, default=2)
    p.add_argument('--native', action='store_true')
    sys.exit(run(p.parse_args()))
