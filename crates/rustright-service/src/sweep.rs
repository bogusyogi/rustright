//! Shared temp-root sweep.
//!
//! An entry is removed only when everything inside it is older than `older_than_ms` AND it
//! predates the oldest still-running job (`not_after_ms`): a running job started before the
//! entry's last write could own it, one that started after cannot. Age is the newest
//! modification anywhere in the entry, not the top directory's own mtime, because a test that
//! writes deep in its tree leaves the top directory looking idle. Entries are renamed to a
//! `.rk-sweep-*` name before deletion so a locked tree fails whole and is retried
//! on a later sweep. Never fails: an unreadable root reports zero.

use std::ffi::OsString;
use std::fs;
use std::io;
use std::path::Path;
use std::time::{SystemTime, UNIX_EPOCH};

pub const DEFAULT_OLDER_THAN_MS: u64 = 2 * 3_600_000;
pub const DEFAULT_MAX_ENTRIES: usize = 2000;
/// Broker-owned live endpoints and containers in the shared temp root are never swept as entries.
/// `jobs` is the per-job TMPDIR container (swept by its own root), `rightkit-qa` belongs to storage retention.
const KEEP: &[&str] = &["sccache-gateway.sock", "jobs", "rightkit-qa"];
const DOOMED_PREFIX: &str = ".rk-sweep-";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SweepOptions {
    pub older_than_ms: u64,
    /// Entries must predate this instant (oldest running job). `None` = unbounded.
    pub not_after_ms: Option<u64>,
    pub now_ms: u64,
    pub max_entries: usize,
}

impl SweepOptions {
    pub fn new(now_ms: u64) -> Self {
        Self { older_than_ms: DEFAULT_OLDER_THAN_MS, not_after_ms: None, now_ms, max_entries: DEFAULT_MAX_ENTRIES }
    }
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct SweepResult {
    pub removed: usize,
    pub skipped: usize,
    pub scanned: usize,
    /// Bytes of the entries actually removed.
    pub bytes_freed: u64,
}

impl SweepResult {
    /// Adds another root's result.
    pub fn merge(&mut self, other: SweepResult) {
        self.removed += other.removed;
        self.skipped += other.skipped;
        self.scanned += other.scanned;
        self.bytes_freed += other.bytes_freed;
    }
}

/// Newest modification time (ms) in the tree at `path`, symlinks not followed. Stops as soon as
/// something at or after `stop_at` is seen, since the caller only needs to know the tree is live.
/// A child that vanishes mid-walk is ignored; an unreadable root is an error.
pub(crate) fn newest_mtime(path: &Path, stop_at: u64) -> io::Result<u64> {
    let mut newest = system_millis(fs::symlink_metadata(path)?.modified()?);
    let mut pending = vec![path.to_path_buf()];
    while let Some(dir) = pending.pop() {
        if newest >= stop_at {
            break;
        }
        let Ok(children) = fs::read_dir(&dir) else { continue };
        for child in children.filter_map(Result::ok) {
            let Ok(meta) = child.metadata().or_else(|_| fs::symlink_metadata(child.path())) else { continue };
            if let Ok(time) = meta.modified() {
                newest = newest.max(system_millis(time));
            }
            if newest >= stop_at {
                return Ok(newest);
            }
            if meta.is_dir() && !meta.file_type().is_symlink() {
                pending.push(child.path());
            }
        }
    }
    Ok(newest)
}

pub(crate) fn tree_bytes(path: &Path) -> u64 {
    let Ok(meta) = fs::symlink_metadata(path) else { return 0 };
    if !meta.is_dir() || meta.file_type().is_symlink() {
        return meta.len();
    }
    fs::read_dir(path).map(|children| children.filter_map(Result::ok).map(|child| tree_bytes(&child.path())).sum()).unwrap_or(0)
}
pub fn sweep_temporary(root: &Path, options: &SweepOptions) -> SweepResult {
    let base = options.now_ms.saturating_sub(options.older_than_ms);
    let cutoff = options.not_after_ms.map_or(base, |limit| base.min(limit));
    let mut result = SweepResult::default();
    let Ok(entries) = fs::read_dir(root) else {
        return result;
    };
    let names: Vec<OsString> = entries.filter_map(Result::ok).map(|entry| entry.file_name()).collect();
    for name in names {
        if result.scanned >= options.max_entries {
            break;
        }
        if name.to_str().is_some_and(|text| KEEP.contains(&text)) {
            continue;
        }
        result.scanned += 1;
        let path = root.join(&name);
        let modified = match newest_mtime(&path, cutoff) {
            Ok(time) => time,
            Err(_) => {
                result.skipped += 1;
                continue;
            }
        };
        if modified >= cutoff {
            continue;
        }
        let already_doomed = name.to_string_lossy().starts_with(DOOMED_PREFIX);
        let doomed = if already_doomed { path.clone() } else { root.join(format!("{DOOMED_PREFIX}{}-{}-{}", std::process::id(), options.now_ms, result.removed + result.skipped)) };
        if doomed != path && fs::rename(&path, &doomed).is_err() {
            result.skipped += 1;
            continue;
        }
        let bytes = tree_bytes(&doomed);
        match remove_path(&doomed) {
            Ok(()) => {
                result.removed += 1;
                result.bytes_freed += bytes;
            }
            Err(_) => result.skipped += 1,
        }
    }
    result
}

pub(crate) fn remove_path(path: &Path) -> io::Result<()> {
    let meta = fs::symlink_metadata(path)?;
    if meta.is_dir() {
        fs::remove_dir_all(path)
    } else {
        fs::remove_file(path)
    }
}

fn system_millis(time: SystemTime) -> u64 {
    time.duration_since(UNIX_EPOCH).map(|age| u64::try_from(age.as_millis()).unwrap_or(u64::MAX)).unwrap_or(0)
}
