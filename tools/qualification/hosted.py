"""Require a successful, complete Gate workflow for the exact release checkout."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

REPO = 'bogusyogi/rustright'
WORKFLOW = 'consolidated-gate-qualification.yml'
SYSTEMS = {'ubuntu': 1, 'macos': 2, 'windows': 4}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def validate(revision, tree, jobs, reports):
    expected = set()
    for system, count in SYSTEMS.items():
        seen = set()
        eligible = set()
        for lane in ['unit'] + [f'{i + 1}/{count}' for i in range(count)]:
            key = f'qualification-{system}-latest-{lane.replace("/", "-")}'
            expected.add(key)
            job = f'Qualify ({system}-latest, {lane})'
            require(jobs.get(job) == 'success', f'No successful job for {job}')
            doc = reports.get(key, {})
            require((doc.get('revision'), doc.get('tree'), doc.get('lane')) == (revision, tree, lane),
                    f'Missing or mismatched receipt for {key}')
            require(0 < doc.get('wall_s', 0) < 600, f'Invalid duration for {key}')
            if lane == 'unit':
                continue
            results = doc.get('results_by_name') or {}
            require(results and set(results.values()) == {'PASS'}, f'Failed, empty or skipped tests in {key}')
            require(seen.isdisjoint(results), f'Repeated tests in {key}')
            seen.update(results)
            eligible.add(doc.get('eligible'))
        require(eligible == {len(seen)}, f'Incomplete platform coverage for {system}')
    require(set(reports) == expected, 'Unexpected qualification artifact')


def verify(revision):
    require(re.fullmatch('[0-9a-f]{40}', revision), 'Expected the full commit ID')
    root = Path(__file__).resolve().parents[2]
    def git(arg):
        return subprocess.check_output(['git', 'rev-parse', arg], cwd=root, text=True).strip()
    require(git('HEAD') == revision, 'Checkout changed before hosted verification')
    tree = git('HEAD^{tree}')
    def api(path):
        return json.loads(subprocess.check_output(['gh', 'api', f'repos/{REPO}/actions/{path}'], timeout=45))
    runs = api(f'workflows/{WORKFLOW}/runs?event=workflow_dispatch&head_sha={revision}&per_page=1')['workflow_runs']
    require(runs and runs[0]['head_sha'] == revision and runs[0]['conclusion'] == 'success'
            and runs[0]['path'] == '.github/workflows/' + WORKFLOW,
            'Run gate remote on this commit first. Its latest hosted qualification must pass.')
    run = runs[0]['id']
    rows = api(f'runs/{run}/jobs?per_page=100')['jobs']
    jobs = {job['name']: job['conclusion'] for job in rows if job['head_sha'] == revision}
    require(len(jobs) == len(rows), 'Duplicate jobs or wrong revision')
    with tempfile.TemporaryDirectory() as folder:
        subprocess.run(['gh', 'run', 'download', str(run), '-R', REPO, '--pattern', 'qualification-*',
                        '--dir', folder], check=True, timeout=90)
        reports = {p.parent.name: json.loads(p.read_text(encoding='utf8'))
                   for p in Path(folder).glob('*/qualification.json')}
        validate(revision, tree, jobs, reports)
    print(f'Gate {revision} qualified on Linux, macOS & Windows in https://github.com/{REPO}/actions/runs/{run}')


if __name__ == '__main__':
    verify(sys.argv[1] if len(sys.argv) > 1 else os.environ['GATE_COMMIT'])
