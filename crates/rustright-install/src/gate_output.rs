//! `rustright-install gate-output --repo <checkout> --bins <name,name,...> [--copy-to <empty or missing dir>]`: finds the binaries the RightKit gate compiled for HEAD
//! of a checkout, and refuses unless the gate's own receipt vouches for them. Port of `tools/install/gate-output.mjs`, same arguments, same output, same statuses.
//!
//! The install route compiles nothing (Adrian, 2026-10-31: "the only way to build is through the gate, through the broker on mac and dell ... so always gate, on
//! strict exception outside the broker but still through the gate."). `rightkit-gate --to compile` writes `<git common dir>/rightkit-gate/receipts/<HEAD>.json`
//! (rightkit `packages/release/gate-stages.mjs`: `RECEIPT_SCHEMA`, `receiptKey`, `compileOutputsRecord`). This reads that receipt and succeeds only when, for the
//! commit at HEAD of `--repo`:
//!
//! - the file is `<HEAD>.json` and says schema `rightkit.gate-receipt/1`, commit == HEAD, app `.`, `binding.tree` == HEAD's tree;
//! - `stages.check.ok` and `stages.compile.ok` are both true, and the compile's snapshot (`stages.compile.snapshot`) is not marked `intactAfter: false` and names
//!   HEAD's tree;
//! - `stages.compile.outputs` (`dirs`, `entries`, `digest`, `truncated`, `key`) is complete (`truncated` false) and still stands: the compile environment key
//!   equals the key of this process's environment, and the census of every recorded directory now (the relative path and size of every file, digested together)
//!   equals the recorded digest and entry count. This is the gate's own `compileReuseProblem` test (`gate-stages.mjs`); [`output_census`] and
//!   [`compile_key_of`] below are copies of its code and must change with it;
//! - each requested binary has exactly one row in `stages.compile.outputs.binaries` (`{dir, path, name, size, sha256}`; `outputs.binariesOf`
//!   `built-bin-targets/2`, rightkit-gate 0.6.22+): name `<name>[.exe]`, `dir` a recorded output directory, a non-null sha256, and `path` a plain relative path
//!   under `dir` (`debug/<bin>` on a direct host, `<triple>/debug/<bin>` on a broker host, whose jobs build with `--target`). The file `<dir>/<path>` must hash to
//!   the row before the copy and on the copied bytes. A `built-bin-targets/1` row is refused: 0.6.20 and 0.6.21 read `<dir>/debug/<bin>`, which on a broker host
//!   is a stale executable from an older build (rustright d378d32's Mac receipt vouched Oct 29 binaries; rustright#209 item 5).
//!
//! A census the gate could not complete (`outputs.truncated`, e.g. a broker target past the entry limit) proves nothing by itself; the rows still do. The receipt
//! records a census, not a digest per binary, so the digest of each binary is taken here, after the census passed, and, with `--copy-to`, the binary is copied out,
//! the copy hashed again and the census taken a second time: the bytes the caller then signs and stages are the bytes hashed here, from output the receipt still
//! vouches for.
//!
//! Without `--copy-to` nothing is written: a read-only check. On success stdout is `key=value` lines (commit, tree, receipt, executor, exception, compile.at,
//! outputs.dirs, outputs.entries, outputs.digest, then per binary: `source.<name>`, `bin.<name>` and `sha256.<name>`); on refusal stderr is `refused: <reason>` and
//! the status is 2.

use crate::earlier_row::{blocking_change, dep_info, is_dep_info_of, package_name, repository_path, workspace_closure};
use crate::fsutil::{sha256_file, sha256_hex};
use crate::tooling::{head, js_json, js_text, resolve, resolve_in, Exit};
use serde_json::Value;
use std::collections::BTreeSet;
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};
use std::process::{Command, Stdio};

pub const RECEIPT_SCHEMA: &str = "rightkit.gate-receipt/1";
/// `outputs.binariesOf` of a gate whose rows name each bin this compile built by its path under the output directory (rightkit 0.6.22); `/1` rows can be stale.
pub const BINARIES_OF: &str = "built-bin-targets/2";
const EXE: &str = if cfg!(windows) { ".exe" } else { "" };
/// Entries a compile-output census walks before it gives up. Copy of `OUTPUT_CENSUS_LIMIT` in `gate-stages.mjs`.
pub const OUTPUT_CENSUS_LIMIT: usize = 250_000;

/// Why a check did not complete: a refusal (status 2, what the gate's evidence says) or a failure to read (status 1).
#[derive(Debug, PartialEq, Eq)]
pub enum GateError {
    Refused(String),
    Failed(String),
}

impl From<io::Error> for GateError {
    fn from(error: io::Error) -> Self {
        GateError::Failed(error.to_string())
    }
}

fn refuse<T>(message: impl Into<String>) -> Result<T, GateError> {
    Err(GateError::Refused(message.into()))
}

/// `--repo`, `--bins` and `--copy-to`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Options {
    pub repo: String,
    pub bins: Vec<String>,
    pub copy_to: Option<String>,
}

const USAGE: &str = "usage: rustright-install gate-output --repo <checkout> --bins <name,name,...> [--copy-to <empty or missing dir>]";

fn plain_file_name(name: &str) -> bool {
    let mut bytes = name.bytes();
    bytes.next().is_some_and(|first| first.is_ascii_alphanumeric()) && bytes.all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'_' | b'-'))
}

pub fn parse_args(argv: &[String]) -> Result<Options, GateError> {
    let (mut repo, mut bins, mut copy_to) = (None, None, None);
    let mut index = 0;
    while index < argv.len() {
        let key = argv[index].as_str();
        let value = argv.get(index + 1).map_or("", String::as_str);
        if value.is_empty() {
            return refuse(format!("{key} needs a value"));
        }
        match key {
            "--repo" => repo = Some(value.to_owned()),
            "--bins" => bins = Some(value.split(',').filter(|name| !name.is_empty()).map(str::to_owned).collect::<Vec<String>>()),
            "--copy-to" => copy_to = Some(value.to_owned()),
            _ => return refuse(format!("unknown argument {key}")),
        }
        index += 2;
    }
    let (Some(repo), Some(bins)) = (repo, bins) else {
        return refuse(USAGE);
    };
    if bins.is_empty() {
        return refuse(USAGE);
    }
    for name in &bins {
        if !plain_file_name(name) {
            return refuse(format!("binary name {} is not a plain file name", serde_json::to_string(name).unwrap_or_default()));
        }
    }
    if bins.iter().collect::<BTreeSet<_>>().len() != bins.len() {
        return refuse("a binary is named twice");
    }
    Ok(Options { repo, bins, copy_to })
}

/// Whether an environment variable picks a compile's profile, target or flags. Copy of `COMPILE_ENV` in `gate-stages.mjs`:
/// `^(CARGO_(?!HOME$|TARGET_DIR$|BUILD_TARGET_DIR$|REGISTRIES_|NET_|HTTP_|TERM_)|RUSTFLAGS$|RUSTDOCFLAGS$|RUSTC(_|$)|RUSTUP_TOOLCHAIN$)`.
fn compile_env(name: &str) -> bool {
    if let Some(rest) = name.strip_prefix("CARGO_") {
        return !(matches!(rest, "HOME" | "TARGET_DIR" | "BUILD_TARGET_DIR") || ["REGISTRIES_", "NET_", "HTTP_", "TERM_"].iter().any(|prefix| rest.starts_with(prefix)));
    }
    matches!(name, "RUSTFLAGS" | "RUSTDOCFLAGS" | "RUSTUP_TOOLCHAIN" | "RUSTC") || name.starts_with("RUSTC_")
}

/// The order `String#localeCompare` gives names made of upper-case letters, digits and underscores: an underscore before a digit before a letter, then the
/// character itself; a prefix first.
fn locale_order(left: &str, right: &str) -> std::cmp::Ordering {
    let rank = |ch: char| match ch {
        '_' => 0,
        '0'..='9' => 1,
        _ => 2,
    };
    left.chars().map(|ch| (rank(ch), ch)).cmp(right.chars().map(|ch| (rank(ch), ch)))
}

/// Copy of `compileKeyOf` in `gate-stages.mjs`: the sha256 of the JSON array of `[name, value]` pairs of the Cargo environment, sorted by name.
pub fn compile_key_of(env: &[(String, String)]) -> String {
    let mut picked: Vec<&(String, String)> = env.iter().filter(|(name, _)| compile_env(name)).collect();
    picked.sort_by(|left, right| locale_order(&left.0, &right.0));
    let pairs: Vec<Value> = picked.iter().map(|(name, value)| Value::Array(vec![Value::String(name.clone()), Value::String(value.clone())])).collect();
    sha256_hex(Value::Array(pairs).to_string().as_bytes())
}

/// What a walk of the output directories found.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Census {
    pub dirs: Vec<String>,
    pub entries: usize,
    pub truncated: bool,
    pub missing: Vec<String>,
    pub digest: String,
}

/// Copy of `outputCensus` in `gate-stages.mjs` (GB-13): every file's relative path and size under each directory, digested together.
pub fn output_census(dirs: &[String], limit: usize) -> Census {
    let mut unique: Vec<String> = dirs.iter().filter(|dir| !dir.is_empty()).cloned().collect();
    unique.sort();
    unique.dedup();
    let mut lines: Vec<String> = Vec::new();
    let mut truncated = false;
    let mut missing = Vec::new();
    for dir in &unique {
        let mut stack = vec![String::new()];
        let mut exists = true;
        while !truncated {
            let Some(rel) = stack.pop() else { break };
            let listing = match fs::read_dir(Path::new(dir).join(&rel)) {
                Ok(listing) => listing,
                Err(_) => {
                    if rel.is_empty() {
                        exists = false;
                    }
                    continue;
                }
            };
            for entry in listing.flatten() {
                let name = entry.file_name().to_string_lossy().into_owned();
                let next = if rel.is_empty() { name } else { format!("{rel}/{name}") };
                if entry.file_type().is_ok_and(|kind| kind.is_dir()) {
                    stack.push(next);
                    continue;
                }
                // A file that vanished while walking is recorded as -1.
                let size = fs::metadata(Path::new(dir).join(&next)).map_or(-1, |meta| i64::try_from(meta.len()).unwrap_or(i64::MAX));
                lines.push(format!("{dir}\0{next}\0{size}"));
                if lines.len() > limit {
                    truncated = true;
                    break;
                }
            }
        }
        if !exists {
            missing.push(dir.clone());
        }
    }
    lines.sort();
    Census { dirs: unique, entries: lines.len(), truncated, missing, digest: sha256_hex(lines.join("\n").as_bytes()) }
}

/// The compile outputs the receipt recorded.
struct Recorded {
    dirs: Vec<String>,
    digest: String,
    entries: i64,
}

/// The recorded output directories whose census no longer matches the receipt: `None` when it still stands, else the reason it does not.
fn census_problem(recorded: &Recorded, limit: usize) -> Option<String> {
    let now = output_census(&recorded.dirs, limit);
    if let Some(dir) = now.missing.first() {
        return Some(format!("output directory {dir} is gone"));
    }
    if now.truncated {
        return Some("the output census is too large to prove".to_owned());
    }
    if now.digest != recorded.digest || i64::try_from(now.entries).ok() != Some(recorded.entries) {
        return Some("the compile output on disk differs from the census the gate recorded (a later build, test run or gate run wrote there, or a file was removed, replaced or added); run the gate compile for HEAD again and install from that run".to_owned());
    }
    None
}

/// `HEAD` of the checkout as git names it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GitHead {
    pub repo: PathBuf,
    pub commit: String,
    pub tree: String,
    pub common_dir: PathBuf,
}

/// Asks git for HEAD's commit and tree and the common git directory of `repo`. Plain `git`, as the script ran it.
pub fn git_head(repo: &Path) -> Result<GitHead, GateError> {
    let git = |args: &[&str]| -> Result<String, String> {
        let mut command = Command::new("git");
        command.arg("-C").arg(repo).args(args).stdin(Stdio::null());
        rustright_core::spawn::windowless(&mut command);
        let output = command.output().map_err(|error| error.to_string())?;
        if !output.status.success() {
            return Err(String::from_utf8_lossy(&output.stderr).trim().to_owned());
        }
        Ok(String::from_utf8_lossy(&output.stdout).trim().to_owned())
    };
    let named = (|| -> Result<(String, String, String), String> { Ok((git(&["rev-parse", "HEAD"])?, git(&["rev-parse", "HEAD^{tree}"])?, git(&["rev-parse", "--git-common-dir"])?)) })();
    let (commit, tree, common) = match named {
        Ok(named) => named,
        Err(why) => return refuse(format!("git could not name HEAD of {}: {why}", repo.display())),
    };
    if commit.len() != 40 || !commit.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f')) {
        return refuse(format!("HEAD of {} is not a full commit id: {commit}", repo.display()));
    }
    Ok(GitHead { repo: repo.to_path_buf(), commit, tree, common_dir: resolve_in(repo, &common) })
}

fn at<'a>(value: &'a Value, keys: &[&str]) -> Option<&'a Value> {
    let mut current = value;
    for key in keys {
        current = current.get(key)?;
    }
    Some(current)
}

/// A path with no empty, `.` or `..` part and no root: one that stays under the directory it is joined to.
fn plain_relative(rel: Option<&str>) -> bool {
    rel.is_some_and(|rel| !rel.is_empty() && !Path::new(rel).is_absolute() && !rel.split(['\\', '/']).any(|part| matches!(part, "" | "." | "..")))
}

fn same_or_inside(dest: &Path, dir: &Path) -> bool {
    let parts = |path: &Path| -> Vec<String> {
        path.components()
            .map(|component| match component {
                Component::Normal(name) => name.to_string_lossy().into_owned(),
                other => other.as_os_str().to_string_lossy().into_owned(),
            })
            .map(|part| if cfg!(windows) { part.to_lowercase() } else { part })
            .collect()
    };
    let (dest, dir) = (parts(dest), parts(dir));
    dest.len() >= dir.len() && dest[..dir.len()] == dir[..]
}

/// A binary the receipt vouches for.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Found {
    pub source: PathBuf,
    pub digest: String,
}

/// Proves the compile output of `head` against its receipt and, with `options.copy_to`, copies the binaries out; returns the `key=value` lines.
pub fn prove(options: &Options, head_of: &GitHead, env: &[(String, String)], limit: usize) -> Result<Vec<String>, GateError> {
    let (commit, tree) = (head_of.commit.as_str(), head_of.tree.as_str());
    let commit12 = head(commit, 12);
    // The door's machine-owned receipt for this commit: a root app is keyed by the bare commit (`receiptKey` in gate-stages.mjs).
    let receipt_file = head_of.common_dir.join("rightkit-gate").join("receipts").join(format!("{commit}.json"));
    let shown = receipt_file.display();
    let receipt: Value = match fs::read_to_string(&receipt_file).map_err(|error| error.to_string()).and_then(|text| serde_json::from_str(&text).map_err(|error| error.to_string())) {
        Ok(receipt) => receipt,
        Err(why) => return refuse(format!("no readable gate receipt for HEAD {commit12} at {shown} ({why}); run rightkit-gate --to compile in {} first", head_of.repo.display())),
    };
    if !receipt.is_object() {
        return refuse(format!("{shown} is not a receipt"));
    }
    if receipt.get("schema").and_then(Value::as_str) != Some(RECEIPT_SCHEMA) {
        return refuse(format!("{shown}: schema is {}, not {RECEIPT_SCHEMA}", js_json(receipt.get("schema"))));
    }
    if receipt.get("commit").and_then(Value::as_str) != Some(commit) {
        return refuse(format!("{shown}: the receipt is for commit {}, HEAD is {commit12}", head(&js_text(receipt.get("commit")), 12)));
    }
    let app = receipt.get("app").filter(|app| !app.is_null());
    if app.is_some_and(|app| app.as_str() != Some(".")) {
        return refuse(format!("{shown}: the receipt is for app {}, not the repository root", js_json(app)));
    }
    let bound = at(&receipt, &["binding", "tree"]);
    if bound.and_then(Value::as_str) != Some(tree) {
        return refuse(format!("{shown}: the receipt binds tree {}, HEAD's tree is {}", head(&js_text(bound), 12), head(tree, 12)));
    }
    if at(&receipt, &["stages", "check", "ok"]).and_then(Value::as_bool) != Some(true) {
        return refuse(format!("{shown}: the gate's check stage did not pass for HEAD {commit12}"));
    }
    let compile = at(&receipt, &["stages", "compile"]);
    let Some(compile) = compile.filter(|compile| compile.get("ok").and_then(Value::as_bool) == Some(true)) else {
        return refuse(format!("{shown}: the gate's compile stage did not pass for HEAD {commit12}; fix it and run rightkit-gate --to compile again"));
    };
    if at(compile, &["snapshot", "intactAfter"]).and_then(Value::as_bool) == Some(false) {
        return refuse(format!("{shown}: the compile's snapshot was not intact after the stage"));
    }
    if let Some(built) = at(compile, &["snapshot", "tree"]) {
        if built.as_str() != Some(tree) {
            return refuse(format!("{shown}: the compile built tree {}, HEAD's tree is {}", head(&js_text(Some(built)), 12), head(tree, 12)));
        }
    }

    let no_outputs = || refuse(format!("{shown}: the compile result records no outputs, so nothing it produced can be proved"));
    let Some(outputs) = compile.get("outputs").filter(|outputs| outputs.is_object()) else { return no_outputs() };
    let dir_values = outputs.get("dirs").and_then(Value::as_array).filter(|dirs| !dirs.is_empty());
    let digest = outputs.get("digest").and_then(Value::as_str);
    let entries = outputs.get("entries").and_then(|entries| entries.as_i64().or_else(|| entries.as_f64().filter(|number| number.fract() == 0.0).map(|number| number as i64)));
    let (Some(dir_values), Some(digest), Some(entries)) = (dir_values, digest, entries) else { return no_outputs() };
    let by_row = outputs.get("truncated").and_then(Value::as_bool) == Some(true);
    let binaries_of = outputs.get("binariesOf");
    let rows_value = outputs.get("binaries").and_then(Value::as_array);
    let Some(rows) = rows_value.filter(|_| binaries_of.and_then(Value::as_str) == Some(BINARIES_OF)) else {
        return refuse(format!(
            "{shown}: the receipt records no per-binary path and digest of this compile's bins (binariesOf {}, not {BINARIES_OF}: a gate older than 0.6.22, whose rows can name stale executables)",
            binaries_of.map_or_else(|| "null".to_owned(), Value::to_string)
        ));
    };
    let mut dirs: Vec<String> = Vec::new();
    for dir in dir_values {
        match dir.as_str() {
            Some(text) if Path::new(text).is_absolute() => dirs.push(text.to_owned()),
            _ => return refuse(format!("{shown}: recorded output directory {dir} is not an absolute path")),
        }
    }
    if outputs.get("key").and_then(Value::as_str) != Some(compile_key_of(env).as_str()) {
        return refuse("the compile environment (CARGO_*, RUSTFLAGS, RUSTC*, RUSTUP_TOOLCHAIN) of this process differs from the one the gate compiled in; run this from an environment without those variables set, as the gate ran");
    }
    let recorded = Recorded { dirs, digest: digest.to_owned(), entries };
    if !by_row {
        if let Some(problem) = census_problem(&recorded, limit) {
            return refuse(problem);
        }
    }

    // The binaries: the one file each row names, `<recorded dir>/<row path>`, never searched anywhere else.
    let mut found: Vec<(String, Found)> = Vec::new();
    let mut vouched: Vec<(String, String)> = Vec::new();
    for name in &options.bins {
        let file_name = format!("{name}{EXE}");
        let matching: Vec<&Value> = rows
            .iter()
            .filter(|row| {
                row.get("name").and_then(Value::as_str) == Some(file_name.as_str())
                    && row.get("dir").and_then(Value::as_str).is_some_and(|dir| recorded.dirs.iter().any(|recorded_dir| recorded_dir == dir))
                    && row.get("sha256").and_then(Value::as_str).is_some_and(|sha| !sha.is_empty())
            })
            .collect();
        // A program this compile did not rebuild has no row here. An earlier compile of the same sources may vouch for it (GB-110).
        let earlier;
        let row = match matching.as_slice() {
            [row] => *row,
            [] => match earlier_row(head_of, outputs.get("key").and_then(Value::as_str).unwrap_or_default(), &recorded.dirs, name, &file_name) {
                Ok(found) => {
                    earlier = found;
                    vouched.push((name.clone(), earlier.commit.clone()));
                    &earlier.row
                }
                Err(why) => return refuse(format!("{shown}: no per-binary record names {file_name} in a recorded output directory, and no earlier compile vouches for it: {why}")),
            },
            _ => return refuse(format!("{shown}: more than one per-binary record names {file_name} in a recorded output directory")),
        };
        let rel = row.get("path").and_then(Value::as_str);
        if !plain_relative(rel) || rel.and_then(|rel| Path::new(rel).file_name()).and_then(|base| base.to_str()) != Some(file_name.as_str()) {
            return refuse(format!(
                "{shown}: the record of {file_name} has path {}, not a plain relative path ending in its name",
                row.get("path").map_or_else(|| "null".to_owned(), Value::to_string)
            ));
        }
        let dir = row.get("dir").and_then(Value::as_str).unwrap_or_default();
        let source = Path::new(dir).join(rel.unwrap_or_default());
        if !fs::metadata(&source).is_ok_and(|meta| meta.is_file()) {
            return refuse(format!("{} is gone", source.display()));
        }
        let now = sha256_file(&source)?;
        let recorded_sha = row.get("sha256").and_then(Value::as_str).unwrap_or_default();
        if now != recorded_sha {
            return refuse(format!("{} differs from the gate's record (recorded {recorded_sha}, now {now}); run the gate compile for HEAD again and install from that run", source.display()));
        }
        found.push((name.clone(), Found { source, digest: now }));
    }

    let mut placed: Vec<(String, PathBuf)> = Vec::new();
    if let Some(copy_to) = &options.copy_to {
        let dest = resolve(copy_to);
        for dir in &recorded.dirs {
            if same_or_inside(&dest, Path::new(dir)) {
                return refuse(format!("--copy-to {} is inside the compile output {dir}", dest.display()));
            }
        }
        match fs::read_dir(&dest) {
            Ok(mut existing) => {
                if existing.next().is_some() {
                    return refuse(format!("--copy-to {} is not empty", dest.display()));
                }
            }
            Err(error) if error.kind() == io::ErrorKind::NotFound => {}
            Err(error) => return Err(error.into()),
        }
        fs::create_dir_all(&dest)?;
        let undo = || {
            for name in &options.bins {
                let _ = fs::remove_file(dest.join(format!("{name}{EXE}")));
            }
        };
        for (name, binary) in &found {
            let target = dest.join(format!("{name}{EXE}"));
            fs::copy(&binary.source, &target)?;
            if !cfg!(windows) {
                crate::fsutil::set_mode(&target, 0o755)?;
            }
            placed.push((name.clone(), target.clone()));
            let copied = sha256_file(&target)?;
            if copied != binary.digest {
                undo();
                return refuse(format!("{name}{EXE} changed while it was copied (source {}, copy {copied})", binary.digest));
            }
        }
        // The census a second time: nothing wrote to the compile output between the proof above and the end of the copy.
        if !by_row {
            if let Some(after) = census_problem(&recorded, limit) {
                undo();
                return refuse(format!("after the copy: {after}"));
            }
        }
    }

    let executor = at(&receipt, &["binding", "executor"]).filter(|value| !value.is_null()).map_or_else(|| "unknown".to_owned(), |value| js_text(Some(value)));
    let exception = at(&receipt, &["brokerException", "exceptionId"]).filter(|value| !value.is_null()).map_or_else(|| "none".to_owned(), |value| js_text(Some(value)));
    let compile_at = compile.get("at").filter(|value| !value.is_null()).map_or_else(|| "unknown".to_owned(), |value| js_text(Some(value)));
    let delimiter = if cfg!(windows) { ";" } else { ":" };
    let mut lines = vec![
        format!("commit={commit}"),
        format!("tree={tree}"),
        format!("receipt={}", receipt_file.display()),
        format!("executor={executor}"),
        format!("exception={exception}"),
        format!("compile.at={compile_at}"),
        format!("outputs.dirs={}", recorded.dirs.join(delimiter)),
        format!("outputs.entries={}", recorded.entries),
        format!("outputs.digest={}", recorded.digest),
    ];
    for (name, binary) in &found {
        let bin = placed.iter().find(|(placed_name, _)| placed_name == name).map_or_else(|| binary.source.display().to_string(), |(_, target)| target.display().to_string());
        lines.push(format!("source.{name}={}", binary.source.display()));
        lines.push(format!("bin.{name}={bin}"));
        lines.push(format!("sha256.{name}={}", binary.digest));
    }
    for (name, commit) in &vouched {
        lines.push(format!("vouched.{name}={commit}"));
    }
    Ok(lines)
}

/// A program's row taken from the receipt of another commit of this repository, whose compile built it from the same sources.
struct Earlier {
    commit: String,
    row: Value,
}

fn git_output(repo: &Path, args: &[&str]) -> Result<String, String> {
    let mut command = Command::new("git");
    command.arg("-C").arg(repo).args(args).stdin(Stdio::null());
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| error.to_string())?;
    if !output.status.success() {
        return Err(String::from_utf8_lossy(&output.stderr).trim().to_owned());
    }
    Ok(String::from_utf8_lossy(&output.stdout).into_owned())
}

/// The row for `file_name` in a receipt that stands for a passing compile of `commit` in the same compile environment (`key`), into one of the
/// output directories HEAD's receipt records, with the tree the receipt binds. `None` for anything less.
fn earlier_receipt_row(receipt: &Value, commit: &str, key: &str, dirs: &[String], file_name: &str) -> Option<(Value, String)> {
    let compile = at(receipt, &["stages", "compile"])?;
    let outputs = compile.get("outputs")?;
    let tree = at(receipt, &["binding", "tree"]).and_then(Value::as_str)?;
    let stands = receipt.get("schema").and_then(Value::as_str) == Some(RECEIPT_SCHEMA)
        && at(compile, &["snapshot", "tree"]).is_none_or(|built| built.as_str() == Some(tree))
        && receipt.get("commit").and_then(Value::as_str) == Some(commit)
        && receipt.get("app").filter(|app| !app.is_null()).is_none_or(|app| app.as_str() == Some("."))
        && at(receipt, &["stages", "check", "ok"]).and_then(Value::as_bool) == Some(true)
        && compile.get("ok").and_then(Value::as_bool) == Some(true)
        && at(compile, &["snapshot", "intactAfter"]).and_then(Value::as_bool) != Some(false)
        && outputs.get("binariesOf").and_then(Value::as_str) == Some(BINARIES_OF)
        && outputs.get("key").and_then(Value::as_str) == Some(key);
    if !stands {
        return None;
    }
    let rows: Vec<&Value> = outputs
        .get("binaries")
        .and_then(Value::as_array)?
        .iter()
        .filter(|row| {
            row.get("name").and_then(Value::as_str) == Some(file_name)
                && row.get("dir").and_then(Value::as_str).is_some_and(|dir| dirs.iter().any(|recorded| recorded == dir))
                && row.get("sha256").and_then(Value::as_str).is_some_and(|sha| !sha.is_empty())
        })
        .collect();
    (rows.len() == 1).then(|| (rows[0].clone(), tree.to_owned()))
}

/// Whether nothing the program `bin` is built from differs between `commit` and HEAD: `Ok` when so, else why it cannot be said. The inputs are
/// what the compiler recorded reading (the dep-info beside the row's file) for the program and every workspace crate HEAD's `Cargo.lock` says it
/// depends on; a build file that changed, an input outside the repository, or a compile that read the environment refuses.
fn same_inputs(head_of: &GitHead, commit: &str, bound: &str, row: &Value, bin: &str) -> Result<(), String> {
    let tree = git_output(&head_of.repo, &["rev-parse", "--verify", "--quiet", &format!("{commit}^{{tree}}")]).map_err(|_| "that commit is no longer in this repository".to_owned())?;
    if tree.trim() != bound {
        return Err(format!("its receipt binds tree {}, the commit's tree is {}", head(bound, 12), head(tree.trim(), 12)));
    }
    let (dir, rel) = (row.get("dir").and_then(Value::as_str).unwrap_or_default(), row.get("path").and_then(Value::as_str).unwrap_or_default());
    let deps = Path::new(dir).join(rel).parent().map(|profile| profile.join("deps")).ok_or("its row names no folder")?;
    let listed: Vec<String> = fs::read_dir(&deps).map_err(|error| format!("{}: {error}", deps.display()))?.filter_map(Result::ok).filter_map(|entry| entry.file_name().into_string().ok()).collect();
    let read = |crate_name: &str| -> Result<Vec<String>, String> {
        let mut sources = Vec::new();
        // Of a library, only a build that made an `.rlib` can be linked into the program. Its test harness (an `.exe`) and its check and clippy
        // runs (an `.rmeta` alone) share the folder, and what they read (a `#[test]` that names `CARGO_MANIFEST_DIR`, Dell 2026-12-02,
        // rustright-core) is not what the program was built from.
        let unlinked = |file: &str| crate_name != bin && file.strip_suffix(".d").is_some_and(|stem| !listed.contains(&format!("lib{stem}.rlib")));
        for file in listed.iter().filter(|file| is_dep_info_of(file, crate_name) && !unlinked(file)) {
            let info = dep_info(&fs::read_to_string(deps.join(file)).map_err(|error| format!("{file}: {error}"))?);
            if info.reads_environment {
                return Err(format!("{crate_name} also depends on an environment variable ({file})"));
            }
            for written in info.sources {
                match repository_path(&written) {
                    Some(path) => sources.push(path),
                    // What a build wrote into its own output is not a source; anything else outside the repository cannot be compared.
                    None if Path::new(&written).starts_with(dir) => {}
                    None => return Err(format!("{crate_name} was compiled from {written}, which is outside the repository")),
                }
            }
        }
        Ok(sources)
    };
    let own = read(bin)?;
    if own.is_empty() {
        return Err(format!("the compiler's record of what {bin} was built from is not in {}", deps.display()));
    }
    // The package that owns the program: the nearest folder above its sources whose Cargo.toml at HEAD names a package.
    let mut package = None;
    for source in &own {
        let mut folder = Path::new(source).parent();
        while let Some(at_folder) = folder.filter(|folder| !folder.as_os_str().is_empty()) {
            let manifest = format!("{}:{}/Cargo.toml", head_of.commit, at_folder.to_string_lossy().replace('\\', "/"));
            if let Some(name) = git_output(&head_of.repo, &["show", &manifest]).ok().and_then(|text| package_name(&text)) {
                if package.get_or_insert_with(|| name.clone()) != &name {
                    return Err(format!("{bin} is built from more than one package"));
                }
                break;
            }
            folder = at_folder.parent();
        }
    }
    let package = package.ok_or_else(|| format!("no package at HEAD owns the sources of {bin}"))?;
    let lock = git_output(&head_of.repo, &["show", &format!("{}:Cargo.lock", head_of.commit)]).map_err(|why| format!("Cargo.lock at HEAD cannot be read ({why})"))?;
    let closure = workspace_closure(&lock, &package).ok_or_else(|| format!("Cargo.lock does not name {package} as a workspace package"))?;
    let mut inputs: BTreeSet<String> = own.into_iter().collect();
    for crate_name in &closure {
        let sources = read(crate_name)?;
        if sources.is_empty() && *crate_name != package {
            return Err(format!("the compiler's record of {crate_name}, which {bin} is built from, is not in {}", deps.display()));
        }
        inputs.extend(sources);
    }
    let changed: Vec<String> =
        git_output(&head_of.repo, &["diff", "--name-only", "--no-renames", "-z", commit, &head_of.commit])?.split('\0').filter(|path| !path.is_empty()).map(str::to_owned).collect();
    match blocking_change(&changed, &inputs) {
        Some(path) => Err(format!("{path} changed since")),
        None => Ok(()),
    }
}

/// The most receipts of other commits that are looked at, newest first.
const EARLIER_RECEIPTS: usize = 16;

/// GB-110: the row of `file_name` from the newest other receipt of this repository whose compile built the program `bin` from the same inputs
/// as HEAD (`earlier_row.rs`), or why none vouches for it.
fn earlier_row(head_of: &GitHead, key: &str, dirs: &[String], bin: &str, file_name: &str) -> Result<Earlier, String> {
    let folder = head_of.common_dir.join("rightkit-gate").join("receipts");
    let is_commit = |stem: &str| stem.len() == 40 && stem.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f'));
    let mut receipts: Vec<(std::time::SystemTime, PathBuf, String)> = fs::read_dir(&folder)
        .map_err(|error| format!("{}: {error}", folder.display()))?
        .filter_map(Result::ok)
        .filter_map(|entry| {
            let file = entry.path();
            let commit = file.file_name()?.to_str()?.strip_suffix(".json").filter(|stem| is_commit(stem) && *stem != head_of.commit)?.to_owned();
            Some((entry.metadata().ok()?.modified().ok()?, file, commit))
        })
        .collect();
    receipts.sort_by_key(|receipt| std::cmp::Reverse(receipt.0));
    let mut why = "no receipt of another commit records it".to_owned();
    for (_, file, commit) in receipts.into_iter().take(EARLIER_RECEIPTS) {
        let Some(receipt) = fs::read_to_string(&file).ok().and_then(|text| serde_json::from_str::<Value>(&text).ok()) else { continue };
        let Some((row, bound)) = earlier_receipt_row(&receipt, &commit, key, dirs, file_name) else { continue };
        match same_inputs(head_of, &commit, &bound, &row, bin) {
            Ok(()) => return Ok(Earlier { commit, row }),
            Err(reason) => why = format!("the compile of {} built it, but {reason}", head(&commit, 12)),
        }
    }
    Err(why)
}

fn environment() -> Vec<(String, String)> {
    std::env::vars_os().filter_map(|(name, value)| Some((name.into_string().ok()?, value.into_string().ok()?))).collect()
}

/// [`run`] with the environment supplied.
pub fn run_with(args: &[String], env: &[(String, String)]) -> Exit {
    let outcome = parse_args(args).and_then(|options| {
        let repo = resolve(&options.repo);
        let git = git_head(&repo)?;
        prove(&options, &git, env, OUTPUT_CENSUS_LIMIT)
    });
    match outcome {
        Ok(lines) => Exit::ok(format!("{}\n", lines.join("\n"))),
        Err(GateError::Refused(message)) => Exit { code: 2, stdout: String::new(), stderr: format!("refused: {message}\n") },
        Err(GateError::Failed(message)) => Exit { code: 1, stdout: String::new(), stderr: format!("error: {message}\n") },
    }
}

/// The `gate-output` subcommand: `args` are what follows it on the command line.
pub fn run(args: &[String]) -> Exit {
    run_with(args, &environment())
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    const COMMIT: &str = "0123456789abcdef0123456789abcdef01234567";
    const TREE: &str = "fedcba9876543210fedcba9876543210fedcba98";

    struct Fixture {
        _root: tempfile::TempDir,
        common: PathBuf,
        output: PathBuf,
        head: GitHead,
        rel: String,
    }

    fn name_of(bin: &str) -> String {
        format!("{bin}{EXE}")
    }

    /// A compile output with `bins` under `<output>/debug/`, and the receipt a gate would write for it.
    fn fixture(bins: &[(&str, &str)]) -> Fixture {
        let root = tempfile::tempdir().expect("tempdir");
        let common = root.path().join("repo.git");
        let output = root.path().join("target");
        let rel = "x86_64-test/debug".to_owned();
        fs::create_dir_all(output.join(&rel)).expect("mkdir");
        fs::create_dir_all(common.join("rightkit-gate").join("receipts")).expect("mkdir");
        let head = GitHead { repo: root.path().join("work"), commit: COMMIT.to_owned(), tree: TREE.to_owned(), common_dir: common.clone() };
        let fixture = Fixture { _root: root, common, output, head, rel };
        for (name, bytes) in bins {
            fs::write(fixture.output.join(&fixture.rel).join(name_of(name)), bytes).expect("write bin");
        }
        fixture.write_receipt(bins, |_| {});
        fixture
    }

    impl Fixture {
        fn dir(&self) -> String {
            self.output.to_string_lossy().into_owned()
        }

        /// Where a binary's row says it is: `<recorded dir>/<row path>`, joined the way the check joins them.
        fn source(&self, bin: &str) -> String {
            Path::new(&self.dir()).join(format!("{}/{}", self.rel, name_of(bin))).display().to_string()
        }

        fn receipt_file(&self) -> PathBuf {
            self.common.join("rightkit-gate").join("receipts").join(format!("{COMMIT}.json"))
        }

        /// Writes a valid receipt for the output as it is now; `edit` changes it before it is written.
        fn write_receipt(&self, bins: &[(&str, &str)], edit: impl FnOnce(&mut Value)) {
            let census = output_census(&[self.dir()], OUTPUT_CENSUS_LIMIT);
            let rows: Vec<Value> = bins
                .iter()
                .map(|(name, bytes)| json!({"dir": self.dir(), "path": format!("{}/{}", self.rel, name_of(name)), "name": name_of(name), "size": bytes.len(), "sha256": sha256_hex(bytes.as_bytes())}))
                .collect();
            let mut receipt = json!({
                "schema": RECEIPT_SCHEMA,
                "commit": COMMIT,
                "app": ".",
                "binding": {"tree": TREE, "executor": "broker"},
                "stages": {
                    "check": {"ok": true},
                    "compile": {
                        "ok": true,
                        "at": "2026-11-04T10:00:00.000Z",
                        "snapshot": {"tree": TREE, "intactAfter": true},
                        "outputs": {"dirs": [self.dir()], "entries": census.entries, "digest": census.digest, "truncated": false, "key": compile_key_of(&[]), "binariesOf": BINARIES_OF, "binaries": rows}
                    }
                }
            });
            edit(&mut receipt);
            fs::write(self.receipt_file(), receipt.to_string()).expect("write receipt");
        }

        fn options(&self, bins: &[&str], copy_to: Option<&Path>) -> Options {
            Options { repo: self.head.repo.to_string_lossy().into_owned(), bins: bins.iter().map(|bin| (*bin).to_owned()).collect(), copy_to: copy_to.map(|path| path.to_string_lossy().into_owned()) }
        }

        fn prove(&self, bins: &[&str], copy_to: Option<&Path>) -> Result<Vec<String>, GateError> {
            prove(&self.options(bins, copy_to), &self.head, &[], OUTPUT_CENSUS_LIMIT)
        }
    }

    fn refusal(result: Result<Vec<String>, GateError>) -> String {
        match result {
            Err(GateError::Refused(message)) => message,
            other => panic!("expected a refusal, got {other:?}"),
        }
    }

    /// A real repository for GB-110: package `pkg-a` (program `alpha`) depends on workspace package `pkg-b`; `pkg-c` is apart. Returns the
    /// fixture whose HEAD is the repository's HEAD, with `deps` holding the dep-info a compile wrote, and the commit of the first compile.
    fn earlier_fixture() -> (Fixture, String) {
        let fixture = fixture(&[]);
        let work = fixture.head.repo.clone();
        let files = [
            ("Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n"),
            ("Cargo.lock", "version = 4\n\n[[package]]\nname = \"pkg-a\"\nversion = \"0.1.0\"\ndependencies = [\n \"pkg-b\",\n \"serde\",\n]\n\n[[package]]\nname = \"pkg-b\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"pkg-c\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"serde\"\nversion = \"1.0.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n"),
            ("crates/a/Cargo.toml", "[package]\nname = \"pkg-a\"\nversion = \"0.1.0\"\n"),
            ("crates/a/src/bin/alpha.rs", "fn main() {}\n"),
            ("crates/b/Cargo.toml", "[package]\nname = \"pkg-b\"\nversion = \"0.1.0\"\n"),
            ("crates/b/src/lib.rs", "pub fn b() {}\n"),
            ("crates/c/Cargo.toml", "[package]\nname = \"pkg-c\"\nversion = \"0.1.0\"\n"),
            ("crates/c/src/lib.rs", "pub fn c() {}\n"),
            ("docs/notes.md", "one\n"),
        ];
        for (path, text) in files {
            fs::create_dir_all(work.join(path).parent().expect("parent")).expect("mkdir");
            fs::write(work.join(path), text).expect("write");
        }
        let git = |args: &[&str]| {
            let mut command = Command::new("git");
            command.arg("-C").arg(&work).args(["-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"]).args(args);
            rustright_core::spawn::windowless(&mut command);
            let output = command.output().expect("git");
            assert!(output.status.success(), "git {args:?}: {}", String::from_utf8_lossy(&output.stderr));
            String::from_utf8_lossy(&output.stdout).trim().to_owned()
        };
        git(&["init", "-q"]);
        git(&["add", "-A"]);
        git(&["commit", "-q", "-m", "first"]);
        let first = git(&["rev-parse", "HEAD"]);
        let deps = fixture.output.join(&fixture.rel).join("deps");
        fs::create_dir_all(&deps).expect("mkdir deps");
        let dep_info = [("alpha", "crates/a/src/bin/alpha.rs"), ("pkg_b", "crates/b/src/lib.rs"), ("pkg_c", "crates/c/src/lib.rs")];
        for (stem, source) in dep_info {
            fs::write(deps.join(format!("{stem}-0123456789abcdef.d")), format!("/out/{stem}: {source}\n\n{source}:\n")).expect("dep-info");
            // A library build leaves its `.rlib` beside its dep-info: only those are read.
            if stem != "alpha" {
                fs::write(deps.join(format!("lib{stem}-0123456789abcdef.rlib")), "rlib").expect("rlib");
            }
        }
        fs::write(fixture.output.join(&fixture.rel).join(name_of("alpha")), "alpha bytes").expect("write bin");
        // The first compile built `alpha`; its receipt has the row.
        let tree = git(&["rev-parse", "HEAD^{tree}"]);
        fixture.write_receipt(&[("alpha", "alpha bytes")], |receipt| {
            receipt["commit"] = json!(first);
            receipt["binding"]["tree"] = json!(tree);
            receipt["stages"]["compile"]["snapshot"]["tree"] = json!(tree);
        });
        fs::rename(fixture.receipt_file(), fixture.common.join("rightkit-gate").join("receipts").join(format!("{first}.json"))).expect("rename");
        (fixture, first)
    }

    impl Fixture {
        /// Commits `path` with `text` as HEAD and writes HEAD's receipt with no row for `alpha`, as a gate that answered it from cache does.
        fn commit_without_alpha(&mut self, path: &str, text: &str) {
            let work = self.head.repo.clone();
            fs::write(work.join(path), text).expect("write");
            let git = |args: &[&str]| {
                let mut command = Command::new("git");
                command.arg("-C").arg(&work).args(["-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"]).args(args);
                rustright_core::spawn::windowless(&mut command);
                let output = command.output().expect("git");
                assert!(output.status.success(), "git {args:?}: {}", String::from_utf8_lossy(&output.stderr));
                String::from_utf8_lossy(&output.stdout).trim().to_owned()
            };
            git(&["commit", "-q", "-am", "next"]);
            self.head.commit = git(&["rev-parse", "HEAD"]);
            let commit = self.head.commit.clone();
            self.write_receipt(&[], |receipt| receipt["commit"] = json!(commit));
            fs::rename(self.receipt_file(), self.common.join("rightkit-gate").join("receipts").join(format!("{}.json", self.head.commit))).expect("rename");
        }

        fn prove_head(&self) -> Result<Vec<String>, GateError> {
            prove(&self.options(&["alpha"], None), &self.head, &[], OUTPUT_CENSUS_LIMIT)
        }
    }

    #[test]
    fn a_program_the_gate_did_not_rebuild_is_vouched_for_by_the_compile_that_built_it_when_none_of_its_inputs_changed() {
        let (mut fixture, first) = earlier_fixture();
        // Documentation and a crate the program is not built from: the first compile's row stands, and the line says whose it is.
        fixture.commit_without_alpha("docs/notes.md", "two\n");
        fixture.commit_without_alpha("crates/c/src/lib.rs", "pub fn c() { let _ = 1; }\n");
        let lines = fixture.prove_head().expect("vouched");
        assert!(lines.contains(&format!("sha256.alpha={}", sha256_hex(b"alpha bytes"))), "{lines:?}");
        assert_eq!(lines.last(), Some(&format!("vouched.alpha={first}")));
    }

    #[test]
    fn an_earlier_compile_does_not_vouch_when_an_input_or_a_build_file_changed_or_the_program_is_not_the_one_it_built() {
        let (mut fixture, _) = earlier_fixture();
        fixture.commit_without_alpha("crates/b/src/lib.rs", "pub fn b() { let _ = 2; }\n");
        let message = refusal(fixture.prove_head());
        assert!(message.contains("no earlier compile vouches for it") && message.contains("crates/b/src/lib.rs changed since"), "{message}");

        let (mut fixture, _) = earlier_fixture();
        fixture.commit_without_alpha("crates/c/Cargo.toml", "[package]\nname = \"pkg-c\"\nversion = \"0.1.1\"\n");
        assert!(refusal(fixture.prove_head()).contains("crates/c/Cargo.toml changed since"));

        // A compile that read an environment variable cannot be compared by its sources.
        let (mut fixture, _) = earlier_fixture();
        let deps = fixture.output.join(&fixture.rel).join("deps");
        // A library's test harness (an `.exe`) and its check run (an `.rmeta` alone) are never linked: what they read does not count.
        fs::write(deps.join("pkg_b-1111111111111111.d"), "/out/b: crates/b/src/lib.rs\n\ncrates/b/src/lib.rs:\n\n# env-dep:CARGO_MANIFEST_DIR=/x\n").expect("dep-info");
        fs::write(deps.join("pkg_b-1111111111111111.exe"), "harness").expect("harness");
        fs::write(deps.join("pkg_b-2222222222222222.d"), "/out/b: crates/b/src/lib.rs\n\ncrates/b/src/lib.rs:\n\n# env-dep:CARGO_MANIFEST_DIR=/x\n").expect("dep-info");
        fs::write(deps.join("libpkg_b-2222222222222222.rmeta"), "check").expect("rmeta");
        fixture.commit_without_alpha("docs/notes.md", "two\n");
        fixture.prove_head().expect("an unlinked build's environment read does not refuse");
        // A linked library build that read the environment refuses.
        let (mut fixture, _) = earlier_fixture();
        let deps = fixture.output.join(&fixture.rel).join("deps");
        fs::write(deps.join("pkg_b-fedcba9876543210.d"), "/out/b: crates/b/src/lib.rs\n\ncrates/b/src/lib.rs:\n\n# env-dep:FLAVOUR\n").expect("dep-info");
        fs::write(deps.join("libpkg_b-fedcba9876543210.rlib"), "rlib").expect("rlib");
        fixture.commit_without_alpha("docs/notes.md", "two\n");
        assert!(refusal(fixture.prove_head()).contains("pkg-b also depends on an environment variable"));

        // The program on disk was rebuilt since that compile: its bytes are not the ones the row vouches for.
        let (mut fixture, _) = earlier_fixture();
        fixture.commit_without_alpha("docs/notes.md", "two\n");
        fs::write(fixture.output.join(&fixture.rel).join(name_of("alpha")), "other bytes").expect("write bin");
        fixture.write_receipt(&[], |receipt| receipt["commit"] = json!(fixture.head.commit));
        fs::rename(fixture.receipt_file(), fixture.common.join("rightkit-gate").join("receipts").join(format!("{}.json", fixture.head.commit))).expect("rename");
        assert!(refusal(fixture.prove_head()).contains("differs from the gate's record"));

        // A receipt that binds another tree than its commit's does not stand for that commit.
        let (mut fixture, first) = earlier_fixture();
        let earlier = fixture.common.join("rightkit-gate").join("receipts").join(format!("{first}.json"));
        let mut receipt: Value = serde_json::from_str(&fs::read_to_string(&earlier).expect("read")).expect("json");
        receipt["binding"]["tree"] = json!("d".repeat(40));
        receipt["stages"]["compile"]["snapshot"]["tree"] = json!("d".repeat(40));
        fs::write(&earlier, receipt.to_string()).expect("write");
        fixture.commit_without_alpha("docs/notes.md", "two\n");
        assert!(refusal(fixture.prove_head()).contains("its receipt binds tree dddddddddddd"));
    }

    #[test]
    fn a_receipt_that_vouches_for_the_output_lists_each_binary_and_copies_nothing_without_copy_to() {
        let fixture = fixture(&[("alpha", "alpha bytes"), ("beta", "beta bytes")]);
        let lines = fixture.prove(&["alpha", "beta"], None).expect("proved");
        let source = |bin: &str| fixture.source(bin);
        let expected = vec![
            format!("commit={COMMIT}"),
            format!("tree={TREE}"),
            format!("receipt={}", fixture.receipt_file().display()),
            "executor=broker".to_owned(),
            "exception=none".to_owned(),
            "compile.at=2026-11-04T10:00:00.000Z".to_owned(),
            format!("outputs.dirs={}", fixture.dir()),
            lines[7].clone(),
            lines[8].clone(),
            format!("source.alpha={}", source("alpha")),
            format!("bin.alpha={}", source("alpha")),
            format!("sha256.alpha={}", sha256_hex(b"alpha bytes")),
            format!("source.beta={}", source("beta")),
            format!("bin.beta={}", source("beta")),
            format!("sha256.beta={}", sha256_hex(b"beta bytes")),
        ];
        assert_eq!(lines, expected);
        assert!(lines[7].starts_with("outputs.entries=2") && lines[8].starts_with("outputs.digest="), "{lines:?}");
    }

    #[test]
    fn with_copy_to_the_bytes_land_in_a_new_directory_and_the_lines_name_the_copies() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        let dest = fixture.output.parent().expect("parent").join("copies").join("new");
        let lines = fixture.prove(&["alpha"], Some(dest.as_path())).expect("proved");
        assert_eq!(fs::read(dest.join(name_of("alpha"))).expect("copy"), b"alpha bytes");
        assert!(lines.contains(&format!("bin.alpha={}", dest.join(name_of("alpha")).display())), "{lines:?}");
        assert!(lines.iter().any(|line| line.starts_with("source.alpha=") && !line.contains("copies")), "{lines:?}");
    }

    #[test]
    fn a_copy_target_that_is_not_empty_or_lies_in_the_compile_output_is_refused() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        let full = fixture.output.parent().expect("parent").join("full");
        fs::create_dir_all(&full).expect("mkdir");
        fs::write(full.join("leftover"), "x").expect("write");
        assert!(refusal(fixture.prove(&["alpha"], Some(full.as_path()))).contains("is not empty"));
        let inside = fixture.output.join("debug-copy");
        assert!(refusal(fixture.prove(&["alpha"], Some(inside.as_path()))).contains("is inside the compile output"));
        assert!(refusal(fixture.prove(&["alpha"], Some(fixture.output.as_path()))).contains("is inside the compile output"));
    }

    #[test]
    fn output_written_after_the_receipt_is_refused() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        fs::write(fixture.output.join(&fixture.rel).join("stray.rlib"), "later build").expect("write");
        assert!(refusal(fixture.prove(&["alpha"], None)).contains("differs from the census the gate recorded"));
    }

    #[test]
    fn a_binary_that_no_longer_matches_its_row_is_refused_and_a_truncated_census_is_proved_by_rows() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        let file = fixture.output.join(&fixture.rel).join(name_of("alpha"));
        fs::write(&file, "ALPHA BYTES").expect("overwrite");
        fixture.write_receipt(&[("alpha", "alpha bytes")], |receipt| receipt["stages"]["compile"]["outputs"]["truncated"] = json!(true));
        let message = refusal(fixture.prove(&["alpha"], None));
        assert!(message.contains("differs from the gate's record"), "{message}");
        fixture.write_receipt(&[("alpha", "ALPHA BYTES")], |receipt| receipt["stages"]["compile"]["outputs"]["truncated"] = json!(true));
        fs::write(fixture.output.join("unrecorded"), "written after").expect("write");
        assert!(fixture.prove(&["alpha"], None).is_ok(), "rows prove a truncated census");
    }

    #[test]
    fn each_receipt_check_names_what_is_wrong() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        let broken = |edit: fn(&mut Value)| {
            fixture.write_receipt(&[("alpha", "alpha bytes")], edit);
            refusal(fixture.prove(&["alpha"], None))
        };
        assert!(broken(|r| r["schema"] = json!("other/1")).contains("schema is \"other/1\""));
        assert!(broken(|r| r["commit"] = json!("a".repeat(40))).contains("the receipt is for commit aaaaaaaaaaaa"));
        assert!(broken(|r| r["app"] = json!("apps/x")).contains("is for app \"apps/x\""));
        assert!(broken(|r| r["binding"]["tree"] = json!("b".repeat(40))).contains("the receipt binds tree bbbbbbbbbbbb"));
        assert!(broken(|r| r["stages"]["check"]["ok"] = json!(false)).contains("check stage did not pass"));
        assert!(broken(|r| r["stages"]["compile"]["ok"] = json!(false)).contains("compile stage did not pass"));
        assert!(broken(|r| r["stages"]["compile"]["snapshot"]["intactAfter"] = json!(false)).contains("snapshot was not intact"));
        assert!(broken(|r| r["stages"]["compile"]["snapshot"]["tree"] = json!("c".repeat(40))).contains("the compile built tree cccccccccccc"));
        assert!(broken(|r| r["stages"]["compile"]["outputs"] = json!(null)).contains("records no outputs"));
        assert!(broken(|r| r["stages"]["compile"]["outputs"]["binariesOf"] = json!("built-bin-targets/1")).contains("binariesOf \"built-bin-targets/1\""));
        assert!(broken(|r| r["stages"]["compile"]["outputs"]["dirs"] = json!(["relative/dir"])).contains("is not an absolute path"));
        assert!(broken(|r| r["stages"]["compile"]["outputs"]["key"] = json!("0".repeat(64))).contains("compile environment"));
        assert!(broken(|r| r["stages"]["compile"]["outputs"]["binaries"] = json!([])).contains("no per-binary record names"));
        assert!(broken(|r| r["stages"]["compile"]["outputs"]["binaries"][0]["path"] = json!("../escape")).contains("not a plain relative path"));
        assert!(broken(|r| r["stages"]["compile"]["outputs"]["binaries"][0]["path"] = json!("debug/other")).contains("not a plain relative path"));
    }

    #[test]
    fn two_rows_for_one_binary_and_a_missing_receipt_are_refused() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        fixture.write_receipt(&[("alpha", "alpha bytes"), ("alpha", "alpha bytes")], |_| {});
        assert!(refusal(fixture.prove(&["alpha"], None)).contains("more than one per-binary record"));
        fs::remove_file(fixture.receipt_file()).expect("remove");
        let message = refusal(fixture.prove(&["alpha"], None));
        assert!(message.starts_with("no readable gate receipt for HEAD 0123456789ab at "), "{message}");
        assert!(message.ends_with("first"), "{message}");
    }

    #[test]
    fn the_compile_environment_of_this_process_must_be_the_one_the_gate_ran_in() {
        let fixture = fixture(&[("alpha", "alpha bytes")]);
        let options = fixture.options(&["alpha"], None);
        let polluted = vec![("CARGO_BUILD_TARGET".to_owned(), "x86_64-apple-darwin".to_owned())];
        assert!(refusal(prove(&options, &fixture.head, &polluted, OUTPUT_CENSUS_LIMIT)).contains("compile environment"));
        let unrelated = vec![("CARGO_HOME".to_owned(), "/x".to_owned()), ("PATH".to_owned(), "/bin".to_owned()), ("CARGO_NET_RETRY".to_owned(), "3".to_owned())];
        assert!(prove(&options, &fixture.head, &unrelated, OUTPUT_CENSUS_LIMIT).is_ok(), "CARGO_HOME, CARGO_NET_* and PATH are not part of the key");
    }

    #[test]
    fn the_compile_key_is_the_sha256_of_the_sorted_pairs() {
        assert_eq!(compile_key_of(&[]), sha256_hex(b"[]"));
        let env = vec![
            ("RUSTFLAGS".to_owned(), "-C debuginfo=0".to_owned()),
            ("CARGO_PROFILE_DEV_DEBUG".to_owned(), "0".to_owned()),
            ("RUSTC_WRAPPER".to_owned(), "sccache".to_owned()),
            ("RUSTCFLAGS".to_owned(), "not part of it".to_owned()),
            ("CARGO_TARGET_DIR".to_owned(), "/t".to_owned()),
        ];
        let expected = r#"[["CARGO_PROFILE_DEV_DEBUG","0"],["RUSTC_WRAPPER","sccache"],["RUSTFLAGS","-C debuginfo=0"]]"#;
        assert_eq!(compile_key_of(&env), sha256_hex(expected.as_bytes()));
    }

    #[test]
    fn the_census_digests_every_relative_path_and_size_and_notes_a_missing_directory() {
        let root = tempfile::tempdir().expect("tempdir");
        fs::create_dir_all(root.path().join("a").join("b")).expect("mkdir");
        fs::write(root.path().join("a").join("b").join("f"), "123").expect("write");
        fs::write(root.path().join("top"), "12").expect("write");
        let dir = root.path().to_string_lossy().into_owned();
        let census = output_census(&[dir.clone(), dir.clone(), String::new()], OUTPUT_CENSUS_LIMIT);
        let expected = format!("{dir}\0a/b/f\x003\n{dir}\0top\x002");
        assert_eq!((census.entries, census.truncated, census.missing.len()), (2, false, 0));
        assert_eq!(census.digest, sha256_hex(expected.as_bytes()));
        let gone = root.path().join("gone").to_string_lossy().into_owned();
        assert_eq!(output_census(std::slice::from_ref(&gone), OUTPUT_CENSUS_LIMIT).missing, vec![gone]);
        assert!(output_census(&[dir], 1).truncated, "past the limit the census gives up");
    }

    #[test]
    fn the_arguments_are_checked_as_the_script_checked_them() {
        let args = |list: &[&str]| list.iter().map(|arg| (*arg).to_owned()).collect::<Vec<String>>();
        let message = |list: &[&str]| match parse_args(&args(list)) {
            Err(GateError::Refused(message)) => message,
            other => panic!("expected a refusal, got {other:?}"),
        };
        assert!(message(&["--repo", "r"]).starts_with("usage: "));
        assert_eq!(message(&["--repo"]), "--repo needs a value");
        assert_eq!(message(&["--repo", "r", "--bins", ""]), "--bins needs a value");
        assert_eq!(message(&["--repo", "r", "--bins", "a", "--bogus", "x"]), "unknown argument --bogus");
        assert_eq!(message(&["--repo", "r", "--bins", "a/b"]), "binary name \"a/b\" is not a plain file name");
        assert_eq!(message(&["--repo", "r", "--bins", "a,a"]), "a binary is named twice");
        let options = parse_args(&args(&["--repo", "r", "--bins", "a,b,,c", "--copy-to", "d"])).expect("parsed");
        assert_eq!(options, Options { repo: "r".to_owned(), bins: vec!["a".to_owned(), "b".to_owned(), "c".to_owned()], copy_to: Some("d".to_owned()) });
    }

    #[test]
    fn a_refusal_exits_2_with_the_reason_on_stderr_and_a_pass_prints_key_value_lines() {
        let refused = run_with(&["--repo".to_owned()], &[]);
        assert_eq!((refused.code, refused.stdout.as_str(), refused.stderr.as_str()), (2, "", "refused: --repo needs a value\n"));
    }

    #[test]
    fn a_checkout_that_is_not_a_repository_is_refused_naming_git() {
        let root = tempfile::tempdir().expect("tempdir");
        let message = refusal(git_head(root.path()).map(|_| Vec::new()));
        assert!(message.starts_with("git could not name HEAD of "), "{message}");
    }
}
