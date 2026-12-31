"""Build a pilot or run focused GC-A18 controls using the published Gate."""
import os,sys,pathlib,subprocess,time,json,re
P=pathlib.Path
root=P(__file__).resolve().parents[2]
mode=sys.argv[1]
home=P(os.environ['GATE_HOME'])
pilot=P(os.environ['PUBLISHED_GATE'])
workspace='gc-a18-'+mode
rev=subprocess.check_output(['git','rev-parse','HEAD'],cwd=root,text=True).strip()
logs=P('evidence').resolve()
logs.mkdir(exist_ok=True)
args=[str(pilot),'build',str(root),'--commit',rev,'--workspace',workspace,'--json']
t=time.monotonic()
result=subprocess.run(args,capture_output=True,cwd=root,timeout=594)
elapsed=round(time.monotonic()-t,3)
try:doc=json.loads(result.stdout)
except ValueError:doc={}
print('pilot',rev,mode,result.returncode,elapsed,doc.get('status'))
stats={'revision':rev,'mode':mode,'exit':result.returncode,'wall_s':elapsed}
if result.returncode:
    print('Check failures',[(x.get('id'),x.get('status')) for x in doc.get('checks',[]) if x.get('status')!='pass'])
    for name in ('reason','error'):
        if name in doc:print(str(doc[name])[:450])
    print(result.stderr.decode(errors='replace')[-500:])
for log in (home/'jobs').glob('*/*.log'):
    raw=log.read_text(encoding='utf8',errors='replace')
    names=[line.strip()[:300] for line in raw.splitlines() if re.search(r'--- (PASS|FAIL|SKIP): TestJourney(GCA18|ACrateIsBuilt)|GC-A18:|^# gate|\.go:\d+:|error:|panic:',line)]
    names=[n for n in names if 'harness_test.go:' not in n]
    if names:print('\n'.join(names[:80]))
    if result.returncode and not names:print(log.name,raw[-450:])
    if mode=='controls' and names:stats.setdefault('results',[]).extend(names[:180])
(logs/(mode+'.json')).write_text(json.dumps(stats,indent=2))
if result.returncode:sys.exit(result.returncode)
if mode=='controls':
    lines='\n'.join(stats.get('results',[]))
    for name in ['TestJourneyGCA18FourMemberLint', 'TestJourneyGCA18NoRecompileAfterFeatureError', 'TestJourneyGCA18BinaryFeatureBoundary', 'TestJourneyGCA18CfgAttrIgnoreRunsInIsolationAndJointly', 'TestJourneyGCA18DeclaredFeatureGroups', 'TestJourneyGCA18DevFeatureLeak', 'TestJourneyGCA18FailureAttribution', 'TestJourneyGCA18RenamedReexport', 'TestJourneyGCA18ReturnedType', 'TestJourneyGCA18RuntimeFeatureBoundary', 'TestJourneyGCA18StandaloneNegatives', 'TestJourneyGCA18TransitiveReexportFeatureBoundary', 'TestJourneyACrateIsBuiltAndTestedWithItsOwnFeatures']:
        if '--- PASS: '+name+' (' not in lines or '--- SKIP: '+name in lines:raise SystemExit('Missing or skipped '+name)
else:
    ext='.exe' if os.name=='nt' else ''
    binaries=list((home/'builds').rglob('gate'+ext))
    paths=[p for p in binaries if p.is_file() and p.parent.name==workspace]
    if len(paths)!=1:raise SystemExit('Wrong pilot path(s) '+str(binaries))
    info=json.loads(subprocess.check_output([str(paths[0]),'version','--json']))
    if info['commit']!=rev:raise SystemExit('Pilot did not match checkout')
    with open(os.environ['GITHUB_ENV'],'a',encoding='utf8') as f:f.write('CANDIDATE='+str(paths[0])+'\n')
