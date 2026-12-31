"""Replay L304 in RightKit, the repository that owned the release preflight."""
from pathlib import Path
import argparse
import subprocess
import sys
import tempfile
import io
import zipfile

REVISIONS = {
    'broken':'0df3ea65f6217913bbcae6c8988968b8d74d8eeb',
    'fixed':'a807618ab6aae2a80b7840cfe23b353583b5835a',
    'reference':'63689591f6e60ebbeec040a84f2d8db75bb9becf',
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('rightkit', type=Path)
    args = parser.parse_args()
    for role, rev in REVISIONS.items():
        archive = subprocess.check_output(['git','-C',str(args.rightkit),'archive',
                                           '--format=zip',rev,'packages/release'])
        with tempfile.TemporaryDirectory() as root:
            with zipfile.ZipFile(io.BytesIO(archive)) as src:
                src.extractall(root)
            result = subprocess.run([sys.executable, str(Path(__file__).resolve().with_name('H125a.py'))],
                                    cwd=root, stdout=subprocess.PIPE, text=True,timeout=120)
            print(role,rev,result.returncode,result.stdout.strip(),flush=True)
            expected = 1 if role=='broken' else 0
            if result.returncode!=expected or ('H125a: ignored build output refused' in result.stdout)!=(role=='broken'):
                raise SystemExit('unexpected preflight result')


if __name__ == '__main__':
    main()
