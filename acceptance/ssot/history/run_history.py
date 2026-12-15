#!/usr/bin/env python3
"""Stateful regression journeys against real gate processes and real compilers.
Missing host/tool requirements are BLOCKED. Production misbehavior is FAIL.
"""
import argparse,json,os,platform,shutil,subprocess,sys,threading,time
from contextlib import contextmanager
from concurrent.futures import ThreadPoolExecutor,as_completed
from datetime import datetime,timezone
from pathlib import Path
ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'suite'));sys.path.insert(0,str(ROOT/'tools'))
from harness import Run,Rig,Blocked,require,quoted,sha256,utcnow
from packlib import suite_digest

SPECS=[
('node-suites','G02','node_outcome_journey','Require every real Node invocation to pass in preflight and test steps, even in chained commands, and reject empty, skipped, TODO and missing suites',['L48','L90','L188']),
('go-vet-only','G02','go_outcome_journey','Refuse a vet-only product in plan, compile and storage, observe the failing application test against identical source and verify repair',['L48','L188','L201']),
('staged-repair','D04','staged_repair_journey','Detect equal-size and equal-time stored tampering, rerun the affected producer and real Go consumer, and preserve an unrelated producer',['L118','L157','L176']),
('native-lease','E01','contention_journey','Observe alternate Cargo build scripts holding the same Linux kernel lock across homes and independent Go QA during contention',['L24','L27','L66','L112']),
('native-held','E03','contention_journey','Finish an unrelated Cargo product while a prebuilt test is held and refuse a swallowed direct Rust library compile in that test',['L66','L74','L139']),
('owned-child','F04','children_journey','Native success, failure and cancellation release only owned descendants, including an alternate shell, while an independent data owner remains live',['L50','L51','L52','L55','L59']),
('owner-record','F01','owner_record_journey','An unreadable process record cannot hide a live owner or admit a duplicate and a genuine successor still completes',['LR10-4','LR17A-3']),
('observation','F01','observation_journey','Retain the live owner after a failed observation and verify atomic step handoff and retry on Linux',['LR10-4','LR17A-3']),
('trim-pin','D08','trim_journey','Keep a live checkout under its shared OS usage pin while trimming eligible idle files and resuming a waiting successor',['L195','L203']),
('parser-upgrade','B04','upgrade_journey','A newer valid Go declaration qualifies in isolation despite an older parser refusal, and a malformed declaration cannot replace the installed pin',['L1','L178','L99']),
('timeline','J02','time_journey','Reconcile monotonic spans including two overlapping checks, an occupied lane and real QA',['L112','L140','LR2-4']),
('native-tool-bytes','D03','native_journey','Changing the executable without changing the version at the same path invalidates the native step',['L152','L160']),
('host-access','A08','host_journey','Prove scoped file access and denial under the same host identity',['L14','L32']),
('progress-live','J01','progress_journey','Observe public progress while an actual producer remains held, detect buffering',['L202']),
('terminal-cause','J01','progress_journey','Retain the exact producer failure and detect a live launcher dropping only its terminal reason',['L213']),
('cgo-child','B06','cgo_journey','Execute native Go QA and deny an indirect Rust compile from that same test',['L139']),
('setup-output','C06','setup_journey','Generated setup products survive warm reuse; deletion reruns actual setup',['L121','L127','L138','L164','L194']),
('setup-stamp','C06','setup_journey','A generated directory child changed at identical size and timestamp cannot be reused',['L127','L138','L165','L194']),
('setup-tracked','C06','setup_journey','Setup may generate products but may not modify committed source',['L121','L129','L164']),
('producer-seal','H03','output_journey','Read-only stored checks actual bytes even at unchanged size and timestamp',['L165','L176','L187','L208']),
('symlink-output','C06','output_journey','Final product cannot escape its owned target through a symlink',['L165','L194']),
('fingerprint','D03','fingerprint_journey','Changed declared tool fingerprint invalidates cached work',['L81','L132','L134','L160']),
('fingerprint-failure','D03','fingerprint_journey','Failed actual fingerprint probe cannot become a reusable identity',['L152','L160']),
('go-zero','G02','go_journey','Mandatory real Go test filtered to zero executions must not admit a product',['L48','L90','L91','L97','L201']),
('go-skip','H02','go_journey','A mandatory actual Go self-skip cannot admit the product',['L48','L188','L201']),
('go-fail','H02','go_journey','Actual failing required Go test blocks stored admission',['L188','L201']),
('go-repair','F03','go_journey','A corrected real Go test recovers without stale failure reuse',['L98','L116','L117']),
('queue-source','D01','queue_journey','A queued request retains its exact source when caller HEAD advances',['L31','L53','L168','L179']),
('queue-three','E02','queue_journey','Third request cannot overwrite a queued second request; each runs once',['L69','L74','L75','L96','L122']),
('pending-outcome','H02','queue_journey','Old success cannot admit a new required output-free test while it is running',['L98','L113','L188']),
('cancelled-outcome','H02','queue_journey','Cancelled output-free test blocks admission despite intact producer',['L98','L188']),
('parallel-checks','E04','parallel_journey','Independent admitted static checks overlap in real process time',['L67','L87','L123','L140']),
('missing-command','C02','parallel_journey','A missing declared check command fails before any producer',['L83','L155','L158','L161','L192']),
('native-shared','D05','native_journey','Compatible real dependency compiles once across workspace-private final outputs',['L24','L67','L71','L128','L131']),
('native-mixed','D04','native_journey','Warm repeat and unrelated frontend edit invoke zero actual Rust compilation',['L118','L125','L126','L137','L157']),
('native-embedded','C04','native_journey','Embedded asset changes actual Rust product with minimal invalidation',['L137','L138','L157','L162']),
('native-variant','D05','native_journey','Different native feature variant does not reuse incompatible product',['L128','L131','L132']),
('native-type-error','J01','native_journey','Formatted type error reaches real compiler and cannot admit prior executable',['L149','L153','L199','L201','L213']),
('native-doctest','G01','native_journey','Real Rust doctests execute; deliberately wrong example fails',['L57','L90','L97','L153']),
('native-hidden','B06','native_journey','Prebuilt test cannot compile Rust even when it swallows the compiler refusal',['L139','L147','L163','L175']),
('native-lint','G03','native_journey','A real denied Clippy diagnostic in an example must be observed',['L57','L71','L90','L97']),
]

def case_definitions():
 rows=[]
 for key,group,func,title,records in SPECS:
  for suffix,pol in [('P','positive'),('N','negative')]:
   cid='HIST-'+key+'-'+suffix
   rows.append({'id':cid,'group_id':group,'polarity':pol,'title':title+' — '+pol,'setup':'One warm reusable repository/home per journey; exact committed inputs and independent process ledger.','action':'Run '+func+' '+key+' '+pol+' through actual current gate CLI.','expected':title,'oracle':'Actual subprocess results, independent workload/compiler events, exact output bytes and precise fault cause; see executable assertion source.','record_ids':records,'platforms':['windows','macos','linux'],'execution_kind':'native-journey' if key.startswith('native-') else 'engine-process-journey','scope':'native-compiler' if key.startswith('native-') else 'real-engine-process','implementation':{'status':'implemented','file':'history/run_history.py','function':func,'test_ids':[cid]},'paired_case_id':'HIST-'+key+('-N' if suffix=='P' else '-P'),'qualification_limit':'Exact named assertion only; no inference of real application installation, live hosted qualification, or whole-group equivalence.'})
   if key=='observation':rows[-1]['platforms']=['macos','linux']
   if key in ('native-lease','native-held'):
    rows[-1].update(platforms=['linux'],setup='Separate committed repositories and gate homes share one isolated Linux user cache. Observe live processes and the kernel compile lock.')
 return rows
DEFS={x['id']:x for x in case_definitions()}

class HistoryRun(Run):
 def finish(self):
  changed=self.digest_function(self.pack_root)!=self.initial_suite_digest or sha256(self.gate)!=self.initial_digest
  for row in self.rows:
   if changed and row['status']=='pass':row.update(status='blocked',observed='Suite/candidate changed during execution; development run cannot qualify final bytes.')
  seen={x['case_id'] for x in self.rows}
  for c in DEFS.values():
   if c['id'] not in seen:self.add(c['id'],c['group_id'],c['polarity'],'blocked','A prerequisite prevented reaching this concrete assertion','See journey error logs',[],c['scope'])
  self.metadata.update(run_id='history-'+self.metadata['run_id'],scope='real-historical-journeys',finished_at=utcnow(),duration_seconds=round(time.monotonic()-self.started,3),full_qualification=False)
  self.metadata['counts']={s:sum(x['status']==s for x in self.rows) for s in ('pass','fail','blocked','not_run')}
  self.metadata['status']='fail' if self.metadata['counts']['fail'] else 'incomplete' if self.metadata['counts']['blocked'] else 'pass'
  (self.root/'results.json').write_text(json.dumps(self.metadata,indent=2)+'\n');return self.metadata
class H(Rig):
 @contextmanager
 def case(self,key,pol):
  suffix='P' if pol=='positive' else 'N';cid='HIST-'+key+'-'+suffix;c=DEFS[cid];self.current_evidence=[];start=time.monotonic();detail={}
  try:
   yield detail
  except Blocked as e:status,observed='blocked',str(e)
  except Exception as e:status,observed='fail',type(e).__name__+': '+str(e)
  else:status,observed='pass',detail.get('observed','Every explicit real-process assertion completed')
  if pol=='negative' and status!='blocked':
   baseline=next((x for x in self.run.rows if x['case_id']=='HIST-'+key+'-P'),None)
   if not baseline or baseline['status']!='pass':detail['unqualified_observation']=observed;status,observed='blocked','Valid paired baseline did not pass'
  ev=list(dict.fromkeys(self.current_evidence+([str(self.ledger.relative_to(self.run.root))] if self.ledger.exists() else [])))
  self.run.add(cid,c['group_id'],pol,status,c['expected'],observed,ev,c['scope'],{'duration_seconds':round(time.monotonic()-start,3),**detail})
 def helper(self,op,label,*args):return quoted([sys.executable,str(Path(__file__).with_name('fixture.py')),op,label,*args])
 def run_request(self,ws=None):return self.call('run',self.repo,'--to','compile',*(['--workspace',ws] if ws else []),'--json')
 def wait_jobs(self,*ids):
  ans=self.call('wait',*ids,'--timeout','30',timeout=35);require(ans.code==0,'Queued jobs did not succeed: '+ans.text);return ans

def product(r,label):return Path(r.events(label,'product')[-1]['path'])
def jobs(ans):require(ans.code==0 and ans.value.get('jobs'),'No real queued jobs: '+ans.text);return [x['job'] for x in ans.value['jobs']]
def store_bad(r,workspace):
 ans=r.stored('compile','--workspace',workspace);require(ans.code!=0 and ans.value.get('workspaces',{}).get(workspace,{}).get('not_stored'),'Stored admitted incomplete actual work: '+ans.text)

def setup_journey(run):
 r=H(run,'setup-products')
 try:
  r.write('input.txt','GENERATED ONE\n');r.write('tracked.txt','keep committed bytes\n')
  ws={'id':'app','kind':'node','dir':'.','reads':['input.txt','tracked.txt'],'setup':[{'cmd':r.helper('setup','setup','input.txt','generated/value.txt'),'reads':['input.txt'],'outputs':['generated']}],'b':[r.producer('producer','generated/value.txt','app.data',['input.txt'])]}
  r.config([ws]);r.commit('generated setup baseline')
  with r.case('setup-output','positive'):
   r.pass_reply(r.ci());r.pass_reply(r.ci());require(r.count('setup')==1,'Warm reuse repeated setup');require(product(r,'producer').read_text()=='GENERATED ONE\n','Generated output not consumed')
  with r.case('setup-output','negative'):
   product(r,'setup').unlink();before=r.count('setup');r.pass_reply(r.ci());require(r.count('setup')==before+1 and product(r,'setup').read_text()=='GENERATED ONE\n','Deleted setup output reused')
  with r.case('setup-stamp','positive'):
   r.pass_reply(r.ci());require(product(r,'setup').read_text()=='GENERATED ONE\n','Baseline setup bytes incorrect')
  with r.case('setup-stamp','negative'):
   p=product(r,'setup');s=p.stat();p.write_bytes(b'CORRUPTED TWO\n');require(p.stat().st_size==s.st_size,'Fault must preserve size');os.utime(p,ns=(s.st_atime_ns,s.st_mtime_ns));before=r.count('setup');r.pass_reply(r.ci());require(r.count('setup')==before+1 and p.read_text()=='GENERATED ONE\n','Same-size/time generated child corruption reused without repair')
  # Restore independently so one discovered regression does not poison the next baseline.
  p=product(r,'setup');p.unlink(missing_ok=True);r.pass_reply(r.ci())
  with r.case('setup-tracked','positive'):
   require((r.repo/'tracked.txt').read_text()=='keep committed bytes\n','Developer source changed');r.pass_reply(r.ci())
  with r.case('setup-tracked','negative'):
   ws['setup']=[{'cmd':r.helper('setup-mutate-tracked','bad-setup','tracked.txt'),'reads':['tracked.txt']}];r.config([ws]);r.commit('setup attempts tracked-file mutation');before=r.count('producer');ans=r.ci();require(ans.code!=0 and ('changed the commit' in ans.text or any('changed the commit' in p.read_text(errors='replace') for p in r.home.rglob('setup*.log'))),'Setup tracked mutation was not rejected');require(r.count('producer')==before,'Producer ran after source mutation');require((r.repo/'tracked.txt').read_text()=='keep committed bytes\n','Original developer source changed')
 finally:r.close()

def output_journey(run):
 r=H(run,'stored-products')
 try:
  r.write('input.txt','GOOD BYTES\n');ws={'id':'app','kind':'node','dir':'.','reads':['input.txt'],'b':[r.producer('producer','input.txt','app.data')]};r.config([ws]);r.commit('sealed real output')
  with r.case('producer-seal','positive'):
   r.pass_reply(r.ci());p=product(r,'producer');ans=r.stored('compile','--workspace','app');require(ans.code==0 and sha256(p) in ans.text,'Actual product digest absent')
  with r.case('producer-seal','negative'):
   s=p.stat();original=p.read_bytes();p.write_bytes(b'BAD! BYTES\n');require(p.stat().st_size==s.st_size,'Tamper size differs');os.utime(p,ns=(s.st_atime_ns,s.st_mtime_ns));before=r.count('producer');store_bad(r,'app');require(r.count('producer')==before,'Read-only admission rebuilt');p.write_bytes(original);os.utime(p,ns=(s.st_atime_ns,s.st_mtime_ns))
  with r.case('symlink-output','positive'):
   r.pass_reply(r.ci());require(not p.is_symlink() and p.read_text()=='GOOD BYTES\n','Valid regular product missing')
  with r.case('symlink-output','negative'):
   if os.name=='nt':
    probe=r.root/'probe-link'
    try:probe.symlink_to(p);probe.unlink()
    except OSError as e:raise Blocked('This Windows account cannot create a symlink: '+str(e))
   external=r.root/'outside.data';external.write_text('EXTERNAL\n');ws['b']=[{'cmd':r.helper('symlink','symlink-producer','app.data',external),'reads':['input.txt'],'outputs':['app.data']}];r.config([ws]);r.commit('producer outputs escaping symlink');ans=r.ci();stored=r.stored('compile','--workspace','app');require(ans.code!=0 and stored.code!=0,'Gate and/or stored admitted final output symlink outside owned target: '+ans.text+' '+stored.text)
 finally:r.close()

def fingerprint_journey(run):
 r=H(run,'fingerprints')
 try:
  fp=r.root/'tool-identity.txt';fp.write_text('tool-v1\n');r.write('input.txt','same source\n');ws={'id':'app','kind':'node','dir':'.','reads':['input.txt'],'b':[r.producer('producer','input.txt','app.data')]};r.config([ws],fingerprints=[r.helper('fingerprint','fingerprint',fp)]);r.commit('explicit tool identity')
  with r.case('fingerprint','positive'):r.pass_reply(r.ci());r.pass_reply(r.ci());require(r.count('producer')==1,'Valid unchanged fingerprint did not reuse')
  with r.case('fingerprint','negative'):fp.write_text('tool-v2\n');r.pass_reply(r.ci());require(r.count('producer')==2,'Changed tool identity reused old product')
  with r.case('fingerprint-failure','positive'):r.pass_reply(r.ci());require(r.count('producer')==2,'Warm valid identity did not reuse')
  with r.case('fingerprint-failure','negative'):
   fp.write_text('FAIL tool probe\n');before=r.count('producer');ans=r.ci();require(ans.code!=0 and 'fingerprint' in ans.text.lower(),'Failed identity probe was not refused');require(r.count('producer')==before,'Failed fingerprint started producer')
 finally:r.close()

def go_journey(run):
 r=H(run,'required-go-outcomes')
 try:
  if not run.go:raise Blocked('Actual Go toolchain unavailable')
  r.write('qa/go.mod','module acceptance.invalid/required\n\ngo 1.21\n');witness=r.root/'go-body.jsonl';r.env['ACCEPTANCE_QA_WITNESS']=str(witness)
  r.write('qa/result.txt','PASS\n')
  r.write('qa/required_test.go','package required\nimport("os";"testing";"strings")\nfunc TestRequired(t *testing.T){f,e:=os.OpenFile(os.Getenv("ACCEPTANCE_QA_WITNESS"),os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{t.Fatal(e)};f.WriteString("executed\\n");f.Close();b,e:=os.ReadFile("result.txt");if e!=nil{t.Fatal(e)};switch strings.TrimSpace(string(b)){case "SKIP":t.Skip("deliberate-required-skip");case "FAIL":t.Fatal("deliberate-required-failure")}}\n')
  ws={'id':'qa','dir':'qa','kind':'go','toolchain':run.go_version,'reads':['qa'],'tests':['go test -count=1 -json .']};r.config([ws]);r.commit('real named Go requirement');r.call('standin','install')
  for key in ['go-zero','go-skip','go-fail','go-repair']:
   ws['tests']=['go test -count=1 -json .'];r.write('qa/result.txt','PASS\n');r.config([ws]);r.commit('valid '+key)
   with r.case(key,'positive'):
    r.pass_reply(r.ci());require(witness.exists() and 'executed' in witness.read_text(),'Actual required Go test did not run');require(r.stored('compile','--workspace','qa').code==0,'Passing Go result not stored')
   with r.case(key,'negative'):
    if key=='go-zero':ws['tests']=['go test -count=1 -json -run NoSuchRequiredTest .'];r.config([ws]);r.commit('filter required test to zero')
    elif key=='go-skip':r.write('qa/result.txt','SKIP\n');r.commit('required test skips')
    else:r.write('qa/result.txt','FAIL\n');r.commit('required test fails')
    before=witness.read_text();ans=r.ci();require(ans.code!=0,'Gate reports pass for missing/skipped/failed required Go test: '+ans.text);store_bad(r,'qa')
    if key=='go-zero':require(witness.read_text()==before,'Zero-selected fault unexpectedly executed test')
    else:require(witness.read_text()!=before,'Fault did not reach actual required test body')
    if key=='go-repair':r.write('qa/result.txt','PASS\n');r.commit('repair required Go failure');r.pass_reply(r.ci());require(r.stored('compile','--workspace','qa').code==0,'Corrected test did not recover')
 finally:r.close()

def queue_journey(run):
 r=H(run,'queue-and-required-outcomes')
 try:
  release=r.root/'release';ready=r.root/'ready';release.write_text('ready')
  for k in ['a','b','c']:r.write(k+'/input.txt',k+' original\n')
  a={'id':'a','kind':'node','dir':'.','reads':['a'],'b':[r.producer('a','a/input.txt','a.data',['a'])],'tests':[{'cmd':r.command('hold','required-a',ready,release),'reads':['a']}]}
  b={'id':'b','kind':'node','dir':'.','reads':['b'],'b':[r.producer('b','b/input.txt','b.data',['b'])]};c={'id':'c','kind':'node','dir':'.','reads':['c'],'b':[r.producer('c','c/input.txt','c.data',['c'])]}
  r.config([a,b,c]);r.commit('warm baseline queue');r.pass_reply(r.ci());r.start_services()
  for key in ['queue-source','queue-three','pending-outcome','cancelled-outcome']:
   with r.case(key,'positive'):
    require(r.stored('compile','--workspace','a').code==0,'Valid baseline not admitted');require(r.count('a')>=1 and r.count('b')>=1 and r.count('c')>=1,'Real baseline producers missing')
  # Use a held build, not a held test, so B and C genuinely queue behind A.
  a['b']=[{'cmd':r.command('hold','held-build',ready,release),'reads':['a']}];a['tests']=[];r.config([a,b,c]);r.write('a/input.txt','held a\n');r.write('b/input.txt','queued b exact\n');r.write('c/input.txt','queued c exact\n');sha=r.commit('three exact source requests');release.unlink();ready.unlink(missing_ok=True)
  first=jobs(r.run_request('a'))[0];r.wait_file(ready)
  selected_tree = r.git('rev-parse','HEAD^{tree}')
  before = (r.count('b'),r.count('c'))
  trace = r.root/'queue-order.jsonl'
  def observe(phase, responses):
   with trace.open('a') as out:
    out.write(json.dumps(dict(phase=phase,monotonic_ns=time.monotonic_ns(),
      selected=sha,tree=selected_tree,head=r.git('rev-parse','HEAD'),
      source=(r.repo/'b/input.txt').read_text(),released=release.exists(),
      jobs=responses,starts=[r.count('b'),r.count('c')]))+'\n')
   r.current_evidence.append(str(trace.relative_to(run.root)))
  queued = []
  with r.case('queue-source','negative') as detail:
   try:
    for ws in ['b','c']:
     request = r.run_request(ws)
     queued.append(jobs(request)[0])
     require((request.value['commit'],request.value['tree'])==(sha,selected_tree),'Queue selected the wrong commit or tree')
    def still_queued(phase):
     statuses = [r.call('status',job,'--json').value for job in queued]
     observe(phase,statuses)
     require(not release.exists() and all(x['job']==j and x['status']=='queued' for j,x in zip(queued,statuses)),'Jobs not held in queue during caller change')
     require((r.count('b'),r.count('c'))==before,'A queued producer ran before release')
    still_queued('before change')
    r.write('b/input.txt','later HEAD only\n')
    advanced = r.commit('advance HEAD while B and C are queued')
    require(advanced!=sha,'Caller did not advance')
    still_queued('after change')
   finally:
    release.write_text('release')
    r.wait_jobs(first,*queued)
   replies = [r.call('status',job,'--json').value for job in queued]
   observe('finished',replies)
   require(all(x['status']=='pass' and x['commit']==sha for x in replies),'Completion lost selected commit')
   for label in ['b','c']:
    require(product(r,label).read_text()==r.git('show',sha+':'+label+'/input.txt')+'\n','Queued producer used later source for '+label)
   require(r.git('rev-parse','HEAD')==advanced and not r.git('status','--porcelain') and (r.repo/'b/input.txt').read_text()=='later HEAD only\n','Gate changed the caller checkout')
   detail.update(selected=sha,tree=selected_tree,advanced=advanced,jobs=queued,output_sha256=sha256(product(r,'b')))
  queue_evidence = r.current_evidence.copy()
  with r.case('queue-three','negative'):
   r.current_evidence.extend(queue_evidence)
   require(len({first,*queued})==3,'Queue overwrote IDs')
   require((r.count('b'),r.count('c'))==(before[0]+1,before[1]+1),'Queued requests did not execute exactly once')
   for job in queued:
    result=r.call('status',job,'--json').value
    require(result['status']=='pass' and result['commit']==sha,'Queued job lost its commit or failed')
  # Re-establish a producer with a required output-free hold, then invalidate only QA.
  a={'id':'a','kind':'node','dir':'.','reads':['a','qa'],'b':[r.producer('a','a/input.txt','a.data',['a'])],'tests':[{'cmd':r.command('hold','required-a',ready,release),'reads':['qa']}]};r.write('qa/version.txt','one');r.config([a,b,c]);r.commit('required output-free baseline');initial=jobs(r.run_request('a'));r.wait_jobs(*initial);artifact=product(r,'a');old=sha256(artifact)
  r.write('qa/version.txt','two');r.commit('only required test invalidates');release.unlink();ready.unlink(missing_ok=True);held=jobs(r.run_request('a'))[0];r.wait_file(ready)
  with r.case('pending-outcome','negative'):
   require(sha256(artifact)==old,'Pending test changed producer');store_bad(r,'a')
  with r.case('cancelled-outcome','negative'):
   ans=r.call('cancel',held);require(ans.code==0,'Cancel failed: '+ans.text);require(r.call('status',held,'--json').value.get('status')=='cancelled','No cancelled terminal');require(sha256(artifact)==old,'Cancellation changed producer');store_bad(r,'a')
  release.write_text('cleanup')
 finally:r.close()

def parallel_journey(run):
 r=H(run,'parallel-preflight')
 r.env['GATE_CORE_SHARE']='1'  # The common one-slot fixture cannot exercise concurrent checks.
 try:
  r.write('input.txt','good\n');ready1=r.root/'ready1';ready2=r.root/'ready2';release=r.root/'release'
  # Barrier release is controlled by the observer, not an elapsed speed claim.
  checks=[{'id':'one','kind':'node','cmd':r.command('hold','check-one',ready1,release),'reads':['input.txt']},{'id':'two','kind':'node','cmd':r.command('hold','check-two',ready2,release),'reads':['input.txt']}]
  ws={'id':'app','kind':'node','dir':'.','reads':['input.txt'],'b':[r.producer('producer','input.txt','app.data')]};r.config([ws],checks);r.commit('parallel independent checks')
  def release_after_both():
   try:r.wait_file(ready1);r.wait_file(ready2)
   finally:release.write_text('released')
  t=threading.Thread(target=release_after_both,daemon=True);t.start()
  with r.case('parallel-checks','positive'):
   r.pass_reply(r.ci('preflight'));t.join(2);require(ready1.exists() and ready2.exists(),'Both checks did not run');events=r.events();starts=[x['time_ns'] for x in events if x['label'] in ['check-one','check-two'] and x['kind']=='start'];ends=[x['time_ns'] for x in events if x['label'] in ['check-one','check-two'] and x['kind']=='end'];require(max(starts)<min(ends),'Independent checks never overlapped')
  with r.case('parallel-checks','negative'):
   require(r.count('producer')==0,'Preflight acquired producer work');r.pass_reply(r.ci('preflight'));require(r.count('check-one')==1 and r.count('check-two')==1,'Unchanged check replayed')
  with r.case('missing-command','positive'):r.pass_reply(r.ci());require(r.count('producer')==1,'Valid declared command did not produce output')
  with r.case('missing-command','negative'):
   checks.append({'id':'missing-command','kind':'node','cmd':quoted([str(r.root/'missing-command-executable')]),'reads':['input.txt']});r.config([ws],checks);r.commit('missing explicit check command');before=r.count('producer');ans=r.ci();require(ans.code!=0 and 'missing-command' in ans.text,'Missing check failed for wrong cause');require(r.count('producer')==before,'Producer ran after missing command')
 finally:r.close()

def native_journey(run):
 import importlib.util
 spec=importlib.util.spec_from_file_location("history_native",Path(__file__).with_name("native.py"));module=importlib.util.module_from_spec(spec);spec.loader.exec_module(module)
 return module.native_journey(run,H)

def host_journey(run):
 from extra import host_access
 host_access(run,H)

def progress_journey(run):
 from extra import progress
 progress(run,H)

def cgo_journey(run):
 from extra import cgo
 cgo(run,H)

def time_journey(run):
 from extra import timeline
 timeline(run,H)

def upgrade_journey(run):
 from upgrade import upgrade
 upgrade(run,H)

def trim_journey(run):
 from retention import trim
 trim(run,H)

def owner_record_journey(run):
 from owner_record import observe_inventory
 observe_inventory(run,H)

def observation_journey(run):
 if os.name=='nt':
  for suffix in ('P','N'):
   c=DEFS['HIST-observation-'+suffix]
   run.add(c['id'],c['group_id'],c['polarity'],'not_run',c['expected'],'Windows uses Job Objects. The Unix ps probe does not apply.',[],c['scope'])
  return
 from observation import observe
 observe(run,H)

def children_journey(run):
 from native_children import observe
 observe(run,H)

def node_outcome_journey(run):
 from qualification import node_outcomes
 node_outcomes(run,H)

def go_outcome_journey(run):
 from qualification import go_outcomes
 go_outcomes(run,H)

def staged_repair_journey(run):
 from qualification import staged_repair
 staged_repair(run,H)

def contention_journey(run):
 if sys.platform!='linux':
  for key in ('native-lease','native-held'):
   for suffix in ('P','N'):
    c=DEFS[f'HIST-{key}-{suffix}']
    run.add(c['id'],c['group_id'],c['polarity'],'not_run',c['expected'],'Linux kernel lock and process observation only',[],c['scope'])
  return
 from contention import observe
 observe(run,H)

JOURNEYS=[node_outcome_journey,go_outcome_journey,staged_repair_journey,children_journey,observation_journey,owner_record_journey,trim_journey,upgrade_journey,time_journey,host_journey,progress_journey,cgo_journey,setup_journey,output_journey,fingerprint_journey,go_journey,queue_journey,parallel_journey,native_journey]
def main():
 p=argparse.ArgumentParser(description=__doc__);p.add_argument('--gate',required=True);p.add_argument('--candidate-commit',required=True);p.add_argument('--go');p.add_argument('--standard');p.add_argument('--previous-source');p.add_argument('--native',action='store_true');p.add_argument('--out',required=True);p.add_argument('--parallel',type=int,default=3);p.add_argument('--suite-digest');args=p.parse_args();run=HistoryRun(args)
 def invoke(f):
  try:f(run)
  except Exception as e:
   path=run.root/(f.__name__+'.error.txt');path.write_text(type(e).__name__+': '+str(e));print(f.__name__,type(e).__name__,str(e),flush=True)
 with ThreadPoolExecutor(max_workers=args.parallel) as pool:
  for future in as_completed([pool.submit(invoke,f) for f in JOURNEYS if f!=native_journey]):future.result()
 invoke(contention_journey)
 invoke(native_journey);r=run.finish();print(json.dumps({'counts':r['counts'],'duration_seconds':r['duration_seconds'],'report':str(run.root/'results.json')}));return 1 if r['counts']['fail'] else 2 if r['counts']['blocked'] else 0
if __name__=='__main__':raise SystemExit(main())
