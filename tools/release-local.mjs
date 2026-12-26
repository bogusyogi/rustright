#!/usr/bin/env node
// Local release of the gate: build the five natives, sign on the Mac and on the Dell, finalize, sign the manifest, verify, upload.
// Run from the primary checkout on the Mac: `node tools/release-local.mjs [--no-upload]`. It builds in that folder only, never in a
// worktree or under scratch (OD-21), and refuses any other checkout. Its outputs go under dist/ (gitignored). See RELEASING.md.
import { spawn, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { checksumsOf, resumeProblems, scratchProblems, tagCommitOf, tagProblems } from "./release-resume.mjs";

const RK = process.env.RIGHTKIT_RELEASE_DIR ?? "/Volumes/D/claude/rightkit/packages/release"; // @rightkit/release's folder on the Mac
const RK_REPO = path.dirname(path.dirname(RK)); // the RightKit checkout the Mac signs with (26 December 2026: refused when dirty, as the Dell refuses)
const DELL = process.env.RUSTRIGHT_DELL_HOST ?? "win"; // the ssh name of the Dell
const NOTARY_PROFILE = "apple-dev-notary";
const KEYCHAIN = { service: "rustright-posix-manifest-p256", account: "rustright-posix-ecdsa-v1" }; // the value is the PEM, base64 on one line
const KEY_FILE = path.join(homedir(), "Library/RustRight/keys/rustright-posix-manifest-p256.pem");
const SCRATCH = "/Volumes/D/scratch"; // OD-21: nothing is built or kept under it
const DELL_SCRIPT = path.join(path.dirname(fileURLToPath(import.meta.url)), "release-dell.ps1");
const TARGETS = [
  ["macos-arm64", "darwin", "arm64", "gate"],
  ["macos-x86_64", "darwin", "amd64", "gate"],
  ["linux-x86_64", "linux", "amd64", "gate"],
  ["linux-arm64", "linux", "arm64", "gate"],
  ["windows-x86_64", "windows", "amd64", "gate.exe"],
];
// The manifests and installers uploaded beside the archives: named here, never found by a pattern (26 December 2026).
const MANIFESTS = ["release-manifest.json", "release-manifest.cat", "release-manifest.sig", "install.sh", "install.ps1", "checksums.json"];

const args = process.argv.slice(2);
if (args.includes("--help") || args.some((a) => a !== "--no-upload")) {
  console.log("usage: node tools/release-local.mjs [--no-upload]\n  --no-upload  do everything but create the GitHub release (a dry run)");
  process.exit(args.includes("--help") ? 0 : 2);
}
const upload = !args.includes("--no-upload");

const fail = (message) => { throw new Error(message); };
function run(cmd, argv, { cwd, env, allowFail = false } = {}) {
  const r = spawnSync(cmd, argv, { cwd, env: { ...process.env, ...env }, encoding: "utf8", maxBuffer: 1 << 28 });
  if (r.error) fail(`${cmd}: ${r.error.message}`);
  if (r.status !== 0 && !allowFail) fail(`${cmd} ${argv.slice(0, 3).join(" ")} failed (${r.status}):\n${`${r.stdout ?? ""}\n${r.stderr ?? ""}`.trim().split("\n").slice(-20).join("\n")}`);
  return r;
}
const step = (text) => console.log(`\n== ${text}`);
const sha256 = (file) => createHash("sha256").update(readFileSync(file)).digest("hex");
const WORKSPACE = "qualification-gate-src"; // the Gate workspace of the gate's own release (.gate.toml)
// What Gate keeps of one class of that workspace: relative path -> { folder, digest } (`gate stored --json`, 26 December 2026).
const storedOutputs = (doc, cls) => {
  const kept = new Map();
  for (const item of doc.workspaces?.[WORKSPACE]?.stored ?? []) {
    if (item.class === cls) for (const [rel, digest] of Object.entries(item.sha256 ?? {})) kept.set(rel, { folder: item.folder, digest });
  }
  return kept;
};
const ssh = (command) => run("ssh", ["-o", "BatchMode=yes", DELL, command]).stdout.trim(); // the Dell's login shell is PowerShell

const root = run("git", ["rev-parse", "--show-toplevel"]).stdout.trim();
// The scratch refusal is judged on the name before the script enters the folder (OD-21, 26 December 2026).
const underScratch = scratchProblems({ root, scratch: SCRATCH });
if (underScratch.length > 0) fail(underScratch.join("; "));
process.chdir(root);
const config = (await import(pathToFileURL(path.join(root, "right-release.config.mjs")).href)).default;
const { version } = config;
const tag = `v${version}`;
const signer = config.directRelease.bootstrap.acceptedPosixManifestSigners[0];

// What makes this checkout the wrong one to release from (OD-21: the main folder, the merged commit, a clean tree). Every
// difference is named, so one refusal shows all of them.
function checkoutProblems({ root, branch, head, originMain, changed, gitDir, commonDir }) {
  const problems = [];
  if (branch !== "main") problems.push(`not on main: the checkout is on ${branch}`);
  if (head !== originMain) problems.push(`HEAD is not origin/main: HEAD is ${head.slice(0, 12)}, origin/main is ${originMain.slice(0, 12)}; release the merged commit only`);
  if (changed.length > 0) problems.push(`the working tree is not clean: ${changed.length} path(s) differ, among them ${changed.slice(0, 5).map((line) => line.slice(3)).join(", ")}`);
  if (gitDir !== commonDir) problems.push(`${root} is a linked worktree: builds run only in the repository's own folder (OD-21)`);
  return problems;
}

step(`preconditions for ${tag}`);
run("git", ["fetch", "-q", "origin", "main"]);
const sha = run("git", ["rev-parse", "HEAD"]).stdout.trim();
const problems = checkoutProblems({
  root,
  branch: run("git", ["rev-parse", "--abbrev-ref", "HEAD"]).stdout.trim(),
  head: sha,
  originMain: run("git", ["rev-parse", "origin/main"]).stdout.trim(),
  changed: run("git", ["status", "--porcelain"]).stdout.split("\n").filter(Boolean),
  gitDir: path.resolve(root, run("git", ["rev-parse", "--git-dir"]).stdout.trim()),
  commonDir: path.resolve(root, run("git", ["rev-parse", "--git-common-dir"]).stdout.trim()),
});
if (problems.length > 0) fail(`this checkout cannot be released: ${problems.join("; ")}`);
// Rule (26 December 2026): the gate's version in qualification-gate/src/cli.go and the release version in right-release.config.mjs are one
// number. A release raises both, or nothing is built. The file is read only after the checkout checks above, so those refusals come first.
const cliPath = path.join(root, "qualification-gate/src/cli.go");
if (!existsSync(cliPath)) fail(`${cliPath} is missing: the gate's version cannot be checked against ${version}; nothing is built`);
const goVersion = /var version = "([^"]+)"/.exec(readFileSync(cliPath, "utf8"))?.[1];
if (goVersion !== version) fail(`the gate's version is ${goVersion} in qualification-gate/src/cli.go but ${version} in right-release.config.mjs: raise both to release ${version}; nothing is built`);
const rkChanges = run("git", ["-C", RK_REPO, "status", "--porcelain"]).stdout.split("\n").filter(Boolean);
if (rkChanges.length > 0) fail(`the RightKit checkout ${RK_REPO} has local changes, and the Mac signs with it: ${rkChanges.slice(0, 10).map((line) => line.slice(3)).join(", ")}; commit or remove them, as the Dell requires`);
{ // the RightKit the Mac signs with is the one the config pins (26 December 2026)
  const pkg = path.join(RK, "package.json");
  if (!existsSync(pkg)) fail(`${pkg} is missing: the RightKit checkout cannot be checked against the pin ${config.rightkitRelease}; nothing is built`);
  const rkVersion = JSON.parse(readFileSync(pkg, "utf8")).version;
  if (rkVersion !== config.rightkitRelease) fail(`the RightKit checkout at ${RK} is @rightkit/release ${rkVersion}, but right-release.config.mjs pins ${config.rightkitRelease}: check out that RightKit, then run this again`);
}
// Gate's own answers for this commit (26 December 2026): its tests passed and its five natives are stored with their sums (Mac);
// the Dell's own Gate build of this commit (Dell). Nothing is built here: the natives are Gate's.
const macStore = run("gate", ["stored", ".", "--commit", sha, "--workspace", WORKSPACE, "--to", "package", "--json"], { allowFail: true });
if (macStore.status !== 0) fail(`no passing stored gate package for ${sha}: run  gate build . --commit ${sha} --workspace ${WORKSPACE} --to package`);
const dellStore = run("ssh", ["-o", "BatchMode=yes", DELL, `gate stored 'D:\\Claude\\rustright' --commit ${sha} --workspace ${WORKSPACE} --to build --json; exit $LASTEXITCODE`], { allowFail: true });
if (dellStore.status !== 0) {
  fail(`the Dell has no passing stored gate build for ${sha}: bring D:\\Claude\\rustright to it and run the same gate build there`);
}
// The Windows binary that is shipped is the one the Dell built and tested for this commit: the digests must be equal (26 December 2026).
const packagedWindows = storedOutputs(JSON.parse(macStore.stdout), "package").get("windows-x86_64/gate.exe");
const dellWindows = storedOutputs(JSON.parse(dellStore.stdout), "build").get("gate.exe");
if (!packagedWindows || !dellWindows || packagedWindows.digest !== dellWindows.digest) {
  // Go writes its build settings into the program, so a difference is usually a setting that one side does not share (27 December 2026):
  // the lines of `go version -m` (the build settings, not the path) that differ are named.
  let differs = "";
  if (packagedWindows && dellWindows) {
    const info = (text) => text.split("\n").filter((line) => line.startsWith("\t"));
    const mac = info(run("go", ["version", "-m", path.join(packagedWindows.folder, "windows-x86_64", "gate.exe")], { allowFail: true }).stdout);
    const dell = info(ssh(`go version -m '${path.win32.join(dellWindows.folder, "gate.exe")}'`));
    const only = (a, b) => a.filter((line) => !b.includes(line));
    const lines = [...only(mac, dell).map((line) => `Mac only:${line}`), ...only(dell, mac).map((line) => `Dell only:${line}`)];
    differs = lines.length > 0 ? `; go version -m differs: ${lines.join(" | ")}` : "; go version -m shows the same settings, so the bytes differ for another reason";
  }
  fail(`the Windows gate.exe packaged on the Mac (${packagedWindows?.digest ?? "none"}) is not the one the Dell built for ${sha} (${dellWindows?.digest ?? "none"})${differs}. Make the two command lines of .gate.toml set the same flags (see RELEASING.md); nothing is signed or published`);
}
// GitHub's green full qualification of this commit is the receipt; no file of this tool's own (26 December 2026).
run("python3", [path.join(root, ".github/scripts/require_qualification.py"), sha, "--repo", config.directRelease.repository]);
console.log(`${config.directRelease.product} ${version} at ${sha}`);

// Outputs go under dist/, which .gitignore names: never a worktree or scratch (OD-21). Removed at the end.
mkdirSync(path.join(root, "dist"), { recursive: true });
const tmp = mkdtempSync(path.join(root, "dist", "release-local-"));
const out = path.join(tmp, "upload");
let dellDir = null;
let dellScript = null;
try {
  step("take the five natives from Gate's store, each checked against its sum (Go is compiled by Gate only)");
  const packaged = storedOutputs(JSON.parse(macStore.stdout), "package");
  for (const [target, , , exe] of TARGETS) {
    const rel = `${target}/${exe}`;
    const item = packaged.get(rel);
    if (!item) fail(`Gate keeps no ${rel} for ${sha}: run  gate build . --commit ${sha} --workspace ${WORKSPACE} --to package`);
    const bin = path.join(tmp, "native", target, "bin");
    mkdirSync(bin, { recursive: true });
    copyFileSync(path.join(item.folder, rel), path.join(bin, exe));
    chmodSync(path.join(bin, exe), 0o755);
    if (sha256(path.join(bin, exe)) !== item.digest) fail(`${rel} in Gate's store does not match its sum: nothing is signed or published`);
    console.log(`took ${target} from Gate`);
  }
  // The Mac's own binary must say the version and the commit being released: the bytes were compiled with the commit stamped (26 December 2026).
  const said = run(path.join(tmp, "native", "macos-arm64", "bin", "gate"), ["version"]).stdout.trim();
  if (said !== `simple-gate ${version} ${sha}`) fail(`the built gate says "${said}", not "simple-gate ${version} ${sha}": nothing is signed or published`);

  step("sign and notarize the macOS binaries (Developer ID, hardened runtime)");
  const mac = ["macos-arm64", "macos-x86_64"].map((t) => path.join(tmp, "native", t, "bin/gate"));
  run("node", [path.join(RK, "sign-macos.mjs"), "--receipt", path.join(tmp, "macos-sign.json"), ...mac]);
  for (const file of mac) run("codesign", ["--verify", "--strict", file]);
  const notary = path.join(tmp, "notary");
  for (const t of ["macos-arm64", "macos-x86_64"]) {
    mkdirSync(path.join(notary, t), { recursive: true });
    copyFileSync(path.join(tmp, "native", t, "bin/gate"), path.join(notary, t, "gate"));
  }
  run("ditto", ["-c", "-k", notary, path.join(tmp, "notary.zip")]);
  // Apple's answer took 164 and 499 seconds on 23 December 2026 and changes no byte of the binaries (--no-staple): the Dell works meanwhile.
  const notarized = new Promise((done) => {
    const child = spawn("node", [path.join(RK, "notarize-macos.mjs"), "--no-staple", "--profile", NOTARY_PROFILE, "--receipt", path.join(tmp, "macos-notarize.json"), path.join(tmp, "notary.zip")], { stdio: ["ignore", "pipe", "pipe"] });
    let said = "";
    for (const stream of [child.stdout, child.stderr]) stream.on("data", (chunk) => { said += chunk; });
    child.on("error", (error) => done(`notarize: ${error.message}`));
    child.on("close", (code) => done(code === 0 ? "" : `notarize failed (${code}):\n${said.trim().split("\n").slice(-20).join("\n")}`));
  });

  step("Windows: sign gate.exe and finalize on the Dell");
  const dellTemp = ssh("[IO.Path]::GetTempPath()");
  dellScript = `${dellTemp}rr-release-dell-${sha.slice(0, 12)}.ps1`;
  run("scp", ["-q", DELL_SCRIPT, `${DELL}:${dellScript.replaceAll("\\", "/")}`]);
  const dellRun = (action, more = "") => ssh(`powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File ${dellScript} ${action} ${more}`);
  const rightkit = run("git", ["-C", path.dirname(path.dirname(RK)), "rev-parse", "HEAD"]).stdout.trim(); // the Dell signs with this RightKit
  // The folder prep makes is known before prep runs: when prep fails part way, the clean below still removes what it made (26 December 2026).
  dellDir = `${dellTemp}rr-release-${sha.slice(0, 12)}`;
  dellDir = dellRun("prep", `-Sha ${sha} -RightKit ${rightkit}`).split("\n").pop().trim();
  const remote = dellDir.replaceAll("\\", "/");
  for (const [target, , , exe] of TARGETS) run("scp", ["-q", path.join(tmp, "native", target, "bin", exe), `${DELL}:${remote}/src/dist/native/${target}/bin/${exe}`]);
  dellRun("finalize", `-Dir ${dellDir}`);
  mkdirSync(out, { recursive: true });
  for (const sub of ["dist/archives", "dist/direct-release"]) run("scp", ["-q", `${DELL}:${remote}/src/${sub}/*`, out]);

  step("Apple's answer on the macOS binaries");
  const refused = await notarized;
  if (refused) fail(refused);

  step("sign release-manifest.sig (ECDSA P-256) and verify");
  let pem;
  const kc = run("security", ["find-generic-password", "-s", KEYCHAIN.service, "-a", KEYCHAIN.account, "-w"], { allowFail: true });
  if (kc.status === 0) pem = Buffer.from(kc.stdout.trim(), "base64").toString("utf8");
  else if (existsSync(KEY_FILE)) pem = readFileSync(KEY_FILE, "utf8");
  else fail(`no manifest signing key: Keychain ${KEYCHAIN.service}/${KEYCHAIN.account} or ${KEY_FILE}`);
  const boot = await import(pathToFileURL(path.join(RK, "direct-bootstrap.mjs")).href);
  const manifestPath = path.join(out, "release-manifest.json");
  const signaturePath = path.join(out, "release-manifest.sig");
  boot.signReleaseManifestPosix({ manifestPath, signaturePath, privateKeyPem: pem, keyId: signer.id });
  pem = "";
  if (!boot.verifyReleaseManifestPosix({ manifestPath, signaturePath, publicKeyPem: signer.publicKeyPem })) fail("release-manifest.sig does not verify against the pinned public key");

  step("verify the assets");
  const sums = JSON.parse(readFileSync(path.join(out, "checksums.json"), "utf8")).assets;
  for (const [name, want] of Object.entries(sums)) if (!existsSync(path.join(out, name)) || sha256(path.join(out, name)) !== want) fail(`${name} does not match checksums.json`);
  // P235 (26 December 2026): exactly these files are uploaded, the archives the config names and the manifests above; nothing else in the folder.
  const assets = [...new Set([...config.directRelease.assets.map((a) => a.name), ...MANIFESTS])].sort();
  for (const name of assets) if (!existsSync(path.join(out, name))) fail(`missing ${name}`);
  console.log(`${assets.length} assets, ${Object.keys(sums).length} checksums verified`);

  if (!upload) console.log(`\n--no-upload: would create ${tag} at ${sha} with\n  ${assets.join("\n  ")}`);
  else {
    const repo = config.directRelease.repository;
    // The release is made as a draft, and published last (26 December 2026). A draft is not public, so a stop before the last
    // step leaves a draft whose files a second try replaces. A published release is never changed here: see resumeProblems.
    const publish = () => {
      const held = JSON.parse(run("gh", ["release", "view", tag, "--repo", repo, "--json", "assets"]).stdout).assets;
      const wrong = assets.filter((n) => held.find((a) => a.name === n)?.digest !== `sha256:${sha256(path.join(out, n))}`);
      if (wrong.length > 0) fail(`GitHub does not hold this run's ${wrong.join(", ")}; ${tag} stays a draft, nothing is published`);
      run("gh", ["release", "edit", tag, "--repo", repo, "--draft=false"]);
      console.log(`published ${tag}`);
    };
    const existing = run("gh", ["release", "view", tag, "--repo", repo, "--json", "tagName,targetCommitish,assets,isDraft"], { allowFail: true });
    if (existing.status === 0 && JSON.parse(existing.stdout).isDraft) {
      const draft = JSON.parse(existing.stdout);
      if (draft.targetCommitish !== sha) fail(`${tag} is a draft made from ${draft.targetCommitish}, not ${sha}: delete that draft on GitHub, then run this again`);
      const refusal = tagProblems({ tag, sha, tagCommit: tagCommitOf(run("git", ["ls-remote", "--tags", "origin", `refs/tags/${tag}`, `refs/tags/${tag}^{}`]).stdout, tag) });
      if (refusal.length > 0) fail(`${refusal.join("; ")}; nothing is changed`);
      step(`replace the files of the draft ${tag} with this run's, then publish it`);
      for (const asset of draft.assets) run("gh", ["release", "delete-asset", tag, asset.name, "--repo", repo, "--yes"]);
      run("gh", ["release", "upload", tag, ...assets.map((n) => path.join(out, n)), "--repo", repo]);
      publish();
    } else if (existing.status === 0) { // P234 (26 December 2026): an earlier run made this release and stopped. It is resumed only when it is this commit's: the tag on origin names this commit, and each file it holds has this run's digest (GitHub's, or checksums.json's). The missing files are uploaded; another file under the same name is refused, never overwritten.
      const info = JSON.parse(existing.stdout);
      const tagCommit = tagCommitOf(run("git", ["ls-remote", "--tags", "origin", `refs/tags/${tag}`, `refs/tags/${tag}^{}`]).stdout, tag);
      const local = new Map(assets.map((n) => [n, { size: statSync(path.join(out, n)).size, sha256: sha256(path.join(out, n)) }]));
      let publishedSums = null;
      if (info.assets.some((a) => !a.digest && local.has(a.name)) && info.assets.some((a) => a.name === "checksums.json")) {
        const published = path.join(tmp, "published");
        mkdirSync(published, { recursive: true });
        run("gh", ["release", "download", tag, "--repo", repo, "--pattern", "checksums.json", "--dir", published]);
        publishedSums = checksumsOf(readFileSync(path.join(published, "checksums.json"), "utf8"));
      }
      const problems = resumeProblems({ tag, sha, tagName: info.tagName, tagCommit, targetCommitish: info.targetCommitish, assets: info.assets, local, publishedSums, wanted: assets });
      if (problems.length > 0) fail(`${problems.join("; ")}; nothing is overwritten`);
      const have = new Set(info.assets.map((a) => a.name));
      const missing = assets.filter((n) => !have.has(n));
      // A public release is changed by no run (RELEASING.md): its missing files are a refusal, and nothing is uploaded (26 December 2026).
      if (missing.length > 0) fail(`${tag} is public and lacks ${missing.join(", ")}: a public release is changed by no run, so nothing is uploaded; delete it on GitHub only if Adrian decides, then run this again`);
      console.log(`${tag} exists: 0 missing uploaded, ${assets.length} kept`);
    } else {
    // The same refusal as the resume path: a tag that already names another commit is never moved or reused (26 December 2026).
    const tagCommit = tagCommitOf(run("git", ["ls-remote", "--tags", "origin", `refs/tags/${tag}`, `refs/tags/${tag}^{}`]).stdout, tag);
    const refusal = tagProblems({ tag, sha, tagCommit });
    if (refusal.length > 0) fail(`${refusal.join("; ")}; nothing is created`);
    step(`create ${tag} as a draft`);
    const notes =`RustRight Gate ${version} (${sha}) for macOS (arm64, x86_64), Windows (x86_64), and Linux (x86_64, arm64). Packaged with @rightkit/release direct-release: macOS binaries are Apple Developer ID signed (${config.directRelease.bootstrap.macosTeamId}) and notarized; Windows binary and release-manifest.cat are signed with Microsoft Artifact Signing; release-manifest.sig is ECDSA P-256 signed. Install or update in one command via install.sh or install.ps1.`;
    run("gh", ["release", "create", tag, ...assets.map((n) => path.join(out, n)), "--repo", config.directRelease.repository, "--target", sha, "--draft", "--title", `RustRight Gate ${version}`, "--notes", notes]);
    publish();
    }
  }
} finally {
  if (dellScript) {
    try { if (dellDir) ssh(`powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File ${dellScript} clean -Dir ${dellDir}`); ssh(`Remove-Item -Force ${dellScript}`); }
    catch (e) { console.error(`Dell cleanup: ${e.message}`); }
  }
  rmSync(tmp, { recursive: true, force: true });
}
