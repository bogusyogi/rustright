//! Retention for the control root: collects unused legacy `runtime-<digest>` directories (issue #63).
//!
//! The live layout is fixed (Adrian, 2026-10-17: no new id, no new folder): `runtime`,
//! `runtime.previous` (the rollback target) and `runtime.next` (a staged candidate) are NEVER
//! collected, and `runtime.failed` is left alone too. Only `runtime-*` names are legacy
//! `runtime-<digest>` directories from before the fixed layout, and those are collectable when
//! not in use: a directory is kept when it is the target of a surviving `runtime-current` link, when the
//! caller names it as in use (the running broker's own runtime, a pending cutover), when it is
//! younger than `min_age_ms`, or, while the fixed layout is not yet live, when it is among the
//! `keep_newest` most recently modified. Anything else is renamed to a `.rk-sweep-*` name and then
//! deleted, so a locked tree fails whole and is retried on a later pass. Never fails: an
//! unreadable root reports zero.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::time::UNIX_EPOCH;

/// Prefix of the legacy `runtime-<digest>` directories.
pub const RUNTIME_PREFIX: &str = "runtime-";
/// The legacy selection link. Its target is in use until the cutover that migrates off it.
const CURRENT_LINK: &str = "runtime-current";
/// The fixed live runtime, never collected.
pub const LIVE_DIR: &str = "runtime";
/// The rollback target, never collected.
pub const PREVIOUS_DIR: &str = "runtime.previous";
/// A staged candidate, never collected.
pub const NEXT_DIR: &str = "runtime.next";
/// Names that are never candidates, whatever the policy says.
const PROTECTED: [&str; 3] = [LIVE_DIR, PREVIOUS_DIR, NEXT_DIR];
const DOOMED_PREFIX: &str = ".rk-sweep-";
pub const DEFAULT_KEEP_NEWEST: usize = 2;
pub const DEFAULT_MIN_AGE_MS: u64 = 24 * 3_600_000;

#[derive(Debug, Clone)]
pub struct RuntimeRetention {
    pub now_ms: u64,
    pub min_age_ms: u64,
    pub keep_newest: usize,
    /// Runtime directories that are in use (compared by directory name and by canonical path).
    pub in_use: Vec<PathBuf>,
    /// The runtime root, when it is apart from the control root: it holds the fixed `runtime`, `runtime.previous`,
    /// `runtime.next` and `runtime.failed`, none of which is ever collected. Its live `runtime` is what ends the
    /// legacy layout's newest-N guard. Nothing in it is a candidate.
    pub runtime_root: Option<PathBuf>,
}

impl RuntimeRetention {
    pub fn new(now_ms: u64) -> Self {
        Self { now_ms, min_age_ms: DEFAULT_MIN_AGE_MS, keep_newest: DEFAULT_KEEP_NEWEST, in_use: Vec::new(), runtime_root: None }
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct RuntimeCollection {
    pub removed: Vec<String>,
    pub kept: Vec<String>,
    pub skipped: usize,
}

fn mtime_ms(path: &Path) -> u64 {
    fs::symlink_metadata(path)
        .and_then(|meta| meta.modified())
        .ok()
        .and_then(|time| time.duration_since(UNIX_EPOCH).ok())
        .map(|age| u64::try_from(age.as_millis()).unwrap_or(u64::MAX))
        .unwrap_or(u64::MAX)
}

fn canonical(path: &Path) -> Option<PathBuf> {
    rustright_core::canonicalize(path).ok()
}

/// Removes unused legacy `runtime-*` directories directly under `control_root`. The fixed
/// `runtime`, `runtime.previous` and `runtime.next` are never touched.
pub fn collect_unused_runtimes(control_root: &Path, policy: &RuntimeRetention) -> RuntimeCollection {
    let mut result = RuntimeCollection::default();
    let Ok(entries) = fs::read_dir(control_root) else { return result };
    let current_target = canonical(&control_root.join(CURRENT_LINK));
    // Once the fixed layout is live the legacy directories are history, not rollback targets
    // (`runtime.previous` is), so the newest-N guard no longer applies to them.
    let live_in = |root: &Path| fs::symlink_metadata(root.join(LIVE_DIR)).map(|meta| meta.is_dir() && !meta.file_type().is_symlink()).unwrap_or(false);
    let fixed_layout_live = live_in(control_root) || policy.runtime_root.as_deref().is_some_and(live_in);
    let keep_newest = if fixed_layout_live { 0 } else { policy.keep_newest };
    let in_use: Vec<(Option<std::ffi::OsString>, Option<PathBuf>)> = policy.in_use.iter().map(|path| (path.file_name().map(|n| n.to_os_string()), canonical(path))).collect();

    // (name, path, mtime) of real runtime directories only; links such as runtime-current are never candidates.
    let mut candidates: Vec<(String, PathBuf, u64)> = Vec::new();
    for entry in entries.filter_map(Result::ok) {
        let Some(name) = entry.file_name().to_str().map(str::to_owned) else { continue };
        if PROTECTED.contains(&name.as_str()) || !name.starts_with(RUNTIME_PREFIX) || name == CURRENT_LINK {
            continue;
        }
        let path = entry.path();
        let Ok(meta) = fs::symlink_metadata(&path) else { continue };
        if !meta.is_dir() || meta.file_type().is_symlink() {
            continue;
        }
        let when = mtime_ms(&path);
        candidates.push((name, path, when));
    }
    candidates.sort_by(|a, b| b.2.cmp(&a.2).then_with(|| a.0.cmp(&b.0)));

    for (index, (name, path, when)) in candidates.into_iter().enumerate() {
        let real = canonical(&path);
        let is_current = current_target.is_some() && real == current_target;
        let named_in_use = in_use.iter().any(|(n, p)| n.as_deref().is_some_and(|n| n == std::ffi::OsStr::new(&name)) || (p.is_some() && *p == real));
        let recent = index < keep_newest;
        let young = policy.now_ms.saturating_sub(when) < policy.min_age_ms;
        if is_current || named_in_use || recent || young {
            result.kept.push(name);
            continue;
        }
        let doomed = control_root.join(format!("{DOOMED_PREFIX}{}-{}-{}", std::process::id(), policy.now_ms, result.removed.len() + result.skipped));
        if fs::rename(&path, &doomed).is_err() {
            result.skipped += 1;
            continue;
        }
        match remove_dir(&doomed) {
            Ok(()) => result.removed.push(name),
            Err(_) => result.skipped += 1,
        }
    }
    result
}

fn remove_dir(path: &Path) -> io::Result<()> {
    fs::remove_dir_all(path)
}
