"""Only run the native test executables from this workflow's Linux build."""
import json
import os
from pathlib import Path
import subprocess
import sys

from bundle import hosted, require, unpack


def main():
    stamp = hosted()
    tmp = Path(os.environ['RUNNER_TEMP'])
    folder = tmp / 'test-programs'
    suffix = '.exe' if os.name == 'nt' else ''
    if sys.argv[1] == 'verify':
        product = unpack(tmp / 'inputs/bundle.zip', stamp, folder)
        version = json.loads(subprocess.check_output([product, 'version', '--json']))
        require(version['commit'] == stamp['revision'] and version['status'] == 'complete',
                'Wrong native product')
        (tmp / 'product-version').write_text(version['version'], encoding='utf8')
        return
    env = dict(os.environ, GATE_E2E_BINS=str(folder / 'helpers'))
    pattern = env.get('GATE_QUALIFICATION_PATTERN')
    args = ['-test.v', '-test.count=1', '-test.timeout=9m']
    if pattern:
        exe = folder / ('journeys' + suffix)
        subprocess.run([exe, '-test.list=.'], cwd='e2e', env=env, check=True)
        subprocess.run([exe, *args, '-test.run=' + pattern], cwd='e2e', env=env, check=True)
    else:
        wrapper = [sys.executable, '-B', str(Path(__file__).with_name('unit_parallel.py'))] if suffix else []
        subprocess.run([*wrapper, folder / ('unit' + suffix), *args], env=env, check=True)
        subprocess.run([folder / ('discover' + suffix), *args], cwd='internal/discover', env=env, check=True)


if __name__ == '__main__':
    main()
