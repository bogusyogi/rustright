"""Run the current native witnesses in a disposable GitHub checkout through Gate."""
from collections import Counter
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time

MODULE = Path('qualification-gate/src')
HISTORY = Path('tools/history190')


def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()


def stage():
    if os.environ.get('GITHUB_ACTIONS') != 'true' or git('rev-parse', 'HEAD') != os.environ['GITHUB_SHA']:
        raise SystemExit('Need an isolated hosted checkout of the requested revision')
    if git('status', '--porcelain'):
        raise SystemExit('Expected a clean checkout')
    for script in ['check.py', 'behavior_check.py']:
        subprocess.run([sys.executable, '-B', HISTORY / script, '--stage'], check=True)
    files = [Path(p) for p in git('ls-files', '--others', '--exclude-standard').splitlines()]
    expected = {}
    for path in files:
        if path.parent not in (MODULE, MODULE / 'internal/discover', MODULE / 'e2e'):
            raise ValueError(f'Unexpected fixture directory {path}')
        if not re.fullmatch(r'(?:behavior|history)_h[0-9]+[a-z0-9]*_test\.go', path.name):
            raise ValueError(f'Unexpected injected source {path}')
        names = re.findall(r'(?m)^func (TestH\w+)\(', path.read_text(encoding='utf8'))
        # The parent starts this intentionally failing child & verifies its output.
        if 'TestH182aChild' in names and 'TestH182a' in names:
            names.remove('TestH182aChild')
        if len(names) != 1 or names[0] in expected:
            raise ValueError(f'Expected one distinct entry point for {path}, got {names}')
        expected[names[0]] = path.parent == MODULE / 'e2e'
    if not {'TestH153', 'TestH347', 'TestH182a'} <= expected.keys():
        raise ValueError('Required history witnesses missing')
    git('diff', '--exit-code')
    git('diff', '--cached', '--exit-code')
    git('add', '--', *map(str, files))
    git('-c', 'user.name=Qualification', '-c', 'user.email=qualification@localhost',
        'commit', '-qm', 'Stage only the selected immutable and current Go witnesses')
    if set(git('diff', '--name-only', 'HEAD^', 'HEAD').splitlines()) != {f.as_posix() for f in files}:
        raise ValueError('Staged source differs outside the injected witnesses')
    return expected


def lane(name, e2e):
    if name == 'TestH153':
        return 'wait'
    return 'journeys' if e2e else 'unit'


def main():
    gate, scope = sys.argv[1:]
    selected = sorted(n for n, journey in stage().items() if lane(n, journey) == scope)
    if not selected:
        raise ValueError('Empty selection')
    temp = Path(os.environ['RUNNER_TEMP']).resolve(strict=True)
    home = Path(tempfile.mkdtemp(prefix='history-', dir=temp))
    revision = git('rev-parse', 'HEAD')
    env = dict(os.environ, GATE_HOME=str(home), GATE_QUALIFICATION_PATTERN='^('+'|'.join(selected)+')$')
    options = {}
    if sys.platform == 'win32':
        # The native Git path uses long names. The runner can hand Go an
        # 8.3 user alias instead. Keep aliases under test in H144 & H152.
        env.update(TMP=str(temp), TEMP=str(temp))
        # Priority witnesses start from a normal caller, as on the Dell.
        options['creationflags'] = subprocess.NORMAL_PRIORITY_CLASS
    elif sys.platform == 'darwin':
        # Git resolves /var to /private/var. Fixture records must use the
        # same root. Hosted Apple runners also start at nice -10.
        env['TMPDIR'] = str(temp)
        if os.getpriority(os.PRIO_PROCESS, 0) < 0:
            os.setpriority(os.PRIO_PROCESS, 0, 0)
    workspace = 'qualification-gate-history'
    start = time.monotonic()
    result = subprocess.run([gate, 'build', '.', '--commit', revision, '--workspace', workspace, '--json'],
                            env=env, capture_output=True, **options)
    wall = round(time.monotonic() - start, 3)
    logs = '\n'.join(p.read_text(encoding='utf8', errors='replace') for p in sorted((home/'jobs').glob('*/*.log')))
    rows = re.findall(r'(?m)^--- (PASS|FAIL|SKIP): (TestH\w+) \(', logs)
    skipped = [name for status, name in rows if status == 'SKIP']
    failed = [name for status, name in rows if status == 'FAIL']
    report = dict(commit=os.environ['GITHUB_SHA'], fixture_commit=revision, scope=scope, wall_s=wall,
                  selected=selected, results={name: status for status, name in rows}, exit=result.returncode)
    (Path(os.environ['RUNNER_TEMP'])/'history.json').write_text(json.dumps(report, indent=2), encoding='utf8')
    print(f"{scope} {wall}s, {len(selected)} selected, {len(rows)} reported, skipped {skipped}, failed {failed}")
    if result.returncode:
        for line in logs.splitlines():
            if re.search(r'--- FAIL:|\.go:\d+:|panic:|timed out|^FAIL\b|^# \S+', line) and 'TIME Test' not in line:
                print(line.strip()[:320])
        raise SystemExit(result.returncode)
    doc = json.loads(result.stdout)
    if (doc.get('commit') != revision or doc.get('tree') != git('rev-parse', 'HEAD^{tree}') or
            doc.get('status') != 'pass' or doc['build']['workspaces'][workspace]['status'] != 'pass' or wall >= 600):
        raise ValueError('Missing or invalid Gate receipt')
    if failed or Counter(name for _, name in rows) != Counter(selected):
        raise ValueError('Failed, omitted, duplicated or unexpected history case')
    # An Apple hosted runner has no /Volumes/D. The fixed disk must be verified
    # separately on the physical Mac. Never turn a skip into a recorded pass.
    if skipped and not (sys.platform == 'darwin' and skipped == ['TestH149'] and not Path('/Volumes/D').exists()):
        raise ValueError('Required fixture skipped')


if __name__ == '__main__':
    main()
