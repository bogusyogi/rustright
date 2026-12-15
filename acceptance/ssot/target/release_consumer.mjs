// Thin adapter. Every acceptance decision and record comes from the selected
// RightKit production code. There is no injected gate, spawn, or stored reply.
import {readFileSync} from 'node:fs';
import path from 'node:path';
import {createHash} from 'node:crypto';
import {pathToFileURL} from 'node:url';

const [operation, file] = process.argv.slice(2);
const input = JSON.parse(readFileSync(file, 'utf8'));
const load = rel => import(pathToFileURL(path.join(process.env.SSOT_CONSUMER, rel)));
const {readGateStored, gateAdmissionRecord, gateAdmissionRefusal} = await load('gate-release-admission.mjs');
const {workspace, repo, commit} = input;
const emit = result => console.log(JSON.stringify(result));

if (operation === 'read') {
  const stored = readGateStored({workspace, repo, commit});
  const record = gateAdmissionRecord({stored, commit});
  emit({stored, record});
  if (!record) process.exitCode = 1;
} else if (operation === 'admit') {
  let response;
  const refusal = gateAdmissionRefusal({
    commit, gateAdmission: input.record, files: input.files,
    readStored: request => {
      response = readGateStored({...request, repo, workspace});
      return response;
    }
  });
  emit({refusal, stored: response});
  if (refusal !== null) process.exitCode = 1;
} else if (operation === 'verify-updater') {
  const {resolveUpdaterTrust, assertUpdaterKeyId, assertUpdaterSignature} = await load('github-updater-release.mjs');
  const {configuredPublicKey, configuredKeyId, app} = input;
  const trust = resolveUpdaterTrust({configuredPublicKey, configuredKeyId, app});
  const signature = readFileSync(input.signature, 'utf8');
  const bytes = readFileSync(input.path);
  assertUpdaterKeyId(signature, trust.keyId, 'fixture signature', {app});
  try {
    assertUpdaterSignature(bytes, signature, trust.publicKey);
    emit({verified: true, keyId: trust.keyId, publicKey: trust.publicKey, signature,
      sha256: createHash('sha256').update(bytes).digest('hex')});
  } catch (error) {
    if (error.code !== 'PUBLICATION_SIGNATURE_INVALID') throw error;
    emit({verified: false, code: error.code, message: error.message});
    process.exitCode = 1;
  }
} else if (operation === 'private-dry-run') {
  const {uploadVerifiedR2File} = await load('r2-verified-upload.mjs');
  // This entry point checks the physical file against its gate evidence, then
  // returns before token access, request construction or upload.
  const artifact = await uploadVerifiedR2File(input.path, input.evidence, input.key,
                                             'private', {dryRun: true});
  emit({file: artifact.file, sha256: artifact.sha256, sizeBytes: artifact.sizeBytes});
} else throw new Error('Unknown release consumer operation');
