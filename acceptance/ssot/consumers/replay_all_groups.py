#!/usr/bin/env python3
"""Fail-closed black-box E2E replay for all 53 SSOT behavior groups.

The frozen oracle comes from catalogue/requirements.json. A reviewed bindings
file supplies *real* fixture paths and commands for the deployed gate/consumer.
Missing bindings produce BLOCKED results. This is not a mock gate or a design
being counted as a passing runtime test.

Per group: independent known-good fixture -> positive gate run -> verify real
product/witness -> apply exactly one known defect -> negative gate run -> verify
specific named refusal and that forbidden work never started.
"""
from __future__ import annotations
import argparse, hashlib,json,os,subprocess,sys,tempfile,shutil,re,time
from pathlib import Path
from datetime import datetime,timezone

ROOT=Path(__file__).resolve().parents[1]
CAT=json.loads((ROOT/'catalogue/requirements.json').read_text())

def sha(path):return hashlib.sha256(Path(path).read_bytes()).hexdigest()

def checked_argv(command, values, cwd, deadline):
    if not isinstance(command,list) or not command or not all(isinstance(x,str) for x in command):
        raise ValueError('Each real command must be an argv array')
    argv=[]
    for part in command:
        for k,v in values.items():part=part.replace('{'+k+'}',str(v))
        if re.search(r'\{\w+\}',part):raise ValueError('Unknown placeholder: '+part)
        argv.append(part)
    t=time.monotonic()
    try:
        p=subprocess.run(argv,cwd=cwd,text=True,capture_output=True,timeout=deadline,
            env={k:v for k,v in os.environ.items() if k not in ('GH_TOKEN','GITHUB_TOKEN','NPM_TOKEN','AWS_SECRET_ACCESS_KEY')},shell=False)
        return {'argv':argv,'exit':p.returncode,'stdout':p.stdout[-20000:],'stderr':p.stderr[-20000:],'duration':round(time.monotonic()-t,3)}
    except subprocess.TimeoutExpired as e:
        return {'argv':argv,'exit':124,'stdout':'','stderr':'TIMEOUT: '+str(e),'duration':round(time.monotonic()-t,3)}

def apply_mutation(root,mutation):
    """A single real fixture fault; no arbitrary scripts run in the mutation."""
    if not isinstance(mutation,dict):raise ValueError('Missing named mutation')
    kind=mutation.get('kind');name=mutation.get('path')
    if kind not in ('replace_text','append_text','remove_file','write_text') or not name:raise ValueError('Unsupported/unnamed mutation')
    target=(root/name).resolve()
    if not target.is_relative_to(root.resolve()):raise ValueError('Mutation path escaped fixture')
    if kind=='remove_file':
        if not target.is_file():raise ValueError('Cannot remove missing fixture')
        target.unlink()
    elif kind=='append_text':
        if not target.is_file():raise ValueError('Cannot append to missing fixture')
        with target.open('a',encoding='utf-8') as f:f.write(mutation['text'])
    elif kind=='write_text':
        target.parent.mkdir(parents=True,exist_ok=True);target.write_text(mutation['text'])
    else:
        old=target.read_text()
        needle=mutation['before']
        if old.count(needle)!=1:raise ValueError('Mutation expected exactly one matching source span')
        target.write_text(old.replace(needle,mutation['after']))

def execute_group(group, b, gate, commit, store,timeout,allow_network):
    if not b or b.get('status')!='bound':return {'group':group['id'],'status':'blocked','reason':'No reviewed real-endpoint binding'}
    if group['kind'] in ('hosted',) and not allow_network:
        return {'group':group['id'],'status':'blocked','reason':'Hosted group requires --allow-network; no dispatch was attempted'}
    fixture=Path(b.get('fixture','')).resolve()
    if not fixture.is_dir():return {'group':group['id'],'status':'blocked','reason':'Real fixture directory missing'}
    if not b.get('negative',{}).get('error_token'):
        return {'group':group['id'],'status':'blocked','reason':'Missing independent expected negative diagnostic token'}
    work=store/group['id'];shutil.copytree(fixture,work)
    # Real gate reads immutable commits, not an editable working copy.
    base=checked_argv(['git','rev-parse','HEAD'],{},work,timeout)
    status=checked_argv(['git','status','--porcelain'],{},work,timeout)
    if base['exit']!=0 or status['exit']!=0 or status['stdout'].strip():
        return {'group':group['id'],'status':'blocked','reason':'Fixture must be a clean committed Git repository'}
    fixture_commit=base['stdout'].strip()
    values={'gate':str(gate),'gate_commit':commit,'repo':str(work),'commit':fixture_commit,'work':str(work)}
    evidence=[]
    def log(name,obj):
        file=work/(name+'.result.json');file.write_text(json.dumps(obj,indent=2)+'\n');evidence.append(str(file.relative_to(store)))
    try:
        positive=checked_argv(b['positive']['argv'],values,work,timeout);log('positive',positive)
        if positive['exit']!=0:raise AssertionError('Valid control failed: '+positive['stderr'][-400:])
        expected=b['positive'].get('stdout_token')
        if not expected:raise ValueError('Positive needs an independently named product or outcome observation')
        if expected not in positive['stdout']+positive['stderr']:raise AssertionError('Valid command did not emit required observed product: '+expected)
        witness=b['positive'].get('witness_file')
        if witness:
            f=(work/witness).resolve()
            if not f.is_relative_to(work) or not f.is_file():raise AssertionError('Expected produced witness missing')
            expected_hash=b['positive'].get('witness_sha256')
            if expected_hash and sha(f)!=expected_hash:raise AssertionError('Real product witness bytes mismatch')
        negative=b['negative'];apply_mutation(work,negative.get('mutation'))
        stage=checked_argv(['git','add','-A'],values,work,timeout)
        if stage['exit']!=0:raise AssertionError('Cannot stage the deliberate fault')
        committed=checked_argv(['git','-c','user.name=SSOT Test','-c','user.email=ssot-test@example.invalid',
                                'commit','-m','SSOT negative fault '+group['id']],values,work,timeout)
        if committed['exit']!=0:raise AssertionError('Cannot commit the deliberate fault: '+committed['stderr'][-400:])
        selected=checked_argv(['git','rev-parse','HEAD'],values,work,timeout)
        if selected['exit']!=0 or selected['stdout'].strip()==fixture_commit:
            raise AssertionError('Negative mutation did not produce a new source revision')
        negative_values=dict(values,commit=selected['stdout'].strip())
        bad=checked_argv(negative['argv'],negative_values,work,timeout);log('negative',bad)
        if bad['exit']==0:raise AssertionError('Deliberate defect accepted')
        if negative['error_token'] not in bad['stdout']+bad['stderr']:
            raise AssertionError('Refusal was not for intended fault; expected '+negative['error_token']+' got '+bad['stderr'][-400:])
        forbidden=negative.get('forbidden_work_file')
        if forbidden and (work/forbidden).exists():raise AssertionError('Forbidden downstream work was started')
        return {'group':group['id'],'status':'pass','positive':'pass','negative':'pass','evidence':evidence,
           'scope':'real gate command on two explicit immutable fixture commits; additional group variants may still be required'}
    except Exception as e:return {'group':group['id'],'status':'fail','reason':type(e).__name__+': '+str(e),'evidence':evidence}

def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--gate',required=True);p.add_argument('--candidate-commit',required=True)
    p.add_argument('--binding',required=True);p.add_argument('--out',required=True)
    p.add_argument('--timeout',type=int,default=150);p.add_argument('--allow-network',action='store_true')
    args=p.parse_args();out=Path(args.out);out.mkdir(parents=True,exist_ok=False)
    gate=Path(args.gate).resolve()
    if not gate.is_file():raise SystemExit('Candidate binary missing: '+str(gate))
    if not re.fullmatch('[0-9a-f]{40}',args.candidate_commit):raise SystemExit('Candidate commit must be full SHA')
    binding=json.loads(Path(args.binding).read_text());rows=[]
    for g in CAT['groups']:
        if g['kind']=='documentary':
            rows.append({'group':g['id'],'status':'outside','reason':'Dated owner/agent decision; a binary E2E test cannot certify this.'})
        else:rows.append(execute_group(g,binding.get('groups',{}).get(g['id']),gate,args.candidate_commit,out,args.timeout,args.allow_network))
    result={'schema':'rustright.group-replay/1','finished_at':datetime.now(timezone.utc).isoformat(),
            'candidate':{'commit':args.candidate_commit,'binary_sha256':sha(gate)},
            'source_sha256':sha(ROOT/'catalogue/requirements.json'),'results':rows,
            'counts':{s:sum(r['status']==s for r in rows) for s in ('pass','fail','blocked','outside')}}
    (out/'results.json').write_text(json.dumps(result,indent=2)+'\n')
    print(json.dumps(result['counts']))
    return 1 if result['counts']['fail'] else 2 if result['counts']['blocked'] else 0
if __name__=='__main__':raise SystemExit(main())
