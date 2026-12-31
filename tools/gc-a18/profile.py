"""Measure admission cost on an untouched RightKit checkout using the published Gate."""
from pathlib import Path
import collections, json, os, re, shutil, subprocess, tempfile, time

OUT=Path('evidence')
OUT.mkdir(exist_ok=True)
ROOT=Path(__file__).resolve().parents[2]
SRC='qualification-gate/src'
CASE=os.environ['CASE']
GATE=os.environ['PUBLISHED_GATE']
expected=['commitFiles','discoverPlan','parseConfig','openRun','select','planChecks',
          'planLint','workspaceContexts','workspacePlans','workspacePlansWarm','digest','reread']
def git(*args):
    return subprocess.check_output(['git',*args],cwd=ROOT,text=True).strip()
if os.environ.get('GITHUB_ACTIONS')!='true' or git('rev-parse','HEAD')!=os.environ['GITHUB_SHA'] or git('status','--porcelain'):
    raise SystemExit('Need clean hosted fixture')
git('diff','--exit-code',os.environ['GATE_SOURCE'],'HEAD','--',SRC)
files=[SRC+'/admission_profile129_test.go','tools/gc-a18/profile-input.json']
for src,dest in zip(['scan.go.txt',CASE+'.json'],files):
    if (ROOT/dest).exists():raise ValueError('Unexpected fixture collision')
    shutil.copyfile(Path(__file__).parent/src,ROOT/dest)
git('add','--',*files)
git('-c','user.name=Measurement','-c','user.email=measurement@localhost','commit','-qm','Add a test-only admission profile for the pinned RightKit tree')
if sorted(git('diff','--name-only','HEAD^','HEAD').splitlines())!=sorted(files):
    raise ValueError('Non-test source changed')
head=git('rev-parse','HEAD')
home=Path(tempfile.mkdtemp(dir=os.environ['RUNNER_TEMP'],prefix='profile-'))
t=time.monotonic()
proc=subprocess.run([GATE,'build','.', '--commit',head,'--workspace','gc-a18-profile','--json'],
                    cwd=ROOT,capture_output=True,env=dict(os.environ,GATE_HOME=str(home)),timeout=593)
wall=round(time.monotonic()-t,3)
doc=json.loads(proc.stdout)
logs='\n'.join(p.read_text(encoding='utf8', errors='replace') for p in (home/'jobs').glob('*/*.log'))
samples=[json.loads(line.split('MEASURE129 ',1)[1]) for line in logs.splitlines()
         if 'MEASURE129 {' in line]
top=[line.strip()[:200] for line in logs.splitlines() if re.match(r'^ *(?:[0-9.]+(?:[a-zA-Zµ]+)?) +[0-9.]+% +[0-9.]+%',line)]
r=dict(fixture=head,case=CASE,source=os.environ['GATE_SOURCE'],rightkit=os.environ['RK_SHA'],
       run=os.environ['GITHUB_RUN_ID'],exit=proc.returncode,status=doc.get('status'),wall_s=wall,
       profiles=samples,cpu=top)
(OUT/'profile.json').write_text(json.dumps(r,indent=2),encoding='utf8')
print(json.dumps(r),flush=True)
if (proc.returncode or doc.get('status')!='pass' or doc.get('commit')!=head or
        doc.get('tree')!=git('rev-parse','HEAD^{tree}') or
        '--- PASS: TestProfile129 (' not in logs or collections.Counter(x['phase'] for x in samples)!=collections.Counter(expected) or not top):
    for line in logs.splitlines():
        if re.search(r'--- (FAIL|SKIP):|\.go:\d+:|panic:|^FAIL\b|^# gate|^go:|pprof:',line):
            print(line[:240])
    raise SystemExit('Incomplete or failed profile')
