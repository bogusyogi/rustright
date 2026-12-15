// Use RightKit's actual promotion code. A negative is only reached after the
// original joined native qualification and both child witnesses have passed.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { gzipSync, gunzipSync } from 'node:zlib';
import { createHash } from 'node:crypto';

const [source, input] = process.argv.slice(2);
const options = JSON.parse(fs.readFileSync(input, 'utf8'));
const { dir, commit, tree, engine, runId, runAttempt, repository } = options;
const api = await import(pathToFileURL(path.join(source, 'scripts/ci/gate-qualification.mjs')));
const sha = bytes => createHash('sha256').update(bytes).digest('hex');
const read = name => JSON.parse(fs.readFileSync(path.join(dir, name), 'utf8'));
const verify = () => api.validateGateQualification({ dir, commit, tree, engine, runId, runAttempt, repository });
verify();

const hosts = ['windows', 'macos'];
const refused = {};
for (const [i, host] of hosts.entries()) {
  const proof = read('proofs/' + host + '/dispatch.json');
  const child = read('proofs/' + host + '/dispatch-child.json');
  const other = read('proofs/' + hosts[1 - i] + '/dispatch.json');
  const expected = { host, commit, tree, engine, engineSha256: proof.engine.sha256,
    archiveSha256: proof.archive_sha256, runId, runAttempt, repository,
    childReportFile: path.join(dir, 'proofs', host, 'dispatch-child.json') };
  api.validateLiveCIOnly(proof, expected);
  assert.notEqual(proof.child.run_id, other.child.run_id, 'Two independent native dispatches are required');
  // Both are real green runs. Only the id of the returned child changes.
  const unrelated = structuredClone(proof);
  unrelated.child.run_id = other.child.run_id;
  assert.throws(() => api.validateLiveCIOnly(unrelated, expected), /live local-work\/dispatch identity differs/);
  const wrong = structuredClone(child.cache);
  const saved = wrong.phases[1];
  saved.engine_paths.build_dir += '/retired';
  assert.throws(() => api.validateHostedCacheProof(wrong, child), error => error.code === 'ERR_ASSERTION'
    && error.actual?.build_dir === saved.engine_paths.build_dir && error.expected?.build_dir === child.cache.phases[0].engine_paths.build_dir);
  refused[host] = { wrong_run_id: unrelated.child.run_id, actual_run_id: proof.child.run_id,
    dispatch_count: proof.requests.filter(request => !request.reused).length,
    retired_build_dir: saved.engine_paths.build_dir, original_key: saved.saved_key,
    phase_job_ids: child.cache.phases.map(p => p.job_id) };
}

// Recompress the original payload locally in the isolated extracted copy.
// A repack with the same members cannot inherit the original signed-off hash.
const manifest = read('packed/manifest.json');
const file = path.join(dir, 'packed', manifest.units[0].file);
const original = fs.readFileSync(file);
const unpacked = gunzipSync(original);
const changed = gzipSync(unpacked, { level: 1 });
if (sha(changed) === sha(original)) changed[4] ^= 1; // gzip timestamp
assert.deepEqual(gunzipSync(changed), unpacked);
assert.notEqual(sha(changed), sha(original));
try {
  fs.writeFileSync(file, changed);
  assert.throws(verify, /@rightkit\/release: archive bytes differ/);
} finally {
  fs.writeFileSync(file, original);
}
verify();
console.log(JSON.stringify({ verified: true, refused, repack_sha256: sha(changed),
  archive_sha256: manifest.units.map(unit => unit.sha256), identical_payload: true }));
