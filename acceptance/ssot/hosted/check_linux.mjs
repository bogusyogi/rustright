// Verify a Linux regression run against both GitHub artifacts. A Linux
// consumer cannot create, replace or join a desktop release qualification.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { gzipSync, gunzipSync } from 'node:zlib';

const [source, input] = process.argv.slice(2);
const { dir, nativeDir, commit, tree, engine, repository, runId, runAttempt, inventory } =
  JSON.parse(fs.readFileSync(input, 'utf8'));
const load = name => import(pathToFileURL(path.join(source, 'scripts/ci', name + '.mjs')));
const { validateLiveCandidateFiles } = await load('gate-live-ci-only');
const { validateLiveCIOnly, validateHostedCacheProof, validateJourneySummary, validateNativeTransitions } =
  await load('gate-qualification');
const { candidateIdentity } = await load('gate-native-result');
const read = (root, name) => JSON.parse(fs.readFileSync(path.join(root, name)));
const receipt = name => read(nativeDir, name + '.json');
const sha = data => createHash('sha256').update(data).digest('hex');
const hash = name => sha(fs.readFileSync(path.join(nativeDir, name)));
const files = new Map();
for (const name of fs.readdirSync(dir, { recursive: true })) {
  const file = path.join(dir, name);
  if (!fs.statSync(file).isDirectory()) files.set(name, fs.readFileSync(file));
}
const versions = ['release', 'ci'].map(unit => read(source, 'packages/' + unit + '/package.json').version);
const expected = { commit, tree, versions, run: runId, attempt: runAttempt, inventory_sha256: inventory };
const verify = () => validateLiveCandidateFiles(files, expected);
const manifest = verify();
const archives = manifest.units.map(unit => unit.sha256);
const host = 'linux', archiveSha256 = archives[0];
const summary = receipt('summary'), native = receipt('native'), consumer = receipt('receipt');
const identity = candidateIdentity({ record: read(dir, 'stored-admission.json'), commit, tree, version: versions[0],
  engine, archiveSha256, run: runId, attempt: runAttempt });
assert.deepEqual(native.identity, identity);
assert.equal(native.platform, host);
assert.equal(native.schema, 'rightkit.gate-native/1');
assert.equal(native.ok, true);
assert.equal(native.gate, hash('gate'));
assert.equal(native.checker, hash('gate-standard'));
assert.deepEqual(consumer.engine, { commit: engine, gate_sha256: native.gate, standard_sha256: native.checker });
for (const [name, value] of Object.entries({ host, repository, commit, manifestSha256: sha(files.get('packed/manifest.json')),
  schema: 1, kind: 'verify', runId, runAttempt, manifestRunId: runId, manifestRunAttempt: runAttempt })) {
  assert.equal(consumer[name], value, name);
}
for (const name of ['allowHostExclusion', 'allowNoTest', 'allowIgnored', 'allowMissingAssets']) {
  assert.deepEqual(consumer[name], []);
}
assert.equal(consumer.units.length, 2);
for (const [i, unit] of consumer.units.entries()) {
  for (const key of ['name', 'file', 'version', 'sha256']) assert.equal(unit[key], manifest.units[i][key], key);
  assert.equal(unit.status, 'pass');
  assert.equal(unit.bytesVerified, true);
  assert.equal(unit.consumer.verified, true);
  assert.equal(unit.consumer.engine, engine);
  assert.equal(unit.archiveScan.status, 'pass');
  assert.equal(unit.archiveScan.archiveSha256, archives[i]);
  assert.ok(unit.executed > 0 && unit.skipped === 0 && unit.ignored === 0);
}
validateJourneySummary(summary, { engine, host, archiveSha256, manifest: read(dir, 'testkit-manifest.json'), manifestSha256: inventory });
validateNativeTransitions(native.journey, { host, engine, gateSha256: native.gate, summary });
const dispatch = receipt('dispatch'), child = receipt('dispatch-child');
const binding = { host, commit, tree, engine, engineSha256: native.gate, archiveSha256, runId, runAttempt, repository,
  childReportFile: path.join(nativeDir, 'dispatch-child.json') };
validateLiveCIOnly(dispatch, binding);
assert.deepEqual([child.engine.sha256, child.engine.checker_sha256], [native.gate, native.checker]);

// A successful parent is a different run. Changing the returned run ID alone
// must break the binding even though GitHub reports success for both runs.
const wrongRun = structuredClone(dispatch);
assert.notEqual(String(wrongRun.child.run_id), runId);
wrongRun.child.run_id = runId;
assert.throws(() => validateLiveCIOnly(wrongRun, binding), /live local-work\/dispatch identity differs/);
const pending = structuredClone(dispatch);
pending.child.conclusion = 'in_progress';
assert.throws(() => validateLiveCIOnly(pending, binding), /child did not finish/);

const wrongCache = structuredClone(child.cache);
const phase = wrongCache.phases[1];
phase.engine_paths.build_dir += '/retired';
assert.throws(() => validateHostedCacheProof(wrongCache, child), err => err.code === 'ERR_ASSERTION' &&
  err.actual?.build_dir === phase.engine_paths.build_dir &&
  err.expected?.build_dir === child.cache.phases[0].engine_paths.build_dir);

const file = 'packed/' + manifest.units[0].file, original = files.get(file);
const payload = gunzipSync(original);
const repack = gzipSync(payload, { level: 1 });
if (sha(repack) === archiveSha256) repack[4] ^= 1;
assert.deepEqual(gunzipSync(repack), payload);
assert.notEqual(sha(repack), archiveSha256);
files.set(file, repack);
assert.throws(verify, err => err.code === 'ERR_ASSERTION' && err.actual === archiveSha256 && err.expected === sha(repack));
files.set(file, original);
verify();
console.log(JSON.stringify({ verified: true, profile: 'linux-loop', archive_sha256: archives,
  binaries: [native.gate, native.checker], identical_payload: true, repack_sha256: sha(repack),
  refused: { wrong_run_id: runId, pending: true, original_key: phase.saved_key, retired_build_dir: phase.engine_paths.build_dir },
  journey_count: summary.journey_counts, subcase_count: summary.subcase_counts }));
