"""Execute the revision's actual qualification command twice. Observe test side effects."""
import ast
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import tempfile

case = Path(__file__).stem
package = 'e2e' if case == 'H179a' else 'internal/probe'
win = os.name == 'nt'
base = os.environ.get('GATE_REPLAY_PROJECTS', 'D:/Claude' if win else '/Volumes/D/claude')
config = Path('.gate.toml').read_text(encoding='utf-8').split('[workspace.qualification-gate-src]',1)[1]
tests = ast.literal_eval('[' + config.split('tests = [',1)[1].split(']',1)[0] + ']')
cmd, = [s for s in tests if s.startswith('go test ') and shlex.split(s)[-1] in ('./...', './e2e' if package=='e2e' else './internal/...')]
with tempfile.TemporaryDirectory(dir=base, prefix="rrh-") as tmp, tempfile.TemporaryDirectory() as obs:
    root = Path(tmp)
    trace = Path(obs) / 'runs'
    module = root / 'qualification-gate/src'
    folder = module / package
    folder.mkdir(parents=True)
    (module/'go.mod').write_text('module sample\n\ngo 1.23\n')
    (module/'main.go').write_text('package main\nfunc main() {}\n')
    (folder/'effect_test.go').write_text('''package probe
import ("testing"; "os")
func TestEffect(t *testing.T) {
 f,err:=os.OpenFile(%s,os.O_APPEND|os.O_CREATE|os.O_WRONLY,0600)
 if err!=nil {t.Fatal(err)}
 if _,err=f.WriteString("ran\\n"); err!=nil {t.Fatal(err)}
 if err=f.Close(); err!=nil {t.Fatal(err)}
}
''' % json.dumps(str(trace)), encoding='utf-8')
    target = r'%GATE_TARGET_DIR%\gate.exe' if win else '$GATE_TARGET_DIR/gate'
    (root/'.gate.toml').write_text(f"""[workspace.qualification-gate-src]
toolchain = "go1.27.5"
build = ['go build -o "{target}" .']
tests = ['{cmd}', '{cmd}']
""")
    def git(*args):
        return subprocess.check_output(['git', *args], cwd=root, text=True).strip()
    git('init','-q')
    git('remote','add','origin',root.as_uri())
    git('add','-f','.')
    git('-c','user.name=Replay','-c','user.email=replay@example.invalid','commit','-qm','cache witness')
    run = subprocess.run(['gate','build','.', '--workspace','qualification-gate-src','--commit',git('rev-parse','HEAD')], cwd=root, text=True, stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
    print(run.stdout)
    run.check_returncode()
    first, second = [Path(s.strip()).read_text(encoding='utf-8') for s in re.findall(r'(?m)^qualification-gate-src test:[12] runs, log (.+)$',run.stdout)]
    print(first,second)
    effects = trace.read_text().splitlines()
    print('executions', effects)
    if effects == ['ran'] and '(cached)' in second and '(cached)' not in first:
        print(case + ': cached success hid second execution')
        raise SystemExit(1)
    if effects != ['ran','ran']:
        raise RuntimeError('unexpected invocation count')
