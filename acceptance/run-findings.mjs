// Linux comparison of the two SSOT inventories and the separate defect suites.
// Run after preparing the exact RightKit pair. Failed probes leave this command red.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { execFileSync, spawnSync } from "node:child_process";
import { run } from "node:test";

const engine = fileURLToPath(new URL("../", import.meta.url));
const src = path.join(engine, "qualification-gate/src");
const [kit, bin, out] = process.argv.slice(2).map(p => path.resolve(p));
assert.equal(process.platform, "linux");
assert.ok(out, "Usage: node acceptance/run-findings.mjs RIGHTKIT GATE_BIN NEW_OUTPUT");
const read = file => fs.readFileSync(file, "utf8");
const write = (file, value) => fs.writeFileSync(path.join(out, file), JSON.stringify(value, null, 2) + "\n");
const git = (cwd, ...args) => execFileSync("git", args, { cwd, encoding: "utf8" }).trim();
const revision = git(engine, "rev-parse", "HEAD");
const pair = git(kit, "rev-parse", "HEAD");
for (const cwd of [kit, engine]) assert.equal(git(cwd, "status", "--porcelain"), "", "dirty checkout " + cwd);
const fromKit = rel => import(pathToFileURL(path.join(kit, rel)));
const { GATE_COMMIT } = await fromKit("packages/release/gate/gate-pin.mjs");
assert.equal(GATE_COMMIT, revision);
const gate = path.join(bin, "gate");
assert.ok(execFileSync(gate, ["version"], { encoding: "utf8" }).includes(revision));
const { trackerRows } = await fromKit("scripts/ci/gate-tracker.mjs");
const docs = path.join(kit, "docs/gate-acceptance");
const { numbered, extra } = trackerRows(read(path.join(docs, "README.md")), JSON.parse(read(path.join(docs, "tracker-data.json"))));
const rows = [...numbered, ...extra];
const { records } = JSON.parse(read(path.join(engine, "acceptance/ssot/catalogue/requirements.json")));
assert.deepEqual([numbered.length, extra.length], [215, 77]);
assert.deepEqual(rows.map(r => r.id).sort(), records.map(r => r.id).sort());
assert.equal(new Set(rows.map(r => r.id)).size, 292);
fs.mkdirSync(out);
const results = new Map();
const put = (key, state, reason = "") => {
  assert.ok(!results.has(key), "duplicate result: " + key);
  results.set(key, { key, state, reason });
};
const bindings = new Map();
for (const row of rows) {
  const keys = row.tests.filter(t => t.file?.includes("finding") && t.hosts.includes("linux")).map(t => t.key);
  if (row.id === "L154") keys.push("managed:L154");
  bindings.set(row.id, [...new Set(keys)]);
}
const expected = new Set([...bindings.values()].flat());
const env = { ...process.env, RK_SSOT_GATE_BIN: bin, RK_GATE_STANDARD: path.join(bin, "gate-standard"),
  RK_REAL_GATE: gate, RUSTRIGHT_SRC: engine, RUSTRIGHT_ENGINE_DIR: engine };
const goNames = fs.readdirSync(path.join(src, "e2e")).filter(f => f.endsWith("_finding_test.go"))
  .flatMap(f => [...read(path.join(src, "e2e", f)).matchAll(/^func (Test\w+)\(/gm)].map(m => m[1]));
assert.deepEqual(new Set(goNames.map(n => "gate/e2e:" + n)), new Set([...expected].filter(k => k.startsWith("gate/e2e:"))));
assert.ok(goNames.length);
const go = spawnSync("go", ["test", "-count=1", "-timeout=25m", "-json", "-tags=openfailure", "-run",
  "^(" + goNames.join("|") + ")$", "./e2e"], { env, cwd: src, encoding: "utf8", maxBuffer: 128 * 1024 * 1024 });
if (go.error) throw go.error;
fs.writeFileSync(path.join(out, "go.jsonl"), go.stdout);
fs.writeFileSync(path.join(out, "go.stderr"), go.stderr);
const messages = new Map();
for (const line of go.stdout.trim().split("\n").filter(Boolean)) {
  const { Test, Action, Output } = JSON.parse(line);
  if (!Test) continue;
  const name = Test.split("/")[0];
  if (Output && /\.go:\d+:/.test(Output) && !messages.has(name)) messages.set(name, Output.trim());
  if (name === Test && ["pass","fail","skip"].includes(Action)) put("gate/e2e:" + name, Action, messages.get(name));
}
const managed = spawnSync(process.execPath, ["scripts/ci/hosted/gate-ssot-r2-preflight-b-managed.mjs"],
  { env, cwd: kit, encoding: "utf8", timeout: 300000 });
put("managed:L154", managed.status === 0 ? "pass" : "fail", managed.error?.message ?? managed.stdout + managed.stderr);
const dir = "scripts/ci/hosted";
const files = fs.readdirSync(path.join(kit, dir)).filter(f => /^gate-ssot-r\d+-.+?-findings?\.test\.mjs$/.test(f)
  && !f.includes("-windows-") && !f.includes("-macos-")).map(f => path.join(kit, dir, f));
Object.assign(process.env, env);
for await (const {type, data} of run({ files, cwd: kit, concurrency: 2, timeout: 300000 })) {
  if (data.nesting !== 0 || !["test:pass","test:fail"].includes(type)) continue;
  const key = path.relative(kit, data.file) + ":" + data.name;
  const error = data.details?.error;
  put(key, data.skip || data.todo ? "skip" : type.slice(5), error?.cause?.message ?? error?.message);
}
for (const key of expected) if (!results.has(key)) put(key, "missing");
const unmapped = [...results.keys()].filter(k => !expected.has(k));
const count = values => values.reduce((out, v) => { out[v] = (out[v] ?? 0) + 1; return out; }, {});
const matrix = rows.map(row => {
  const r = records.find(r => r.id === row.id);
  const keys = bindings.get(row.id);
  const states = keys.map(k => results.get(k).state);
  const observation = states.length === 0 ? "no finding probe" : states.some(s => s === "skip" || s === "missing")
    ? "incomplete" : states.includes("fail") ? "fail" : "pass";
  return { id: row.id, title: r.title, engineScope: r.gate_runtime_obligation, rightkitScope: !row.outside,
    historicalStatus: row.snapshotStatus, observation, findingProbes: keys, controls: r.case_ids,
    references: row.tests.map(t => t.key ?? t.name), remaining: row.remaining ?? "", finding: row.finding ?? "" };
});
const summary = { revision, pair, goExit: go.status, probes: count([...results.values()].map(t => t.state)), unmapped,
  observations: count(matrix.map(r => r.observation)), scopeDifferences: matrix.filter(r => r.engineScope !== r.rightkitScope).map(r => r.id) };
write("results.json", {summary, tests: [...results.values()], matrix});
const csv = a => a.map(v => '"' + String(Array.isArray(v) ? v.join(" | ") : v).replaceAll('"', '""') + '"').join(",");
fs.writeFileSync(path.join(out, "records.csv"), [csv(Object.keys(matrix[0])), ...matrix.map(r => csv(Object.values(r)))].join("\r\n") + "\r\n");
console.log(JSON.stringify(summary));
for (const cwd of [kit, engine]) assert.equal(git(cwd, "status", "--porcelain"), "", "tests changed " + cwd);
if (go.status !== 0 || unmapped.length || summary.probes.pass !== expected.size) process.exitCode = 1;
