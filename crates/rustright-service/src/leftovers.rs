//! Directory registry, census and creator cleanup (BROKER-CONTRACT BR16).
//!
//! Every directory class under the managed root has one owner, the component that creates it, and one retention rule.
//! Whoever creates a leftover removes it. [`clean_leftovers`] removes the leftovers the broker creates: `.rk-sweep-*`
//! holding directories, the Dell `rk-canary` tree, the retired `checked-trees`, `source-freeze`, `remote-workspaces` and
//! `remote-inputs` directories once untouched for [`RETIRED_RETENTION_MS`], and orphaned sccache fixture stubs. A leftover is renamed to a `.rk-sweep-*` name before it is deleted, so a locked tree fails whole and is retried
//! on a later pass. [`census`] reports the bytes of each registered class and every unregistered top-level entry. A dry
//! run deletes nothing, and a class whose owner keeps its directories by its own rules is never removed here.
//!
//! Fixture stubs are the one rule that is not by name alone. A sccache fixture stub is removed only when all of these hold:
//! it sits directly under a `fixture_roots` directory the caller named (never under the managed root, the control root
//! or the temp root); it is a regular file, not a symlink; its name is one of `FIXTURE_STUBS`; it is at most
//! `FIXTURE_STUB_MAX_BYTES` long; it starts with a `#!` line naming `python` (the fixture stubs are small Python
//! scripts, and a real sccache binary is a large native executable); and it is older than [`FIXTURE_STUB_AGE_MS`].

use crate::data_root::PROBE_FILE_PREFIX;
use crate::sweep::{newest_mtime, remove_path, tree_bytes};
use std::collections::BTreeSet;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

/// The broker's build directory under the data root: `build-control`, or `rightkit-build-control` on a root that has not migrated
/// (`rustright_core::layout`). Both names are the broker's, so the census never reports either as unregistered.
const CONTROL_DIRS: &[&str] = &[rustright_core::layout::BUILD_DIR, rustright_core::layout::LEGACY_BUILD_DIR];
/// Prefix of the installer's managed-roots migration journal and receipt, written into the new data root.
pub const MIGRATION_JOURNAL_PREFIX: &str = "managed-move-";
/// The temp root under the managed root.
const TEMP_DIR: &str = "tmp";
/// Prefix of the holding names a sweep renames a doomed entry to before it deletes it.
pub const SWEEP_PREFIX: &str = ".rk-sweep-";
/// Retired per-tree capture directory of the broker.
const CHECKED_TREES: &str = "checked-trees";
/// The Dell canary tree the broker used to leave behind.
const CANARY: &str = "rk-canary";
/// Names of the sccache fixture stubs that test fixtures left behind.
const FIXTURE_STUBS: &[&str] = &["sccache", "sccache.py", "sccache.exe"];
/// Largest a fixture stub may be. The fixture stubs are a few hundred bytes of Python; a real sccache binary is megabytes.
const FIXTURE_STUB_MAX_BYTES: u64 = 16 * 1024;
/// Entry names a scan may visit in one directory before it stops, so a huge directory cannot turn the cleanup into a scan.
const MAX_SCANNED_PER_DIR: usize = 10_000;

const HOUR_MS: u64 = 3_600_000;
const DAY_MS: u64 = 24 * HOUR_MS;
/// A `.rk-sweep-*` entry is renamed and deleted in one pass, so one this old outlived its sweep.
pub const SWEEP_LEFTOVER_AGE_MS: u64 = HOUR_MS;
/// The Dell `rk-canary` tree older than this is removed.
pub const CANARY_RETENTION_MS: u64 = DAY_MS;
/// An orphaned sccache fixture stub older than this is removed.
pub const FIXTURE_STUB_AGE_MS: u64 = DAY_MS;
/// A retired class (`checked-trees`, `source-freeze`, `remote-workspaces`, `remote-inputs`) untouched for this long is removed.
pub const RETIRED_RETENTION_MS: u64 = 7 * DAY_MS;

/// How long a directory of a class is kept.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Retention {
    /// Kept by its owner's own rules (its retention, its sweep). [`clean_leftovers`] never removes it.
    Owner,
    /// A leftover last written before this many milliseconds ago is removed by [`clean_leftovers`].
    AgeMs(u64),
}

/// One directory class under the managed root: its owner, its retention and the names that belong to it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct DirClass {
    pub name: &'static str,
    /// The component that creates the directories of this class, and so removes their leftovers.
    pub owner: &'static str,
    pub retention: Retention,
    /// Exact names of the class.
    pub names: &'static [&'static str],
    /// Name prefixes of the class.
    pub prefixes: &'static [&'static str],
}

/// Every registered class. A top-level entry that matches none of them is unregistered and the census reports it.
pub const CLASSES: &[DirClass] = &[
    DirClass { name: "control", owner: "broker control root", retention: Retention::Owner, names: CONTROL_DIRS, prefixes: &[] },
    DirClass { name: "migration-journal", owner: "install (managed-roots migration journal)", retention: Retention::Owner, names: &[], prefixes: &[MIGRATION_JOURNAL_PREFIX] },
    DirClass { name: "runtimes", owner: "runtime retention", retention: Retention::Owner, names: &["runtime", "runtime.previous", "runtime.next", "runtime.failed"], prefixes: &["runtime-"] },
    DirClass { name: "runs", owner: "storage runs", retention: Retention::Owner, names: &["runs"], prefixes: &[] },
    DirClass { name: "artifacts", owner: "storage artifacts", retention: Retention::Owner, names: &["artifacts"], prefixes: &[] },
    DirClass { name: "snapshots", owner: "gate snapshot roots", retention: Retention::Owner, names: &["snapshots"], prefixes: &[] },
    // The gate's own state (BROKER-CONTRACT interface item 10, GC-I21): build ownership (`build-ownership.mjs`), broker pins
    // (`broker-pins.mjs`), scan-tool enrolment (`scan-tool-enrolment.mjs`) and the gate's checkers. Since the managed-roots migration these live
    // in the gate root (`broker.gateRoot`, RightKit's `.rightkit-managed`), not in the data root; a single-root host still has them here. The gate
    // owns and removes them; the census only knows they are not strays.
    DirClass {
        name: "gate-state",
        owner: "RightKit gate",
        retention: Retention::Owner,
        names: &["build-ownership", "pins", "scan-tools", "checkers", "credential-provider", "qa-runners", "build-helper-trace"],
        prefixes: &[],
    },
    DirClass { name: "temp", owner: "broker temp sweep", retention: Retention::Owner, names: &[TEMP_DIR], prefixes: &[] },
    DirClass { name: "state", owner: "broker state", retention: Retention::Owner, names: &["state", "logs", "receipts"], prefixes: &[] },
    DirClass { name: "agent", owner: "install (agent shims and policy)", retention: Retention::Owner, names: &["agent-bin", "agent-policy"], prefixes: &[] },
    DirClass { name: "probe", owner: "broker data-root probe", retention: Retention::Owner, names: &[], prefixes: &[PROBE_FILE_PREFIX] },
    // Created by the broker and the installer under the managed root; each owner keeps and removes its own.
    DirClass { name: "snapshot-leases", owner: "broker snapshot leases", retention: Retention::Owner, names: &["snapshot-leases"], prefixes: &[] },
    DirClass { name: "snapshot-requests", owner: "broker snapshot requests", retention: Retention::Owner, names: &["snapshot-requests"], prefixes: &[] },
    DirClass { name: "attestation", owner: "broker attestation key", retention: Retention::Owner, names: &["attestation"], prefixes: &[] },
    DirClass { name: "zig", owner: "install (zig toolchain)", retention: Retention::Owner, names: &["zig"], prefixes: &[] },
    DirClass { name: "trusted-gates", owner: "install (pinned gate installs)", retention: Retention::Owner, names: &["trusted-gates"], prefixes: &[] },
    DirClass { name: "ownership-install", owner: "install (build ownership)", retention: Retention::Owner, names: &["ownership-install"], prefixes: &[] },
    // `trim-quarantine` is deliberately not registered: it holds an operator's quarantine awaiting a decision, so the census
    // reports it as unregistered and nothing here ever deletes it.
    // Retired classes: nothing creates them any more, so the broker removes what is left once it has gone untouched for a while.
    DirClass { name: "checked-trees", owner: "retired (the capture that created checked trees is removed)", retention: Retention::AgeMs(RETIRED_RETENTION_MS), names: &[CHECKED_TREES], prefixes: &[] },
    DirClass { name: "source-freeze", owner: "retired (in-place freeze, ADR 0003)", retention: Retention::AgeMs(RETIRED_RETENTION_MS), names: &["source-freeze"], prefixes: &[] },
    DirClass { name: "remote-workspaces", owner: "retired (remote execution removed)", retention: Retention::AgeMs(RETIRED_RETENTION_MS), names: &["remote-workspaces"], prefixes: &[] },
    DirClass { name: "remote-inputs", owner: "retired (remote execution removed)", retention: Retention::AgeMs(RETIRED_RETENTION_MS), names: &["remote-inputs"], prefixes: &[] },
    DirClass { name: "sweep-holding", owner: "broker sweeps", retention: Retention::AgeMs(SWEEP_LEFTOVER_AGE_MS), names: &[], prefixes: &[SWEEP_PREFIX] },
    DirClass { name: "canary", owner: "broker (Dell canary)", retention: Retention::AgeMs(CANARY_RETENTION_MS), names: &[CANARY], prefixes: &[] },
    DirClass { name: "fixture-stubs", owner: "broker (test fixtures)", retention: Retention::AgeMs(FIXTURE_STUB_AGE_MS), names: FIXTURE_STUBS, prefixes: &[] },
];

/// The registered class of a name, when one owns it.
pub fn classify(name: &str) -> Option<&'static DirClass> {
    CLASSES.iter().find(|class| class.names.contains(&name) || class.prefixes.iter().any(|prefix| name.starts_with(prefix)))
}

/// Bytes and entry count of one registered class found at the top level of the managed root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ClassUsage {
    pub class: &'static str,
    pub owner: &'static str,
    pub entries: usize,
    pub bytes: u64,
}

/// A top-level entry of the managed root that no registered class owns.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Unregistered {
    pub path: PathBuf,
    pub bytes: u64,
}

/// A path the census could not read, and why. Its bytes are not in any count.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SkippedPath {
    pub path: PathBuf,
    pub reason: String,
}

/// Whether the counts are the whole managed root (GB-40). Zero is reported only for a class that was measured empty: an unreadable root, an
/// unreadable subtree, an entry that vanished mid-walk, the entry cap and a stopped worker all make the census incomplete, with the reason.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Completeness {
    pub complete: bool,
    /// Why it is not complete: `root-missing`, `root-unreadable`, `entry-cap`, `cancelled`, `entry-cut-short`, `unreadable-paths`.
    pub reasons: Vec<&'static str>,
    pub skipped: Vec<SkippedPath>,
    /// When the entry cap or a stop ended the scan early: the last top-level name measured, so the next pass resumes after it (names are visited in order).
    pub continue_after: Option<String>,
}

/// What the census found. `classes` lists every registered class, in registry order, including empty ones.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Census {
    pub classes: Vec<ClassUsage>,
    pub unregistered: Vec<Unregistered>,
    pub completeness: Completeness,
}

/// The most skipped paths one census records (the rest are counted in `unreadable-paths` without being listed).
const MAX_SKIPPED_LISTED: usize = 100;

/// Bytes under `path` and what could not be read on the way. Symlinks are measured as links and never followed. Stops when `cancel` is set.
fn measure_tree(path: &Path, cancel: &dyn Fn() -> bool, skipped: &mut Vec<SkippedPath>) -> u64 {
    let mut total = 0u64;
    let mut pending = vec![path.to_path_buf()];
    while let Some(next) = pending.pop() {
        if cancel() {
            break;
        }
        let meta = match fs::symlink_metadata(&next) {
            Ok(meta) => meta,
            Err(error) => {
                skipped.push(SkippedPath { path: next, reason: format!("metadata: {error}") });
                continue;
            }
        };
        if !meta.is_dir() || meta.file_type().is_symlink() {
            total += meta.len();
            continue;
        }
        match fs::read_dir(&next) {
            Ok(children) => {
                for child in children {
                    match child {
                        Ok(child) => pending.push(child.path()),
                        Err(error) => skipped.push(SkippedPath { path: next.clone(), reason: format!("entry: {error}") }),
                    }
                }
            }
            Err(error) => skipped.push(SkippedPath { path: next, reason: format!("read_dir: {error}") }),
        }
    }
    total
}

/// Reports the bytes of each registered class and each unregistered top-level entry of `managed_root`, and whether that is the whole root.
/// Reads only; deletes nothing.
pub fn census(managed_root: &Path) -> Census {
    census_from(managed_root, None, MAX_SCANNED_PER_DIR, &|| false)
}

/// One incremental pass of the census (GB-40): the top-level entries of `managed_root` after `after` (by name), at most `max_entries` of them,
/// stopping when `cancel` says so. An unreadable root, an unreadable subtree, an entry that vanished, the cap and a stop are reported in
/// `completeness` with their reason and, for the cap, where the next pass continues; classes that were not reached are not claimed empty
/// by a complete flag.
pub fn census_from(managed_root: &Path, after: Option<&str>, max_entries: usize, cancel: &dyn Fn() -> bool) -> Census {
    let mut classes: Vec<ClassUsage> = CLASSES.iter().map(|class| ClassUsage { class: class.name, owner: class.owner, entries: 0, bytes: 0 }).collect();
    let mut unregistered = Vec::new();
    let mut completeness = Completeness { complete: false, ..Completeness::default() };
    let entries = match fs::read_dir(managed_root) {
        Ok(entries) => entries,
        Err(error) => {
            let reason = if error.kind() == io::ErrorKind::NotFound { "root-missing" } else { "root-unreadable" };
            completeness.reasons.push(reason);
            completeness.skipped.push(SkippedPath { path: managed_root.to_path_buf(), reason: error.to_string() });
            return Census { classes, unregistered, completeness };
        }
    };
    let mut names: Vec<(std::ffi::OsString, PathBuf)> = Vec::new();
    for entry in entries {
        match entry {
            Ok(entry) => names.push((entry.file_name(), entry.path())),
            Err(error) => completeness.skipped.push(SkippedPath { path: managed_root.to_path_buf(), reason: format!("entry: {error}") }),
        }
    }
    names.sort();
    completeness.continue_after = after.map(str::to_owned);
    let mut stopped = false;
    let mut capped = false;
    let mut skipped_total = 0usize;
    for (measured, (name, path)) in names.into_iter().filter(|(name, _)| after.is_none_or(|after| name.to_string_lossy().as_ref() > after)).enumerate() {
        if cancel() {
            stopped = true;
            break;
        }
        if measured >= max_entries {
            capped = true;
            break;
        }
        let mut skipped = Vec::new();
        let bytes = measure_tree(&path, cancel, &mut skipped);
        // A stop during the walk may have cut this entry short. It is counted as far as it was read and the cursor moves past it, so an entry
        // too large for one step cannot hold the pass at the same place for ever; the pass is then never complete (`entry-cut-short`).
        if cancel() && !completeness.reasons.contains(&"entry-cut-short") {
            completeness.reasons.push("entry-cut-short");
        }
        skipped_total += skipped.len();
        completeness.skipped.extend(skipped.into_iter().take(MAX_SKIPPED_LISTED.saturating_sub(completeness.skipped.len())));
        completeness.continue_after = Some(name.to_string_lossy().into_owned());
        match name.to_str().and_then(classify) {
            Some(class) => {
                if let Some(row) = classes.iter_mut().find(|row| row.class == class.name) {
                    row.entries += 1;
                    row.bytes += bytes;
                }
            }
            None => unregistered.push(Unregistered { path, bytes }),
        }
    }
    let cancelled = stopped || cancel();
    if cancelled {
        completeness.reasons.push("cancelled");
    }
    if capped {
        completeness.reasons.push("entry-cap");
    }
    if !capped && !cancelled {
        completeness.continue_after = None;
    }
    if skipped_total > 0 || !completeness.skipped.is_empty() {
        completeness.reasons.push("unreadable-paths");
    }
    completeness.complete = completeness.reasons.is_empty();
    Census { classes, unregistered, completeness }
}

/// One leftover the cleanup removes, or would remove in a dry run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Leftover {
    pub path: PathBuf,
    pub class: &'static str,
    pub bytes: u64,
}

/// What a cleanup found and did. A dry run lists `leftovers` and removes nothing.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct LeftoverReport {
    pub dry_run: bool,
    pub leftovers: Vec<Leftover>,
    /// Leftovers removed. Always 0 in a dry run.
    pub removed: usize,
    /// Bytes of the leftovers removed.
    pub bytes_freed: u64,
    /// Leftovers whose removal failed. A later pass retries them.
    pub failed: usize,
}

/// Whether `path` was last written before `cutoff_ms`. Anything that cannot be read is not a leftover.
fn older_than(path: &Path, cutoff_ms: u64) -> bool {
    newest_mtime(path, cutoff_ms).is_ok_and(|newest| newest < cutoff_ms)
}

/// Whether `path` is a sccache fixture stub: a regular file, not a symlink, at most [`FIXTURE_STUB_MAX_BYTES`] long,
/// whose first line is a `#!` line naming `python`. Anything that cannot be read is not a stub.
fn is_fixture_stub(path: &Path) -> bool {
    let Ok(meta) = fs::symlink_metadata(path) else { return false };
    if !meta.is_file() || meta.len() > FIXTURE_STUB_MAX_BYTES {
        return false;
    }
    let Ok(bytes) = fs::read(path) else { return false };
    let first_line = bytes.split(|byte| *byte == b'\n').next().unwrap_or_default();
    first_line.starts_with(b"#!") && first_line.windows(6).any(|window| window == b"python")
}

/// The leftovers of one scan directory: registered entries with a finite retention that are older than it allows. In a fixture root
/// (`fixtures_only`) the only leftovers are fixture stubs; in the managed, control and temp roots fixture stubs are
/// never leftovers, whatever their name.
fn scan_dir(dir: &Path, now_ms: u64, fixtures_only: bool, found: &mut Vec<Leftover>) {
    let Ok(entries) = fs::read_dir(dir) else { return };
    for entry in entries.filter_map(Result::ok).take(MAX_SCANNED_PER_DIR) {
        let name = entry.file_name();
        let Some(class) = name.to_str().and_then(classify) else { continue };
        let Retention::AgeMs(age) = class.retention else { continue };
        let fixture_stub = class.name == "fixture-stubs";
        if fixture_stub != fixtures_only {
            continue;
        }
        let path = entry.path();
        let Ok(meta) = fs::symlink_metadata(&path) else { continue };
        if meta.file_type().is_symlink() {
            continue;
        }
        let cutoff = now_ms.saturating_sub(age);
        if fixture_stub && !is_fixture_stub(&path) {
            continue;
        }
        if older_than(&path, cutoff) {
            let bytes = tree_bytes(&path);
            found.push(Leftover { path, class: class.name, bytes });
        }
    }
}

/// Every leftover the broker owns: `rk-canary` and `.rk-sweep-*` in the managed root, the
/// control root and the temp root; and sccache fixture stubs, only directly under the caller's `fixture_roots` (see the
/// module documentation for the stub rule). Reads only. Nothing is removed here.
pub fn plan_leftovers(managed_root: &Path, fixture_roots: &[PathBuf], now_ms: u64) -> Vec<Leftover> {
    let mut found = Vec::new();
    let mut dirs: BTreeSet<PathBuf> = BTreeSet::new();
    dirs.insert(managed_root.to_path_buf());
    dirs.insert(rustright_core::layout::build_dir(managed_root));
    dirs.insert(managed_root.join(TEMP_DIR));
    for dir in &dirs {
        scan_dir(dir, now_ms, false, &mut found);
    }
    let fixture_dirs: BTreeSet<&PathBuf> = fixture_roots.iter().collect();
    for dir in fixture_dirs {
        scan_dir(dir, now_ms, true, &mut found);
    }
    found
}

/// The name a leftover is renamed to before it is deleted: a `.rk-sweep-*` name in the same directory, unique to this
/// process and pass. An entry already under that name is deleted as it is.
fn holding_name(path: &Path, now_ms: u64, index: usize) -> PathBuf {
    if path.file_name().and_then(|name| name.to_str()).is_some_and(|name| name.starts_with(SWEEP_PREFIX)) {
        return path.to_path_buf();
    }
    let parent = path.parent().unwrap_or(Path::new(""));
    parent.join(format!("{SWEEP_PREFIX}{}-{now_ms}-{index}", std::process::id()))
}

/// Renames a leftover to its holding name, then deletes it. A failed rename leaves it where it was.
fn remove_leftover(path: &Path, now_ms: u64, index: usize) -> io::Result<()> {
    let holding = holding_name(path, now_ms, index);
    if holding != path {
        fs::rename(path, &holding)?;
    }
    remove_path(&holding)
}

/// Finds the broker's leftovers and, unless `dry_run`, removes them. The creator's cleanup: a dry run reports every
/// leftover and deletes nothing. Never fails: an unreadable directory contributes nothing.
pub fn clean_leftovers(managed_root: &Path, fixture_roots: &[PathBuf], now_ms: u64, dry_run: bool) -> LeftoverReport {
    let leftovers = plan_leftovers(managed_root, fixture_roots, now_ms);
    let mut report = LeftoverReport { dry_run, leftovers: leftovers.clone(), ..LeftoverReport::default() };
    if dry_run {
        return report;
    }
    for (index, leftover) in leftovers.iter().enumerate() {
        match remove_leftover(&leftover.path, now_ms, index) {
            Ok(()) => {
                report.removed += 1;
                report.bytes_freed += leftover.bytes;
            }
            Err(_) => report.failed += 1,
        }
    }
    report
}
