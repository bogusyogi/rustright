// Cargo names each libtest executable with a hash. Stage only the three
// artifacts Cargo reported for this invocation. Never search a target tree.
import fs from "node:fs";
import path from "node:path";

const target = fs.realpathSync(process.env.GATE_TARGET_DIR);
const roots = [target, fs.realpathSync(process.env.GATE_BUILD_DIR)];
const manifest = fs.realpathSync("Cargo.toml");
const names = ["release", "app_launch", "first_run"];
const found = new Map();
const lines = fs.readFileSync(".gate-artifacts.json", "utf8").trim().split(/\r?\n/);
const finished = JSON.parse(lines.pop());
if (finished.reason !== "build-finished" || finished.success !== true) throw new Error("incomplete Cargo listing");
for (const line of lines) {
  const row = JSON.parse(line);
  if (row.reason !== "compiler-artifact" || !row.target.kind.includes("test") ||
      !names.includes(row.target.name) || fs.realpathSync(row.manifest_path) !== manifest) continue;
  const name = row.target.name;
  if (found.has(name) || !row.profile.test || !path.isAbsolute(row.executable) ||
      !fs.lstatSync(row.executable).isFile()) throw new Error("invalid or duplicate test artifact for " + name);
  const file = fs.realpathSync(row.executable);
  if (!roots.some((root) => {
    const rel = path.relative(root, file);
    return !path.isAbsolute(rel) && !rel.startsWith(".." + path.sep);
  })) throw new Error("artifact outside gate directories");
  found.set(name, file);
}
for (const name of names) {
  if (!found.has(name)) throw new Error("missing test artifact for " + name);
}
for (const [name, source] of found) {
  const dest = path.join(target, "journey-" + name + ".exe");
  const tmp = dest + "." + process.pid + ".tmp";
  fs.copyFileSync(source, tmp, fs.constants.COPYFILE_EXCL);
  fs.renameSync(tmp, dest);
}
