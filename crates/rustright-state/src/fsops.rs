//! Filesystem helpers. Every deletion goes through `contained_for_delete`, which
//! refuses symlinks and canonical paths that escape the managed base.

use rustright_core::{ErrorCode, RkError, RkResult};
use serde::{de::DeserializeOwned, Serialize};
use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};

pub fn io_err(path: &Path, err: std::io::Error) -> RkError {
    RkError::new(format!("{}: {err}", path.display()))
}

/// Read a JSON record. `Ok(None)` when absent; malformed JSON is an error that
/// names the path (never silently treated as missing).
pub fn read_json<T: DeserializeOwned>(path: &Path) -> RkResult<Option<T>> {
    match fs::read(path) {
        Ok(bytes) => serde_json::from_slice(&bytes).map(Some).map_err(|e| RkError::new(format!("invalid thin state JSON at {}: {e}", path.display()))),
        Err(e) if e.kind() == ErrorKind::NotFound => Ok(None),
        Err(e) => Err(io_err(path, e)),
    }
}

/// Atomically replace a JSON record, owner-only, with a
/// two-space indent and trailing newline.
pub fn write_json<T: Serialize>(path: &Path, value: &T) -> RkResult<()> {
    let mut text = serde_json::to_string_pretty(value).map_err(|e| RkError::new(format!("serialize {}: {e}", path.display())))?;
    text.push('\n');
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).map_err(|e| io_err(parent, e))?;
    }
    rustright_core::fs::atomic_write_private(path, text.as_bytes()).map_err(|e| RkError::new(format!("atomic write {}: {e}", path.display())))
}

/// `pathExists`: `Ok(true)` present, `Ok(false)` definitively absent. Any other
/// failure is an error, so an unreadable root is never mistaken for a missing one.
pub fn path_exists(path: &Path) -> RkResult<bool> {
    match fs::symlink_metadata(path) {
        Ok(_) => Ok(true),
        Err(e) if matches!(e.kind(), ErrorKind::NotFound) || e.raw_os_error() == Some(20) => Ok(false),
        Err(e) => Err(io_err(path, e)),
    }
}

/// A workspace's source root still names itself: it exists and canonicalizes to the same path. A root that
/// was moved and replaced by a symlink resolves elsewhere, so no build reaches this workspace again.
pub fn canonical_root_present(root: &Path) -> RkResult<bool> {
    Ok(root_absence(root)?.is_none())
}

/// Why a workspace's source root no longer names it (#113).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RootAbsence {
    /// The root is there but resolves to another workspace: a sub-manifest folded into its checkout's one target
    /// (Adrian 17 Oct), or a worktree into its main checkout. Settled.
    Elsewhere,
    /// The root is gone and its parent directory is there with other entries, so its volume is mounted. Settled.
    Gone,
    /// The root is gone with its parent, its parent is empty or unreadable (an unmounted volume leaves its mount
    /// directory behind, empty), it sits at the top of a volume, it is a link whose target is missing, or it now
    /// resolves through a link elsewhere (a tree moved to another volume behind an alias, whose warm targets a
    /// build at the new path may still take over): only a second observation after the absence grace makes it dead.
    Unsettled,
}

/// `None` while `root` still names its workspace; otherwise why not.
pub fn root_absence(root: &Path) -> RkResult<Option<RootAbsence>> {
    // A slot workspace's source is its checkout root.
    let (root, _) = crate::split_slot(root);
    let root = root.as_path();
    if !path_exists(root)? {
        return gone(root);
    }
    match rustright_core::canonicalize(root) {
        Ok(canonical) if canonical == root => Ok((crate::checkout_root(&canonical).is_some() || crate::worktree_family_root(&canonical).is_some()).then_some(RootAbsence::Elsewhere)),
        // Moved behind a link (D:/claude -> E:/claude): not settled, so the move never costs every warm target in one pass.
        Ok(_) => Ok(Some(RootAbsence::Unsettled)),
        // The entry is there but leads nowhere (a link into a volume that is not mounted).
        Err(e) if matches!(e.kind(), ErrorKind::NotFound) || e.raw_os_error() == Some(20) => Ok(Some(RootAbsence::Unsettled)),
        Err(e) => Err(io_err(root, e)),
    }
}

fn has_settled_parent(parent: &Path) -> bool {
    // A parent that is a volume's top (`D:\`, `/`) or macOS's mount directory (`/Volumes`) says nothing about
    // whether the root's volume is mounted. Two-level Windows paths like `D:\Claude\repo` have `D:\Claude` as
    // parent, whose own parent `D:\` is `Some(_)`, so they settle as `Gone` when `parent` exists with entries.
    parent.parent().is_some() && parent != Path::new("/Volumes")
}

fn gone(root: &Path) -> RkResult<Option<RootAbsence>> {
    let Some(parent) = root.parent().filter(|p| has_settled_parent(p)) else {
        return Ok(Some(RootAbsence::Unsettled));
    };
    // A real directory with entries; a link, an empty directory or any error leaves the absence unsettled.
    let settled = fs::symlink_metadata(parent).is_ok_and(|meta| meta.is_dir()) && non_empty_dir(parent).unwrap_or(false);
    Ok(Some(if settled { RootAbsence::Gone } else { RootAbsence::Unsettled }))
}

/// `nonEmptyDir`: a directory with at least one entry. Absent or non-directory is `false`.
pub fn non_empty_dir(path: &Path) -> RkResult<bool> {
    match fs::read_dir(path) {
        Ok(mut entries) => Ok(entries.next().is_some()),
        Err(e) if matches!(e.kind(), ErrorKind::NotFound) || e.raw_os_error() == Some(20) => Ok(false),
        Err(e) => Err(io_err(path, e)),
    }
}

/// Recursive size tolerant of entries vanishing mid-scan (rustc temp dirs, lock
/// files). Vanished entries contribute 0. Symlinks are never followed.
pub fn directory_size(root: &Path) -> RkResult<u64> {
    let entries = match fs::read_dir(root) {
        Ok(entries) => entries,
        Err(e) if vanished(&e) => return Ok(0),
        Err(e) => return Err(io_err(root, e)),
    };
    let mut total = 0u64;
    for entry in entries {
        let entry = match entry {
            Ok(entry) => entry,
            Err(e) if vanished(&e) => continue,
            Err(e) => return Err(io_err(root, e)),
        };
        let path = entry.path();
        let meta = match fs::symlink_metadata(&path) {
            Ok(meta) => meta,
            Err(e) if vanished(&e) => continue,
            Err(e) => return Err(io_err(&path, e)),
        };
        if meta.is_dir() {
            total += directory_size(&path)?;
        } else if meta.is_file() {
            total += meta.len();
        }
    }
    Ok(total)
}

fn vanished(e: &std::io::Error) -> bool {
    race_tolerated(e.kind(), e.raw_os_error(), cfg!(windows))
}

/// An entry that disappeared, or on Windows is being deleted (delete-pending files answer
/// ERROR_ACCESS_DENIED 5, and a handle held open by rustc or an antivirus scan answers
/// ERROR_SHARING_VIOLATION 32), counts as vanished while sizing a live build tree.
/// Platform is a parameter so the decision is testable everywhere.
pub(crate) fn race_tolerated(kind: ErrorKind, raw: Option<i32>, windows: bool) -> bool {
    matches!(kind, ErrorKind::NotFound) || raw == Some(20) || (windows && (kind == ErrorKind::PermissionDenied || matches!(raw, Some(5 | 32))))
}

/// Newest build activity inside a target leaf: `.rustc_info.json` plus the
/// `.fingerprint` directories and their immediate entries. Bounded; never a full walk.
pub fn latest_build_activity_ms(leaf: &Path) -> u64 {
    let mut newest = mtime_ms(&leaf.join(".rustc_info.json"));
    let mut fingerprints = Vec::new();
    let Ok(level1) = fs::read_dir(leaf) else { return newest };
    for first in level1.flatten() {
        if !first.file_type().is_ok_and(|t| t.is_dir()) {
            continue;
        }
        let first_path = first.path();
        fingerprints.push(first_path.join(".fingerprint"));
        if let Ok(level2) = fs::read_dir(&first_path) {
            for second in level2.flatten() {
                if second.file_type().is_ok_and(|t| t.is_dir()) {
                    fingerprints.push(second.path().join(".fingerprint"));
                }
            }
        }
    }
    for dir in fingerprints {
        newest = newest.max(mtime_ms(&dir));
        if let Ok(entries) = fs::read_dir(&dir) {
            for entry in entries.flatten() {
                newest = newest.max(mtime_ms(&entry.path()));
            }
        }
    }
    newest
}

pub fn mtime_ms(path: &Path) -> u64 {
    fs::symlink_metadata(path).and_then(|m| m.modified()).ok().and_then(|t| t.duration_since(std::time::UNIX_EPOCH).ok()).map(|d| d.as_millis() as u64).unwrap_or(0)
}

/// Canonicalize `path` and require it to sit strictly inside canonical `base`.
/// Refuses symlinks at the target itself. This is the gate before any rename or delete.
pub fn contained_for_delete(base: &Path, path: &Path) -> RkResult<PathBuf> {
    let meta = fs::symlink_metadata(path).map_err(|e| io_err(path, e))?;
    if meta.file_type().is_symlink() {
        return Err(RkError::new(format!("refusing to delete symlink {}", path.display())));
    }
    let canonical_base = fs::canonicalize(base).map_err(|e| io_err(base, e))?;
    let canonical = fs::canonicalize(path).map_err(|e| io_err(path, e))?;
    if canonical == canonical_base || !canonical.starts_with(&canonical_base) {
        return Err(RkError::coded(ErrorCode::PolicyDenied, format!("{} escapes managed base {}", path.display(), base.display())));
    }
    Ok(canonical)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn settled_parent_accepts_two_level_windows_paths_and_rejects_volume_tops() {
        assert!(!has_settled_parent(Path::new("/Volumes")));
        assert!(!has_settled_parent(Path::new("/")));
        assert!(has_settled_parent(Path::new("/Users/test")));
        #[cfg(windows)]
        {
            assert!(!has_settled_parent(Path::new(r"D:\")));
            assert!(has_settled_parent(Path::new(r"D:\Claude")));
            assert_eq!(gone(Path::new(r"D:\missing-top-level-root")).unwrap(), Some(RootAbsence::Unsettled));
        }
    }

    #[test]
    fn root_absence_marks_missing_root_with_populated_parent_as_gone() {
        let dir = tempfile::tempdir().unwrap();
        let sibling = dir.path().join("sibling");
        fs::create_dir(&sibling).unwrap();
        let missing = dir.path().join("rustright-copy");
        assert_eq!(root_absence(&missing).unwrap(), Some(RootAbsence::Gone));
        fs::remove_dir(&sibling).unwrap();
        assert_eq!(root_absence(&missing).unwrap(), Some(RootAbsence::Unsettled));
        fs::create_dir(&missing).unwrap();
        let canon = rustright_core::canonicalize(&missing).unwrap();
        assert_eq!(root_absence(&canon).unwrap(), None);
    }
}
