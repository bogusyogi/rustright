"""Require a successful, complete Gate workflow for the exact release checkout."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import zipfile

from bundle import ROOT, TARGETS, digest, unpack
from release_evidence import HEX64, checkout

REPO = 'bogusyogi/rustright'
WORKFLOW = 'consolidated-gate-qualification.yml'
SYSTEMS = {'ubuntu': 1, 'macos': 2, 'windows': 4}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def validate(revision, tree, jobs, reports, run, bundles, version, products):
    require(set(bundles) == set(products) == set(TARGETS), 'Incomplete native target set')
    for job in ['Attest qualified Gate', *(f'Build ({t})' for t in TARGETS)]:
        require(jobs.get(job) == 'success', f'No successful job for {job}')
    expected = set()
    for system, count in SYSTEMS.items():
        seen = set()
        target = reports.get(f'qualification-{system}-latest-unit', {}).get('target')
        prefix = 'linux' if system == 'ubuntu' else system
        require(target in bundles and target.startswith(prefix + '-') and
                (system == 'macos' or target.endswith('-x86_64')), f'Unexpected target for {system}')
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
            require((doc.get('run'), doc.get('attempt'), doc.get('target'), doc.get('bundle'),
                     doc.get('version'), doc.get('product')) ==
                    (str(run), '1', target, bundles[target], version, products[target]),
                    f'Wrong run, product or version for {key}')
            if lane == 'unit':
                require(doc.get('passed', 0) > 0, f'No unit results for {key}')
                continue
            results = doc.get('results_by_name') or {}
            require(results and set(results.values()) == {'PASS'}, f'Failed, empty or skipped tests in {key}')
            require(seen.isdisjoint(results), f'Repeated tests in {key}')
            seen.update(results)
            eligible.add(doc.get('eligible'))
        require(eligible == {len(seen)}, f'Incomplete platform coverage for {system}')
    require(set(reports) == expected, 'Unexpected qualification artifact')


def api(path):
    return json.loads(subprocess.check_output(['gh', 'api', f'repos/{REPO}/actions/{path}'], timeout=45))


def latest(revision, release):
    runs = api(f'workflows/{WORKFLOW}/runs?event=workflow_dispatch&head_sha={revision}&per_page=1')['workflow_runs']
    require(runs and runs[0]['head_sha'] == revision and runs[0]['conclusion'] == 'success'
            and runs[0]['run_attempt'] == 1 and (not release or runs[0]['head_branch'] == 'main')
            and runs[0]['path'] == '.github/workflows/' + WORKFLOW,
            'Dispatch a new gate remote for this commit. Its latest hosted qualification must pass.')
    return runs[0]['id']


def verify(revision, destination=None, version=None):
    tree = checkout(ROOT, revision)
    release = version is not None
    if not release:
        version = re.search(r'(?m)^var version = "([^"]+)"',
                            (ROOT / 'qualification-gate/src/cli.go').read_text()).group(1)
    run = latest(revision, release)
    rows = api(f'runs/{run}/jobs?per_page=100')['jobs']
    jobs = {j['name']: j['conclusion'] for j in rows if j['head_sha'] == revision
            and j['run_id'] == run and j['run_attempt'] == 1}
    require(len(jobs) == len(rows), 'Duplicate jobs or wrong revision or attempt')
    with tempfile.TemporaryDirectory() as tmp:
        folder = Path(tmp)
        subprocess.run(['gh', 'run', 'download', str(run), '-R', REPO, '--pattern', 'qualification-*',
                        '--pattern', 'release-*', '--dir', folder], check=True, timeout=600)
        reports = {p.parent.name: json.loads(p.read_text(encoding='utf8'))
                   for p in folder.glob('*/qualification.json')}
        paths = {target: folder / ('release-' + target) / (target + '.zip') for target in TARGETS}
        bundles, products = {}, {}
        for target, archive in paths.items():
            subprocess.run(['gh', 'attestation', 'verify', archive, '-R', REPO,
                            '--signer-workflow', f'{REPO}/.github/workflows/{WORKFLOW}',
                            '--source-digest', revision, '--signer-digest', revision,
                            '--deny-self-hosted-runners', *(['--source-ref', 'refs/heads/main'] if release else [])],
                           check=True, timeout=90)
            with zipfile.ZipFile(archive) as z:
                bundles[target] = json.loads(z.read('manifest.json'))['bundle']
                require(HEX64.fullmatch(bundles[target]), 'Missing test bundle digest')
            expected = dict(revision=revision, tree=tree, run=str(run), attempt='1', target=target)
            binary = unpack(archive, expected, (destination or folder) / target / 'bin', release_only=True)
            products[target] = digest(binary)
        validate(revision, tree, jobs, reports, run, bundles, version, products)
        require(latest(revision, release) == run and checkout(ROOT, revision) == tree, 'Qualification changed')
    print(f'Gate {revision} qualified on Linux, macOS & Windows in https://github.com/{REPO}/actions/runs/{run}')
    return dict(revision=revision, tree=tree, run=run, attempt=1, version=version, bundles=bundles,
                products=products, reports=reports)


if __name__ == '__main__':
    verify(sys.argv[1] if len(sys.argv) > 1 else os.environ['GATE_COMMIT'])
