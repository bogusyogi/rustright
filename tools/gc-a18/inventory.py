"""Time the same committed lookup fixture before & after decoding reuse."""
import json
import os
from pathlib import Path
import re
import subprocess
import time

root=Path(__file__).resolve().parents[2]
out=Path('evidence')
out.mkdir(exist_ok=True)
def git(*args):
    return subprocess.check_output(['git',*args],cwd=root,text=True).strip()

def collect(role):
    head=git('rev-parse','HEAD')
    home=Path(os.environ['RUNNER_TEMP'])/('inventory-'+role)
    cmd=[os.environ['PUBLISHED_GATE'],'build','.', '--commit',head,'--workspace','gc-a18-inventory','--json']
    start=time.monotonic()
    p=subprocess.run(cmd,cwd=root,env=dict(os.environ,GATE_HOME=str(home)),capture_output=True,timeout=590)
    doc=json.loads(p.stdout)
    logs='\n'.join(f.read_text(encoding='utf8',errors='replace') for f in (home/'jobs').glob('*/*.log'))
    evidence=dict(tree=git('rev-parse','HEAD:qualification-gate/src'),exit=p.returncode,
                  wall=round(time.monotonic()-start,3),status=doc.get('status'))
    evidence['rows']=[dict(lookups=int(n),paths=int(m),microseconds=int(s),allocations=int(a)) for n,m,s,a in re.findall(
        r'inventory lookups=(\d+) paths=(\d+) elapsed_us=(\d+) allocations_per_lookup=(\d+)',logs)]
    evidence['outcomes']=re.findall(r'(?m)^--- (\w+): (Test\w+) \(',logs)
    print(role,evidence,flush=True)
    (out/(role+'.json')).write_text(json.dumps(evidence,indent=2))
    if len(evidence['rows'])!=3 or dict((n,v) for v,n in evidence['outcomes'])!=dict(
            TestRepeatedCommitInventory='FAIL' if role=='before' else 'PASS', TestCommitDeploymentTarget='PASS'):
        for line in logs.splitlines():
            if re.search(r'\.go:\d+:|--- FAIL:|^# gate|panic:',line): print(line[:250])
        raise SystemExit('Did not observe both required regression results')
    if role=='before':
        if not p.returncode or 'cached inventory allocated' not in logs:
            raise SystemExit('Failed to reproduce historical allocation growth')
    elif p.returncode or doc.get('status')!='pass':
        raise SystemExit('Missing passing candidate receipt')

head=git('rev-parse','HEAD')
git('diff','--exit-code',os.environ['GATE_SOURCE'],'HEAD','--','qualification-gate/src')
git('restore','--staged','--worktree','--source',os.environ['GATE_BEFORE'],'--','qualification-gate/src/commit.go','qualification-gate/src/steps.go')
git('-c','user.name=Measurement','-c','user.email=bench@localhost','commit','-qm','Apply the same witness before the fix')
git('diff','--exit-code',os.environ['GATE_BEFORE'],'HEAD','--','qualification-gate/src')
collect('before')
git('switch','--detach',head)
collect('after')
