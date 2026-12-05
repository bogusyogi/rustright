//! Local build, test and publish grant.
//!
//! A `.rustright-local-build.json` at the repository root with `"allow": "build-test-publish"` and a string
//! `repository` lifts the GitHub-Actions-only rule for every local toolchain call in that repository, but only
//! when `repository` equals (ignoring case) the owner/repository that the checkout's `origin` points at, so a
//! copied file grants nothing elsewhere. Like the RightKit checks, it reads the file on disk and does not ask
//! whether the file is committed.

use std::fs;
use std::path::Path;

use serde_json::Value;

use crate::gitconfig::{is_origin_section, is_ws, resolve_in, strip_prefix_ci};
use crate::paths::join;

pub const LOCAL_BUILD_FILE: &str = ".rustright-local-build.json";
// legacy RightKit spelling: removed by task L-1
const LEGACY_LOCAL_BUILD_FILE: &str = ".rightkit-local-build.json";
const LOCAL_BUILD_ALLOW: &str = "build-test-publish";

/// What a valid local-build grant covers (`allow: "build-test-publish"`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct LocalBuildGrant {
    pub build: bool,
    pub test: bool,
    pub publish: bool,
}

/// The receipt reason recorded when a grant admits a request the host's CI-only rule would refuse.
pub const ADMITTED_BY_LOCAL_BUILD_GRANT: &str = "local-build-grant";

/// The grant file's text: the RustRight spelling when that file exists (whatever it holds), else the legacy RightKit spelling.
fn grant_text(root: &str) -> Option<String> {
    match fs::read_to_string(join(&[root, LOCAL_BUILD_FILE])) {
        Ok(text) => Some(text),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => fs::read_to_string(join(&[root, LEGACY_LOCAL_BUILD_FILE])).ok(),
        Err(_) => None,
    }
}

/// The valid local-build grant in `root`, if any (same validation as [`local_build_allowed`]).
pub fn local_build_grant(root: Option<&str>) -> Option<LocalBuildGrant> {
    let root = root.filter(|root| !root.is_empty())?;
    let text = grant_text(root)?;
    let grant = serde_json::from_str::<Value>(&text).ok()?;
    if grant.get("allow").and_then(Value::as_str) != Some(LOCAL_BUILD_ALLOW) {
        return None;
    }
    let repository = grant.get("repository").and_then(Value::as_str)?;
    let origin = origin_url(root);
    if !origin.as_deref().and_then(github_repository)?.eq_ignore_ascii_case(repository) {
        return None;
    }
    Some(LocalBuildGrant { build: true, test: true, publish: true })
}

/// Whether `root` holds a local-build grant for the repository its `origin` names.
pub fn local_build_allowed(root: Option<&str>) -> bool {
    local_build_grant(root).is_some()
}

impl LocalBuildGrant {
    /// Whether the grant covers the Cargo command `argv`: publish-type commands (`publish`, `package`) need
    /// `publish`; test-type commands need `test`; every other compiling command needs `build`. A release build
    /// (see [`crate::build_rules::non_dev_profile`] with no allowed profiles beyond the defaults) additionally
    /// needs `publish`.
    pub fn covers(&self, argv: &[String]) -> bool {
        let Some(subcommand) = crate::build_rules::cargo_subcommand(argv) else {
            return false;
        };
        let by_command = match subcommand {
            "publish" | "package" => self.publish,
            "test" | "nextest" | "bench" => self.test,
            _ => self.build,
        };
        by_command && (crate::build_rules::non_dev_profile(argv, &[]).is_none() || self.publish)
    }
}

/// The `url` of `[remote "origin"]` in the checkout's git config. A `.git` file (worktree or submodule)
/// is followed to its git directory and that directory's `commondir`.
fn origin_url(root: &str) -> Option<String> {
    let entry = join(&[root, ".git"]);
    let mut git_dir = entry.clone();
    if !fs::metadata(&entry).ok()?.is_dir() {
        let pointer_text = fs::read_to_string(&entry).ok()?;
        let pointer = pointer_text.lines().filter_map(|line| line.strip_prefix("gitdir:")).map(str::trim).find(|value| !value.is_empty())?;
        git_dir = resolve_in(root, pointer);
    }
    let commondir = join(&[&git_dir, "commondir"]);
    if Path::new(&commondir).exists() {
        let common = fs::read_to_string(&commondir).ok()?;
        git_dir = resolve_in(&git_dir, common.trim());
    }
    let config = fs::read_to_string(join(&[&git_dir, "config"])).ok()?;
    let mut in_origin = false;
    for raw in config.lines() {
        let line = raw.trim();
        if line.starts_with('[') {
            in_origin = is_origin_section(line);
            continue;
        }
        if !in_origin {
            continue;
        }
        let Some(rest) = strip_prefix_ci(line, "url") else {
            continue;
        };
        let rest = rest.trim_start_matches(is_ws);
        if let Some(value) = rest.strip_prefix('=') {
            let value = value.trim();
            if !value.is_empty() {
                return Some(value.to_owned());
            }
        }
    }
    None
}

/// `/github\.com[:/]([^/]+\/[^/.]+?)(?:\.git)?\/?$/i`: the `owner/repository` a GitHub URL names.
pub(crate) fn github_repository(url: &str) -> Option<&str> {
    let lower = url.to_ascii_lowercase();
    let mut from = 0;
    while let Some(found) = lower[from..].find("github.com") {
        let start = from + found + "github.com".len();
        from = from + found + 1;
        if !matches!(url.as_bytes().get(start), Some(b':' | b'/')) {
            continue;
        }
        let mut tail = &url[start + 1..];
        tail = tail.strip_suffix('/').unwrap_or(tail);
        if let Some(stem) = tail.len().checked_sub(4).and_then(|cut| tail.get(cut..).filter(|end| end.eq_ignore_ascii_case(".git")).map(|_| &tail[..cut])) {
            tail = stem;
        }
        let Some((owner, name)) = tail.split_once('/') else {
            continue;
        };
        if owner.is_empty() || name.is_empty() || name.contains(['/', '.']) {
            continue;
        }
        return Some(tail);
    }
    None
}
