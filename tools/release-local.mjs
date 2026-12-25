#!/usr/bin/env node
// Local release of the gate: build the five natives, sign on the Mac and on the Dell, finalize, sign the manifest, verify, upload.
// Run from the primary checkout on the Mac: `node tools/release-local.mjs [--no-upload]`. See RELEASING.md.
import { spawn, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { checksumsOf, resumeProblems, tagCommitOf, tagProblems } from "./release-resume.mjs";

const RK = process.env.RIGHTKIT_RELEASE_DIR ?? "/Volumes/D/claude/rightkit/packages/release"; // @rightkit/release's folder on the Mac
const DELL = process.env.RUSTRIGHT_DELL_HOST ?? "win"; // the ssh name of the Dell
const NOTARY_PROFILE = "apple-dev-notary";
const KEYCHAIN = { service: "rustright-posix-manifest-p256", account: "rustright-posix-ecdsa-v1" }; // the value is the PEM, base64 on one line
const KEY_FILE = path.join(homedir(), "Library/RustRight/keys/rustright-posix-manifest-p256.pem");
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
const ssh = (command) => run("ssh", ["-o", "BatchMode=yes", DELL, command]).stdout.trim(); // the Dell's login shell is PowerShell

const root = run("git", ["rev-parse", "--show-toplevel"]).stdout.trim();
process.chdir(root);
const config = (await import(pathToFileURL(path.join(root, "right-release.config.mjs")).href)).default;
const { version } = config;
const tag = `v${version}`;
const signer = config.directRelease.bootstrap.acceptedPosixManifestSigners[0];

step(`preconditions for ${tag}`);
run("git", ["fetch", "-q", "origin", "main"]);
const sha = run("git", ["rev-parse", "HEAD"]).stdout.trim();
if (run("git", ["rev-parse", "--abbrev-ref", "HEAD"]).stdout.trim() !== "main") fail("not on main");
if (sha !== run("git", ["rev-parse", "origin/main"]).stdout.trim()) fail("HEAD is not origin/main");
if (run("git", ["status", "--porcelain"]).stdout.trim()) fail("the working tree is not clean");
if (run("gate", ["stored", ".", "--commit", sha, "--workspace", "qualification-gate-src", "--to", "build"], { allowFail: true }).status !== 0) {
  fail(`no passing stored gate build for ${sha}: run  gate build . --commit ${sha} --workspace qualification-gate-src`);
}
if (run("ssh", ["-o", "BatchMode=yes", DELL, `gate stored 'D:\\Claude\\rustright' --commit ${sha} --workspace qualification-gate-src --to build; exit $LASTEXITCODE`], { allowFail: true }).status !== 0) {
  fail(`the Dell has no passing stored gate build for ${sha}: bring D:\\Claude\\rustright to it and run the same gate build there`);
}
// GitHub's green full qualification of this commit is the receipt; no file of this tool's own (26 December 2026).
run("python3", [path.join(root, ".github/scripts/require_qualification.py"), sha, "--repo", config.directRelease.repository]);
console.log(`${config.directRelease.product} ${version} at ${sha}`);

const base = existsSync("/Volumes/D/scratch") ? "/Volumes/D/scratch" : tmpdir();
const tmp = mkdtempSync(path.join(base, "release-local-"));
const src = path.join(tmp, "src");
const out = path.join(tmp, "upload");
let dellDir = null;
let dellScript = null;
try {
  step("build the five natives from a clean checkout of the commit");
  run("git", ["worktree", "add", "-q", "--detach", src, sha]);
  for (const [target, goos, goarch, exe] of TARGETS) {
    const bin = path.join(src, "dist/native", target, "bin");
    mkdirSync(bin, { recursive: true });
    run("go", ["build", "-trimpath", "-buildvcs=false", "-ldflags", `-X main.commit=${sha}`, "-o", path.join(bin, exe), "."],
      { cwd: path.join(src, "qualification-gate/src"), env: { CGO_ENABLED: "0", GOOS: goos, GOARCH: goarch, GOFLAGS: "-mod=readonly" } });
    console.log(`built ${target}`);
  }

  step("sign and notarize the macOS binaries (Developer ID, hardened runtime)");
  const mac = ["macos-arm64", "macos-x86_64"].map((t) => path.join(src, "dist/native", t, "bin/gate"));
  run("node", [path.join(RK, "sign-macos.mjs"), "--receipt", path.join(tmp, "macos-sign.json"), ...mac]);
  for (const file of mac) run("codesign", ["--verify", "--strict", file]);
  const notary = path.join(tmp, "notary");
  for (const t of ["macos-arm64", "macos-x86_64"]) {
    mkdirSync(path.join(notary, t), { recursive: true });
    copyFileSync(path.join(src, "dist/native", t, "bin/gate"), path.join(notary, t, "gate"));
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
  dellDir = dellRun("prep", `-Sha ${sha} -RightKit ${rightkit}`).split("\n").pop().trim();
  const remote = dellDir.replaceAll("\\", "/");
  for (const [target, , , exe] of TARGETS) run("scp", ["-q", path.join(src, "dist/native", target, "bin", exe), `${DELL}:${remote}/src/dist/native/${target}/bin/${exe}`]);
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
    const existing = run("gh", ["release", "view", tag, "--repo", repo, "--json", "tagName,targetCommitish,assets"], { allowFail: true });
    if (existing.status === 0) { // P234 (26 December 2026): an earlier run made this release and stopped. It is resumed only when it is this commit's: the tag on origin names this commit, and each file it holds has this run's digest (GitHub's, or checksums.json's). The missing files are uploaded; another file under the same name is refused, never overwritten.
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
      if (missing.length > 0) {
        step(`upload the ${missing.length} files ${tag} lacks`);
        run("gh", ["release", "upload", tag, ...missing.map((n) => path.join(out, n)), "--repo", repo]);
      }
      console.log(`${tag} exists: ${missing.length} missing uploaded, ${assets.length - missing.length} kept`);
    } else {
    // The same refusal as the resume path: a tag that already names another commit is never moved or reused (26 December 2026).
    const tagCommit = tagCommitOf(run("git", ["ls-remote", "--tags", "origin", `refs/tags/${tag}`, `refs/tags/${tag}^{}`]).stdout, tag);
    const refusal = tagProblems({ tag, sha, tagCommit });
    if (refusal.length > 0) fail(`${refusal.join("; ")}; nothing is created`);
    step(`create ${tag}`);
    const notes =`RustRight Gate ${version} (${sha}) for macOS (arm64, x86_64), Windows (x86_64), and Linux (x86_64, arm64). Packaged with @rightkit/release direct-release: macOS binaries are Apple Developer ID signed (${config.directRelease.bootstrap.macosTeamId}) and notarized; Windows binary and release-manifest.cat are signed with Microsoft Artifact Signing; release-manifest.sig is ECDSA P-256 signed. Install or update in one command via install.sh or install.ps1.`;
    run("gh", ["release", "create", tag, ...assets.map((n) => path.join(out, n)), "--repo", config.directRelease.repository, "--target", sha, "--title", `RustRight Gate ${version}`, "--notes", notes]);
    console.log(`published ${tag}`);
    }
  }
} finally {
  if (dellScript) {
    try { if (dellDir) ssh(`powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File ${dellScript} clean -Dir ${dellDir}`); ssh(`Remove-Item -Force ${dellScript}`); }
    catch (e) { console.error(`Dell cleanup: ${e.message}`); }
  }
  run("git", ["worktree", "remove", "--force", src], { allowFail: true });
  rmSync(tmp, { recursive: true, force: true });
}
