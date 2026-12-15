#!/usr/bin/env python3
"""A real subprocess journey through the pack's evidence-admission CLI.

The report inputs are intentionally synthetic in a disposable component fixture.
Passing these controls does not execute or qualify the gate, an app or native CI.
The verifier is a critical independent component, so this focused test is needed.
"""
import argparse,copy,json,platform,shutil,subprocess,sys,time
from datetime import datetime,timezone
from pathlib import Path
ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'tools'))
from packlib import digest,suite_digest
OBLIGATIONS={
'A02':'A preserved requirement name cannot hide a deleted executable assertion binding',
'A03':'Reports from different measured candidate bytes cannot be combined into one qualification',
'A04':'An unrelated failure reason cannot satisfy a negative test',
'A05':'Evidence from a different source, host or suite cannot qualify the selected candidate',
'A06':'Missing, failing and blocked required assertions remain named and cannot be hidden by other passing results',
}
def case_definitions():
    return [{'id':'EVID-'+g+'-'+s,'group_id':g,'family_id':'T10','polarity':pol,'title':text+' — '+pol,
      'setup':'An isolated copy of the real verifier with three synthetic mandatory report cases; the delivered inventory is untouched.',
      'action':'Invoke the actual verify_pack.py CLI on the valid isolated report' if pol=='positive' else 'Make exactly one stated evidence fault and invoke the same actual verifier CLI',
      'expected':'Valid isolated evidence is accepted' if pol=='positive' else 'The intended named evidence fault is refused; unrelated errors do not count',
      'oracle':'Actual subprocess status and named structured diagnostics; all input reports, commands and stdout/stderr are retained.',
      'platforms':['linux','windows','macos'],'execution_kind':'evidence-validator','runtime_qualification':False,'synthetic_inputs':True,
      'implementation':{'status':'implemented','file':'catalogue/evidence_cli.py','function':'run_journey','test_ids':['EVID-'+g+'-'+s]},
      'paired_case_id':'EVID-'+g+('-N' if s=='P' else '-P'),
      'qualification_limit':'Evidence-validator component only. Synthetic input reports cannot establish gate, real application or native-host execution.'}
      for g,text in OBLIGATIONS.items() for pol,s in [('positive','P'),('negative','N')]]
def now():return datetime.now(timezone.utc).isoformat()
def dump(path,obj):
    path.parent.mkdir(parents=True,exist_ok=True);path.write_text(json.dumps(obj,indent=2)+'\n',encoding='utf-8')
def run_journey(args):
    out=Path(args.out).resolve();out.mkdir(parents=True,exist_ok=False)
    started=now();clock=time.monotonic();frozen=suite_digest(ROOT);binary=digest(args.gate)
    fixture=out/'isolated-verifier-fixture'
    shutil.copytree(ROOT,fixture,ignore=shutil.ignore_patterns('__pycache__','*.html','coverage-audit','results','evidence','.git'))
    catpath=fixture/'catalogue/requirements.json';cat=json.loads(catpath.read_text());selected=['RUN-C01-P','RUN-C01-N','RUN-C02-P']
    for c in cat['cases']:
        c['required_for_current_delivery']=c['id'] in selected
        if c['id'] not in selected:c['implementation']={'status':'unbound','binding_scope':'Excluded only from synthetic verifier-component fixture; delivered inventory unchanged'}
        if c['id']==selected[1]:c.update(expected_refusal='PIN_MISMATCH',requires_valid_baseline=True)
    dump(catpath,cat);serial=0;rows=[]
    def invoke(label,paths=(),seal=False,real=False):
        nonlocal serial
        serial+=1;argv=[sys.executable,str(fixture/'tools/verify_pack.py'),'--root',str(fixture),'--json']
        if seal:argv+=['--seal']
        else:
            for p in paths:argv+=['--results',str(p)]
            argv+=['--qualify' if real else '--exercise-verifier','--candidate-commit','b'*40,'--platform','linux/x86_64']
            if real: argv+=['--check-evidence']
        p=subprocess.run(argv,cwd=fixture,capture_output=True,text=True,timeout=35)
        try:v=json.loads(p.stdout)
        except ValueError:v={}
        log=out/'logs'/(f'{serial:03d}-'+label+'.json');dump(log,{'argv':argv,'code':p.returncode,'stdout':p.stdout,'stderr':p.stderr,'synthetic_component_input_only':True})
        return p.returncode,v,str(log.relative_to(out))
    code,sealed,seal_log=invoke('seal-test-fixture',seal=True)
    if code:raise RuntimeError('Invalid baseline verifier fixture: '+json.dumps(sealed))
    good={'schema':'rustright.acceptance-results/1','run_id':'synthetic-verifier-input','scope':'coordinated-acceptance','manifest_complete':True,
      'candidate':{'commit':'b'*40,'binary_sha256':'c'*64,'source_binding_verified':True,'distribution_consumption_verified':True},
      'platform':{'os':'linux','arch':'x86_64'},'suite_digest':sealed['suite_digest'],'started_at':'2026-12-15T00:00:00Z','finished_at':'2026-12-15T00:00:01Z','status':'pass',
      'synthetic_component_input_only':True,'results':[]}
    for cid,pol,g in [('RUN-C01-P','positive','C01'),('RUN-C01-N','negative','C01'),('RUN-C02-P','positive','C02')]:
        row={'case_id':cid,'group_id':g,'polarity':pol,'status':'pass','observed':'Synthetic component control, never gate execution','evidence':['synthetic-input.txt'],'scope':'evidence-validator'}
        if pol=='negative':row.update(baseline_passed=True,expected_refusal='PIN_MISMATCH',observed_refusal='PIN_MISMATCH')
        good['results'].append(row)
    for c in cat['cases']:
        if c['id'] not in selected:
            good['results'].append(dict(case_id=c['id'],group_id=c['group_id'],polarity=c['polarity'],
                                        status='not_run',evidence=[]))
    (out/'synthetic-input.txt').write_text('Synthetic evidence-admission test input. No native or gate runtime proof.\n')
    goodfile=out/'synthetic-valid-input.json';dump(goodfile,good)
    def add(g,pol,okay,obs,logs,status=None):
        rows.append({'case_id':'EVID-'+g+('-P' if pol=='positive' else '-N'),'group_id':g,'polarity':pol,'status':status or ('pass' if okay else 'fail'),
          'reason':OBLIGATIONS[g],'observed':obs,'evidence':logs,'scope':'evidence-validator','runtime_qualification':False,'synthetic_gate_reports':True,'engine_executed':False,'gate_mocked':False})
    for g in OBLIGATIONS:
        dump(catpath,cat)
        code,answer,baseline=invoke(g+'-valid',[goodfile])
        valid=(code==0 and answer.get('fixture_accepted') is True and answer.get('requested_platforms_passed') is False
               and answer.get('full_qualification') is False)
        add(g,'positive',valid,'Actual verifier accepted the isolated complete synthetic control' if valid else 'Valid baseline was refused: '+json.dumps(answer),[baseline,'synthetic-valid-input.json'])
        if not valid:
            add(g,'negative',False,'The valid baseline did not pass, so this fault cannot establish intended refusal',[baseline],status='blocked');continue
        logs=[baseline];good_fault=True;observations=[]
        if g=='A05':
            code,answer,log=invoke('synthetic-platform-claim',[goodfile],real=True)
            logs.append(log)
            good_fault=(code!=0 and answer.get('requested_platforms_passed') is False and
                        'QUALIFICATION: synthetic reports cannot qualify a platform' in answer.get('errors',[]))
            observations.append('Synthetic report refused for a real platform' if good_fault else 'Synthetic claim leaked')
        def bad(label,mutate,tokens,extra_good=False):
            nonlocal good_fault
            v=copy.deepcopy(good);mutate(v);p=out/(g+'-'+label+'.json');dump(p,v)
            code,a,log=invoke(g+'-'+label,[goodfile,p] if extra_good else [p]);logs.extend([log,p.name])
            errors='\n'.join(a.get('errors',[]))
            okay=code!=0 and all(t.lower() in errors.lower() for t in tokens)
            good_fault=good_fault and okay;observations.append(label+': '+('intended refusal' if okay else 'NOT rejected for required cause')+'; '+errors[:1400])
        if g=='A02':
            broken=copy.deepcopy(cat);next(c for c in broken['cases'] if c['id']==selected[0])['implementation']['function']='missing_executable_assertion'
            dump(catpath,broken);code,a,log=invoke(g+'-missing-binding',[goodfile]);logs.append(log)
            errors='\n'.join(a.get('errors',[]));good_fault=code!=0 and 'missing function' in errors;observations.append(errors)
        elif g=='A03':
            bad('candidate-bytes',lambda r:r['candidate'].update(binary_sha256='d'*64),['incompatible'],extra_good=True)
        elif g=='A04':
            bad('wrong-cause',lambda r:r['results'][1].update(observed_refusal='TOOL_MISSING'),['ORACLE'])
            bad('baseline-missing',lambda r:r['results'][1].update(baseline_passed=False),['ORACLE'])
        elif g=='A05':
            bad('wrong-source',lambda r:r['candidate'].update(commit='d'*40),['no run for'])
            bad('wrong-host',lambda r:r['platform'].update(os='windows'),['no run for'])
            bad('wrong-suite',lambda r:r.update(suite_digest='d'*64),['suite digest mismatch'])
        elif g=='A06':
            bad('missing-one',lambda r:r['results'].pop(2),['RUN-C02-P','missing'])
            def three_failures(r):
                r['results'][0]['status']='fail';r['results'][1]['status']='fail';r['results'][2]['status']='blocked';r['status']='fail'
            bad('all-errors-in-one-report',three_failures,['RUN-C01-P is fail','RUN-C01-N is fail','RUN-C02-P is blocked'])
        add(g,'negative',good_fault,'\n'.join(observations),logs)
    if suite_digest(ROOT)!=frozen:
        for r in rows:
            if r['status']=='pass':r.update(status='blocked',observed='Suite source changed during development execution; no final result claimed')
    counts={s:sum(r['status']==s for r in rows) for s in ['pass','fail','blocked','not_run']}
    report={'schema':'rustright.acceptance-results/1','run_id':'verifier-'+started.replace(':',''),'candidate':{'commit':args.candidate_commit,'binary_sha256':binary},
      'platform':{'os':platform.system().lower(),'arch':platform.machine()},'suite_digest':frozen,'started_at':started,'finished_at':now(),'duration_seconds':round(time.monotonic()-clock,3),
      'scope':'evidence-validator-component','full_qualification':False,'results':rows,'counts':counts}
    dump(out/'results.json',report);print(json.dumps({'counts':counts,'report':str(out/'results.json')}));return 1 if counts['fail'] else 2 if counts['blocked'] else 0

def main():
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('--gate',required=True);p.add_argument('--candidate-commit',required=True);p.add_argument('--out',required=True)
    return run_journey(p.parse_args())
if __name__=='__main__':raise SystemExit(main())
