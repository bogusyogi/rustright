"""Run one Gate qualification scope and verify all selected top-level journeys."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

from shard import inventory, partition, verify


def main():
    gate, lane = Path(sys.argv[1]).resolve(), sys.argv[2]
    home = Path(os.environ['RUNNER_TEMP']) / 'qualify-home'
    env = dict(os.environ, GATE_HOME=str(home))
    scope = 'unit' if lane == 'unit' else 'journeys'
    if scope == 'journeys':
        index, total = map(int, lane.split('/'))
        names = inventory('qualification-gate/src/e2e')
        selected = partition(names, index, total)
        env['GATE_QUALIFICATION_PATTERN'] = '^(' + '|'.join(selected) + ')$'
    workspace = 'qualification-gate-' + scope
    revision = os.environ['EXPECTED_SHA']
    start = time.monotonic()
    run = subprocess.run([str(gate), 'build', '.', '--commit', revision, '--workspace', workspace, '--json'],
                         env=env, capture_output=True)
    wall = round(time.monotonic() - start, 3)
    try:
        doc = json.loads(run.stdout)
    except ValueError:
        raise SystemExit(f'Gate returned no JSON for {workspace}, exit {run.returncode}')
    logs = '\n'.join(f.read_text(encoding='utf8', errors='replace') for f in sorted((home / 'jobs').glob('*/*.log')))
    checks = [(row.get('id'), row.get('status')) for row in doc.get('checks', []) if row.get('status') == 'fail']
    print(f'{revision} {workspace} {lane} in {wall}s, exit {run.returncode}, failed checks {checks}')
    if run.returncode:
        for line in logs.splitlines():
            if re.search(r'--- FAIL:|\.go:\d+:|panic:|timed out|^FAIL\b|^# \S+', line):
                print(line.strip()[:350])
        raise SystemExit(run.returncode)
    if doc.get('build', {}).get('workspaces', {}).get(workspace, {}).get('status') != 'pass':
        raise SystemExit('Gate did not report a passing workspace')
    if wall >= 600:
        raise SystemExit('Hosted scope reached the ten-minute limit')
    report = dict(revision=revision, tree=os.environ['EXPECTED_TREE'], lane=lane, wall_s=wall)
    if scope == 'journeys':
        report.update(verify(names, selected, logs))
        if any(v != 'PASS' for v in report['results_by_name'].values()):
            raise SystemExit('A journey failed or was skipped')
        print(f"{len(report['results_by_name'])} tests in shard, {report['eligible']} on this system")
    path = Path(os.environ['RUNNER_TEMP']) / 'qualification.json'
    path.write_text(json.dumps(report, indent=2) + '\n', encoding='utf8')


if __name__ == '__main__':
    main()
