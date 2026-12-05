//! In-target trim of provably obsolete rustc incremental state (ADR-0003 slice 1).
//!
//! rustc keeps `<target>/<triple>/<profile>/incremental/<crate>-<id>/s-<start>-<rand>-<hash>/` session directories,
//! each guarded by `s-<start>-<rand>.lock`. From 1.80.0 to 1.99.0 a compile reads only the finalized session with
//! the greatest start timestamp (an older one is a fallback when copying the newest fails), and never a `-working`
//! one, so every older finalized session and every old abandoned `-working` session is dead weight (Sage R-1).
//!
//! This module chooses sessions exactly as rustc's `persist/fs.rs` parses them, takes each victim's lock with
//! rustc's own primitive (`trim_sys`), and moves victims into the GC trash under a write-ahead journal:
//!
//! 1. `plan_target` (no exclusion): find sessions, measure them.
//! 2. `trim_apply` (the caller holds the workspace's Write permit): re-plan, journal every move, then per victim
//!    lock, re-verify and rename. A victim that cannot be locked, changed or cannot be renamed is skipped and counted.
//! 3. The GC pass that follows purges the trash; `trim_finish` then removes the complete journals whose trash is gone.
//!
//! Recovery rolls forward: an incomplete journal's remaining moves are finished (each re-locked and re-verified), or
//! tolerated when the source is gone. It runs before GC's first purge (the broker calls it inside the restart-recovery
//! gate that already guards GC).

use crate::fsops::{self, contained_for_delete, io_err, read_json, write_json};
use crate::lifecycle::fresh_id;
use crate::model::{Identity, State, TrimStatus, IDENTITY_FILE, STATE_FILE};
use crate::trim_sys::{file_info, FileKey, SessionLock};
use crate::{generation_name, ThinState};
use rustright_core::RkResult;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::any::Any;
use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};

/// Directory of the trim journals, under the data root's `rightkit-build-control`.
pub const TRIM_DIR: &str = "trim";
const JOURNAL_SCHEMA_VERSION: u32 = 1;
/// rustc's own rule: a `-working` session is collected only when at least ten seconds old.
const WORKING_MIN_AGE_MS: u64 = 10_000;
/// A workspace is trimmed at most this often, unless the targets are over the cap.
const TRIM_INTERVAL_MS: u64 = 3_600_000;
/// Over the cap, a workspace may be trimmed again after this long. Without a floor every artifact-writing job's
/// GC pass would rescan every target.
const OVER_CAP_INTERVAL_MS: u64 = 600_000;
/// Consecutive passes that found a workspace busy before `TARGET_TRIM_STARVED` is reported (every multiple after).
/// The same count of passes that left a session with another process and moved nothing is reported as
/// `TARGET_TRIM_LOCKED_STREAK`.
pub const TRIM_STARVED_STREAK: u32 = 24;
/// Victims moved per hold of the Write permit and the transition lock; between chunks a queued build can start (Oracle N-2).
pub(crate) const TRIM_CHUNK: usize = 256;
/// Incremental session directories are looked for this deep below the target root (`<triple>/<profile>`).
const MAX_PROFILE_DEPTH: usize = 2;

const STATE_PLANNED: &str = "planned";
const STATE_COMPLETE: &str = "complete";
const STATE_PURGED: &str = "purged";

// ---------------------------------------------------------------------------
// rustc's session naming (`rustc_incremental::persist::fs`)
// ---------------------------------------------------------------------------

/// A session directory name, parsed the way rustc parses it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct SessionName {
    /// Start timestamp in microseconds: the second name field, base 36 (`extract_timestamp_from_session_dir`).
    pub(crate) micros: u64,
    /// `is_finalized`: the name does not end in `-working`.
    pub(crate) finalized: bool,
    /// `lock_file_path`: the first three fields plus `.lock`.
    pub(crate) lock_name: String,
}

/// `None` for anything rustc would not treat as a session directory with a readable timestamp: such an entry is
/// never touched. Requires the `s-` prefix, no `.lock` suffix, exactly three dashes and a base-36 `u64` second field
/// (the checks of `is_session_directory` and `extract_timestamp_from_session_dir`), and a non-empty fourth field.
pub(crate) fn parse_session_name(name: &str) -> Option<SessionName> {
    if !name.starts_with("s-") || name.ends_with(".lock") {
        return None;
    }
    let dashes: Vec<usize> = name.match_indices('-').map(|(index, _)| index).collect();
    if dashes.len() != 3 || dashes[2] + 1 >= name.len() {
        return None;
    }
    let stem = &name[..dashes[2]];
    // rustc builds the lock path with `with_extension("lock")`, which would replace a dotted tail.
    if stem.contains('.') {
        return None;
    }
    let micros = u64::from_str_radix(&name[dashes[0] + 1..dashes[1]], 36).ok()?;
    Some(SessionName { micros, finalized: !name.ends_with("-working"), lock_name: format!("{stem}.lock") })
}

/// rustc's release of the toolchain that last built `target`, from the `release:` line of `.rustc_info.json`
/// (Cargo's cache of `rustc -vV`). `None` when absent, unreadable or ambiguous.
pub(crate) fn rustc_release(target: &Path) -> Option<String> {
    let text = std::fs::read_to_string(target.join(".rustc_info.json")).ok()?;
    let value: Value = serde_json::from_str(&text).ok()?;
    let outputs = value.get("outputs")?.as_object()?;
    let mut found: Vec<String> = Vec::new();
    for output in outputs.values() {
        let Some(stdout) = output.get("stdout").and_then(Value::as_str) else { continue };
        if let Some(release) = stdout.lines().find_map(|line| line.strip_prefix("release: ")) {
            found.push(release.trim().to_string());
        }
    }
    found.sort();
    found.dedup();
    match found.as_slice() {
        [release] => Some(release.clone()),
        _ => None,
    }
}

/// Whether `release` is a stable `X.Y.Z` in 1.80.0 to 1.99.0, the range whose rustc source Sage read (R-1).
/// A prerelease (`1.99.0-nightly`) or a malformed version is outside it. Widening needs a new R-1 read.
pub(crate) fn release_in_range(release: &str) -> bool {
    let parts: Vec<&str> = release.split('.').collect();
    if parts.len() != 3 {
        return false;
    }
    let mut numbers = [0u32; 3];
    for (slot, part) in numbers.iter_mut().zip(&parts) {
        let Ok(number) = part.parse::<u32>() else { return false };
        *slot = number;
    }
    ([1, 80, 0]..=[1, 99, 0]).contains(&numbers)
}

// ---------------------------------------------------------------------------
// Planning
// ---------------------------------------------------------------------------

#[derive(Debug, Clone)]
pub(crate) struct Victim {
    pub(crate) name: String,
    pub(crate) lock_name: String,
    /// Link-unaware bytes, as `fsops::directory_size` counts (the cap's measure).
    pub(crate) logical_bytes: u64,
    /// Bytes the disk gets back: unique files whose every link lies inside the plan's victims.
    pub(crate) physical_bytes: u64,
}

#[derive(Debug, Clone)]
pub(crate) struct CratePlan {
    pub(crate) dir: PathBuf,
    /// The newest finalized session: kept.
    pub(crate) keeper: String,
    pub(crate) victims: Vec<Victim>,
}

#[derive(Debug, Clone)]
pub(crate) struct TrimPlan {
    pub(crate) key: String,
    pub(crate) generation: u32,
    pub(crate) release: Option<String>,
    /// The target's toolchain is inside the verified range, so `on` may trim it.
    pub(crate) gate_open: bool,
    pub(crate) crate_dirs: Vec<CratePlan>,
}

impl TrimPlan {
    pub(crate) fn sessions(&self) -> usize {
        self.crate_dirs.iter().map(|plan| plan.victims.len()).sum()
    }

    pub(crate) fn logical_bytes(&self) -> u64 {
        self.crate_dirs.iter().flat_map(|plan| &plan.victims).map(|victim| victim.logical_bytes).sum()
    }

    pub(crate) fn physical_bytes(&self) -> u64 {
        self.crate_dirs.iter().flat_map(|plan| &plan.victims).map(|victim| victim.physical_bytes).sum()
    }
}

fn is_real_dir(path: &Path) -> bool {
    std::fs::symlink_metadata(path).is_ok_and(|meta| meta.is_dir())
}

fn is_real_file(path: &Path) -> bool {
    std::fs::symlink_metadata(path).is_ok_and(|meta| meta.is_file())
}

fn real_subdirs(dir: &Path) -> Vec<PathBuf> {
    let Ok(entries) = std::fs::read_dir(dir) else { return Vec::new() };
    let mut dirs: Vec<PathBuf> = entries.flatten().filter(|entry| entry.file_type().is_ok_and(|kind| kind.is_dir())).map(|entry| entry.path()).collect();
    dirs.sort();
    dirs
}

/// Every `<target>/<profile>/incremental` and `<target>/<triple>/<profile>/incremental`.
pub(crate) fn incremental_roots(target: &Path) -> Vec<PathBuf> {
    const NOT_PROFILES: [&str; 5] = ["incremental", "deps", "build", ".fingerprint", "examples"];
    let mut roots = Vec::new();
    let mut level = vec![target.to_path_buf()];
    for _ in 0..MAX_PROFILE_DEPTH {
        let mut next = Vec::new();
        for dir in &level {
            for child in real_subdirs(dir) {
                if child.file_name().and_then(|name| name.to_str()).is_some_and(|name| NOT_PROFILES.contains(&name)) {
                    continue;
                }
                let incremental = child.join("incremental");
                if is_real_dir(&incremental) {
                    roots.push(incremental);
                }
                next.push(child);
            }
        }
        level = next;
    }
    roots.sort();
    roots
}

/// A `-working` session is a victim only when rustc itself would collect it: its start timestamp and its directory's
/// mtime are both at least ten seconds old (an unreadable mtime counts as young).
fn working_old_enough(path: &Path, micros: u64, now_ms: u64) -> bool {
    let started_long_ago = now_ms.saturating_mul(1000) >= micros.saturating_add(WORKING_MIN_AGE_MS * 1000);
    let modified = fsops::mtime_ms(path);
    started_long_ago && modified > 0 && now_ms.saturating_sub(modified) >= WORKING_MIN_AGE_MS
}

/// Plans one crate directory (B-1). A session is a victim only when all of these hold:
/// - its name parses as rustc parses it and the directory is a real directory;
/// - its lock file `<first three fields>.lock` exists, and no other session shares that lock name;
/// - its start timestamp is strictly less than the newest finalized session's, which has its own lock file;
/// - a `-working` session is also at least ten seconds old.
///
/// `None` when there is nothing to trim, including when no finalized session exists.
pub(crate) fn plan_crate_dir(dir: &Path, now_ms: u64) -> Option<CratePlan> {
    let entries = std::fs::read_dir(dir).ok()?;
    let mut sessions: Vec<(String, SessionName)> = Vec::new();
    let mut locks: HashSet<String> = HashSet::new();
    for entry in entries.flatten() {
        let Ok(name) = entry.file_name().into_string() else { continue };
        let Ok(kind) = entry.file_type() else { continue };
        if name.starts_with("s-") && name.ends_with(".lock") {
            if kind.is_file() {
                locks.insert(name);
            }
            continue;
        }
        if !kind.is_dir() {
            continue;
        }
        if let Some(parsed) = parse_session_name(&name) {
            sessions.push((name, parsed));
        }
    }
    sessions.sort_by(|a, b| a.0.cmp(&b.0));
    // `find_source_directory` keeps the first finalized session with a strictly greater timestamp.
    let mut newest: Option<&(String, SessionName)> = None;
    for session in sessions.iter().filter(|session| session.1.finalized) {
        if newest.is_none_or(|best| session.1.micros > best.1.micros) {
            newest = Some(session);
        }
    }
    let (keeper_name, keeper) = newest?;
    if !locks.contains(&keeper.lock_name) {
        return None;
    }
    let mut stems: HashMap<&str, usize> = HashMap::new();
    for (_, parsed) in &sessions {
        *stems.entry(parsed.lock_name.as_str()).or_insert(0) += 1;
    }
    let mut victims = Vec::new();
    for (name, parsed) in &sessions {
        if parsed.micros >= keeper.micros || !locks.contains(&parsed.lock_name) || stems.get(parsed.lock_name.as_str()) != Some(&1) {
            continue;
        }
        if !parsed.finalized && !working_old_enough(&dir.join(name), parsed.micros, now_ms) {
            continue;
        }
        victims.push(Victim { name: name.clone(), lock_name: parsed.lock_name.clone(), logical_bytes: 0, physical_bytes: 0 });
    }
    if victims.is_empty() {
        return None;
    }
    Some(CratePlan { dir: dir.to_path_buf(), keeper: keeper_name.clone(), victims })
}

fn vanished(error: &std::io::Error) -> bool {
    fsops::race_tolerated(error.kind(), error.raw_os_error(), cfg!(windows))
}

/// Visits every regular file below `dir`, tolerating entries that vanish mid-walk. Symlinks are not followed.
fn walk_files(dir: &Path, visit: &mut dyn FnMut(&Path, &std::fs::Metadata)) -> RkResult<()> {
    let entries = match std::fs::read_dir(dir) {
        Ok(entries) => entries,
        Err(error) if vanished(&error) => return Ok(()),
        Err(error) => return Err(io_err(dir, error)),
    };
    for entry in entries {
        let entry = match entry {
            Ok(entry) => entry,
            Err(error) if vanished(&error) => continue,
            Err(error) => return Err(io_err(dir, error)),
        };
        let path = entry.path();
        let meta = match std::fs::symlink_metadata(&path) {
            Ok(meta) => meta,
            Err(error) if vanished(&error) => continue,
            Err(error) => return Err(io_err(&path, error)),
        };
        if meta.is_dir() {
            walk_files(&path, visit)?;
        } else if meta.is_file() {
            visit(&path, &meta);
        }
    }
    Ok(())
}

struct Measured {
    logical: u64,
    /// `(identity, size, link count)` of every file that could be identified.
    files: Vec<(FileKey, u64, u64)>,
}

fn measure_session(dir: &Path) -> RkResult<Measured> {
    let mut measured = Measured { logical: 0, files: Vec::new() };
    walk_files(dir, &mut |path, meta| {
        measured.logical += meta.len();
        if let Ok(info) = file_info(path, meta) {
            measured.files.push((info.key, meta.len(), info.links));
        }
    })?;
    Ok(measured)
}

struct Linked {
    size: u64,
    links: u64,
    seen: u64,
    owner: (usize, usize),
}

/// Fills in both byte measures (B-3). Logical bytes are the sum of file lengths, as `fsops::directory_size` counts.
/// Physical bytes count each unique file once, and only when every link to it lies inside the plan's victims (a file
/// hard-linked into the kept session stays on disk). A victim that cannot be sized is dropped from the plan.
fn measure_plan(crate_dirs: &mut Vec<CratePlan>) {
    let mut ids: HashMap<FileKey, Linked> = HashMap::new();
    let mut unsized_victims: HashSet<(usize, usize)> = HashSet::new();
    for (ci, plan) in crate_dirs.iter_mut().enumerate() {
        for (vi, victim) in plan.victims.iter_mut().enumerate() {
            match measure_session(&plan.dir.join(&victim.name)) {
                Ok(measured) => {
                    victim.logical_bytes = measured.logical;
                    for (key, size, links) in measured.files {
                        ids.entry(key).or_insert(Linked { size, links, seen: 0, owner: (ci, vi) }).seen += 1;
                    }
                }
                Err(_) => {
                    unsized_victims.insert((ci, vi));
                }
            }
        }
    }
    for linked in ids.values() {
        if linked.seen >= linked.links {
            crate_dirs[linked.owner.0].victims[linked.owner.1].physical_bytes += linked.size;
        }
    }
    for (ci, plan) in crate_dirs.iter_mut().enumerate() {
        let mut index = 0;
        plan.victims.retain(|_| {
            let keep = !unsized_victims.contains(&(ci, index));
            index += 1;
            keep
        });
    }
    crate_dirs.retain(|plan| !plan.victims.is_empty());
}

/// Plans `target`, the current generation's target directory of workspace `key`. Takes no exclusion.
pub(crate) fn plan_target(key: &str, generation: u32, target: &Path, now_ms: u64) -> TrimPlan {
    let release = rustc_release(target);
    let gate_open = release.as_deref().is_some_and(release_in_range);
    let mut crate_dirs = Vec::new();
    for incremental in incremental_roots(target) {
        for dir in real_subdirs(&incremental) {
            if let Some(plan) = plan_crate_dir(&dir, now_ms) {
                crate_dirs.push(plan);
            }
        }
    }
    measure_plan(&mut crate_dirs);
    TrimPlan { key: key.to_string(), generation, release, gate_open, crate_dirs }
}

// ---------------------------------------------------------------------------
// Journal
// ---------------------------------------------------------------------------

/// One planned move: a session directory and its lock file, from the crate directory into the GC trash.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct TrimEntry {
    pub(crate) source: String,
    pub(crate) dest: String,
    pub(crate) lock_source: String,
    pub(crate) lock_dest: String,
    /// The newer finalized session this one must still be older than when it moves.
    pub(crate) keeper: String,
    pub(crate) logical_bytes: u64,
    pub(crate) physical_bytes: u64,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct TrimJournal {
    pub(crate) schema_version: u32,
    pub(crate) workspace_key: String,
    pub(crate) generation: u32,
    pub(crate) created_at: String,
    /// `planned` until every entry was handled, `complete` after, `purged` only in journals written before `trim_finish` began removing them.
    pub(crate) state: String,
    #[serde(default)]
    pub(crate) completed_at: Option<String>,
    #[serde(default)]
    pub(crate) purged_at: Option<String>,
    pub(crate) entries: Vec<TrimEntry>,
}

fn path_text(path: &Path) -> String {
    path.to_string_lossy().into_owned()
}

fn file_name_text(path: &Path) -> Option<String> {
    path.file_name().and_then(|name| name.to_str()).map(str::to_string)
}

/// How one entry's move ended.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum Moved {
    Done,
    /// The source is gone (rustc's own collection, a purge, an earlier move).
    Gone,
    /// Another process has the session: it holds the rustc lock, or (Windows) still has a handle open inside the
    /// directory, so the rename stayed refused through every retry. Skipped, not failed: the next pass tries again.
    /// Carries the refusal's error text, which `TARGET_TRIM_LOCKED_STREAK` reports when the refusal never ends.
    Locked(String),
    /// Something changed under the lock: the keeper, the lock file, the session's shape, a `-working` session's age.
    Changed,
    Failed(String),
}

/// What `trim_apply` did to one workspace.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub(crate) struct Applied {
    /// Entries journaled in this chunk; fewer than the limit means the plan is exhausted.
    pub(crate) attempted: usize,
    /// Source paths of the entries attempted in this chunk that did not move (locked, changed, failed): they are still
    /// victims, so the caller leaves them out of later chunks of the same pass.
    pub(crate) unmoved: Vec<String>,
    pub(crate) sessions: usize,
    pub(crate) logical_bytes: u64,
    pub(crate) physical_bytes: u64,
    pub(crate) locked: usize,
    /// The error text of the last refusal behind `locked`.
    pub(crate) last_locked: Option<String>,
    pub(crate) changed: usize,
    pub(crate) failed: usize,
    pub(crate) errors: Vec<String>,
}

impl Applied {
    fn tally(&mut self, entry: &TrimEntry, outcome: Moved) {
        match outcome {
            Moved::Done => {
                self.sessions += 1;
                self.logical_bytes += entry.logical_bytes;
                self.physical_bytes += entry.physical_bytes;
            }
            Moved::Gone | Moved::Changed => {
                self.changed += 1;
                self.unmoved.push(entry.source.clone());
            }
            Moved::Locked(refusal) => {
                self.locked += 1;
                self.unmoved.push(entry.source.clone());
                self.last_locked = Some(refusal);
            }
            Moved::Failed(message) => {
                self.failed += 1;
                self.unmoved.push(entry.source.clone());
                self.errors.push(message);
            }
        }
    }
}

/// Proof that the caller holds the Write exclusion of the workspace it passes with it (the scheduler's
/// `WorkspaceWrite`/`Access::Write` permit). The trim does not take that exclusion itself.
#[derive(Debug)]
pub struct HeldExclusion(());

impl HeldExclusion {
    /// The caller states that it holds the workspace's Write permit for as long as this value is used.
    pub fn held_by_caller() -> Self {
        Self(())
    }
}

// ---------------------------------------------------------------------------
// Reporting
// ---------------------------------------------------------------------------

/// What a trim pass is asked to do.
#[derive(Debug, Clone, Default)]
pub struct TrimOptions {
    /// Move sessions (`bounds.incrementalTrim` `on`). False plans and reports only: no journal, no rename.
    pub apply: bool,
    /// Record the pass in each workspace's state (the hourly schedule). False for an operator's dry-run request.
    pub persist: bool,
    /// `bounds.targetCacheCapBytes`: over it, workspaces are due again sooner.
    pub cap_bytes: Option<u64>,
}

/// One workspace the pass trimmed, or planned to.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct TrimWorkspace {
    pub workspace_key: String,
    pub sessions: usize,
    pub logical_bytes: u64,
    pub physical_bytes: u64,
    pub dry_run: bool,
    /// The target's rustc release, when the toolchain gate is why nothing moved.
    pub toolchain: Option<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct TrimReport {
    pub dry_run: bool,
    pub workspaces: Vec<TrimWorkspace>,
    /// The workspace's Write permit was not free (or a writer is recorded in its state).
    pub skipped_busy: usize,
    /// A session was held by another process: its rustc lock, or (Windows) an open handle that kept the rename refused.
    pub skipped_locked: usize,
    /// The target's toolchain is outside the verified range: planned, never moved.
    pub skipped_toolchain: usize,
    /// A session or its keeper changed between plan and move.
    pub skipped_changed: usize,
    pub failures: usize,
    pub errors: Vec<String>,
    /// Workspaces whose busy streak reached the starvation threshold this pass, with the streak.
    pub starved: Vec<(String, u32)>,
    /// `(workspace key, streak, last refusal's error text)` of each workspace that has now gone `TRIM_STARVED_STREAK`
    /// passes (and every multiple after) in a row with a session held by another process and nothing moved. A
    /// permission problem or a handle that never closes shows up here and nowhere else: each pass counts it as
    /// `skipped_locked`, which is also what a rustc compile in flight looks like. The streak is kept in memory.
    pub locked_streak: Vec<(String, u32, String)>,
    /// `(workspace key, generation, rustc release)` of each workspace whose toolchain is outside the verified range and
    /// which this process had not reported before: its sessions stay put. The release is `unknown` when the target
    /// names none. A verified toolchain re-arms the report (see `trim_unverified_note`).
    pub toolchain_unverified: Vec<(String, u32, String)>,
    pub recovered_journals: usize,
    pub recovered_sessions: usize,
    /// Workspaces with an incomplete journal whose Write permit was not free.
    pub recovery_deferred: usize,
}

impl TrimReport {
    pub fn sessions(&self) -> usize {
        self.workspaces.iter().map(|w| w.sessions).sum()
    }

    pub fn logical_bytes(&self) -> u64 {
        self.workspaces.iter().map(|w| w.logical_bytes).sum()
    }

    pub fn physical_bytes(&self) -> u64 {
        self.workspaces.iter().map(|w| w.physical_bytes).sum()
    }

    fn fail(&mut self, message: String) {
        self.failures += 1;
        if self.errors.len() < 20 {
            self.errors.push(message);
        }
    }

    /// The `trim` object of the `GENERATION_GC` summary.
    pub fn summary_json(&self) -> Value {
        json!({
            "dryRun": self.dry_run,
            "workspaces": self.workspaces.len(),
            "sessions": self.sessions(),
            "logicalBytes": self.logical_bytes(),
            "physicalBytes": self.physical_bytes(),
            "skippedBusy": self.skipped_busy,
            "skippedLocked": self.skipped_locked,
            "skippedToolchain": self.skipped_toolchain,
            "skippedChanged": self.skipped_changed,
            "failures": self.failures,
            "recoveredJournals": self.recovered_journals,
            "recoveredSessions": self.recovered_sessions,
            "recoveryDeferred": self.recovery_deferred,
        })
    }
}

/// What rolling an incomplete journal forward did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct TrimRecovery {
    pub journals: usize,
    pub sessions: usize,
    pub logical_bytes: u64,
    pub locked: usize,
    pub failed: usize,
}

// ---------------------------------------------------------------------------
// ThinState
// ---------------------------------------------------------------------------

struct Candidate {
    key: String,
    state: State,
    generation: u32,
    directory: PathBuf,
    /// The last measured size of the current generation (0 when unmeasured).
    size: u64,
}

impl ThinState {
    fn trim_journal_dir(&self) -> PathBuf {
        self.paths().base.join(TRIM_DIR)
    }

    /// Every readable journal, with its path. Unreadable files are ignored.
    pub(crate) fn trim_journals(&self) -> Vec<(PathBuf, TrimJournal)> {
        let Ok(entries) = std::fs::read_dir(self.trim_journal_dir()) else { return Vec::new() };
        let mut journals: Vec<(PathBuf, TrimJournal)> = entries
            .flatten()
            .map(|entry| entry.path())
            .filter(|path| path.extension().is_some_and(|extension| extension == "json"))
            .filter_map(|path| read_json::<TrimJournal>(&path).ok().flatten().map(|journal| (path, journal)))
            .collect();
        journals.sort_by(|a, b| a.0.cmp(&b.0));
        journals
    }

    /// Workspaces holding an incomplete journal: a crash (or a failed journal update) left moves undone.
    pub fn trim_pending_workspaces(&self) -> Vec<String> {
        let mut keys: Vec<String> = self.trim_journals().into_iter().filter(|(_, journal)| journal.state == STATE_PLANNED).map(|(_, journal)| journal.workspace_key).collect();
        keys.sort();
        keys.dedup();
        keys
    }

    /// Moves one planned session and its lock into trash. The sequence is rustc's collection protocol: take the
    /// session's lock exclusively without waiting (a held lock skips it), re-verify under the lock, rename the
    /// session directory, then the lock file, then release. A failed rename leaves everything where it was. `budget`
    /// is the retry allowance of the Write permit the caller holds (see `RenameBudget`).
    pub(crate) fn move_entry(&self, entry: &TrimEntry, now_ms: u64, budget: &mut RenameBudget) -> Moved {
        let source = Path::new(&entry.source);
        match std::fs::symlink_metadata(source) {
            Ok(meta) if meta.is_dir() => {}
            Ok(_) => return Moved::Changed,
            Err(error) if vanished(&error) => return Moved::Gone,
            Err(error) => return Moved::Failed(io_err(source, error).message),
        }
        let lock = match SessionLock::try_exclusive(Path::new(&entry.lock_source)) {
            Ok(lock) => lock,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Moved::Changed,
            Err(error) => return Moved::Locked(io_err(Path::new(&entry.lock_source), error).message),
        };
        if !verify_under_lock(entry, now_ms) {
            return Moved::Changed;
        }
        if let Err(error) = contained_for_delete(&self.paths().workspaces, source) {
            return Moved::Failed(error.message);
        }
        // The session's lock is still held here, as it is while rustc renames its own session directory.
        if let Err(outcome) = rename_session(source, Path::new(&entry.dest), budget) {
            return outcome;
        }
        // The lock file goes with its session. If this rename fails the orphan lock is collected by rustc after ten seconds.
        let _ = std::fs::rename(&entry.lock_source, &entry.lock_dest);
        drop(lock);
        Moved::Done
    }

    /// Re-plans each crate directory of `plan` and keeps the victims that are still victims, with their measured bytes
    /// and a fresh destination in trash, stopping at `limit` entries and leaving out the victims whose source path is in
    /// `skip` (already attempted this pass and not moved). Moved victims are gone from the next re-plan, so
    /// successive calls walk the plan chunk by chunk.
    pub(crate) fn trim_entries(&self, plan: &TrimPlan, now_ms: u64, limit: usize, skip: &HashSet<String>) -> Vec<TrimEntry> {
        let trash = self.paths().trash;
        let mut entries = Vec::new();
        for outer in &plan.crate_dirs {
            if entries.len() >= limit {
                break;
            }
            let Some(fresh) = plan_crate_dir(&outer.dir, now_ms) else { continue };
            for victim in &fresh.victims {
                if entries.len() >= limit {
                    break;
                }
                if skip.contains(&path_text(&outer.dir.join(&victim.name))) {
                    continue;
                }
                let Some(measured) = outer.victims.iter().find(|candidate| candidate.name == victim.name) else { continue };
                let id = fresh_id("");
                entries.push(TrimEntry {
                    source: path_text(&outer.dir.join(&victim.name)),
                    dest: path_text(&trash.join(format!("{}-trim-{id}", plan.key))),
                    lock_source: path_text(&outer.dir.join(&victim.lock_name)),
                    lock_dest: path_text(&trash.join(format!("{}-trim-{id}.lock", plan.key))),
                    keeper: path_text(&outer.dir.join(&fresh.keeper)),
                    logical_bytes: measured.logical_bytes,
                    physical_bytes: measured.physical_bytes,
                });
            }
        }
        entries
    }

    /// Moves the planned sessions of one workspace into trash. The caller holds the workspace's Write permit
    /// (`_held`). Under the workspace's transition lock it re-reads the state (the generation must still be current,
    /// unpinned and without a writer, as `retire_path` rechecks), re-plans, writes the journal, moves every entry and
    /// marks the journal complete. `Ok(None)` when the state changed and nothing was touched.
    pub(crate) fn trim_apply(&self, plan: &TrimPlan, _held: &HeldExclusion, limit: usize, skip: &HashSet<String>) -> RkResult<Option<Applied>> {
        let state_path = self.paths().workspaces.join(&plan.key).join(STATE_FILE);
        self.transition(&plan.key, || {
            let mut state = self.read_state(&state_path)?;
            if state.current_generation != plan.generation || state.is_pinned(plan.generation) || state.is_in_use(plan.generation) {
                return Ok(None);
            }
            let now = self.now_ms();
            let entries = self.trim_entries(plan, now, limit, skip);
            let mut applied = Applied { attempted: entries.len(), ..Applied::default() };
            if !entries.is_empty() {
                let trash = self.paths().trash;
                std::fs::create_dir_all(&trash).map_err(|e| io_err(&trash, e))?;
                let mut journal = TrimJournal {
                    schema_version: JOURNAL_SCHEMA_VERSION,
                    workspace_key: plan.key.clone(),
                    generation: plan.generation,
                    created_at: self.timestamp(),
                    state: STATE_PLANNED.to_string(),
                    completed_at: None,
                    purged_at: None,
                    entries,
                };
                let journal_path = self.trim_journal_dir().join(format!("{}-{}.json", plan.key, fresh_id("")));
                // Write-ahead: every pair is on disk before the first rename.
                write_json(&journal_path, &journal)?;
                // One budget for this chunk: every rename retry below happens under the caller's Write permit, and the next chunk gets its own.
                let mut budget = RenameBudget::default();
                for entry in &journal.entries {
                    let outcome = self.move_entry(entry, now, &mut budget);
                    applied.tally(entry, outcome);
                }
                journal.state = STATE_COMPLETE.to_string();
                journal.completed_at = Some(self.timestamp());
                if let Err(error) = write_json(&journal_path, &journal) {
                    // The journal stays `planned`; rolling it forward again is harmless.
                    applied.failed += 1;
                    applied.errors.push(error.message);
                }
            }
            if applied.sessions > 0 {
                // GC measures the current generation fresh when the size is dirty, so the moved bytes leave `total`
                // and stay charged only through the trash listing until the purge deletes them (B-4).
                state.size_dirty = Some(true);
            }
            state.trim = Some(TrimStatus { last_trim_at: Some(self.timestamp()), last_dry_run: false, skipped_busy_streak: 0 });
            self.write_state(&state_path, &state)?;
            Ok(Some(applied))
        })
    }

    /// Rolls every incomplete journal of `key` forward under the workspace's transition lock. The caller holds the
    /// workspace's Write permit. Each remaining move is locked and re-verified like a first-time move; an entry whose
    /// source is gone is tolerated. The journal is then marked `complete`.
    pub fn trim_recover(&self, key: &str, _held: &HeldExclusion) -> RkResult<TrimRecovery> {
        let state_path = self.paths().workspaces.join(key).join(STATE_FILE);
        self.transition(key, || {
            let mut recovery = TrimRecovery::default();
            let now = self.now_ms();
            let mut budget = RenameBudget::default();
            for (path, mut journal) in self.trim_journals() {
                if journal.workspace_key != key || journal.state != STATE_PLANNED {
                    continue;
                }
                for entry in &journal.entries {
                    if fsops::path_exists(Path::new(&entry.dest)).unwrap_or(false) {
                        continue;
                    }
                    match self.move_entry(entry, now, &mut budget) {
                        Moved::Done => {
                            recovery.sessions += 1;
                            recovery.logical_bytes += entry.logical_bytes;
                        }
                        Moved::Locked(_) => recovery.locked += 1,
                        Moved::Failed(_) => recovery.failed += 1,
                        Moved::Gone | Moved::Changed => {}
                    }
                }
                journal.state = STATE_COMPLETE.to_string();
                journal.completed_at = Some(self.timestamp());
                write_json(&path, &journal)?;
                recovery.journals += 1;
            }
            if recovery.sessions > 0 {
                if let Some(mut state) = read_json::<State>(&state_path)? {
                    state.size_dirty = Some(true);
                    write_json(&state_path, &state)?;
                }
            }
            Ok(recovery)
        })
    }

    /// After a purge: a complete journal whose trash entries are all gone has nothing left to recover and is removed
    /// (its terminal state), as is any journal already marked `purged`. A journal stays while it is in flight (`planned`) or complete with trash still pending, so each
    /// pass parses a handful of files rather than the trim history (Oracle N-4). Returns how many were removed.
    pub fn trim_finish(&self) -> RkResult<usize> {
        let mut changed = 0;
        for (path, journal) in self.trim_journals() {
            let done = match journal.state.as_str() {
                STATE_COMPLETE => journal.entries.iter().all(|entry| !fsops::path_exists(Path::new(&entry.dest)).unwrap_or(true) && !fsops::path_exists(Path::new(&entry.lock_dest)).unwrap_or(true)),
                STATE_PURGED => true,
                _ => false,
            };
            if done {
                std::fs::remove_file(&path).map_err(|e| io_err(&path, e))?;
                changed += 1;
            }
        }
        Ok(changed)
    }

    /// Records a pass over `key` under its transition lock: `busy` bumps the busy streak, anything else stamps the
    /// time and clears the streak. Only the current generation's workspace is written. Returns the streak.
    fn trim_note(&self, key: &str, generation: u32, dry_run: bool, busy: bool) -> RkResult<u32> {
        let state_path = self.paths().workspaces.join(key).join(STATE_FILE);
        self.transition(key, || {
            let Some(mut state) = read_json::<State>(&state_path)? else { return Ok(0) };
            if state.current_generation != generation {
                return Ok(0);
            }
            let mut status = state.trim.clone().unwrap_or_default();
            if busy {
                status.skipped_busy_streak += 1;
            } else {
                status.skipped_busy_streak = 0;
                status.last_trim_at = Some(self.timestamp());
                status.last_dry_run = dry_run;
            }
            let streak = status.skipped_busy_streak;
            state.trim = Some(status);
            write_json(&state_path, &state)?;
            Ok(streak)
        })
    }

    /// Whether the toolchain gate of `key`'s `generation` is news. A closed gate (`gate_open` false) is news the first
    /// time this process sees it, so a host that stops trimming is reported once, not every pass. A verified toolchain
    /// (`gate_open` true) forgets the earlier report, so a later drop out of the range is reported again. Never true
    /// for an open gate. Kept in memory: a restarted broker reports a still-unverified workspace once more.
    pub(crate) fn trim_unverified_note(&self, key: &str, generation: u32, gate_open: bool) -> bool {
        let mut seen = self.trim_unverified.lock().unwrap_or_else(|e| e.into_inner());
        if gate_open {
            seen.remove(&(key.to_string(), generation));
            false
        } else {
            seen.insert((key.to_string(), generation))
        }
    }

    /// Records one pass over `key`'s `generation` that tried to move sessions: `stuck` (a session was held by another
    /// process and nothing moved) bumps its locked streak, anything else clears it. Returns the streak.
    fn trim_locked_note(&self, key: &str, generation: u32, stuck: bool) -> u32 {
        let mut streaks = self.trim_locked.lock().unwrap_or_else(|e| e.into_inner());
        if !stuck {
            streaks.remove(&(key.to_string(), generation));
            return 0;
        }
        let streak = streaks.entry((key.to_string(), generation)).or_insert(0);
        *streak += 1;
        *streak
    }

    /// Forgets the in-memory trim notes (`trim_unverified`, `trim_locked`) of every workspace generation that is not a
    /// candidate of this pass: a retired generation or a deleted workspace would otherwise stay in them for the life of
    /// the process.
    fn trim_forget_gone(&self, candidates: &[Candidate]) {
        let current: HashSet<(&str, u32)> = candidates.iter().map(|candidate| (candidate.key.as_str(), candidate.generation)).collect();
        let is_current = |key: &String, generation: &u32| current.contains(&(key.as_str(), *generation));
        self.trim_unverified.lock().unwrap_or_else(|e| e.into_inner()).retain(|(key, generation)| is_current(key, generation));
        self.trim_locked.lock().unwrap_or_else(|e| e.into_inner()).retain(|(key, generation), _| is_current(key, generation));
    }

    /// A workspace the trim may look at: it has a current generation with a persisted leaf, and no pin holds that
    /// generation (N-3). Reads only the workspace's own small files.
    fn trim_candidate(&self, key: &str) -> Option<Candidate> {
        let directory = self.paths().workspaces.join(key);
        read_json::<Identity>(&directory.join(IDENTITY_FILE)).ok().flatten()?;
        let state_path = directory.join(STATE_FILE);
        let state = read_json::<State>(&state_path).ok().flatten()?;
        crate::validate_state(&state, &state_path).ok()?;
        let generation = state.current_generation;
        if !state.leaves.as_ref().is_some_and(|leaves| leaves.contains_key(&generation_name(generation))) || state.is_pinned(generation) {
            return None;
        }
        let size = if state.last_measured_generation == Some(generation) { state.last_measured_bytes.unwrap_or(0) } else { 0 };
        Some(Candidate { key: key.to_string(), state, generation, directory, size })
    }

    /// One trim pass over every workspace with a current generation. The caller (the GC pass, before `gc`) supplies
    /// `acquire`, which takes a workspace's scheduler Write permit without queueing and returns it (`None` when it is
    /// not free); the permit is held for exactly the re-validate-and-move step of that one workspace.
    ///
    /// Order: roll incomplete journals forward (apply mode only), then for each due workspace plan outside the
    /// permit, take the permit, move one `TRIM_CHUNK` at a time (releasing it between chunks), release. Planning-only passes (`apply` false, or a toolchain outside the
    /// verified range) never journal, lock or rename.
    pub fn trim_pass(&self, opts: &TrimOptions, acquire: &mut dyn FnMut(&str) -> Option<Box<dyn Any>>) -> TrimReport {
        let mut report = TrimReport { dry_run: !opts.apply, ..TrimReport::default() };
        let keys = match self.workspace_directory_keys() {
            Ok(keys) => keys,
            Err(error) => {
                report.fail(error.message);
                return report;
            }
        };
        if opts.apply {
            self.trim_recover_pending(acquire, &mut report);
        }
        let now = self.now_ms();
        let mut candidates: Vec<Candidate> = keys.iter().filter_map(|key| self.trim_candidate(key)).collect();
        self.trim_forget_gone(&candidates);
        let cached_total: u64 = candidates.iter().map(|candidate| candidate.size).sum();
        let over_cap = opts.cap_bytes.is_some_and(|cap| cached_total > cap);
        candidates.sort_by(|a, b| b.size.cmp(&a.size).then_with(|| a.key.cmp(&b.key)));
        for candidate in &candidates {
            self.trim_workspace(candidate, opts, over_cap, now, acquire, &mut report);
        }
        report
    }

    fn trim_recover_pending(&self, acquire: &mut dyn FnMut(&str) -> Option<Box<dyn Any>>, report: &mut TrimReport) {
        for key in self.trim_pending_workspaces() {
            let Some(guard) = acquire(&key) else {
                report.recovery_deferred += 1;
                continue;
            };
            let outcome = self.trim_recover(&key, &HeldExclusion::held_by_caller());
            drop(guard);
            match outcome {
                Ok(recovery) => {
                    report.recovered_journals += recovery.journals;
                    report.recovered_sessions += recovery.sessions;
                    report.skipped_locked += recovery.locked;
                    report.failures += recovery.failed;
                }
                Err(error) => report.fail(error.message),
            }
        }
    }

    fn trim_workspace(&self, candidate: &Candidate, opts: &TrimOptions, over_cap: bool, now: u64, acquire: &mut dyn FnMut(&str) -> Option<Box<dyn Any>>, report: &mut TrimReport) {
        let status = candidate.state.trim.clone().unwrap_or_default();
        let last_ms = crate::time::ms_or_zero(status.last_trim_at.as_deref());
        let since = now.saturating_sub(last_ms);
        // A dry-run record does not stand in for an applied pass (and the reverse switches the schedule too).
        let same_mode = status.last_dry_run == !opts.apply;
        let due = last_ms == 0 || !same_mode || since >= TRIM_INTERVAL_MS || (over_cap && since >= OVER_CAP_INTERVAL_MS);
        if !due {
            return;
        }
        // A workspace that is busy now is skipped before the plan walks and measures its target (Oracle N-3). The
        // probe permit is released at once: planning still runs outside the permit (R-4).
        if opts.apply {
            let probe = if candidate.state.is_in_use(candidate.generation) { None } else { acquire(&candidate.key) };
            if probe.is_none() {
                self.trim_busy(candidate, report);
                return;
            }
        }
        let Ok(layout) = self.layout(&candidate.directory, candidate.generation, &candidate.state) else { return };
        if !is_real_dir(&layout.target) {
            return;
        }
        let plan = plan_target(&candidate.key, candidate.generation, &layout.target, now);
        if plan.gate_open {
            self.trim_unverified_note(&candidate.key, candidate.generation, true);
        }
        if plan.sessions() == 0 {
            self.trim_locked_note(&candidate.key, candidate.generation, false);
            if opts.persist {
                if let Err(error) = self.trim_note(&candidate.key, candidate.generation, !opts.apply, false) {
                    report.fail(error.message);
                }
            }
            return;
        }
        if !opts.apply || !plan.gate_open {
            self.trim_locked_note(&candidate.key, candidate.generation, false);
            if !plan.gate_open {
                report.skipped_toolchain += 1;
                if self.trim_unverified_note(&candidate.key, candidate.generation, false) {
                    let release = plan.release.clone().unwrap_or_else(|| "unknown".to_string());
                    report.toolchain_unverified.push((candidate.key.clone(), candidate.generation, release));
                }
            }
            report.workspaces.push(TrimWorkspace {
                workspace_key: candidate.key.clone(),
                sessions: plan.sessions(),
                logical_bytes: plan.logical_bytes(),
                physical_bytes: plan.physical_bytes(),
                dry_run: true,
                toolchain: if plan.gate_open { None } else { plan.release.clone().or_else(|| Some("unknown".to_string())) },
            });
            if opts.persist {
                if let Err(error) = self.trim_note(&candidate.key, candidate.generation, !opts.apply, false) {
                    report.fail(error.message);
                }
            }
            return;
        }
        // The permit and the transition lock are held for one chunk of moves at a time, so a build queued on this
        // workspace waits at most one chunk (Oracle N-2). A build that takes the permit between chunks ends this
        // workspace's turn; what is left is planned again on a later pass. Totals are summed over the chunks and every
        // per-workspace streak is updated once, after the loop, from the whole pass.
        let mut total = Applied::default();
        let mut first = true;
        let mut ran = false;
        // Victims attempted in this pass and not moved: a later chunk's re-plan leaves them out, so each session is
        // attempted (and counted) at most once per pass and a run of held victims cannot starve the movable ones behind.
        let mut attempted: HashSet<String> = HashSet::new();
        loop {
            // A recorded writer means a build holds (or held) the workspace; its Write permit is the real exclusion.
            let guard = if candidate.state.is_in_use(candidate.generation) { None } else { acquire(&candidate.key) };
            let Some(guard) = guard else {
                // Busy on the first chunk only (the probe above saw it free): the busy streak. Later chunks are a turn
                // cut short by a build, not a busy skip.
                if first {
                    self.trim_busy(candidate, report);
                }
                break;
            };
            first = false;
            let outcome = self.trim_apply(&plan, &HeldExclusion::held_by_caller(), TRIM_CHUNK, &attempted);
            drop(guard);
            match outcome {
                Ok(Some(applied)) => {
                    ran = true;
                    // A chunk that attempted nothing new (fewer entries than the limit) ends the pass: each chunk attempts
                    // victims no earlier chunk did, so the loop terminates.
                    let exhausted = applied.attempted < TRIM_CHUNK;
                    attempted.extend(applied.unmoved.iter().cloned());
                    total.sessions += applied.sessions;
                    total.logical_bytes += applied.logical_bytes;
                    total.physical_bytes += applied.physical_bytes;
                    total.locked += applied.locked;
                    if applied.last_locked.is_some() {
                        total.last_locked = applied.last_locked.clone();
                    }
                    report.skipped_locked += applied.locked;
                    report.skipped_changed += applied.changed;
                    report.failures += applied.failed;
                    let room = 20usize.saturating_sub(report.errors.len());
                    report.errors.extend(applied.errors.iter().take(room).cloned());
                    if exhausted {
                        break;
                    }
                }
                Ok(None) => {
                    report.skipped_changed += 1;
                    break;
                }
                Err(error) => {
                    report.fail(error.message);
                    break;
                }
            }
        }
        if ran {
            // One locked-streak update per workspace per pass, over the whole pass: a session was held and nothing
            // moved in any chunk. Past the busy-streak threshold it is reported: a refusal that never ends (an ACL
            // problem, a handle that never closes) is otherwise `skippedLocked` for ever.
            let stuck = total.locked > 0 && total.sessions == 0;
            let streak = self.trim_locked_note(&candidate.key, candidate.generation, stuck);
            if stuck && streak >= TRIM_STARVED_STREAK && streak % TRIM_STARVED_STREAK == 0 {
                report.locked_streak.push((candidate.key.clone(), streak, total.last_locked.clone().unwrap_or_default()));
            }
        }
        if total.sessions > 0 {
            report.workspaces.push(TrimWorkspace {
                workspace_key: candidate.key.clone(),
                sessions: total.sessions,
                logical_bytes: total.logical_bytes,
                physical_bytes: total.physical_bytes,
                dry_run: false,
                toolchain: None,
            });
        }
    }

    /// Counts a busy workspace and bumps its persisted streak; every `TRIM_STARVED_STREAK` passes it is reported.
    fn trim_busy(&self, candidate: &Candidate, report: &mut TrimReport) {
        report.skipped_busy += 1;
        match self.trim_note(&candidate.key, candidate.generation, false, true) {
            Ok(streak) if streak >= TRIM_STARVED_STREAK && streak % TRIM_STARVED_STREAK == 0 => report.starved.push((candidate.key.clone(), streak)),
            Ok(_) => {}
            Err(error) => report.fail(error.message),
        }
    }
}

/// The checks of a move that only hold under the victim's lock: the keeper is still a finalized directory with its own
/// lock file and a strictly greater timestamp, and the victim is still a real directory (a `-working` one still old).
fn verify_under_lock(entry: &TrimEntry, now_ms: u64) -> bool {
    let source = Path::new(&entry.source);
    let keeper = Path::new(&entry.keeper);
    let (Some(victim_name), Some(keeper_name)) = (file_name_text(source), file_name_text(keeper)) else { return false };
    let (Some(victim), Some(newest)) = (parse_session_name(&victim_name), parse_session_name(&keeper_name)) else { return false };
    if !newest.finalized || newest.micros <= victim.micros || !is_real_dir(keeper) || !is_real_dir(source) {
        return false;
    }
    let Some(keeper_dir) = keeper.parent() else { return false };
    if !is_real_file(&keeper_dir.join(&newest.lock_name)) {
        return false;
    }
    victim.finalized || working_old_enough(source, victim.micros, now_ms)
}

/// A refused session rename is retried this many times, this far apart. The count and the pause are rustc's own
/// (`rename_path_with_retry(.., 3)` with its 50 ms sleep, `rustc_incremental::persist::fs`, rust-lang/rust#86929).
/// The trigger is wider than rustc's: rustc retries only on `PermissionDenied`, while `rename_refused_in_use` also
/// treats a sharing violation (32) and a lock violation (33) as "in use", an extension of rustc's rule. Windows keeps
/// a directory "in use" for a moment after the last handle inside it closes (Defender, the search indexer), so the
/// same rename that was refused succeeds shortly after.
pub(crate) const RENAME_RETRIES: usize = 3;
pub(crate) const RENAME_RETRY_PAUSE: std::time::Duration = std::time::Duration::from_millis(50);

/// `ERROR_SHARING_VIOLATION` and `ERROR_LOCK_VIOLATION`: the other ways Windows says a file is still open.
const WINDOWS_IN_USE_CODES: [i32; 2] = [32, 33];

/// Whether a failed rename means something else still has the session open, so it may be retried and, when it stays
/// refused, skipped. Only true on Windows (`windows`), where a directory cannot move while any handle is open inside it
/// and the answer is `PermissionDenied` (os error 5) or a sharing or lock violation. Elsewhere `PermissionDenied` is a
/// real permission problem (EACCES, EPERM) that no retry fixes: it stays a failure, and it is reported as one.
pub(crate) fn rename_refused_in_use(error: &std::io::Error, windows: bool) -> bool {
    windows && (error.kind() == std::io::ErrorKind::PermissionDenied || error.raw_os_error().is_some_and(|code| WINDOWS_IN_USE_CODES.contains(&code)))
}

/// The retry allowance of one held Write permit: one value per `trim_apply` or `trim_recover` call. The first session
/// that stays refused through every retry spends it; from then on each rename of the chunk gets one attempt and no
/// pause. A target that Defender or the indexer holds whole would otherwise cost `RENAME_RETRIES * RENAME_RETRY_PAUSE`
/// per session while every job of the workspace waits on the permit. A refused session is still `Moved::Locked`.
/// A rename that succeeds on a retry does not spend it: that refusal was the brief kind retries are for.
#[derive(Debug, Default)]
pub(crate) struct RenameBudget {
    spent: bool,
}

/// Renames a locked and verified session directory into trash, with the retries of `rename_session_with`.
fn rename_session(source: &Path, dest: &Path, budget: &mut RenameBudget) -> Result<(), Moved> {
    rename_session_with(|| std::fs::rename(source, dest), source, cfg!(windows), RENAME_RETRY_PAUSE, budget)
}

/// Runs `rename` like rustc's `rename_path_with_retry`: while the refusal says the session is still in use, wait
/// `pause` and try again, up to `RENAME_RETRIES` more times (none once `budget` is spent). Still refused after that is
/// `Moved::Locked` with the refusal's text (skipped, counted, retried by the next pass) and spends the budget; any
/// other error is `Moved::Failed` at once, and so is every error where `windows` is false, after a single attempt.
/// The caller holds the session's lock throughout.
pub(crate) fn rename_session_with(mut rename: impl FnMut() -> std::io::Result<()>, source: &Path, windows: bool, pause: std::time::Duration, budget: &mut RenameBudget) -> Result<(), Moved> {
    let mut retries_left = if budget.spent { 0 } else { RENAME_RETRIES };
    loop {
        match rename() {
            Ok(()) => return Ok(()),
            Err(error) if rename_refused_in_use(&error, windows) => {
                if retries_left == 0 {
                    budget.spent = true;
                    return Err(Moved::Locked(io_err(source, error).message));
                }
                retries_left -= 1;
                std::thread::sleep(pause);
            }
            Err(error) => return Err(Moved::Failed(io_err(source, error).message)),
        }
    }
}
