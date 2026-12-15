#!/usr/bin/env python3
"""End-to-end regression for the two missing RightKit qualification suites.

Requires the *real* RightKit generator and validation entry points. The supplied
binding names argv templates; this runner never fabricates a production plan.
Unbound means BLOCKED, not PASS. All calls use argv arrays, not a shell.
"""
from __future__ import annotations
import argparse,hashlib,json,os,subprocess,sys,tempfile,copy,re
from pathlib import Path
from datetime import datetime,timezone

REQUIRED=("test:rust:desktop-app-template/qa-e2e:rightapp-qa-e2e",
          "test:rust:e2e-app:rke2e-engine")

class Blocked(Exception):pass
class AssertionFailure(Exception):pass

def require(v,msg):
    if not v:raise AssertionFailure(msg)

def command(template,values, cwd,timeout):
    require(isinstance(template,list) and template and all(isinstance(s,str) for s in template),'Binding commands must be nonempty argv lists')
    argv=[]
    for item in template:
        for name,val in values.items():item=item.replace('{'+name+'}',str(val))
        require(not re.search(r'\{[a-z_]+\}',item),'Unexpanded placeholder: '+item)
        argv.append(item)
    p=subprocess.run(argv,cwd=cwd,text=True,capture_output=True,timeout=timeout,env={k:v for k,v in os.environ.items() if k not in ('GH_TOKEN','GITHUB_TOKEN','NPM_TOKEN')})
    return {'argv':argv,'exit_code':p.returncode,'stdout':p.stdout[-12000:],'stderr':p.stderr[-12000:]}

def at_path(obj,parts):
    node=obj
    for part in parts:
        if isinstance(node,dict): node=node[part]
        elif isinstance(node,list):node=node[int(part)]
        else:raise AssertionFailure('Invalid plan stage path')
    return node

def result_of(generator,checker,full_plan,work,values,timeout):
    plan=work/'candidate.plan.json'
    plan.write_text(json.dumps(full_plan,indent=2)+'\n')
    run=command(checker,dict(values,plan=str(plan)),values['repo'],timeout)
    return run

def main():
    a=argparse.ArgumentParser(description=__doc__)
    a.add_argument('--binding',required=True,help='Reviewed binding to actual generator and verifier argv')
    a.add_argument('--repo',required=True,help='Actual RightKit checkout at the candidate SHA')
    a.add_argument('--candidate-sha',required=True)
    a.add_argument('--out',required=True)
    a.add_argument('--timeout',type=int,default=150)
    args=a.parse_args()
    out=Path(args.out);out.mkdir(parents=True,exist_ok=False)
    rows=[]; evidence=[]
    def chk(cid,fn):
        try:
            observed=fn(); rows.append({'id':cid,'status':'pass','observed':observed or 'Observed'})
        except Blocked as exc:rows.append({'id':cid,'status':'blocked','observed':str(exc)})
        except Exception as exc:rows.append({'id':cid,'status':'fail','observed':type(exc).__name__+': '+str(exc)})
    repo=Path(args.repo).resolve()
    binding=json.loads(Path(args.binding).read_text())
    bind_hash=hashlib.sha256(Path(args.binding).read_bytes()).hexdigest()
    if binding.get('status')!='bound':
        reason='Production generator/verifier has no reviewed argv binding; no real consumer was tested'
        for cid in ('SEAM-01-source','SEAM-02-generate','SEAM-03-complete-plan','SEAM-04-valid-verifier','SEAM-05-missing-desktop','SEAM-06-missing-rke2e','SEAM-07-same-count-substitution'):
            rows.append({'id':cid,'status':'blocked','observed':reason})
    else:
        vals={'repo':str(repo),'out':str(out),'plan':str(out/'candidate.plan.json'), 'commit':args.candidate_sha}
        def verify_source():
            r=command(['git','rev-parse','HEAD'],vals,repo,args.timeout)
            require(r['exit_code']==0 and r['stdout'].strip()==args.candidate_sha,'Candidate checkout SHA mismatch')
            require(len(args.candidate_sha)==40,'Need complete SHA')
            s=command(['git','status','--porcelain'],vals,repo,args.timeout)
            require(s['exit_code']==0 and not s['stdout'].strip(),'Source checkout must be clean')
            return 'Real clean checkout at exact candidate commit'
        chk('SEAM-01-source',verify_source)
        gen=None; doc=None; stages=None
        def actual_generate():
            nonlocal gen,doc,stages
            require(rows[0]['status']=='pass','Source precondition failed')
            gen=command(binding['generate'],vals,repo,args.timeout)
            (out/'real-generator.json').write_text(json.dumps(gen,indent=2))
            require(gen['exit_code']==0,'Real generator failed: '+gen['stderr'][-800:])
            plan=Path(vals['plan']);require(plan.is_file(),'Generator did not write actual plan to '+str(plan))
            doc=json.loads(plan.read_text());stages=at_path(doc,binding.get('stage_ids_path',['stages']))
            require(isinstance(stages,list),'Actual plan stage list not an array')
            return f'Real generator emitted {len(stages)} stages'
        chk('SEAM-02-generate',actual_generate)
        def require_stages():
            
            if doc is None: raise Blocked('Generator did not produce a valid plan')
            ids=[s if isinstance(s,str) else s.get('id') for s in stages]
            missing=[i for i in REQUIRED if i not in ids]
            require(not missing, 'Actual generated stage list omits required Rust suites: '+', '.join(missing))
            return 'Both mandatory stages present: '+', '.join(REQUIRED)
        chk('SEAM-03-complete-plan',require_stages)
        def valid_control():
            
            if rows[-1]['status']!='pass':raise Blocked('Full plan incomplete; dependent verifier check not meaningful')
            r=result_of(gen,binding['verify'],doc,out,vals,args.timeout)
            require(r['exit_code']==0,'Real verifier refused valid generated plan: '+r['stderr'][-600:])
            return 'Real consumer accepted complete plan'
        chk('SEAM-04-valid-verifier',valid_control)
        def negative(which):
            def run():
                
                if doc is None or rows[3]['status']!='pass':raise Blocked('Valid full-plan control must pass before this negative case')
                mutated=copy.deepcopy(doc)
                node=at_path(mutated,binding.get('stage_ids_path',['stages']))
                before=len(node)
                node[:]=[s for s in node if (s if isinstance(s,str) else s.get('id'))!=which]
                require(len(node)==before-1,'Mutation must remove exactly one required stage')
                r=result_of(gen,binding['verify'],mutated,out,dict(vals,plan=str(out/(which.split(':')[-1]+'.json'))),args.timeout)
                require(r['exit_code']!=0,'Real consumer accepted missing required suite '+which)
                require(which in (r['stdout']+r['stderr']),'Missing-stage rejection does not name the missing suite; perhaps unrelated error: '+r['stderr'][-500:])
                return 'Real consumer refused exactly missing '+which
            return run
        chk('SEAM-05-missing-desktop',negative(REQUIRED[0]))
        chk('SEAM-06-missing-rke2e',negative(REQUIRED[1]))
        def substitution():
            
            if doc is None or rows[3]['status']!='pass':raise Blocked('Valid full-plan control must pass before substitution')
            altered=copy.deepcopy(doc);node=at_path(altered,binding.get('stage_ids_path',['stages']))
            index=next(i for i,s in enumerate(node) if (s if isinstance(s,str) else s.get('id'))==REQUIRED[0])
            if isinstance(node[index],str):node[index]='test:rust:unrelated:substituted'
            else:node[index]['id']='test:rust:unrelated:substituted'
            r=result_of(gen,binding['verify'],altered,out,vals,args.timeout)
            require(r['exit_code']!=0 and REQUIRED[0] in (r['stdout']+r['stderr']), 'Equal-count wrong-stage substitution was accepted or failed unrelatedly')
            return 'Equal stage count cannot conceal missing required ID'
        chk('SEAM-07-same-count-substitution',substitution)
    result={'schema':'rustright.consumer-seam-journey/1','candidate':args.candidate_sha,'binding_sha256':bind_hash,
            'repository':str(repo),'finished_at':datetime.now(timezone.utc).isoformat(),
            'scope':'Real generated RightKit step list and verifier; source-only fixture results do not count',
            'required_suite_ids':REQUIRED,'checks':rows,'counts':{s:sum(r['status']==s for r in rows) for s in ('pass','fail','blocked')}}
    (out/'results.json').write_text(json.dumps(result,indent=2)+'\n')
    print(json.dumps(result['counts']))
    return 1 if result['counts']['fail'] else 2 if result['counts']['blocked'] else 0
if __name__=='__main__':raise SystemExit(main())
