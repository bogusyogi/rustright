"""Linux-only Gate step. Reproduce the retained release and build one target."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import zipfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE.parent))
from release_evidence import TARGETS, binary_target, digest, git, require

WORKFLOW = 'bogusyogi/rustright/.github/workflows/consolidated-gate-qualification.yml@'
REFERENCE = json.loads((HERE / 'retained-0.6.45.json').read_text())


def hosted(revision=None):
    e = os.environ
    require(e.get('GITHUB_ACTIONS') == 'true' and e.get('RUNNER_ENVIRONMENT') == 'github-hosted'
            and e.get('GITHUB_REPOSITORY') == 'bogusyogi/rustright'
            and e.get('GITHUB_WORKFLOW_REF', '').startswith(WORKFLOW)
            and Path(e['GITHUB_WORKSPACE']).resolve() == ROOT and e['GITHUB_RUN_ATTEMPT'] == '1'
            and e['GITHUB_SHA'] == (revision or e['GATE_COMMIT']) == git(ROOT, 'rev-parse', 'HEAD')
            and e['EXPECTED_TREE'] == git(ROOT, 'rev-parse', 'HEAD^{tree}'),
            'RustRight builds and tests only in hosted CI. Use gate remote.')
    return dict(revision=e['GITHUB_SHA'], tree=e['EXPECTED_TREE'], run=e['GITHUB_RUN_ID'],
                attempt=e['GITHUB_RUN_ATTEMPT'], target=e['GATE_RELEASE_TARGET'])


def build():
    stamp = hosted()
    target = stamp['target']
    require(sys.platform == 'linux' and target in TARGETS and os.environ['CGO_ENABLED'] == '0',
            'Expected a Linux Gate cross-build')
    system, arch = target.split('-')
    goos = 'darwin' if system == 'macos' else system
    env = dict(os.environ, GOOS=goos, GOARCH='amd64' if arch == 'x86_64' else arch)
    src = ROOT / 'qualification-gate/src'
    output = Path(os.environ['GATE_TARGET_DIR']) / 'bundle.zip'
    with tempfile.TemporaryDirectory() as tmp:
        base = Path(tmp)
        original = base / 'original'
        original.mkdir()
        sha = REFERENCE['commit']
        # Rebuild the old source with its original stamp, never the new SHA.
        archive = base / 'original.tar'
        subprocess.run(['git', 'archive', '-o', archive, sha, 'qualification-gate/src',
                        'qualification-gate/release'], cwd=ROOT, check=True)
        subprocess.run(['tar', '-xf', archive, '-C', original], check=True)
        subprocess.run(['sh', 'build.sh', sha], cwd=original / 'qualification-gate/release',
                       env=dict(env, GATE_TARGET_DIR=str(original)), check=True)
        stamp['retained'] = digest(original / 'gate')
        print(target, 'retained', stamp['retained'], flush=True)
        require(stamp['retained'] == REFERENCE['sha256'][target], 'Retained binary differs')

        out = base / 'products'
        out.mkdir()
        subprocess.run(['sh', 'build.sh', stamp['revision']], cwd=src.parent / 'release',
                       env=dict(env, GATE_TARGET_DIR=str(out)), check=True)
        binary_target(out / 'gate', target, stamp['revision'])
        def go(*args):
            subprocess.run(['go', *args], cwd=src, env=env, check=True)
        go('vet', '-tags=gate_hosted', './...')
        for name, package in [('unit', '.'), ('discover', './internal/discover'), ('journeys', './e2e')]:
            go('test', '-tags=gate_hosted', '-c', '-buildvcs=false', '-o', out / name, package)
        for name, flags in [('fixture', ''), ('alternate', ' -X main.version=9.9.9')]:
            go('build', '-tags=gate_hosted', '-buildvcs=false', '-ldflags', '-X main.reposRoot=any' + flags,
               '-o', out / name, '.')
        go('build', '-buildvcs=false', '-tags=gate_hosted,gate_rooted_fixture', '-o', out / 'rooted', '.')
        priority = 'windows' if goos == 'windows' else 'unix'
        go('build', '-buildvcs=false', '-o', out / 'teststep', 'e2e/testdata/teststep/main.go',
           f'e2e/testdata/teststep/priority_{priority}.go')
        stamp['files'] = {p.name: digest(p) for p in out.iterdir()}
        with zipfile.ZipFile(output, 'w', zipfile.ZIP_DEFLATED, compresslevel=1) as z:
            z.writestr('manifest.json', json.dumps(stamp, sort_keys=True))
            for name in stamp['files']:
                z.write(out / name, name)


def release_input(bundle, output):
    """Export only the product & proof. Keep test executables on hosted runners."""
    with zipfile.ZipFile(bundle) as source, zipfile.ZipFile(output, 'x', zipfile.ZIP_DEFLATED) as z:
        stamp = json.loads(source.read('manifest.json'))
        stamp['bundle'] = digest(bundle)
        z.writestr('manifest.json', json.dumps(stamp, sort_keys=True))
        z.writestr('gate', source.read('gate'))


def unpack(path, expected, dest, release_only=False):
    with zipfile.ZipFile(path) as z:
        stamp = json.loads(z.read('manifest.json'))
        require(all(stamp[k] == v for k, v in expected.items()), 'Stale CI bundle')
        target = expected['target']
        require(stamp['retained'] == REFERENCE['sha256'][target], 'Wrong retained binary')
        files = stamp['files']
        names = ['gate'] if release_only else list(files)
        require(set(files) == {'gate', 'unit', 'discover', 'journeys', 'fixture', 'alternate', 'rooted', 'teststep'}
                and sorted(z.namelist()) == sorted([*names, 'manifest.json']), 'Unexpected bundle inventory')
        suffix = '.exe' if target.startswith('windows') else ''
        for name in names:
            relative = {'fixture': 'helpers/gate', 'alternate': 'helpers/gate-alt',
                        'rooted': 'helpers/gate-rooted', 'teststep': 'helpers/teststep'}.get(name, name)
            p = dest / (relative + suffix)
            p.parent.mkdir(parents=True, exist_ok=True)
            with z.open(name) as source, p.open('xb') as out:
                shutil.copyfileobj(source, out)
            require(digest(p) == files[name], f'Changed {name} in bundle')
            p.chmod(0o755)
        binary = dest / ('gate' + suffix)
        binary_target(binary, target, stamp['revision'])
        return binary


if __name__ == '__main__':
    build()
