//! Garbage collection. Accounting order:
//! inventory -> reclaim dead roots and orphan leaves -> retire over-cap retired generations
//! -> optional idle eviction -> final trash purge. Renames into trash happen under
//! the per-workspace lock; deletion happens after it is released, per entry, so one
//! failed delete keeps only its own bytes charged and never aborts maintenance.
//! Pinned generations are never candidates. Idle eviction never retires a current generation or
//! rotates a workspace (BROKER-CONTRACT §3, "the build folder never changes"): it removes stale
//! units inside the candidate's own target (`evict.rs`), whatever its reason. `cap_bytes: None` means no ceiling,
//! but stale, dead-root and orphan cleanup still run. Primary checkouts are ranked by
//! keep-score (`keep_score.rs`) when the caller supplies a policy.

use crate::evict::{EvictOptions, Evicted};
use crate::fsops::{self, contained_for_delete, directory_size, read_json, write_json};
use crate::keep_score::{self, KeepRank, KeepScore};
use crate::lifecycle::fresh_id;
use crate::model::{Adoption, Identity, MissingRoot, State, ADOPTION_FILE, IDENTITY_FILE, STATE_FILE};
use crate::trim::TrimReport;
use crate::{generation_name, ThinState};
use rustright_core::{ErrorCode, RkError, RkResult};
use std::collections::{BTreeSet, HashSet};
use std::path::{Path, PathBuf};

pub const DAY_MS: u64 = 86_400_000;

#[derive(Debug, Clone)]
pub struct GcOptions {
    /// Byte ceiling for generation storage. `None` means no ceiling (§13.1.7).
    pub cap_bytes: Option<u64>,
    pub free_bytes: Option<u64>,
    pub free_floor_bytes: Option<u64>,
    /// Whether the free floor may drive eviction. Unarmed, the floor is only reported (`under_floor`): the effective
    /// cap is the configured one and pins and top-K targets stay protected, as for any over-cap pass. The broker arms
    /// it once an operator has asked for a dry run on the host and so seen what the floor would take.
    pub pressure_armed: bool,
    pub stale_ms: u64,
    /// Idle window after which a primary checkout's target is stale (`retention.primaryIdleDays`); `None`
    /// uses `stale_ms` for every candidate.
    pub primary_stale_ms: Option<u64>,
    pub grace_ms: u64,
    /// Required time between the first and second absence observation of a source root.
    pub absence_grace_ms: u64,
    /// A root whose absence is settled (it resolves elsewhere, or it is gone while its parent is there) is dead
    /// on its first observation; only an unsettled absence waits for the second (`buildRules.reclaimBuildTargets`, #113).
    pub settled_absence_is_dead: bool,
    pub dry_run: bool,
    /// Roots holding the apps' primary checkouts (`buildRules.primaryCheckoutRoots`). Budget eviction takes
    /// workspaces whose source is gone first, then everything that is not a primary checkout (clones,
    /// worktrees, scratch, fixtures), and a primary checkout's warm target last. Empty: plain LRU.
    pub primary_roots: Vec<std::path::PathBuf>,
    /// How the primary checkouts' targets are ranked for the budget. `None`: tier, then LRU, and no primary is
    /// protected. `Some`: lowest keep-score first, pinned and top-K targets kept (not from the free floor).
    pub keep_score: Option<KeepScore>,
}

impl Default for GcOptions {
    fn default() -> Self {
        Self {
            cap_bytes: None,
            free_bytes: None,
            free_floor_bytes: None,
            pressure_armed: false,
            stale_ms: 14 * DAY_MS,
            primary_stale_ms: None,
            grace_ms: 30 * 60_000,
            absence_grace_ms: DAY_MS,
            settled_absence_is_dead: false,
            dry_run: false,
            primary_roots: Vec::new(),
            keep_score: None,
        }
    }
}

/// The tier of an app's primary checkout: evicted last by tier, and within the tier by keep-score.
pub(crate) const TIER_PRIMARY: u8 = 2;

/// Eviction tier of a workspace root: 0 for anything that is not an app's primary checkout under `roots`
/// (scratch, temp, test fixtures, clones, worktrees), 1 when its source directory is gone, 2 for a primary
/// checkout. Lower tiers go first.
pub(crate) fn eviction_tier(canonical_root: &str, roots: &[std::path::PathBuf]) -> u8 {
    let (root, slot) = crate::split_slot(std::path::Path::new(canonical_root));
    let root = root.as_path();
    if !root.exists() {
        return 1;
    }
    // A concurrent-root slot is a spare target of its checkout: it goes before any primary checkout's own target.
    if slot > 0 {
        return 0;
    }
    if roots.is_empty() {
        return 0;
    }
    for directory in root.ancestors() {
        let marker = directory.join(".git");
        let Ok(metadata) = std::fs::symlink_metadata(&marker) else { continue };
        // A primary checkout holds a real `.git` directory (a `.git` file is a worktree or submodule) and
        // sits directly inside one of the roots, or is one.
        let primary = metadata.is_dir() && roots.iter().any(|r| directory == r || directory.parent() == Some(r.as_path()));
        return if primary { TIER_PRIMARY } else { 0 };
    }
    0
}

/// A current generation offered to the idle-eviction callback.
#[derive(Debug, Clone, PartialEq)]
pub struct IdleCandidate {
    pub workspace_key: String,
    pub canonical_root: String,
    pub generation: u32,
    pub size_bytes: u64,
    pub last_used_at: Option<String>,
    pub updated_at: Option<String>,
    /// `updatedAt` as it stands after this pass recorded a measurement. Eviction revalidates against
    /// this, while LRU order and grace use the pre-measurement `updated_at`.
    pub revalidate_updated_at: Option<String>,
    pub modified_ms: u64,
    pub reason: String,
    /// When the last successful compile roots finished (`State::recent_builds`), oldest first.
    pub recent_builds: Vec<String>,
    /// Bytes the pass still needs from this target; `None` when the reason is not a byte goal (a stale or
    /// ephemeral target gives up every stale unit). Set by `gc` as it offers the candidate.
    pub goal_bytes: Option<u64>,
    /// The pass is a dry run: the callback changes nothing and returns what it would remove. Set by `gc`.
    pub plan_only: bool,
}

#[derive(Debug, Clone, PartialEq)]
pub struct Deleted {
    pub workspace_key: String,
    pub generation: u32,
    pub size_bytes: u64,
}

#[derive(Debug, Clone, PartialEq)]
pub struct ReclaimedRoot {
    pub workspace_key: String,
    pub canonical_root: String,
    pub size_bytes: u64,
}

#[derive(Debug, Clone, PartialEq)]
pub struct ReclaimedLeaf {
    pub workspace_key: String,
    pub generation: u32,
    pub path: PathBuf,
    pub size_bytes: u64,
}

#[derive(Debug, Clone, PartialEq)]
pub struct TrashFailure {
    pub path: PathBuf,
    pub message: String,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct TrashPurge {
    pub deleted: usize,
    pub failures: Vec<TrashFailure>,
    /// Bytes still in trash after this pass. These stay charged against the cap.
    pub remaining_bytes: u64,
}

#[derive(Debug, Clone, PartialEq)]
pub struct Unenforceable {
    pub over_by_bytes: u64,
    pub idle_candidates_remaining: usize,
    /// Why the pass could not get under its effective cap, in stable kebab-case tokens
    /// (`no-idle-evictor`, `idle-eviction-declined`, `generations-active`, ...).
    pub reasons: Vec<String>,
}

/// Generations (and workspaces) a pass looked at but did not touch, by reason.
/// Each counter counts one generation or workspace once per pass.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct SkipCounts {
    /// A live writer or resident executable holds the generation.
    pub active: usize,
    /// A consumer or unreaped-writer pin holds the generation.
    pub pinned: usize,
    /// Used or retired more recently than the grace window.
    pub grace: usize,
    /// The tree could not be sized, so it was neither charged accurately nor offered.
    pub unknown_size: usize,
    /// Idle current generations holding zero bytes (nothing to reclaim).
    pub empty: usize,
    /// Source root missing but not yet confirmed dead, adopted, or inside grace.
    pub dead_root_pending: usize,
    /// Source root could not be read, so presence is unknown.
    pub root_unknown: usize,
    /// The eviction callback was offered the generation and declined (busy or changed).
    pub evictor_declined: usize,
    /// A pinned primary target (`buildRules.warmRepositories`) held back from an over-cap pass, counted at its start.
    pub primary_protected: usize,
    /// A primary target kept from an over-cap pass for its keep-score (the top-K protection), counted at its start.
    pub top_k_kept: usize,
    /// Idle targets past grace that an armed free-floor pass would have been allowed to take and this unarmed pass
    /// left (`GcOptions::pressure_armed`). Zero when armed or above the floor.
    pub pressure_unarmed: usize,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct Planned {
    pub deleted: Vec<Deleted>,
    pub evicted: Vec<IdleCandidate>,
    pub dead_roots: Vec<ReclaimedRoot>,
    pub orphan_leaves: Vec<ReclaimedLeaf>,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct GcReport {
    pub dry_run: bool,
    pub cap_bytes: Option<u64>,
    pub effective_cap_bytes: Option<u64>,
    pub free_bytes: Option<u64>,
    pub free_floor_bytes: Option<u64>,
    pub before_bytes: u64,
    pub after_bytes: u64,
    pub deleted: Vec<Deleted>,
    pub evicted: Vec<Evicted>,
    pub reclaimed_dead_roots: Vec<ReclaimedRoot>,
    pub reclaimed_orphan_leaves: Vec<ReclaimedLeaf>,
    pub planned: Planned,
    pub unenforceable: Option<Unenforceable>,
    pub advisory_sized_trees: usize,
    pub trash_failures: Vec<TrashFailure>,
    pub skipped: SkipCounts,
    /// Trees whose size could not be read this pass (with the error), capped at 20.
    pub unknown_size_trees: Vec<TrashFailure>,
    /// Inventory (after dead-root and orphan reclaim) exceeded the effective cap before retirement.
    pub over_cap: bool,
    /// Free space on the managed volume was below the configured floor, whether or not the floor was armed.
    pub under_floor: bool,
    /// The free floor was allowed to drive eviction in this pass (`GcOptions::pressure_armed`).
    pub pressure_armed: bool,
    /// The caller supplied no idle-eviction callback, so current generations cannot be retired.
    pub no_idle_evictor: bool,
    /// The in-target incremental trim that ran just before this pass (`bounds.incrementalTrim`). `gc` itself never
    /// sets it; the caller attaches the report so the summary carries it. Trimmed sessions reach this pass as trash
    /// and as a smaller, freshly measured target (ADR-0003 B-4).
    pub trim: Option<TrimReport>,
    /// The ranked primary targets in eviction order; empty without `GcOptions::keep_score` or an idle evictor.
    pub keep_ranking: Vec<KeepRank>,
    /// Bytes the pinned and top-K targets may hold (`None` without a ranking).
    pub protect_budget_bytes: Option<u64>,
    /// Bytes the pinned and top-K targets hold.
    pub protected_bytes: u64,
}

/// Rows of a plan or ranking a summary lists, so the `GENERATION_GC` line stays bounded.
const SUMMARY_ROWS: usize = 50;

impl GcReport {
    /// True when the pass changed storage, or should have and said nothing: over the cap,
    /// under the free floor, or unable to enforce either. Dry runs never warrant an event.
    pub fn warrants_event(&self) -> bool {
        !self.dry_run
            && (!self.deleted.is_empty()
                || !self.evicted.is_empty()
                || !self.reclaimed_dead_roots.is_empty()
                || !self.reclaimed_orphan_leaves.is_empty()
                || self.over_cap
                || self.under_floor
                || self.unenforceable.is_some()
                || self.trim.as_ref().is_some_and(|trim| trim.sessions() > 0 || trim.failures > 0 || !trim.starved.is_empty() || !trim.locked_streak.is_empty()))
    }

    /// JSON summary for the `GENERATION_GC` event and the `STORAGE_GC` result.
    pub fn summary_json(&self) -> serde_json::Value {
        use serde_json::json;
        let skipped = &self.skipped;
        let mut summary = json!({
            "beforeBytes": self.before_bytes,
            "afterBytes": self.after_bytes,
            "capBytes": self.cap_bytes,
            "effectiveCapBytes": self.effective_cap_bytes,
            "freeBytes": self.free_bytes,
            "freeFloorBytes": self.free_floor_bytes,
            "overCap": self.over_cap,
            "underFloor": self.under_floor,
            "pressureEviction": if self.pressure_armed { "armed" } else { "unarmed" },
            "idleEvictor": !self.no_idle_evictor,
            "deleted": self.deleted.len(),
            "evicted": self.evicted.len(),
            "reclaimed": {
                "deadRoots": self.reclaimed_dead_roots.len(),
                "orphanLeaves": self.reclaimed_orphan_leaves.len(),
            },
            "reclaimedBytes": self.before_bytes.saturating_sub(self.after_bytes),
            "skipped": {
                "active": skipped.active,
                "pinned": skipped.pinned,
                "grace": skipped.grace,
                "unknownSize": skipped.unknown_size,
                "empty": skipped.empty,
                "deadRootPending": skipped.dead_root_pending,
                "rootUnknown": skipped.root_unknown,
                "evictorDeclined": skipped.evictor_declined,
                "primaryProtected": skipped.primary_protected,
                "topKKept": skipped.top_k_kept,
                "pressureUnarmed": skipped.pressure_unarmed,
            },
            "planned": {
                "evicted": self.planned.evicted.iter().take(SUMMARY_ROWS).map(|c| json!({
                    "workspaceKey": c.workspace_key,
                    "canonicalRoot": c.canonical_root,
                    "generation": c.generation,
                    "sizeBytes": c.size_bytes,
                    "reason": c.reason,
                })).collect::<Vec<_>>(),
                "evictedTotal": self.planned.evicted.len(),
                "deleted": self.planned.deleted.len(),
                "deadRoots": self.planned.dead_roots.len(),
                "orphanLeaves": self.planned.orphan_leaves.len(),
            },
            "keepScore": self.protect_budget_bytes.map(|budget| json!({
                "protectBudgetBytes": budget,
                "protectedBytes": self.protected_bytes,
                "rankedTotal": self.keep_ranking.len(),
                "ranked": self.keep_ranking.iter().take(SUMMARY_ROWS).map(KeepRank::to_json).collect::<Vec<_>>(),
            })),
            "unenforceable": self.unenforceable.as_ref().map(|u| json!({
                "overByBytes": u.over_by_bytes,
                "idleCandidatesRemaining": u.idle_candidates_remaining,
                "reasons": u.reasons,
            })),
            "trashFailures": self.trash_failures.len(),
            "unknownSizeTrees": self.unknown_size_trees.iter().map(|t| json!({ "path": t.path.display().to_string(), "error": t.message })).collect::<Vec<_>>(),
        });
        if let Some(trim) = &self.trim {
            summary["trim"] = trim.summary_json();
        }
        summary
    }
}

/// Outcome of retiring one path: whether it left its workspace, and any delete failure.
/// A failed delete keeps `size` charged to trash.
struct Retirement {
    removed: bool,
    failure: Option<TrashFailure>,
    size: u64,
}

impl Retirement {
    fn settle(self, failures: &mut Vec<TrashFailure>, charged: &mut u64) -> bool {
        if let Some(failure) = self.failure {
            *charged += self.size;
            failures.push(failure);
        }
        self.removed
    }
}

/// Idle-eviction callback passed to `gc`.
pub type IdleEvictor<'a> = dyn FnMut(&IdleCandidate) -> Option<Evicted> + 'a;

#[derive(Debug, Clone)]
struct Retired {
    key: String,
    generation: u32,
    path: PathBuf,
    size: u64,
    modified_ms: u64,
}

#[derive(Debug, Clone)]
struct DeadRoot {
    key: String,
    canonical_root: String,
    directory: PathBuf,
    size: u64,
    modified_ms: u64,
}

#[derive(Debug, Clone)]
struct Orphan {
    key: String,
    generation: u32,
    leaf: String,
    path: PathBuf,
    size: u64,
    modified_ms: u64,
}

enum RootPresence {
    Present,
    Absent(fsops::RootAbsence),
    Unknown,
}

/// Parse `NNN` directory names only.
fn generation_of(name: &str) -> Option<u32> {
    (name.len() == 3 && name.bytes().all(|b| b.is_ascii_digit())).then(|| name.parse().ok()).flatten()
}

/// The eviction options a candidate carries: its reason and byte goal, and the state it was inventoried in.
fn candidate_options(candidate: &IdleCandidate, grace_ms: u64) -> EvictOptions {
    EvictOptions {
        reason: Some(candidate.reason.clone()),
        goal_bytes: candidate.goal_bytes,
        expected_generation: Some(candidate.generation),
        observed_updated_at: Some(candidate.revalidate_updated_at.clone()),
        observed_last_used_at: Some(candidate.last_used_at.clone()),
        grace_ms,
    }
}

impl ThinState {
    /// Idle-eviction callback body: remove `candidate`'s stale units through `evict_stale_units` with its
    /// reason and byte goal. `None` when nothing could be removed (the workspace is busy, changed, or its
    /// protected set is unknown); the generation never changes.
    pub fn evict_candidate_for(&self, candidate: &IdleCandidate) -> Option<Evicted> {
        self.evict_candidate_with_grace(candidate, 0)
    }

    /// As [`Self::evict_candidate_for`], additionally refusing when the workspace was touched
    /// within `grace_ms` of now. The candidate's generation and observed timestamps are always
    /// revalidated under the workspace lock, so a build that finished between inventory and
    /// eviction is never evicted from.
    ///
    /// A `plan_only` candidate (a dry run's) changes nothing: it returns what an eviction would remove.
    pub fn evict_candidate_with_grace(&self, candidate: &IdleCandidate, grace_ms: u64) -> Option<Evicted> {
        // Eviction goes by root; a root that now resolves to another workspace (a sub-manifest folded into its
        // checkout) would evict that workspace instead, under an exclusion taken on this key. Decline it (#113).
        if !self.resolves_to(Path::new(&candidate.canonical_root), &candidate.workspace_key) {
            return None;
        }
        let (root, options) = (Path::new(&candidate.canonical_root), candidate_options(candidate, grace_ms));
        let outcome = if candidate.plan_only { self.plan_unit_eviction(root, &options) } else { self.evict_stale_units(root, &options) };
        outcome.ok().and_then(Result::ok)
    }

    /// Whether `root` still resolves to the workspace `key`, without deciding adoption. Root-addressed operations
    /// on a workspace found by key (GC's measurement and idle eviction) check this, so they never land elsewhere.
    /// A workspace that adopted another follows that adoption when addressed by root, so it is declined too; one
    /// that was adopted is reached through its adopter's root, as the adopter's builds reach it.
    pub(crate) fn resolves_to(&self, root: &Path, key: &str) -> bool {
        let adopted_by = |owner: &str| read_json::<Adoption>(&self.paths().workspaces.join(owner).join(ADOPTION_FILE)).ok().flatten().filter(|a| a.result == "adopted").and_then(|a| a.key);
        match crate::root_identity(root) {
            Ok((_, resolved, _)) if resolved == key => adopted_by(key).is_none(),
            Ok((_, resolved, _)) => adopted_by(&resolved).as_deref() == Some(key),
            Err(_) => false,
        }
    }

    /// Bytes last measured for the current generation of every workspace except `workspace_key`, read from each
    /// `state.json` with no directory walk. A workspace whose current generation was never measured, or whose
    /// state cannot be read, counts nothing: this is an estimate to budget against, not an inventory.
    pub fn measured_target_bytes_excluding(&self, workspace_key: Option<&str>) -> RkResult<u64> {
        let dir = self.paths().workspaces;
        let entries = match std::fs::read_dir(&dir) {
            Ok(entries) => entries,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(0),
            Err(e) => return Err(fsops::io_err(&dir, e)),
        };
        let mut total = 0u64;
        for entry in entries.flatten() {
            if !entry.file_type().is_ok_and(|t| t.is_dir()) || workspace_key.is_some_and(|key| entry.file_name().to_string_lossy() == key) {
                continue;
            }
            let Some(state) = read_json::<State>(&entry.path().join(STATE_FILE)).ok().flatten() else { continue };
            if state.last_measured_generation == Some(state.current_generation) {
                total = total.saturating_add(state.last_measured_bytes.unwrap_or(0));
            }
        }
        Ok(total)
    }

    /// Delete one trash entry. Symlinks are removed as links, never followed.
    pub(crate) fn remove_trash_entry(&self, path: &Path) -> RkResult<()> {
        let meta = std::fs::symlink_metadata(path).map_err(|e| fsops::io_err(path, e))?;
        let result = if meta.is_dir() && !meta.file_type().is_symlink() { std::fs::remove_dir_all(path) } else { std::fs::remove_file(path) };
        result.map_err(|e| fsops::io_err(path, e))
    }

    /// The bytes waiting in trash, with nothing deleted (a dry run's view of pending trash).
    fn measure_trash(&self) -> RkResult<TrashPurge> {
        let dir = self.paths().trash;
        let mut out = TrashPurge::default();
        let entries = match std::fs::read_dir(&dir) {
            Ok(entries) => entries,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(out),
            Err(e) => return Err(fsops::io_err(&dir, e)),
        };
        for entry in entries.flatten() {
            out.remaining_bytes += directory_size(&entry.path()).unwrap_or(0);
        }
        Ok(out)
    }

    /// Delete every entry in trash, isolating failures per entry. Entries that cannot
    /// be deleted keep their bytes in `remaining_bytes`.
    pub fn purge_trash(&self) -> RkResult<TrashPurge> {
        let dir = self.paths().trash;
        std::fs::create_dir_all(&dir).map_err(|e| fsops::io_err(&dir, e))?;
        let mut out = TrashPurge::default();
        let entries = std::fs::read_dir(&dir).map_err(|e| fsops::io_err(&dir, e))?;
        for entry in entries {
            let path = match entry {
                Ok(entry) => entry.path(),
                Err(e) => {
                    out.failures.push(TrashFailure { path: dir.clone(), message: e.to_string() });
                    continue;
                }
            };
            let size = directory_size(&path).unwrap_or(0);
            match self.remove_trash_entry(&path) {
                Ok(()) => out.deleted += 1,
                Err(err) => {
                    out.remaining_bytes += size;
                    out.failures.push(TrashFailure { path, message: err.message });
                }
            }
        }
        Ok(out)
    }

    /// Absence bookkeeping for a source root (§13.1.3). Persists the observation unless
    /// `dry_run`. Returns `(observations, first_observed_ms)` including this observation.
    fn observe_absence(&self, key: &str, state_path: &Path, now: u64, dry_run: bool) -> RkResult<(u32, u64)> {
        let now_iso = crate::time::iso_from_ms(now);
        let update = |prev: Option<MissingRoot>| match prev {
            Some(m) => MissingRoot { first_observed_at: m.first_observed_at, last_observed_at: now_iso.clone(), observations: m.observations + 1 },
            None => MissingRoot { first_observed_at: now_iso.clone(), last_observed_at: now_iso.clone(), observations: 1 },
        };
        let observe = |state: &mut State| {
            let next = update(state.missing_root.clone());
            let out = (next.observations, crate::time::ms_or_zero(Some(&next.first_observed_at)));
            state.missing_root = Some(next);
            out
        };
        if dry_run {
            let mut projected = read_json::<State>(state_path)?.unwrap_or_else(|| State::fresh(now_iso.clone()));
            return Ok(observe(&mut projected));
        }
        self.transition(key, || {
            let mut state = self.read_state(state_path)?;
            let out = observe(&mut state);
            write_json(state_path, &state)?;
            Ok(out)
        })
    }

    /// Clear recorded absence after the root has been seen again.
    fn clear_absence(&self, key: &str, state_path: &Path) -> RkResult<()> {
        self.transition(key, || {
            let Some(mut state) = read_json::<State>(state_path)? else { return Ok(()) };
            if state.missing_root.take().is_some() {
                write_json(state_path, &state)?;
            }
            Ok(())
        })
    }

    /// Rename a generation (or dead root / orphan leaf) into trash under the workspace lock.
    /// Returns the trash path; the caller deletes it after the lock is released.
    fn discard_locked(&self, label: &str, path: &Path) -> RkResult<PathBuf> {
        let ws_base = self.paths().workspaces;
        contained_for_delete(&ws_base, path)?;
        let trash_dir = self.paths().trash;
        std::fs::create_dir_all(&trash_dir).map_err(|e| fsops::io_err(&trash_dir, e))?;
        let target = trash_dir.join(format!("{label}-{}", fresh_id("")));
        std::fs::rename(path, &target).map_err(|e| fsops::io_err(path, e))?;
        Ok(target)
    }

    /// Move one directory to trash inside the lock, then delete it outside the lock.
    /// Returns `Ok(false)` when it was not removed (in use or changed); the caller then
    /// keeps its bytes counted. A delete failure is recorded and its bytes stay charged.
    fn retire_path(&self, key: &str, label: &str, path: &Path, size: u64, recheck: impl FnOnce() -> RkResult<bool>) -> RkResult<Retirement> {
        let trash = self.transition(key, || {
            if !recheck()? {
                return Ok(None);
            }
            self.discard_locked(label, path).map(Some)
        })?;
        let Some(trash) = trash else { return Ok(Retirement { removed: false, failure: None, size }) };
        let failure = self.remove_trash_entry(&trash).err().map(|err| TrashFailure { path: trash, message: err.message });
        Ok(Retirement { removed: true, failure, size })
    }

    /// Delete oldest retired generations above cap, optionally evict idle current
    /// generations, and report what could not be enforced.
    pub fn gc(&self, opts: &GcOptions, mut evict_idle: Option<&mut IdleEvictor<'_>>) -> RkResult<GcReport> {
        if opts.cap_bytes == Some(0) {
            return Err(RkError::coded(ErrorCode::ConfigInvalid, "gc capBytes must be a positive integer or null"));
        }
        let now = crate::time::ms_from_iso(&self.timestamp()).unwrap_or(0);
        let mut skipped = SkipCounts::default();
        // Resume trash left pending by an earlier pass or a crash. A dry run deletes nothing: it only
        // measures what is pending, which stays charged against the cap.
        let resumed = if opts.dry_run { self.measure_trash()? } else { self.purge_trash()? };
        let survey = self.gc_survey(opts, now, &mut skipped)?;
        let Survey { total, advisory, mut retired, idle, dead, orphans, adopted, unsized_trees } = survey;
        let mut pass = Pass {
            opts,
            now,
            total,
            trash_charged: resumed.remaining_bytes,
            failures: resumed.failures.clone(),
            skipped,
            planned: Planned::default(),
            deleted: Vec::new(),
            evicted: Vec::new(),
            reclaimed_roots: Vec::new(),
            reclaimed_leaves: Vec::new(),
            advisory,
            unsized_trees,
        };
        let before_bytes = pass.charged();

        self.gc_dead_roots(&mut pass, &dead, &adopted)?;
        self.gc_orphan_leaves(&mut pass, &orphans)?;
        let budget = Budget::of(opts, pass.charged());
        self.gc_retired_generations(&mut pass, &budget, &mut retired)?;
        let no_idle_evictor = evict_idle.is_none();
        let idle_outcome = match evict_idle.as_mut() {
            Some(evict) => self.gc_idle_current(&mut pass, &budget, &idle, &mut **evict),
            None => IdleOutcome::default(),
        };
        self.gc_report(pass, before_bytes, &budget, &idle, idle_outcome, no_idle_evictor)
    }

    /// Walks every workspace and measures its generations, sorting them into the candidates each tier acts on. A corrupt workspace is
    /// skipped, never deleted.
    fn gc_survey(&self, opts: &GcOptions, now: u64, skipped: &mut SkipCounts) -> RkResult<Survey> {
        let paths = self.paths();
        let mut total: u64 = 0;
        let mut advisory = 0usize;
        let mut retired: Vec<Retired> = Vec::new();
        let mut idle: Vec<IdleCandidate> = Vec::new();
        let mut dead: Vec<DeadRoot> = Vec::new();
        let mut orphans: Vec<Orphan> = Vec::new();
        let mut adopted: HashSet<String> = HashSet::new();
        let mut unsized_trees: Vec<TrashFailure> = Vec::new();

        let workspaces = std::fs::read_dir(&paths.workspaces).map_err(|e| fsops::io_err(&paths.workspaces, e))?;
        let mut workspace_dirs = Vec::new();
        for entry in workspaces {
            let entry = entry.map_err(|e| fsops::io_err(&paths.workspaces, e))?;
            if !entry.file_type().is_ok_and(|t| t.is_dir()) {
                continue;
            }
            let key = entry.file_name().to_string_lossy().into_owned();
            let dir = entry.path();
            if let Some(a) = read_json::<Adoption>(&dir.join(ADOPTION_FILE)).ok().flatten() {
                if a.result == "adopted" {
                    if let Some(k) = a.key {
                        adopted.insert(k);
                    }
                }
            }
            workspace_dirs.push((key, dir));
        }
        for (key, dir) in workspace_dirs {
            let state_path = dir.join(STATE_FILE);
            // A corrupt workspace is skipped, never deleted.
            let Some(state) = read_json::<State>(&state_path).ok().flatten() else { continue };
            let identity = read_json::<Identity>(&dir.join(IDENTITY_FILE)).ok().flatten();
            let gens_dir = dir.join("g");
            let gens = match std::fs::read_dir(&gens_dir) {
                Ok(g) => g.flatten().collect::<Vec<_>>(),
                Err(e) if e.kind() == std::io::ErrorKind::NotFound => Vec::new(),
                Err(e) => return Err(fsops::io_err(&gens_dir, e)),
            };
            let mut ws_bytes = 0u64;
            let mut any_active = false;
            let mut current_idle: Option<IdleCandidate> = None;
            let mut ws_modified = 0u64;
            for gen_entry in gens {
                let name = gen_entry.file_name().to_string_lossy().into_owned();
                let Some(generation) = generation_of(&name) else { continue };
                if !gen_entry.file_type().is_ok_and(|t| t.is_dir()) {
                    continue;
                }
                let path = gen_entry.path();
                let modified = fsops::mtime_ms(&path);
                ws_modified = ws_modified.max(modified);
                let is_current = generation == state.current_generation;
                let in_use = state.is_in_use(generation);
                let pinned = state.is_pinned(generation);
                any_active |= in_use;
                if in_use {
                    skipped.active += 1;
                } else if pinned {
                    skipped.pinned += 1;
                }
                let measured_here = state.last_measured_generation == Some(generation);
                let dirty = state.size_dirty == Some(true);
                let mut size_unknown = false;
                let size = if is_current && !dirty && measured_here && state.last_measured_bytes.is_some() {
                    state.last_measured_bytes.unwrap_or(0)
                } else if in_use {
                    // Leased trees are being written; never walk them.
                    advisory += 1;
                    if measured_here {
                        state.last_measured_bytes.unwrap_or(0)
                    } else {
                        0
                    }
                } else {
                    // One unreadable tree must not abort maintenance for the whole host: it keeps
                    // its last measurement charged, is never offered for deletion, and is counted.
                    match directory_size(&path) {
                        Ok(size) => size,
                        Err(err) => {
                            size_unknown = true;
                            skipped.unknown_size += 1;
                            unsized_trees.push(TrashFailure { path: path.clone(), message: err.message });
                            if measured_here {
                                state.last_measured_bytes.unwrap_or(0)
                            } else {
                                0
                            }
                        }
                    }
                };
                total += size;
                ws_bytes += size;
                if is_current {
                    // Recording a measurement stamps `updatedAt`; the idle candidate must carry the stamp
                    // it will be revalidated against, or eviction would veto itself.
                    let mut revalidate_updated_at = state.updated_at.clone();
                    if let (false, false, false, Some(root)) = (opts.dry_run, in_use, size_unknown, identity.as_ref()) {
                        if (!measured_here || dirty) && self.resolves_to(Path::new(&root.canonical_root), &key) {
                            if let Ok(recorded) = self.record_measured(Path::new(&root.canonical_root), generation, size) {
                                revalidate_updated_at = recorded.updated_at;
                            }
                        }
                    }
                    if let (false, Some(root)) = (in_use || pinned || size_unknown, identity.as_ref()) {
                        current_idle = Some(IdleCandidate {
                            workspace_key: key.clone(),
                            canonical_root: root.canonical_root.clone(),
                            generation,
                            size_bytes: size,
                            last_used_at: state.last_used_at.clone(),
                            updated_at: state.updated_at.clone(),
                            revalidate_updated_at,
                            modified_ms: modified,
                            reason: String::new(),
                            recent_builds: state.recent_builds.clone(),
                            goal_bytes: None,
                            plan_only: false,
                        });
                    }
                    // A persisted leaf makes its sibling unreachable: reclaim it on its own.
                    if !in_use && !pinned {
                        if let Some(leaf) = state.leaves.as_ref().and_then(|l| l.get(&name)) {
                            let other = if leaf.leaf == "t" { path.join("target") } else { path.join("t") };
                            // An orphan that cannot be read or sized is left alone; it never aborts the pass.
                            if fsops::non_empty_dir(&other).unwrap_or(false) {
                                if let Ok(other_size) = directory_size(&other) {
                                    orphans.push(Orphan { key: key.clone(), generation, leaf: leaf.leaf.clone(), path: other, size: other_size, modified_ms: modified });
                                }
                            }
                        }
                    }
                } else if !in_use && !pinned && !size_unknown {
                    retired.push(Retired { key: key.clone(), generation, path: path.clone(), size, modified_ms: modified });
                }
            }

            // Source-root presence. Only an absence observed twice, separated by the
            // absence grace, counts as dead. Any error reading the root is "unknown". A root moved
            // away and replaced by a symlink is absent: builds there resolve to another workspace.
            let presence = match identity.as_ref() {
                // A pinned generation (a live consumer, an unreaped writer) keeps its workspace whatever its root says.
                Some(root) if !any_active && state.pins.is_empty() => match fsops::root_absence(Path::new(&root.canonical_root)) {
                    Ok(None) => RootPresence::Present,
                    // Adopted sub-manifests resolve elsewhere by design; while their directory still exists on disk,
                    // treat them as present so they are offered for idle eviction and ranked normally instead of sitting in `dead`.
                    Ok(Some(fsops::RootAbsence::Elsewhere)) if adopted.contains(&key) && Path::new(&root.canonical_root).exists() => RootPresence::Present,
                    Ok(Some(absence)) => RootPresence::Absent(absence),
                    Err(_) => RootPresence::Unknown,
                },
                _ => RootPresence::Present,
            };
            match (presence, identity.as_ref()) {
                (RootPresence::Absent(absence), Some(root)) => {
                    let (observations, first_ms) = self.observe_absence(&key, &state_path, now, opts.dry_run)?;
                    let settled = opts.settled_absence_is_dead && absence != fsops::RootAbsence::Unsettled;
                    if settled || (observations >= 2 && now.saturating_sub(first_ms) >= opts.absence_grace_ms) {
                        let fallback = crate::time::ms_or_zero(state.updated_at.as_deref());
                        dead.push(DeadRoot {
                            key: key.clone(),
                            canonical_root: root.canonical_root.clone(),
                            directory: dir.clone(),
                            size: ws_bytes,
                            modified_ms: if fallback > 0 { fallback } else { ws_modified },
                        });
                    } else {
                        skipped.dead_root_pending += 1;
                    }
                }
                (RootPresence::Present, _) => {
                    if !opts.dry_run && state.missing_root.is_some() {
                        self.clear_absence(&key, &state_path)?;
                    }
                    if let Some(c) = current_idle {
                        idle.push(c);
                    }
                }
                (RootPresence::Unknown, _) => skipped.root_unknown += 1,
                (RootPresence::Absent(_), None) => {}
            }
        }
        Ok(Survey { total, advisory, retired, idle, dead, orphans, adopted, unsized_trees })
    }

    /// Tier 1. Dead roots: whole workspace directories whose source root is gone.
    fn gc_dead_roots(&self, pass: &mut Pass<'_>, dead: &[DeadRoot], adopted: &HashSet<String>) -> RkResult<()> {
        let opts = pass.opts;
        for candidate in dead {
            if adopted.contains(&candidate.key) {
                pass.skipped.dead_root_pending += 1;
                continue;
            }
            if opts.grace_ms > 0 && candidate.modified_ms > 0 && pass.now.saturating_sub(candidate.modified_ms) < opts.grace_ms {
                pass.skipped.dead_root_pending += 1;
                continue;
            }
            let root_path = PathBuf::from(&candidate.canonical_root);
            let entry = ReclaimedRoot { workspace_key: candidate.key.clone(), canonical_root: candidate.canonical_root.clone(), size_bytes: candidate.size };
            if opts.dry_run {
                pass.planned.dead_roots.push(entry);
                pass.total = pass.total.saturating_sub(candidate.size);
                continue;
            }
            let retirement = match self.retire_path(&candidate.key, &candidate.key, &candidate.directory, candidate.size, || {
                let fresh = read_json::<State>(&candidate.directory.join(STATE_FILE)).ok().flatten();
                if fresh.as_ref().is_some_and(|f| f.active.is_some() || !f.residents.is_empty() || !f.pins.is_empty()) {
                    return Ok(false);
                }
                Ok(!fsops::canonical_root_present(&root_path)?)
            }) {
                Ok(retirement) => retirement,
                Err(err) => {
                    pass.failures.push(TrashFailure { path: candidate.directory.clone(), message: err.message });
                    continue;
                }
            };
            let removed = retirement.settle(&mut pass.failures, &mut pass.trash_charged);
            if removed {
                pass.total = pass.total.saturating_sub(candidate.size);
                pass.reclaimed_roots.push(entry);
            }
        }
        Ok(())
    }

    /// Tier 2. Orphan leaves: the sibling of the persisted leaf.
    fn gc_orphan_leaves(&self, pass: &mut Pass<'_>, orphans: &[Orphan]) -> RkResult<()> {
        let opts = pass.opts;
        for candidate in orphans {
            if opts.grace_ms > 0 && candidate.modified_ms > 0 && pass.now.saturating_sub(candidate.modified_ms) < opts.grace_ms {
                continue;
            }
            let entry = ReclaimedLeaf { workspace_key: candidate.key.clone(), generation: candidate.generation, path: candidate.path.clone(), size_bytes: candidate.size };
            if opts.dry_run {
                pass.planned.orphan_leaves.push(entry);
                pass.total = pass.total.saturating_sub(candidate.size);
                continue;
            }
            let state_path = self.paths().workspaces.join(&candidate.key).join(STATE_FILE);
            let removed = self
                .retire_path(&candidate.key, &format!("{}-{}-orphan", candidate.key, generation_name(candidate.generation)), &candidate.path, candidate.size, || {
                    let Some(fresh) = read_json::<State>(&state_path).ok().flatten() else { return Ok(false) };
                    let leaf_ok = fresh.leaves.as_ref().and_then(|l| l.get(&generation_name(candidate.generation))).is_some_and(|l| l.leaf == candidate.leaf);
                    if fresh.active.is_some() || !fresh.residents.is_empty() || fresh.current_generation != candidate.generation || !leaf_ok || fresh.is_pinned(candidate.generation) {
                        return Ok(false);
                    }
                    let mut next = fresh;
                    next.size_dirty = Some(true);
                    next.updated_at = Some(self.timestamp());
                    write_json(&state_path, &next)?;
                    Ok(true)
                })?
                .settle(&mut pass.failures, &mut pass.trash_charged);
            if removed {
                pass.total = pass.total.saturating_sub(candidate.size);
                pass.reclaimed_leaves.push(entry);
            }
        }
        Ok(())
    }

    /// Tier 3. Retire generations above cap, oldest first. Never a current, active, resident or pinned one.
    fn gc_retired_generations(&self, pass: &mut Pass<'_>, budget: &Budget, retired: &mut [Retired]) -> RkResult<()> {
        let opts = pass.opts;
        let Some(goal) = budget.goal else { return Ok(()) };
        retired.sort_by(|a, b| a.modified_ms.cmp(&b.modified_ms).then_with(|| a.path.cmp(&b.path)));
        for candidate in retired.iter() {
            if pass.charged() <= goal {
                break;
            }
            if opts.grace_ms > 0 && candidate.modified_ms > 0 && pass.now.saturating_sub(candidate.modified_ms) < opts.grace_ms {
                pass.skipped.grace += 1;
                continue;
            }
            if opts.dry_run {
                pass.planned.deleted.push(Deleted { workspace_key: candidate.key.clone(), generation: candidate.generation, size_bytes: candidate.size });
                pass.total = pass.total.saturating_sub(candidate.size);
                continue;
            }
            let state_path = self.paths().workspaces.join(&candidate.key).join(STATE_FILE);
            let removed = self
                .retire_path(&candidate.key, &format!("{}-{}", candidate.key, generation_name(candidate.generation)), &candidate.path, candidate.size, || {
                    let Some(fresh) = read_json::<State>(&state_path).ok().flatten() else { return Ok(false) };
                    Ok(!(fresh.current_generation == candidate.generation || fresh.is_in_use(candidate.generation) || fresh.is_pinned(candidate.generation)))
                })?
                .settle(&mut pass.failures, &mut pass.trash_charged);
            if removed {
                pass.total = pass.total.saturating_sub(candidate.size);
                pass.deleted.push(Deleted { workspace_key: candidate.key.clone(), generation: candidate.generation, size_bytes: candidate.size });
            }
        }
        Ok(())
    }

    /// Tier 4. Idle current generations: stale first, then LRU under budget/pressure.
    fn gc_idle_current(&self, pass: &mut Pass<'_>, budget: &Budget, idle: &[IdleCandidate], evict: &mut IdleEvictor<'_>) -> IdleOutcome {
        let opts = pass.opts;
        let now = pass.now;
        let mut out = IdleOutcome::default();
        let mut grace_keys: HashSet<String> = HashSet::new();
        let mut ordered: Vec<IdleCandidate> = idle.iter().filter(|c| c.size_bytes > 0).cloned().collect();
        let tiers: std::collections::HashMap<String, u8> = ordered.iter().map(|c| (c.workspace_key.clone(), eviction_tier(&c.canonical_root, &opts.primary_roots))).collect();
        let tier = |c: &IdleCandidate| tiers.get(&c.workspace_key).copied().unwrap_or(0);
        // Only primary checkouts are ranked; every other tier keeps plain LRU. The protection budget is a share
        // of the effective cap, below the 90% goal, so protection alone never blocks reaching the goal.
        let mut ranking = opts.keep_score.as_ref().map(|policy| {
            let units: Vec<keep_score::RankInput> = ordered.iter().filter(|c| tier(c) == TIER_PRIMARY).map(|c| keep_score::RankInput { candidate: c, lru_ms: idle_lru_ms(c) }).collect();
            let protect = budget.effective_cap.map_or(0, |cap| (u128::from(cap) * u128::from(policy.protect_percent) / 100) as u64);
            keep_score::rank(&units, now, policy, protect)
        });
        ordered.sort_by(|a, b| {
            tier(a)
                .cmp(&tier(b))
                .then_with(|| ranking.as_ref().map_or(std::cmp::Ordering::Equal, |r| r.order(&a.workspace_key, &b.workspace_key)))
                .then_with(|| idle_lru_ms(a).cmp(&idle_lru_ms(b)))
                .then_with(|| a.workspace_key.cmp(&b.workspace_key))
        });
        for c in &ordered {
            // A warm repository is not stale however long it idles; only the free floor takes it.
            if ranking.as_ref().is_some_and(|r| r.is_pinned(&c.workspace_key)) {
                continue;
            }
            let window = if tier(c) == TIER_PRIMARY { opts.primary_stale_ms.unwrap_or(opts.stale_ms) } else { opts.stale_ms };
            if now.saturating_sub(idle_lru_ms(c)) > window.max(opts.grace_ms) {
                try_evict(evict, pass, &mut out, c, "stale-idle-eviction", None);
            }
        }
        // With primary roots set, nothing but an app's primary checkout keeps a warm target: scratch, temp,
        // test fixtures, clones, worktrees and gone sources are evicted once idle past grace, cap or not.
        if !opts.primary_roots.is_empty() {
            for c in &ordered {
                if tier(c) == TIER_PRIMARY || out.evicted_keys.contains(&c.workspace_key) || out.attempted.contains(&c.workspace_key) {
                    continue;
                }
                if now.saturating_sub(idle_touched_ms(c)) >= opts.grace_ms {
                    try_evict(evict, pass, &mut out, c, "ephemeral-eviction", None);
                }
            }
        }
        if let Some(goal) = budget.goal {
            // Counted at the start so the figures do not depend on where the loop stops.
            if let (false, Some(r)) = (budget.pressure, ranking.as_ref()) {
                pass.skipped.primary_protected = r.pinned_count();
                pass.skipped.top_k_kept = r.top_k_count(&out.evicted_keys);
            }
            for c in &ordered {
                if pass.charged() <= goal {
                    break;
                }
                if out.evicted_keys.contains(&c.workspace_key) || out.attempted.contains(&c.workspace_key) {
                    continue;
                }
                if opts.grace_ms > 0 && now.saturating_sub(idle_touched_ms(c)) < opts.grace_ms {
                    pass.skipped.grace += 1;
                    grace_keys.insert(c.workspace_key.clone());
                    continue;
                }
                // A warm repository and the best-scoring targets keep their warm target for the cache budget;
                // only real disk pressure (the free-space floor) may take them.
                if !budget.pressure && ranking.as_ref().is_some_and(|r| r.is_kept(&c.workspace_key)) {
                    continue;
                }
                let reason = if budget.pressure { "disk-floor-eviction" } else { "cache-budget-eviction" };
                let still_needed = pass.charged().saturating_sub(goal);
                try_evict(evict, pass, &mut out, c, reason, Some(still_needed));
            }
        }
        // Fallback: if unit-level eviction declined on idle, unpinned, non-active targets outside grace and
        // we remain over the effective cap, retire whole idle target directories in lowest-score / oldest-LRU order.
        if let Some(effective_cap) = budget.effective_cap {
            if pass.charged() > effective_cap {
                for c in &ordered {
                    if pass.charged() <= effective_cap {
                        break;
                    }
                    if out.evicted_keys.contains(&c.workspace_key) || !out.attempted.contains(&c.workspace_key) {
                        continue;
                    }
                    if opts.grace_ms > 0 && now.saturating_sub(idle_touched_ms(c)) < opts.grace_ms {
                        continue;
                    }
                    if !budget.pressure && ranking.as_ref().is_some_and(|r| r.is_kept(&c.workspace_key)) {
                        continue;
                    }
                    let Some(decline_reason) = self.evict_fallback_decline_reason(c, opts.grace_ms) else {
                        continue;
                    };
                    self.retire_idle_target_fallback(pass, &mut out, c, budget.pressure, decline_reason);
                }
            }
        }
        for c in &ordered {
            if out.attempted.contains(&c.workspace_key) && !out.evicted_keys.contains(&c.workspace_key) {
                if let Some(reason) = self.evict_decline_reason(c, opts.grace_ms) {
                    out.decline_reasons.insert(reason);
                }
            }
        }
        // What the floor would have been allowed to take, so an operator sees the exposure before arming it.
        if budget.under_floor && !budget.pressure {
            pass.skipped.pressure_unarmed = ordered
                .iter()
                .filter(|c| !out.evicted_keys.contains(&c.workspace_key) && !out.attempted.contains(&c.workspace_key))
                .filter(|c| opts.grace_ms == 0 || now.saturating_sub(idle_touched_ms(c)) >= opts.grace_ms)
                .count();
        }
        if let Some(r) = ranking.as_mut() {
            r.settle(&out.evicted_keys, &out.attempted, &grace_keys, opts.dry_run);
            out.keep_report = Some((r.protect_budget_bytes, r.protected_bytes));
        }
        out.keep_ranking = ranking.map(keep_score::Ranking::into_ranks).unwrap_or_default();
        out
    }

    /// Exact decline token from unit-level eviction for an idle candidate, if it declined cleanly.
    fn evict_decline_reason(&self, candidate: &IdleCandidate, grace_ms: u64) -> Option<crate::evict::Declined> {
        if !self.resolves_to(Path::new(&candidate.canonical_root), &candidate.workspace_key) {
            return None;
        }
        let options = candidate_options(candidate, grace_ms);
        match self.plan_unit_eviction(Path::new(&candidate.canonical_root), &options) {
            Ok(Err(reason)) => Some(reason),
            _ => None,
        }
    }

    /// Decline reasons eligible for whole-target fallback eviction when still over the effective cap.
    fn evict_fallback_decline_reason(&self, candidate: &IdleCandidate, grace_ms: u64) -> Option<crate::evict::Declined> {
        self.evict_decline_reason(candidate, grace_ms).filter(|reason| matches!(*reason, "nothing-stale" | "no-good-build-recorded"))
    }

    /// Retire one idle, unpinned, non-active target directory when unit-level eviction declined.
    /// A single rename error is recorded in `pass.failures` and never aborts the `gc()` pass.
    fn retire_idle_target_fallback(&self, pass: &mut Pass<'_>, out: &mut IdleOutcome, c: &IdleCandidate, pressure: bool, decline_reason: &str) {
        let base_reason = if pressure { "disk-floor-eviction" } else { "cache-budget-eviction" };
        let reason = format!("{base_reason}:{decline_reason}");
        if pass.opts.dry_run {
            pass.total = pass.total.saturating_sub(c.size_bytes);
            let mut planned = c.clone();
            planned.reason = reason;
            pass.planned.evicted.push(planned);
            out.evicted_keys.insert(c.workspace_key.clone());
            return;
        }
        let ws_dir = self.paths().workspaces.join(&c.workspace_key);
        let state_path = ws_dir.join(STATE_FILE);
        let Some(snapshot_state) = read_json::<State>(&state_path).ok().flatten() else {
            return;
        };
        if snapshot_state.current_generation != c.generation || snapshot_state.active.is_some() || !snapshot_state.residents.is_empty() || snapshot_state.is_pinned(c.generation) {
            return;
        }
        let Ok(layout) = self.layout(&ws_dir, c.generation, &snapshot_state) else {
            return;
        };
        if !std::fs::symlink_metadata(&layout.target).is_ok_and(|meta| meta.is_dir()) {
            return;
        }
        let reclaimed_bytes = directory_size(&layout.target).unwrap_or(c.size_bytes).min(c.size_bytes);
        let label = format!("{}-{}-target", c.workspace_key, generation_name(c.generation));
        let trash = match self.transition(&c.workspace_key, || {
            let Some(fresh) = read_json::<State>(&state_path).ok().flatten() else {
                return Ok(None);
            };
            if fresh.current_generation != c.generation
                || fresh.active.is_some()
                || !fresh.residents.is_empty()
                || fresh.is_pinned(c.generation)
                || fresh.updated_at != c.revalidate_updated_at
                || fresh.last_used_at != c.last_used_at
            {
                return Ok(None);
            }
            let touched = crate::time::ms_or_zero(fresh.last_used_at.as_deref()).max(crate::time::ms_or_zero(fresh.updated_at.as_deref()));
            let check_now = crate::time::ms_from_iso(&self.timestamp()).unwrap_or(pass.now);
            if pass.opts.grace_ms > 0 && touched > 0 && check_now.saturating_sub(touched) < pass.opts.grace_ms {
                return Ok(None);
            }
            if !self.resolves_to(Path::new(&c.canonical_root), &c.workspace_key) {
                return Ok(None);
            }
            if !std::fs::symlink_metadata(&layout.target).is_ok_and(|meta| meta.is_dir()) {
                return Ok(None);
            }
            let trash = self.discard_locked(&label, &layout.target)?;
            let mut next = fresh;
            next.size_dirty = Some(true);
            if next.last_measured_generation == Some(next.current_generation) {
                next.last_measured_bytes = Some(0);
            }
            write_json(&state_path, &next)?;
            Ok(Some(trash))
        }) {
            Ok(Some(trash)) => trash,
            Ok(None) => return,
            Err(err) => {
                pass.failures.push(TrashFailure { path: layout.target.clone(), message: err.message });
                return;
            }
        };
        let failure = self.remove_trash_entry(&trash).err().map(|err| TrashFailure { path: trash, message: err.message });
        let removed = Retirement { removed: true, failure, size: reclaimed_bytes }.settle(&mut pass.failures, &mut pass.trash_charged);
        if removed {
            pass.total = pass.total.saturating_sub(reclaimed_bytes);
            pass.evicted.push(Evicted {
                workspace_key: c.workspace_key.clone(),
                canonical_root: c.canonical_root.clone(),
                generation: c.generation,
                size_bytes: reclaimed_bytes,
                reason,
                units: Vec::new(),
                protected_units: 0,
                failed_units: 0,
            });
            out.evicted_keys.insert(c.workspace_key.clone());
        }
    }

    /// Settles the trash, which is ground truth for what remains charged, and assembles the report.
    fn gc_report(&self, mut pass: Pass<'_>, before_bytes: u64, budget: &Budget, idle: &[IdleCandidate], outcome: IdleOutcome, no_idle_evictor: bool) -> RkResult<GcReport> {
        let opts = pass.opts;
        let IdleOutcome { evicted_keys, attempted, decline_reasons, keep_ranking, keep_report } = outcome;
        pass.skipped.empty = idle.iter().filter(|c| c.size_bytes == 0).count();
        pass.skipped.evictor_declined = attempted.difference(&evicted_keys).count();
        pass.unsized_trees.truncate(20);
        let final_trash = if opts.dry_run { TrashPurge { remaining_bytes: pass.trash_charged, ..Default::default() } } else { self.purge_trash()? };
        pass.failures.extend(final_trash.failures.iter().cloned());
        pass.trash_charged = final_trash.remaining_bytes;
        let after_bytes = pass.charged();
        let idle_remaining = idle.iter().filter(|c| !evicted_keys.contains(&c.workspace_key) && c.size_bytes > 0).count();
        let skipped = pass.skipped;
        let unenforceable = budget.effective_cap.and_then(|c| {
            (after_bytes > c).then(|| {
                let mut reasons: Vec<String> = Vec::new();
                if no_idle_evictor && idle_remaining > 0 {
                    reasons.push("no-idle-evictor".to_owned());
                }
                for (count, reason) in [
                    (skipped.evictor_declined, "idle-eviction-declined"),
                    (skipped.active, "generations-active"),
                    (skipped.pinned, "generations-pinned"),
                    (skipped.grace, "within-grace"),
                    (skipped.primary_protected, "primary-protected"),
                    (skipped.top_k_kept, "top-k-protected"),
                    (skipped.unknown_size, "unknown-size"),
                ] {
                    if count > 0 {
                        reasons.push(reason.to_owned());
                    }
                }
                if skipped.evictor_declined > 0 {
                    for reason in &decline_reasons {
                        reasons.push(format!("idle-eviction-declined:{reason}"));
                    }
                }
                if reasons.is_empty() {
                    reasons.push("no-idle-candidates".to_owned());
                }
                Unenforceable { over_by_bytes: after_bytes - c, idle_candidates_remaining: idle_remaining, reasons }
            })
        });
        Ok(GcReport {
            dry_run: opts.dry_run,
            cap_bytes: opts.cap_bytes,
            effective_cap_bytes: budget.effective_cap,
            free_bytes: opts.free_bytes,
            free_floor_bytes: budget.floor,
            before_bytes,
            after_bytes,
            deleted: pass.deleted,
            evicted: pass.evicted,
            reclaimed_dead_roots: pass.reclaimed_roots,
            reclaimed_orphan_leaves: pass.reclaimed_leaves,
            planned: pass.planned,
            unenforceable,
            advisory_sized_trees: pass.advisory,
            trash_failures: pass.failures,
            skipped,
            unknown_size_trees: pass.unsized_trees,
            over_cap: budget.goal.is_some(),
            under_floor: budget.under_floor,
            pressure_armed: opts.pressure_armed,
            no_idle_evictor,
            trim: None,
            keep_ranking,
            protect_budget_bytes: keep_report.map(|(budget, _)| budget),
            protected_bytes: keep_report.map_or(0, |(_, bytes)| bytes),
        })
    }
}

/// What the survey found on disk, before any tier acts.
struct Survey {
    total: u64,
    advisory: usize,
    retired: Vec<Retired>,
    idle: Vec<IdleCandidate>,
    dead: Vec<DeadRoot>,
    orphans: Vec<Orphan>,
    adopted: HashSet<String>,
    unsized_trees: Vec<TrashFailure>,
}

/// The running state of one gc pass, shared by its tiers.
struct Pass<'a> {
    opts: &'a GcOptions,
    now: u64,
    total: u64,
    trash_charged: u64,
    failures: Vec<TrashFailure>,
    skipped: SkipCounts,
    planned: Planned,
    deleted: Vec<Deleted>,
    evicted: Vec<Evicted>,
    reclaimed_roots: Vec<ReclaimedRoot>,
    reclaimed_leaves: Vec<ReclaimedLeaf>,
    advisory: usize,
    unsized_trees: Vec<TrashFailure>,
}

impl Pass<'_> {
    /// Bytes charged against the cap: the generations still on disk plus the trash not yet purged.
    fn charged(&self) -> u64 {
        self.total + self.trash_charged
    }
}

/// The cap a pass enforces, fixed once the dead roots and orphan leaves are gone.
struct Budget {
    floor: Option<u64>,
    under_floor: bool,
    pressure: bool,
    effective_cap: Option<u64>,
    goal: Option<u64>,
}

impl Budget {
    /// Effective cap: configured ceiling, further bounded by keeping the free floor.
    fn of(opts: &GcOptions, charged: u64) -> Self {
        let free = opts.free_bytes;
        let floor = match (opts.free_floor_bytes, free) {
            (Some(f), Some(_)) if f > 0 => Some(f),
            _ => None,
        };
        // The floor shrinks the cap and lifts the pins only when the pass is armed (the broker arms every pass by default);
        // an unarmed pass would otherwise evict every idle target past grace, however the free space came to be held.
        let under_floor = matches!((floor, free), (Some(f), Some(free)) if free < f);
        let pressure = under_floor && opts.pressure_armed;
        let effective_cap = match (opts.cap_bytes, floor, free) {
            (None, _, _) => None,
            (Some(cap), Some(f), Some(free)) if opts.pressure_armed => Some(cap.min((charged + free).saturating_sub(f))),
            (Some(cap), _, _) => Some(cap),
        };
        let goal = effective_cap.and_then(|c| (charged > c).then(|| c * 9 / 10));
        Self { floor, under_floor, pressure, effective_cap, goal }
    }
}

/// What the idle tier did: the workspaces it evicted and the ones it only asked the evictor about.
#[derive(Default)]
struct IdleOutcome {
    evicted_keys: HashSet<String>,
    attempted: HashSet<String>,
    decline_reasons: BTreeSet<&'static str>,
    keep_ranking: Vec<KeepRank>,
    keep_report: Option<(u64, u64)>,
}

fn idle_lru_ms(c: &IdleCandidate) -> u64 {
    let ms = crate::time::ms_or_zero(c.last_used_at.as_deref());
    let ms = if ms == 0 { crate::time::ms_or_zero(c.updated_at.as_deref()) } else { ms };
    if ms == 0 {
        c.modified_ms
    } else {
        ms
    }
}

fn idle_touched_ms(c: &IdleCandidate) -> u64 {
    let s = crate::time::ms_or_zero(c.last_used_at.as_deref()).max(crate::time::ms_or_zero(c.updated_at.as_deref()));
    if s > 0 {
        s
    } else {
        c.modified_ms
    }
}

/// One attempt per workspace per pass. Eviction removes stale units inside the candidate's own target:
/// never a generation, never a unit of the current lockfile and toolchain (`evict.rs`). `goal_bytes` is what the pass
/// still needs from it (`None` for a time-based reason, which gives up every stale unit). A dry run
/// asks the same callback for the plan (`plan_only`), so its rows carry the bytes it would free.
fn try_evict(evict: &mut IdleEvictor<'_>, pass: &mut Pass<'_>, out: &mut IdleOutcome, c: &IdleCandidate, reason: &str, goal_bytes: Option<u64>) {
    let dry = pass.opts.dry_run;
    let mut with_reason = c.clone();
    with_reason.reason = reason.to_string();
    with_reason.goal_bytes = goal_bytes;
    with_reason.plan_only = dry;
    out.attempted.insert(c.workspace_key.clone());
    if let Some(result) = evict(&with_reason) {
        pass.total = pass.total.saturating_sub(result.size_bytes);
        if dry {
            with_reason.size_bytes = result.size_bytes;
            pass.planned.evicted.push(with_reason);
        } else {
            pass.evicted.push(result);
        }
        out.evicted_keys.insert(c.workspace_key.clone());
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::{LastGoodBuild, Leaf, SCHEMA_VERSION};
    use rustright_core::Clock;
    use std::collections::BTreeMap;
    use std::sync::Arc;

    struct FixedClock(u64);
    impl Clock for FixedClock {
        fn now_ms(&self) -> u64 {
            self.0
        }
    }

    fn write_blob(path: &Path, len: usize) {
        if let Some(parent) = path.parent() {
            std::fs::create_dir_all(parent).unwrap();
        }
        std::fs::write(path, vec![b'x'; len]).unwrap();
    }

    fn seed_workspace(state: &ThinState, root: &Path, target_bytes: usize, updated_at: &str, last_good: Option<LastGoodBuild>) -> String {
        let canon = rustright_core::canonicalize(root).unwrap();
        let canon_str = canon.to_string_lossy().into_owned();
        let key = crate::workspace_key(&canon_str);
        let ws_dir = state.paths().workspaces.join(&key);
        let target = ws_dir.join("g").join("001").join("target");
        std::fs::create_dir_all(&target).unwrap();
        write_blob(&target.join("artifact.bin"), target_bytes);
        write_json(&ws_dir.join(IDENTITY_FILE), &Identity { schema_version: SCHEMA_VERSION, key: key.clone(), canonical_root: canon_str }).unwrap();
        let mut leaves = BTreeMap::new();
        leaves.insert("001".to_owned(), Leaf { leaf: "target".to_owned(), reason: "test".to_owned(), selected_at: Some(updated_at.to_owned()) });
        let mut st = State::fresh(updated_at.to_owned());
        st.last_used_at = Some(updated_at.to_owned());
        st.leaves = Some(leaves);
        st.last_good_build = last_good;
        write_json(&ws_dir.join(STATE_FILE), &st).unwrap();
        key
    }

    #[test]
    fn adopted_sub_manifest_present_on_disk_is_idle_never_dead() {
        let temp = tempfile::tempdir().unwrap();
        let now_ms = 1_732_924_800_000u64;
        let old_iso = crate::time::iso_from_ms(now_ms - 10 * DAY_MS);
        let store = ThinState::open(temp.path(), None, Arc::new(FixedClock(now_ms))).unwrap();

        let repo = temp.path().join("pulse");
        let sub = repo.join("windows");
        std::fs::create_dir_all(repo.join(".git")).unwrap();
        std::fs::create_dir_all(&sub).unwrap();
        std::fs::write(repo.join("Cargo.lock"), "[[package]]\nname = \"demo\"\nversion = \"0.1.0\"\n").unwrap();

        let adopter_key = seed_workspace(&store, &repo, 128, &old_iso, None);
        let sub_key = seed_workspace(&store, &sub, 4096, &old_iso, None);
        write_json(
            &store.paths().workspaces.join(&adopter_key).join(ADOPTION_FILE),
            &Adoption {
                schema_version: SCHEMA_VERSION,
                result: "adopted".to_owned(),
                key: Some(sub_key.clone()),
                canonical_root: Some(rustright_core::canonicalize(&sub).unwrap().to_string_lossy().into_owned()),
                own_generation: Some(1),
                own_bytes: None,
                decided_at: old_iso,
                reason: None,
                candidates: None,
            },
        )
        .unwrap();

        let opts = GcOptions { cap_bytes: Some(512), grace_ms: 60_000, settled_absence_is_dead: true, ..Default::default() };
        let mut evictor = |c: &IdleCandidate| store.evict_candidate_for(c);
        let report = store.gc(&opts, Some(&mut evictor)).unwrap();
        assert!(report.reclaimed_dead_roots.is_empty(), "adopted sub-manifest must never be treated as dead root: {report:?}");
        assert!(report.evicted.iter().any(|e| e.workspace_key == sub_key && e.reason.contains("no-good-build-recorded")), "expected adopted sub-manifest fallback eviction: {report:?}");
        assert!(report.after_bytes <= 512, "after_bytes={} > 512", report.after_bytes);
    }

    #[test]
    fn over_cap_fallback_retires_idle_targets_in_lru_order_with_decline_reasons() {
        let temp = tempfile::tempdir().unwrap();
        let now_ms = 1_732_924_800_000u64;
        let store = ThinState::open(temp.path(), None, Arc::new(FixedClock(now_ms))).unwrap();

        let lock_bytes = b"[[package]]\nname = \"demo\"\nversion = \"0.1.0\"\n";
        let lock_sha = rustright_core::sha256_hex(lock_bytes);

        let ws1 = temp.path().join("ws1-no-good-build");
        let ws2 = temp.path().join("ws2-lock-changed");
        let ws3 = temp.path().join("ws3-nothing-stale");
        for ws in [&ws1, &ws2, &ws3] {
            std::fs::create_dir_all(ws).unwrap();
            std::fs::write(ws.join("Cargo.lock"), lock_bytes).unwrap();
        }
        let t1 = crate::time::iso_from_ms(now_ms - 5 * DAY_MS);
        let t2 = crate::time::iso_from_ms(now_ms - 4 * DAY_MS);
        let t3 = crate::time::iso_from_ms(now_ms - 3 * DAY_MS);

        let k1 = seed_workspace(&store, &ws1, 1000, &t1, None);
        let k2 = seed_workspace(
            &store,
            &ws2,
            1000,
            &t2,
            Some(LastGoodBuild { generation: 1, toolchain: "t".into(), cargo_lock_sha256: Some("0".repeat(64)), at: t2.clone(), rustc: None, profile: None, target: None }),
        );
        let k3 = seed_workspace(
            &store,
            &ws3,
            1000,
            &t3,
            Some(LastGoodBuild { generation: 1, toolchain: "t".into(), cargo_lock_sha256: Some(lock_sha), at: t3.clone(), rustc: None, profile: None, target: None }),
        );

        let opts = GcOptions { cap_bytes: Some(1000), grace_ms: 60_000, ..Default::default() };
        let mut evictor = |c: &IdleCandidate| store.evict_candidate_for(c);
        let report = store.gc(&opts, Some(&mut evictor)).unwrap();

        assert!(report.after_bytes <= 1000, "expected <= 1000 bytes, got {}", report.after_bytes);
        assert_eq!(report.evicted.len(), 2, "expected oldest 2 of 3 targets retired: {:?}", report.evicted);
        assert_eq!(report.evicted[0].workspace_key, k1);
        assert_eq!(report.evicted[0].reason, "cache-budget-eviction:no-good-build-recorded");
        assert_eq!(report.evicted[1].workspace_key, k2);
        // ws2's lockfile changed since its last good build: stale is now judged against the current
        // `Cargo.lock` (evict.rs `plan_current_target`), whose units this target has none of, so the
        // decline is `nothing-stale` and the whole-target fallback retires it.
        assert_eq!(report.evicted[1].reason, "cache-budget-eviction:nothing-stale");
        assert!(store.paths().workspaces.join(&k3).join("g").join("001").join("target").is_dir());
    }

    #[test]
    fn dead_root_rename_error_does_not_abort_gc_pass() {
        let temp = tempfile::tempdir().unwrap();
        let now_ms = 1_732_924_800_000u64;
        let old_iso = crate::time::iso_from_ms(now_ms - 10 * DAY_MS);
        let store = ThinState::open(temp.path(), None, Arc::new(FixedClock(now_ms))).unwrap();

        let parent = temp.path().join("projects");
        std::fs::create_dir_all(parent.join("sibling")).unwrap();
        let gone_one = parent.join("gone-one");
        let gone_two = parent.join("gone-two");
        std::fs::create_dir_all(&gone_one).unwrap();
        std::fs::create_dir_all(&gone_two).unwrap();
        let k1 = seed_workspace(&store, &gone_one, 512, &old_iso, None);
        let k2 = seed_workspace(&store, &gone_two, 512, &old_iso, None);
        std::fs::remove_dir_all(&gone_one).unwrap();
        std::fs::remove_dir_all(&gone_two).unwrap();

        // Replace `ws/<k1>/g` or make `k1` directory un-deletable by removing `k1`? Removing `k1` before `gc` means
        // `contained_for_delete` in `retire_path` would fail with NotFound if `k1` vanished mid-pass, OR replacing `k1`
        // with a symlink fails `contained_for_delete` inside `retire_path` with an error!
        #[cfg(unix)]
        {
            let dir1 = store.paths().workspaces.join(&k1);
            let backup = temp.path().join("k1-real");
            std::fs::rename(&dir1, &backup).unwrap();
            std::os::unix::fs::symlink(&backup, &dir1).unwrap();
        }
        #[cfg(windows)]
        {
            // On Windows, `std::fs::rename` of a directory fails with ERROR_SHARING_VIOLATION when a file inside it
            // is opened without FILE_SHARE_DELETE (`share_mode(1)` = FILE_SHARE_READ only).
            use std::os::windows::fs::OpenOptionsExt;
            let _held = std::fs::OpenOptions::new().read(true).share_mode(1).open(store.paths().workspaces.join(&k1).join("g").join("001").join("target").join("artifact.bin")).unwrap();
            let opts = GcOptions { grace_ms: 0, settled_absence_is_dead: true, ..Default::default() };
            let report = store.gc(&opts, None).unwrap();
            assert!(!report.trash_failures.is_empty(), "expected rename failure recorded in trash_failures");
            assert!(report.reclaimed_dead_roots.iter().any(|r| r.workspace_key == k2), "expected k2 dead root still reclaimed: {report:?}");
        }
        #[cfg(unix)]
        {
            let opts = GcOptions { grace_ms: 0, settled_absence_is_dead: true, ..Default::default() };
            let report = store.gc(&opts, None).unwrap();
            assert!(report.reclaimed_dead_roots.iter().any(|r| r.workspace_key == k2), "expected k2 dead root reclaimed despite k1 error: {report:?}");
            let _ = k1;
        }
    }

    #[cfg(windows)]
    #[test]
    fn fallback_target_rename_error_does_not_abort_gc_pass() {
        use std::os::windows::fs::OpenOptionsExt;
        let temp = tempfile::tempdir().unwrap();
        let now_ms = 1_732_924_800_000u64;
        let store = ThinState::open(temp.path(), None, Arc::new(FixedClock(now_ms))).unwrap();
        let ws1 = temp.path().join("ws-locked");
        let ws2 = temp.path().join("ws-free");
        std::fs::create_dir_all(&ws1).unwrap();
        std::fs::create_dir_all(&ws2).unwrap();
        let t1 = crate::time::iso_from_ms(now_ms - 5 * DAY_MS);
        let t2 = crate::time::iso_from_ms(now_ms - 4 * DAY_MS);
        let k1 = seed_workspace(&store, &ws1, 1000, &t1, None);
        let k2 = seed_workspace(&store, &ws2, 1000, &t2, None);

        let _held = std::fs::OpenOptions::new().read(true).share_mode(1).open(store.paths().workspaces.join(&k1).join("g").join("001").join("target").join("artifact.bin")).unwrap();
        let opts = GcOptions { cap_bytes: Some(1000), grace_ms: 60_000, ..Default::default() };
        let mut evictor = |c: &IdleCandidate| store.evict_candidate_for(c);
        let report = store.gc(&opts, Some(&mut evictor)).unwrap();
        assert!(!report.trash_failures.is_empty(), "expected target rename failure recorded");
        assert!(report.evicted.iter().any(|e| e.workspace_key == k2), "expected k2 fallback target retired despite k1 rename error: {report:?}");
    }
}
