//! The managed-roots migration (Adrian, 2026-11-04: "it should be under d/.rustright"): the broker's and the installer's data leave `.rightkit-managed`.
//!
//! `rustright-install cutover --migrate-managed-roots`, run inside the cutover's stop window and never by detection. The old broker is stopped and
//! drained first, so nothing runs inside either root while this renames.
//!
//! Nothing is copied. Each entry the broker and the installer own is RENAMED on its own volume from the old data root to the new one (`.rightkit-managed`
//! to `.rustright`), so receipts, workspaces and caches arrive intact and no cache is cold. RightKit's gate data (`snapshots`, `trusted-gates`, `pins`,
//! `build-ownership`, `scan-tools`, `checkers`, `credential-provider`, `qa-runners`, `runs`, `artifacts`) and every other app's leftovers stay where they are: the old data root becomes the gate
//! root (`broker.gateRoot`). A rename across volumes is refused with a clear error.
//!
//! | Where | What moves |
//! |---|---|
//! | data root | `rightkit-build-control` (renamed `build-control`), `state`, `logs`, `receipts`, `snapshot-leases`, `snapshot-requests`, `attestation`, `tmp`, `agent-bin`, `agent-policy`, `zig`, `ownership-install`, `rk-canary`, `.rk-sweep-*`, `.rightkit-probe-*`; on a one-root host (Windows before rustright#54: control root = data root) also the control files: `config.json` and its backups, `approval.json`, the launcher and task XML, the watchdog's files, `health.json`, `install-readback.json`, the old `state.db*` |
//! | control root (a host whose control root is its own directory: the Mac, a Windows host on the internal-drive layout) | the whole directory, `RightKit/build-control` to `RustRight/build-control`, and the `rightkit-build-control` directory inside it to `build-control` |
//!
//! Forwarding. Every app's PATH names `<gate root>/agent-bin`, so that one path is left behind as a DIRECTORY LINK (a symlink on macOS, a junction on
//! Windows) to the new `agent-bin`, and a control root that moved leaves a link at its old path too. A link, and not a directory of shim files, because
//! the directory is shared: `right-ctl` and other tools write their own entries into it, and a link keeps one set of entries, where forwarding shim
//! files would fork the namespace and every future entry would have to be mirrored. The broker never reads through such a link: it resolves
//! `agent-bin`, `snapshots`, `snapshot-leases` and `snapshot-requests` from its config's own roots, where its `is_link` checks pass, and nothing it
//! checks sits behind a link. `snapshots` is never forwarded, because the broker refuses a link there. On Windows a junction made by a non-elevated
//! process is untrusted by RedirectionGuard (rustright#9), so the migration refuses unless the cutover runs elevated (`layout::require_alias_trust`).
//!
//! Journal. Before the first rename a journal `managed-move-<stamp>.journal.json` is written into the new data root, and again after every step (state
//! `applying`, then `committed` or `rolled-back`). It lists every step with its `from`, `to` and whether it is done, and names a copy of the old config made
//! first, so a migration that died in the stop window is undone by `rustright-install managed-roots-rollback --journal P --apply`. A failure inside the
//! cutover undoes the steps in reverse by the same list, aliases first.
//!
//! Counts. A rename moves a directory whole, so each one is verified by its top-level entry count before and after, and by the old name being gone.

use crate::fsutil::{create_dir_alias, remove_link, rename_with_retry, write_atomic};
use crate::layout::{is_cross_device, same_volume, strip_root};
use crate::split::{utc_stamp, CONFIG_PREFIX, CONTROL_FILES, SUPERSEDED_FILES};
use rustright_config::Platform;
use rustright_core::layout::{BUILD_DIR, LEGACY_BUILD_DIR};
use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

/// The schema of the journal file.
pub const JOURNAL_SCHEMA: &str = "rustright.managed-move-journal.v1";
/// Prefix of the journal file's name, in the new data root (`rustright_service::leftovers::MIGRATION_JOURNAL_PREFIX`).
pub const JOURNAL_PREFIX: &str = "managed-move-";
/// The suffix that marks a journal (the config backup shares the prefix).
const JOURNAL_SUFFIX: &str = ".journal.json";
/// The shared agent directory every app's PATH names.
const AGENT_BIN: &str = "agent-bin";
/// Directories of the old data root that the broker and the installer own, renamed to the same name in the new data root.
const DATA_DIRS: &[&str] = &["state", "logs", "receipts", "snapshot-leases", "snapshot-requests", "attestation", "tmp", AGENT_BIN, "agent-policy", "zig", "ownership-install", "rk-canary"];
/// Prefixes of the broker's own leftovers: the sweep holding names and the data-root probe files.
const DATA_PREFIXES: &[&str] = &[".rk-sweep-", ".rightkit-probe-"];
/// The prefix of the broker's old SQLite state files in a control root.
const STATE_DB_PREFIX: &str = "state.db";
/// The previous scheduled-task definition file (`layout::OLD_TASK_XML_FILE`), still the old control root's on a host that never removed it.
const OLD_TASK_XML_FILE: &str = "rightkit-broker-task.xml";

fn io_error(path: &Path, error: io::Error) -> RkError {
    RkError::new(format!("{}: {error}", path.display()))
}

fn exists(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok()
}

fn is_link(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|metadata| metadata.file_type().is_symlink())
}

fn is_real_dir(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|metadata| metadata.is_dir())
}

fn is_empty_dir(path: &Path) -> bool {
    is_real_dir(path) && fs::read_dir(path).map(|mut entries| entries.next().is_none()).unwrap_or(false)
}

fn resolves_to(link: &Path, target: &Path) -> bool {
    matches!((fs::canonicalize(link), fs::canonicalize(target)), (Ok(a), Ok(b)) if a == b)
}

fn same_path(a: &Path, b: &Path) -> bool {
    a.components().collect::<PathBuf>() == b.components().collect::<PathBuf>()
}

/// The number of entries directly inside a directory.
fn count_children(path: &Path) -> RkResult<u64> {
    let entries = fs::read_dir(path).map_err(|error| io_error(path, error))?;
    let mut count = 0u64;
    for entry in entries {
        entry.map_err(|error| io_error(path, error))?;
        count += 1;
    }
    Ok(count)
}

/// The nearest ancestor of `path` that exists (the path itself when it does).
fn existing_ancestor(path: &Path) -> PathBuf {
    let mut cursor = path.to_path_buf();
    while !cursor.exists() {
        match cursor.parent() {
            Some(parent) => cursor = parent.to_path_buf(),
            None => break,
        }
    }
    cursor
}

/// Whether `name` is a control file or directory of a one-root host's control root.
fn is_control_name(name: &str) -> bool {
    CONTROL_FILES.contains(&name)
        || SUPERSEDED_FILES.contains(&name)
        || name == OLD_TASK_XML_FILE
        || name == crate::watchdog::WATCHDOG_LAUNCHER_FILE
        || name == crate::watchdog::WATCHDOG_TASK_XML_FILE
        || name == crate::watchdog::WATCHDOG_STATE_FILE
        || name.starts_with(CONFIG_PREFIX)
        || name.starts_with(STATE_DB_PREFIX)
}

/// The name an old data-root entry has in the new data root, or `None` when the entry is not the broker's or the installer's and stays.
pub fn destination(name: &str, one_root: bool) -> Option<String> {
    if name == LEGACY_BUILD_DIR {
        return Some(BUILD_DIR.to_owned());
    }
    if DATA_DIRS.contains(&name) || DATA_PREFIXES.iter().any(|prefix| name.starts_with(prefix)) {
        return Some(name.to_owned());
    }
    if one_root && is_control_name(name) {
        return Some(name.to_owned());
    }
    None
}

/// Why an entry that stays stays, for the plan.
fn stay_label(name: &str) -> &'static str {
    match name {
        "snapshots" | "build-ownership" | "pins" | "scan-tools" | "trusted-gates" | "checkers" | "credential-provider" | "qa-runners" | "build-helper-trace" => {
            "RightKit gate data: stays in the gate root"
        }
        "runs" | "artifacts" => "app storage (runs and artifacts, one storage root): stays in the gate root, see the open question",
        "checked-trees" | "source-freeze" | "remote-workspaces" | "remote-inputs" => "retired class (nothing creates it): left for RightKit or the operator to delete",
        _ if name.starts_with("runtime") || name == "broker.sock" => "a retired runtime or link of the old layout: not moved, not deleted",
        _ if ["legion-", "mailright-", "viewright-"].iter().any(|prefix| name.starts_with(prefix)) => "another app's leftover: untouched",
        _ => "not owned by the broker or the installer: untouched",
    }
}

/// The first component of a path tail that may start with a separator, and what follows it (with its leading separator).
fn first_component(rest: &str) -> Option<(&str, &str)> {
    let trimmed = rest.trim_start_matches(['/', '\\']);
    if trimmed.is_empty() {
        return None;
    }
    let end = trimmed.find(['/', '\\']).unwrap_or(trimmed.len());
    Some((&trimmed[..end], &trimmed[end..]))
}

/// `base` followed by `rest` when `rest` is not empty.
fn join_rest(base: PathBuf, rest: &Path) -> PathBuf {
    if rest.as_os_str().is_empty() {
        base
    } else {
        base.join(rest)
    }
}

/// One data-side rename.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Entry {
    pub name: String,
    pub to_name: String,
    pub is_dir: bool,
    /// Entries directly inside a directory (0 for a file).
    pub children: u64,
    /// Bytes of a file (0 for a directory).
    pub bytes: u64,
}

/// What a read-only look at the host found.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Scan {
    pub entries: Vec<Entry>,
    /// A control root that is its own directory (not the data root) is renamed whole.
    pub control_move: bool,
    /// The `rightkit-build-control` directory inside the (new) control root is renamed `build-control`.
    pub nested: bool,
    /// Entries of the old data root that stay, with why.
    pub stays: Vec<(String, &'static str)>,
    /// `agent-bin` is already a link to the new directory (a finished earlier run).
    pub already_forwarded: bool,
}

impl Scan {
    /// Nothing is left to move.
    pub fn is_done(&self) -> bool {
        self.entries.is_empty() && !self.control_move && !self.nested
    }
}

/// The migration of one host: the old and new data roots and control roots.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ManagedPlan {
    /// The old data root, which stays as the gate root.
    pub old_data: PathBuf,
    pub new_data: PathBuf,
    pub old_control: PathBuf,
    pub new_control: PathBuf,
    /// The stamp of the journal's name: UTC `YYYYMMDDTHHMMSSZ`.
    pub stamp: String,
}

/// One journaled step: a rename (`from` to `to`) or a forwarding link (a link at `from` that resolves to `to`).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Step {
    pub kind: &'static str,
    pub from: PathBuf,
    pub to: PathBuf,
    /// For a renamed directory, its entry count before the rename.
    pub children: Option<u64>,
    pub done: bool,
}

impl Step {
    fn rename(from: PathBuf, to: PathBuf, children: Option<u64>) -> Self {
        Self { kind: "rename", from, to, children, done: false }
    }

    fn link(at: PathBuf, target: PathBuf) -> Self {
        Self { kind: "link", from: at, to: target, children: None, done: false }
    }
}

/// What the migration made, so a failure can undo it and the commit can record it.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct ManagedTxn {
    plan: Option<ManagedPlan>,
    steps: Vec<Step>,
    journal: Option<PathBuf>,
    config_backup: Option<PathBuf>,
    config_original: Option<PathBuf>,
    stays: Vec<(String, &'static str)>,
}

fn remove_alias(path: &Path) -> Result<(), String> {
    if !is_link(path) {
        return Err(format!("{} is not a forwarding link any more; left alone", path.display()));
    }
    remove_link(path).map_err(|error| format!("cannot remove the forwarding link {}: {error}", path.display()))
}

fn restore_rename(step: &Step) -> Result<(), String> {
    if !exists(&step.to) {
        return Err(format!("{} is missing, so it cannot be renamed back to {}", step.to.display(), step.from.display()));
    }
    if is_empty_dir(&step.from) {
        let _ = fs::remove_dir(&step.from);
    }
    if exists(&step.from) {
        return Err(format!("cannot rename {} back to {}: the old path exists, so the entry stays at its new name", step.to.display(), step.from.display()));
    }
    rename_with_retry(&step.to, &step.from).map_err(|error| format!("cannot rename {} back to {}: {error}", step.to.display(), step.from.display()))
}

/// Reverses every done step, last first (a forwarding link before the rename it points into). Every reversal is attempted; the failures are returned.
fn undo_steps(steps: &[Step]) -> Vec<String> {
    let mut failures = Vec::new();
    for step in steps.iter().rev().filter(|step| step.done) {
        let result = if step.kind == "link" { remove_alias(&step.from) } else { restore_rename(step) };
        if let Err(message) = result {
            failures.push(message);
        }
    }
    failures
}

impl ManagedTxn {
    /// Reverses every step this run made. Every reversal is attempted; failures are reported together.
    pub fn undo(&self) -> RkResult<()> {
        let failures = undo_steps(&self.steps);
        let state = if failures.is_empty() { "rolled-back" } else { "rollback-failed" };
        if let Some(plan) = &self.plan {
            // Best effort: the entries are what matters; the journal only records the outcome.
            let _ = plan.write_journal(state, &self.steps, self.config_backup.as_deref(), self.config_original.as_deref(), &self.stays);
        }
        if failures.is_empty() {
            Ok(())
        } else {
            Err(RkError::new(failures.join("; ")))
        }
    }

    /// Undoes what was made and returns `error`, with a note when the undo itself failed.
    fn abort(&self, error: RkError) -> RkError {
        match self.undo() {
            Ok(()) => error,
            Err(undo_error) => RkError::new(format!("{}; undoing the earlier steps also failed: {}", error.message, undo_error.message)),
        }
    }

    fn persist(&self, state: &str) -> RkResult<()> {
        match &self.plan {
            Some(plan) => plan.write_journal(state, &self.steps, self.config_backup.as_deref(), self.config_original.as_deref(), &self.stays).map(|_| ()),
            None => Ok(()),
        }
    }

    /// The journal file, once written.
    pub fn journal(&self) -> Option<&Path> {
        self.journal.as_deref()
    }

    /// The renames made, as `(old path, new path)`.
    pub fn renames(&self) -> Vec<(PathBuf, PathBuf)> {
        self.steps.iter().filter(|step| step.kind == "rename" && step.done).map(|step| (step.from.clone(), step.to.clone())).collect()
    }

    /// The forwarding links made, as `(link, target)`.
    pub fn links(&self) -> Vec<(PathBuf, PathBuf)> {
        self.steps.iter().filter(|step| step.kind == "link" && step.done).map(|step| (step.from.clone(), step.to.clone())).collect()
    }
}

impl ManagedPlan {
    pub fn new(old_data: PathBuf, new_data: PathBuf, old_control: PathBuf, new_control: PathBuf, stamp: String) -> Self {
        Self { old_data, new_data, old_control, new_control, stamp }
    }

    /// The control root is the data root (Windows before rustright#54): the control entries are in the data root.
    pub fn one_root(&self) -> bool {
        same_path(&self.old_data, &self.old_control)
    }

    /// The journal file of this run.
    pub fn journal_path(&self) -> PathBuf {
        self.new_data.join(format!("{JOURNAL_PREFIX}{}{JOURNAL_SUFFIX}", self.stamp))
    }

    fn config_backup_path(&self) -> PathBuf {
        self.new_data.join(format!("{JOURNAL_PREFIX}{}.config.json", self.stamp))
    }

    fn old_config_path(&self) -> PathBuf {
        if self.one_root() {
            self.old_data.join("config.json")
        } else {
            self.old_control.join("config.json")
        }
    }

    /// A journal of an earlier run that is still `applying`: the host is half-moved, and nothing is migrated on top of it.
    fn unfinished_journal(&self) -> RkResult<Option<PathBuf>> {
        let Ok(entries) = fs::read_dir(&self.new_data) else { return Ok(None) };
        for entry in entries.filter_map(Result::ok) {
            let name = entry.file_name().to_string_lossy().into_owned();
            if !name.starts_with(JOURNAL_PREFIX) || !name.ends_with(JOURNAL_SUFFIX) {
                continue;
            }
            let state = fs::read_to_string(entry.path())
                .ok()
                .and_then(|text| serde_json::from_str::<Value>(text.trim_start_matches('\u{feff}')).ok())
                .and_then(|value| value.get("state").and_then(Value::as_str).map(str::to_owned));
            if state.as_deref() == Some("applying") {
                return Ok(Some(entry.path()));
            }
        }
        Ok(None)
    }

    /// A read-only look at the host: the entries to rename, the control root to move, what stays. Refuses a link among the entries, a destination that
    /// already exists, a journal still `applying`, and a rename across volumes. Run before the stop and again inside the stop window.
    pub fn scan(&self) -> RkResult<Scan> {
        let one_root = self.one_root();
        if same_path(&self.old_data, &self.new_data) || self.new_data.starts_with(&self.old_data) || self.old_data.starts_with(&self.new_data) {
            return Err(RkError::new(format!("the old data root {} and the new one {} must be separate directories, neither inside the other", self.old_data.display(), self.new_data.display())));
        }
        if let Some(journal) = self.unfinished_journal()? {
            return Err(RkError::new(format!(
                "the journal {} says an earlier managed-roots migration died half way; finish it with `rustright-install managed-roots-rollback --journal {} --apply`, then rerun",
                journal.display(),
                journal.display()
            )));
        }
        let mut scan = Scan::default();
        // The data side already ran when the new build directory is there and the old one is gone. The old root is RightKit's by then and may hold entries
        // that share a name with ours (its own `tmp`, `logs`): they are not ours to move, and a second run must say there is nothing to do, not refuse.
        let data_done = is_real_dir(&self.new_data.join(BUILD_DIR)) && !exists(&self.old_data.join(LEGACY_BUILD_DIR));
        match fs::metadata(&self.old_data) {
            Ok(metadata) if metadata.is_dir() => {
                let mut names: Vec<String> =
                    fs::read_dir(&self.old_data).map_err(|error| io_error(&self.old_data, error))?.filter_map(Result::ok).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
                names.sort();
                for name in names {
                    let destination_name = if data_done { None } else { destination(&name, one_root) };
                    let Some(to_name) = destination_name else {
                        let label = stay_label(&name);
                        scan.stays.push((name, label));
                        continue;
                    };
                    let from = self.old_data.join(&name);
                    let metadata = fs::symlink_metadata(&from).map_err(|error| io_error(&from, error))?;
                    if metadata.file_type().is_symlink() {
                        if name == AGENT_BIN && resolves_to(&from, &self.new_data.join(AGENT_BIN)) {
                            scan.already_forwarded = true;
                            continue;
                        }
                        return Err(RkError::new(format!("{} is a link; the migration renames real entries and never follows or moves a link. Resolve it by hand, then rerun", from.display())));
                    }
                    let to = self.new_data.join(&to_name);
                    if exists(&to) {
                        return Err(RkError::new(format!("the new path {} already exists, so {} was not moved; nothing was changed. Resolve it by hand, then rerun", to.display(), from.display())));
                    }
                    let is_dir = metadata.is_dir();
                    let children = if is_dir { count_children(&from)? } else { 0 };
                    scan.entries.push(Entry { name, to_name, is_dir, children, bytes: if is_dir { 0 } else { metadata.len() } });
                }
            }
            Ok(_) => return Err(RkError::new(format!("the old data root {} is not a directory", self.old_data.display()))),
            Err(error) if error.kind() == io::ErrorKind::NotFound => {}
            Err(error) => return Err(io_error(&self.old_data, error)),
        }
        if !one_root {
            match fs::symlink_metadata(&self.old_control) {
                Ok(metadata) if metadata.file_type().is_symlink() => {
                    if !resolves_to(&self.old_control, &self.new_control) {
                        return Err(RkError::new(format!("the old control root {} is a link to somewhere else than {}; refusing to move it", self.old_control.display(), self.new_control.display())));
                    }
                }
                Ok(metadata) if metadata.is_dir() => {
                    if exists(&self.new_control) && !is_empty_dir(&self.new_control) {
                        return Err(RkError::new(format!(
                            "the old control root {} and the new one {} both exist; nothing was moved. Resolve it by hand (keep the one holding the config), then rerun",
                            self.old_control.display(),
                            self.new_control.display()
                        )));
                    }
                    scan.control_move = true;
                }
                Ok(_) => return Err(RkError::new(format!("the old control root {} is not a directory", self.old_control.display()))),
                Err(error) if error.kind() == io::ErrorKind::NotFound => {
                    if !is_real_dir(&self.new_control) {
                        return Err(RkError::new(format!("neither the old control root {} nor the new one {} exists", self.old_control.display(), self.new_control.display())));
                    }
                }
                Err(error) => return Err(io_error(&self.old_control, error)),
            }
            let probe = if scan.control_move { &self.old_control } else { &self.new_control };
            scan.nested = is_real_dir(&probe.join(LEGACY_BUILD_DIR)) && !exists(&probe.join(BUILD_DIR));
        }
        if !scan.entries.is_empty() {
            let ancestor = existing_ancestor(&self.new_data);
            match same_volume(&self.old_data, &ancestor) {
                Ok(true) => {}
                Ok(false) => return Err(cross_volume(&self.old_data, &self.new_data, None)),
                Err(error) => return Err(RkError::new(format!("cannot compare the volumes of {} and {}: {error}", self.old_data.display(), ancestor.display()))),
            }
        }
        if scan.control_move {
            let ancestor = existing_ancestor(&self.new_control);
            match same_volume(&self.old_control, &ancestor) {
                Ok(true) => {}
                Ok(false) => return Err(cross_volume(&self.old_control, &self.new_control, None)),
                Err(error) => return Err(RkError::new(format!("cannot compare the volumes of {} and {}: {error}", self.old_control.display(), ancestor.display()))),
            }
        }
        Ok(scan)
    }

    /// Whether the host is already on the new layout (nothing to move and the new build directory is there), or has nothing to migrate at all (an error).
    /// `Ok(Some(scan))` is a migration to run.
    pub fn pending(&self) -> RkResult<Option<Scan>> {
        let scan = self.scan()?;
        if !scan.is_done() {
            return Ok(Some(scan));
        }
        if is_real_dir(&self.new_data.join(BUILD_DIR)) {
            return Ok(None);
        }
        Err(RkError::new(format!("nothing to migrate: neither {} nor {} holds the broker's data directory", self.old_data.display(), self.new_data.display())))
    }

    /// The steps of a scan, in the order they run.
    fn steps_of(&self, scan: &Scan) -> RkResult<Vec<Step>> {
        let mut steps = Vec::new();
        if scan.control_move {
            steps.push(Step::rename(self.old_control.clone(), self.new_control.clone(), Some(count_children(&self.old_control)?)));
        }
        if scan.nested {
            let base = if scan.control_move { self.old_control.join(LEGACY_BUILD_DIR) } else { self.new_control.join(LEGACY_BUILD_DIR) };
            let children = count_children(&base)?;
            steps.push(Step::rename(self.new_control.join(LEGACY_BUILD_DIR), self.new_control.join(BUILD_DIR), Some(children)));
        }
        for entry in &scan.entries {
            steps.push(Step::rename(self.old_data.join(&entry.name), self.new_data.join(&entry.to_name), entry.is_dir.then_some(entry.children)));
        }
        if scan.entries.iter().any(|entry| entry.name == AGENT_BIN) {
            steps.push(Step::link(self.old_data.join(AGENT_BIN), self.new_data.join(AGENT_BIN)));
        }
        if scan.control_move {
            steps.push(Step::link(self.old_control.clone(), self.new_control.clone()));
        }
        Ok(steps)
    }

    fn run_step(&self, step: &Step) -> RkResult<()> {
        if step.kind == "link" {
            if exists(&step.from) {
                return Err(RkError::new(format!(
                    "cannot leave a forwarding link at {} -> {}: the old path already exists (something recreated it during the stop window); refusing to replace it",
                    step.from.display(),
                    step.to.display()
                )));
            }
            create_dir_alias(&step.to, &step.from).map_err(|error| RkError::new(format!("cannot leave a forwarding link at {} -> {}: {error}", step.from.display(), step.to.display())))?;
            if !resolves_to(&step.from, &step.to) {
                return Err(RkError::new(format!("the forwarding link {} does not resolve to {}", step.from.display(), step.to.display())));
            }
            return Ok(());
        }
        if let Some(parent) = step.to.parent() {
            fs::create_dir_all(parent).map_err(|error| io_error(parent, error))?;
        }
        if is_empty_dir(&step.to) {
            fs::remove_dir(&step.to).map_err(|error| RkError::new(format!("cannot remove the empty {}: {error}", step.to.display())))?;
        }
        rename_with_retry(&step.from, &step.to).map_err(|error| {
            if is_cross_device(&error) {
                cross_volume(&step.from, &step.to, Some(&error))
            } else {
                RkError::new(format!("cannot rename {} to {}: {error}", step.from.display(), step.to.display()))
            }
        })?;
        if exists(&step.from) {
            return Err(RkError::new(format!("{} still exists after it was renamed to {}", step.from.display(), step.to.display())));
        }
        if let Some(before) = step.children {
            let after = count_children(&step.to)?;
            if after != before {
                return Err(RkError::new(format!("{} holds {after} entries where {} held {before}", step.to.display(), step.from.display())));
            }
        }
        Ok(())
    }

    /// Writes the journal (atomically) and returns its path.
    fn write_journal(&self, state: &str, steps: &[Step], config_backup: Option<&Path>, config_original: Option<&Path>, stays: &[(String, &'static str)]) -> RkResult<PathBuf> {
        let steps: Vec<Value> =
            steps.iter().map(|step| json!({ "kind": step.kind, "from": step.from.to_string_lossy(), "to": step.to.to_string_lossy(), "children": step.children, "done": step.done })).collect();
        let stays: Vec<Value> = stays.iter().map(|(name, why)| json!({ "name": name, "why": why })).collect();
        let document = json!({
            "schema": JOURNAL_SCHEMA,
            "state": state,
            "stamp": self.stamp,
            "oldDataRoot": self.old_data.to_string_lossy(),
            "newDataRoot": self.new_data.to_string_lossy(),
            "oldControlRoot": self.old_control.to_string_lossy(),
            "newControlRoot": self.new_control.to_string_lossy(),
            "configBackup": config_backup.map(|path| path.to_string_lossy().into_owned()),
            "configOriginal": config_original.map(|path| path.to_string_lossy().into_owned()),
            "steps": steps,
            "staysInOldRoot": stays,
        });
        let mut text = serde_json::to_string_pretty(&document).map_err(|error| RkError::new(error.to_string()))?;
        text.push('\n');
        let path = self.journal_path();
        write_atomic(&path, text.as_bytes(), 0o600, Platform::host())?;
        Ok(path)
    }

    /// Renames the entries, makes the forwarding links, and verifies each rename by its entry count, in the stop window. The journal is written first and
    /// after every step. A failure undoes every step already made and returns the error.
    pub fn apply(&self) -> RkResult<ManagedTxn> {
        let scan = self.scan()?;
        let steps = self.steps_of(&scan)?;
        fs::create_dir_all(&self.new_data).map_err(|error| RkError::new(format!("cannot create the new data root {}: {error}", self.new_data.display())))?;
        // A copy of the old config goes next to the journal first: a run that dies after the config is rewritten still has the original to restore.
        let original = self.old_config_path();
        let backup = self.config_backup_path();
        let (config_backup, config_original) = if original.is_file() {
            fs::copy(&original, &backup).map_err(|error| RkError::new(format!("cannot copy {} to {}: {error}", original.display(), backup.display())))?;
            (Some(backup), Some(original))
        } else {
            (None, None)
        };
        let mut txn = ManagedTxn { plan: Some(self.clone()), steps, journal: Some(self.journal_path()), config_backup, config_original, stays: scan.stays.clone() };
        txn.persist("applying")?;
        for index in 0..txn.steps.len() {
            let step = txn.steps[index].clone();
            if let Err(error) = self.run_step(&step) {
                return Err(txn.abort(error));
            }
            txn.steps[index].done = true;
            if let Err(error) = txn.persist("applying") {
                return Err(txn.abort(error));
            }
        }
        Ok(txn)
    }

    /// Runs after the new broker passed the install readback: checks every forwarding link still resolves and marks the journal `committed`. Nothing is
    /// fatal, because the new layout already runs; a failure is a note.
    pub fn commit(&self, txn: &ManagedTxn) -> Vec<String> {
        let mut notes = Vec::new();
        for (link, target) in txn.links() {
            if !resolves_to(&link, &target) {
                notes.push(format!("the forwarding link {} no longer resolves to {}; recreate it by hand", link.display(), target.display()));
            }
        }
        if let Err(error) = txn.persist("committed") {
            notes.push(format!("the journal was not marked committed: {}", error.message));
        }
        notes
    }

    /// The new path of an old path that names a moved entry; any other path is returned as it is.
    pub fn moved_path(&self, path: &Path) -> PathBuf {
        if !self.one_root() {
            if let Ok(rest) = path.strip_prefix(&self.old_control) {
                let mut parts = rest.components();
                return match parts.next() {
                    Some(first) if first.as_os_str() == LEGACY_BUILD_DIR => join_rest(self.new_control.join(BUILD_DIR), parts.as_path()),
                    _ => join_rest(self.new_control.clone(), rest),
                };
            }
        }
        if let Ok(rest) = path.strip_prefix(&self.old_data) {
            let mut parts = rest.components();
            if let Some(first) = parts.next() {
                if let Some(to_name) = destination(&first.as_os_str().to_string_lossy(), self.one_root()) {
                    return join_rest(self.new_data.join(to_name), parts.as_path());
                }
            }
        }
        path.to_path_buf()
    }

    /// The old path of a new path that names a moved entry (the inverse of [`Self::moved_path`]); any other path is returned as it is.
    pub fn path_before_move(&self, path: &Path) -> PathBuf {
        if !self.one_root() {
            if let Ok(rest) = path.strip_prefix(&self.new_control) {
                let mut parts = rest.components();
                return match parts.next() {
                    Some(first) if first.as_os_str() == BUILD_DIR => join_rest(self.old_control.join(LEGACY_BUILD_DIR), parts.as_path()),
                    _ => join_rest(self.old_control.clone(), rest),
                };
            }
        }
        if let Ok(rest) = path.strip_prefix(&self.new_data) {
            let mut parts = rest.components();
            if let Some(first) = parts.next() {
                let name = first.as_os_str().to_string_lossy().into_owned();
                if name == BUILD_DIR {
                    return join_rest(self.old_data.join(LEGACY_BUILD_DIR), parts.as_path());
                }
                if destination(&name, self.one_root()).as_deref() == Some(name.as_str()) && name != BUILD_DIR {
                    return join_rest(self.old_data.join(name), parts.as_path());
                }
            }
        }
        path.to_path_buf()
    }

    /// The new text of a config path string that names a moved entry, or `None`: the old data root itself, the entries that stay and every path outside
    /// the old roots stay as they are.
    fn rebase_text(&self, text: &str) -> Option<String> {
        let new_data = self.new_data.to_string_lossy().into_owned();
        let separator = if new_data.contains('\\') { '\\' } else { '/' };
        let trim = |root: &str| root.trim_end_matches(['/', '\\']).to_owned();
        if !self.one_root() {
            if let Some(rest) = strip_root(text, &self.old_control.to_string_lossy()) {
                let new_control = trim(&self.new_control.to_string_lossy());
                return Some(match first_component(rest) {
                    Some((first, after)) if first == LEGACY_BUILD_DIR => format!("{new_control}{separator}{BUILD_DIR}{after}"),
                    _ => format!("{new_control}{rest}"),
                });
            }
        }
        let rest = strip_root(text, &self.old_data.to_string_lossy())?;
        let (first, after) = first_component(rest)?;
        let to_name = destination(first, self.one_root())?;
        Some(format!("{}{separator}{to_name}{after}", trim(&new_data)))
    }

    fn walk(&self, value: &mut Value, pointer: &str, rewrites: &mut Vec<String>) {
        match value {
            Value::String(text) => {
                if let Some(next) = self.rebase_text(text) {
                    rewrites.push(format!("{pointer}: {text} -> {next}"));
                    *text = next;
                }
            }
            Value::Array(items) => items.iter_mut().enumerate().for_each(|(index, item)| self.walk(item, &format!("{pointer}/{index}"), rewrites)),
            Value::Object(map) => map.iter_mut().for_each(|(key, item)| self.walk(item, &format!("{pointer}/{key}"), rewrites)),
            _ => {}
        }
    }

    /// The config with every path that names a moved entry rebased, `broker.externalRoot.path` set to the new data root, `broker.gateRoot` set to the old one
    /// (where `snapshots` stay), `broker.controlRoot` (when the config states one) set to the new control root, and the endpoint set. Also returns each rewrite.
    pub fn rewrite_config_reporting(&self, config: &Value, endpoint: &str, windows: bool) -> (Value, Vec<String>) {
        let mut out = config.clone();
        let mut rewrites = Vec::new();
        self.walk(&mut out, "", &mut rewrites);
        let new_data = self.new_data.to_string_lossy().into_owned();
        let old_data = self.old_data.to_string_lossy().into_owned();
        let new_control = self.new_control.to_string_lossy().into_owned();
        if let Some(broker) = out.get_mut("broker").and_then(Value::as_object_mut) {
            if let Some(external) = broker.get_mut("externalRoot").and_then(Value::as_object_mut) {
                external.insert("path".to_owned(), Value::String(new_data.clone()));
            }
            rewrites.push(format!("/broker/externalRoot/path: {old_data} -> {new_data}"));
            broker.insert("gateRoot".to_owned(), Value::String(old_data.clone()));
            rewrites.push(format!("/broker/gateRoot: (none) -> {old_data}"));
            if broker.contains_key("controlRoot") {
                broker.insert("controlRoot".to_owned(), Value::String(new_control.clone()));
                rewrites.push(format!("/broker/controlRoot -> {new_control}"));
            }
        }
        let key = if windows { "windowsPipe" } else { "unixSocket" };
        if config.get(key).and_then(Value::as_str) != Some(endpoint) {
            rewrites.push(format!("/{key}: {} -> {endpoint}", config.get(key).and_then(Value::as_str).unwrap_or("(none)")));
        }
        out[key] = Value::String(endpoint.to_owned());
        (out, rewrites)
    }

    /// One line per effect, for the PLAN output.
    pub fn describe(&self) -> String {
        let mut lines = vec![format!(
            "managed-roots migration (Adrian, 2026-11-04): the broker's and the installer's data leave {} for {}; RightKit's gate data stays",
            self.old_data.display(),
            self.new_data.display()
        )];
        match self.scan() {
            Ok(scan) => {
                if scan.is_done() {
                    lines.push("  nothing to rename: the host is already on the new layout".to_owned());
                }
                if scan.control_move {
                    lines.push(format!("  rename {} -> {} (the whole control root, same volume, atomic)", self.old_control.display(), self.new_control.display()));
                }
                if scan.nested {
                    lines.push(format!("  rename {} -> {} (inside the control root)", self.new_control.join(LEGACY_BUILD_DIR).display(), self.new_control.join(BUILD_DIR).display()));
                }
                for entry in &scan.entries {
                    let detail = if entry.is_dir { format!("{} entries", entry.children) } else { format!("{} bytes", entry.bytes) };
                    lines.push(format!(
                        "  rename {} -> {} ({detail}; same volume, atomic; each directory verified by its entry count)",
                        self.old_data.join(&entry.name).display(),
                        self.new_data.join(&entry.to_name).display()
                    ));
                }
                if scan.entries.iter().any(|entry| entry.name == AGENT_BIN) {
                    let kind = if cfg!(windows) { "directory junction" } else { "symlink" };
                    lines.push(format!(
                        "  forward {} -> {} ({kind}; every app's PATH still names the old path; removed again on rollback)",
                        self.old_data.join(AGENT_BIN).display(),
                        self.new_data.join(AGENT_BIN).display()
                    ));
                }
                if scan.control_move {
                    let kind = if cfg!(windows) { "directory junction" } else { "symlink" };
                    lines.push(format!("  forward {} -> {} ({kind}; the old control root path keeps working)", self.old_control.display(), self.new_control.display()));
                }
                if !scan.stays.is_empty() {
                    lines.push(format!("  stays in {} (it becomes the gate root, broker.gateRoot): {} entries", self.old_data.display(), scan.stays.len()));
                    for (name, why) in &scan.stays {
                        lines.push(format!("    {name}: {why}"));
                    }
                }
            }
            Err(error) => lines.push(format!("  REFUSED: {}; --apply would refuse before anything is stopped", error.message)),
        }
        lines.push("  config: every path that names a moved entry is rebased; broker.externalRoot.path becomes the new data root, broker.gateRoot the old one (where snapshots stay), broker.controlRoot the new control root".to_owned());
        lines.push(format!("  journal: {} is written before the first rename and after every step; a copy of the old config is kept beside it", self.journal_path().display()));
        lines.push("  after a failure inside the cutover every step is reversed (links first), the config bytes are restored and the old broker starts again; after a crash `rustright-install managed-roots-rollback --journal P --apply` does the same from the journal".to_owned());
        lines.join("\n             ")
    }
}

fn cross_volume(from: &Path, to: &Path, error: Option<&io::Error>) -> RkError {
    let detail = error.map(|error| format!(" ({error})")).unwrap_or_default();
    RkError::new(format!(
        "refusing to move {} to {}: they are on different volumes, and the installer only renames in place, never copies{detail}. Choose a new root on the same volume",
        from.display(),
        to.display()
    ))
}

/// UTC stamp of now, for the journal's name.
pub fn stamp_now() -> String {
    let seconds = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|elapsed| elapsed.as_secs()).unwrap_or_default();
    utc_stamp(seconds)
}

/// `rustright-install managed-roots-rollback --journal P [--apply]`: undoes a managed-roots migration from its journal (every done step in reverse, then the
/// config copy put back where it was). The broker must be stopped first. Without `apply` it only lists the steps. Returns one line per step.
pub fn rollback_from_journal(journal: &Path, apply: bool) -> RkResult<Vec<String>> {
    let text = fs::read_to_string(journal).map_err(|error| io_error(journal, error))?;
    let mut document: Value = serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("{} is not valid JSON: {error}", journal.display())))?;
    if document.get("schema").and_then(Value::as_str) != Some(JOURNAL_SCHEMA) {
        return Err(RkError::new(format!("{} is not a managed-roots migration journal", journal.display())));
    }
    let state = document.get("state").and_then(Value::as_str).unwrap_or_default().to_owned();
    if state == "rolled-back" {
        return Err(RkError::new(format!("{} is already rolled back", journal.display())));
    }
    let path_of = |step: &Value, key: &str| step.get(key).and_then(Value::as_str).map(PathBuf::from).ok_or_else(|| RkError::new(format!("a step of {} has no {key}", journal.display())));
    let mut steps: Vec<Step> = Vec::new();
    for step in document.get("steps").and_then(Value::as_array).ok_or_else(|| RkError::new(format!("{} has no steps", journal.display())))? {
        let kind = if step.get("kind").and_then(Value::as_str) == Some("link") { "link" } else { "rename" };
        steps.push(Step { kind, from: path_of(step, "from")?, to: path_of(step, "to")?, children: None, done: step.get("done").and_then(Value::as_bool).unwrap_or(false) });
    }
    let mut lines = Vec::new();
    for step in steps.iter().rev().filter(|step| step.done) {
        if step.kind == "link" {
            lines.push(format!("remove the forwarding link {}", step.from.display()));
        } else {
            lines.push(format!("rename {} back to {}", step.to.display(), step.from.display()));
        }
    }
    let backup = document.get("configBackup").and_then(Value::as_str).map(PathBuf::from);
    let original = document.get("configOriginal").and_then(Value::as_str).map(PathBuf::from);
    if let (Some(backup), Some(original)) = (&backup, &original) {
        lines.push(format!("restore the config {} from {}", original.display(), backup.display()));
    }
    if !apply {
        lines.push("dry run: nothing was changed; add --apply, with the broker stopped".to_owned());
        return Ok(lines);
    }
    let mut failures = undo_steps(&steps);
    if let (Some(backup), Some(original)) = (&backup, &original) {
        if failures.is_empty() {
            if let Err(error) = fs::copy(backup, original) {
                failures.push(format!("cannot restore the config {} from {}: {error}", original.display(), backup.display()));
            }
        }
    }
    if !failures.is_empty() {
        return Err(RkError::new(format!("the rollback did not complete: {}", failures.join("; "))));
    }
    document["state"] = Value::String("rolled-back".to_owned());
    let mut text = serde_json::to_string_pretty(&document).map_err(|error| RkError::new(error.to_string()))?;
    text.push('\n');
    write_atomic(journal, text.as_bytes(), 0o600, Platform::host())?;
    lines.push("rolled back; start the old broker from its own definition".to_owned());
    Ok(lines)
}
