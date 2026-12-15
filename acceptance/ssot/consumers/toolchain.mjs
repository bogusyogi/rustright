// Supply the callbacks from qualify-gate-package to the production C05 journey.
// That journey owns the two children, observes Rustup and interrupts its own
// delegate only after real installation progress and second-home admission.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

const [source, pkg, engine, probe] = process.argv.slice(2);
const load = (file) => import(pathToFileURL(file));
const { toolchainJourney } = await load(path.join(source, "scripts/ci/gate-toolchain-journey.mjs"));
const { GATE_COMMIT } = await load(path.join(pkg, "gate/gate-pin.mjs"));
assert.equal(GATE_COMMIT, engine, "packed entry requires a different engine");
const read = (file) => JSON.parse(fs.readFileSync(file, "utf8"));
const entry = path.join(pkg, read(path.join(pkg, "package.json")).bin["rightkit-gate"]);
const env = process.env;
const repo = fs.mkdtempSync(path.join(env.RUNNER_TEMP, "source-"));
const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8" }).trim();
git("init", "-q");
git("config", "core.autocrlf", "false");
const write = (file, text) => fs.writeFileSync(path.join(repo, file), text);
function commit(message) {
  git("add", ".");
  git("-c", "user.name=Gate acceptance", "-c", "user.email=gate@example.invalid", "commit", "-qm", message);
  return git("rev-parse", "HEAD");
}
const evidence = path.join(env.RUNNER_TEMP, "gate-proof", "toolchain");
const events = path.join(evidence, "rustup.jsonl");
const save = (name, data) => fs.writeFileSync(path.join(evidence, name), JSON.stringify(data, null, 2) + "\n");
function run(args, expectedExit, pattern, cwd, revision, environment) {
  const argv = [entry, ...args, "--repo", cwd, "--commit", revision, "--json"];
  const result = spawnSync(process.execPath, argv, {
    env: environment, cwd, encoding: "utf8", windowsHide: true, timeout: 90000,
  });
  save(args[1] + ".json", { argv, status: result.status, stdout: result.stdout, stderr: result.stderr });
  if (result.error) throw result.error;
  assert.equal(result.status, expectedExit, result.stderr + result.stdout);
  assert.match(result.stdout + result.stderr, pattern);
  const reply = JSON.parse(result.stdout);
  assert.equal(reply.door.exit_code, expectedExit);
  assert.equal(reply.door.engine_commit, engine);
  assert.equal(reply.commit, revision);
  if (args[1] === "preflight") {
    const check = reply.class_a.checks.find(row => row.id === "pinned-rustc-version");
    const root = path.join(environment.RUSTUP_HOME, "toolchains");
    save("preflight-state.json", {
      check, log: fs.readFileSync(check.log, "utf8"),
      installed: fs.existsSync(root) ? fs.readdirSync(root) : [],
      ledger: fs.existsSync(events) ? fs.readFileSync(events, "utf8") : "",
    });
  }
  return reply;
}

// Capture the state after the failed installer released the lock, while its
// successor is working. A final marker alone cannot tell us who created it.
function observeRecovery() {
  if (!fs.existsSync(events)) return;
  const lines = fs.readFileSync(events, "utf8").split("\n");
  lines.pop(); // a writer may be appending the last line
  const rows = lines.map(JSON.parse).filter(row => row.auto_install_set === false);
  const starts = rows.filter(row => row.kind === "rustup-start");
  const exited = rows.filter(row => row.kind === "rustup-exit");
  if (starts.length !== 2 || exited.length !== 1 || exited[0].code === 0) return;
  const marker = path.join(starts[1].cwd, ".installed");
  save("interrupted-state.json", {
    marker, exists: fs.existsSync(marker), observed_ms: Date.now(),
    interrupted: exited[0], successor: starts[1],
  });
  clearInterval(observer);
}
const observer = setInterval(observeRecovery, 25);
try {
  await toolchainJourney({ pkg, env, run, repo, write, commit, engine, probe });
} finally {
  clearInterval(observer);
}
