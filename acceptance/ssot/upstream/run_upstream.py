#!/usr/bin/env python3
"""Run preserved, source-bound real-process Go journeys against the actual candidate.
The frozen tests survive a gate rewrite. Exact terminal phase IDs are reconciled;
missing/skipped phases and parent-only passes never count as passing assertions.
"""
import argparse,json,os,platform,subprocess,sys,time
from pathlib import Path
from datetime import datetime,timezone
ROOT=Path(__file__).resolve().parents[1];KIT=Path(__file__).with_name('testkit')
sys.path.insert(0,str(ROOT/'tools'))
from packlib import digest,suite_digest
TOP={'TestCommittedSourceAndClassA':'D01','TestGoQAIndependentAfterClassA':'E03','TestGoQAProducerIntegrity':'H03','TestRecoveryFailureRepairAndStatusContract':'F02','TestRecoveryCancellationQueueProgressAndRestart':'F03','TestEnforcementFloorAdmissionAndTamper':'C01','TestEnforcementLeaseAuthority':'B06','TestMixedStepSelectionAndArtifactReuse':'D04','TestMixedWorkspaceSetupInvalidation':'C06','TestNativeCargo':'D05'}
def now():return datetime.now(timezone.utc).isoformat()
def group(top,phase):
 for text,g in [('observed-helper','D07'),('observed_interval','J02'),('trim','D08'),('compile_lane','E03'),('occupied_build_lane','E03'),('floor','C01'),('pinned_policy','C01'),('pinned_program','C01'),('lease','B06'),('authority','B06'),('ci_only','I01'),('dispatch','I02'),('timeout','E05'),('fingerprint','D03'),('artifact','H03'),('producer-output','H03')]:
  if text in phase:return g
 return TOP[top]
def case_definitions():
 cases=[]
 for j in json.loads((KIT/'manifest.json').read_text())['journeys']:
  for phase in j['phases'] or ['']:
   name=j['name']+('/'+phase if phase else '');cid='UP-'+name.replace('/','--')
   negative=any(s in phase for s in ['refus','reject','fail','corrupted','deleted','killed','cancel','forged','tamper','no_lease','copied_live','cannot'])
   cases.append({'id':cid,'group_id':group(j['name'],phase),'polarity':'negative' if negative else 'positive','title':name,'setup':'Dependent phases reuse one real committed fixture/home; actual candidate executable and compiler caches are shared across journeys.','action':'Execute the frozen actual Go assertion '+name,'expected':'Every assertion in this named phase completes and its exact terminal action is pass.','oracle':'Independent Git tree, workload/probe ledger, OS-process observations, producer bytes and actual compiler outputs in upstream/testkit.','platforms':['linux','macos','windows'],'execution_kind':'native-journey' if j['lane']=='native' else 'engine-process-journey','implementation':{'status':'implemented','file':'upstream/run_upstream.py','function':'run','test_ids':[name],'test_source':'upstream/testkit'},'qualification_limit':'Only the exact phase. Product fixtures do not prove real application installation or hosted runs.','upstream_test':name,'upstream_lane':j['lane']})
 return cases

def run(a):
 out=Path(a.out).resolve();out.mkdir(parents=True,exist_ok=False);gate=Path(a.gate).resolve();start=now();t0=time.monotonic();sd=suite_digest(ROOT);gh=digest(gate);rows=[];cmds=[];term={};env=os.environ.copy();reason=''
 go=Path(a.go).resolve() if a.go else None;source=Path(a.source).resolve() if a.source else None
 frozen=json.loads(Path(__file__).with_name('snapshot.json').read_text())
 for f,h in frozen['files'].items():
  if not (KIT/f).is_file() or digest(KIT/f)!=h:reason='Frozen assertion source changed: '+f;break
 if not go or not go.is_file():reason='Actual Go toolchain is required.'
 if not source or not (source/'qualification-gate/src/go.mod').is_file():reason='Exact candidate source checkout is needed for the executable version-change control.'
 def call(name,argv,cwd,timeout=180):
  at=time.monotonic()
  try:p=subprocess.run(argv,cwd=cwd,env=env,capture_output=True,text=True,timeout=timeout);rc,stdout,stderr=p.returncode,p.stdout,p.stderr
  except subprocess.TimeoutExpired as e:rc=124;stdout=e.stdout.decode(errors='replace') if isinstance(e.stdout,bytes) else e.stdout or '';stderr=str(e)
  (out/(name+'.stdout.log')).write_text(stdout);(out/(name+'.stderr.log')).write_text(stderr)
  item={'argv':argv,'cwd':str(cwd),'exit_code':rc,'duration_seconds':round(time.monotonic()-at,3),'stdout':name+'.stdout.log','stderr':name+'.stderr.log'};cmds.append(item);(out/(name+'.json')).write_text(json.dumps(item,indent=2)+'\n')
  return rc,stdout,stderr
 if not reason:
  env.update(PATH=str(go.parent)+os.pathsep+env.get('PATH',''),GOTOOLCHAIN='local',GOPROXY='off',GOWORK='off')
  rc,s,e=call('go-cache',[str(go),'env','-json','GOCACHE','GOMODCACHE','GOVERSION'],KIT)
  if rc:reason='Actual Go cache discovery failed: '+e
  else:
   cache=json.loads(s);env.update({k:cache[k] for k in ['GOCACHE','GOMODCACHE']});env['RR_GO_VERSION']=cache['GOVERSION']
  rc,s,e=call('source-identity',['git','rev-parse','HEAD'],source)
  if rc or s.strip()!=a.candidate_commit:reason='Candidate source revision does not match selected executable source.'
  rc,s,e=call('source-clean',['git','status','--porcelain','--untracked-files=no'],source)
  if rc or s.strip():reason='Candidate source checkout is dirty.'
 if not reason:
  ext='.exe' if platform.system()=='Windows' else '';alt=out/('gate-version-control'+ext);probe=out/('probe'+ext)
  rc,s,e=call('build-version-control',[str(go),'build','-buildvcs=false','-ldflags=-X main.commit='+a.candidate_commit+' -X main.version=9.9.9','-o',str(alt),'.'],source/'qualification-gate/src')
  if rc:reason='Cannot build real version-change control: '+e[-2000:]
  if not reason:
   rc,s,e=call('build-probe',[str(go),'build','-buildvcs=false','-o',str(probe),'./cmd/probe'],KIT)
   if rc:reason='Independent probe failed to build: '+e[-2000:]
  if not reason:
   work=out/'work';work.mkdir();env.update(RR_RUN_DIR=str(work),RR_GATE_BIN=str(gate),RR_GATE_ALT_BIN=str(alt),RR_PROBE_BIN=str(probe),RR_GATE_SHA256=gh,RR_GATE_ALT_SHA256=digest(alt),RR_PROBE_SHA256=digest(probe),RR_LANES='all' if a.native else 'process')
   rc,stream,err=call('go-events',[str(go),'test','-json','-count=1','-p',str(a.parallel),'-parallel',str(a.parallel),'-timeout',str(a.timeout)+'s','.'],KIT,a.timeout+30)
   for line in stream.splitlines():
    try:x=json.loads(line)
    except ValueError:continue
    if x.get('Test') and x.get('Action') in ['pass','fail','skip']:
     name=x['Test'];term[name]=x if name not in term else {'Action':'fail','Output':'Duplicate terminal phase'}
 for c in case_definitions():
  if reason:s,o='blocked',reason
  elif c['upstream_lane']=='native' and not a.native:s,o='blocked','Native lane not selected; its actual executable assertion is included.'
  elif c['upstream_test'] in term:
   item=term[c['upstream_test']];s={'pass':'pass','fail':'fail','skip':'blocked'}[item['Action']];o='Actual Go terminal '+item['Action']+' for '+c['upstream_test']
  else:s,o='blocked','Named phase did not reach a terminal result. Parent success cannot substitute.'
  if (suite_digest(ROOT)!=sd or digest(gate)!=gh) and s=='pass':s,o='blocked','Suite or candidate changed during execution.'
  rows.append({'case_id':c['id'],'group_id':c['group_id'],'polarity':c['polarity'],'status':s,'reason':c['expected'],'observed':o,'scope':c['execution_kind'],'gate_mocked':False,'evidence':['go-events.stdout.log','go-events.stderr.log'] if (out/'go-events.stdout.log').is_file() else [],'details':{'exact_test':c['upstream_test'],'frozen_source_commit':frozen['source_commit']}})
 counts={s:sum(r['status']==s for r in rows) for s in ['pass','fail','blocked','not_run']}
 report={'schema':'rustright.acceptance-results/1','run_id':'upstream-'+start.replace(':',''),'scope':'frozen-real-process-journeys','candidate':{'commit':a.candidate_commit,'binary_sha256':gh},'platform':{'os':platform.system().lower(),'arch':platform.machine()},'suite_digest':sd,'started_at':start,'finished_at':now(),'duration_seconds':round(time.monotonic()-t0,3),'counts':counts,'results':rows,'commands':cmds,'full_qualification':False}
 (out/'results.json').write_text(json.dumps(report,indent=2)+'\n');print(json.dumps({'counts':counts,'report':str(out/'results.json'),'seconds':report['duration_seconds']}));return 1 if counts['fail'] else 2 if counts['blocked'] else 0

def main():
 p=argparse.ArgumentParser(description=__doc__)
 for n in ['gate','candidate-commit','out']:p.add_argument('--'+n,required=True)
 p.add_argument('--source');p.add_argument('--go');p.add_argument('--native',action='store_true');p.add_argument('--parallel',type=int,default=3);p.add_argument('--timeout',type=int,default=300);return run(p.parse_args())
if __name__=='__main__':raise SystemExit(main())
