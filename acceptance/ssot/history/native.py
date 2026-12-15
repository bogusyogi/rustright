"""Actual Cargo, rustc, rustdoc and Clippy journey. No compiler mocks."""
import json,os,platform,re,shutil,subprocess,sys
from pathlib import Path
from harness import Blocked,require,quoted,sha256

def native_journey(run,H):
 r=H(run,'actual-rust-compiler')
 keys=['native-tool-bytes','native-shared','native-mixed','native-embedded','native-variant','native-type-error','native-doctest','native-hidden','native-lint']
 try:
  missing=[x for x in ['cargo','rustc','rustdoc'] if not shutil.which(x)]
  reason='Native lane not selected' if not run.native else 'Missing actual tools: '+', '.join(missing) if missing else 'Go toolchain required to build transparent Rust compiler observer' if not run.go else ''
  if not reason:
   cv=subprocess.run(['cargo','--version'],capture_output=True,text=True,timeout=15)
   m=re.search(r'cargo 1\.(\d+)',cv.stdout)
   if cv.returncode or not m or int(m.group(1))<100:reason='The selected gate requires actual Cargo >=1.100 for shared units; found '+cv.stdout+cv.stderr
  if reason:
   for key in keys:
    for pol in ['positive','negative']:
     with r.case(key,pol):raise Blocked(reason)
   return
  actual_rustc=os.path.abspath(shutil.which("rustc"));ver=subprocess.check_output([actual_rustc,'--version'],text=True).split()[1]
  observation=r.root/'rustc-events.jsonl';bindir=r.root/'observed-tools';bindir.mkdir();proxy=bindir/('rustc.exe' if os.name=='nt' else 'rustc')
  cmd=[run.go,'build','-o',str(proxy),str(Path(__file__).with_name('observer.go'))]
  env={**os.environ,'GOTOOLCHAIN':'local','GOCACHE':run.go_env['GOCACHE']}
  p=subprocess.run(cmd,capture_output=True,text=True,env=env,timeout=60);require(p.returncode==0,'Actual observer could not build: '+p.stderr)
  Path(str(proxy)+'.json').write_text(json.dumps({'program':actual_rustc,'ledger':str(observation)}));r.env['PATH']=str(bindir)+os.pathsep+r.env['PATH'];r.env['RUSTC']=str(proxy)
  r.write('rust-toolchain.toml','[toolchain]\nchannel = "'+ver+'"\nprofile = "minimal"\n')
  r.write('common/Cargo.toml','[package]\nname="shared_leaf"\nversion="0.1.0"\nedition="2021"\n[features]\nspecial=[]\n')
  r.write('common/src/lib.rs','/// A real doctest.\n/// ```\n/// assert_eq!(2 + 2, 4);\n/// ```\npub fn value()->u32 { if cfg!(feature="special") { 2 } else { 1 } }\n')
  for name in ['alpha','beta']:
   r.write(name+'/Cargo.toml','[package]\nname="'+name+'"\nversion="0.1.0"\nedition="2021"\n[dependencies]\nshared_leaf={path="../common"}\n[features]\nspecial=["shared_leaf/special"]\n[workspace]\n')
   r.write(name+'/Cargo.lock','version = 4\n[[package]]\nname="'+name+'"\nversion="0.1.0"\ndependencies=["shared_leaf"]\n[[package]]\nname="shared_leaf"\nversion="0.1.0"\n')
   r.write(name+'/src/main.rs','fn main(){println!("'+name+'-{}",shared_leaf::value());}\n')
  r.write('common/Cargo.lock','version=4\n[[package]]\nname="shared_leaf"\nversion="0.1.0"\n')
  r.write('assets/embedded.txt','embedded-one\n');r.write('frontend/input.txt','frontend-one\n')
  exe=lambda name:'release/'+name+('.exe' if os.name=='nt' else '')
  workspaces=[{'id':name,'dir':name,'kind':'cargo','reads':[name,'common','rust-toolchain.toml'],'b':[{'cmd':'cargo build --release --locked --offline --message-format=json','outputs':[exe(name)]}]} for name in ['alpha','beta']]
  web={'id':'web','kind':'node','dir':'.','reads':['frontend'],'b':[r.producer('web','frontend/input.txt','web.data',['frontend'])]};r.config([*workspaces,web]);r.commit('two real Cargo workspaces and independent frontend')
  binaries={}
  def compiled():
   if not observation.exists():return []
   rows=[json.loads(x) for x in observation.read_text().splitlines() if x]
   return [x for x in rows if '--crate-name' in x['args'] and x['args'][x['args'].index('--crate-name')+1] in ['shared_leaf','alpha','beta'] and any(a.endswith('.rs') for a in x['args'])]
  def count(name=None):return sum(name is None or x['args'][x['args'].index('--crate-name')+1]==name for x in compiled())
  def build(*args):
   ans=r.ci('compile',*args,timeout=180);r.pass_reply(ans)
   for x in ans.value.get('results',[]):
    if x.get('workspace') in ['alpha','beta']:binaries[x['workspace']]=Path(x['target'])/exe(x['workspace'])
   if observation.exists():r.current_evidence.append(str(observation.relative_to(run.root)))
   return ans
  def output(name):
   p=subprocess.run([str(binaries[name])],text=True,capture_output=True,timeout=10);require(p.returncode==0,'Actual Rust product failed: '+p.stderr);return p.stdout.strip()
  with r.case('native-shared','positive'):
   build();require(count('shared_leaf')==1,'Shared dependency compiled '+str(count('shared_leaf'))+' times');require(output('alpha')=='alpha-1' and output('beta')=='beta-1','Wrong real products');require(binaries['alpha'].parent!=binaries['beta'].parent,'Workspace finals unexpectedly shared')
  with r.case('native-shared','negative'):
   before=count();build();require(count()==before,'Warm request recompiled compatible units');require(binaries['alpha'].exists() and binaries['beta'].exists(),'Finals collided')
  with r.case('native-tool-bytes','positive'):
   old=sha256(proxy)
   version=subprocess.check_output([proxy,'-vV'],env=r.env,timeout=15)
   warm=build()
   require(not warm.value['jobs'],'Unchanged executable was not warm')
   before=r.root/'before-tool.json'
   before.write_text(json.dumps(dict(proxy=str(proxy),sha256=old,version=version.decode())))
   r.current_evidence.append(str(before.relative_to(run.root)))
  with r.case('native-tool-bytes','negative'):
   # Rebuild the transparent compiler entry in place with a different Go build ID.
   # -vV still comes from the identical real compiler. Only executable bytes differ.
   replacement=cmd[:2]+['-ldflags=-buildid=ssot-alternate-tool']+cmd[2:]
   subprocess.run(replacement,check=True,capture_output=True,env=env,timeout=90)
   new=sha256(proxy)
   current=subprocess.check_output([proxy,'-vV'],env=r.env,timeout=15)
   require(new!=old and current==version,'Could not isolate the compiler entry bytes')
   after=r.root/'after-tool.json'
   after.write_text(json.dumps(dict(proxy=str(proxy),sha256=new,version=current.decode())))
   r.current_evidence.extend(str(path.relative_to(run.root)) for path in (before,after))
   replay=build()
   rebuilt={entry['workspace'] for entry in replay.value['results']}
   require(rebuilt=={'alpha','beta'}, 'Same-path compiler replacement did not invalidate only native work: '+repr(rebuilt))
   require(output('alpha')=='alpha-1' and output('beta')=='beta-1', 'Unexpected native product after replacement')
  with r.case('native-mixed','positive'):
   before=count();native={k:sha256(v) for k,v in binaries.items()};r.write('frontend/input.txt','frontend-two\n');r.commit('frontend-only edit');build();require(count()==before,'Frontend-only edit invoked actual rustc');require({k:sha256(v) for k,v in binaries.items()}==native,'Unchanged Rust bytes changed');require(r.count('web')==2,'Actual frontend did not rebuild')
  with r.case('native-mixed','negative'):
   before={n:count(n) for n in ['alpha','beta','shared_leaf']};r.write('alpha/src/main.rs','fn main(){println!("alpha-edited-{}",shared_leaf::value());}\n');r.commit('Rust-only edit');build();require(count('alpha')==before['alpha']+1 and count('beta')==before['beta'] and count('shared_leaf')==before['shared_leaf'],'Rust edit did not invalidate exactly affected crate');require(output('alpha')=='alpha-edited-1','Stale Rust output')
  workspaces[0]['reads'].append('assets');r.write('alpha/src/main.rs','fn main(){println!("alpha-{}-{}",shared_leaf::value(),include_str!("../../assets/embedded.txt").trim());}\n');r.config([*workspaces,web]);r.commit('embed actual asset')
  with r.case('native-embedded','positive'):
   build();require(output('alpha')=='alpha-1-embedded-one','Embedded bytes absent')
  with r.case('native-embedded','negative'):
   before={n:count(n) for n in ['alpha','beta','shared_leaf']};r.write('assets/embedded.txt','embedded-two\n');r.commit('embedded asset edit');build();require(count('alpha')==before['alpha']+1 and count('beta')==before['beta'] and count('shared_leaf')==before['shared_leaf'],'Embedded edit did not minimally rebuild');require(output('alpha')=='alpha-1-embedded-two','New embedded bytes not in executed product')
  with r.case('native-variant','positive'):build();require(output('beta')=='beta-1','Default variant incorrect')
  with r.case('native-variant','negative'):
   before=count('shared_leaf');workspaces[1]['b'][0]['cmd']='cargo build --release --locked --offline --features special --message-format=json';r.config([*workspaces,web]);r.commit('incompatible beta feature variant');build();require(count('shared_leaf')==before+1 and output('beta')=='beta-2','Incompatible feature reused wrong shared unit');require(output('alpha')=='alpha-1-embedded-two','Feature change changed other app final')
  with r.case('native-type-error','positive'):build();require(output('alpha')=='alpha-1-embedded-two','Healthy compiled product missing')
  with r.case('native-type-error','negative'):
   good=(r.repo/'alpha/src/main.rs').read_text();r.write('alpha/src/main.rs','fn main() { let value: u32 = "deliberate error"; println!("{}", value); }\n');
   if not shutil.which('rustfmt'):raise Blocked('The type-error fixture requires rustfmt')
   for opts in ([],['--check']):
    fmt=subprocess.run(['rustfmt','--edition','2021',*opts,'alpha/src/main.rs'],cwd=r.repo,capture_output=True,text=True)
    require(fmt.returncode==0,'Type error must be correctly formatted: '+fmt.stderr)
   formatted=r.root/'formatted-type-error.rs';shutil.copy2(r.repo/'alpha/src/main.rs',formatted);r.current_evidence.append(str(formatted.relative_to(run.root)))
   r.commit('real type error');ans=r.ci(timeout=180);logs='\n'.join(p.read_text(errors='replace') for p in r.home.rglob('*.log'));require(ans.code!=0 and ('E0308' in logs or 'mismatched types' in logs),'Failure did not reach intended actual Rust type error');require(r.stored('compile','--workspace','alpha').code!=0,'Prior native output admitted despite compiler failure');r.write('alpha/src/main.rs',good);r.commit('repair Rust');build()
  # A separate actual library workspace supplies real rustdoc and example lints.
  docs={'id':'docs','dir':'common','kind':'cargo','reads':['common','rust-toolchain.toml'],'b':[{'cmd':'cargo test --release --locked --offline --doc'}]};r.config([docs]);r.commit('real doctest')
  with r.case('native-doctest','positive'):build('--workspace','docs')
  with r.case('native-doctest','negative'):
   r.write('common/src/lib.rs',(r.repo/'common/src/lib.rs').read_text().replace('2 + 2, 4','2 + 2, 5'));r.commit('wrong real doctest');ans=r.ci(timeout=180);logs='\n'.join(p.read_text(errors='replace') for p in r.home.rglob('*.log'));require(ans.code!=0 and ('doctest' in logs.lower() or 'doc-test' in logs.lower()) and 'FAILED' in logs,'Wrong doctest did not execute and fail');require(r.stored('compile','--workspace','docs').code!=0,'Failed doctest admitted');r.write('common/src/lib.rs',(r.repo/'common/src/lib.rs').read_text().replace('2 + 2, 5','2 + 2, 4'));r.commit('repair doctest')
  hidden=r.root/'unauthorized-native';r.write('common/hidden.rs','fn main(){}\n');docs['b']=[{'cmd':'cargo build --release --locked --offline'}];docs['tests']=[{'cmd':r.command('test','required-test','lib-result.txt'),'reads':['common']}];r.write('common/lib-result.txt','PASS\n');r.config([docs]);r.commit('native baseline required prebuilt test')
  with r.case('native-hidden','positive'):build('--workspace','docs');require(r.count('required-test')==1,'Actual required test did not execute')
  with r.case('native-hidden','negative'):
   docs['tests']=[{'cmd':r.helper('hidden-rust','hidden-rust','hidden.rs',hidden),'reads':['common']}];r.config([docs]);r.commit('test attempts hidden Rust and swallows error');ans=r.ci(timeout=180);events=r.events('hidden-rust','compiler-child');require(events,'No actual forbidden compiler attempt');require(events[-1]['code']!=0 and not hidden.exists(),'Unauthorized compiler produced native executable');require(ans.code!=0,'Swallowed unauthorized compiler refusal became gate pass')
  if not shutil.which('cargo-clippy'):
   for pol in ['positive','negative']:
    with r.case('native-lint',pol):raise Blocked('Actual clippy component is unavailable')
  else:
   docs.pop('tests',None);docs['b']=[{'cmd':'cargo clippy --release --locked --offline --all-targets -- -D warnings'}];r.write('common/examples/check.rs','fn main(){println!("{}",shared_leaf::value());}\n');r.config([docs]);r.commit('actual Clippy all targets')
   with r.case('native-lint','positive'):build('--workspace','docs')
   with r.case('native-lint','negative'):
    r.write('common/examples/check.rs','#![deny(clippy::eq_op)]\nfn main(){let x=1;println!("{}",x==x);}\n');r.commit('denied example Clippy lint');ans=r.ci(timeout=180);logs='\n'.join(p.read_text(errors='replace') for p in r.home.rglob('*.log'));require(ans.code!=0 and ('eq_op' in logs or 'equal expressions' in logs),'Deliberate actual Clippy example lint was missed');require(r.stored('compile','--workspace','docs').code!=0,'Lint failure admitted product')
 finally:r.close()
