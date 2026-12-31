"""Same-runner test of the frozen Gate source & next candidate through published Gate."""
from pathlib import Path
import collections
import json
import os
import re
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
SRC = 'qualification-gate/src'
OUT = Path('evidence')
OUT.mkdir(exist_ok=True)
NEGATIVE = {'TestRetainedProgramFindsNativeSibling': 'retained launch lost sibling extension'} if os.name != 'nt' else {}
STABLE = {
    'TestSharedCargoPathsStayBounded',
    'TestCollapseReadsBoundedByInputs',
    'TestCommitDeploymentTarget',
    'TestDiscoveryPrefiltersPreserveImplicitInputs',
    'TestIndexedWorkspaceReads',
    'TestJourneyGCA18FailedProductionCompileStaysOneRequest',
    'TestJourneyGCA18FailedTestCompileStaysOneRequest',
    'TestJourneyGCA18FourMemberLint',
    'TestJourneyGCA18NoRecompileAfterFeatureError',
    'TestLoop05_StandardCommitPersistsSourceBlobVerdictsAcrossProcesses',
    'TestNamedIndexesSourcesWithoutChangingResults',
    'TestPlainRSSummaryCost',
    'TestRepeatedCommitInventory',
    'TestResolvedPlanWorkDoesNotRescanSources',
    'TestResolvedPlansStayPrivateAndFollowTheCommit',
    'TestRustAttributeInExampleDoesNotChangeEvidence',
    'TestStandardMarkerScansDoNotAllocatePerLine',
    'TestStandardScanColdRepeatedAndMissingBlob',
    'TestStdCodeCandidatePreservesDetectorDecisions',
    'TestSummaryKeepsAllRustFindings',
    'TestWorkspaceReadCost',
}
if os.name == 'nt':
    STABLE.add('TestRetainedProgramFindsNativeSibling')
PROBES = set(NEGATIVE) | STABLE

def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()

def collect(role):
    head = git('rev-parse', 'HEAD')
    home = Path(tempfile.mkdtemp(prefix='paired-'+role+'-', dir=os.environ['RUNNER_TEMP']))
    version = json.loads(subprocess.check_output([os.environ['PUBLISHED_GATE'], 'version', '--json']))
    if (version.get('status') != 'complete' or version.get('version') != os.environ['RK_GATE_VERSION'] or
            version.get('commit') != 'ff5401043fcacee0b5b898db087531a71f8eb11b'):
        raise ValueError('Unexpected bootstrap Gate')
    args = [os.environ['PUBLISHED_GATE'], 'build', '.', '--commit', head,
            '--workspace', 'gc-a18-inventory', '--json']
    start = time.monotonic()
    done = subprocess.run(args, cwd=ROOT, env=dict(os.environ, GATE_HOME=str(home)),
                          capture_output=True, timeout=570)
    elapsed = round(time.monotonic()-start, 3)
    doc = json.loads(done.stdout)
    runs = [json.loads(p.read_text(encoding='utf8')) for p in (home/'runs').glob('*.json')]
    if len(runs) != 1 or runs[0]['commit'] != head or runs[0]['route'] != 'build':
        raise ValueError('Missing, repeated or unrelated Gate run')
    rid = runs[0]['run_id']
    logs = '\n'.join(p.read_text(encoding='utf8', errors='replace') for p in (home/'jobs').glob('*/*.log')
                     if (p.parent/'run').read_text().strip() == rid)
    if set(doc.get('build',{}).get('workspaces',{})) != {'gc-a18-inventory'}:
        raise ValueError('Unexpected workspace')
    results = re.findall(r'(?m)^--- (PASS|FAIL|SKIP): (Test\w+) \(', logs)
    samples = re.findall(r'(?m)\b((?:inventory lookups|plain-rust bytes|standard mode|workspace paths|discovery fresh|marker lines|collapse reads|shared paths)=[\w= .-]+)', logs)
    diagnostics = re.findall(r'(?m)(?:[a-z_0-9]+\.go:\d+: (?:GC-A18: (?:failed [\w ]+|lint did not run once|failure was not retained)|workspace selection allocated \d+ times for \d+ files|nested tests attributed to the wrong owner)|[A-Za-z_]+\.go:\d+:\d+: (?:undefined: [\w.]+|declared and not used: \w+|cannot use \w+))', logs)
    diagnostics += re.findall(r'(?m)GC-A18: test compile diagnostic=\w+ blocked=\w+ member=[\w-]+ build=[\w-]+ aggregate=[\w-]+',logs)
    diagnostics += re.findall(r'GC-A18 compile evidence: [a-z0-9 =]+',logs)
    diagnostics += re.findall(r'GC-A18 stage: (?:error: |\$ cargo test )[A-Za-z0-9_ :.(),`=\\-]+',logs)
    diagnostics += re.findall(r'Rust example produced an active finding|raw Rust example changed active evidence|fixed commit reprocessed managed source files|lost a retired QA command',logs)
    diagnostics += re.findall(r'ancestor comparison allocated [0-9 ]+times for [0-9]+ paths|marker scan allocated [0-9 ]+times for [0-9]+ ordinary lines|lost inferred test|lost workspace input|detector skipped|rem comment was counted|lost a sibling or retained a child',logs)
    diagnostics += re.findall(r'shared manifest added [0-9 ]+allocations for [0-9]+ paths|unselected inputs|transitive inputs|obsolete inputs|edited inputs',logs)
    diagnostics += re.findall(r'(?m)shared_paths_test\.go:\d+: [\w .,;:\[\]"/=-]{1,170}',logs)
    diagnostics += re.findall(r'retained launch lost sibling extension|retained program failed with exit \d+|retained launch missed native peer|unsupported Cargo test arguments|no test executable|modified program was accepted|retained launch name|unexpected retained launch result|cannot prepare retained test executable',logs)
    evidence = dict(diagnostics=diagnostics, run=rid, bootstrap=version['commit'], commit=head, tree=git('rev-parse', 'HEAD:'+SRC), role=role,
                    source=os.environ['GATE_SOURCE' if role=='after' else 'GATE_'+role.upper()],
                    results=results, samples=samples, wall_s=elapsed, exit=done.returncode,
                    status=doc.get('status'))
    (OUT/(role+'.json')).write_text(json.dumps(evidence, indent=2), encoding='utf8')
    print(json.dumps(evidence), flush=True)
    if collections.Counter(test for _, test in results) != collections.Counter(PROBES):
        raise ValueError('Missing, repeated or unselected witness')
    expected = {'before': NEGATIVE, 'after': {}}[role]
    for status, test in results:
        if status != ('FAIL' if test in expected else 'PASS'):
            raise ValueError('Unexpected result for '+test)
        if test in expected and expected[test] not in logs:
            raise ValueError('Wrong historical failure for '+test)
    if collections.Counter(s.split('=')[0] for s in samples) != {
            'inventory lookups': 3, 'standard mode': 3, 'plain-rust bytes': 1, 'workspace paths': 1, 'discovery fresh': 1, 'marker lines': 1, 'collapse reads': 1, 'shared paths': 1}:
        raise ValueError('Expected three inventories, three scans, workspace & discovery samples')
    if doc.get('commit')!=head or doc.get('tree')!=git('rev-parse','HEAD^{tree}'):
        raise ValueError('Wrong checkout')
    if done.returncode!=int(bool(expected)) or doc.get('status')!=('fail' if expected else 'pass'):
        raise ValueError('Invalid Gate result')

start = git('rev-parse', 'HEAD')
before = os.environ['GATE_BEFORE']
git('diff','--exit-code',os.environ['GATE_SOURCE'],'HEAD','--',SRC)
changed = git('diff','--name-only',before,'HEAD','--',SRC).splitlines()
prod = [f for f in changed if not f.endswith('_test.go')]
assert {Path(f).name for f in prod} == {'standard.go','classa.go','testexe.go'}
errors=[]
for role in ('before','after'):
    source = os.environ['GATE_SOURCE' if role=='after' else 'GATE_'+role.upper()]
    if role!='after':
        git('restore','--staged','--worktree','--source',source,'--',*prod)
        git('-c','user.name=Measurement','-c','user.email=measurement@localhost','commit','-qm','Replay the same new witnesses on '+source)
    assert all(f.endswith('_test.go') for f in git('diff','--name-only',source,'HEAD','--',SRC).splitlines())
    try:
        collect(role)
    except ValueError as e:
        errors.append([role,str(e)])
    finally:
        git('switch','--detach',start)
if errors:
    raise ValueError(errors)
