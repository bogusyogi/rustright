"""Run one named behavioral check in a Legion revision snapshot."""
import hashlib
import json
from pathlib import Path
import re
import shutil
import sys
import tempfile

from replay import BASE, DIAGNOSTICS, HERE, MODULE, command, gate


def select(key):
    folder = HERE / 'behavior'
    index = json.loads((folder/'variants.json').read_text(encoding='utf-8'))[key]
    # Only choose an API-compatible fixture. This lookup cannot award a pass or failure.
    for variant in index['older']:
        file = Path(variant['path'])
        digest = hashlib.sha256(file.read_bytes()).hexdigest() if file.exists() else None
        if digest == variant['sha256']:
            return folder / variant['probe']
    return folder / index['default']


def run(key, path):
    if path.suffix == '.py':
        code, output = command([sys.executable, str(path)], Path.cwd(), 840)
        if code == 0 or (code == 1 and key + ':' in output and 'Traceback (' not in output):
            return code
        raise RuntimeError('Fixture failed before assertion')
    with tempfile.TemporaryDirectory(dir=BASE, prefix='rrh-') as temp:
        root = Path(temp)
        shutil.copytree(MODULE, root / MODULE)
        code, _, job, log = gate(root, [(key, path)])
        print('Gate job', job)
        if not job or 'panic: test timed out' in log:
            raise RuntimeError('Incomplete test')
        journey = path.suffix == '.journey'
        name = re.escape(path.read_text().strip()) if journey else 'Test' + key
        if code == 0 and re.search(r'(?m)^ *--- PASS: ' + name + r' \(', log):
            return 0
        if code == 1:
            if key in ('H113a','H136','H121a') and '[build failed]' in log and re.search(DIAGNOSTICS[key],log):
                return 1
            if (journey and re.search(r'(?m)^ +--- FAIL: ' + name + r' \(',log)
                    and key in DIAGNOSTICS and re.search(DIAGNOSTICS[key],log)):
                return 1
            if (re.search(r'(?m)^--- FAIL: ' + name + r' \(', log)
                    and re.search(r'(?m)^\s*history_'+key.lower()+r'_test[.]go:\d+: [^\n]*?(?<!\w)'+key+':',log)):
                return 1
        raise RuntimeError('Expected named outcome missing')


if __name__ == '__main__':
    _, key, test, dest = sys.argv
    if test != 'behavior_' + key:
        raise ValueError(test)
    status = run(key, select(key))
    reason = key + (' behavior failed' if status else ' behavior passed')
    Path(dest).write_text(json.dumps(dict(schema=1,case=key,test=test,
        status='fail' if status else 'pass',reason=reason)),encoding='utf-8')
    sys.exit(status)
