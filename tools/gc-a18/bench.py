"""GC-A18 measurements. Only a Gate executable launches the project toolchain."""
import argparse, collections, datetime, hashlib, json, os, platform, re, subprocess, sys, tempfile, time
from pathlib import Path

HERE=Path(__file__).resolve().parent
def load(f):
    return json.loads(f.read_text(encoding='utf8'))
def save(f, data):
    f.write_text(json.dumps(data,indent=2)+'\n',encoding='utf8')
def standard_failures(check, home):
    if check.get('id')!='standard' or check.get('status')!='fail':
        return []
    path=Path(check.get('log') or '').resolve()
    if not path.is_relative_to((home/'logs'/'checks').resolve()) or path.name!='standard.log' or not path.is_file():
        return [{'rule':'no_log'}]
    results=[]
    for line in path.read_text(encoding='utf8',errors='replace').splitlines():
        rule=re.match(r'^([A-Z][0-9]{1,3}) ',line)
        if not rule:
            continue
        # Only typed identifiers & source paths, never source text or commands.
        entry={'rule':rule[1]}
        item=re.match(r'^[A-Z][0-9]{1,3} ((?:crates|packages|tools|apps)/[a-zA-Z0-9_./-]{1,220}\.(?:rs|go|mjs|toml|json|ts)) ',line)
        if item and '..' not in item[1]:
            entry['source']=item[1]
        key=re.search(r'\[q1 ([a-f0-9]{16})\]$',line)
        if key:
            entry['key']=key[1]
        results.append(entry)
    return results or [{'rule':'no_rule'}]
def diagnostic(raw):
    # Keep only structured identifiers. Cargo stderr, paths & excerpts can contain secrets.
    if raw.startswith(b'{'):
        try: entry=json.loads(raw)
        except (ValueError,UnicodeDecodeError):return
        if not isinstance(entry,dict) or entry.get('reason')!='compiler-message':return
        msg=entry.get('message') or {}
        if not str(msg.get('level')).startswith('error'):return
        target=(entry.get('target') or {}).get('name') or ''
        code=(msg.get('code') or {}).get('code') or ''
        item={'kind':'compiler'}
        if re.fullmatch(r'[\w-]{1,128}',target):item['target']=target
        if re.fullmatch(r'(?:clippy::)?[a-z0-9_]+|E\d{4}',code):item['code']=code
        for span in msg.get('spans') or []:
            if span.get('is_primary'):
                filename=re.split(r'[/\\]',span.get('file_name',''))[-1]
                if re.fullmatch(r'[\w.-]+\.rs',filename):item['source']=filename
                if isinstance(span.get('line_start'),int):item['line']=span['line_start']
                break
        return item
    if raw.startswith(b'blocked: no verified Clippy result for '):return {'kind':'blocked-clippy'}
    m=re.search(rb"The system library `([a-zA-Z0-9_+.-]+)` required by crate `([a-zA-Z0-9_-]+)` was not found", raw)
    if m:return {'kind':'system-library','library':m[1].decode(),'package':m[2].decode()}
    m=re.search(rb'failed to run custom build command for `([a-zA-Z0-9_-]+) v[^ `]+',raw)
    if m:return {'kind':'build-script','package':m[1].decode()}
    if not raw.lstrip().startswith((b'error',b'Caused by:',b'fatal:')):return
    for label,words in [('build-script',b'failed to run custom build command'),('disk',b'No space left'),('dependency',b'failed to select a version'),('linker',b'linking with'),('network',b'failed to download'),('killed',b'SIGKILL'),('feature',b'does not contain this feature'),('missing',b'no matching package'),('deadline',b'timed out'),('manifest',b'failed to load manifest')]:
        if words in raw:return {'kind':label}
    m=re.search(rb'could not compile `([a-zA-Z0-9_-]+)`',raw)
    if m:return {'kind':'compile','package':m[1].decode('ascii')}
    return {'kind':'unclassified'}

def node_errors(home,run):
    # Never upload command arguments, test bodies, stack paths or messages.
    rows=[]
    for d in (home/'jobs').glob('*'):
        if not (d/'run').is_file() or (d/'run').read_text().strip()!=run:continue
        for f in d.glob('*.log'):
            with f.open('rb') as stream:
                cmd=stream.readline(1024)
                if not cmd.startswith((b'$ pnpm run test',b'$ pnpm run typecheck')):continue
                row={'step':cmd.split()[3].decode('ascii','replace'),'log':f.name,'files':[],'markers':[],'counts':{}}
                failed=False
                for line in stream:
                    marker=re.search(rb'\b(ERR_[A-Z_]+|EACCES|ENOENT|EPERM|ECONNREFUSED|SyntaxError|TypeError|AssertionError|ReferenceError|RangeError|TS[0-9]{4})\b',line)
                    if marker and marker[1].decode() not in row['markers']:row['markers'].append(marker[1].decode())
                    if b'not ok ' in line or '✖'.encode() in line or marker:failed=True
                    count=re.search(rb' (tests|pass|fail|cancelled|skipped) (\d+)\s*$',line)
                    if count:row['counts'][count[1].decode()]=int(count[2])
                    if not failed:continue
                    for file,num in re.findall(rb'([a-zA-Z0-9_.-]+\.(?:test|spec)\.[mc]?[jt]sx?)(?::(\d+))?',line):
                        obj=[file.decode(),int(num) if num else None]
                        if obj not in row['files'] and len(row['files'])<48:row['files'].append(obj)
                rows.append(row)
    return rows

def phase_logs(home, run):
    records=[]
    for d in (home/'jobs').glob('*'):
        if not (d/'run').is_file() or (d/'run').read_text().strip()!=run: continue
        for f in sorted(d.glob('*.log')):
            st=f.stat()
            with f.open('rb') as stream:
                command=stream.readline(32768).decode(errors='replace').rstrip()
                if not command.startswith('$ cargo '): continue
                sample=stream.read(1024)
                if sample.startswith((b'shared Cargo log:',b'linted with ',b'shared test',b'compiled with ')):
                    if b'blocked: no verified Clippy result for ' in sample:
                        records.append(dict(job=d.name,log=f.name,phase='blocked',packages=re.findall(r' -p ([a-zA-Z0-9_-]+)',command),seconds=None,compiled=[],fresh=0,errors=[{'kind':'blocked-clippy'}]))
                    continue
                stream.seek(0)
                pkgs=re.findall(r' -p ([a-zA-Z0-9_-]+)',command)
                kind=command.split()[2]
                if kind=='test':
                    kind='test-build' if '--no-run' in command else 'doc' if '--doc' in command else 'test'
                if kind=='build':kind='release'
                # The per-member split JSON contains no actual Cargo completion.
                comp=[];duration=None;reused=0;errors=[]
                for line in stream:
                    err=diagnostic(line)
                    if err and err not in errors:errors.append(err)
                    m=re.search(rb'Finished [^\n]*? in (?:(\d+)m )?([.\d]+)s',line)
                    if m: duration=int(m[1] or 0)*60+float(m[2])
                    if line.lstrip().startswith(b'Fresh '):reused+=1
                    m=re.match(rb'\s*Compiling (\S+) v(\S+)',line)
                    if m:comp.append(b'@'.join(m.groups()).decode(errors='replace'))
                records.append(dict(job=d.name,log=f.name,phase=kind,packages=pkgs,
                    flags=re.findall(r' --features ([\w/,-]+)',command),
                    seconds=duration,compiled=comp,fresh=reused,errors=errors,
                    start_approx=getattr(st,'st_birthtime',None),end_approx=st.st_mtime))
    return records

def phase_summary(records):
    out={}
    for phase in sorted({r['phase'] for r in records}):
        all_rows=[r for r in records if r['phase']==phase]
        a=[r for r in all_rows if r['seconds'] is not None]
        units=[name for r in all_rows for name in r['compiled']]
        out[phase]=dict(completions=len(a),logs=len(all_rows),
           cargo_s=round(sum(r['seconds'] for r in a),3) if a else None,
           compile_lines=len(units),distinct=len(set(units)),fresh=sum(r['fresh'] for r in all_rows))
    return out

def safe(text):
    # Never include environment values, arbitrary test output or command lines in artifacts.
    return re.sub('[^A-Za-z0-9_.:-]','_',str(text))[:130]
def preflight_receipt(doc, sha, tree, selected):
    checks=doc.get('checks') or []
    names=[c.get('id') for c in checks]
    return (doc.get('commit')==sha and doc.get('tree')==tree and doc.get('status')=='pass'
            and sorted(doc.get('named',[]))==sorted(selected) and 'standard' in names
            and all(names) and len(set(names))==len(names)
            and all(c.get('status') in ('cached','pass') for c in checks)
            and doc.get('counts')=={'fail':0,'pass':len(names),'total':len(names)})

def verified(doc, sha, tree, selected, run_matches, ledger_matches, ledger, extra=None):
    # A & B each require one test per package. C also has a second test
    # for six packages. Check exact names as well as every workspace.
    required=[(member,'test:'+str(i+1)) for member in selected
              for i in range((extra or {}).get(member,1))]
    build=doc.get('build') or {}
    tests=doc.get('test') or {}
    members=build.get('workspaces') or {}
    outcomes=tests.get('outcomes') or []
    return (run_matches==ledger_matches==1 and ledger=='pass'
            and all(r.get('commit')==sha and r.get('tree')==tree and r.get('status')=='pass'
                    for r in (doc,build,tests))
            and set(members)==set(selected) and all(m.get('status')=='pass' for m in members.values())
            and collections.Counter((t.get('workspace'),t.get('name')) for t in outcomes)==collections.Counter(required)
            and all(t.get('status')=='pass' and t.get('key') for t in outcomes)
            and tests.get('counts')=={'total':len(required),'pass':len(required),'fail':0})

FOCUS=['rightkit-agent-coding-orchestrator', 'rightkit-media-gen-core', 'rightkit-media-gen-providers', 'rightkit-media-gen', 'rightkit-prompt-recipes', 'rightkit-ownership']

def next_observation(row,logs,previous):
    if (row.get('exit')!=2 or row.get('work_s',0)<580 or row.get('ledger')!='fail'
            or row.get('receipt_error') or row.get('checks') or row.get('node_diagnostics')
            or row.get('matching_rows')!=1 or row.get('matching_runs')!=1
            or any(k!='not-run' for k in row.get('test_counts',{}))
            or not logs or any(r.get('errors') for r in logs)):
        return None
    # Keep the first failure. End a cold series when the compiler stops advancing.
    progress=tuple(sorted((r['phase'],tuple(sorted(r['compiled'])),r['fresh']) for r in logs if r['phase']!='tree'))
    return progress if progress and progress!=previous else None

def main():
    ap=argparse.ArgumentParser()
    ap.add_argument('--gate',type=Path,required=True)
    ap.add_argument('--repo',type=Path,required=True)
    ap.add_argument('--case',choices=['A','B','C','D','E','F'],required=True)
    ap.add_argument('--output',type=Path,required=True)
    ap.add_argument('--repeat',type=int,default=1)
    ap.add_argument('--observations',type=int,default=1,choices=range(1,10))
    a=ap.parse_args()
    repo=a.repo.resolve();gate=a.gate.resolve();out=a.output.resolve();out.mkdir(parents=True,exist_ok=True)
    case=load(HERE/(a.case+'.json'));sha=case['commit'];ws=case['workspaces']
    if 'rightkit-ownership' not in ws or not set(case.get('tests_per_member',{})) <= set(ws):
        raise SystemExit('Wrong probe roster')
    assert len(ws)==len(set(ws))=={'A':19,'B':18,'C':94,'D':94,'E':94,'F':6}[a.case]
    if a.case in ('D','E','F'):
        baseline=load(HERE/'C.json')
        if a.case!='F' and case!={**baseline,'commit':sha}:
            raise SystemExit('Must use exactly the C roster and expected tests')
        if a.case=='F' and (sha!=load(HERE/'E.json')['commit'] or ws!=FOCUS or case['tests_per_member']):
            raise SystemExit('Wrong consumer or media selection')
        diff=subprocess.check_output(['git','diff','--name-only',baseline['commit'],sha],cwd=repo,text=True).splitlines()
        allowed={'crates/rightkit-media-gen-core/src/descriptor.rs','crates/rightkit-media-gen/src/jobs.rs'}
        if a.case!='D':
            allowed.update(['Cargo.lock','INDEX.md','crates/rightkit-media-gen-providers/src/fal_storage.rs',
                            'crates/rightkit-prompt-recipes/CHANGELOG.md','crates/rightkit-prompt-recipes/Cargo.toml',
                            'crates/rightkit-prompt-recipes/src/characters.rs'])
        if set(diff)!=allowed:raise SystemExit('Unrelated source delta')
    def rev(key):return subprocess.check_output(['git','rev-parse',key],cwd=repo,text=True).strip()
    if rev('HEAD')!=sha:raise SystemExit('RightKit revision differs')
    started=time.monotonic()
    home=Path(os.environ['GATE_HOME']).resolve()
    version=json.loads(subprocess.check_output([str(gate),'version','--json']))
    origin=rev('HEAD^{tree}')
    gate_source=os.environ.get('GATE_SOURCE')
    if gate_source:
        candidate=Path(__file__).resolve().parents[2]
        def git(*args):
            return subprocess.check_output(['git',*args],cwd=candidate,text=True).strip()
        if version.get('commit')!=git('rev-parse','HEAD') or git('rev-parse',gate_source+':qualification-gate/src')!=git('rev-parse','HEAD:qualification-gate/src'):
            raise SystemExit('Candidate or source tree does not match')
    key=os.environ.get('INTERMEDIATE_KEY','')
    if key and not key.startswith(f"gc129-{os.environ['RUNNER_OS']}-{os.environ['RUNNER_ARCH']}-{sha}-"):
        raise SystemExit('Compiler cache belongs to another workload')
    summary=dict(source=gate_source,case=a.case,commit=sha,tree=rev('HEAD^{tree}'),workspaces=ws,gate=version.get('commit'),
      version=version.get('version'),binary_sha256=hashlib.sha256(gate.read_bytes()).hexdigest(),
      platform=platform.system(),arch=platform.machine(),cores=os.cpu_count(),runner=os.environ.get('ImageVersion'),
      run=os.environ.get('GITHUB_RUN_ID'),restored=os.environ.get('INTERMEDIATE_KEY',''),observations=[])
    def record(x):
        x['elapsed_s']=round(time.monotonic()-started,3)
        summary['observations'].append(x)
        save(out/'measurements.json',summary)
        print(json.dumps({k:v for k,v in x.items() if k not in ('steps','test_outcomes','verdicts','step_seconds')}),flush=True)
        with (out/'summary.md').open('a',encoding='utf8') as f:
            f.write('- '+x['name']+' '+x['status']+' · '+str(x['wall_s'])+'s wall · '+str(x.get('work_s','—'))+'s work · '+str(x.get('queue_s','—'))+'s queued\n')
    def call(name,op,selectors,home=home):
        env=dict(os.environ,GATE_HOME=str(home))
        prior=set((home/'runs').glob('*.json'))
        ledger=home/'logs'/'builds.jsonl';position=ledger.stat().st_size if ledger.exists() else 0
        args=[str(gate),op,str(repo),'--commit',sha]
        for p in selectors:args+=['--workspace',p]
        if op=='stored':args+=['--to','build']
        else:args+=['--json']
        print('Starting',name,len(selectors),flush=True)
        t=time.monotonic()
        proc=subprocess.Popen(args,cwd=repo,env=env,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
        # Gate owns the 600 s work cap. Preserve cleanup & receipt time, plus
        # independent timing for prerequisite downloads and host provisioning.
        try:
            stdout,stderr=proc.communicate(timeout=630)
        except subprocess.TimeoutExpired:
            for receipt in set((home/'runs').glob('*.json'))-prior:
                if re.fullmatch(r'[0-9]+-[0-9a-f]+',receipt.stem):
                    subprocess.run([str(gate),'cancel',receipt.stem],env=env,capture_output=True,timeout=15)
            try:stdout,stderr=proc.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill(); stdout,stderr=proc.communicate()
        wall=round(time.monotonic()-t,3)
        try: doc=json.loads(stdout)
        except Exception: doc={}
        x=dict(name=name,requested=selectors,wall_s=wall,exit=proc.returncode,status=safe(doc.get('status','absent')))
        if proc.returncode:
            for txt in [stderr.decode(errors='replace'),str(doc.get('reason','')),str(doc.get('error',''))]:
                # Emit short diagnostic categories only.
                print('diagnostic markers',sorted(set(re.findall(r'(?i)refused|failed|could not|cannot|unknown|missing|error(?:\[E\d+\])?|timeout|not found|stale|offline|invalid|dirty|toolchain|pinned|locked|expired|unavailable|unsupported|pnpm|preflight|architecture|mismatch|permission|denied|untracked|not a repository',txt))),flush=True)
        if op=='preflight':
            x['complete']=preflight_receipt(doc,sha,origin,selectors)
            x['standard_failures']=[finding for c in doc.get('checks',[]) for finding in standard_failures(c,home)]
            x['preflight_checks']=[dict(id=safe(c.get('id')),status=safe(c.get('status')),seconds=c.get('seconds'))
                                   for c in doc.get('checks',[])]
        for check in (doc.get('checks') or (doc.get('preflight') or {}).get('checks') or []):
            if isinstance(check,dict) and check.get('status') not in ('pass','cached'):
                x.setdefault('checks',[]).append([safe(check.get('id')),safe(check.get('status'))])
        if op=='stored':
            spaces=doc.get('workspaces') or {}
            x['tests_status']=doc.get('tests_status')
            x['complete']=(doc.get('commit')==sha and doc.get('tree')==rev('HEAD^{tree}') and doc.get('status')=='pass'
                and doc.get('tests_status')=='pass' and set(spaces)==set(selectors)
                and all(v.get('build_status')=='pass' and v.get('tests_status')=='pass' for v in spaces.values()))
        if op=='build':
            runs=[load(p) for p in set((home/'runs').glob('*.json'))-prior]
            rs=[r for r in runs if r.get('route')=='build' and r.get('commit')==sha]
            rid=rs[0]['run_id'] if len(rs)==1 else (doc.get('build') or {}).get('run_id')
            x['matching_runs']=len(rs)
            x['matching_rows']=0
            if rid:
                x['run_id']=rid
                logs=phase_logs(home,rid);save(out/(name+'-logs.json'),logs)
                x['phases']=phase_summary(logs)
                x['node_diagnostics']=node_errors(home,rid)
            if ledger.exists():
                with ledger.open('rb') as f:
                    f.seek(position)
                    rows=[json.loads(line) for line in f if line.strip()]
                matched=[r for r in rows if r.get('commit')==sha and sorted(r.get('workspaces','').split())==sorted(selectors)]
                x['matching_rows']=len(matched)
                if len(matched)==1:
                    row=matched[0]
                    x['timing']={k:v for k,v in row.items() if ('seconds' in k) and isinstance(v,(int,float))}
                    x['step_seconds']={k:v for k,v in row.items() if 'seconds' in k and isinstance(v,dict)
                      and all(isinstance(n,(int,float)) for n in v.values())}
                    x.update(work_s=row['worked_seconds'],queue_s=row['in_line_seconds'],built=row['crates_built'],reused=row['crates_reused'],
                             test_step_s=round(sum((row.get('test_seconds') or {}).values()),3),ledger=row['status'])
            spaces=(doc.get('build') or {}).get('workspaces') or {}
            x['verdicts']={safe(k):safe(v.get('status')) for k,v in spaces.items()}
            x['steps']={safe(k):[{'name':safe(s.get('name')),'status':safe(s.get('status')),'seconds':s.get('seconds')} for s in v.get('steps',[])] for k,v in spaces.items()}
            x['test_outcomes']=[[safe(r.get('workspace')),safe(r.get('status')),r.get('seconds')] for r in (doc.get('test') or {}).get('outcomes',[])]
            x['test_counts']=dict(collections.Counter(safe(r.get('status')) for r in (doc.get('test') or {}).get('outcomes',[])))
            x['failed_steps']={safe(k):[[safe(s.get('name')),safe(s.get('status'))] for s in v.get('steps',[]) if s.get('status') in ('fail','cancelled','timeout')] for k,v in spaces.items() if v.get('status')!='pass'}
            x['complete']=proc.returncode==0 and verified(doc,sha,origin,selectors,len(rs),x['matching_rows'],x.get('ledger'),case.get('tests_per_member'))
            x['outside_work_s']=round(wall-x.get('work_s',wall)-x.get('queue_s',0),3)
            if len(rs)!=1 or x['matching_rows']!=1:
                x['receipt_error']='missing or ambiguous run or ledger row'
            elif not x['complete'] and proc.returncode == 0:
                x['receipt_error']='workspace, commit, tree, result or test key mismatch'
            x['test_receipt']=(doc.get('test') or {}).get('status')
            x['test_keys']=sum(bool(r.get('key')) for r in (doc.get('test') or {}).get('outcomes',[]))
            x['wall_under_600']=x['complete'] and wall<600
            x['from_start_under_600']=x['complete'] and time.monotonic()-started<600
            x['work_under_600']=x['complete'] and x.get('work_s',600)<600
            x['under_600']=x['wall_under_600'] and x['work_under_600']
            x['compiler_reuse_only']=x['complete'] and x.get('built')==0 and all(
                not p.get('compile_lines') for p in x.get('phases',{}).values())
        record(x)
        return proc.returncode or int(x['status'] not in ('pass','complete') or not x.get('complete',True) or not x.get('under_600',True))
    print('Inputs',summary['platform'],summary['arch'],summary['cores'],summary['restored'] or 'no compiler cache restored',flush=True)
    for name,op in [('locked-fetch','fetch'),('preflight','preflight')]:
        result=call(name,op,[next(w for w in ws if w.startswith('rightkit-'))] if op=='fetch' and a.case in ('A','B') else ws)
        if result:return result
    failure=0
    previous=None
    for i in range(a.observations):
        result=call('first' if i==0 else 'after-timeout-'+str(i),'build',ws)
        if not result:break
        failure=result
        last=summary['observations'][-1]
        if last.get('complete'):break
        # Only measure the heat left by a bounded attempt. Never retry test
        # failures, lost receipts, other errors or a changed source checkout.
        logpath=out/(last['name']+'-logs.json')
        previous=next_observation(last,load(logpath) if logpath.is_file() else [],previous)
        if previous is None:return result
    else:return failure
    if call('stored','stored',ws):return 1
    for i in range(a.repeat):
        if call('repeat-'+str(i+1),'build',ws):return 1
    # keepEarlier joins prior workspaces for the same tree. Use a fresh
    # receipt home for the subset, retaining only compiler intermediates.
    small_home=Path(tempfile.mkdtemp(prefix='small-',dir=home.parent))
    small=call('small','build',['rightkit-ownership'],small_home)
    return failure or small
if __name__=='__main__':sys.exit(main())
