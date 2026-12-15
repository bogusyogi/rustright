#!/usr/bin/env python3
"""Real gate four-route journey; only external GitHub is controlled."""
import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import time
from types import SimpleNamespace
import uuid

ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'suite'));sys.path.insert(0,str(ROOT))
from harness import Rig,require,sha256,utcnow,Blocked
from tools.packlib import suite_digest

PAIRS=[
 ('local-cold','I01','Inject actual Go QA before dispatch on a cold request and catch it independently',['L174','L198']),
 ('local-warm','I01','Inject actual Go QA before dispatch on a warm request and catch it independently',['L174','L198']),
 ('private-local','I01','Private app runs locally and refuses hosted work before expensive steps',['L80','L198']),
 ('busy-lane','I01','An unrelated compile owner cannot delay ci-only; detect a waiting launcher',['L74','L174']),
 ('cold-ci-only','I01','Cold ci-only dispatches with zero local producers or Go QA; failed preflight refuses dispatch',['L174','L198']),
 ('warm-ci-only','I01','Warm ci-only still executes no local producers or Go QA; private route refuses before work',['L174','L198']),
 ('local-ci','I01','CI completes required local work before dispatch; failed Go QA prevents dispatch',['L161','L201']),
 ('public-guard','I01','Public CI is startable; private CI refuses before expensive local work',['L80','L198']),
 ('source-binding','I02','Dispatch binds exact source/tree/request; absent remote source refuses before local work',['L174','L191']),
 ('duplicate-request','I02','Repeated dispatch reuses its request; uncertain transport never causes duplicate dispatch',['L174']),
 ('run-attempt','I02','Real request binds returned run and attempt; missing run ID remains pending',['L174','L208']),
 ('whole-repository','B05','Whole-repository dispatch works; scoped CI is refused rather than silently widened',['L170','L204']),
]

def case_definitions():
 out=[]
 for name,gid,title,ids in PAIRS:
  for pol in ('positive','negative'):
   out.append({'id':'TRANSPORT-'+name+('-P' if pol=='positive' else '-N'),'group_id':gid,'family_id':'T8','polarity':pol,
    'title':title+(' — valid control' if pol=='positive' else ' — deliberate fault'),
    'action':'Execute the actual candidate CLI with a real producer and real Go test; control only the external GitHub API response.',
    'expected':'Observe the named route/dispatch behavior through independent local and transport ledgers. Never call a controlled dispatch a hosted pass.',
    'oracle':'Actual process/file witnesses, Go invocation ledger, source Git IDs, emitted dispatch fields and create-only run/attempt binding.',
    'setup':'One warm stateful route journey; compile observer once. No live GitHub mutation.',
    'platforms':['windows','macos','linux'],'execution_kind':'transport-contract','record_ids':ids,
    'implementation':{'status':'implemented','file':'transport/run_transport.py','function':'journey_routes','test_ids':['TRANSPORT-'+name+('-P' if pol=='positive' else '-N')],'binding_scope':'Actual current gate route behavior with controlled external transport; no hosted conclusion.'},
    'paired_case_id':'TRANSPORT-'+name+('-N' if pol=='positive' else '-P'),'evidence_status':'not_run'})
 return out

class Run:
 def __init__(self,args):
  self.args=args;self.root=Path(args.out).resolve();self.root.mkdir(parents=True,exist_ok=False)
  self.gate=Path(args.gate).resolve();self.go=str(Path(args.go).resolve()) if args.go else None
  self.workload=ROOT/'suite'/'workload.py';self.rows=[];self.native=False
  self.initial_digest=sha256(self.gate);self.initial_suite=suite_digest(ROOT);self.started=utcnow()
  self.go_env={};self.go_version='';self.helper=None;self.setup_error=''
  if not self.go:
   self.setup_error='Real Go toolchain is required for the delegating observer and actual Go QA; no --go was supplied'
   (self.root/'setup-error.txt').write_text(self.setup_error);return
  p=subprocess.run([self.go,'env','-json','GOVERSION','GOCACHE','GOMODCACHE'],capture_output=True,text=True,timeout=20)
  require(p.returncode==0,'--go is not a usable real Go compiler: '+p.stderr)
  self.go_env=json.loads(p.stdout);self.go_version=self.go_env['GOVERSION']
  self.helper=self.root/('observer.exe' if os.name=='nt' else 'observer')
  env=os.environ.copy();env['GOTOOLCHAIN']='local';env['GOPROXY']='off';env['GOFLAGS']='-p=2'
  p=subprocess.run([self.go,'build','-o',str(self.helper),str(ROOT/'transport'/'observer.go')],env=env,capture_output=True,text=True,timeout=90)
  (self.root/'observer-build.log').write_text(p.stdout+p.stderr)
  require(p.returncode==0,'Observer build failed: '+p.stderr)
 def case(self,r,name,pol,fn):
  cid='TRANSPORT-'+name+('-P' if pol=='positive' else '-N');r.current_evidence=[]
  start=time.monotonic()
  if pol=='negative' and not any(x['case_id']=='TRANSPORT-'+name+'-P' and x['status']=='pass' for x in self.rows):
   status,observed='blocked','Equivalent valid control did not pass'
  else:
   try:observed=fn();status='pass'
   except Blocked as e:observed=str(e);status='blocked'
   except Exception as e:observed=type(e).__name__+': '+str(e);status='fail'
   finally:
    # Restore only the controlled external transport after every attempted
    # phase. A real refusal defect must not contaminate later independent
    # assertions by leaving the fixture accidentally private or unavailable.
    mode(r,'public')
  evidence=list(dict.fromkeys(r.current_evidence+[str(r.ledger.relative_to(self.root))]))
  for key in ('RR_GH_LEDGER','RR_GO_LEDGER','RR_QA_WITNESS'):
   p=Path(r.env[key]);
   if p.exists():evidence.append(str(p.relative_to(self.root)))
  row={'case_id':cid,'polarity':pol,'status':status,'observed':observed,'evidence':evidence,
    'duration_seconds':time.monotonic()-start,'scope':'transport-contract','transport_mocked':True,'gate_mocked':False,'hosted_qualification':False}
  self.rows.append(row);print(cid,status,flush=True)
 def finish(self):
  if sha256(self.gate)!=self.initial_digest or suite_digest(ROOT)!=self.initial_suite:
   for r in self.rows:
    if r['status']=='pass':r['status']='fail';r['observed']='Candidate or suite changed during the run'
  seen={x['case_id'] for x in self.rows}
  for c in case_definitions():
   if c['id'] not in seen:self.rows.append({'case_id':c['id'],'polarity':c['polarity'],'status':'blocked','observed':self.setup_error or 'Earlier journey setup did not reach this control','evidence':['setup-error.txt'] if (self.root/'setup-error.txt').exists() else [],'scope':'transport-contract','transport_mocked':True,'gate_mocked':False})
  counts={s:sum(x['status']==s for x in self.rows) for s in ('pass','fail','blocked','not_run')}
  report={'schema':'rustright.acceptance-results/1','run_id':'transport-'+str(uuid.uuid4()),'suite_digest':self.initial_suite,
   'candidate':{'binary_sha256':self.initial_digest,'commit':self.args.candidate_commit,'binary_path':str(self.gate),'source_binding':'Caller-asserted commit; candidate binary bytes independently measured'},
   'platform':{'os':platform.system().lower(),'arch':platform.machine()},'started_at':self.started,'finished_at':utcnow(),
   'counts':counts,'scope':'transport-contract','transport_mocked':True,'gate_mocked':False,'full_qualification':False,
   'results':self.rows,'observer_sha256':sha256(self.helper) if self.helper and self.helper.is_file() else None,'go_toolchain':self.go_env}
  (self.root/'results.json').write_text(json.dumps(report,indent=2)+'\n');print(json.dumps(counts));return 1 if counts['fail'] or counts['blocked'] else 0

def rows(path):
 p=Path(path);return [json.loads(x) for x in p.read_text().splitlines() if x] if p.exists() else []
def ghrows(r):return rows(r.env['RR_GH_LEDGER'])
def mutation_calls(r):return [x for x in ghrows(r) if 'POST' in x['args']]
def dispatch_calls(r):return [x for x in ghrows(r) if any('/dispatches' in a for a in x['args'])]
def gowork(r):return [x for x in rows(r.env['RR_GO_LEDGER']) if any(a in ('test','build','run','install','tool') for a in x['args'])]
def snapshot(r):return (r.count('route-build'),r.count('route-tests'),len(rows(r.env['RR_QA_WITNESS'])),len(gowork(r)))
def no_local(r,before,answer):
 require(snapshot(r)==before,'Route performed local producer/test/Go work: '+str((before,snapshot(r))))
 require(not answer.value.get('jobs') and not answer.value.get('results') and not answer.value.get('go_qa'),'Route admitted local jobs or Go QA')
def mode(r,value):Path(r.env['RR_GH_MODE']).write_text(value)
def new_commit(r,label):r.write('request-marker.txt',label+'\n');return r.commit(label)

WORKFLOW='''name: route-fixture
run-name: fixture ${{ inputs.request_id }}
on:
  workflow_dispatch:
    inputs:
      expected_sha:
        required: true
      expected_tree:
        required: true
      request_id:
        required: true
jobs:
  accept:
    runs-on: ubuntu-latest
    timeout-minutes: 1
    steps:
      - run: true
'''

def assert_binding(r,ans,start):
 require(ans.code==0 and ans.value.get('final')=='dispatched','Dispatch was not the expected non-hosted terminal state: '+ans.text)
 d=ans.value.get('dispatch',{});sha=r.git('rev-parse','HEAD');tree=r.git('rev-parse','HEAD^{tree}')
 require(d.get('commit')==sha and d.get('tree')==tree and d.get('workflow_run_id')==27100000001,'Dispatch lost source or returned run identity')
 request=d.get('run_id');require(bool(request),'Missing request identity')
 calls=ghrows(r)[start:];posts=[x for x in calls if any('/dispatches' in a for a in x['args'])]
 if not d.get('reused'):
  require(len(posts)==1,'Expected one dispatch')
  for field in ('inputs[expected_sha]='+sha,'inputs[expected_tree]='+tree,'inputs[request_id]='+request,'ref=main'):
   require(field in posts[0]['args'],'Dispatch omitted '+field)
  bindings=[x for x in calls if 'repos/example/fixture/git/commits' in x['args']]
  require(len(bindings)==1,'Missing create-only binding commit')
  text=next((a[len('message='):] for a in bindings[0]['args'] if a.startswith('message=')),'')
  b=json.loads(text);require(b.get('sha')==sha and b.get('tree')==tree and b.get('request_id')==request and b.get('run')=={'id':27100000001,'attempt':1},'Binding source/run/attempt differs: '+str(b))
  refs=[x for x in calls if 'repos/example/fixture/git/refs' in x['args']]
  require(len(refs)==1 and 'ref=refs/rightkit-gate-starts/'+request in refs[0]['args'],'Wrong create-only binding ref')
 return {'source':sha,'tree':tree,'request_id':request,'workflow_run_id':27100000001,'attempt':1,'final':'dispatched','hosted_pass':False}

def journey_routes(run):
 r=Rig(run,'four-routes')
 try:
  bindir=r.root/'observed-tools';bindir.mkdir();ext='.exe' if os.name=='nt' else ''
  for name in ('gh','go'):shutil.copy2(run.helper,bindir/(name+ext))
  r.env['PATH']=str(bindir)+os.pathsep+r.env['PATH']
  r.env.update({'RR_GH_LEDGER':str(r.root/'github.jsonl'),'RR_GH_SLUG':'example/fixture','RR_GH_MODE':str(r.root/'gh-mode'),
    'RR_GO_LEDGER':str(r.root/'go.jsonl'),'RR_REAL_GO':run.go,'RR_QA_WITNESS':str(r.root/'go-tests.jsonl')})
  mode(r,'public');r.git('remote','add','origin','https://github.com/example/fixture.git')
  r.write('policy.txt','PASS\n');r.write('app/input.txt','route-product-v1\n');r.write('app/tests.txt','PASS\n')
  r.write('.github/workflows/ci.yml',WORKFLOW);r.write('qa/go.mod','module example.invalid/routeqa\n\ngo 1.21\n');r.write('qa/mode.txt','pass\n')
  r.write('qa/qa_test.go','''package qa
import("encoding/json";"os";"strings";"testing";"time")
func TestActualRouteQA(t *testing.T){
 b,e:=os.ReadFile("mode.txt");if e!=nil{t.Fatal(e)}
 row:=map[string]any{"mode":strings.TrimSpace(string(b)),"commit":os.Getenv("GATE_COMMIT"),"time_ns":time.Now().UnixNano()}
 raw,_:=json.Marshal(row);f,e:=os.OpenFile(os.Getenv("RR_QA_WITNESS"),os.O_CREATE|os.O_WRONLY|os.O_APPEND,0600);if e!=nil{t.Fatal(e)}
 if _,e=f.Write(append(raw,'\\n'));e!=nil{t.Fatal(e)};f.Close()
 if strings.TrimSpace(string(b))=="fail"{t.Fatal("deliberate-route-Go-QA-failure")}
}
''')
  qa={'id':'qa','dir':'qa','kind':'go','toolchain':run.go_version,'reads':['qa'],'tests':['go test -count=1 .']}
  app={'id':'app','dir':'.','kind':'node','reads':['app'],
    'b':[r.producer('route-build','app/input.txt','app.out',['app/input.txt'])],
    'tests':[{'cmd':r.command('test','route-tests','app/tests.txt'),'reads':['app']}]}
  r.config([qa,app],[r.check('route-policy','policy.txt')],ci={'workflow':'ci.yml','ref':'main'},
    env=['ACCEPTANCE_LEDGER','GOCACHE','GOMODCACHE','RR_QA_WITNESS','RR_GO_LEDGER','RR_REAL_GO'])
  r.commit('valid actual four-route fixture')
  def dispatch_positive():
   before=snapshot(r);start=len(ghrows(r));ans=r.ci('ci-only');no_local(r,before,ans);return assert_binding(r,ans,start)
  def cold_positive():
   before=snapshot(r);remote=len(ghrows(r));ans=r.ci('preflight');r.pass_reply(ans);no_local(r,before,ans);require(len(ghrows(r))==remote,'Preflight contacted GitHub')
   return dispatch_positive()
  def preflight_negative():
   r.write('policy.txt','BAD route admission\n');r.commit('one failed preflight check')
   before=snapshot(r);remote=len(ghrows(r));ans=r.ci('ci-only');require(ans.code==1 and ans.value.get('status')=='class-a-failed','Wrong preflight failure boundary: '+ans.text)
   no_local(r,before,ans);require(len(ghrows(r))==remote,'Failed preflight contacted GitHub')
   r.write('policy.txt','PASS\n');r.commit('repair preflight');return 'Intended static failure refused ci-only before any local or remote work'
  def local_fault(warm):
   new_commit(r,'unexpected local work before '+('warm' if warm else 'cold')+' dispatch')
   before=snapshot(r)
   first=r.ci('compile','--workspace','qa',timeout=90)
   r.pass_reply(first)
   require(snapshot(r)[2]==before[2]+1, 'Injected Go QA did not execute once')
   start=len(ghrows(r))
   answer=r.ci('ci-only')
   observed=assert_binding(r,answer,start)
   try:
    no_local(r,before,answer)
   except AssertionError as fault:
    require(str(fault).startswith('Route performed local producer/test/Go work:'),'Unrelated observer refusal')
    return dict(observed,observer_refusal=str(fault))
   raise AssertionError('Pre-dispatch work was invisible to the no-local-work observer')

  def private_local():
   mode(r,'private')
   before=snapshot(r)
   n=len(ghrows(r))
   answer=r.ci('compile','--workspace','qa',timeout=90)
   r.pass_reply(answer)
   require(snapshot(r)[2]==before[2]+1 and len(ghrows(r))==n,'The private local route omitted QA or contacted the remote')
   return 'The private fixture ran real local Go QA without a remote call'

  def busy_lane(fault):
   # Another process owns the same machine-wide OS lock. Hold it until
   # the dispatch returns, or until an injected dependency has been observed.
   import threading
   new_commit(r, 'held compile lane '+str(fault))
   lane=Path(r.call('paths','--json').value['compile_lane_lock'])
   lane.parent.mkdir(parents=True,exist_ok=True)
   child=subprocess.Popen([sys.executable,str(ROOT/'transport/lane.py'),str(lane)],stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True,cwd=r.root)
   try:
    require(child.stdout.readline().strip()=='owned', 'Could not take the independent compile lock')
    before=snapshot(r)
    start=len(ghrows(r))
    state={}
    waiting=threading.Event()
    done=threading.Event()
    def request():
     try:
      if fault:
       # This deliberate launcher regression blocks on the real lane.
       late=subprocess.Popen([sys.executable,str(ROOT/'transport/lane.py'),str(lane),'wait'],
                             stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True,cwd=r.root)
       require(late.stdout.readline().strip()=='contended','Injected lane wait did not encounter its owner')
       waiting.set()
       out,err=late.communicate(timeout=30)
       require(late.returncode==0 and out.strip()=='released','Lane waiter failed: '+err)
      state['answer']=r.ci('ci-only',timeout=30)
     except Exception as exc:
      state['failure']=exc
     finally:
      done.set()
    worker=threading.Thread(target=request,daemon=True)
    worker.start()
    if fault:
     require(waiting.wait(8),'Waiter never reached the real lock')
     done.wait(.4)
    else:
     done.wait(26)
    require(child.poll() is None,'Independent compile owner died early')
    before_release=done.is_set() and any('/dispatches' in arg for row in ghrows(r)[start:] for arg in row['args'])
   finally:
    child.communicate(input='release\n',timeout=10)
   worker.join(timeout=42)
   require(done.is_set() and 'failure' not in state,'Dispatch did not finish after release: '+str(state))
   no_local(r,before,state['answer'])
   proof=assert_binding(r,state['answer'],start)
   require(before_release == (not fault),'Wrong observation of progress while another process holds the compile lane')
   return dict(proof,owner=child.pid,lane=str(lane),dispatch_while_held=before_release)

  run.case(r,'cold-ci-only','positive',cold_positive);run.case(r,'cold-ci-only','negative',preflight_negative)
  run.case(r,'local-cold','positive',dispatch_positive)
  run.case(r,'local-cold','negative',lambda:local_fault(False))
  def warm_positive():
   remote=len(ghrows(r));ans=r.ci('compile',timeout=90);r.pass_reply(ans)
   require(r.count('route-build')==1 and r.count('route-tests')==1 and len(rows(r.env['RR_QA_WITNESS']))>=1 and len(gowork(r))>0,'Compile did not exercise real producer and actual Go QA')
   require(len(ghrows(r))==remote,'Local compile dispatched GitHub');return dispatch_positive()
  def private_negative(route):
   mode(r,'private');r.write('app/input.txt','private route would build if guard failed\n');r.commit('private guard before expensive work')
   before=snapshot(r);remote=len(mutation_calls(r));ans=r.ci(route)
   require(ans.code!=0 and 'private repository' in ans.text,'Wrong private guard refusal: '+ans.text)
   no_local(r,before,ans);require(len(mutation_calls(r))==remote,'Private route mutated remote transport');mode(r,'public')
   return 'Private '+route+' refused before producer/Go QA/remote mutation'
  run.case(r,'warm-ci-only','positive',warm_positive);run.case(r,'warm-ci-only','negative',lambda:private_negative('ci-only'))
  run.case(r,'local-warm','positive',dispatch_positive)
  run.case(r,'local-warm','negative',lambda:local_fault(True))
  run.case(r,'private-local','positive',private_local)
  run.case(r,'private-local','negative',lambda:private_negative('ci'))
  run.case(r,'busy-lane','positive',lambda:busy_lane(False))
  run.case(r,'busy-lane','negative',lambda:busy_lane(True))
  def local_ci_positive():
   r.write('app/input.txt','fresh local CI producer\n');r.commit('local work before CI');before=r.count('route-build');start=len(ghrows(r))
   ans=r.ci('ci',timeout=90);obs=assert_binding(r,ans,start);require(r.count('route-build')==before+1,'CI omitted genuinely changed local producer')
   end=max(x['time_ns'] for x in r.events() if x['label'] in ('route-build','route-tests') and x['kind']=='end')
   for call in ghrows(r)[start:]:
    if 'POST' in call['args']:require(call['time_ns']>end,'Remote mutation preceded local work completion')
   return obs
  def local_ci_negative():
   r.write('qa/mode.txt','fail\n');r.commit('only real Go QA fails');before=len(dispatch_calls(r));ans=r.ci('ci',timeout=90)
   require(ans.code==1 and ans.value.get('final')=='fail','Go failure did not fail CI: '+ans.text)
   require(rows(r.env['RR_QA_WITNESS'])[-1]['mode']=='fail','Actual failing Go test did not run')
   require(len(dispatch_calls(r))==before,'Failed local Go QA dispatched CI')
   logs=[Path(x['log']).read_text() for x in ans.value.get('go_qa',[]) if x.get('log') and Path(x['log']).is_file()]
   require(any('deliberate-route-Go-QA-failure' in x for x in logs),'Refusal lost intended Go test diagnostic')
   r.write('qa/mode.txt','pass\n');r.commit('repair Go QA');return 'Actual Go test failed for intended reason; no hosted dispatch'
  run.case(r,'local-ci','positive',local_ci_positive);run.case(r,'local-ci','negative',local_ci_negative)
  run.case(r,'public-guard','positive',dispatch_positive);run.case(r,'public-guard','negative',lambda:private_negative('ci'))
  run.case(r,'source-binding','positive',dispatch_positive)
  def wrong_source():
   new_commit(r,'new source absent from remote');mode(r,'wrong-commit');before=snapshot(r);n=len(mutation_calls(r));ans=r.ci('ci')
   require(ans.code!=0 and ('not on GitHub' in ans.text or 'commit' in ans.text and 'push' in ans.text),'Wrong source refusal: '+ans.text)
   no_local(r,before,ans);require(len(mutation_calls(r))==n,'Wrong remote source dispatched');mode(r,'public');return 'Mismatched remote commit refused before local work'
  run.case(r,'source-binding','negative',wrong_source)
  def duplicate_positive():
   first=dispatch_positive();before=len(mutation_calls(r));local=snapshot(r);ans=r.ci('ci-only')
   no_local(r,local,ans);require(ans.code==0 and ans.value.get('final')=='dispatched','Duplicate request lost its known dispatch')
   d=ans.value.get('dispatch',{});require(d.get('reused') is True and d.get('run_id')==first['request_id'],'Duplicate request got a new identity')
   require(len(mutation_calls(r))==before,'Duplicate request performed another POST')
   return {'request_id':d['run_id'],'reused':True,'extra_remote_mutations':0}
  run.case(r,'duplicate-request','positive',duplicate_positive)
  def ambiguous_negative(kind):
   new_commit(r,'transport '+kind);mode(r,kind);before=snapshot(r);n=len(dispatch_calls(r));ans=r.ci('ci-only')
   require(ans.code!=0 and ans.value.get('final')!='pass' and ans.value.get('dispatch',{}).get('status')=='pending','Unknown dispatch incorrectly accepted: '+ans.text)
   no_local(r,before,ans);require(len(dispatch_calls(r))==n+1,'No attempted controlled dispatch')
   mode(r,'public');repeat=r.ci('ci-only');require(len(dispatch_calls(r))==n+1,'Uncertain dispatch was sent twice')
   require(repeat.code!=0 and repeat.value.get('dispatch',{}).get('status')=='pending','Unknown earlier result became green without reconciliation')
   return 'Controlled '+kind+' remains pending and repeat does not redispatch'
  run.case(r,'duplicate-request','negative',lambda:ambiguous_negative('ambiguous'))
  new_commit(r,'known returned run identity');run.case(r,'run-attempt','positive',dispatch_positive);run.case(r,'run-attempt','negative',lambda:ambiguous_negative('missing-run-id'))
  new_commit(r,'whole source scope');run.case(r,'whole-repository','positive',dispatch_positive)
  def scope_negative():
   before=snapshot(r);n=len(mutation_calls(r));ans=r.ci('ci-only','--workspace','app')
   require(ans.code!=0 and 'whole repository' in ans.text,'Scoped request did not hit whole-repository refusal: '+ans.text)
   no_local(r,before,ans);require(len(mutation_calls(r))==n,'Scoped request mutated remote');return 'Scoped CI refused without silently widening scope'
  run.case(r,'whole-repository','negative',scope_negative)
 finally:r.close()

def main():
 p=argparse.ArgumentParser(description=__doc__);p.add_argument('--gate',required=True);p.add_argument('--go');p.add_argument('--out',required=True);p.add_argument('--candidate-commit',default='')
 args=p.parse_args();run=Run(args)
 try:
  if run.setup_error:raise Blocked(run.setup_error)
  journey_routes(run)
 except Exception as e:
  run.setup_error=type(e).__name__+': '+str(e);(run.root/'setup-error.txt').write_text(run.setup_error);print('Journey setup failed:',e,file=sys.stderr)
 return run.finish()
if __name__=='__main__':sys.exit(main())
