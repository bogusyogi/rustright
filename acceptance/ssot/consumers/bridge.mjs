// Calls the shipped production functions without replacing their subprocesses,
// filesystem, gate, visibility decisions, or archive readers.
import fs from 'node:fs';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
const [operation, root, repo, extra='{}'] = process.argv.slice(2);
const options=JSON.parse(extra);
const load=(rel)=>import(pathToFileURL(path.join(root,rel)));
let result;
if(operation==='plan'||operation==='apply') {
  const m=await load('app-sync.mjs');
  const plan=m.planRepoSync(repo,options);
  const written=operation==='apply'?m.applyRepoSync(plan):[];
  result={clean:plan.clean,blockers:plan.blockers,actions:plan.actions,onePassCandidates:plan.onePassCandidates,written};
} else if(operation==='stored'||operation==='admit') {
  const m=await load('gate-release-admission.mjs');
  result=operation==='stored'?m.readGateStored({...options,repo}):m.admitStoredGateRelease({...options,repo});
} else if(operation==='workflow') {
  const m=await load('packages/ci/manifest.mjs');
  result={pin:m.RUSTRIGHT_GATE,steps:m.gateOnRunnerSteps('actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683'),trigger:m.gateDispatchTrigger({gate:{lanes:['ci']}},'ci')};
} else throw new Error('Unknown real-consumer operation: '+operation);
process.stdout.write(JSON.stringify(result)+'\n');
