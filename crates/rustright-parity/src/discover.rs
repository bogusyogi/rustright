//! Discovers the Cargo workspaces the parity suite builds by scanning a root
//! directory, so no hand-maintained app list is needed.
//!
//! Rules:
//!
//! - The walk never follows symlinks, reads at most [`MAX_DEPTH`] directory levels
//!   and at most [`MAX_ENTRIES`] entries, and skips the directories named by
//!   `dir_skip_reason`. Every skip is reported. Hitting the entry bound is an
//!   error, because an incomplete inventory would be a false clean.
//! - A discovered app is a root Cargo workspace: a manifest with `[workspace]`, or
//!   a `[package]` manifest that no other workspace lists as a member. Member
//!   globs and `exclude` are resolved like Cargo does for literal paths, `*` inside
//!   one path component, and trailing `/*`. Other glob forms are an error.
//! - Each app must sit in a git repository, and its `Cargo.toml` must be committed
//!   at `HEAD`, because the lab builds clean checkouts of `HEAD`.
//! - `parity/overrides.json` (schema `rustright.parity.overrides.v1`) excludes apps
//!   or paths with a reason, sets build args, and adds untracked build inputs.
//!   A path names a directory relative to the scan root and covers everything
//!   below it.

use crate::apps::{validate_app, AppSpec};
use rustright_config::strip_bom;
use rustright_core::{RkError, RkResult};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;
use std::fs;
use std::path::{Component, Path, PathBuf};
use std::process::Command;

/// Schema string of an overrides file.
pub const OVERRIDES_SCHEMA: &str = "rustright.parity.overrides.v1";
/// Deepest directory level the walk reads. Root children are level 1.
pub const MAX_DEPTH: usize = 8;
/// Most directory entries the walk visits before it fails.
pub const MAX_ENTRIES: usize = 250_000;

const MANIFEST: &str = "Cargo.toml";
const MEMBER_REASON: &str = "member of workspace";

/// Root scanned when `--root` is not given.
pub fn default_root() -> PathBuf {
    #[cfg(windows)]
    {
        PathBuf::from(r"D:\Claude")
    }
    #[cfg(not(windows))]
    {
        PathBuf::from("/Volumes/D/claude")
    }
}

/// Build arguments used when an app has no override.
pub fn default_args() -> Vec<String> {
    vec!["build".to_string(), "--locked".to_string()]
}

/// One entry of the overrides file. `name` or `path` selects the app or the
/// directory the entry applies to. Exactly one of them is set.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct OverrideEntry {
    /// App name the entry applies to.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    /// Directory relative to the scan root (`/` separators). Covers everything below it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<String>,
    /// Leave the app or subtree out of the suite. Requires `reason`.
    #[serde(default)]
    pub exclude: bool,
    /// Why the entry exists. Required for `exclude`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    /// Replaces the build arguments of the matched app.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub args: Option<Vec<String>>,
    /// Untracked build inputs copied from the live repo into the lab clone.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub copy_untracked: Option<Vec<String>>,
}

/// Parsed and validated overrides. The default value has no entries.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
pub struct Overrides {
    pub entries: Vec<OverrideEntry>,
}

#[derive(Deserialize)]
struct OverridesFile {
    schema: String,
    #[serde(default)]
    overrides: Vec<OverrideEntry>,
}

/// Parses an overrides file body and validates every entry.
pub fn parse_overrides(text: &str) -> RkResult<Overrides> {
    let file: OverridesFile = serde_json::from_str(strip_bom(text)).map_err(|error| RkError::new(format!("invalid overrides file: {error}")))?;
    if file.schema != OVERRIDES_SCHEMA {
        return Err(RkError::new(format!("overrides file schema must be {OVERRIDES_SCHEMA}")));
    }
    let mut entries = Vec::with_capacity(file.overrides.len());
    for mut entry in file.overrides {
        validate_entry(&mut entry)?;
        entries.push(entry);
    }
    Ok(Overrides { entries })
}

/// Reads and validates an overrides file.
pub fn load_overrides(path: &Path) -> RkResult<Overrides> {
    let text = fs::read_to_string(path).map_err(|error| RkError::new(format!("cannot read overrides file {}: {error}", path.display())))?;
    parse_overrides(&text)
}

fn validate_entry(entry: &mut OverrideEntry) -> RkResult<()> {
    match (&entry.name, &entry.path) {
        (Some(name), None) if !name.is_empty() => {}
        (None, Some(path)) => entry.path = Some(normalize_rel(path)?),
        _ => return Err(RkError::new("an override needs exactly one of a non-empty name or a path")),
    }
    if entry.exclude {
        if entry.reason.as_deref().is_none_or(|reason| reason.trim().is_empty()) {
            return Err(RkError::new("an excluded override needs a reason"));
        }
        if entry.args.is_some() || entry.copy_untracked.is_some() {
            return Err(RkError::new("an excluded override takes no args or copyUntracked"));
        }
    } else if entry.args.is_none() && entry.copy_untracked.is_none() {
        return Err(RkError::new("an override must exclude, set args, or set copyUntracked"));
    }
    if let Some(args) = &entry.args {
        if args.is_empty() {
            return Err(RkError::new("override args must not be empty"));
        }
    }
    if let Some(copy) = &entry.copy_untracked {
        for relative in copy {
            if relative.is_empty() || Path::new(relative).is_absolute() || relative.split(['/', '\\']).any(|part| part == "..") {
                return Err(RkError::new(format!("copyUntracked entry must be a relative path inside the repo: {relative:?}")));
            }
        }
    }
    Ok(())
}

/// Normalizes an override path to a `/`-separated relative directory. A trailing
/// `/*` is accepted and means the same as the directory itself.
fn normalize_rel(raw: &str) -> RkResult<String> {
    let unified = raw.trim().replace('\\', "/");
    let mut text = unified.as_str();
    while let Some(rest) = text.strip_prefix("./") {
        text = rest;
    }
    let text = text.trim_end_matches('/');
    let text = text.strip_suffix("/*").unwrap_or(text).trim_end_matches('/');
    let bad = text.is_empty() || text.starts_with('/') || text.contains(':') || text.split('/').any(|part| part.is_empty() || part == "." || part == "..");
    if bad {
        return Err(RkError::new(format!("override path must name a directory below the scan root: {raw:?}")));
    }
    Ok(text.to_string())
}

/// True when `rel` is `prefix` or lies below it. Both use `/` separators.
fn path_covers(prefix: &str, rel: &str) -> bool {
    rel == prefix || rel.strip_prefix(prefix).is_some_and(|rest| rest.starts_with('/'))
}

/// An app or subtree the inventory leaves out, with the reason.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Excluded {
    /// App name, when the exclusion names an app. `None` for a pruned subtree.
    pub name: Option<String>,
    /// Directory relative to the scan root.
    pub path: String,
    pub reason: String,
}

/// A directory or manifest the walk or the app rules did not use.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Skipped {
    /// Directory relative to the scan root.
    pub path: String,
    pub reason: String,
}

/// The result of a scan.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Discovery {
    pub root: PathBuf,
    /// Apps to build, sorted by name.
    pub apps: Vec<AppSpec>,
    pub excluded: Vec<Excluded>,
    pub skipped: Vec<Skipped>,
    /// Overrides that matched nothing. A stale entry is reported, never ignored.
    pub unused_overrides: Vec<String>,
    pub entries_visited: usize,
    pub manifests_found: usize,
}

/// Scans `root` and returns the apps to build. See the module docs for the rules.
pub fn discover_apps(root: &Path, overrides: &Overrides) -> RkResult<Vec<AppSpec>> {
    Ok(discover(root, overrides)?.apps)
}

/// Scans `root` and returns the full inventory, including exclusions and skips.
pub fn discover(root: &Path, overrides: &Overrides) -> RkResult<Discovery> {
    let root = absolute(root)?;
    if !root.is_dir() {
        return Err(RkError::new(format!("discovery root is not a directory: {}", root.display())));
    }
    let mut used = vec![false; overrides.entries.len()];
    let mut scan = Scan::default();
    scan_tree(&root, overrides, &mut used, &mut scan)?;

    let manifests = scan.manifests.iter().map(|(dir, rel)| parse_manifest(dir, rel)).collect::<RkResult<Vec<_>>>()?;
    let claims = member_claims(&manifests)?;

    let mut skipped = scan.skipped;
    let mut pending = Vec::new();
    for manifest in &manifests {
        let owner = claims.iter().find(|(member, workspace)| member == &manifest.dir && workspace != &manifest.dir).map(|(_, workspace)| workspace);
        if let Some(owner) = owner {
            skipped.push(Skipped { path: manifest.rel.clone(), reason: format!("{MEMBER_REASON} {}", rel_string(&root, owner)) });
            continue;
        }
        if !manifest.is_package && manifest.workspace.is_none() {
            skipped.push(Skipped { path: manifest.rel.clone(), reason: "manifest has neither [package] nor [workspace]".into() });
            continue;
        }
        match git_location(&manifest.dir)? {
            Err(reason) => skipped.push(Skipped { path: manifest.rel.clone(), reason }),
            Ok((repo, workspace)) => pending.push(Pending { rel: manifest.rel.clone(), repo, workspace }),
        }
    }

    let names: Vec<String> = pending.iter().map(|app| slug_name(&app.repo, &app.workspace)).collect();
    let mut owners: BTreeMap<&str, &str> = BTreeMap::new();
    for (app, name) in pending.iter().zip(&names) {
        if let Some(other) = owners.insert(name.as_str(), app.rel.as_str()) {
            return Err(RkError::new(format!("app name {name} is derived from both {other} and {}; rename one repo", app.rel)));
        }
    }

    let mut apps = Vec::new();
    let mut excluded = scan.excluded;
    for (app, name) in pending.into_iter().zip(names) {
        let mut spec = AppSpec { name: name.clone(), repo: app.repo, workspace: app.workspace, args: default_args(), pinned_head: None, copy_untracked: Vec::new() };
        validate_app(&spec)?;
        let mut exclusion = None;
        for (index, entry) in overrides.entries.iter().enumerate() {
            if !entry_matches(entry, &name, &app.rel) {
                continue;
            }
            used[index] = true;
            if entry.exclude && exclusion.is_none() {
                exclusion = entry.reason.clone();
            }
            if let Some(args) = &entry.args {
                spec.args = args.clone();
            }
            if let Some(copy) = &entry.copy_untracked {
                spec.copy_untracked = copy.clone();
            }
        }
        match exclusion {
            Some(reason) => excluded.push(Excluded { name: Some(name), path: app.rel, reason }),
            None => apps.push(spec),
        }
    }

    apps.sort_by(|a, b| a.name.cmp(&b.name));
    excluded.sort_by(|a, b| a.path.cmp(&b.path));
    skipped.sort_by(|a, b| a.path.cmp(&b.path));
    let unused_overrides = overrides
        .entries
        .iter()
        .zip(&used)
        .filter(|(_, used)| !**used)
        .map(|(entry, _)| {
            let key = match (&entry.name, &entry.path) {
                (Some(name), _) => format!("name {name}"),
                (None, Some(path)) => format!("path {path}"),
                (None, None) => "no key".to_string(),
            };
            format!("{key} (matched nothing)")
        })
        .collect();

    Ok(Discovery { root, apps, excluded, skipped, unused_overrides, entries_visited: scan.entries, manifests_found: manifests.len() })
}

fn entry_matches(entry: &OverrideEntry, name: &str, rel: &str) -> bool {
    entry.name.as_deref() == Some(name) || entry.path.as_deref().is_some_and(|path| path_covers(path, rel))
}

/// A workspace candidate whose git location is not yet resolved into an app.
struct Pending {
    rel: String,
    repo: PathBuf,
    workspace: String,
}

#[derive(Default)]
struct Scan {
    entries: usize,
    /// Directory holding each `Cargo.toml`, and its path relative to the root.
    manifests: Vec<(PathBuf, String)>,
    skipped: Vec<Skipped>,
    excluded: Vec<Excluded>,
}

/// Iterative walk. Directories are visited in no particular order; the result is sorted later.
fn scan_tree(root: &Path, overrides: &Overrides, used: &mut [bool], scan: &mut Scan) -> RkResult<()> {
    let mut stack = vec![(root.to_path_buf(), ".".to_string(), 0usize)];
    while let Some((dir, rel, depth)) = stack.pop() {
        let entries = match fs::read_dir(&dir) {
            Ok(entries) => entries,
            Err(error) if depth == 0 => {
                return Err(RkError::new(format!("cannot read {}: {error}", dir.display())));
            }
            Err(error) => {
                scan.skipped.push(Skipped { path: rel, reason: format!("unreadable: {error}") });
                continue;
            }
        };
        for entry in entries {
            let entry = entry.map_err(|error| RkError::new(format!("cannot list {}: {error}", dir.display())))?;
            scan.entries += 1;
            if scan.entries > MAX_ENTRIES {
                return Err(RkError::new(format!("discovery visited more than {MAX_ENTRIES} entries under {}; narrow --root", root.display())));
            }
            let name = entry.file_name().to_string_lossy().into_owned();
            let child_rel = if rel == "." { name.clone() } else { format!("{rel}/{name}") };
            let file_type = entry.file_type().map_err(|error| RkError::new(format!("cannot stat {child_rel}: {error}")))?;
            if file_type.is_symlink() {
                scan.skipped.push(Skipped { path: child_rel, reason: "symlink not followed".into() });
            } else if file_type.is_dir() {
                if let Some(reason) = dir_skip_reason(&name) {
                    scan.skipped.push(Skipped { path: child_rel, reason: reason.into() });
                    continue;
                }
                if let Some(index) = overrides.entries.iter().position(|entry| entry.exclude && entry.path.as_deref().is_some_and(|path| path_covers(path, &child_rel))) {
                    used[index] = true;
                    let reason = overrides.entries[index].reason.clone().unwrap_or_default();
                    scan.excluded.push(Excluded { name: None, path: child_rel, reason });
                    continue;
                }
                if depth + 1 > MAX_DEPTH {
                    scan.skipped.push(Skipped { path: child_rel, reason: format!("beyond depth limit {MAX_DEPTH}") });
                    continue;
                }
                stack.push((entry.path(), child_rel, depth + 1));
            } else if file_type.is_file() && name == MANIFEST {
                scan.manifests.push((dir.clone(), rel.clone()));
            }
        }
    }
    Ok(())
}

/// Why a directory is skipped by name, or `None` when the walk may enter it.
fn dir_skip_reason(name: &str) -> Option<&'static str> {
    match name {
        ".git" => Some(".git directory"),
        "node_modules" => Some("node_modules"),
        "target" => Some("build output (target)"),
        "archive" => Some("archive directory"),
        "vendor" | "vendored" => Some("vendored sources"),
        ".rustright-lab" => Some("parity lab root"),
        // `.rustright` is the broker's data root and `.rightkit-managed` RightKit's gate root (managed-roots contract), so both prefixes stay.
        _ if name.starts_with(".rightkit-") || name == ".rustright" => Some("broker scratch directory"),
        _ if name.starts_with('.') => Some("hidden directory"),
        _ => None,
    }
}

#[derive(Deserialize)]
struct RawManifest {
    package: Option<toml::Value>,
    workspace: Option<RawWorkspace>,
}

#[derive(Deserialize, Default)]
struct RawWorkspace {
    #[serde(default)]
    members: Vec<String>,
    #[serde(default)]
    exclude: Vec<String>,
}

struct Manifest {
    dir: PathBuf,
    rel: String,
    is_package: bool,
    workspace: Option<RawWorkspace>,
}

fn parse_manifest(dir: &Path, rel: &str) -> RkResult<Manifest> {
    let path = dir.join(MANIFEST);
    let text = fs::read_to_string(&path).map_err(|error| RkError::new(format!("cannot read {}: {error}", path.display())))?;
    let raw: RawManifest = toml::from_str(strip_bom(&text)).map_err(|error| RkError::new(format!("cannot parse {}: {error}", path.display())))?;
    Ok(Manifest { dir: dir.to_path_buf(), rel: rel.to_string(), is_package: raw.package.is_some(), workspace: raw.workspace })
}

/// Pairs `(member directory, workspace directory)` for every workspace member,
/// including a root package that is its own member.
fn member_claims(manifests: &[Manifest]) -> RkResult<Vec<(PathBuf, PathBuf)>> {
    let mut claims = Vec::new();
    for manifest in manifests {
        let Some(workspace) = &manifest.workspace else { continue };
        let mut excluded = BTreeSet::new();
        for pattern in &workspace.exclude {
            excluded.extend(resolve_member(&manifest.dir, pattern)?);
        }
        let mut members = BTreeSet::new();
        if manifest.is_package {
            members.insert(manifest.dir.clone());
        }
        for pattern in &workspace.members {
            for dir in resolve_member(&manifest.dir, pattern)? {
                if !excluded.contains(&dir) {
                    members.insert(dir);
                }
            }
        }
        claims.extend(members.into_iter().map(|member| (member, manifest.dir.clone())));
    }
    Ok(claims)
}

/// Resolves one `members` or `exclude` entry to existing directories.
fn resolve_member(base: &Path, pattern: &str) -> RkResult<Vec<PathBuf>> {
    if pattern.contains("**") || pattern.contains(['?', '[', ']', '{', '}']) {
        return Err(RkError::new(format!("unsupported workspace member pattern {pattern:?} under {}", base.display())));
    }
    let mut current = vec![base.to_path_buf()];
    for segment in pattern.split(['/', '\\']).filter(|part| !part.is_empty() && *part != ".") {
        let mut next = Vec::new();
        for dir in &current {
            if segment.contains('*') {
                if let Ok(entries) = fs::read_dir(dir) {
                    for entry in entries.flatten() {
                        let is_dir = entry.file_type().is_ok_and(|kind| kind.is_dir());
                        if is_dir && wildcard_match(segment, &entry.file_name().to_string_lossy()) {
                            next.push(entry.path());
                        }
                    }
                }
            } else {
                next.push(dir.join(segment));
            }
        }
        current = next;
    }
    Ok(current.iter().map(|path| normalize(path)).filter(|path| path.is_dir()).collect())
}

/// Matches `text` against a pattern whose only wildcard is `*`.
fn wildcard_match(pattern: &str, text: &str) -> bool {
    fn go(pattern: &[u8], text: &[u8]) -> bool {
        match pattern.split_first() {
            None => text.is_empty(),
            Some((b'*', rest)) => (0..=text.len()).any(|skip| go(rest, &text[skip..])),
            Some((byte, rest)) => text.first() == Some(byte) && go(rest, &text[1..]),
        }
    }
    go(pattern.as_bytes(), text.as_bytes())
}

/// Resolves a candidate's repo root and workspace path, or the reason it is not an app.
fn git_location(dir: &Path) -> RkResult<Result<(PathBuf, String), String>> {
    let (inside, top, stderr) = git(dir, &["rev-parse", "--show-toplevel"])?;
    if !inside {
        let detail = if stderr.is_empty() { "git rev-parse failed".to_string() } else { stderr };
        return Ok(Err(format!("not inside a git repository: {detail}")));
    }
    let repo = PathBuf::from(top);
    let Some(relative) = relative_to(&repo, dir) else {
        return Ok(Err(format!("cannot relate directory to repository {}", repo.display())));
    };
    let workspace = join_rel(&relative);
    let manifest_in_repo = if workspace == "." { MANIFEST.to_string() } else { format!("{workspace}/{MANIFEST}") };
    let (committed, _, _) = git(&repo, &["cat-file", "-e", &format!("HEAD:{manifest_in_repo}")])?;
    if !committed {
        return Ok(Err(format!("{manifest_in_repo} is not committed at HEAD; the lab builds committed trees")));
    }
    Ok(Ok((repo, workspace)))
}

/// Runs git in `dir`. Returns (success, trimmed stdout, trimmed stderr).
fn git(dir: &Path, args: &[&str]) -> RkResult<(bool, String, String)> {
    let mut command = Command::new("git");
    command.arg("-C").arg(dir).args(args);
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| RkError::new(format!("cannot run git: {error}")))?;
    Ok((output.status.success(), String::from_utf8_lossy(&output.stdout).trim().to_string(), String::from_utf8_lossy(&output.stderr).trim().to_string()))
}

/// App name: the repo directory name, plus the workspace path when it is not `.`.
fn slug_name(repo: &Path, workspace: &str) -> String {
    let repo_name = repo.file_name().map(|name| name.to_string_lossy().into_owned()).unwrap_or_default();
    let mut name = slug(&repo_name);
    if workspace != "." {
        let part = slug(workspace);
        if !part.is_empty() {
            name = if name.is_empty() { part } else { format!("{name}-{part}") };
        }
    }
    name
}

/// Lowercase ASCII alphanumerics; every other run of characters becomes one `-`.
fn slug(text: &str) -> String {
    let mut out = String::new();
    for ch in text.chars() {
        if ch.is_ascii_alphanumeric() {
            out.push(ch.to_ascii_lowercase());
        } else if !out.is_empty() && !out.ends_with('-') {
            out.push('-');
        }
    }
    out.trim_end_matches('-').to_string()
}

/// `path` relative to `base`, comparing canonical forms when the plain prefix does not match.
fn relative_to(base: &Path, path: &Path) -> Option<PathBuf> {
    if let Ok(relative) = path.strip_prefix(base) {
        return Some(relative.to_path_buf());
    }
    let base = fs::canonicalize(base).ok()?;
    let path = fs::canonicalize(path).ok()?;
    path.strip_prefix(&base).ok().map(Path::to_path_buf)
}

/// Joins path components with `/`; the empty path is `.`.
fn join_rel(relative: &Path) -> String {
    let parts: Vec<String> = relative
        .components()
        .filter_map(|part| match part {
            Component::Normal(name) => Some(name.to_string_lossy().into_owned()),
            _ => None,
        })
        .collect();
    if parts.is_empty() {
        ".".to_string()
    } else {
        parts.join("/")
    }
}

fn rel_string(root: &Path, path: &Path) -> String {
    relative_to(root, path).map(|relative| join_rel(&relative)).unwrap_or_else(|| path.display().to_string())
}

/// Lexical normalization: drops `.`, resolves `..`, keeps the root and prefix.
fn normalize(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for component in path.components() {
        match component {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

fn absolute(path: &Path) -> RkResult<PathBuf> {
    if path.is_absolute() {
        return Ok(normalize(path));
    }
    let cwd = std::env::current_dir().map_err(|error| RkError::new(format!("cannot read the working directory: {error}")))?;
    Ok(normalize(&cwd.join(path)))
}

/// Skips that are expected in a workspace tree and are summarized rather than listed.
fn is_routine_skip(reason: &str) -> bool {
    reason.starts_with("hidden directory")
        || reason.starts_with(".git directory")
        || reason.starts_with("node_modules")
        || reason.starts_with("build output")
        || reason.starts_with("archive directory")
        || reason.starts_with("vendored sources")
        || reason.starts_with("parity lab root")
        || reason.starts_with("broker scratch")
        || reason.starts_with("beyond depth limit")
}

/// Human-readable inventory. Workspace-member skips are counted, not listed.
pub fn render_text(discovery: &Discovery) -> String {
    let mut out = String::new();
    let _ = writeln!(out, "root: {}", discovery.root.display());
    let _ = writeln!(out, "apps ({}):", discovery.apps.len());
    for app in &discovery.apps {
        let _ = writeln!(out, "  {}  repo={}  workspace={}  args={}", app.name, app.repo.display(), app.workspace, app.args.join(" "));
        if !app.copy_untracked.is_empty() {
            let _ = writeln!(out, "      copyUntracked: {}", app.copy_untracked.join(", "));
        }
    }
    let _ = writeln!(out, "excluded ({}):", discovery.excluded.len());
    for item in &discovery.excluded {
        let label = item.name.as_deref().unwrap_or("(subtree)");
        let _ = writeln!(out, "  {label}  path={}  reason: {}", item.path, item.reason);
    }
    let members = discovery.skipped.iter().filter(|item| item.reason.starts_with(MEMBER_REASON)).count();
    let routine = discovery.skipped.iter().filter(|item| is_routine_skip(&item.reason)).count();
    let _ = writeln!(out, "skipped: {members} workspace members, {routine} routine (hidden, build output, archive, depth), {} need a look:", discovery.skipped.len() - members - routine);
    for item in discovery.skipped.iter().filter(|item| !item.reason.starts_with(MEMBER_REASON) && !is_routine_skip(&item.reason)) {
        let _ = writeln!(out, "  {}: {}", item.path, item.reason);
    }
    if !discovery.unused_overrides.is_empty() {
        let _ = writeln!(out, "unused overrides ({}):", discovery.unused_overrides.len());
        for item in &discovery.unused_overrides {
            let _ = writeln!(out, "  {item}");
        }
    }
    let _ = writeln!(out, "walk: {} entries visited, {} manifests", discovery.entries_visited, discovery.manifests_found);
    out
}
