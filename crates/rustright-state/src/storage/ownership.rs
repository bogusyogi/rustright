//! Repository ownership findings.
//!
//! Flags directories inside a repository that exceed the threshold, unless the
//! directory is an ignored managed path. Unmanaged symlinks are never followed.

use super::{inside, io_at, OWNERSHIP_THRESHOLD_BYTES};
use rustright_core::RkResult;
use serde::Serialize;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

pub const OWNERSHIP_REASON: &str = "repository-directory-exceeds-5GB-outside-ignored-managed-path";

#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct OwnershipFinding {
    pub path: PathBuf,
    pub bytes: u64,
    pub reason: &'static str,
}

/// Default `ignored`: `git -C <app> check-ignore --no-index -q -- <rel>`.
/// Exit 0 means ignored; a non-zero exit or a spawn failure means not ignored.
pub fn git_check_ignored(app_root: &Path, path: &Path) -> bool {
    let relative = path.strip_prefix(app_root).unwrap_or(path);
    let mut git = Command::new("git");
    git.arg("-C").arg(app_root).args(["check-ignore", "--no-index", "-q", "--"]).arg(relative);
    rustright_core::spawn::windowless(&mut git);
    git.status().map(|status| status.success()).unwrap_or(false)
}

/// Ownership findings. `ignored` decides whether a managed path is
/// excluded; the default asks git.
pub fn ownership_storage_findings(app_root: &Path, managed_root: &Path, threshold_bytes: u64, ignored: &dyn Fn(&Path) -> bool) -> RkResult<Vec<OwnershipFinding>> {
    let mut findings = Vec::new();
    walk(app_root, managed_root, threshold_bytes, ignored, &mut findings)?;
    Ok(findings)
}

/// Convenience with the defaults: 5 GB threshold and the git-backed `ignored`.
pub fn ownership_storage_findings_default(app_root: &Path, managed_root: &Path) -> RkResult<Vec<OwnershipFinding>> {
    ownership_storage_findings(app_root, managed_root, OWNERSHIP_THRESHOLD_BYTES, &|path| git_check_ignored(app_root, path))
}

fn walk(path: &Path, managed_root: &Path, threshold: u64, ignored: &dyn Fn(&Path) -> bool, findings: &mut Vec<OwnershipFinding>) -> RkResult<u64> {
    let mut total = 0u64;
    for entry in fs::read_dir(path).map_err(|e| io_at(path, e))? {
        let entry = entry.map_err(|e| io_at(path, e))?;
        let name = entry.file_name();
        if name == ".git" {
            continue;
        }
        let child = path.join(&name);
        let stat = fs::symlink_metadata(&child).map_err(|e| io_at(&child, e))?;
        if stat.file_type().is_symlink() {
            // Symlinks are never scanned, managed or not. Ignored managed
            // links are skipped and unmanaged ones are left alone.
            continue;
        }
        if !stat.is_dir() {
            total += stat.len();
            continue;
        }
        let real = fs::canonicalize(&child).map_err(|e| io_at(&child, e))?;
        if inside(&real, managed_root) && ignored(&child) {
            continue;
        }
        let bytes = walk(&child, managed_root, threshold, ignored, findings)?;
        total += bytes;
        if bytes > threshold {
            findings.push(OwnershipFinding { path: child, bytes, reason: OWNERSHIP_REASON });
        }
    }
    Ok(total)
}
