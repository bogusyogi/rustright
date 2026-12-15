// Exercise the pinned production template, parser and drift comparison.
// This local fixture has no remote and never dispatches a workflow.
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
import assert from "node:assert/strict";

const [operation, root, repo] = process.argv.slice(2);
const load = (file) => import(pathToFileURL(path.join(root, file)));
if (operation === "generate") {
  const { loadManifest, RUSTRIGHT_GATE } = await load("packages/ci/manifest.mjs");
  const { renderLanes } = await load("packages/ci/sync.mjs");
  const { GATE_COMMIT } = await load("packages/release/gate/gate-pin.mjs");
  const manifest = loadManifest(repo);
  assert.equal(manifest.ok, true, manifest.errors.join("\n"));
  const outputs = renderLanes(manifest.manifest, repo);
  assert.deepEqual(outputs.map(f => [f.lane, f.filename]), [["ci", "ci.yml"]]);
  console.log(JSON.stringify({ pin: RUSTRIGHT_GATE, door: GATE_COMMIT, content: outputs[0].content }));
} else if (operation === "compare") {
  const { driftCommand } = await load("packages/ci/drift.mjs");
  const { parseYaml } = await load("scripts/ci/workflow-yaml.mjs");
  const source = fs.readFileSync(path.join(repo, ".github/workflows/ci.yml"), "utf8");
  const document = parseYaml(source);
  // File findings are independent of driftCommand's repository visibility
  // result. A private or unknown remote cannot witness a file mismatch.
  const { ok, findings, errors } = await driftCommand(repo);
  console.log(JSON.stringify({ ok, errors, findings, document }));
} else {
  throw new Error("Unsupported operation " + operation);
}
