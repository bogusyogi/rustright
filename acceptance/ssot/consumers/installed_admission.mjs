// Exercise actual promotion checks without contacting any publication provider.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

const [release, configName, sealedDir, commit, platform, mode] = process.argv.slice(2);
const load = file => import(pathToFileURL(path.join(release, file)));
const { verifySealedRelease } = await load("release-state.mjs");
const { gateAdmissionRefusal, readGateStored } = await load("gate-release-admission.mjs");
const { admitInstalledQa } = await load("release-qa-audit.mjs");
const { selectSealedInstaller } = await load("release-qa-installed.mjs");
const repoRoot = process.cwd();
const { manifest } = verifySealedRelease(sealedDir);
assert.equal(manifest.commit, commit);
assert.equal(path.basename(path.dirname(sealedDir)), manifest.releaseId);
const readStored = args => readGateStored({ ...args, repo: repoRoot });
const refusal = gateAdmissionRefusal({ commit, readStored, files: manifest.files, gateAdmission: manifest.gateAdmission });
assert.equal(refusal, null, refusal ?? "");
const installer = selectSealedInstaller({ files: manifest.files, platform });
const sha256 = file => createHash("sha256").update(readFileSync(file)).digest("hex");
const identity = { release: manifest.releaseId, commit, installer,
  sha256: sha256(path.join(sealedDir, installer)), seal: sha256(path.join(sealedDir, "release-manifest.json")) };
if (mode === "inspect") {
  console.log(JSON.stringify(identity));
} else {
  let decision;
  try {
    // No hooks, mocked receipt, key or policy override. A warning is recorded
    // separately and cannot count as refusal to publish.
    decision = admitInstalledQa({ repoRoot, manifest, platform, configName,
      releaseConfigSha256: sha256(configName) });
  } catch (error) {
    if (error.code !== "QA_ADMISSION_REFUSED" || mode !== "missing" ||
        !error.message.includes("no installed QA receipt for " + manifest.releaseId + " (" + platform + ")")) throw error;
    decision = { status: "refused", code: error.code, reason: error.message };
  }
  console.log(JSON.stringify({ ...identity, decision }));
}
