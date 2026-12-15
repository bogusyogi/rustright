"""Measure build inputs and independently reproduce both executable files."""
import json
import os
from pathlib import Path
import subprocess
import tempfile

from packlib import digest


def verify_build(root, out, commit, gate, standard, go):
    if not go or not standard:
        return False
    src = root.parents[1] / "qualification-gate/src"
    def read(*args):
        return subprocess.check_output(args, cwd=src, text=True, timeout=120).strip()
    if read('git','rev-parse','HEAD') != commit or read('git','status','--porcelain'):
        return False
    info = dict(commit=commit, tree=read('git','rev-parse','HEAD^{tree}'), go=read(go, 'version'), files={})
    with tempfile.TemporaryDirectory() as temp:
        for name, binary, pkg in [('gate',gate,'.'),('standard',standard,'./standard')]:
            metadata = read(go,'version','-m',binary)
            other = Path(temp) / (name + ('.exe' if os.name == 'nt' else ''))
            read(go,'build','-trimpath','-o',other,pkg)
            info['files'][name] = dict(metadata=metadata, sha256=digest(binary), rebuilt_sha256=digest(other))
    (out/'candidate-build.json').write_text(json.dumps(info,indent=2)+'\n',encoding='utf8')
    return all(f['sha256']==f['rebuilt_sha256'] and 'vcs.revision='+commit in f['metadata']
               and 'vcs.modified=false' in f['metadata'] for f in info['files'].values())
