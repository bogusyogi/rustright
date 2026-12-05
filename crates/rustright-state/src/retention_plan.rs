//! Read-only retention report (issue #95): every directory automatic retention would delete now.
//!
//! Walks `<data root>/rightkit-build-control/ws` and applies the same rules as [`crate::ThinState::gc`]
//! (orphan workspaces, orphan leaves, retired generations, and the stale units of an idle current target)
//! without taking a lock, recording an absence observation, renaming or deleting anything. Unlike `gc` it
//! ignores the byte cap and the grace window: it answers "what is deletable", not "what would this tick take".
//!
//! An idle current target is never offered whole (GB-80): selective eviction removes only its stale units and protects
//! the current lockfile's and toolchain's, so the report asks the same planner (`evict::plan_current_target`) and shows
//! the reclaimable bytes (a `stale-units` candidate) apart from the protected ones (`protected`). Anything it could not
//! read (a root, a directory, an entry, a corrupt state) is listed in `unreadable` and makes the report `incomplete`; a
//! missing `ws` directory is `root_missing`, never an empty success.

use crate::fsops::{directory_size, mtime_ms, non_empty_dir, read_json, root_absence, RootAbsence};
use crate::generation_name;
use crate::model::{Identity, State, IDENTITY_FILE, STATE_FILE};
use crate::time::{iso_from_ms, ms_or_zero};
use std::path::{Path, PathBuf};

pub const DAY_MS: u64 = 86_400_000;

#[derive(Debug, Clone, PartialEq)]
pub struct RetentionCandidate {
    pub workspace_key: String,
    pub canonical_root: Option<String>,
    pub generation: Option<u32>,
    pub path: PathBuf,
    pub bytes: u64,
    /// Milliseconds since the epoch of the last use (state `lastUsedAt`/`updatedAt`, else directory mtime); 0 unknown.
    pub last_used_ms: u64,
    /// `orphan-workspace`, `orphan-leaf`, `stale-target` or `old-generation`.
    pub reason: &'static str,
    pub detail: String,
}

impl RetentionCandidate {
    pub fn last_used_at(&self) -> Option<String> {
        (self.last_used_ms > 0).then(|| iso_from_ms(self.last_used_ms))
    }
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct RetentionReport {
    /// Sorted by bytes descending, then path.
    pub candidates: Vec<RetentionCandidate>,
    pub total_bytes: u64,
    /// Paths that could not be read or sized (left out of the totals), with the error.
    pub unreadable: Vec<(PathBuf, String)>,
    /// Idle current targets whose bytes selective eviction keeps: the current lockfile's and toolchain's units, or a whole target nothing proves stale
    /// (the `declined` token says why). Never part of `total_bytes`.
    pub protected: Vec<ProtectedTarget>,
    /// The `ws` directory does not exist (no workspace was ever made here): distinct from an empty or an unreadable one.
    pub root_missing: bool,
}

impl RetentionReport {
    /// False when anything could not be enumerated or read: the candidates are then a lower bound, not the whole answer.
    pub fn complete(&self) -> bool {
        self.unreadable.is_empty()
    }
}

/// An idle current target and the bytes of it eviction protects.
#[derive(Debug, Clone, PartialEq)]
pub struct ProtectedTarget {
    pub workspace_key: String,
    pub generation: u32,
    pub path: PathBuf,
    /// Bytes of the target that stay (the whole target when eviction declined, else the target less its reclaimable units).
    pub bytes: u64,
    pub protected_units: usize,
    /// `None` when the planner judged the target and found units to keep; else why it judged nothing stale (`no-good-build-recorded`, `no-lockfile`, ...).
    pub declined: Option<&'static str>,
}

fn generation_of(name: &str) -> Option<u32> {
    (name.len() == 3 && name.bytes().all(|b| b.is_ascii_digit())).then(|| name.parse().ok()).flatten()
}

/// Builds the report for `ws_dir` (the `ws` directory). `idle_ms`: how long a current target must sit unused
/// to count as stale. A missing `ws_dir` yields an empty report. Reads only.
pub fn retention_report(ws_dir: &Path, now_ms: u64, idle_ms: u64) -> RetentionReport {
    let mut report = RetentionReport::default();
    let entries = match std::fs::read_dir(ws_dir) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
            report.root_missing = true;
            return report;
        }
        Err(error) => {
            report.unreadable.push((ws_dir.to_path_buf(), error.to_string()));
            return report;
        }
    };
    for entry in entries {
        match entry {
            Ok(entry) => match entry.file_type() {
                Ok(kind) if kind.is_dir() => scan_workspace(&entry.path(), &entry.file_name().to_string_lossy(), now_ms, idle_ms, &mut report),
                Ok(_) => {}
                Err(error) => report.unreadable.push((entry.path(), error.to_string())),
            },
            Err(error) => report.unreadable.push((ws_dir.to_path_buf(), format!("entry: {error}"))),
        }
    }
    report.candidates.sort_by(|a, b| b.bytes.cmp(&a.bytes).then_with(|| a.path.cmp(&b.path)));
    report.total_bytes = report.candidates.iter().map(|c| c.bytes).sum();
    report
}

fn size_of(path: &Path, report: &mut RetentionReport) -> Option<u64> {
    match directory_size(path) {
        Ok(size) => Some(size),
        Err(e) => {
            report.unreadable.push((path.to_path_buf(), e.message));
            None
        }
    }
}

fn scan_workspace(dir: &Path, key: &str, now: u64, idle_ms: u64, report: &mut RetentionReport) {
    // A corrupt workspace is skipped, never offered (as in gc), and said so: its bytes are not in the answer.
    let state = match read_json::<State>(&dir.join(STATE_FILE)) {
        Ok(Some(state)) => state,
        Ok(None) => return,
        Err(error) => {
            report.unreadable.push((dir.join(STATE_FILE), format!("corrupt or unreadable workspace state: {}", error.message)));
            return;
        }
    };
    let identity = read_json::<Identity>(&dir.join(IDENTITY_FILE)).ok().flatten();
    let root = identity.as_ref().map(|i| i.canonical_root.clone());
    let gens_dir = dir.join("g");
    let gens: Vec<_> = match std::fs::read_dir(&gens_dir) {
        Ok(entries) => entries
            .filter_map(|entry| match entry {
                Ok(entry) => Some(entry),
                Err(error) => {
                    report.unreadable.push((gens_dir.clone(), format!("entry: {error}")));
                    None
                }
            })
            .collect(),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Vec::new(),
        Err(error) => {
            report.unreadable.push((gens_dir.clone(), error.to_string()));
            Vec::new()
        }
    };
    // A pinned generation keeps its workspace, as in gc.
    let any_active = state.active.is_some() || !state.residents.is_empty() || !state.pins.is_empty();

    if let (Some(root_path), false) = (root.as_deref(), any_active) {
        if let Ok(Some(absence)) = root_absence(Path::new(root_path)) {
            let observations = state.missing_root.as_ref().map_or(0, |m| m.observations);
            let Some(bytes) = size_of(dir, report) else { return };
            let modified = ms_or_zero(state.updated_at.as_deref());
            let fallback = gens.iter().map(|g| mtime_ms(&g.path())).max().unwrap_or(0);
            report.candidates.push(RetentionCandidate {
                workspace_key: key.to_owned(),
                canonical_root: root,
                generation: None,
                path: dir.to_path_buf(),
                bytes,
                last_used_ms: if modified > 0 { modified } else { fallback },
                reason: "orphan-workspace",
                // Name why the root no longer names this workspace: a root that exists but builds into its checkout's one target is not "missing".
                detail: match absence {
                    RootAbsence::Elsewhere => format!("source root still exists but now builds into its checkout's workspace, so this target is never used again; recorded {observations} time(s), automatic GC needs 2 a day apart and skips adopted workspaces"),
                    RootAbsence::Gone | RootAbsence::Unsettled => format!("source root missing; absence recorded {observations} time(s), automatic GC needs 2 a day apart and skips adopted workspaces"),
                },
            });
            return;
        }
    }

    let used = ms_or_zero(state.last_used_at.as_deref());
    let used = if used > 0 { used } else { ms_or_zero(state.updated_at.as_deref()) };
    for gen_entry in gens {
        let Some(generation) = generation_of(&gen_entry.file_name().to_string_lossy()) else { continue };
        if !gen_entry.file_type().is_ok_and(|t| t.is_dir()) || state.is_in_use(generation) || state.is_pinned(generation) {
            continue;
        }
        let path = gen_entry.path();
        let modified = mtime_ms(&path);
        let candidate = |path: PathBuf, bytes: u64, last: u64, reason: &'static str, detail: String| RetentionCandidate {
            workspace_key: key.to_owned(),
            canonical_root: root.clone(),
            generation: Some(generation),
            path,
            bytes,
            last_used_ms: last,
            reason,
            detail,
        };
        if generation != state.current_generation {
            if let Some(bytes) = size_of(&path, report) {
                report.candidates.push(candidate(path, bytes, modified, "old-generation", "retired generation; automatic GC takes the oldest first once over the byte cap".into()));
            }
            continue;
        }
        let last = if used > 0 { used } else { modified };
        if now.saturating_sub(last) > idle_ms {
            // GB-80: never the whole target. Selective eviction takes only the units nothing current owns, so the same planner says which bytes those are.
            let leaf_name = state.leaves.as_ref().and_then(|l| l.get(&generation_name(generation))).map_or("target", |leaf| if leaf.leaf == "t" { "t" } else { "target" });
            let target = path.join(leaf_name);
            if let Some(bytes) = size_of(&target, report).filter(|b| *b > 0) {
                let idle = format!("current generation idle {} day(s)", now.saturating_sub(last) / DAY_MS);
                match crate::evict::plan_current_target(&state, root.as_deref().unwrap_or_default(), generation, &target) {
                    Ok(plan) if plan.stale_count() > 0 => {
                        let reclaimable = plan.reclaimable_bytes();
                        report.candidates.push(candidate(
                            target.clone(),
                            reclaimable,
                            last,
                            "stale-units",
                            format!("{idle}; {} stale unit(s) selective eviction removes ({reclaimable} bytes), {} protected unit(s) stay", plan.stale_count(), plan.protected_count()),
                        ));
                        report.protected.push(ProtectedTarget {
                            workspace_key: key.to_owned(),
                            generation,
                            path: target.clone(),
                            bytes: bytes.saturating_sub(reclaimable),
                            protected_units: plan.protected_count(),
                            declined: None,
                        });
                    }
                    Ok(plan) => report.protected.push(ProtectedTarget {
                        workspace_key: key.to_owned(),
                        generation,
                        path: target.clone(),
                        bytes,
                        protected_units: plan.protected_count(),
                        declined: Some("nothing-stale"),
                    }),
                    Err(declined) => report.protected.push(ProtectedTarget { workspace_key: key.to_owned(), generation, path: target.clone(), bytes, protected_units: 0, declined: Some(declined) }),
                }
            }
        }
        if let Some(leaf) = state.leaves.as_ref().and_then(|l| l.get(&generation_name(generation))) {
            let other = if leaf.leaf == "t" { path.join("target") } else { path.join("t") };
            if non_empty_dir(&other).unwrap_or(false) {
                if let Some(bytes) = size_of(&other, report) {
                    report.candidates.push(candidate(other, bytes, modified, "orphan-leaf", format!("sibling of the persisted leaf `{}`", leaf.leaf)));
                }
            }
        }
    }
}
