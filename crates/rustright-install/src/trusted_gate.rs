//! `rustright-install trusted-gate --version <x.y.z> --config <host config.json> --out <candidate.json> [--managed-root <dir>] [--adapter-script <id>=<source file> ...]`:
//! installs the trusted gate the broker admits builds from, and writes the config candidate that pins it. Port of `tools/install/trusted-gate.mjs`, same arguments,
//! same output, same exit statuses.
//!
//! Installing a gate version is RightKit's step, not the installer's; RightKit runs this. The broker's admission names one gate entry by path and sha256
//! (`admission.trustedEntry`, `rustright-config` `validate_trusted_entry`); this makes that entry from a PUBLISHED `@rightkit/release` version (RightKit publishes
//! only from CI after qualification), never from a checkout.
//!
//! 1. Downloads `@rightkit/release@<version>`'s registry tarball and requires its integrity to equal the registry's `dist.integrity`.
//! 2. `pnpm add`s that tarball (no lifecycle scripts, hoisted, copied files) into a fresh folder, lists every file with its sha256 (the manifest), names the folder
//!    `<managed root>/trusted-gates/candidates/<sha256 of the manifest>`, writes `<name>.manifest.txt` beside it, and makes the folder read-only. A candidate is
//!    not the trusted gate: the host gate lists only the digest-named folders directly under `trusted-gates/`. The folder's root holds
//!    `trusted-gate-source.json`, the archive it was installed from (npm integrity and sha256), under the same seal.
//! 3. Writes `--out`: the host config with ONLY `admission.trustedEntry = {path, sha256}` of `node_modules/@rightkit/release/bin/rightkit-gate.mjs` changed, plus,
//!    per `--adapter-script`, that adapter repointed at a digest-named, read-only copy of the named script. Socket, pipe, external root and activation fence are left
//!    as they are (README "Changing the shape of the config"). The cutover applies it with `--config-next`.
//!
//! `--from-run <id>` stages the candidate from the archive that RightKit CI run packed, before the release is published (GATE-CONTRACT NN31: tested
//! before publication). The run authenticates the archive, never the caller; see `ci_archive`. It is a candidate like any other, and `promote` makes
//! it trusted only once the registry serves the same bytes.
//!
//! Nothing here edits the live config, starts a build or prints a credential.
//!
//! `rustright-install trusted-gate promote --sealed <sha256> --receipt <contract-test-receipt.json> [--managed-root <dir>]` makes a candidate the trusted gate
//! (GATE-CONTRACT NN30, NN31; BROKER-CONTRACT GB-98). It moves `candidates/<sha256>` to `trusted-gates/<sha256>` only when the receipt is a pass of the contract
//! test, written on this host, for exactly that folder, judged by the contract test the candidate ships (every file, the contract text and the budgets), run on the broker installed and running on this host (runtime on disk, install record and the running broker's handshake must agree), reporting exactly the non-negotiables the candidate's
//! `contract-nn.json` lists with every one passed, and no clause left unchecked without Adrian's waiver. The receipt is kept
//! beside the folder as `<sha256>.contract-test-receipt.json`. No other path puts a folder where the host gate looks.
//!
//! Two differences from the script, neither in what it installs: the registry tarball is fetched with `curl` (the workspace has no HTTP client; `pnpm view` still
//! names the URL and the integrity, and the digest is checked here), and the staging folder is removed when the install fails, not only when it succeeds. `pnpm`
//! itself still has to be on `PATH`; this does not run Node directly.

use crate::fsutil::{base64_encode, rename_with_retry, set_mode, sha256_file, sha256_hex};
use crate::ordered_json::Json;
use crate::tooling::{arg_after, Exit};
use rustright_protocol::attestation::{verify_publication_claim, TrustPins};
use rustright_protocol::contract_jobs::{parse_signed_launches, verify_contract_jobs, JobsVerified, SignedLaunch, JOB_RECEIPTS_FOLDER};
use serde_json::Value;
use sha2::{Digest, Sha512};
use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

const WHO: &str = "trusted-gate";
/// RightKit's repository: the only one whose CI runs a candidate may be staged from.
const RIGHTKIT_REPOSITORY: &str = "bogusyogi/rightkit";
/// The workflow that packs and seals a release, and the artifact it keeps: `manifest.json` and the archives (RightKit `scripts/ci/publish.mjs`).
const PACK_WORKFLOW: &str = ".github/workflows/publish.yml";
const PACK_ARTIFACT: &str = "publish-packed";
const NEEDS_ARCHIVE: &str = "--from-archive <absolute path of a packed @rightkit/release .tgz> is required after --from-archive";
const NEEDS_RUN: &str = "--from-run <id of the RightKit publish.yml run that packed the release> must be a run id (digits)";
/// The folder under `trusted-gates/` that holds gates installed and not yet trusted.
const CANDIDATES: &str = "candidates";
/// The receipt `gate-acceptance.mjs` writes for a passed contract test.
const RECEIPT_SCHEMA: &str = "rightkit.contract-test-receipt/1";
/// The record of the archive a gate folder was installed from, at the folder's root and so under its seal. A sealed digest names one install (the
/// folder holds the package manager's own state files); this record is what joins a folder, and a receipt about it, to the bytes of a release.
const SOURCE_RECORD: &str = "trusted-gate-source.json";
const SOURCE_SCHEMA: &str = "rustright.trusted-gate-source/1";
const NO_SOURCE_RECORD: &str = "the candidate does not record the archive it was installed from; install it again with this installer";
/// The gate's package inside an installed folder.
const RELEASE: [&str; 3] = ["node_modules", "@rightkit", "release"];
/// What a gate's package says its contract test is: `{"schema": "rightkit.contract-nn/1", "ids": ["NN01", ...], "contractSha256": "<sha256 of the contract text>",
/// "budgetsSha256": "<sha256 of the budgets it judges by>", "runnerFiles": ["gate-acceptance.mjs", ...every file the contract test is made of, relative to the package]}`.
const NN_LIST: &str = "contract-nn.json";
const NN_LIST_SCHEMA: &str = "rightkit.contract-nn/1";
const NO_NN_LIST: &str = "the candidate ships no list of the non-negotiables its contract test must pass; a gate published before that list cannot be promoted";
/// The contract test's entry file in the gate's package. A receipt names the sha256 of the one that judged it (`runnerSha256`).
const RUNNER: &str = "gate-acceptance.mjs";
/// The record the twelve-line judge writes for a run (GATE-CONTRACT GC-A27, rightkit#1514 step 9): the other kind of result `promote` reads.
const RESULT_SCHEMA: &str = "rightkit.acceptance-result/1";
/// The twelve-line judge's entry file in the gate's package, and every file its judgement is made of.
const JUDGE_ENTRY: &str = "acceptance-lines.mjs";
#[cfg(test)]
const JUDGE_FILES: [&str; 3] = ["acceptance-lines.mjs", "acceptance-lines.test.mjs", "acceptance-launch.mjs"];
/// The folder beside a twelve-line result that holds one `{ id, publication }` claim per broker job.
const CLAIMS_FOLDER: &str = "job-claims";
/// The record the real-app acceptance judge writes for a run: another result `promote` and `verify-receipt` read.
const APP_RESULT_SCHEMA: &str = "rightkit.app-acceptance-verdict/1";
/// Every file in the gate's package the real-app acceptance judge is made of.
const APP_JUDGE_FILES: [&str; 8] = [
    "acceptance-callers.mjs",
    "acceptance-cases.mjs",
    "acceptance-launch.mjs",
    "acceptance-lines.mjs",
    "app-acceptance-lines.mjs",
    "app-acceptance-run.mjs",
    "app-acceptance.json",
    "background-process.mjs",
];
/// The file of `APP_JUDGE_FILES` that names the apps a verdict must cover.
const APP_CONFIG: &str = "app-acceptance.json";
/// The fewest apps a verdict may cover (GC-A27 names three real apps).
const APP_FLOOR: usize = 3;
/// The twenty-one line ids a real-app acceptance verdict must report.
const APP_LINE_IDS: [&str; 21] =
    ["AA01", "AA02", "AA03", "AA04", "AA05", "AA06", "AA07", "AA08", "AA09", "AA10", "AA11", "AA12", "AA13", "AA14", "AA15", "AA16", "AA17", "AA18", "AA19", "AA20", "AA21"];
/// GATE-CONTRACT GC-A34, Two-Tier Promotion: a verdict whose `tier` is exactly `1` is a host promotion run (Tier 1) of the one app the candidate's
/// `app-acceptance.json` names as `hostPromotion.app`, and must report these lines as `"pass"`; any other verdict is the full qualification (Tier 2).
const HOST_PROMOTION_TIER: u64 = 1;
const HOST_PROMOTION_LINE_IDS: [&str; 8] = ["AA01", "AA02", "AA06", "AA08", "AA09", "AA11", "AA12", "AA13"];

/// What `--version`, `--config`, `--out`, `--managed-root` and each `--adapter-script` said.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Options {
    pub version: String,
    pub config: PathBuf,
    pub out: PathBuf,
    pub managed_root: PathBuf,
    pub adapter_scripts: Vec<String>,
    /// `--from-run`: stage the candidate from the archive this RightKit CI run packed, before publication. `None`: from the registry.
    pub from_run: Option<String>,
    /// `--from-archive`: stage the candidate from a packed `@rightkit/release` archive on this host (the Mac's gate `--to package` output), for the
    /// local release route with no CI (Adrian, 2026-11-25: publication is local on the Mac and the Dell). The file is not authenticated here: the
    /// candidate is only a candidate, its acceptance run decides, and `promote` still requires the registry to serve the same bytes.
    pub from_archive: Option<PathBuf>,
}

fn default_managed_root() -> &'static str {
    if cfg!(windows) {
        "D:\\.rightkit-managed"
    } else {
        "/Volumes/D/.rightkit-managed"
    }
}

/// `^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`
fn is_version(text: &str) -> bool {
    let (core, pre) = match text.split_once('-') {
        Some((core, pre)) => (core, Some(pre)),
        None => (text, None),
    };
    let parts: Vec<&str> = core.split('.').collect();
    parts.len() == 3
        && parts.iter().all(|part| !part.is_empty() && part.bytes().all(|byte| byte.is_ascii_digit()))
        && pre.is_none_or(|pre| !pre.is_empty() && pre.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'-')))
}

pub fn parse_args(args: &[String]) -> Result<Options, String> {
    let version = arg_after(args, "--version").filter(|version| is_version(version)).ok_or("--version <x.y.z> of a published @rightkit/release is required")?;
    let config = arg_after(args, "--config").filter(|config| Path::new(config).is_absolute()).ok_or("--config <absolute path of the host config.json> is required")?;
    let out = arg_after(args, "--out").filter(|out| Path::new(out).is_absolute()).ok_or("--out <absolute path for the candidate config> is required")?;
    let managed_root = arg_after(args, "--managed-root").unwrap_or(default_managed_root());
    let adapter_scripts = args.iter().enumerate().filter(|(_, arg)| arg.as_str() == "--adapter-script").map(|(at, _)| args.get(at + 1).cloned().unwrap_or_else(|| "undefined".to_owned())).collect();
    let from_run = match (args.iter().any(|arg| arg == "--from-run"), arg_after(args, "--from-run")) {
        (false, _) => None,
        (true, Some(run)) if !run.is_empty() && run.len() <= 20 && run.bytes().all(|byte| byte.is_ascii_digit()) => Some(run.to_owned()),
        (true, _) => return Err(NEEDS_RUN.to_owned()),
    };
    let from_archive = match (args.iter().any(|arg| arg == "--from-archive"), arg_after(args, "--from-archive")) {
        (false, _) => None,
        (true, Some(file)) if Path::new(file).is_absolute() && file.ends_with(".tgz") => Some(PathBuf::from(file)),
        (true, _) => return Err(NEEDS_ARCHIVE.to_owned()),
    };
    if from_run.is_some() && from_archive.is_some() {
        return Err("--from-run and --from-archive name two sources; give one".to_owned());
    }
    Ok(Options { version: version.to_owned(), config: PathBuf::from(config), out: PathBuf::from(out), managed_root: PathBuf::from(managed_root), adapter_scripts, from_run, from_archive })
}

/// What the install needs from the package registry and its client.
pub trait Registry {
    /// `pnpm view <spec> <field>`, run in `cwd`.
    fn view(&self, spec: &str, field: &str, cwd: &Path) -> Result<String, String>;
    /// Writes the bytes served at the https `url` to `into`.
    fn download(&self, url: &str, into: &Path) -> Result<(), String>;
    /// `pnpm add <tarball> --dir <staging>`, no lifecycle scripts, hoisted, copied files, run in `cwd`.
    fn add(&self, tarball: &Path, staging: &Path, cwd: &Path) -> Result<(), String>;
    /// What GitHub says about one workflow run of RightKit's repository, as JSON (`gh api repos/<repository>/actions/runs/<run>`).
    fn ci_run(&self, run: &str) -> Result<String, String>;
    /// Downloads the artifact `name` of that run into the folder `into` (`gh run download`).
    fn ci_artifact(&self, run: &str, name: &str, into: &Path) -> Result<(), String>;
}

/// `pnpm` (the workspace package manager; no npm on the Dell) and `curl`.
pub struct SystemRegistry;

fn pnpm() -> &'static str {
    if cfg!(windows) {
        "pnpm.cmd"
    } else {
        "pnpm"
    }
}

impl Registry for SystemRegistry {
    fn view(&self, spec: &str, field: &str, cwd: &Path) -> Result<String, String> {
        let mut command = Command::new(pnpm());
        command.args(["view", spec, field]).current_dir(cwd).stdin(Stdio::null()).stderr(Stdio::inherit());
        rustright_core::spawn::windowless(&mut command);
        let output = command.output().map_err(|error| format!("cannot start {}: {error}", pnpm()))?;
        if !output.status.success() {
            return Err(format!("pnpm view {spec} {field} exited {}", output.status.code().map_or_else(|| "without a status".to_owned(), |code| code.to_string())));
        }
        Ok(String::from_utf8_lossy(&output.stdout).into_owned())
    }

    fn download(&self, url: &str, into: &Path) -> Result<(), String> {
        let mut command = Command::new("curl");
        command.args(["--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--proto-redir", "=https", "--output"]).arg(into).arg(url).stdin(Stdio::null());
        rustright_core::spawn::windowless(&mut command);
        let status = command.status().map_err(|error| format!("cannot start curl: {error}"))?;
        if status.success() {
            Ok(())
        } else {
            Err(format!("GET {url} failed (curl exited {})", status.code().map_or_else(|| "without a status".to_owned(), |code| code.to_string())))
        }
    }

    fn add(&self, tarball: &Path, staging: &Path, cwd: &Path) -> Result<(), String> {
        let mut command = Command::new(pnpm());
        command
            .arg("add")
            .arg(tarball)
            .arg("--dir")
            .arg(staging)
            .args(["--ignore-scripts", "--prod", "--config.node-linker=hoisted", "--config.package-import-method=copy"])
            .current_dir(cwd)
            .stdin(Stdio::null())
            .stdout(Stdio::null());
        rustright_core::spawn::windowless(&mut command);
        let status = command.status().map_err(|error| format!("cannot start {}: {error}", pnpm()))?;
        if status.success() {
            Ok(())
        } else {
            Err(format!("pnpm add exited {}", status.code().map_or_else(|| "without a status".to_owned(), |code| code.to_string())))
        }
    }

    fn ci_run(&self, run: &str) -> Result<String, String> {
        let mut command = Command::new("gh");
        command.args(["api", &format!("repos/{RIGHTKIT_REPOSITORY}/actions/runs/{run}")]).stdin(Stdio::null()).stderr(Stdio::inherit());
        rustright_core::spawn::windowless(&mut command);
        let output = command.output().map_err(|error| format!("cannot start gh: {error}"))?;
        if !output.status.success() {
            return Err(format!("gh could not read CI run {run} of {RIGHTKIT_REPOSITORY} (exited {})", output.status.code().map_or_else(|| "without a status".to_owned(), |code| code.to_string())));
        }
        Ok(String::from_utf8_lossy(&output.stdout).into_owned())
    }

    fn ci_artifact(&self, run: &str, name: &str, into: &Path) -> Result<(), String> {
        let mut command = Command::new("gh");
        command.args(["run", "download", run, "--repo", RIGHTKIT_REPOSITORY, "--name", name, "--dir"]).arg(into).stdin(Stdio::null()).stdout(Stdio::null());
        rustright_core::spawn::windowless(&mut command);
        let status = command.status().map_err(|error| format!("cannot start gh: {error}"))?;
        if status.success() {
            Ok(())
        } else {
            Err(format!("gh could not download the {name} artifact of CI run {run} (exited {})", status.code().map_or_else(|| "without a status".to_owned(), |code| code.to_string())))
        }
    }
}

/// The registry's integrity string of `bytes`: `sha512-<base64 of the sha512>`.
pub fn integrity_of(bytes: &[u8]) -> String {
    format!("sha512-{}", base64_encode(&Sha512::digest(bytes)))
}

fn io_text(path: &Path, error: std::io::Error) -> String {
    format!("{}: {error}", path.display())
}

/// `./<path relative to root with / separators>`
fn relative_name(root: &Path, full: &Path) -> String {
    let rel = full.strip_prefix(root).unwrap_or(full);
    let parts: Vec<String> = rel.components().map(|part| part.as_os_str().to_string_lossy().into_owned()).collect();
    format!("./{}", parts.join("/"))
}

/// One line per file or link under `dir`, entries sorted by name at each level: `<path>\tfile\t-\t<sha256>` or `<path>\tlink\t<target>\t-`.
fn manifest_lines(root: &Path, dir: &Path, lines: &mut Vec<String>) -> Result<(), String> {
    let mut entries: Vec<fs::DirEntry> = fs::read_dir(dir).map_err(|error| io_text(dir, error))?.collect::<Result<_, _>>().map_err(|error| io_text(dir, error))?;
    entries.sort_by(|left, right| left.file_name().to_string_lossy().cmp(&right.file_name().to_string_lossy()));
    for entry in entries {
        let full = entry.path();
        let kind = entry.file_type().map_err(|error| io_text(&full, error))?;
        if kind.is_dir() {
            manifest_lines(root, &full, lines)?;
        } else if kind.is_file() {
            lines.push(format!("{}\tfile\t-\t{}", relative_name(root, &full), sha256_file(&full).map_err(|error| io_text(&full, error))?));
        } else if kind.is_symlink() {
            let target = fs::read_link(&full).map_err(|error| io_text(&full, error))?;
            lines.push(format!("{}\tlink\t{}\t-", relative_name(root, &full), target.display()));
        }
    }
    Ok(())
}

/// Files read-only, directories read-and-search only, children before their directory.
fn freeze(dir: &Path) -> std::io::Result<()> {
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        let full = entry.path();
        let kind = entry.file_type()?;
        if kind.is_dir() {
            freeze(&full)?;
        } else if kind.is_file() {
            set_mode(&full, 0o444)?;
        }
    }
    set_mode(dir, 0o555)
}

/// A new read-only file that must not exist yet.
fn write_new_read_only(path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    let mut file = fs::OpenOptions::new().write(true).create_new(true).open(path)?;
    file.write_all(bytes)?;
    drop(file);
    set_mode(path, 0o444)
}

fn with_suffix(path: &Path, suffix: &str) -> PathBuf {
    let mut text = path.as_os_str().to_os_string();
    text.push(suffix);
    PathBuf::from(text)
}

/// A verified archive of `@rightkit/release`, ready to install, and where it came from (the `origin` fields of the source record).
struct Archive {
    tarball: PathBuf,
    sha256: String,
    integrity: String,
    origin: Vec<(String, Json)>,
}

fn field(name: &str, value: &str) -> (String, Json) {
    (name.to_owned(), Json::text(value))
}

/// `trusted-gate-source.json`: the package, its version, the archive's npm integrity and sha256, and where it came from.
fn source_record(version: &str, archive: &Archive) -> String {
    let mut record = vec![field("schema", SOURCE_SCHEMA), field("package", "@rightkit/release"), field("version", version), field("integrity", &archive.integrity), field("sha256", &archive.sha256)];
    record.extend(archive.origin.iter().cloned());
    format!("{}\n", Json::Object(record).pretty())
}

/// The published archive: the registry's own integrity for the version, and bytes that hash to it.
fn registry_archive(options: &Options, registry: &dyn Registry, work: &Path) -> Result<Archive, String> {
    let spec = format!("@rightkit/release@{}", options.version);
    let expected = registry.view(&spec, "dist.integrity", work)?.trim().to_owned();
    if !expected.starts_with("sha512-") {
        return Err(format!("{spec} has no registry integrity (is it published?)"));
    }
    let tarball_url = registry.view(&spec, "dist.tarball", work)?.trim().to_owned();
    if !tarball_url.starts_with("https://") {
        return Err(format!("{spec} has no https tarball URL in the registry ({tarball_url})"));
    }
    let downloaded = work.join("download.tmp");
    registry.download(&tarball_url, &downloaded)?;
    let packed = fs::read(&downloaded).map_err(|error| io_text(&downloaded, error))?;
    let integrity = integrity_of(&packed);
    if integrity != expected {
        return Err(format!("{spec} tarball integrity {integrity} is not the registry's {expected}"));
    }
    let tarball = work.join(format!("rightkit-release-{}.tgz", options.version));
    fs::rename(&downloaded, &tarball).map_err(|error| io_text(&tarball, error))?;
    Ok(Archive { tarball, sha256: sha256_hex(&packed), integrity, origin: vec![field("origin", "registry"), field("tarball", &tarball_url)] })
}

/// The archive RightKit's CI packed for a release that is not published yet, for staging a candidate before publication (GATE-CONTRACT NN31: a candidate
/// is installed beside the trusted gate, tested, then promoted; publication waits for that test). The run authenticates it, never the caller: it must be
/// RightKit's pack workflow, dispatched on `main`, finished green; the artifact it kept must name that run and its commit; and the archive's bytes must
/// hash to what that sealed manifest states. The result is a candidate only: `promote` still requires the registry to serve the same bytes.
fn ci_archive(options: &Options, run: &str, registry: &dyn Registry, work: &Path) -> Result<Archive, String> {
    let facts: Value = serde_json::from_str(&registry.ci_run(run)?).map_err(|error| format!("CI run {run}: the answer is not JSON ({error})"))?;
    let required = [
        ("/repository/full_name", RIGHTKIT_REPOSITORY, "is not a run of RightKit's repository"),
        ("/path", PACK_WORKFLOW, "is not a run of the pack workflow"),
        ("/head_branch", "main", "did not run on main"),
        ("/event", "workflow_dispatch", "was not dispatched as a release"),
        ("/status", "completed", "has not finished"),
        ("/conclusion", "success", "did not succeed"),
    ];
    for (pointer, want, why) in required {
        let found = facts.pointer(pointer).unwrap_or(&Value::Null);
        if found.as_str() != Some(want) {
            return Err(format!("CI run {run} {why} ({} is {found}, expected {want})", &pointer[1..]));
        }
    }
    let is_commit = |sha: &&str| sha.len() == 40 && sha.bytes().all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte));
    let commit = facts["head_sha"].as_str().filter(is_commit).ok_or_else(|| format!("CI run {run} names no commit"))?;
    let packed = work.join("packed");
    registry.ci_artifact(run, PACK_ARTIFACT, &packed)?;
    let sealed = format!("the {PACK_ARTIFACT} artifact of CI run {run}");
    let manifest_text = fs::read_to_string(packed.join("manifest.json")).map_err(|error| format!("{sealed} has no manifest.json ({error})"))?;
    let manifest: Value = serde_json::from_str(&manifest_text).map_err(|error| format!("the manifest.json of {sealed} is not JSON ({error})"))?;
    // Each reason by its own name: a run that packed crates, read on 17 November, was reported as "not sealed by that run" although its run and
    // commit were the right ones.
    if manifest["schema"].as_u64() != Some(1) {
        return Err(format!("the manifest.json of {sealed} has schema {}, not 1", manifest["schema"]));
    }
    if manifest["registry"].as_str() != Some("npm") {
        return Err(format!("CI run {run} packed for registry {}, not npm: it is not a run that packed @rightkit/release", manifest["registry"]));
    }
    if manifest["repository"].as_str() != Some(RIGHTKIT_REPOSITORY) {
        return Err(format!("{sealed} was sealed for repository {}, not {RIGHTKIT_REPOSITORY}", manifest["repository"]));
    }
    if manifest["runId"].as_str() != Some(run) || manifest["commit"].as_str() != Some(commit) {
        return Err(format!("{sealed} was not sealed by that run at {commit} (its manifest names run {} at {})", manifest["runId"], manifest["commit"]));
    }
    let is_release = |unit: &&Value| unit["name"].as_str() == Some("@rightkit/release") && unit["version"].as_str() == Some(options.version.as_str());
    let unit = manifest["units"].as_array().and_then(|units| units.iter().find(is_release)).ok_or_else(|| format!("CI run {run} packed no @rightkit/release@{}", options.version))?;
    let file = unit["file"].as_str().filter(|name| is_package_file(name) && !name.contains('/')).ok_or_else(|| format!("{sealed} names no archive file for @rightkit/release"))?;
    let from = packed.join(file);
    let bytes = fs::read(&from).map_err(|error| io_text(&from, error))?;
    let (sha256, integrity) = (sha256_hex(&bytes), integrity_of(&bytes));
    if unit["sha256"].as_str() != Some(sha256.as_str()) || unit["integrity"].as_str() != Some(integrity.as_str()) {
        return Err(format!("{file} in {sealed} is not the archive its manifest seals (its sha256 is {sha256})"));
    }
    let tarball = work.join(format!("rightkit-release-{}.tgz", options.version));
    fs::rename(&from, &tarball).map_err(|error| io_text(&tarball, error))?;
    let origin = vec![field("origin", "ci-archive"), field("repository", RIGHTKIT_REPOSITORY), field("workflow", PACK_WORKFLOW), field("run", run), field("commit", commit), field("file", file)];
    Ok(Archive { tarball, sha256, integrity, origin })
}

/// A packed archive on this host (`--from-archive`): copied into the work folder, hashed, and recorded with its source file. Its package and version are
/// checked once it is installed (install_folder); what it is worth is decided by its acceptance run and, at `promote`, by the registry serving the same bytes.
fn local_archive(options: &Options, file: &Path, work: &Path) -> Result<Archive, String> {
    let bytes = fs::read(file).map_err(|error| io_text(file, error))?;
    let (sha256, integrity) = (sha256_hex(&bytes), integrity_of(&bytes));
    let tarball = work.join(format!("rightkit-release-{}.tgz", options.version));
    fs::write(&tarball, &bytes).map_err(|error| io_text(&tarball, error))?;
    let origin = vec![field("origin", "local-archive"), field("file", &file.display().to_string())];
    Ok(Archive { tarball, sha256, integrity, origin })
}

/// An installed gate: a candidate under `candidates/`, or the trusted folder when that digest was promoted before.
struct Installed {
    /// The folder as it is now.
    folder: PathBuf,
    manifest_file: PathBuf,
    /// The gate entry as it is now.
    entry: PathBuf,
    /// The gate entry at the place it has once the gate is trusted.
    trusted_entry: PathBuf,
    /// The sha256 of the manifest: the folder's name.
    sealed: String,
    trusted: bool,
    /// The sha256 and the npm integrity of the archive the folder was installed from.
    archive_sha256: String,
    archive_integrity: String,
}

/// The install of the gate itself: steps 1 and 2.
fn install_folder(options: &Options, registry: &dyn Registry, work: &Path, trusted_root: &Path) -> Result<Installed, String> {
    let spec = format!("@rightkit/release@{}", options.version);
    let archive = match (&options.from_run, &options.from_archive) {
        (Some(run), _) => ci_archive(options, run, registry, work)?,
        (None, Some(file)) => local_archive(options, file, work)?,
        (None, None) => registry_archive(options, registry, work)?,
    };

    // A fresh install of exactly that tarball, without lifecycle scripts: a flat (hoisted) node_modules of real files, as the trusted entry path and the file
    // manifest expect; production only.
    let staging = work.join("install");
    fs::create_dir(&staging).map_err(|error| io_text(&staging, error))?;
    fs::write(staging.join("package.json"), "{\"name\":\"rightkit-trusted-gate\",\"private\":true}\n").map_err(|error| io_text(&staging, error))?;
    registry.add(&archive.tarball, &staging, work)?;
    let entry_rel: PathBuf = ["node_modules", "@rightkit", "release", "bin", "rightkit-gate.mjs"].iter().collect();
    if !staging.join(&entry_rel).exists() {
        return Err(format!("{spec} installed no {}", entry_rel.display()));
    }
    // The archive must be the package and version asked for (a local archive names itself only by its own package.json).
    let installed_manifest = staging.join("node_modules").join("@rightkit").join("release").join("package.json");
    let installed: Value = serde_json::from_str(&fs::read_to_string(&installed_manifest).map_err(|error| io_text(&installed_manifest, error))?)
        .map_err(|error| format!("{}: not JSON ({error})", installed_manifest.display()))?;
    if installed["name"].as_str() != Some("@rightkit/release") || installed["version"].as_str() != Some(options.version.as_str()) {
        return Err(format!("the archive installed {}@{}, not {spec}", installed["name"], installed["version"]));
    }
    let record = staging.join(SOURCE_RECORD);
    fs::write(&record, source_record(&options.version, &archive)).map_err(|error| io_text(&record, error))?;
    let mut files = Vec::new();
    manifest_lines(&staging, &staging, &mut files)?;
    let manifest = format!("{}\n", files.join("\n"));
    let sealed = sha256_hex(manifest.as_bytes());
    // A digest that is already trusted stays where it is. Any other install is a candidate: `promote` moves it up once this host's contract test passed for it.
    let trusted_folder = trusted_root.join(&sealed);
    let trusted = trusted_folder.exists();
    let candidates = trusted_root.join(CANDIDATES);
    let target = if trusted { trusted_root.join(&sealed) } else { candidates.join(&sealed) };
    let manifest_file = with_suffix(&target, ".manifest.txt");
    if target.exists() {
        // The same name is the same file list: an existing folder must still hold exactly it.
        let existing = fs::read_to_string(&manifest_file).map_err(|error| io_text(&manifest_file, error))?;
        if existing != manifest {
            return Err(format!("{} exists with a different manifest", target.display()));
        }
    } else {
        fs::create_dir_all(&candidates).map_err(|error| io_text(&candidates, error))?;
        rename_with_retry(&staging, &target).map_err(|error| io_text(&target, error))?;
        write_new_read_only(&manifest_file, manifest.as_bytes()).map_err(|error| io_text(&manifest_file, error))?;
        freeze(&target).map_err(|error| io_text(&target, error))?;
    }
    Ok(Installed {
        entry: target.join(&entry_rel),
        trusted_entry: trusted_folder.join(&entry_rel),
        folder: target,
        manifest_file,
        sealed,
        trusted,
        archive_sha256: archive.sha256,
        archive_integrity: archive.integrity,
    })
}

/// An adapter's script, pinned as a digest-named, read-only copy under `<managed root>/agent-policy` (as `rightkit-dispatch-<sha>.mjs` is today); a new script is
/// copied there and the adapter repointed. The source is named explicitly (for rightkit-dispatch: the qualified RightKit commit's `scripts/ci/rightkit-dispatch.mjs`).
fn pin_adapter_script(config: &mut Json, pair: &str, managed_root: &Path) -> Result<(), String> {
    let (id, source) = match pair.split_once('=') {
        Some((id, source)) => (id, Some(source)),
        None => (pair, None),
    };
    let source = source.filter(|source| !source.is_empty());
    let (false, Some(source)) = (id.is_empty(), source) else {
        return Err(format!("--adapter-script <id>=<absolute source file> (got {pair})"));
    };
    if !Path::new(source).is_absolute() {
        return Err(format!("--adapter-script <id>=<absolute source file> (got {pair})"));
    }
    let named = config.get("adapters").and_then(|adapters| adapters.get(id)).and_then(|adapter| adapter.get("script")).and_then(|script| script.get("path"));
    if !matches!(named, Some(Json::String(path)) if !path.is_empty()) {
        return Err(format!("--adapter-script {id}: the config has no adapters.{id}.script.path"));
    }
    let bytes = fs::read(source).map_err(|error| io_text(Path::new(source), error))?;
    let digest = sha256_hex(&bytes);
    let policy = managed_root.join("agent-policy");
    fs::create_dir_all(&policy).map_err(|error| io_text(&policy, error))?;
    let extension = Path::new(source).extension().map(|extension| format!(".{}", extension.to_string_lossy())).unwrap_or_default();
    let copy = policy.join(format!("{id}-{digest}{extension}"));
    if copy.exists() {
        if sha256_file(&copy).map_err(|error| io_text(&copy, error))? != digest {
            return Err(format!("{} exists with other bytes", copy.display()));
        }
    } else {
        write_new_read_only(&copy, &bytes).map_err(|error| io_text(&copy, error))?;
    }
    let script = config
        .get_mut("adapters")
        .and_then(|adapters| adapters.get_mut(id))
        .and_then(|adapter| adapter.get_mut("script"))
        .ok_or_else(|| format!("--adapter-script {id}: the config has no adapters.{id}.script.path"))?;
    script.set("path", Json::text(&copy.to_string_lossy()))?;
    script.set("sha256", Json::text(&digest))?;
    Ok(())
}

/// The candidate config: `config` with only the trusted entry and the named adapters' script digests changed.
pub fn candidate_config(config_text: &str, entry: &Path, entry_sha: &str, options: &Options) -> Result<Json, String> {
    let mut config = Json::parse(config_text).map_err(|error| format!("{} is not valid JSON: {error}", options.config.display()))?;
    let mut admission = match config.get("admission") {
        None | Some(Json::Null) => Json::Object(Vec::new()),
        Some(existing) if matches!(existing, Json::Object(_)) => existing.clone(),
        Some(_) => return Err("the config's admission is not an object".to_owned()),
    };
    admission.set("trustedEntry", Json::Object(vec![("path".to_owned(), Json::text(&entry.to_string_lossy())), ("sha256".to_owned(), Json::text(entry_sha))]))?;
    config.set("admission", admission)?;
    for pair in &options.adapter_scripts {
        pin_adapter_script(&mut config, pair, &options.managed_root)?;
    }
    Ok(config)
}

/// The whole install; returns the summary the command prints. The staging folder is removed whether it succeeds or not.
pub fn install_gate(options: &Options, registry: &dyn Registry) -> Result<String, String> {
    let trusted_root = options.managed_root.join("trusted-gates");
    fs::create_dir_all(&trusted_root).map_err(|error| io_text(&trusted_root, error))?;
    // Work happens beside the destination (same volume, so the final rename is atomic; never the internal disk).
    let work = trusted_root.join(crate::fsutil::unique_name(".staging-"));
    fs::create_dir(&work).map_err(|error| io_text(&work, error))?;
    let result = install_in(options, registry, &work, &trusted_root);
    let _ = fs::remove_dir_all(&work);
    result
}

fn install_in(options: &Options, registry: &dyn Registry, work: &Path, trusted_root: &Path) -> Result<String, String> {
    let installed = install_folder(options, registry, work, trusted_root)?;
    let entry_sha = sha256_file(&installed.entry).map_err(|error| io_text(&installed.entry, error))?;
    let config_text = fs::read_to_string(&options.config).map_err(|error| io_text(&options.config, error))?;
    // The candidate config names the entry where it is once the gate is trusted.
    let config = candidate_config(&config_text, &installed.trusted_entry, &entry_sha, options)?;
    fs::write(&options.out, format!("{}\n", config.pretty())).map_err(|error| io_text(&options.out, error))?;
    let state = if installed.trusted { "trusted" } else { "candidate: not the trusted gate until `trusted-gate promote` accepts this host's contract-test receipt for it" };
    // The folder is named for what it is: a candidate's folder is not the trusted gate, so its summary never calls it one.
    let folder_key = if installed.trusted { "trustedGate" } else { "candidateGate" };
    let text = |path: &Path| Json::text(&path.to_string_lossy());
    let summary = Json::Object(vec![
        ("version".to_owned(), Json::text(&options.version)),
        (folder_key.to_owned(), text(&installed.folder)),
        ("manifest".to_owned(), text(&installed.manifest_file)),
        ("trustedEntry".to_owned(), Json::Object(vec![("path".to_owned(), text(&installed.trusted_entry)), ("sha256".to_owned(), Json::text(&entry_sha))])),
        ("candidate".to_owned(), text(&options.out)),
        ("sealed".to_owned(), Json::text(&installed.sealed)),
        ("state".to_owned(), Json::text(state)),
        ("archiveSha256".to_owned(), Json::text(&installed.archive_sha256)),
        ("archiveIntegrity".to_owned(), Json::text(&installed.archive_integrity)),
    ]);
    Ok(summary.pretty())
}

/// What `promote --sealed`, `--receipt` and `--managed-root` said.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PromoteOptions {
    pub sealed: String,
    /// This host's real-app acceptance verdict.
    pub receipt: PathBuf,
    pub managed_root: PathBuf,
}

fn is_sha256(text: &str) -> bool {
    text.len() == 64 && text.bytes().all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

/// The name the contract test gives this host in its receipt (`gate-acceptance.mjs --host`). It comes from the build, never from an argument: a receipt from
/// another host cannot be passed as this one's (NN30).
pub fn this_host() -> &'static str {
    if cfg!(target_os = "macos") {
        "mac"
    } else if cfg!(windows) {
        "dell"
    } else {
        "linux"
    }
}

const NEEDS_SEALED: &str = "promote --sealed <sha256 the candidate folder is named after> is required";
const NEEDS_RECEIPT: &str = "promote --receipt <absolute path of this host's contract-test receipt> is required";

pub fn parse_promote_args(args: &[String]) -> Result<PromoteOptions, String> {
    let sealed = arg_after(args, "--sealed").filter(|sealed| is_sha256(sealed)).ok_or(NEEDS_SEALED)?;
    let managed_root = arg_after(args, "--managed-root").unwrap_or(default_managed_root());
    if args.iter().any(|arg| arg == "--peer-result" || arg == "--smoke") {
        return Err("promote no longer accepts --peer-result/--smoke: only this host's real-app acceptance verdict promotes a gate".to_owned());
    }
    let receipt = arg_after(args, "--receipt").filter(|path| Path::new(path).is_absolute()).map(PathBuf::from).ok_or(NEEDS_RECEIPT)?;
    Ok(PromoteOptions { sealed: sealed.to_owned(), receipt, managed_root: PathBuf::from(managed_root) })
}

/// Whether `waiver` waives `clause`: by Adrian by name, with his words.
fn waives(waiver: &Value, clause: &Value) -> bool {
    waiver["clause"] == *clause && waiver["by"].as_str() == Some("Adrian") && waiver["words"].as_str().is_some_and(|words| !words.trim().is_empty())
}

/// What the candidate's package says its contract test is, with the digests of the files as the candidate ships them.
struct ContractInputs {
    /// The non-negotiables the test must report: sorted and distinct.
    ids: Vec<String>,
    /// The sha256 of the contract text the test judges by.
    contract_sha256: String,
    /// The sha256 of the budgets (and Adrian's waivers) the test judges by.
    budgets_sha256: String,
    /// The sha256 of the candidate's `gate-acceptance.mjs`.
    runner_sha256: String,
    /// Every file of the contract test the candidate lists, sorted by name, with the sha256 of the candidate's copy.
    runner_files: Vec<(String, String)>,
    /// The launches the gate's own list says the test must have sent through the broker (`signedLaunches`), in the list's order; never empty.
    signed_launches: Vec<SignedLaunch>,
    /// The version, the sha256 and the npm integrity of the archive the candidate was installed from, read from its sealed source record.
    archive_version: String,
    archive_sha256: String,
    archive_integrity: String,
    /// The twelve-line judge's files (`JUDGE_FILES`) the candidate lists and ships, with the sha256 of the candidate's copy; empty for a gate that does not ship that judge.
    #[cfg(test)]
    judge_files: Vec<(String, String)>,
    /// The real-app acceptance judge's files (`APP_JUDGE_FILES`) the candidate ships, with the sha256 of the candidate's copy.
    app_judge_files: Vec<(String, String)>,
    /// The apps the candidate's own `app-acceptance.json` names (the same bytes `app_judge_files` hashes): sorted, distinct, at least `APP_FLOOR`; or why it names none.
    app_names: Result<Vec<String>, String>,
    /// The Tier 1 app the same `app-acceptance.json` names (`hostPromotion.app`, one of `app_names`); or why it names none.
    host_promotion_app: Result<String, String>,
}

/// The app a candidate's `app-acceptance.json` names for Tier 1 host promotion (`hostPromotion.app`, GC-A34): non-empty and one of `apps`.
fn host_promotion_app_name(bytes: &[u8], apps: &Result<Vec<String>, String>) -> Result<String, String> {
    let apps = apps.as_ref().map_err(Clone::clone)?;
    let doc: Value = serde_json::from_slice(bytes).map_err(|error| format!("the candidate's {APP_CONFIG} is not valid JSON: {error}"))?;
    let name = doc["hostPromotion"]["app"]
        .as_str()
        .map(str::trim)
        .filter(|name| !name.is_empty())
        .ok_or_else(|| format!("the candidate's {APP_CONFIG} names no hostPromotion.app, so it has no Tier 1 app (GC-A34)"))?;
    if !apps.iter().any(|app| app == name) {
        return Err(format!("the candidate's {APP_CONFIG} hostPromotion.app {name:?} is not one of its apps {apps:?}"));
    }
    Ok(name.to_owned())
}

/// Whether a real-app verdict is a Tier 1 host promotion run (`tier` exactly `1`, GC-A34); anything else is judged as Tier 2.
fn is_host_promotion(result: &Value) -> bool {
    result["tier"].as_u64() == Some(HOST_PROMOTION_TIER)
}

/// The apps a real-app verdict must cover exactly: the Tier 1 app for a host promotion run, every configured app for Tier 2.
fn verdict_required_apps(result: &Value, inputs: &ContractInputs) -> Result<Vec<String>, String> {
    if is_host_promotion(result) {
        inputs.host_promotion_app.clone().map(|app| vec![app])
    } else {
        inputs.app_names.clone()
    }
}

/// The apps a candidate's `app-acceptance.json` names: `apps[].name`, trimmed, non-empty and distinct, and at least `APP_FLOOR` of them.
fn required_app_names(bytes: &[u8]) -> Result<Vec<String>, String> {
    let doc: Value = serde_json::from_slice(bytes).map_err(|error| format!("the candidate's {APP_CONFIG} is not valid JSON: {error}"))?;
    let listed = doc["apps"].as_array().ok_or_else(|| format!("the candidate's {APP_CONFIG} names no apps"))?;
    let mut names: Vec<String> = listed.iter().filter_map(|app| app["name"].as_str()).map(|name| name.trim().to_owned()).filter(|name| !name.is_empty()).collect();
    names.sort();
    names.dedup();
    if names.len() != listed.len() {
        return Err(format!("the candidate's {APP_CONFIG} must name each app once, with a non-empty name"));
    }
    if names.len() < APP_FLOOR {
        return Err(format!("the candidate's {APP_CONFIG} names {} app(s); GC-A27 requires at least {APP_FLOOR}", names.len()));
    }
    Ok(names)
}

/// The entries of a JSON array as strings, sorted and distinct; `None` unless it is a non-empty array of distinct strings that all satisfy `allowed`.
fn distinct_sorted(list: &Value, allowed: impl Fn(&str) -> bool) -> Option<Vec<String>> {
    let listed = list.as_array()?;
    let mut entries: Vec<String> = listed.iter().filter_map(Value::as_str).filter(|&entry| allowed(entry)).map(str::to_owned).collect();
    entries.sort();
    entries.dedup();
    (!entries.is_empty() && entries.len() == listed.len()).then_some(entries)
}

/// A file inside the package, named relative to it with `/`: no empty, `.` or `..` part, no backslash, no drive.
fn is_package_file(name: &str) -> bool {
    !name.contains(['\\', ':']) && name.split('/').all(|part| !part.is_empty() && part != "." && part != "..")
}

fn is_nn_id(id: &str) -> bool {
    id.len() > 2 && id.starts_with("NN") && id[2..].bytes().all(|byte| byte.is_ascii_digit())
}

/// Reads `contract-nn.json` from the candidate's sealed package and hashes the contract test's files as the candidate ships them.
fn contract_inputs(candidate: &Path) -> Result<ContractInputs, String> {
    let release = candidate.join(RELEASE.iter().collect::<PathBuf>());
    let file = release.join(NN_LIST);
    let text = fs::read_to_string(&file).map_err(|error| format!("{NO_NN_LIST} ({}: {error})", file.display()))?;
    let list: Value = serde_json::from_str(&text).map_err(|error| format!("{} is not valid JSON: {error}", file.display()))?;
    let bad = |what: &str| format!("{} is not a {NN_LIST_SCHEMA}: {what}", file.display());
    if list["schema"].as_str() != Some(NN_LIST_SCHEMA) {
        return Err(bad("its schema is another"));
    }
    let ids = distinct_sorted(&list["ids"], is_nn_id).ok_or_else(|| bad("`ids` must list distinct NN ids"))?;
    let has_runner = |files: &Vec<String>| files.iter().any(|name| name.as_str() == RUNNER);
    let has_judge = |files: &Vec<String>| files.iter().any(|name| name.as_str() == JUDGE_ENTRY);
    let runner_rule = "`runnerFiles` must list the contract test's files, relative to the package and distinct, with gate-acceptance.mjs or acceptance-lines.mjs among them";
    let runner = distinct_sorted(&list["runnerFiles"], is_package_file).filter(|files| has_runner(files) || has_judge(files)).ok_or_else(|| bad(runner_rule))?;
    let old_runner = runner.iter().any(|name| name.as_str() == RUNNER);
    let sha_field = |field: &str, rule: &str| list[field].as_str().filter(|sha| is_sha256(sha)).map(str::to_owned).ok_or_else(|| bad(rule));
    let contract_sha256 = sha_field("contractSha256", "`contractSha256` must be the sha256 of the contract text")?;
    // The old contract test judges by budgets; the twelve-line judge has none, so only a gate that ships the old runner must name them.
    let budgets_sha256 = if old_runner {
        sha_field("budgetsSha256", "`budgetsSha256` must be the sha256 of the budgets the contract test judges by")?
    } else {
        list["budgetsSha256"].as_str().filter(|sha| is_sha256(sha)).map(str::to_owned).unwrap_or_default()
    };
    let mut runner_files = Vec::new();
    for name in runner {
        let shipped = release.join(name.split('/').collect::<PathBuf>());
        let sha = sha256_file(&shipped).map_err(|error| format!("the candidate does not ship {name}, a file of its contract test ({error})"))?;
        runner_files.push((name, sha));
    }
    let runner_sha256 = runner_files.iter().find(|(name, _)| name.as_str() == RUNNER).map(|(_, sha)| sha.clone()).unwrap_or_default();
    let source_file = candidate.join(SOURCE_RECORD);
    let source_text = fs::read_to_string(&source_file).map_err(|error| format!("{NO_SOURCE_RECORD} ({}: {error})", source_file.display()))?;
    let source: Value = serde_json::from_str(&source_text).map_err(|error| format!("{} is not valid JSON: {error}", source_file.display()))?;
    if source["schema"].as_str() != Some(SOURCE_SCHEMA) {
        return Err(format!("{} is not a {SOURCE_SCHEMA}", source_file.display()));
    }
    let archive = |field: &str| source[field].as_str().filter(|value| !value.is_empty()).map(str::to_owned).ok_or_else(|| format!("{} names no {field}", source_file.display()));
    let (archive_version, archive_sha256, archive_integrity) = (archive("version")?, archive("sha256")?, archive("integrity")?);
    // A gate whose list names no launch could be promoted on a receipt backed by any one signed job, so the list must name at least one.
    let launches_rule = "`signedLaunches` must list at least one launch as {label, commands, exitCode, commit}, with distinct labels and commit `fixture` or `any`";
    // Only the old contract test sends launches that must be signed; the twelve-line judge's jobs are the claims its result lists.
    let signed_launches = match parse_signed_launches(&list["signedLaunches"]) {
        Some(launches) if !launches.is_empty() => launches,
        _ if !old_runner => Vec::new(),
        _ => return Err(bad(launches_rule)),
    };
    #[cfg(test)]
    let judge_files: Vec<(String, String)> = JUDGE_FILES.iter().filter_map(|name| runner_files.iter().find(|(listed, _)| listed.as_str() == *name).cloned()).collect();
    let mut app_judge_files = Vec::new();
    let mut app_names = Err(format!("the candidate ships no {APP_CONFIG}"));
    let mut host_promotion_app = Err(format!("the candidate ships no {APP_CONFIG}"));
    for name in APP_JUDGE_FILES {
        let shipped = release.join(name);
        if shipped.is_file() {
            if let Ok(bytes) = fs::read(&shipped) {
                if name == APP_CONFIG {
                    app_names = required_app_names(&bytes);
                    host_promotion_app = host_promotion_app_name(&bytes, &app_names);
                }
                app_judge_files.push((name.to_owned(), sha256_hex(&bytes)));
            }
        }
    }
    Ok(ContractInputs {
        ids,
        contract_sha256,
        budgets_sha256,
        runner_sha256,
        runner_files,
        signed_launches,
        archive_version,
        archive_sha256,
        archive_integrity,
        #[cfg(test)]
        judge_files,
        app_judge_files,
        app_names,
        host_promotion_app,
    })
}

/// One `{name, sha256}` entry of a receipt's `runnerFiles`.
fn reported_file(file: &Value) -> Option<(&str, &str)> {
    Some((file["name"].as_str()?, file["sha256"].as_str()?))
}

/// Why a contract-test receipt does not allow the folder `sealed` to become the trusted gate on `host`; empty when it does. The full judgement of a release is
/// `gate-acceptance.mjs --verify-release`; this is the install's own binding and needs no Node: a pass, from this host, for exactly this folder, judged by the
/// contract test the candidate ships (every file of it, the contract text and the budgets it names), run on the broker that is installed and running on this host
/// (`installed_broker`, see `installed_broker.rs`), reporting exactly the non-negotiables the candidate lists, every one passed, and no clause left unchecked without a waiver by Adrian
/// by name.
fn receipt_problems(receipt: &Value, sealed: &str, host: &str, inputs: &ContractInputs, installed_broker: &str) -> Vec<String> {
    let mut problems = Vec::new();
    if receipt["schema"].as_str() != Some(RECEIPT_SCHEMA) {
        problems.push(format!("it is not a {RECEIPT_SCHEMA}"));
        return problems;
    }
    let verdict: String = receipt["verdict"].as_str().unwrap_or("").chars().take(120).collect();
    if receipt["ok"].as_bool() != Some(true) || !verdict.starts_with("PASS ") {
        problems.push(format!("its verdict is not a PASS ({verdict:?})"));
    }
    let from = receipt["host"].as_str().unwrap_or("no host");
    if from != host {
        problems.push(format!("it is from {from}, this host is {host}"));
    }
    let gate = &receipt["gate"];
    if gate["kind"].as_str() != Some("candidate") {
        problems.push(format!("it was not written for a candidate (gate.kind is {})", gate["kind"]));
    }
    if gate["sealedSha256"].as_str() != Some(sealed) {
        problems.push(format!("it is for another gate (gate.sealedSha256 is {})", gate["sealedSha256"]));
    }
    // The archive the tested folder was installed from: what joins this receipt to the bytes of a release.
    for (field, installed_from) in [("archiveSha256", &inputs.archive_sha256), ("archiveIntegrity", &inputs.archive_integrity)] {
        if gate[field].as_str() != Some(installed_from.as_str()) {
            problems.push(format!("it is for another archive (gate.{field} is {}, the candidate was installed from {installed_from})", gate[field]));
        }
    }
    // The test that judged it must be the candidate's own, judging by the contract text and the budgets the candidate names: a run from another checkout,
    // or with other budgets, is another test.
    let judged_by = [
        ("runnerSha256", &inputs.runner_sha256, "another contract test"),
        ("contractSha256", &inputs.contract_sha256, "another contract text"),
        ("budgetsSha256", &inputs.budgets_sha256, "other budgets"),
    ];
    for (field, expected, what) in judged_by {
        if receipt[field].as_str() != Some(expected.as_str()) {
            problems.push(format!("it was judged by {what} ({field} is {}, the candidate has {expected})", receipt[field]));
        }
    }
    // Every file of the contract test, by name and bytes. The set is the candidate's own sealed list, so a receipt cannot leave a file out.
    let reported: Vec<(&str, &str)> = receipt["runnerFiles"].as_array().map(|files| files.iter().filter_map(reported_file).collect()).unwrap_or_default();
    let differing: Vec<&str> = inputs.runner_files.iter().filter(|(name, sha)| !reported.contains(&(name.as_str(), sha.as_str()))).map(|(name, _)| name.as_str()).collect();
    if !differing.is_empty() {
        problems.push(format!("files of the contract test not reported as the candidate ships them: {}", differing.join(", ")));
    }
    let unlisted: Vec<&str> = reported.iter().filter(|(name, _)| !inputs.runner_files.iter().any(|(listed, _)| listed.as_str() == *name)).map(|(name, _)| *name).collect();
    if !unlisted.is_empty() {
        problems.push(format!("files the candidate's list of its contract test does not name: {}", unlisted.join(", ")));
    }
    // The broker that ran the test is the one installed and running on this host now. The receipt's enrolled digest is not compared: which record of
    // the installed broker publication admission trusts is an open decision (C9); `promote` prints it beside the installed one.
    if receipt["broker"]["runtimeDigest"].as_str() != Some(installed_broker) {
        problems.push(format!("the test ran on another broker (broker.runtimeDigest is {}, the broker installed and running here is {installed_broker})", receipt["broker"]["runtimeDigest"]));
    }
    // The set must be exactly the one the candidate's package lists: a receipt that reports fewer, or others, is not a pass of that contract.
    let reported = receipt["nn"].as_object();
    let missing: Vec<&str> = inputs.ids.iter().filter(|&id| reported.is_none_or(|results| !results.contains_key(id.as_str()))).map(String::as_str).collect();
    if !missing.is_empty() {
        problems.push(format!("non-negotiables not reported: {}", missing.join(", ")));
    }
    if let Some(results) = reported {
        let unknown: Vec<&str> = results.keys().filter(|&id| !inputs.ids.contains(id)).map(String::as_str).collect();
        if !unknown.is_empty() {
            problems.push(format!("non-negotiables the candidate's list does not name: {}", unknown.join(", ")));
        }
        let failed: Vec<&str> = results.iter().filter(|(_, status)| status.as_str() != Some("pass")).map(|(id, _)| id.as_str()).collect();
        if !failed.is_empty() {
            problems.push(format!("non-negotiables not passed: {}", failed.join(", ")));
        }
    }
    let waived = |clause: &Value| receipt["waivers"].as_array().is_some_and(|waivers| waivers.iter().any(|waiver| waives(waiver, clause)));
    let named = |clause: &Value| clause.as_str().map_or_else(|| clause.to_string(), str::to_owned);
    match receipt["uncheckedClauses"].as_array() {
        Some(clauses) => {
            let open: Vec<String> = clauses.iter().filter(|&clause| !clause.is_string() || !waived(clause)).map(named).collect();
            if !open.is_empty() {
                problems.push(format!("clauses left unchecked and not waived by Adrian: {}", open.join(", ")));
            }
        }
        None => problems.push("it does not list the clauses left unchecked".to_owned()),
    }
    problems
}

/// Why a twelve-line result (`rightkit.acceptance-result/1`, written by RightKit's `acceptance-result.mjs`) does not allow the folder `sealed` to become the trusted gate on
/// `host`; empty when it does. The install's own binding, no Node: every one of the candidate's twelve lines passed, for this host and exactly this folder, judged by the
/// twelve-line judge the candidate ships (its three files, by sha256) against the contract text the candidate names. The broker's claims are checked by `verify_result_claims`.
#[cfg(test)]
fn result_problems(result: &Value, sealed: &str, host: &str, inputs: &ContractInputs) -> Vec<String> {
    if result["schema"].as_str() != Some(RESULT_SCHEMA) {
        return vec![format!("it is not a {RESULT_SCHEMA}")];
    }
    let mut problems = Vec::new();
    if result["pass"].as_bool() != Some(true) {
        problems.push(format!("its pass is {}, not true", result["pass"]));
    }
    let from = result["host"].as_str().unwrap_or("no host");
    if from != host {
        problems.push(format!("it is from {from}, this host is {host}"));
    }
    if result["gate"]["sealedSha256"].as_str() != Some(sealed) {
        problems.push(format!("it is for another gate (gate.sealedSha256 is {})", result["gate"]["sealedSha256"]));
    }
    problems.extend(result_line_problems(result, inputs));
    problems
}

/// The part of a twelve-line result's judgement that does not depend on which host wrote it: exactly the candidate's lines, every one passed, judged by the
/// judge files and the contract text the candidate ships. A peer result is held to the same (the peer tested the same package bytes, so the same files).
#[cfg(test)]
fn result_line_problems(result: &Value, inputs: &ContractInputs) -> Vec<String> {
    let mut problems = Vec::new();
    // The set is exactly the candidate's own list, every line a pass; a result that reports fewer, or others, is not a pass of that contract.
    let lines = result["lines"].as_array().map(Vec::as_slice).unwrap_or_default();
    let mut reported: Vec<&str> = lines.iter().filter_map(|line| line["id"].as_str()).collect();
    reported.sort_unstable();
    let listed: Vec<&str> = inputs.ids.iter().map(String::as_str).collect();
    if reported != listed {
        problems.push(format!("its lines are {}, the candidate's list names {}", reported.join(", "), listed.join(", ")));
    }
    let not_passed: Vec<&str> = lines.iter().filter(|line| line["verdict"].as_str() != Some("pass")).filter_map(|line| line["id"].as_str()).collect();
    if !not_passed.is_empty() {
        problems.push(format!("lines not passed: {}", not_passed.join(", ")));
    }
    if inputs.judge_files.len() != JUDGE_FILES.len() {
        problems.push(format!("the candidate does not ship the twelve-line judge ({} of {} files listed in its contract-nn.json)", inputs.judge_files.len(), JUDGE_FILES.len()));
    }
    for (name, sha) in &inputs.judge_files {
        if result["judgeFiles"][name.as_str()].as_str() != Some(sha.as_str()) {
            problems.push(format!("it was judged by another {name} (judgeFiles.{name} is {}, the candidate has {sha})", result["judgeFiles"][name.as_str()]));
        }
    }
    if result["contractSha256"].as_str() != Some(inputs.contract_sha256.as_str()) {
        problems.push(format!("it was judged by another contract text (contractSha256 is {}, the candidate has {})", result["contractSha256"], inputs.contract_sha256));
    }
    problems
}

/// Why a real-app acceptance verdict (`rightkit.app-acceptance-verdict/1`) does not allow the folder `sealed` to become the trusted gate on `host`;
/// empty when it does. Its `pass` is `true`; every one of `AA01`..`AA21` is exactly `"pass"` (a `"not measured"` line, `AA14` included, admits nothing,
/// whatever `baselineUnmeasured` says); `judgeFilesAreRunners` is `true`; it is for this host and exactly this folder; its `apps` are exactly the apps the
/// candidate's own `app-acceptance.json` names (at least `APP_FLOOR`), each with a base and a next commit and tree; and it was judged by the real-app
/// acceptance judge the candidate ships (`APP_JUDGE_FILES`, by sha256).
fn app_result_problems(result: &Value, sealed: &str, host: &str, inputs: &ContractInputs) -> Vec<String> {
    if result["schema"].as_str() != Some(APP_RESULT_SCHEMA) {
        return vec![format!("it is not a {APP_RESULT_SCHEMA}")];
    }
    let mut problems = Vec::new();
    if result["pass"].as_bool() != Some(true) {
        problems.push(format!("its pass is {}, not true", result["pass"]));
    }
    let from = result["host"].as_str().unwrap_or("no host");
    if from != host {
        problems.push(format!("it is from {from}, this host is {host}"));
    }
    if result["gate"]["sealedSha256"].as_str() != Some(sealed) {
        problems.push(format!("it is for another gate (gate.sealedSha256 is {})", result["gate"]["sealedSha256"]));
    }
    // GC-A34: a Tier 1 host promotion verdict reports its eight lines; every other verdict all twenty-one.
    let lines: &[&str] = if is_host_promotion(result) { &HOST_PROMOTION_LINE_IDS } else { &APP_LINE_IDS };
    for id in lines {
        let status = result["lines"][*id]["status"].as_str();
        if status != Some("pass") {
            problems.push(format!("{id} is {}, not \"pass\"", status.unwrap_or("missing")));
        }
    }
    if result["judgedAgain"].as_bool() == Some(true) {
        problems.push("it was judged again from a finished run (--judge-only, judgedAgain is true): only an original run admits a gate".to_owned());
    }
    if result["judgeFilesAreRunners"].as_bool() != Some(true) {
        problems.push(format!("its judgeFilesAreRunners is {}, not true: the judge files it hashed are not the files that ran", result["judgeFilesAreRunners"]));
    }
    match verdict_required_apps(result, inputs) {
        Ok(required) => problems.extend(app_set_problems(result, &required)),
        Err(why) => problems.push(why),
    }
    if inputs.app_judge_files.len() != APP_JUDGE_FILES.len() {
        problems.push("the candidate does not ship the real-app acceptance judge".to_owned());
    }
    for (name, sha) in &inputs.app_judge_files {
        if result["judgeFiles"][name.as_str()].as_str() != Some(sha.as_str()) {
            problems.push(format!("it was judged by another {name} (judgeFiles.{name} is {}, the candidate has {sha})", result["judgeFiles"][name.as_str()]));
        }
    }
    problems
}

/// Why the apps a verdict lists are not exactly `required` (sorted, from the candidate's `app-acceptance.json`), each with both a base and a next commit and tree.
fn app_set_problems(result: &Value, required: &[String]) -> Vec<String> {
    let mut problems = Vec::new();
    let listed = result["apps"].as_array().map(Vec::as_slice).unwrap_or_default();
    let mut named: Vec<&str> = listed.iter().map(|app| app["name"].as_str().map_or("", str::trim)).collect();
    named.sort_unstable();
    let wanted: Vec<&str> = required.iter().map(String::as_str).collect();
    if named != wanted {
        problems.push(format!("its apps are {named:?}, the candidate's {APP_CONFIG} names {wanted:?}"));
    }
    for app in listed {
        let name = app["name"].as_str().map_or("", str::trim);
        for key in ["base", "baseTree", "next", "nextTree"] {
            if app[key].as_str().is_none_or(str::is_empty) {
                problems.push(format!("app {name:?}: {key} is missing"));
            }
        }
    }
    problems
}

/// Whether `id` can name a claim file: 1 to 128 of letters, digits, `.`, `_`, `-`.
fn is_claim_id(id: &str) -> bool {
    (1..=128).contains(&id.len()) && id.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'_' | b'-'))
}

/// Verifies every claim in `result["jobs"]` against the bundle (`read`), `pins`, and `check_payload`.
fn verify_claim_entries(
    result: &Value,
    pins: &TrustPins,
    read: &dyn Fn(&str) -> Result<Vec<u8>, String>,
    check_payload: &dyn Fn(&str, &Value, &Value) -> Result<(), String>,
) -> Result<JobsVerified, Vec<String>> {
    let Some(listed) = result["jobs"].as_array().filter(|jobs| !jobs.is_empty()) else {
        return Err(vec!["it lists no broker job: nothing in it is signed".to_owned()]);
    };
    let mut problems = Vec::new();
    let mut verified = 0;
    for (at, job) in listed.iter().enumerate() {
        let Some(id) = job["requestId"].as_str().filter(|id| is_claim_id(id)) else {
            problems.push(format!("job {at}: its job id cannot name a file"));
            continue;
        };
        let Some(listed_sha) = job["claimSha256"].as_str() else {
            problems.push(format!("job {id}: it carries no claim hash"));
            continue;
        };
        let bytes = match read(id) {
            Ok(bytes) => bytes,
            Err(why) => {
                problems.push(format!("job {id}: its claim is not in the bundle ({why})"));
                continue;
            }
        };
        if sha256_hex(&bytes) != listed_sha {
            problems.push(format!("job {id}: the claim in the bundle is not the one listed (sha256 differs)"));
            continue;
        }
        let doc: Value = match serde_json::from_slice(&bytes) {
            Ok(doc) => doc,
            Err(_) => {
                problems.push(format!("job {id}: its claim is not JSON"));
                continue;
            }
        };
        if doc.as_object().is_none_or(|object| object.keys().any(|key| key != "id" && key != "publication")) {
            problems.push(format!("job {id}: the bundle holds more than the claim (only id and publication may be handed over)"));
            continue;
        }
        let payload = match verify_publication_claim(&doc, pins) {
            Ok(payload) => payload,
            Err(error) => {
                problems.push(format!("job {id}: {}: {}", error.code, error.message));
                continue;
            }
        };
        if doc["id"].as_str() != Some(id) || payload["jobId"].as_str() != Some(id) {
            problems.push(format!("job {id}: the claim is for another job"));
        } else if let Err(problem) = check_payload(id, job, &payload) {
            problems.push(problem);
        } else {
            verified += 1;
        }
    }
    if problems.is_empty() {
        Ok(JobsVerified { jobs: verified, launches: Vec::new() })
    } else {
        Err(problems)
    }
}

/// The broker claims a twelve-line result lists, checked against the bundle: each claim is in the bundle with the listed sha256, is only `{ id, publication }`, is signed by
/// this host's pinned broker key, host and build for that job, and names the commit and tree the result is for (`verify_publication_claim`). At least one job.
fn verify_result_claims(result: &Value, pins: &TrustPins, read: &dyn Fn(&str) -> Result<Vec<u8>, String>) -> Result<JobsVerified, Vec<String>> {
    verify_result_claims_with(result, pins, read, &|_: &Value| None)
}

/// [`verify_result_claims`], and when `expect_nonce` gives a nonce for a listed job, the broker must have signed exactly that nonce for it.
fn verify_result_claims_with(result: &Value, pins: &TrustPins, read: &dyn Fn(&str) -> Result<Vec<u8>, String>, expect_nonce: &dyn Fn(&Value) -> Option<String>) -> Result<JobsVerified, Vec<String>> {
    let (commit, tree) = (result["commit"].as_str().unwrap_or(""), result["tree"].as_str().unwrap_or(""));
    verify_claim_entries(result, pins, read, &|id, job, payload| {
        if payload.pointer("/gate/commit").and_then(Value::as_str) != Some(commit) {
            Err(format!("job {id}: the broker signed commit {}, the result is for {commit}", payload.pointer("/gate/commit").unwrap_or(&Value::Null)))
        } else if payload.pointer("/gate/tree").and_then(Value::as_str) != Some(tree) {
            Err(format!("job {id}: the broker signed tree {}, the result is for {tree}", payload.pointer("/gate/tree").unwrap_or(&Value::Null)))
        } else if let Some(nonce) = expect_nonce(job).filter(|nonce| payload["nonce"].as_str() != Some(nonce.as_str())) {
            Err(format!("job {id}: the broker signed nonce {}, this run and candidate give {nonce}", payload["nonce"]))
        } else {
            Ok(())
        }
    })
}

/// The broker claims a real-app acceptance verdict lists, checked against the bundle: each claim verifies against `pins`, carries a non-empty
/// nonce and a terminal signed result (`SUCCEEDED` with exit 0; `CANCELLED` only for a job the verdict flags as its intentional killRecover
/// probe), and names a `(commit, tree)` pair listed in `result["apps"]` (`base`/`baseTree` or `next`/`nextTree`). `required` is the apps the
/// candidate's own `app-acceptance.json` names: each must have at least one verified claim naming one of its pairs.
fn verify_app_result_claims(result: &Value, required: &[String], pins: &TrustPins, read: &dyn Fn(&str) -> Result<Vec<u8>, String>) -> Result<JobsVerified, Vec<String>> {
    let none: Vec<Value> = Vec::new();
    let mut apps: Vec<(&str, Vec<(&str, &str)>)> = Vec::new();
    for app in result["apps"].as_array().unwrap_or(&none) {
        let Some(name) = app["name"].as_str().map(str::trim).filter(|name| !name.is_empty()) else { continue };
        let mut pairs: Vec<(&str, &str)> = Vec::new();
        for (commit_key, tree_key) in [("base", "baseTree"), ("next", "nextTree")] {
            if let (Some(commit), Some(tree)) = (app[commit_key].as_str().filter(|s| !s.is_empty()), app[tree_key].as_str().filter(|s| !s.is_empty())) {
                pairs.push((commit, tree));
            }
        }
        apps.push((name, pairs));
    }
    let allowed: Vec<(&str, &str)> = apps.iter().flat_map(|(_, pairs)| pairs.iter().copied()).collect();
    if allowed.is_empty() {
        return Err(vec!["it names no app commits and trees (apps)".to_owned()]);
    }
    let covered = std::cell::RefCell::new(vec![false; required.len()]);
    let verified = verify_claim_entries(result, pins, read, &|id, job, payload| {
        if payload["nonce"].as_str().is_none_or(|nonce| nonce.trim().is_empty()) {
            return Err(format!("job {id}: the broker signed no nonce for it"));
        }
        let status = payload.pointer("/result/status").and_then(Value::as_str).unwrap_or("");
        let exit_code = payload.pointer("/result/exitCode").and_then(Value::as_i64);
        let kill_recover = job["killRecover"].as_bool() == Some(true) || job["probe"].as_str() == Some("killRecover");
        let terminal_ok = (status == "SUCCEEDED" && exit_code == Some(0)) || (status == "CANCELLED" && kill_recover);
        if !terminal_ok {
            return Err(format!("job {id}: the broker signed terminal status {status:?} exitCode {}, not SUCCEEDED/0", payload.pointer("/result/exitCode").unwrap_or(&Value::Null)));
        }
        let commit = payload.pointer("/gate/commit").and_then(Value::as_str);
        let tree = payload.pointer("/gate/tree").and_then(Value::as_str);
        if let Some(pair) = commit.zip(tree).filter(|pair| allowed.contains(pair)) {
            for (at, name) in required.iter().enumerate() {
                if apps.iter().any(|(listed, pairs)| *listed == name.as_str() && pairs.contains(&pair)) {
                    covered.borrow_mut()[at] = true;
                }
            }
            return Ok(());
        }
        Err(format!(
            "job {id}: the broker signed commit {} and tree {}, which is not in the verdict's apps",
            payload.pointer("/gate/commit").unwrap_or(&Value::Null),
            payload.pointer("/gate/tree").unwrap_or(&Value::Null)
        ))
    })?;
    let uncovered: Vec<String> =
        required.iter().zip(covered.borrow().iter()).filter(|(_, hit)| !**hit).map(|(name, _)| format!("app {name}: no verified broker claim names one of its commit and tree pairs")).collect();
    if uncovered.is_empty() {
        Ok(verified)
    } else {
        Err(uncovered)
    }
}

/// NN-15: the host gate launcher reads only `<managed_root>/trusted-gates/gate-pointer.json`, written only by
/// `promote` and `demote` here. Exact schema the launcher reads (RightKit `host-gate.mjs`):
/// `{ "action": "promote"|"demote", "install": "<64-hex sealed>", "version": "<semver>", "node": "<pinned absolute node path>", "at": "<ISO-8601 UTC>" }`.
const GATE_POINTER: &str = "gate-pointer.json";

fn gate_pointer_path(managed_root: &Path) -> PathBuf {
    managed_root.join("trusted-gates").join(GATE_POINTER)
}

/// ISO-8601 UTC now, e.g. `2026-11-30T21:20:11Z` (no date crate in this workspace).
fn iso8601_utc_now() -> String {
    let secs = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| d.as_secs());
    let (days, rem) = ((secs / 86_400) as i64, secs % 86_400);
    // Civil-from-days (Howard Hinnant's algorithm).
    let z = days + 719_468;
    let era = if z >= 0 { z } else { z - 146_096 } / 146_097;
    let doe = (z - era * 146_097) as u64;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let year = yoe as i64 + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = if month <= 2 { year + 1 } else { year };
    format!("{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}Z", rem / 3600, (rem % 3600) / 60, rem % 60)
}

/// This host's pinned Node (NN-15): the absolute path of the `node` tool in `<managed_root>/config.json` (`tools[]`), which must be an existing file.
/// There is no fallback to `PATH`: a host with no valid pin has no pinned Node.
fn pinned_node_path(managed_root: &Path) -> Result<PathBuf, String> {
    let config = managed_root.join("config.json");
    let text = fs::read_to_string(&config).map_err(|error| format!("no pinned node: {}", io_text(&config, error)))?;
    let doc: Value = serde_json::from_str(text.strip_prefix('\u{feff}').unwrap_or(&text)).map_err(|error| format!("no pinned node: {} is not valid JSON: {error}", config.display()))?;
    let listed = doc["tools"]
        .as_array()
        .and_then(|tools| tools.iter().find(|tool| tool["id"].as_str() == Some("node")))
        .and_then(|tool| tool["path"].as_str())
        .ok_or_else(|| format!("no pinned node: {} names no node tool path", config.display()))?;
    let path = Path::new(listed);
    if path.is_absolute() && path.is_file() {
        Ok(path.to_path_buf())
    } else {
        Err(format!("no pinned node: {} names {listed}, which is not an absolute path of an existing file", config.display()))
    }
}

/// Atomically writes the NN-15 gate pointer (temp, fsync, rename via the shared atomic writer).
fn write_gate_pointer(managed_root: &Path, action: &str, sealed: &str, version: &str, node: &Path) -> Result<PathBuf, String> {
    let body = serde_json::json!({
        "action": action,
        "install": sealed,
        "version": version,
        "node": node.to_string_lossy(),
        "at": iso8601_utc_now(),
    });
    let path = gate_pointer_path(managed_root);
    let text = format!("{}\n", serde_json::to_string_pretty(&body).map_err(|error| error.to_string())?);
    rustright_core::fs::atomic_write_private(&path, text.as_bytes()).map_err(|error| format!("cannot write {}: {error}", path.display()))?;
    Ok(path)
}

/// The archive version of an intact trusted gate (folder + manifest beside it hashing to its name, files
/// matching the manifest, readable source record), or `None` when the gate is missing or not intact.
fn trusted_gate_version(trusted_root: &Path, sealed: &str) -> Option<String> {
    let folder = trusted_root.join(sealed);
    if !folder.is_dir() {
        return None;
    }
    let manifest_file = with_suffix(&folder, ".manifest.txt");
    let manifest = fs::read_to_string(&manifest_file).ok()?;
    if sha256_hex(manifest.as_bytes()) != sealed {
        return None;
    }
    let mut files = Vec::new();
    manifest_lines(&folder, &folder, &mut files).ok()?;
    if format!("{}\n", files.join("\n")) != manifest {
        return None;
    }
    let source: Value = serde_json::from_str(&fs::read_to_string(folder.join(SOURCE_RECORD)).ok()?).ok()?;
    if source["schema"].as_str() != Some(SOURCE_SCHEMA) {
        return None;
    }
    source["version"].as_str().filter(|version| !version.is_empty()).map(str::to_owned)
}

/// Undoes a gate move (`promote` or `demote`) that failed part-way: the folder and its manifest go back from `to` to `from`, and `created_receipt` (the
/// kept verdict the move wrote, if it did) is removed. `Err` names what could not be undone.
fn undo_move(from: &Path, to: &Path, from_manifest: &Path, to_manifest: &Path, created_receipt: Option<&Path>) -> Result<(), String> {
    let mut failed = Vec::new();
    if to.exists() {
        let back = set_mode(to, 0o755).and_then(|()| rename_with_retry(to, from)).and_then(|()| set_mode(from, 0o555));
        if let Err(error) = back {
            failed.push(io_text(from, error));
        }
    } else if from.is_dir() {
        let _ = set_mode(from, 0o555);
    }
    if to_manifest.exists() && !from_manifest.exists() {
        if let Err(error) = fs::rename(to_manifest, from_manifest) {
            failed.push(io_text(from_manifest, error));
        }
    }
    if let Some(kept) = created_receipt.filter(|kept| kept.exists()) {
        let _ = set_mode(kept, 0o644);
        if let Err(error) = fs::remove_file(kept) {
            failed.push(io_text(kept, error));
        }
    }
    if failed.is_empty() {
        Ok(())
    } else {
        Err(failed.join("; "))
    }
}

/// `promote`: the candidate `sealed` becomes the trusted gate, only with this host's passing contract-test receipt for exactly that folder.
pub fn promote_gate(options: &PromoteOptions, registry: &dyn Registry) -> Result<String, String> {
    let running_broker = || {
        let place = crate::installed_broker::host_broker_place()?;
        crate::installed_broker::running_broker_pins(&place, &crate::transport::SocketTransport)
    };
    promote_gate_on(options, this_host(), registry, &running_broker, &bundle_jobs)
}

/// The receipt's listed broker jobs, checked against the bundle folder beside it (`rustright-protocol` `verify_contract_jobs`).
fn bundle_jobs(receipt: &Value, sealed: &str, inputs: &ContractInputs, pins: &TrustPins, bundle: &Path) -> Result<JobsVerified, Vec<String>> {
    // A twelve-line result or real-app acceptance verdict lists the claims of its jobs (`job-claims`), not the full job receipts of the old contract test.
    let claim = |id: &str| fs::read(bundle.join(format!("{id}.json"))).map_err(|error| error.to_string());
    if receipt["schema"].as_str() == Some(RESULT_SCHEMA) {
        return verify_result_claims(receipt, pins, &claim);
    }
    if receipt["schema"].as_str() == Some(APP_RESULT_SCHEMA) {
        let required = verdict_required_apps(receipt, inputs).map_err(|why| vec![why])?;
        return verify_app_result_claims(receipt, &required, pins, &claim);
    }
    let read = |id: &str| fs::read(bundle.join(format!("{id}.json"))).map_err(|error| format!("job receipt {id} cannot be read from the bundle ({error})"));
    verify_contract_jobs(receipt, sealed, &inputs.signed_launches, pins, &read)
}

/// How `promote` checks the receipt's signed jobs: the receipt, the sealed digest, the gate's own contract inputs (its launches and apps), this host's pins and the
/// bundle folder.
type JobsCheck<'a> = &'a dyn Fn(&Value, &str, &ContractInputs, &TrustPins, &Path) -> Result<JobsVerified, Vec<String>>;

/// `running_broker`: the broker installed and running on this host, with the key and host name its install recorded, established fresh (never read
/// from an argument). `signed_jobs`: the check of the receipt's broker-signed jobs.
fn promote_gate_on(options: &PromoteOptions, host: &str, registry: &dyn Registry, running_broker: &dyn Fn() -> Result<TrustPins, String>, signed_jobs: JobsCheck<'_>) -> Result<String, String> {
    let pins = running_broker().map_err(|why| format!("the broker installed and running on this host cannot be established: {why}"))?;
    let installed_broker = pins.broker_digest.clone();
    let trusted_root = options.managed_root.join("trusted-gates");
    let to = trusted_root.join(&options.sealed);
    if to.exists() {
        return Err(format!("{} is already the trusted folder of that gate", to.display()));
    }
    let from = trusted_root.join(CANDIDATES).join(&options.sealed);
    if !from.is_dir() {
        return Err(format!("no candidate {}: install it first with trusted-gate --version", from.display()));
    }
    // The candidate must still be what was installed: its manifest hashes to its name, and its files are the ones the manifest lists.
    let from_manifest = with_suffix(&from, ".manifest.txt");
    let manifest = fs::read_to_string(&from_manifest).map_err(|error| io_text(&from_manifest, error))?;
    if sha256_hex(manifest.as_bytes()) != options.sealed {
        return Err(format!("{} is not the manifest the candidate is named after", from_manifest.display()));
    }
    let mut files = Vec::new();
    manifest_lines(&from, &from, &mut files)?;
    if format!("{}\n", files.join("\n")) != manifest {
        return Err(format!("the files of {} are not the ones its manifest lists", from.display()));
    }
    let receipt_text = fs::read_to_string(&options.receipt).map_err(|error| io_text(&options.receipt, error))?;
    let receipt: Value = serde_json::from_str(&receipt_text).map_err(|error| format!("{} is not valid JSON: {error}", options.receipt.display()))?;
    let inputs = contract_inputs(&from)?;
    // GB-98/GB-103: `promote` admits a gate only on this host's real-app acceptance verdict
    // (`rightkit.app-acceptance-verdict/1`) backed by this host's broker-signed jobs. The legacy
    // contract-test receipt, the twelve-line result and peer results no longer promote anything.
    let jobs = {
        if receipt["schema"].as_str() != Some(APP_RESULT_SCHEMA) {
            return Err(format!(
                "the receipt {} is not this host's real-app acceptance verdict ({APP_RESULT_SCHEMA}); contract-test and twelve-line receipts no longer promote a gate",
                options.receipt.display()
            ));
        }
        let problems = app_result_problems(&receipt, &options.sealed, host, &inputs);
        if !problems.is_empty() {
            return Err(format!("the app-acceptance verdict {} does not allow this gate to be trusted: {}", options.receipt.display(), problems.join("; ")));
        }
        // The verdict is a file its author writes; the jobs it lists are signed by this host's broker with a nonce made for this run and this gate (G26).
        // Every listed job must verify, and each launch the gate's own list names must be shown by them: its command, its exit code and its commit, as
        // the broker signed them.
        let bundle = options.receipt.parent().map(|folder| folder.join(CLAIMS_FOLDER)).unwrap_or_default();
        signed_jobs(&receipt, &options.sealed, &inputs, &pins, &bundle)
            .map_err(|problems| format!("the app-acceptance verdict {} is not backed by this host's signed broker jobs: {}", options.receipt.display(), problems.join("; ")))?
    };
    // A gate becomes trusted only as the published bytes: the registry must serve this version with the integrity of the archive that was tested. A
    // candidate staged from CI's packed archive stays a candidate until the release it was packed for is published unchanged.
    let spec = format!("@rightkit/release@{}", inputs.archive_version);
    let served = registry.view(&spec, "dist.integrity", &trusted_root).map_err(|why| format!("{spec} is not readable from the registry ({why}); a gate becomes trusted only once it is published"))?;
    if served.trim() != inputs.archive_integrity {
        let served = if served.trim().is_empty() { "nothing" } else { served.trim() };
        return Err(format!("the registry serves {spec} as {served}; the candidate was installed from {}: a gate becomes trusted only as the published bytes", inputs.archive_integrity));
    }
    // NN-15: resolve the pinned node before writing or moving anything, so a host without one promotes nothing.
    let node = pinned_node_path(&options.managed_root)?;
    // The receipt first, then the manifest, then the folder, then the pointer. The host gate counts a folder only with its manifest beside it. Any failure
    // undoes every earlier step, so a failed promote leaves the disk as it found it.
    let keep = |path: &Path, bytes: &[u8]| -> Result<(), String> {
        match fs::read(path) {
            Ok(existing) if existing == bytes => Ok(()),
            Ok(_) => Err(format!("{} exists and is another receipt", path.display())),
            Err(_) => write_new_read_only(path, bytes).map_err(|error| io_text(path, error)),
        }
    };
    let kept_name = "app-acceptance-verdict";
    let kept = trusted_root.join(format!("{}.{kept_name}.json", options.sealed));
    let to_manifest = with_suffix(&to, ".manifest.txt");
    let created_verdict = !kept.exists();
    let undo = |error: String| -> String {
        match undo_move(&from, &to, &from_manifest, &to_manifest, created_verdict.then_some(kept.as_path())) {
            Ok(()) => error,
            Err(why) => format!("{error} (rollback failed: {why})"),
        }
    };
    keep(&kept, receipt_text.as_bytes()).map_err(undo)?;
    fs::rename(&from_manifest, &to_manifest).map_err(|error| undo(io_text(&to_manifest, error)))?;
    // Moving a folder to another parent rewrites its `..` entry, which a read-only folder refuses on Unix: writable for the move, read-only again after it.
    let moved = set_mode(&from, 0o755).and_then(|()| rename_with_retry(&from, &to)).and_then(|()| set_mode(&to, 0o555));
    if let Err(error) = moved {
        return Err(undo(io_text(&to, error)));
    }
    // NN-15: the launcher's pointer names this gate from here on.
    let pointer = write_gate_pointer(&options.managed_root, "promote", &options.sealed, &inputs.archive_version, &node).map_err(undo)?;
    let enrolled = receipt["broker"]["enrolledDigest"].as_str().unwrap_or("not reported");
    let launches_json = Json::Array(jobs.launches.iter().map(|label| Json::text(label)).collect());
    let text = |path: &Path| Json::text(&path.to_string_lossy());
    let summary = Json::Object(vec![
        ("sealed".to_owned(), Json::text(&options.sealed)),
        ("trustedGate".to_owned(), text(&to)),
        ("manifest".to_owned(), text(&to_manifest)),
        ("receipt".to_owned(), text(&kept)),
        ("mode".to_owned(), Json::text("host")),
        ("host".to_owned(), Json::text(host)),
        ("archiveSha256".to_owned(), Json::text(&inputs.archive_sha256)),
        ("archiveIntegrity".to_owned(), Json::text(&inputs.archive_integrity)),
        ("signedJobs".to_owned(), Json::Number(jobs.jobs.to_string())),
        ("signedLaunches".to_owned(), launches_json),
        ("brokerDigest".to_owned(), Json::text(&installed_broker)),
        ("brokerEnrolledDigest".to_owned(), Json::text(enrolled)),
        ("brokerEnrolledDiffers".to_owned(), Json::Bool(enrolled != installed_broker)),
        ("ciPin".to_owned(), Json::text(&format!("pin brokerDigest {installed_broker} in CI; do not report done until the CI pin names it"))),
        ("gatePointer".to_owned(), text(&pointer)),
    ]);
    Ok(summary.pretty())
}

/// `demote`: the trusted gate `sealed` stops being trusted: its folder moves back under `candidates/`, its
/// manifest beside it, `gate-pointer.json` is atomically repointed to the next intact promoted gate (or removed
/// when none remains), and then the kept verdict record is removed. Everything fallible is resolved before the
/// first move, and a failure before the pointer is written undoes the move. Nothing else is touched.
pub fn demote_gate(sealed: &str, managed_root: &Path) -> Result<String, String> {
    let trusted_root = managed_root.join("trusted-gates");
    let from = trusted_root.join(sealed);
    if !from.is_dir() {
        return Err(format!("{} is not the trusted gate", from.display()));
    }
    let candidates = trusted_root.join(CANDIDATES);
    let to = candidates.join(sealed);
    if to.exists() {
        return Err(format!("{} already exists as a candidate", to.display()));
    }
    let from_manifest = with_suffix(&from, ".manifest.txt");
    let to_manifest = with_suffix(&to, ".manifest.txt");
    // NN-15: the next intact promoted gate (most recently promoted first: its manifest rename is its promote), which the launcher is pointed at, or none.
    let mut intact: Vec<(std::time::SystemTime, String, String)> = Vec::new();
    if let Ok(entries) = fs::read_dir(&trusted_root) {
        for entry in entries.flatten() {
            let Some(name) = entry.file_name().to_str().map(str::to_owned) else { continue };
            if name == sealed || !is_sha256(&name) || !entry.path().is_dir() {
                continue;
            }
            if let Some(version) = trusted_gate_version(&trusted_root, &name) {
                let mtime = fs::metadata(with_suffix(&entry.path(), ".manifest.txt")).and_then(|meta| meta.modified()).unwrap_or(std::time::SystemTime::UNIX_EPOCH);
                intact.push((mtime, name, version));
            }
        }
    }
    intact.sort_by(|a, b| b.0.cmp(&a.0).then_with(|| b.1.cmp(&a.1)));
    let node = if intact.is_empty() { None } else { Some(pinned_node_path(managed_root)?) };
    let kept_files: Vec<PathBuf> =
        ["app-acceptance-verdict", "contract-test-receipt", "peer-result"].iter().map(|kept_name| trusted_root.join(format!("{sealed}.{kept_name}.json"))).filter(|kept| kept.exists()).collect();
    let candidates_existed = candidates.is_dir();
    fs::create_dir_all(&candidates).map_err(|error| io_text(&candidates, error))?;
    let undo = |error: String| -> String {
        let undone = undo_move(&from, &to, &from_manifest, &to_manifest, None);
        if !candidates_existed {
            let _ = fs::remove_dir(&candidates);
        }
        match undone {
            Ok(()) => error,
            Err(why) => format!("{error} (rollback failed: {why})"),
        }
    };
    fs::rename(&from_manifest, &to_manifest).map_err(|error| undo(io_text(&to_manifest, error)))?;
    let moved = set_mode(&from, 0o755).and_then(|()| rename_with_retry(&from, &to)).and_then(|()| set_mode(&to, 0o555));
    if let Err(error) = moved {
        return Err(undo(io_text(&to, error)));
    }
    let pointer = gate_pointer_path(managed_root);
    let next = match (intact.first(), node.as_deref()) {
        (Some((_, next_sealed, next_version)), Some(node)) => Some(write_gate_pointer(managed_root, "demote", next_sealed, next_version, node).map_err(undo)?),
        _ => {
            if pointer.exists() {
                fs::remove_file(&pointer).map_err(|error| undo(io_text(&pointer, error)))?;
            }
            None
        }
    };
    for kept in &kept_files {
        let _ = set_mode(kept, 0o644);
        fs::remove_file(kept).map_err(|error| io_text(kept, error))?;
    }
    Ok(Json::Object(vec![
        ("sealed".to_owned(), Json::text(sealed)),
        ("demotedGate".to_owned(), Json::text(&to.to_string_lossy())),
        ("trustedGate".to_owned(), Json::text(&from.to_string_lossy())),
        ("gatePointer".to_owned(), next.map_or(Json::Null, |path| Json::text(&path.to_string_lossy()))),
        ("nextTrustedGate".to_owned(), intact.first().map_or(Json::Null, |(_, sealed, _)| Json::text(sealed))),
    ])
    .pretty())
}

/// Parses `demote --sealed <sha256> [--managed-root <path>]`.
pub fn parse_demote_args(args: &[String]) -> Result<(String, PathBuf), String> {
    let mut sealed = None;
    let mut managed_root = None;
    let mut index = 0;
    while index < args.len() {
        match args[index].as_str() {
            "--sealed" => {
                sealed = Some(args.get(index + 1).ok_or("demote --sealed <sha256> is required")?.clone());
                index += 2;
            }
            "--managed-root" => {
                managed_root = Some(args.get(index + 1).ok_or("demote --managed-root <path> needs a value")?.clone());
                index += 2;
            }
            other => return Err(format!("unknown demote argument {other}")),
        }
    }
    let sealed = sealed.ok_or("demote --sealed <sha256> is required")?;
    if !is_sha256(&sealed) {
        return Err("demote --sealed <sha256 the trusted folder is named after> is required".into());
    }
    let root = managed_root.map(PathBuf::from).unwrap_or_else(|| PathBuf::from(default_managed_root()));
    Ok((sealed, root))
}

/// `verify-receipt`: every check `promote` makes, all of them run, every problem listed, nothing written or moved (GB-107). `promote` stops at
/// its first refusal, and its first real run would be the first receipt of a passing contract test; this is how the checks, the bundle of signed
/// jobs and the registry answer are exercised before that day, on any receipt, a failing one included. Returns the report and whether `promote`
/// would accept the receipt now.
pub fn verify_receipt(options: &PromoteOptions, registry: &dyn Registry) -> (String, bool) {
    let running_broker = || {
        let place = crate::installed_broker::host_broker_place()?;
        crate::installed_broker::running_broker_pins(&place, &crate::transport::SocketTransport)
    };
    verify_receipt_on(options, this_host(), registry, &running_broker, &bundle_jobs)
}

fn verify_receipt_on(options: &PromoteOptions, host: &str, registry: &dyn Registry, running_broker: &dyn Fn() -> Result<TrustPins, String>, signed_jobs: JobsCheck<'_>) -> (String, bool) {
    let (mut broker, mut candidate, mut receipt_found, mut jobs_found, mut published) = (Vec::new(), Vec::new(), Vec::new(), Vec::new(), Vec::new());
    let pins = match running_broker() {
        Ok(pins) => Some(pins),
        Err(why) => {
            broker.push(format!("the broker installed and running on this host cannot be established: {why}"));
            None
        }
    };
    let trusted_root = options.managed_root.join("trusted-gates");
    let staged = trusted_root.join(CANDIDATES).join(&options.sealed);
    let (folder, state) = if staged.is_dir() { (staged, "candidate") } else { (trusted_root.join(&options.sealed), "trusted") };
    let mut inputs = None;
    if folder.is_dir() {
        let manifest_file = with_suffix(&folder, ".manifest.txt");
        match fs::read_to_string(&manifest_file) {
            Err(error) => candidate.push(io_text(&manifest_file, error)),
            Ok(manifest) if sha256_hex(manifest.as_bytes()) != options.sealed => candidate.push(format!("{} is not the manifest the gate is named after", manifest_file.display())),
            Ok(manifest) => {
                let mut files = Vec::new();
                match manifest_lines(&folder, &folder, &mut files) {
                    Err(why) => candidate.push(why),
                    Ok(()) if format!("{}\n", files.join("\n")) != manifest => candidate.push(format!("the files of {} are not the ones its manifest lists", folder.display())),
                    Ok(()) => {}
                }
            }
        }
        match contract_inputs(&folder) {
            Ok(found) => inputs = Some(found),
            Err(why) => candidate.push(why),
        }
    } else {
        candidate.push(format!("no gate {} under {}, as a candidate or trusted", options.sealed, trusted_root.display()));
    }
    let read = fs::read_to_string(&options.receipt).map_err(|error| io_text(&options.receipt, error));
    let receipt = match read.and_then(|text| serde_json::from_str::<Value>(&text).map_err(|error| format!("{} is not valid JSON: {error}", options.receipt.display()))) {
        Ok(receipt) => Some(receipt),
        Err(why) => {
            receipt_found.push(why);
            None
        }
    };
    let mut verified = None;
    if let (Some(receipt), Some(inputs)) = (&receipt, &inputs) {
        // Without the running broker the receipt's own claim stands in, so that one comparison is not reported twice: the broker's absence is already listed.
        let claimed = receipt["broker"]["runtimeDigest"].as_str().unwrap_or_default();
        let installed = pins.as_ref().map_or(claimed, |pins| pins.broker_digest.as_str());
        let schema = receipt["schema"].as_str();
        // Verifier parity with `promote_gate_on`: legacy schemas are refused identically, so
        // `wouldPromote` can never be true for a receipt `promote` refuses on its schema alone.
        let legacy = schema == Some(RECEIPT_SCHEMA) || schema == Some(RESULT_SCHEMA);
        let app_verdict = schema == Some(APP_RESULT_SCHEMA);
        receipt_found = if legacy {
            vec![format!(
                "the receipt {} is not this host's real-app acceptance verdict ({APP_RESULT_SCHEMA}); contract-test and twelve-line receipts no longer promote a gate",
                options.receipt.display()
            )]
        } else if app_verdict {
            app_result_problems(receipt, &options.sealed, host, inputs)
        } else {
            receipt_problems(receipt, &options.sealed, host, inputs, installed)
        };
        if legacy {
            jobs_found = receipt_found.clone();
        } else if let Some(pins) = &pins {
            let bundle = options.receipt.parent().map(|folder| folder.join(if app_verdict { CLAIMS_FOLDER } else { JOB_RECEIPTS_FOLDER })).unwrap_or_default();
            match signed_jobs(receipt, &options.sealed, inputs, pins, &bundle) {
                Ok(jobs) => verified = Some(jobs),
                Err(problems) => jobs_found = problems,
            }
        } else {
            jobs_found.push("not judged: the running broker's key and digest are what the signed jobs are checked against (see broker)".to_owned());
        }
    } else if receipt.is_some() {
        // A section left empty must mean "checked and clean", never "not looked at".
        receipt_found.push("not judged: the gate's own list of what its contract test must report could not be read (see gate)".to_owned());
        jobs_found.push("not judged: the gate's own list names the launches that must be signed (see gate)".to_owned());
    }
    if let Some(inputs) = &inputs {
        let spec = format!("@rightkit/release@{}", inputs.archive_version);
        match registry.view(&spec, "dist.integrity", &trusted_root) {
            Err(why) => published.push(format!("{spec} is not readable from the registry ({why}); a gate becomes trusted only once it is published")),
            Ok(served) if served.trim() != inputs.archive_integrity => {
                let served = if served.trim().is_empty() { "nothing" } else { served.trim() };
                published.push(format!("the registry serves {spec} as {served}; the gate was installed from {}", inputs.archive_integrity));
            }
            Ok(_) => {}
        }
    }
    if state == "trusted" && folder.is_dir() {
        candidate.push(format!("{} is already the trusted folder of that gate: there is nothing to promote", folder.display()));
    }
    // Verifier parity with `promote_gate_on`: it refuses a host with no pinned Node before moving anything.
    if let Err(why) = pinned_node_path(&options.managed_root) {
        candidate.push(why);
    }
    let sections = [("broker", broker), ("gate", candidate), ("receipt", receipt_found), ("signedJobs", jobs_found), ("published", published)];
    let would_promote = sections.iter().all(|(_, problems)| problems.is_empty());
    let list = |texts: &[String]| Json::Array(texts.iter().map(|text| Json::text(text)).collect());
    let problems = Json::Object(sections.iter().map(|(name, problems)| ((*name).to_owned(), list(problems))).collect());
    let summary = Json::Object(vec![
        ("sealed".to_owned(), Json::text(&options.sealed)),
        ("gate".to_owned(), Json::text(&folder.to_string_lossy())),
        ("state".to_owned(), Json::text(state)),
        ("receipt".to_owned(), Json::text(&options.receipt.to_string_lossy())),
        ("host".to_owned(), Json::text(host)),
        ("wouldPromote".to_owned(), Json::Bool(would_promote)),
        ("signedJobs".to_owned(), verified.as_ref().map_or(Json::Null, |jobs| Json::Number(jobs.jobs.to_string()))),
        ("signedLaunches".to_owned(), verified.as_ref().map_or(Json::Null, |jobs| list(&jobs.launches))),
        ("brokerDigest".to_owned(), pins.as_ref().map_or(Json::Null, |pins| Json::text(&pins.broker_digest))),
        ("problems".to_owned(), problems),
    ]);
    (summary.pretty(), would_promote)
}

/// [`run`] with the registry supplied.
pub fn run_with(args: &[String], registry: &dyn Registry) -> Exit {
    if let Some((_, rest)) = args.split_first().filter(|(first, _)| first.as_str() == "verify-receipt") {
        return match parse_promote_args(rest) {
            // The report is the answer either way: status 0 when `promote` would accept the receipt, 1 when it would not.
            Ok(options) => {
                let (report, would_promote) = verify_receipt(&options, registry);
                Exit::with_code(u8::from(!would_promote), format!("{report}\n"))
            }
            Err(message) => Exit::failed(WHO, &message, String::new()),
        };
    }
    let result = match args.split_first() {
        Some((first, rest)) if first.as_str() == "promote" => parse_promote_args(rest).and_then(|options| promote_gate(&options, registry)),
        Some((first, rest)) if first.as_str() == "demote" => parse_demote_args(rest).and_then(|(sealed, root)| demote_gate(&sealed, &root)),
        _ => parse_args(args).and_then(|options| install_gate(&options, registry)),
    };
    match result {
        Ok(summary) => Exit::ok(format!("{summary}\n")),
        Err(message) => Exit::failed(WHO, &message, String::new()),
    }
}

/// The `trusted-gate` subcommand: `args` are what follows it on the command line.
pub fn run(args: &[String]) -> Exit {
    run_with(args, &SystemRegistry)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::RefCell;

    const GATE_ENTRY: &[u8] = b"#!/usr/bin/env node\n// the gate\n";
    const TARBALL: &[u8] = b"pretend tarball bytes";
    const RUNNER_TEXT: &[u8] = b"// the contract test\n";
    const SNAPSHOT_TEXT: &[u8] = b"// a module the contract test imports\n";

    /// The launches the fake package's list says must be signed, as RightKit writes them.
    fn launches() -> Value {
        let commands = ["clippy", "test", "build", "check", "doc"];
        serde_json::json!([{"label": "S12:crate", "commands": commands, "exitCode": 0, "commit": "any"}, {"label": "S12:manifest", "commands": commands, "exitCode": 0, "commit": "any"}])
    }

    /// A package's `contract-nn.json` with these ids and these files of the contract test.
    fn contract_list(ids: Value, runner: Value) -> String {
        launch_list(ids, runner, Some(launches()))
    }

    /// The same, with this list of signed launches or with none.
    fn launch_list(ids: Value, runner: Value, signed: Option<Value>) -> String {
        let mut list = serde_json::json!({"schema": NN_LIST_SCHEMA, "ids": ids, "contractSha256": "c".repeat(64), "budgetsSha256": "d".repeat(64), "runnerFiles": runner});
        if let Some(signed) = signed {
            list["signedLaunches"] = signed;
        }
        list.to_string()
    }

    /// The list the fake package ships.
    fn shipped_list() -> String {
        contract_list(serde_json::json!(["NN01", "NN30", "NN31"]), serde_json::json!(["gate-acceptance.mjs", "snapshot.mjs"]))
    }

    /// A registry that serves one tarball: its integrity is right unless told otherwise, and `add` lays down a package tree.
    struct FakeRegistry {
        tarball: Vec<u8>,
        integrity: String,
        url: String,
        /// The package's `contract-nn.json`; `None` for a gate published before that list.
        nn_list: Option<String>,
        /// What GitHub says about CI run 42, and the files of its `publish-packed` artifact.
        run: String,
        packed: Vec<(String, Vec<u8>)>,
        calls: RefCell<Vec<String>>,
        /// Files of the twelve-line judge the package ships (`name`, bytes); none for a gate published before it.
        judge: Vec<(&'static str, Vec<u8>)>,
    }

    const RUN_COMMIT: &str = "cccccccccccccccccccccccccccccccccccccccc";

    /// The sealed manifest of a pack run: one unit, `@rightkit/release` 0.6.45, whose archive is `bytes`.
    fn pack_manifest(run: &str, commit: &str, bytes: &[u8]) -> Value {
        let unit = serde_json::json!({"name": "@rightkit/release", "version": "0.6.45", "file": "rightkit-release-0.6.45.tgz", "sha256": sha256_hex(bytes), "integrity": integrity_of(bytes)});
        serde_json::json!({"schema": 1, "registry": "npm", "commit": commit, "repository": RIGHTKIT_REPOSITORY, "runId": run, "runAttempt": "1", "units": [unit]})
    }

    impl FakeRegistry {
        fn new() -> Self {
            let tarball = TARBALL.to_vec();
            let run = serde_json::json!({
                "id": 42, "path": PACK_WORKFLOW, "head_branch": "main", "head_sha": RUN_COMMIT, "event": "workflow_dispatch",
                "status": "completed", "conclusion": "success", "repository": {"full_name": RIGHTKIT_REPOSITORY}
            });
            let packed = vec![("manifest.json".to_owned(), pack_manifest("42", RUN_COMMIT, &tarball).to_string().into_bytes()), ("rightkit-release-0.6.45.tgz".to_owned(), tarball.clone())];
            Self {
                integrity: integrity_of(&tarball),
                tarball,
                url: "https://registry.example/rightkit-release.tgz".to_owned(),
                nn_list: Some(shipped_list()),
                run: run.to_string(),
                packed,
                calls: RefCell::new(Vec::new()),
                judge: Vec::new(),
            }
        }
    }

    impl Registry for FakeRegistry {
        fn view(&self, spec: &str, field: &str, _cwd: &Path) -> Result<String, String> {
            self.calls.borrow_mut().push(format!("view {spec} {field}"));
            Ok(match field {
                "dist.integrity" => format!("{}\n", self.integrity),
                _ => format!("{}\n", self.url),
            })
        }

        fn download(&self, url: &str, into: &Path) -> Result<(), String> {
            self.calls.borrow_mut().push(format!("download {url}"));
            fs::write(into, &self.tarball).map_err(|error| error.to_string())
        }

        fn add(&self, tarball: &Path, staging: &Path, _cwd: &Path) -> Result<(), String> {
            self.calls.borrow_mut().push(format!("add {}", tarball.file_name().expect("name").to_string_lossy()));
            let bin = staging.join("node_modules").join("@rightkit").join("release").join("bin");
            fs::create_dir_all(&bin).map_err(|error| error.to_string())?;
            fs::write(bin.join("rightkit-gate.mjs"), GATE_ENTRY).map_err(|error| error.to_string())?;
            let release = staging.join("node_modules").join("@rightkit").join("release");
            if let Some(list) = &self.nn_list {
                fs::write(release.join("contract-nn.json"), list).map_err(|error| error.to_string())?;
            }
            fs::write(release.join("gate-acceptance.mjs"), RUNNER_TEXT).map_err(|error| error.to_string())?;
            fs::write(release.join("snapshot.mjs"), SNAPSHOT_TEXT).map_err(|error| error.to_string())?;
            for (name, bytes) in &self.judge {
                fs::write(release.join(name), bytes).map_err(|error| error.to_string())?;
            }
            fs::write(release.join("package.json"), "{\"name\":\"@rightkit/release\",\"version\":\"0.6.45\"}\n").map_err(|error| error.to_string())
        }

        fn ci_run(&self, run: &str) -> Result<String, String> {
            self.calls.borrow_mut().push(format!("run {run}"));
            Ok(self.run.clone())
        }

        fn ci_artifact(&self, run: &str, name: &str, into: &Path) -> Result<(), String> {
            self.calls.borrow_mut().push(format!("artifact {run} {name}"));
            fs::create_dir_all(into).map_err(|error| error.to_string())?;
            for (file, bytes) in &self.packed {
                fs::write(into.join(file), bytes).map_err(|error| error.to_string())?;
            }
            Ok(())
        }
    }

    struct Host {
        root: tempfile::TempDir,
    }

    /// The installed gate is read-only on purpose; make it removable so the temporary folder can go.
    fn thaw(dir: &Path) {
        let _ = set_mode(dir, 0o755);
        for entry in fs::read_dir(dir).into_iter().flatten().flatten() {
            let path = entry.path();
            if entry.file_type().is_ok_and(|kind| kind.is_dir()) {
                thaw(&path);
            } else {
                let _ = set_mode(&path, 0o644);
            }
        }
    }

    impl Drop for Host {
        fn drop(&mut self) {
            thaw(self.root.path());
        }
    }

    impl Host {
        fn new() -> Self {
            Self { root: tempfile::tempdir().expect("tempdir") }
        }

        fn path(&self, name: &str) -> PathBuf {
            self.root.path().join(name)
        }

        fn options(&self, config: &str, adapter_scripts: &[String]) -> Options {
            fs::write(self.path("config.json"), config).expect("config");
            Options {
                version: "0.6.45".to_owned(),
                config: self.path("config.json"),
                out: self.path("candidate.json"),
                managed_root: self.path("managed"),
                adapter_scripts: adapter_scripts.to_vec(),
                from_run: None,
                from_archive: None,
            }
        }
    }

    // Keys deliberately out of alphabetical order: the candidate must keep them where they were.
    const CONFIG: &str = r#"{
  "unixSocket": "/run/b.sock",
  "admission": {
    "mode": "gate",
    "trustedEntry": {"path": "/old/rightkit-gate.mjs", "sha256": "0000"}
  },
  "adapters": {
    "rightkit-dispatch": {"kind": "script", "script": {"path": "/old/dispatch.mjs", "sha256": "1111"}}
  },
  "bounds": {"cutoverGraceMs": 1800000}
}"#;

    #[test]
    fn installing_a_version_makes_a_digest_named_read_only_folder_and_a_candidate_that_changes_only_the_pin() {
        let host = Host::new();
        let options = host.options(CONFIG, &[]);
        let registry = FakeRegistry::new();
        let summary = install_gate(&options, &registry).expect("install");

        let entry_line = format!("./node_modules/@rightkit/release/bin/rightkit-gate.mjs\tfile\t-\t{}", sha256_hex(GATE_ENTRY));
        let package_line = format!("./node_modules/@rightkit/release/package.json\tfile\t-\t{}", sha256_hex(b"{\"name\":\"@rightkit/release\",\"version\":\"0.6.45\"}\n"));
        let json_line = format!("./package.json\tfile\t-\t{}", sha256_hex(b"{\"name\":\"rightkit-trusted-gate\",\"private\":true}\n"));
        let list_line = format!("./node_modules/@rightkit/release/contract-nn.json\tfile\t-\t{}", sha256_hex(shipped_list().as_bytes()));
        let runner_line = format!("./node_modules/@rightkit/release/gate-acceptance.mjs\tfile\t-\t{}", sha256_hex(RUNNER_TEXT));
        let snapshot_line = format!("./node_modules/@rightkit/release/snapshot.mjs\tfile\t-\t{}", sha256_hex(SNAPSHOT_TEXT));
        let origin = vec![field("origin", "registry"), field("tarball", "https://registry.example/rightkit-release.tgz")];
        let source = source_record("0.6.45", &Archive { tarball: PathBuf::new(), sha256: sha256_hex(TARBALL), integrity: integrity_of(TARBALL), origin });
        let source_line = format!("./trusted-gate-source.json\tfile\t-\t{}", sha256_hex(source.as_bytes()));
        let manifest = format!("{entry_line}\n{list_line}\n{runner_line}\n{package_line}\n{snapshot_line}\n{json_line}\n{source_line}\n");
        let name = sha256_hex(manifest.as_bytes());
        let trusted = host.path("managed").join("trusted-gates").join(&name);
        let target = host.path("managed").join("trusted-gates").join("candidates").join(&name);
        assert!(!trusted.exists(), "a new install is a candidate, outside the folders the host gate lists");
        assert_eq!(fs::read_to_string(with_suffix(&target, ".manifest.txt")).expect("manifest"), manifest);
        let entry = target.join("node_modules").join("@rightkit").join("release").join("bin").join("rightkit-gate.mjs");
        assert_eq!(fs::read(&entry).expect("entry"), GATE_ENTRY);
        assert!(fs::metadata(&entry).expect("meta").permissions().readonly(), "the installed files are read-only");

        let candidate = fs::read_to_string(host.path("candidate.json")).expect("candidate");
        let expected = format!(
            "{{\n  \"unixSocket\": \"/run/b.sock\",\n  \"admission\": {{\n    \"mode\": \"gate\",\n    \"trustedEntry\": {{\n      \"path\": {path},\n      \"sha256\": \"{sha}\"\n    }}\n  }},\n  \"adapters\": {{\n    \"rightkit-dispatch\": {{\n      \"kind\": \"script\",\n      \"script\": {{\n        \"path\": \"/old/dispatch.mjs\",\n        \"sha256\": \"1111\"\n      }}\n    }}\n  }},\n  \"bounds\": {{\n    \"cutoverGraceMs\": 1800000\n  }}\n}}\n",
            path = serde_json::to_string(&trusted.join("node_modules").join("@rightkit").join("release").join("bin").join("rightkit-gate.mjs").to_string_lossy()).expect("json"),
            sha = sha256_hex(GATE_ENTRY)
        );
        assert_eq!(candidate, expected);

        let printed: serde_json::Value = serde_json::from_str(&summary).expect("summary is JSON");
        assert_eq!(printed["version"], "0.6.45");
        assert_eq!(printed["candidateGate"].as_str().map(str::to_owned), Some(target.to_string_lossy().into_owned()));
        assert!(printed.get("trustedGate").is_none(), "a candidate is never called the trusted gate: {summary}");
        assert_eq!(printed["trustedEntry"]["sha256"], sha256_hex(GATE_ENTRY));
        assert_eq!(printed["sealed"], name);
        assert_eq!((printed["archiveSha256"].as_str(), printed["archiveIntegrity"].as_str()), (Some(sha256_hex(TARBALL).as_str()), Some(integrity_of(TARBALL).as_str())));
        assert_eq!(fs::read_to_string(target.join("trusted-gate-source.json")).expect("source record"), source);
        assert!(printed["state"].as_str().is_some_and(|state| state.starts_with("candidate: ")), "{summary}");
        assert!(summary.starts_with("{\n  \"version\": \"0.6.45\",\n  \"candidateGate\": "), "{summary}");
        assert_eq!(
            *registry.calls.borrow(),
            vec![
                "view @rightkit/release@0.6.45 dist.integrity",
                "view @rightkit/release@0.6.45 dist.tarball",
                "download https://registry.example/rightkit-release.tgz",
                "add rightkit-release-0.6.45.tgz"
            ]
        );
        let leftovers: Vec<_> = fs::read_dir(host.path("managed").join("trusted-gates"))
            .expect("list")
            .flatten()
            .map(|entry| entry.file_name().to_string_lossy().into_owned())
            .filter(|name| name.starts_with(".staging-"))
            .collect();
        assert!(leftovers.is_empty(), "the staging folder is removed: {leftovers:?}");
    }

    #[test]
    fn installing_the_same_version_again_reuses_the_folder() {
        let host = Host::new();
        let options = host.options(CONFIG, &[]);
        let first = install_gate(&options, &FakeRegistry::new()).expect("first");
        let second = install_gate(&options, &FakeRegistry::new()).expect("second install finds the same folder");
        assert_eq!(first, second);
    }

    #[test]
    fn an_existing_folder_with_another_manifest_is_refused() {
        let host = Host::new();
        let options = host.options(CONFIG, &[]);
        let summary = install_gate(&options, &FakeRegistry::new()).expect("install");
        let printed: serde_json::Value = serde_json::from_str(&summary).expect("summary is JSON");
        let manifest = PathBuf::from(printed["manifest"].as_str().expect("manifest path"));
        set_mode(&manifest, 0o644).expect("unlock");
        fs::write(&manifest, "tampered\n").expect("tamper");
        let error = install_gate(&options, &FakeRegistry::new()).expect_err("manifest differs");
        assert!(error.ends_with("exists with a different manifest"), "{error}");
    }

    #[test]
    fn a_tarball_that_is_not_the_registrys_is_refused_before_anything_is_installed() {
        let host = Host::new();
        let options = host.options(CONFIG, &[]);
        let mut registry = FakeRegistry::new();
        registry.integrity = integrity_of(b"other bytes");
        let error = install_gate(&options, &registry).expect_err("integrity");
        assert!(error.contains("tarball integrity sha512-") && error.contains("is not the registry's"), "{error}");
        assert!(!registry.calls.borrow().iter().any(|call| call.starts_with("add ")), "nothing was installed");
        assert!(!host.path("candidate.json").exists());
        let entries: Vec<_> = fs::read_dir(host.path("managed").join("trusted-gates")).expect("list").flatten().collect();
        assert!(entries.is_empty(), "the staging folder is removed on failure: {entries:?}");
    }

    #[test]
    fn a_registry_that_names_no_integrity_or_no_https_tarball_is_refused() {
        let host = Host::new();
        let options = host.options(CONFIG, &[]);
        let mut unpublished = FakeRegistry::new();
        unpublished.integrity = String::new();
        assert!(install_gate(&options, &unpublished).expect_err("unpublished").ends_with("has no registry integrity (is it published?)"));
        let mut plain = FakeRegistry::new();
        plain.url = "http://registry.example/x.tgz".to_owned();
        assert!(install_gate(&options, &plain).expect_err("http").contains("has no https tarball URL in the registry (http://registry.example/x.tgz)"));
    }

    #[test]
    fn an_adapter_script_is_pinned_as_a_digest_named_read_only_copy() {
        let host = Host::new();
        let script = host.path("rightkit-dispatch.mjs");
        fs::write(&script, "export const dispatch = 1;\n").expect("script");
        let pair = format!("rightkit-dispatch={}", script.display());
        let options = host.options(CONFIG, &[pair]);
        install_gate(&options, &FakeRegistry::new()).expect("install");
        let digest = sha256_hex(b"export const dispatch = 1;\n");
        let copy = host.path("managed").join("agent-policy").join(format!("rightkit-dispatch-{digest}.mjs"));
        assert_eq!(fs::read(&copy).expect("copy"), b"export const dispatch = 1;\n");
        assert!(fs::metadata(&copy).expect("meta").permissions().readonly());
        let candidate = fs::read_to_string(host.path("candidate.json")).expect("candidate");
        assert!(candidate.contains(&format!("\"path\": {},\n        \"sha256\": \"{digest}\"", serde_json::to_string(&copy.to_string_lossy()).expect("json"))), "{candidate}");
        // Pinning it again finds the copy and accepts it.
        install_gate(&options, &FakeRegistry::new()).expect("again");
        fs::write(&script, "changed\n").expect("change the source");
        let changed = sha256_hex(b"changed\n");
        assert_ne!(changed, digest, "another source is another digest, so another file");
        install_gate(&options, &FakeRegistry::new()).expect("a changed script is a new copy");
        assert!(host.path("managed").join("agent-policy").join(format!("rightkit-dispatch-{changed}.mjs")).exists());
    }

    #[test]
    fn a_bad_adapter_script_argument_or_a_config_without_that_adapter_is_refused() {
        let host = Host::new();
        let script = host.path("a.mjs");
        fs::write(&script, "x").expect("script");
        let refused = |pair: String| install_gate(&host.options(CONFIG, &[pair]), &FakeRegistry::new()).expect_err("refused");
        assert_eq!(refused("rightkit-dispatch".to_owned()), "--adapter-script <id>=<absolute source file> (got rightkit-dispatch)");
        assert_eq!(refused("rightkit-dispatch=relative.mjs".to_owned()), "--adapter-script <id>=<absolute source file> (got rightkit-dispatch=relative.mjs)");
        assert_eq!(refused(format!("other={}", script.display())), "--adapter-script other: the config has no adapters.other.script.path");
    }

    #[test]
    fn the_candidate_adds_the_admission_object_when_the_config_has_none() {
        let options = Options {
            version: "0.6.45".to_owned(),
            config: PathBuf::from("/c.json"),
            out: PathBuf::from("/o.json"),
            managed_root: PathBuf::from("/m"),
            adapter_scripts: Vec::new(),
            from_run: None,
            from_archive: None,
        };
        let candidate = candidate_config("{\"b\": 1, \"a\": 2}", Path::new("/g/entry.mjs"), "abc", &options).expect("candidate");
        assert_eq!(candidate.pretty(), "{\n  \"b\": 1,\n  \"a\": 2,\n  \"admission\": {\n    \"trustedEntry\": {\n      \"path\": \"/g/entry.mjs\",\n      \"sha256\": \"abc\"\n    }\n  }\n}");
        assert!(candidate_config("[1]", Path::new("/g/entry.mjs"), "abc", &options).is_err(), "a config that is not an object is refused");
        assert!(candidate_config("{\"admission\": 3}", Path::new("/g/entry.mjs"), "abc", &options).is_err());
    }

    #[test]
    fn the_arguments_are_checked_as_the_script_checked_them() {
        let args = |list: &[&str]| list.iter().map(|arg| (*arg).to_owned()).collect::<Vec<String>>();
        let config = if cfg!(windows) { "C:\\cfg.json" } else { "/cfg.json" };
        let out = if cfg!(windows) { "C:\\out.json" } else { "/out.json" };
        let good = args(&["--version", "0.6.45", "--config", config, "--out", out, "--managed-root", "/m", "--adapter-script", "a=/x", "--adapter-script", "b=/y"]);
        let from_run = |run: &[&str]| parse_args(&args(&[&["--version", "0.6.45", "--config", config, "--out", out][..], run].concat())).map(|options| options.from_run);
        assert_eq!((from_run(&[]), from_run(&["--from-run", "43933576272"])), (Ok(None), Ok(Some("43933576272".to_owned()))));
        for bad in [&["--from-run"][..], &["--from-run", "abc"][..], &["--from-run", ""][..], &["--from-run", "--out"][..]] {
            assert_eq!(from_run(bad), Err(NEEDS_RUN.to_owned()), "{bad:?}");
        }
        let options = parse_args(&good).expect("parsed");
        assert_eq!((options.version.as_str(), options.managed_root, options.adapter_scripts), ("0.6.45", PathBuf::from("/m"), vec!["a=/x".to_owned(), "b=/y".to_owned()]));
        assert_eq!(parse_args(&args(&["--version", "0.6", "--config", config, "--out", out])).expect_err("version"), "--version <x.y.z> of a published @rightkit/release is required");
        assert_eq!(parse_args(&args(&["--version", "0.6.45", "--config", "cfg.json", "--out", out])).expect_err("config"), "--config <absolute path of the host config.json> is required");
        assert_eq!(parse_args(&args(&["--version", "0.6.45", "--config", config])).expect_err("out"), "--out <absolute path for the candidate config> is required");
        let default_root = parse_args(&args(&["--version", "1.2.3-rc.1", "--config", config, "--out", out])).expect("prerelease").managed_root;
        assert_eq!(default_root, PathBuf::from(default_managed_root()));
        for version in ["1.2.3", "10.20.30", "1.2.3-beta.1", "1.2.3-a-b"] {
            assert!(is_version(version), "{version}");
        }
        for version in ["1.2", "1.2.3.4", "a.b.c", "1.2.3-", "1.2.3-é", "1..3", ""] {
            assert!(!is_version(version), "{version}");
        }
    }

    #[test]
    fn the_integrity_is_the_registrys_sha512_in_base64() {
        // sha512("") in base64, as an npm lockfile writes it.
        assert_eq!(integrity_of(b""), "sha512-z4PhNX7vuL3xVChQ1m2AB9Yg5AULVxXcg/SpIdNs6c5H0NE8XYXysP+DGNKHfuwvY7kxvUdBeoGlODJ6+SfaPg==");
    }

    fn receipt(sealed: &str, host: &str) -> Value {
        let files = serde_json::json!([{"name": "gate-acceptance.mjs", "sha256": sha256_hex(RUNNER_TEXT)}, {"name": "snapshot.mjs", "sha256": sha256_hex(SNAPSHOT_TEXT)}]);
        serde_json::json!({
            "schema": RECEIPT_SCHEMA, "host": host, "commit": "c".repeat(40), "gate": {"kind": "candidate", "version": "0.6.45", "sealedSha256": sealed, "archiveSha256": sha256_hex(TARBALL), "archiveIntegrity": integrity_of(TARBALL)},
            "runnerSha256": sha256_hex(RUNNER_TEXT), "runnerFiles": files, "contractSha256": "c".repeat(64), "budgetsSha256": "d".repeat(64),
            "broker": {"runtimeDigest": "b".repeat(64), "runtimeVersion": "rustright-test", "enrolledDigest": "e".repeat(64)},
            "verdict": "PASS 3 of 3 non-negotiables", "ok": true,
            "nn": {"NN01": "pass", "NN30": "pass", "NN31": "pass"}, "uncheckedClauses": [], "waivers": []
        })
    }

    /// Installs the registry's gate and returns its sealed digest and the candidate folder.
    fn installed_candidate(host: &Host, registry: &FakeRegistry) -> (String, PathBuf) {
        let summary = install_gate(&host.options(CONFIG, &[]), registry).expect("install");
        let printed: Value = serde_json::from_str(&summary).expect("summary is JSON");
        (printed["sealed"].as_str().expect("sealed").to_owned(), PathBuf::from(printed["candidateGate"].as_str().expect("folder")))
    }

    fn promote_with(host: &Host, sealed: &str, receipt: &Value) -> Result<String, String> {
        let file = host.path("contract-test-receipt.json");
        fs::write(&file, format!("{receipt}\n")).expect("receipt");
        promote_gate_on(&promote_options(host, sealed), "mac", &FakeRegistry::new(), &running_broker, &jobs_verify)
    }

    /// The broker installed and running on the test host: digest `bbb…`, with the host name and key its install recorded.
    fn running_broker() -> Result<TrustPins, String> {
        Ok(TrustPins { public_key: "04".to_owned(), key_id: "k".repeat(64), host: "test-host".to_owned(), broker_digest: "b".repeat(64) })
    }

    /// A receipt whose listed jobs all verify and show both launches the gate's list names. The signatures and the launch rules themselves are tested
    /// in `rustright-protocol`.
    fn jobs_verify(_: &Value, _: &str, _: &ContractInputs, _: &TrustPins, _: &Path) -> Result<JobsVerified, Vec<String>> {
        Ok(JobsVerified { jobs: 2, launches: vec!["S12:crate".to_owned(), "S12:manifest".to_owned()] })
    }

    fn promote_options(host: &Host, sealed: &str) -> PromoteOptions {
        PromoteOptions { sealed: sealed.to_owned(), receipt: host.path("contract-test-receipt.json"), managed_root: host.path("managed") }
    }

    #[test]
    fn a_candidate_becomes_the_trusted_gate_only_with_this_hosts_passing_receipt_for_it() {
        let host = Host::new();
        let (sealed, folder) = installed_candidate(&host, &FakeRegistry::new());
        let trusted = host.path("managed").join("trusted-gates").join(&sealed);
        let refused = |change: &dyn Fn(&mut Value)| {
            let mut changed = receipt(&sealed, "mac");
            change(&mut changed);
            promote_with(&host, &sealed, &changed).expect_err("refused")
        };
        // Step 1B: a contract-test receipt no longer promotes at all, whatever it says.
        assert!(refused(&|r: &mut Value| r["ok"] = Value::Bool(false)).contains("is not this host's real-app acceptance verdict"));
        assert!(refused(&|r: &mut Value| r["host"] = "dell".into()).contains("is not this host's real-app acceptance verdict"));
        assert!(refused(&|r: &mut Value| r["schema"] = "other/1".into()).contains("is not this host's real-app acceptance verdict"));
        let no_broker = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &|| Err("no running broker answered at sock".to_owned()), &jobs_verify).expect_err("no broker");
        assert_eq!(no_broker, "the broker installed and running on this host cannot be established: no running broker answered at sock");
        fs::write(host.path("contract-test-receipt.json"), "not json").expect("receipt");
        let unreadable = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &running_broker, &jobs_verify);
        assert!(unreadable.expect_err("not json").contains("is not valid JSON"));
        assert!(folder.is_dir() && !trusted.exists(), "a refused receipt moves nothing");
    }

    #[test]
    fn a_candidate_that_is_absent_or_whose_files_changed_is_not_promoted() {
        let host = Host::new();
        let (sealed, folder) = installed_candidate(&host, &FakeRegistry::new());
        let absent = "f".repeat(64);
        assert!(promote_with(&host, &absent, &receipt(&absent, "mac")).expect_err("absent").contains("install it first with trusted-gate --version"));
        let entry = folder.join("node_modules").join("@rightkit").join("release").join("bin").join("rightkit-gate.mjs");
        set_mode(&entry, 0o644).expect("unlock");
        fs::write(&entry, "changed\n").expect("change a file");
        assert!(promote_with(&host, &sealed, &receipt(&sealed, "mac")).expect_err("changed").contains("are not the ones its manifest lists"));
        assert!(!host.path("managed").join("trusted-gates").join(&sealed).exists());
    }

    #[test]
    fn verify_receipt_runs_every_check_lists_every_problem_and_moves_nothing() {
        let host = Host::new();
        let (sealed, folder) = installed_candidate(&host, &app_registry());
        write_node_pin(&host);
        let options = promote_options(&host, &sealed);
        let report = |receipt: &Value, registry: &FakeRegistry, broker: &dyn Fn() -> Result<TrustPins, String>, jobs: JobsCheck<'_>| {
            fs::write(host.path("contract-test-receipt.json"), format!("{receipt}\n")).expect("receipt");
            let (text, would_promote) = verify_receipt_on(&options, "mac", registry, broker, jobs);
            (serde_json::from_str::<Value>(&text).expect("the report is JSON"), would_promote)
        };
        let passing = app_verdict(&sealed, "mac", &[("job-1", "0".repeat(64))]);
        // A verdict `promote` would accept: no problem in any section, and still nothing is promoted.
        let (good, would_promote) = report(&passing, &app_registry(), &running_broker, &jobs_verify);
        assert!(would_promote, "{good}");
        assert_eq!((good["wouldPromote"].as_bool(), good["state"].as_str(), good["signedJobs"].as_u64()), (Some(true), Some("candidate"), Some(2)));
        assert_eq!(good["signedLaunches"].to_string(), "[\"S12:crate\",\"S12:manifest\"]");
        for section in ["broker", "gate", "receipt", "signedJobs", "published"] {
            assert_eq!(good["problems"][section].to_string(), "[]", "{section}");
        }
        // Everything wrong at once: each is listed in its own section, where `promote` would have stopped at the first.
        let mut failing = app_verdict(&sealed, "dell", &[("job-1", "0".repeat(64))]);
        failing["pass"] = Value::Bool(false);
        failing["lines"]["AA05"]["status"] = "fail".into();
        fn unsigned(_: &Value, _: &str, _: &ContractInputs, _: &TrustPins, _: &Path) -> Result<JobsVerified, Vec<String>> {
            Err(vec!["no verified broker job for launch S12:crate".to_owned()])
        }
        let mut unpublished = app_registry();
        unpublished.integrity = String::new();
        let (bad, would_promote) = report(&failing, &unpublished, &running_broker, &unsigned);
        assert!(!would_promote);
        let listed = |section: &str| bad["problems"][section].to_string();
        assert!(listed("receipt").contains("its pass is false, not true") && listed("receipt").contains("it is from dell, this host is mac") && listed("receipt").contains("AA05 is fail"), "{bad}");
        assert!(listed("signedJobs").contains("no verified broker job for launch S12:crate"), "{bad}");
        assert!(listed("published").contains("the registry serves @rightkit/release@0.6.45 as nothing"), "{bad}");
        // No running broker: said in its own section; the signed jobs say they were not judged, and the verdict's other fields still are.
        let (no_broker, would_promote) = report(&passing, &app_registry(), &|| Err("no running broker answered at sock".to_owned()), &jobs_verify);
        assert!(!would_promote);
        assert!(no_broker["problems"]["broker"].to_string().contains("no running broker answered at sock"));
        assert_eq!((no_broker["problems"]["receipt"].to_string(), no_broker["signedJobs"].is_null()), ("[]".to_owned(), true));
        assert!(no_broker["problems"]["signedJobs"].to_string().contains("not judged: the running broker's key and digest"), "{no_broker}");
        // A gate that is not installed, and a receipt that is not there.
        let absent = PromoteOptions { sealed: "0".repeat(64), receipt: host.path("missing.json"), managed_root: host.path("managed") };
        let (text, would_promote) = verify_receipt_on(&absent, "mac", &FakeRegistry::new(), &running_broker, &jobs_verify);
        assert!(!would_promote && text.contains("as a candidate or trusted") && text.contains("missing.json"), "{text}");
        // Nothing moved in any of it.
        assert!(folder.is_dir() && !host.path("managed").join("trusted-gates").join(&sealed).exists());
        assert!(!host.path("managed").join("trusted-gates").join(format!("{sealed}.app-acceptance-verdict.json")).exists());
        assert!(!host.path("managed").join("trusted-gates").join(format!("{sealed}.contract-test-receipt.json")).exists());
        // The command: status 1 with the report on stdout when `promote` would refuse.
        let args = |list: &[&str]| list.iter().map(|arg| (*arg).to_owned()).collect::<Vec<String>>();
        let exit = run_with(&args(&["verify-receipt", "--sealed", sealed.as_str(), "--receipt", "relative.json"]), &FakeRegistry::new());
        assert_eq!((exit.code, exit.stderr.contains(NEEDS_RECEIPT)), (1, true));
    }

    #[test]
    fn a_candidate_without_a_well_formed_list_of_non_negotiables_is_not_promoted() {
        let ids = || serde_json::json!(["NN01", "NN30", "NN31"]);
        let runner = || serde_json::json!(["gate-acceptance.mjs", "snapshot.mjs"]);
        let cases = [
            (None, NO_NN_LIST),
            (Some(contract_list(serde_json::json!(["NN01", "NN01"]), runner())), "`ids` must list distinct NN ids"),
            (Some(contract_list(serde_json::json!([]), runner())), "`ids` must list distinct NN ids"),
            (Some(contract_list(ids(), serde_json::json!(["snapshot.mjs"]))), "`runnerFiles` must list the contract test's files"),
            (Some(contract_list(ids(), serde_json::json!(["gate-acceptance.mjs", "../outside.mjs"]))), "`runnerFiles` must list the contract test's files"),
            (Some(contract_list(ids(), serde_json::json!(["gate-acceptance.mjs", "absent.mjs"]))), "the candidate does not ship absent.mjs"),
            // The launches that must be signed: a list without them, with none, or in the old form of step ids, promotes nothing.
            (Some(launch_list(ids(), runner(), None)), "`signedLaunches` must list at least one launch"),
            (Some(launch_list(ids(), runner(), Some(serde_json::json!([])))), "`signedLaunches` must list at least one launch"),
            (Some(launch_list(ids(), runner(), Some(serde_json::json!(["S12"])))), "`signedLaunches` must list at least one launch"),
        ];
        for (list, why) in cases {
            let host = Host::new();
            let mut registry = FakeRegistry::new();
            registry.nn_list = list;
            let (sealed, folder) = installed_candidate(&host, &registry);
            let error = promote_with(&host, &sealed, &receipt(&sealed, "mac")).expect_err("no usable list");
            assert!(error.contains(why), "{error}");
            assert!(folder.is_dir(), "the candidate stays a candidate");
        }
    }

    /// Stages from CI run 42 with `registry`; returns the host (kept so its folders stay) and the result.
    fn stage_from_run(registry: &FakeRegistry) -> (Host, Result<String, String>) {
        let host = Host::new();
        let mut options = host.options(CONFIG, &[]);
        options.from_run = Some("42".to_owned());
        let result = install_gate(&options, registry);
        (host, result)
    }

    #[test]
    fn a_candidate_is_staged_from_the_ci_run_that_packed_it_before_publication() {
        let registry = FakeRegistry::new();
        let (_host, result) = stage_from_run(&registry);
        let summary: Value = serde_json::from_str(&result.expect("staged")).expect("summary is JSON");
        assert!(summary["state"].as_str().is_some_and(|state| state.starts_with("candidate: ")), "{summary}");
        // Nothing is asked of the registry: the release is not published yet.
        assert_eq!(*registry.calls.borrow(), vec!["run 42", "artifact 42 publish-packed", "add rightkit-release-0.6.45.tgz"]);
        let folder = PathBuf::from(summary["candidateGate"].as_str().expect("folder"));
        let record: Value = serde_json::from_str(&fs::read_to_string(folder.join("trusted-gate-source.json")).expect("source record")).expect("record is JSON");
        assert_eq!((record["origin"].as_str(), record["run"].as_str(), record["commit"].as_str()), (Some("ci-archive"), Some("42"), Some(RUN_COMMIT)));
        assert_eq!((record["repository"].as_str(), record["workflow"].as_str()), (Some(RIGHTKIT_REPOSITORY), Some(PACK_WORKFLOW)));
        assert_eq!((record["sha256"].as_str(), record["integrity"].as_str()), (Some(sha256_hex(TARBALL).as_str()), Some(integrity_of(TARBALL).as_str())));
    }

    #[test]
    fn a_candidate_is_staged_from_a_packed_archive_on_this_host_with_no_ci_and_no_registry() {
        let registry = FakeRegistry::new();
        let host = Host::new();
        let file = host.root.path().join("rightkit-release-0.6.45.tgz");
        fs::write(&file, TARBALL).expect("archive");
        let mut options = host.options(CONFIG, &[]);
        options.from_archive = Some(file.clone());
        let summary: Value = serde_json::from_str(&install_gate(&options, &registry).expect("staged")).expect("summary is JSON");
        assert!(summary["state"].as_str().is_some_and(|state| state.starts_with("candidate: ")), "{summary}");
        assert_eq!(*registry.calls.borrow(), vec!["add rightkit-release-0.6.45.tgz"]);
        let folder = PathBuf::from(summary["candidateGate"].as_str().expect("folder"));
        let record: Value = serde_json::from_str(&fs::read_to_string(folder.join("trusted-gate-source.json")).expect("source record")).expect("record is JSON");
        assert_eq!((record["origin"].as_str(), record["file"].as_str()), (Some("local-archive"), Some(file.display().to_string().as_str())));
        assert_eq!((record["sha256"].as_str(), record["integrity"].as_str()), (Some(sha256_hex(TARBALL).as_str()), Some(integrity_of(TARBALL).as_str())));
    }

    #[test]
    fn a_packed_archive_of_another_version_stages_nothing_and_the_two_sources_exclude_each_other() {
        let registry = FakeRegistry::new();
        let host = Host::new();
        let file = host.root.path().join("rightkit-release-0.6.46.tgz");
        fs::write(&file, TARBALL).expect("archive");
        let mut options = host.options(CONFIG, &[]);
        options.version = "0.6.46".to_owned();
        options.from_archive = Some(file);
        assert!(install_gate(&options, &registry).expect_err("other version").contains("not @rightkit/release@0.6.46"));
        let abs = |name: &str| host.root.path().join(name).display().to_string();
        let (config, out, tgz, zip) = (abs("c.json"), abs("o.json"), abs("r.tgz"), abs("not-a-tarball.zip"));
        let args = |extra: &[&str]| parse_args(&[&["--version", "0.6.45", "--config", config.as_str(), "--out", out.as_str()][..], extra].concat().iter().map(|a| (*a).to_owned()).collect::<Vec<_>>());
        assert_eq!(args(&["--from-archive", "relative.tgz"]), Err(NEEDS_ARCHIVE.to_owned()));
        assert_eq!(args(&["--from-archive", zip.as_str()]), Err(NEEDS_ARCHIVE.to_owned()));
        assert!(args(&["--from-archive", tgz.as_str(), "--from-run", "42"]).expect_err("two sources").contains("give one"));
        assert_eq!(args(&["--from-archive", tgz.as_str()]).map(|o| o.from_archive), Ok(Some(PathBuf::from(&tgz))));
    }

    #[test]
    fn a_run_that_is_not_rightkits_green_release_pack_on_main_stages_nothing() {
        let cases = [
            ("/repository/full_name", "someone/fork", "is not a run of RightKit's repository"),
            ("/path", ".github/workflows/other.yml", "is not a run of the pack workflow"),
            ("/head_branch", "feature", "did not run on main"),
            ("/event", "push", "was not dispatched as a release"),
            ("/status", "in_progress", "has not finished"),
            ("/conclusion", "failure", "did not succeed"),
            ("/head_sha", "abc", "names no commit"),
        ];
        for (pointer, value, why) in cases {
            let mut registry = FakeRegistry::new();
            let mut facts: Value = serde_json::from_str(&registry.run).expect("run facts");
            *facts.pointer_mut(pointer).expect("field") = value.into();
            registry.run = facts.to_string();
            let (host, result) = stage_from_run(&registry);
            let error = result.expect_err("refused");
            assert!(error.contains(why), "{pointer}: {error}");
            assert!(!registry.calls.borrow().iter().any(|call| call.starts_with("artifact ") || call.starts_with("add ")), "{pointer}: nothing downloaded or installed");
            assert!(!host.path("managed").join("trusted-gates").join("candidates").exists(), "{pointer}: nothing staged");
        }
    }

    #[test]
    fn an_artifact_that_is_not_the_one_that_run_sealed_stages_nothing() {
        let sealed_by = |run: &str, commit: &str, change: &dyn Fn(&mut Value)| {
            let mut manifest = pack_manifest(run, commit, TARBALL);
            change(&mut manifest);
            let mut registry = FakeRegistry::new();
            registry.packed[0].1 = manifest.to_string().into_bytes();
            registry
        };
        let cases = [
            (sealed_by("43", RUN_COMMIT, &|_: &mut Value| {}), "was not sealed by that run"),
            (sealed_by("42", &"d".repeat(40), &|_: &mut Value| {}), "was not sealed by that run"),
            (sealed_by("42", RUN_COMMIT, &|manifest: &mut Value| manifest["repository"] = "someone/fork".into()), "was sealed for repository \"someone/fork\""),
            // A run that packed crates, as every pack run of 16 November did: named for what it is.
            (sealed_by("42", RUN_COMMIT, &|manifest: &mut Value| manifest["registry"] = "crates".into()), "packed for registry \"crates\", not npm"),
            (sealed_by("42", RUN_COMMIT, &|manifest: &mut Value| manifest["schema"] = 2.into()), "has schema 2, not 1"),
            (sealed_by("42", RUN_COMMIT, &|manifest: &mut Value| manifest["units"][0]["version"] = "9.9.9".into()), "packed no @rightkit/release@0.6.45"),
            (sealed_by("42", RUN_COMMIT, &|manifest: &mut Value| manifest["units"][0]["file"] = "../elsewhere.tgz".into()), "names no archive file"),
            (sealed_by("42", RUN_COMMIT, &|manifest: &mut Value| manifest["units"][0]["sha256"] = "0".repeat(64).into()), "is not the archive its manifest seals"),
        ];
        for (registry, why) in cases {
            let (host, result) = stage_from_run(&registry);
            let error = result.expect_err("refused");
            assert!(error.contains(why), "{why}: {error}");
            assert!(!registry.calls.borrow().iter().any(|call| call.starts_with("add ")), "{why}: nothing installed");
            assert!(!host.path("managed").join("trusted-gates").join("candidates").exists(), "{why}: nothing staged");
        }
        // The archive's own bytes changed after sealing.
        let mut registry = FakeRegistry::new();
        registry.packed[1].1 = b"other bytes".to_vec();
        assert!(stage_from_run(&registry).1.expect_err("changed bytes").contains("is not the archive its manifest seals"));
    }

    #[test]
    fn promote_checks_its_arguments_and_takes_the_host_from_the_build() {
        let args = |list: &[&str]| list.iter().map(|arg| (*arg).to_owned()).collect::<Vec<String>>();
        let receipt = if cfg!(windows) { "C:\\r.json" } else { "/r.json" };
        let sealed = "a".repeat(64);
        let options = parse_promote_args(&args(&["--sealed", sealed.as_str(), "--receipt", receipt, "--managed-root", "/m"])).expect("parsed");
        assert_eq!(options, PromoteOptions { sealed: sealed.clone(), receipt: PathBuf::from(receipt), managed_root: PathBuf::from("/m") });
        assert_eq!(parse_promote_args(&args(&["--sealed", "abc", "--receipt", receipt])).expect_err("sealed"), NEEDS_SEALED);
        assert_eq!(parse_promote_args(&args(&["--sealed", sealed.as_str(), "--receipt", "r.json"])).expect_err("receipt"), NEEDS_RECEIPT);
        assert!(["mac", "dell", "linux"].contains(&this_host()));
        let exit = run_with(&args(&["promote"]), &FakeRegistry::new());
        assert_eq!((exit.code, exit.stderr), (1, format!("trusted-gate: {NEEDS_SEALED}\n")));
    }

    #[test]
    fn a_failure_prints_the_script_prefix_on_stderr_and_exits_1() {
        let exit = run_with(&["--version".to_owned(), "nope".to_owned()], &FakeRegistry::new());
        assert_eq!((exit.code, exit.stdout.as_str()), (1, ""));
        assert_eq!(exit.stderr, "trusted-gate: --version <x.y.z> of a published @rightkit/release is required\n");
    }

    // ---- the twelve-line result (rightkit#1514 step 9; RightKit docs/GATE-CONTRACT.md GC-A27) ----

    const JUDGE_TEXT: [(&str, &[u8]); 3] = [("acceptance-lines.mjs", b"// the judge\n"), ("acceptance-lines.test.mjs", b"// its test\n"), ("acceptance-launch.mjs", b"// the launcher\n")];

    fn twelve_ids() -> Vec<String> {
        (1..=12).map(|n| format!("NN{n:02}")).collect()
    }

    /// The `contract-nn.json` of a gate that ships the twelve-line judge and not the old contract test: no budgets, no launches that must be signed.
    fn twelve_list() -> String {
        serde_json::json!({"schema": NN_LIST_SCHEMA, "ids": twelve_ids(), "contractSha256": "c".repeat(64), "runnerFiles": ["acceptance-lines.mjs", "acceptance-lines.test.mjs", "acceptance-launch.mjs"]}).to_string()
    }

    fn twelve_registry() -> FakeRegistry {
        let mut registry = FakeRegistry::new();
        registry.nn_list = Some(twelve_list());
        registry.judge = JUDGE_TEXT.iter().map(|(name, bytes)| (*name, bytes.to_vec())).collect();
        registry
    }

    fn judge_hashes() -> Value {
        Value::Object(JUDGE_TEXT.iter().map(|(name, bytes)| ((*name).to_owned(), Value::String(sha256_hex(bytes)))).collect())
    }

    /// A passing twelve-line result for the gate `sealed` on `host`, as RightKit's `acceptance-result.mjs` writes it, listing the jobs `jobs`.
    fn twelve_result(sealed: &str, host: &str, jobs: &[(&str, String)]) -> Value {
        let lines: Vec<Value> = twelve_ids().iter().map(|id| serde_json::json!({"id": id, "text": "a sentence", "verdict": "pass"})).collect();
        let jobs: Vec<Value> = jobs.iter().map(|(id, sha)| serde_json::json!({"requestId": id, "claimSha256": sha})).collect();
        serde_json::json!({"schema": RESULT_SCHEMA, "runId": "1".repeat(64), "commit": "c".repeat(40), "tree": "9".repeat(40), "host": host, "kind": "compile",
            "gate": {"path": "p", "sealedSha256": sealed}, "contractSha256": "c".repeat(64), "judgeFiles": judge_hashes(), "lines": lines, "pass": true,
            "jobs": jobs, "jobClaims": CLAIMS_FOLDER, "gateSeal": "gate-seal"})
    }

    fn signing_key(seed: u8) -> p256::ecdsa::SigningKey {
        p256::ecdsa::SigningKey::from_bytes((&[seed; 32]).into()).expect("a P-256 scalar")
    }

    fn pins_of(key: &p256::ecdsa::SigningKey) -> TrustPins {
        let public = key.verifying_key().to_sec1_point(false);
        TrustPins { public_key: hex::encode(public.as_bytes()), key_id: sha256_hex(public.as_bytes()), host: "contract-host".to_owned(), broker_digest: "a".repeat(64) }
    }

    /// One broker job's `{ id, publication }` claim as a host hands it over: signed by `key`, naming this commit and tree.
    fn claim_of(key: &p256::ecdsa::SigningKey, id: &str, commit: &str, tree: &str) -> Vec<u8> {
        claim_with(key, id, commit, tree, &"n".repeat(64), "SUCCEEDED", 0)
    }

    fn claim_with(key: &p256::ecdsa::SigningKey, id: &str, commit: &str, tree: &str, nonce: &str, status: &str, exit_code: i64) -> Vec<u8> {
        use p256::ecdsa::signature::Signer;
        use rustright_protocol::attestation::{publication_payload, publication_signed_bytes, PUBLICATION_SCHEMA};
        let pins = pins_of(key);
        let payload = serde_json::json!({"keyId": pins.key_id, "host": pins.host, "broker": {"brokerDigest": pins.broker_digest, "version": "t"}, "jobId": id, "nonce": nonce,
            "gate": {"commit": commit, "tree": tree}, "result": {"status": status, "exitCode": exit_code}, "br19Evidence": {"stage": {"name": "clippy"}}});
        let claim = publication_payload(&payload);
        let signature: p256::ecdsa::Signature = key.sign(&publication_signed_bytes(&claim));
        serde_json::to_vec(&serde_json::json!({"id": id, "publication": {"schema": PUBLICATION_SCHEMA, "payload": claim, "signature": {"alg": "ES256", "keyId": pins.key_id, "value": hex::encode(signature.to_bytes())}}})).expect("claim")
    }

    #[test]
    fn a_twelve_line_result_is_allowed_only_when_every_line_passed_for_this_gate_and_this_judge() {
        let host = Host::new();
        let (sealed, folder) = installed_candidate(&host, &twelve_registry());
        let inputs = contract_inputs(&folder).expect("the twelve-line candidate's list");
        assert_eq!((inputs.judge_files.len(), inputs.signed_launches.len(), inputs.budgets_sha256.as_str()), (3, 0, ""), "no budgets and no signed launches are asked of the twelve-line judge");
        let good = twelve_result(&sealed, "mac", &[("job-1", "0".repeat(64))]);
        assert_eq!(result_problems(&good, &sealed, "mac", &inputs), Vec::<String>::new());
        let refused = |result: Value, what: &str| {
            let problems = result_problems(&result, &sealed, "mac", &inputs);
            assert!(problems.iter().any(|problem| problem.contains(what)), "{what}: {problems:?}");
        };
        let edited = |edit: &dyn Fn(&mut Value)| {
            let mut result = good.clone();
            edit(&mut result);
            result
        };
        refused(edited(&|r| r["schema"] = Value::from("rightkit.something-else/1")), "is not a rightkit.acceptance-result/1");
        refused(edited(&|r| r["pass"] = Value::Bool(false)), "its pass is false, not true");
        refused(edited(&|r| r["host"] = Value::from("dell")), "it is from dell, this host is mac");
        refused(edited(&|r| r["gate"]["sealedSha256"] = Value::from("0".repeat(64))), "it is for another gate");
        refused(edited(&|r| drop(r["lines"].as_array_mut().expect("lines").pop())), "its lines are");
        refused(edited(&|r| r["lines"][2]["verdict"] = Value::from("not measured")), "lines not passed: NN03");
        refused(edited(&|r| r["lines"][11]["verdict"] = Value::from("fail")), "lines not passed: NN12");
        refused(edited(&|r| r["lines"][0]["id"] = Value::from("NN99")), "its lines are");
        refused(edited(&|r| r["judgeFiles"]["acceptance-lines.mjs"] = Value::from("0".repeat(64))), "judged by another acceptance-lines.mjs");
        refused(edited(&|r| r["judgeFiles"]["acceptance-launch.mjs"] = Value::Null), "judged by another acceptance-launch.mjs");
        refused(edited(&|r| r["contractSha256"] = Value::from("0".repeat(64))), "another contract text");
        // a gate that does not ship the twelve-line judge cannot be promoted on a twelve-line result
        let old_host = Host::new();
        let (old_sealed, old_folder) = installed_candidate(&old_host, &FakeRegistry::new());
        let old_inputs = contract_inputs(&old_folder).expect("the old candidate's list");
        assert!(old_inputs.judge_files.is_empty() && !old_inputs.signed_launches.is_empty(), "the old candidate is read as before");
        let problems = result_problems(&twelve_result(&old_sealed, "mac", &[]), &old_sealed, "mac", &old_inputs);
        assert!(problems.iter().any(|problem| problem.contains("does not ship the twelve-line judge")), "{problems:?}");
    }

    #[test]
    fn the_claims_of_a_twelve_line_result_must_be_this_hosts_pinned_brokers_for_this_commit_and_tree() {
        let key = signing_key(7);
        let pins = pins_of(&key);
        let (commit, tree) = ("c".repeat(40), "9".repeat(40));
        let one = claim_of(&key, "job-1", &commit, &tree);
        let two = claim_of(&key, "job-2", &commit, &tree);
        let bundle: std::collections::BTreeMap<String, Vec<u8>> = [("job-1".to_owned(), one.clone()), ("job-2".to_owned(), two.clone())].into();
        let read = |id: &str| bundle.get(id).cloned().ok_or_else(|| "absent".to_owned());
        let listed = |claims: &[(&str, &Vec<u8>)]| twelve_result("s", "mac", &claims.iter().map(|(id, bytes)| (*id, sha256_hex(bytes))).collect::<Vec<_>>());
        let jobs = verify_result_claims(&listed(&[("job-1", &one), ("job-2", &two)]), &pins, &read).expect("two real claims");
        assert_eq!((jobs.jobs, jobs.launches.len()), (2, 0));
        let refused = |result: Value, pins: &TrustPins, what: &str| {
            let problems = verify_result_claims(&result, pins, &read).expect_err("refused");
            assert!(problems.iter().any(|problem| problem.contains(what)), "{what}: {problems:?}");
        };
        refused(twelve_result("s", "mac", &[]), &pins, "lists no broker job");
        refused(listed(&[("job-1", &one), ("job-3", &two)]), &pins, "job job-3: its claim is not in the bundle");
        refused(twelve_result("s", "mac", &[("job-1", "0".repeat(64))]), &pins, "not the one listed");
        refused(twelve_result("s", "mac", &[("../escape", "0".repeat(64))]), &pins, "cannot name a file");
        // signed by another key, another host, another broker build
        refused(listed(&[("job-1", &one)]), &pins_of(&signing_key(8)), "job job-1:");
        refused(listed(&[("job-1", &one)]), &TrustPins { host: "elsewhere".to_owned(), ..pins_of(&key) }, "signed for another host");
        refused(listed(&[("job-1", &one)]), &TrustPins { broker_digest: "b".repeat(64), ..pins_of(&key) }, "signed by another broker runtime");
        // the commit and tree the broker signed are the result's
        let other_commit = claim_of(&key, "job-1", &"d".repeat(40), &tree);
        let other_tree = claim_of(&key, "job-2", &commit, &"8".repeat(40));
        let tampered: std::collections::BTreeMap<String, Vec<u8>> = [("job-1".to_owned(), other_commit.clone()), ("job-2".to_owned(), other_tree.clone())].into();
        let read_tampered = |id: &str| tampered.get(id).cloned().ok_or_else(|| "absent".to_owned());
        let problems = verify_result_claims(&listed(&[("job-1", &other_commit), ("job-2", &other_tree)]), &pins, &read_tampered).expect_err("refused");
        assert!(
            problems.iter().any(|problem| problem.contains("job job-1: the broker signed commit")) && problems.iter().any(|problem| problem.contains("job job-2: the broker signed tree")),
            "{problems:?}"
        );
        // more than { id, publication } in the bundle
        let mut doc: Value = serde_json::from_slice(&one).expect("claim");
        doc["extra"] = Value::from("more than the claim");
        let extra = serde_json::to_vec(&doc).expect("doc");
        let read_extra = |_: &str| Ok(extra.clone());
        let problems = verify_result_claims(&listed(&[("job-1", &extra)]), &pins, &read_extra).expect_err("refused");
        assert!(problems.iter().any(|problem| problem.contains("more than the claim")), "{problems:?}");
    }

    #[test]
    fn promote_refuses_a_twelve_line_result_and_moves_nothing() {
        let promote = |host: &Host, sealed: &str, result: &Value, claims: Result<JobsVerified, Vec<String>>| {
            fs::write(host.path("contract-test-receipt.json"), format!("{result}\n")).expect("result");
            let jobs = move |_: &Value, _: &str, _: &ContractInputs, _: &TrustPins, bundle: &Path| {
                assert!(bundle.ends_with(CLAIMS_FOLDER), "a twelve-line result's claims are in {CLAIMS_FOLDER}: {}", bundle.display());
                claims.clone()
            };
            promote_gate_on(&promote_options(host, sealed), "mac", &FakeRegistry::new(), &running_broker, &jobs)
        };
        let verified = || Ok(JobsVerified { jobs: 1, launches: Vec::new() });
        // admitted: every line passed, this gate, this judge, the claims verify, and the registry serves the same bytes
        let host = Host::new();
        let (sealed, _) = installed_candidate(&host, &twelve_registry());
        let trusted = host.path("managed").join("trusted-gates").join(&sealed);
        let candidate = host.path("managed").join("trusted-gates").join(CANDIDATES).join(&sealed);
        let refused_result = twelve_result(&sealed, "mac", &[("job-1", "0".repeat(64))]);
        let mut not_measured = refused_result.clone();
        not_measured["lines"][3]["verdict"] = Value::from("not measured");
        // Step 1B: a twelve-line result no longer promotes, measured or not: nothing moves.
        let error = promote(&host, &sealed, &not_measured, verified()).expect_err("twelve-line refused");
        assert!(error.contains("is not this host's real-app acceptance verdict"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");
        // Even a passing twelve-line result with verified claims no longer promotes.
        let error = promote(&host, &sealed, &refused_result, verified()).expect_err("twelve-line refused");
        assert!(error.contains("is not this host's real-app acceptance verdict"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");
    }

    // ---- the real-app acceptance verdict (rightkit.app-acceptance-verdict/1) ----

    const APP_JUDGE_TEXT: [(&str, &[u8]); 8] = [
        ("acceptance-callers.mjs", b"// callers\n"),
        ("acceptance-cases.mjs", b"// cases\n"),
        ("acceptance-launch.mjs", b"// the launcher\n"),
        ("acceptance-lines.mjs", b"// the judge\n"),
        ("app-acceptance-lines.mjs", b"// app lines\n"),
        ("app-acceptance-run.mjs", b"// app run\n"),
        ("app-acceptance.json", br#"{"apps":[{"name":"app-a"},{"name":"app-b"},{"name":"app-c"}],"hostPromotion":{"app":"app-c"}}"#),
        ("background-process.mjs", b"// bg\n"),
    ];

    fn app_registry() -> FakeRegistry {
        let mut registry = FakeRegistry::new();
        registry.nn_list = Some(twelve_list());
        let mut judge: Vec<(&'static str, Vec<u8>)> = APP_JUDGE_TEXT.iter().map(|(name, bytes)| (*name, bytes.to_vec())).collect();
        judge.push(("acceptance-lines.test.mjs", b"// its test\n".to_vec()));
        registry.judge = judge;
        registry
    }

    fn app_judge_hashes() -> Value {
        Value::Object(APP_JUDGE_TEXT.iter().map(|(name, bytes)| ((*name).to_owned(), Value::String(sha256_hex(bytes)))).collect())
    }

    /// The apps the fixture's `app-acceptance.json` names.
    fn required_apps() -> Vec<String> {
        ["app-a", "app-b", "app-c"].iter().map(|name| (*name).to_owned()).collect()
    }

    fn app_verdict(sealed: &str, host: &str, jobs: &[(&str, String)]) -> Value {
        let lines = Value::Object(APP_LINE_IDS.iter().map(|id| ((*id).to_owned(), serde_json::json!({"status": "pass", "detail": "ok"}))).collect());
        let jobs: Vec<Value> = jobs.iter().map(|(id, sha)| serde_json::json!({"requestId": id, "claimSha256": sha})).collect();
        serde_json::json!({
            "schema": APP_RESULT_SCHEMA,
            "host": host,
            "pass": true,
            "baselineUnmeasured": false,
            "judgeFilesAreRunners": true,
            "gate": {"path": "p", "sealedSha256": sealed},
            "judgeFiles": app_judge_hashes(),
            "lines": lines,
            "apps": [
                {"name": "app-a", "base": "1".repeat(40), "baseTree": "2".repeat(40), "next": "3".repeat(40), "nextTree": "4".repeat(40)},
                {"name": "app-b", "base": "1".repeat(40), "baseTree": "2".repeat(40), "next": "3".repeat(40), "nextTree": "4".repeat(40)},
                {"name": "app-c", "base": "1".repeat(40), "baseTree": "2".repeat(40), "next": "3".repeat(40), "nextTree": "4".repeat(40)}
            ],
            "jobs": jobs,
            "jobClaims": CLAIMS_FOLDER,
        })
    }

    #[test]
    fn an_app_acceptance_verdict_is_allowed_only_when_every_line_and_judge_file_matches() {
        let host = Host::new();
        let (sealed, folder) = installed_candidate(&host, &app_registry());
        let inputs = contract_inputs(&folder).expect("the app acceptance candidate's list");
        assert_eq!(inputs.app_judge_files.len(), APP_JUDGE_FILES.len());
        let good = app_verdict(&sealed, "mac", &[("job-1", "0".repeat(64))]);
        assert_eq!(app_result_problems(&good, &sealed, "mac", &inputs), Vec::<String>::new());

        let edited = |edit: &dyn Fn(&mut Value)| {
            let mut result = good.clone();
            edit(&mut result);
            result
        };
        let refused = |result: Value, what: &str| {
            let problems = app_result_problems(&result, &sealed, "mac", &inputs);
            assert!(problems.iter().any(|problem| problem.contains(what)), "{what}: {problems:?}");
        };
        // AA14 "not measured" admits nothing, whatever baselineUnmeasured says.
        refused(
            edited(&|r| {
                r["baselineUnmeasured"] = Value::Bool(true);
                r["lines"]["AA14"]["status"] = Value::from("not measured");
            }),
            "AA14 is not measured, not \"pass\"",
        );
        refused(edited(&|r| r["judgeFilesAreRunners"] = Value::Bool(false)), "its judgeFilesAreRunners is false, not true");
        refused(
            edited(&|r| {
                r.as_object_mut().expect("verdict").remove("judgeFilesAreRunners");
            }),
            "its judgeFilesAreRunners is null, not true",
        );
        refused(edited(&|r| r["apps"].as_array_mut().expect("apps").truncate(2)), "its apps are [\"app-a\", \"app-b\"], the candidate's app-acceptance.json names [\"app-a\", \"app-b\", \"app-c\"]");
        refused(edited(&|r| r["apps"][2]["name"] = Value::from("other")), "its apps are");
        refused(edited(&|r| r["apps"][1]["nextTree"] = Value::from("")), "app \"app-b\": nextTree is missing");
        refused(edited(&|r| r["schema"] = Value::from("rightkit.other/1")), "is not a rightkit.app-acceptance-verdict/1");
        refused(edited(&|r| r["pass"] = Value::Bool(false)), "its pass is false, not true");
        refused(edited(&|r| r["host"] = Value::from("dell")), "it is from dell, this host is mac");
        refused(edited(&|r| r["gate"]["sealedSha256"] = Value::from("0".repeat(64))), "it is for another gate");
        refused(edited(&|r| r["lines"]["AA14"]["status"] = Value::from("not measured")), "AA14 is not measured, not \"pass\"");
        refused(
            edited(&|r| {
                r["baselineUnmeasured"] = Value::Bool(true);
                r["lines"]["AA11"]["status"] = Value::from("not measured");
            }),
            "AA11 is not measured, not \"pass\"",
        );
        refused(edited(&|r| r["lines"]["AA05"]["status"] = Value::from("fail")), "AA05 is fail, not \"pass\"");
        refused(
            edited(&|r| {
                r["lines"].as_object_mut().expect("lines").remove("AA15");
            }),
            "AA15 is missing, not \"pass\"",
        );
        refused(
            edited(&|r| {
                r["lines"].as_object_mut().expect("lines").remove("AA21");
            }),
            "AA21 is missing, not \"pass\"",
        );
        refused(edited(&|r| r["judgeFiles"]["acceptance-callers.mjs"] = Value::Null), "acceptance-callers.mjs");
        let expected_sha = sha256_hex(b"// app run\n");
        let tampered_judge = edited(&|r| r["judgeFiles"]["app-acceptance-run.mjs"] = Value::from("0".repeat(64)));
        let problems = app_result_problems(&tampered_judge, &sealed, "mac", &inputs);
        assert!(problems.iter().any(|problem| problem.contains("app-acceptance-run.mjs") && problem.contains(&expected_sha)), "{problems:?}");
        refused(edited(&|r| r["judgeFiles"]["background-process.mjs"] = Value::Null), "background-process.mjs");
        refused(edited(&|r| r["judgedAgain"] = Value::Bool(true)), "judgedAgain is true");

        // GC-A34 Tier 1: the host promotion app alone, its eight lines; the other lines and apps are not asked.
        assert_eq!(inputs.host_promotion_app, Ok("app-c".to_owned()));
        let tier_one = edited(&|r| {
            r["tier"] = Value::from(1);
            r["apps"].as_array_mut().expect("apps").retain(|app| app["name"] == "app-c");
            for id in APP_LINE_IDS.iter().filter(|id| !HOST_PROMOTION_LINE_IDS.contains(*id)) {
                r["lines"][*id]["status"] = Value::from(if *id == "AA03" { "fail" } else { "not measured" });
            }
        });
        assert_eq!(app_result_problems(&tier_one, &sealed, "mac", &inputs), Vec::<String>::new());
        assert_eq!(verdict_required_apps(&tier_one, &inputs), Ok(vec!["app-c".to_owned()]));
        let tier_one_refused = |edit: &dyn Fn(&mut Value), what: &str| {
            let mut result = tier_one.clone();
            edit(&mut result);
            let problems = app_result_problems(&result, &sealed, "mac", &inputs);
            assert!(problems.iter().any(|problem| problem.contains(what)), "{what}: {problems:?}");
        };
        tier_one_refused(&|r| r["lines"]["AA11"]["status"] = Value::from("not measured"), "AA11 is not measured, not \"pass\"");
        tier_one_refused(&|r| r["lines"]["AA06"]["status"] = Value::from("fail"), "AA06 is fail, not \"pass\"");
        tier_one_refused(&|r| r["apps"][0]["name"] = Value::from("app-a"), "its apps are [\"app-a\"], the candidate's app-acceptance.json names [\"app-c\"]");
        tier_one_refused(&|r| r["judgedAgain"] = Value::Bool(true), "judgedAgain is true");
        // Any tier other than exactly 1 is Tier 2, so it asks for every line and every app.
        for tier in [Value::Null, Value::from(2), Value::from("1"), Value::Bool(true), Value::from(1.5)] {
            tier_one_refused(&|r| r["tier"] = tier.clone(), "AA03 is fail, not \"pass\"");
            tier_one_refused(&|r| r["tier"] = tier.clone(), "the candidate's app-acceptance.json names [\"app-a\", \"app-b\", \"app-c\"]");
        }
        assert_eq!(
            host_promotion_app_name(br#"{"apps":[{"name":"a"},{"name":"b"},{"name":"c"}]}"#, &Ok(vec!["a".into(), "b".into(), "c".into()])).map_err(|why| why.contains("names no hostPromotion.app")),
            Err(true)
        );
        assert_eq!(host_promotion_app_name(br#"{"hostPromotion":{"app":"z"}}"#, &Ok(vec!["a".into(), "b".into(), "c".into()])).map_err(|why| why.contains("is not one of its apps")), Err(true));

        // A candidate that does not ship APP_JUDGE_FILES cannot be promoted on an app verdict.
        let old_host = Host::new();
        let (old_sealed, old_folder) = installed_candidate(&old_host, &FakeRegistry::new());
        let old_inputs = contract_inputs(&old_folder).expect("the old candidate's list");
        assert!(old_inputs.app_judge_files.is_empty());
        let old_problems = app_result_problems(&app_verdict(&old_sealed, "mac", &[]), &old_sealed, "mac", &old_inputs);
        assert!(old_problems.iter().any(|problem| problem.contains("does not ship the real-app acceptance judge")), "{old_problems:?}");
    }

    #[test]
    fn the_claims_of_an_app_acceptance_verdict_must_match_pinned_broker_and_app_commits_and_trees() {
        let key = signing_key(9);
        let pins = pins_of(&key);
        let base_claim = claim_of(&key, "job-base", &"1".repeat(40), &"2".repeat(40));
        let next_claim = claim_of(&key, "job-next", &"3".repeat(40), &"4".repeat(40));
        let bundle: std::collections::BTreeMap<String, Vec<u8>> = [("job-base".to_owned(), base_claim.clone()), ("job-next".to_owned(), next_claim.clone())].into();
        let read = |id: &str| bundle.get(id).cloned().ok_or_else(|| "absent".to_owned());
        let listed = |claims: &[(&str, &Vec<u8>)]| app_verdict("s", "mac", &claims.iter().map(|(id, bytes)| (*id, sha256_hex(bytes))).collect::<Vec<_>>());
        let jobs = verify_app_result_claims(&listed(&[("job-base", &base_claim), ("job-next", &next_claim)]), &required_apps(), &pins, &read).expect("two real app claims");
        assert_eq!((jobs.jobs, jobs.launches.len()), (2, 0));

        let refused = |result: Value, pins: &TrustPins, what: &str| {
            let problems = verify_app_result_claims(&result, &required_apps(), pins, &read).expect_err("refused");
            assert!(problems.iter().any(|problem| problem.contains(what)), "{what}: {problems:?}");
        };
        let mut no_apps = listed(&[("job-base", &base_claim)]);
        no_apps["apps"] = serde_json::json!([]);
        refused(no_apps, &pins, "it names no app commits and trees (apps)");
        let mut empty_app = listed(&[("job-base", &base_claim)]);
        empty_app["apps"] = serde_json::json!([{"name": "app-a", "base": "", "baseTree": "2".repeat(40)}]);
        refused(empty_app, &pins, "it names no app commits and trees (apps)");
        refused(app_verdict("s", "mac", &[]), &pins, "lists no broker job");
        refused(listed(&[("job-base", &base_claim), ("job-missing", &next_claim)]), &pins, "job job-missing: its claim is not in the bundle");
        refused(app_verdict("s", "mac", &[("job-base", "0".repeat(64))]), &pins, "not the one listed");
        refused(listed(&[("job-base", &base_claim)]), &pins_of(&signing_key(8)), "job job-base:");
        refused(listed(&[("job-base", &base_claim)]), &TrustPins { host: "elsewhere".to_owned(), ..pins_of(&key) }, "signed for another host");
        refused(listed(&[("job-base", &base_claim)]), &TrustPins { broker_digest: "b".repeat(64), ..pins_of(&key) }, "signed by another broker runtime");

        // A claim whose (commit, tree) pair is not in result["apps"] (wrong commit, wrong tree, or base commit paired with nextTree).
        let wrong_commit = claim_of(&key, "job-1", &"5".repeat(40), &"2".repeat(40));
        let wrong_tree = claim_of(&key, "job-2", &"1".repeat(40), &"5".repeat(40));
        let mixed_pair = claim_of(&key, "job-3", &"1".repeat(40), &"4".repeat(40));
        let bad_bundle: std::collections::BTreeMap<String, Vec<u8>> =
            [("job-1".to_owned(), wrong_commit.clone()), ("job-2".to_owned(), wrong_tree.clone()), ("job-3".to_owned(), mixed_pair.clone())].into();
        let read_bad = |id: &str| bad_bundle.get(id).cloned().ok_or_else(|| "absent".to_owned());
        let problems = verify_app_result_claims(&listed(&[("job-1", &wrong_commit), ("job-2", &wrong_tree), ("job-3", &mixed_pair)]), &required_apps(), &pins, &read_bad).expect_err("refused");
        assert_eq!(problems.len(), 3, "{problems:?}");
        assert!(problems.iter().all(|problem| problem.contains("not in the verdict's apps")), "{problems:?}");
    }

    #[test]
    fn verify_receipt_refuses_legacy_schemas_like_promote() {
        let host = Host::new();
        let (sealed, _) = installed_candidate(&host, &app_registry());
        for legacy in [receipt(&sealed, "mac"), twelve_result(&sealed, "mac", &[("job-1", "0".repeat(64))])] {
            fs::write(host.path("contract-test-receipt.json"), format!("{legacy}\n")).expect("receipt");
            let (report, would_promote) = verify_receipt_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &running_broker, &bundle_jobs);
            assert!(!would_promote, "{report}");
            assert!(report.contains("is not this host's real-app acceptance verdict"), "{report}");
        }
    }

    #[test]
    fn app_claims_require_nonce_terminal_status_and_every_configured_app() {
        let key = signing_key(9);
        let pins = pins_of(&key);
        let (commit, tree) = ("1".repeat(40), "2".repeat(40));
        let good = claim_of(&key, "job-1", &commit, &tree);
        let no_nonce = claim_with(&key, "job-1", &commit, &tree, "", "SUCCEEDED", 0);
        let blank_nonce = claim_with(&key, "job-1", &commit, &tree, "   ", "SUCCEEDED", 0);
        let failed = claim_with(&key, "job-1", &commit, &tree, "n", "FAILED", 101);
        let nonzero_ok = claim_with(&key, "job-1", &commit, &tree, "n", "SUCCEEDED", 1);
        let cancelled = claim_with(&key, "job-1", &commit, &tree, "n", "CANCELLED", 125);
        let bundle_of = |bytes: Vec<u8>| {
            let map: std::collections::BTreeMap<String, Vec<u8>> = [("job-1".to_owned(), bytes)].into();
            move |id: &str| map.get(id).cloned().ok_or_else(|| "absent".to_owned())
        };
        let verdict_of = |bytes: &Vec<u8>, flagged: bool| {
            let mut verdict = app_verdict("s", "mac", &[("job-1", sha256_hex(bytes))]);
            if flagged {
                verdict["jobs"][0]["killRecover"] = Value::Bool(true);
            }
            verdict
        };
        // Every configured app has a verified claim naming one of its pairs.
        assert!(verify_app_result_claims(&verdict_of(&good, false), &required_apps(), &pins, &bundle_of(good.clone())).is_ok());

        let refused = |verdict: Value, bytes: Vec<u8>, what: &str| {
            let problems = verify_app_result_claims(&verdict, &required_apps(), &pins, &bundle_of(bytes)).expect_err("refused");
            assert!(problems.iter().any(|problem| problem.contains(what)), "{what}: {problems:?}");
        };
        refused(verdict_of(&no_nonce, false), no_nonce, "signed no nonce");
        refused(verdict_of(&blank_nonce, false), blank_nonce, "signed no nonce");
        refused(verdict_of(&failed, false), failed, "terminal status");
        refused(verdict_of(&nonzero_ok, false), nonzero_ok, "terminal status");
        refused(verdict_of(&cancelled, false), cancelled.clone(), "terminal status");
        // A CANCELLED claim is admitted only as the verdict's flagged killRecover probe.
        assert!(verify_app_result_claims(&verdict_of(&cancelled, true), &required_apps(), &pins, &bundle_of(cancelled.clone())).is_ok());
        let mut probe_flagged = verdict_of(&cancelled, false);
        probe_flagged["jobs"][0]["probe"] = Value::from("killRecover");
        assert!(verify_app_result_claims(&probe_flagged, &required_apps(), &pins, &bundle_of(cancelled)).is_ok());

        // A configured app with no verified claim naming one of its pairs is refused: a verdict that lists only two of the three apps, or whose third app
        // has pairs no claim shows, is not covered.
        let pair = |name: &str, commit: &str, tree: &str| serde_json::json!({"name": name, "base": commit, "baseTree": tree, "next": commit, "nextTree": tree});
        let mut two_apps = verdict_of(&good, false);
        two_apps["apps"] = serde_json::json!([pair("app-a", &commit, &tree), pair("app-b", &commit, &tree)]);
        refused(two_apps, good.clone(), "app app-c: no verified broker claim");
        let mut unshown = verdict_of(&good, false);
        unshown["apps"] = serde_json::json!([pair("app-a", &commit, &tree), pair("app-b", &commit, &tree), pair("app-c", &"5".repeat(40), &"6".repeat(40))]);
        refused(unshown, good.clone(), "app app-c: no verified broker claim");
    }

    /// One intact trusted gate on disk for demote tests: returns its sealed digest.
    fn fake_trusted_gate(host: &Host, version: &str) -> String {
        let trusted_root = host.path("managed").join("trusted-gates");
        let staging = trusted_root.join(format!("staging-{version}"));
        fs::create_dir_all(&staging).expect("staging");
        let source = serde_json::json!({"schema": SOURCE_SCHEMA, "version": version, "sha256": "a".repeat(64), "integrity": "sha512-x"});
        fs::write(staging.join(SOURCE_RECORD), format!("{source}\n")).expect("source record");
        let mut lines = Vec::new();
        manifest_lines(&staging, &staging, &mut lines).expect("manifest lines");
        let manifest = format!("{}\n", lines.join("\n"));
        let sealed = sha256_hex(manifest.as_bytes());
        let folder = trusted_root.join(&sealed);
        fs::rename(&staging, &folder).expect("seal folder");
        fs::write(with_suffix(&folder, ".manifest.txt"), &manifest).expect("manifest");
        sealed
    }

    fn write_node_pin(host: &Host) -> String {
        let node_path = host.path("pinned-node");
        fs::write(&node_path, b"").expect("pinned-node file");
        let node = node_path.to_string_lossy().into_owned();
        fs::create_dir_all(host.path("managed")).expect("managed");
        fs::write(host.path("managed").join("config.json"), serde_json::json!({"tools": [{"id": "node", "path": &node}]}).to_string()).expect("config");
        node
    }

    #[test]
    fn demote_points_the_launcher_at_the_next_intact_gate_then_removes_the_pointer() {
        let host = Host::new();
        let node = write_node_pin(&host);
        let older = fake_trusted_gate(&host, "0.6.90");
        let newer = fake_trusted_gate(&host, "0.6.94");
        let kept_verdict = host.path("managed").join("trusted-gates").join(format!("{newer}.app-acceptance-verdict.json"));
        write_new_read_only(&kept_verdict, b"{}\n").expect("kept verdict");
        // Demote the newer gate: the read-only verdict is removed and the pointer names the older intact gate.
        demote_gate(&newer, &host.path("managed")).expect("demote newer");
        assert!(!kept_verdict.exists(), "kept read-only verdict is removed on demote");
        let pointer: Value = serde_json::from_str(&fs::read_to_string(gate_pointer_path(&host.path("managed"))).expect("pointer")).expect("pointer json");
        assert_eq!(
            (pointer["action"].as_str(), pointer["install"].as_str(), pointer["version"].as_str(), pointer["node"].as_str()),
            (Some("demote"), Some(older.as_str()), Some("0.6.90"), Some(node.as_str()))
        );
        assert!(pointer["at"].as_str().is_some_and(|at| at.ends_with('Z') && at.len() == 20), "{pointer}");
        // Demote the last gate: the pointer file is removed.
        demote_gate(&older, &host.path("managed")).expect("demote older");
        assert!(!gate_pointer_path(&host.path("managed")).exists(), "no gate remains, so no pointer");
    }

    #[test]
    fn promote_and_verify_receipt_admit_a_valid_app_acceptance_verdict_and_refuse_invalid_ones() {
        let key = signing_key(9);
        let test_broker = || Ok(pins_of(&signing_key(9)));
        let base_claim = claim_of(&key, "job-base", &"1".repeat(40), &"2".repeat(40));
        let next_claim = claim_of(&key, "job-next", &"3".repeat(40), &"4".repeat(40));
        let host = Host::new();
        let (sealed, _) = installed_candidate(&host, &app_registry());
        let trusted = host.path("managed").join("trusted-gates").join(&sealed);
        let candidate = host.path("managed").join("trusted-gates").join(CANDIDATES).join(&sealed);
        let claims_dir = host.path(CLAIMS_FOLDER);
        fs::create_dir_all(&claims_dir).expect("claims dir");
        fs::write(claims_dir.join("job-base.json"), &base_claim).expect("base claim");
        fs::write(claims_dir.join("job-next.json"), &next_claim).expect("next claim");

        let jobs = [("job-base", sha256_hex(&base_claim)), ("job-next", sha256_hex(&next_claim))];
        let valid = app_verdict(&sealed, "mac", &jobs);

        // Refused 1: AA14 "not measured" without baselineUnmeasured: true moves nothing.
        let mut bad_baseline = valid.clone();
        bad_baseline["lines"]["AA14"]["status"] = Value::from("not measured");
        fs::write(host.path("contract-test-receipt.json"), format!("{bad_baseline}\n")).expect("verdict");
        let error = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect_err("refused");
        assert!(error.contains("AA14 is not measured"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");

        // Refused 2: claim (commit, tree) not in result["apps"] moves nothing.
        let mut wrong_apps = valid.clone();
        wrong_apps["apps"] = serde_json::json!([
            {"name": "app-a", "base": "7".repeat(40), "baseTree": "8".repeat(40), "next": "7".repeat(40), "nextTree": "8".repeat(40)},
            {"name": "app-b", "base": "7".repeat(40), "baseTree": "8".repeat(40), "next": "7".repeat(40), "nextTree": "8".repeat(40)},
            {"name": "app-c", "base": "7".repeat(40), "baseTree": "8".repeat(40), "next": "7".repeat(40), "nextTree": "8".repeat(40)}
        ]);
        fs::write(host.path("contract-test-receipt.json"), format!("{wrong_apps}\n")).expect("verdict");
        let error = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect_err("refused");
        assert!(error.contains("is not backed by this host's signed broker jobs") && error.contains("not in the verdict's apps"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");

        // Refused 3: a verdict that lacks one of the candidate's configured apps moves nothing.
        let mut one_missing = valid.clone();
        one_missing["apps"].as_array_mut().expect("apps").pop();
        fs::write(host.path("contract-test-receipt.json"), format!("{one_missing}\n")).expect("verdict");
        let error = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect_err("refused");
        assert!(error.contains("does not allow this gate to be trusted") && error.contains("its apps are"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");

        // Refused 4: a verdict whose judge files are not the runners moves nothing.
        let mut not_runners = valid.clone();
        not_runners["judgeFilesAreRunners"] = Value::Bool(false);
        fs::write(host.path("contract-test-receipt.json"), format!("{not_runners}\n")).expect("verdict");
        let error = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect_err("refused");
        assert!(error.contains("judgeFilesAreRunners"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");

        // Refused 5: a host with no pinned Node promotes nothing, and verify-receipt agrees (no PATH fallback).
        fs::write(host.path("contract-test-receipt.json"), format!("{valid}\n")).expect("verdict");
        let (report, would_promote) = verify_receipt_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs);
        assert!(!would_promote && report.contains("no pinned node"), "{report}");
        let error = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect_err("refused");
        assert!(error.contains("no pinned node"), "{error}");
        assert!(candidate.is_dir() && !trusted.exists(), "a refusal moves nothing");

        // A failed pointer write undoes the move and the kept verdict; the same promote then works.
        let node = write_node_pin(&host);
        let (report, would_promote) = verify_receipt_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs);
        assert!(would_promote, "{report}");
        let trusted_root = host.path("managed").join("trusted-gates");
        let candidate_manifest = with_suffix(&candidate, ".manifest.txt");
        let kept_verdict = trusted_root.join(format!("{sealed}.app-acceptance-verdict.json"));
        fs::create_dir_all(gate_pointer_path(&host.path("managed"))).expect("a folder where the pointer file goes");
        let error = promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect_err("pointer write fails");
        assert!(error.contains("cannot write") && !error.contains("rollback failed"), "{error}");
        assert!(candidate.is_dir() && candidate_manifest.is_file(), "the candidate and its manifest are back");
        assert!(!trusted.exists() && !with_suffix(&trusted, ".manifest.txt").exists() && !kept_verdict.exists(), "nothing of the failed promote remains");
        fs::remove_dir(gate_pointer_path(&host.path("managed"))).expect("remove the folder");

        // A valid verdict: verify-receipt reports wouldPromote = true, and promote moves candidate -> trusted.
        promote_gate_on(&promote_options(&host, &sealed), "mac", &FakeRegistry::new(), &test_broker, &bundle_jobs).expect("valid verdict promotes gate");
        assert!(trusted.is_dir() && !candidate.exists(), "the candidate became the trusted gate");
        assert!(kept_verdict.is_file(), "the verdict is kept beside the folder");
        // NN-15: promote wrote the launcher pointer for this gate.
        let pointer: Value = serde_json::from_str(&fs::read_to_string(gate_pointer_path(&host.path("managed"))).expect("pointer")).expect("pointer json");
        assert_eq!(
            (pointer["action"].as_str(), pointer["install"].as_str(), pointer["version"].as_str(), pointer["node"].as_str()),
            (Some("promote"), Some(sealed.as_str()), Some("0.6.45"), Some(node.as_str()))
        );
        assert!(pointer["at"].as_str().is_some_and(|at| at.ends_with('Z') && at.len() == 20), "{pointer}");
    }

    #[test]
    fn demote_with_no_pinned_node_changes_nothing() {
        let host = Host::new();
        let older = fake_trusted_gate(&host, "0.6.90");
        let newer = fake_trusted_gate(&host, "0.6.94");
        let trusted_root = host.path("managed").join("trusted-gates");
        let kept_verdict = trusted_root.join(format!("{newer}.app-acceptance-verdict.json"));
        write_new_read_only(&kept_verdict, b"{}\n").expect("kept verdict");
        // No managed config.json: the pointer for the older gate cannot be written, so nothing may move or be deleted.
        let error = demote_gate(&newer, &host.path("managed")).expect_err("no pinned node");
        assert!(error.contains("no pinned node"), "{error}");
        assert!(trusted_root.join(&newer).is_dir() && with_suffix(&trusted_root.join(&newer), ".manifest.txt").is_file(), "the gate stays trusted");
        assert!(!trusted_root.join(CANDIDATES).exists(), "nothing was created");
        assert!(kept_verdict.is_file(), "the kept verdict is still there");
        assert!(trusted_root.join(&older).is_dir() && !gate_pointer_path(&host.path("managed")).exists());
    }

    #[test]
    fn a_candidate_must_name_at_least_three_distinct_apps() {
        assert_eq!(required_app_names(br#"{"apps":[{"name":" b "},{"name":"a"},{"name":"c"}]}"#), Ok(vec!["a".to_owned(), "b".to_owned(), "c".to_owned()]));
        for bad in [
            br#"{"apps":[{"name":"a"},{"name":"b"}]}"#.as_slice(),
            br#"{"apps":[{"name":"a"},{"name":"a"},{"name":"b"}]}"#.as_slice(),
            br#"{"apps":[{"name":"a"},{"name":""},{"name":"b"}]}"#.as_slice(),
            br#"{"apps":[]}"#.as_slice(),
            br#"{}"#.as_slice(),
            b"not json".as_slice(),
        ] {
            assert!(required_app_names(bad).is_err(), "{}", String::from_utf8_lossy(bad));
        }
    }
}
