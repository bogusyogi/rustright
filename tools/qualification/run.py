"""Run one Gate qualification scope and verify all selected top-level journeys."""
import json
import os
from pathlib import Path
import re
import subprocess
import shutil
import sys
import time

from bundle import ROOT, digest, hosted, release_input
from release_evidence import stored
from shard import inventory, partition, verify


def main():
    hosted(os.environ['EXPECTED_SHA'])
    sys.stdout.reconfigure(encoding='utf-8', errors='replace')
    gate, lane = Path(sys.argv[1]).resolve(), sys.argv[2]
    home = Path(os.environ['RUNNER_TEMP']) / 'qualify-home'
    env = dict(os.environ, GATE_HOME=str(home))
    env.pop('GATE_QUALIFICATION_PATTERN', None)
    if lane not in ('build', 'unit'):
        index, total = map(int, lane.split('/'))
        names = inventory('qualification-gate/src/e2e')
        selected = partition(names, index, total)
        env['GATE_QUALIFICATION_PATTERN'] = '^(' + '|'.join(selected) + ')$'
    building = lane == 'build'
    workspace = 'gate-release-natives' if building else 'qualification-gate-src'
    revision = os.environ['EXPECTED_SHA']
    start = time.monotonic()
    run = subprocess.run([str(gate), 'build', '.', '--commit', revision, '--workspace', workspace, '--json'],
                         env=env, capture_output=True)
    wall = round(time.monotonic() - start, 3)
    try:
        doc = json.loads(run.stdout)
    except ValueError:
        print(run.stderr.decode(errors='replace')[-1500:])
        raise SystemExit(f'Gate returned no JSON for {workspace}, exit {run.returncode}')
    logs = '\n'.join(f.read_text(encoding='utf8', errors='replace') for f in sorted((home / 'jobs').glob('*/*.log')))
    checks = [(row.get('id'), row.get('status')) for row in doc.get('checks', []) if row.get('status') == 'fail']
    print(f'{revision} {workspace} {lane} in {wall}s, exit {run.returncode}, failed checks {checks}')
    if run.returncode:
        print(run.stderr.decode(errors='replace')[-1000:])
        print(logs[-1800:])
        # A failed fixture can print a pretty-printed Gate answer. A source
        # location ending in "{" alone loses the refusal that explains it.
        # Limit continuation to diagnostic fields, never the entire object.
        remaining = 0
        for line in logs.splitlines():
            if re.search(r'--- FAIL:|\.go:\d+:|panic:|timed out|^FAIL\b|^# \S+', line):
                print(line.strip()[:350])
                remaining = 12 if line.rstrip().endswith('{') else 0
            elif remaining:
                remaining -= 1
                if line.strip() == '}':
                    remaining = 0
                elif re.match(r'\s*"(?:error|reason|status|conclusion)"\s*:', line):
                    print('  ' + line.strip()[:350])
        raise SystemExit(run.returncode)
    if doc.get('build', {}).get('workspaces', {}).get(workspace, {}).get('status') != 'pass':
        raise SystemExit('Gate did not report a passing workspace')
    if wall >= 600:
        raise SystemExit('Hosted scope reached the ten-minute limit')
    target = env['GATE_RELEASE_TARGET']
    if building:
        sealed = stored(gate, home, ROOT, revision, workspace, target)
        shutil.copyfile(sealed['bundle.zip'], home.parent / 'bundle.zip')
        release_input(sealed['bundle.zip'], home.parent / (target + '.zip'))
        for line in logs.splitlines():
            if line.startswith(target + ' retained '):
                print(line)
        return
    report = dict(revision=revision, tree=env['EXPECTED_TREE'], lane=lane, wall_s=wall,
                  run=env['GITHUB_RUN_ID'], attempt=env['GITHUB_RUN_ATTEMPT'], target=target,
                  bundle=digest(home.parent / 'inputs/bundle.zip'))
    report['product'] = digest(home.parent / 'test-programs' / ('gate.exe' if os.name == 'nt' else 'gate'))
    report['version'] = (home.parent / 'product-version').read_text(encoding='utf8')
    if lane == 'unit':
        report['passed'] = len(re.findall(r'(?m)^--- PASS: ', logs))
        report['skipped'] = re.findall(r'(?m)^--- SKIP: (\w+) ', logs)
        print(f"Unit tests passed {report['passed']}, skipped {report['skipped']}")
        if not report['passed']:
            raise SystemExit('No unit tests passed')
    else:
        report.update(verify(names, selected, logs))
        if any(v != 'PASS' for v in report['results_by_name'].values()):
            raise SystemExit('A journey failed or was skipped')
        print(f"{len(report['results_by_name'])} tests in shard, {report['eligible']} on this system")
    path = Path(os.environ['RUNNER_TEMP']) / 'qualification.json'
    path.write_text(json.dumps(report, indent=2) + '\n', encoding='utf8')


if __name__ == '__main__':
    main()
