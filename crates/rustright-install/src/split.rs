//! Windows split migration (rustright#54; Adrian, 2026-11-02: every app is installed on the internal drive, only build data stays on `D:`).
//!
//! A Windows host that still keeps its control state in its data root (`D:\.rightkit-managed`, or `D:\.rustright` after the managed-roots migration, which runs
//! first) and its runtime in `D:\.rustright` moves the installed part of the broker to the internal drive, inside the cutover's stop window: the control entries
//! to `%LOCALAPPDATA%\RustRight\build-control` (`...\RightKit\build-control` before the managed-roots contract) and the live runtime to
//! `%LOCALAPPDATA%\RustRight\runtime`. Build data (`build-control`, formerly `rightkit-build-control`, with `ws` and the global tools, `receipts`, `snapshots`,
//! `checked-trees`, `scratch`, `tmp`, `artifacts`, `tools`, ...) stays on `D:`; RightKit's `pins` and `build-ownership` stay in the gate root.
//!
//! The volumes differ, so nothing is renamed across them: every entry is COPIED, and each copy is verified (every file by size and SHA-256, every directory
//! by its entry counts) before the cutover goes on. The old copies are never touched until the new broker has passed the install readback; then each
//! is renamed to `<name>.migrated-<stamp>`, never deleted (the operator deletes them). A failure before that point removes only the copies this run made
//! and starts the old broker again from its untouched files, so the old launcher, task definition and config are restored byte for byte by never
//! having been changed. The moves are listed in a receipt file under the new control root.
//!
//! `agent-bin` is NOT part of the move: the broker still resolves its agent shim directory from the data root (`job_service/service.rs`), and the
//! shim plan keeps the `rustright` entry of the data root's `agent-bin` current, so that directory stays on `D:` until the broker names its own.
//! `trusted-gates` stays too: it holds the pinned gate installs (pnpm trees full of links), which are build data, and the config names the trusted entry
//! by its absolute path there. The event log's per-job logs (`logs\jobs`, gigabytes) are not copied in the stop window: the new broker writes new
//! jobs under the new control root, and the operator copies the old ones over afterwards (Adrian, 2026-11-02: "you can just copy it over manually").

use crate::fsutil::{remove_tree_with_retry, rename_with_retry};
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::fs;
use std::io::{self, Read};
use std::path::{Path, PathBuf};

/// Directories of the old control root (the data root on a host not yet migrated) that move to the new control root.
/// `build-ownership`, `pins` and `credential-provider` are not here: they are RightKit's gate data (its `enrollBrokerPins`, `enrollCredentialProvider`, build-ownership
/// records) and stay in the gate root (the managed-roots contract; Adrian, 2026-11-04).
pub const CONTROL_DIRS: &[&str] = &["agent-policy", "ownership-install", "ownership-approval", "attestation", "logs", "state", "suite-signing"];
/// Files that move, besides every `config.*` file (the config and its backups).
pub const CONTROL_FILES: &[&str] = &["approval.json"];
/// The prefix of the config files that move.
pub const CONFIG_PREFIX: &str = "config.";
/// Files of the old control root that the new install regenerates; they are retired (renamed) but not copied.
pub const SUPERSEDED_FILES: &[&str] = &["broker-launch.vbs", "rustright-broker-task.xml", "health.json", "install-readback.json"];
/// The legacy name of the directory inside the data root that holds build data (`build-control` since the managed-roots migration, see
/// `rustright_core::layout`). Its `logs` directory is the broker's event log: it belongs to the control root.
const BUILD_BASE: &str = rustright_core::layout::LEGACY_BUILD_DIR;
/// The event log's per-job logs, left in place by the copy and moved by the operator after the cutover.
const JOB_LOGS: &str = "jobs";
/// The old control root's link to the runtime it selected (a directory junction), retired with the runtime it names.
const RUNTIME_CURRENT: &str = "runtime-current";
/// The fixed live runtime directory name, and the sibling the activation creates for its swap.
const LIVE_DIR: &str = "runtime";
const PREVIOUS_DIR: &str = "runtime.previous";

/// One entry to copy: where it is, where it goes, and whether it merges into a directory this run already created.
#[derive(Debug, Clone, PartialEq, Eq)]
struct Item {
    from: PathBuf,
    to: PathBuf,
    merge: bool,
}

/// One copied entry and what was verified for it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CopiedEntry {
    pub from: PathBuf,
    pub to: PathBuf,
    pub files: u64,
    pub dirs: u64,
    pub bytes: u64,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
struct Tally {
    files: u64,
    dirs: u64,
    bytes: u64,
}

/// The split migration of one host: the old and new control roots and runtime roots.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SplitPlan {
    /// Where the control entries are today: the data root.
    pub old_control: PathBuf,
    pub new_control: PathBuf,
    pub old_runtime_root: PathBuf,
    pub new_runtime_root: PathBuf,
    /// The suffix of every retired old copy: `<name>.migrated-<stamp>`.
    pub stamp: String,
}

/// What the split migration made, so a failure can remove it again.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SplitTxn {
    created: Vec<PathBuf>,
    /// Entries removed again by [`SplitTxn::undo`] when they exist: what the activation of the copied runtime makes.
    extra: Vec<PathBuf>,
    pub copied: Vec<CopiedEntry>,
}

impl SplitTxn {
    /// Removes every copy this run made (last first), then the activation's `runtime.previous`. The old entries are never touched. Every removal is
    /// attempted; failures are reported together.
    pub fn undo(&self) -> RkResult<()> {
        let mut failures = Vec::new();
        for path in self.created.iter().chain(self.extra.iter()).rev() {
            let result = match fs::symlink_metadata(path) {
                Ok(metadata) if metadata.is_dir() => remove_tree_with_retry(path, Platform::Windows),
                Ok(_) => fs::remove_file(path).map_err(|error| RkError::new(error.to_string())),
                Err(_) => Ok(()),
            };
            if let Err(error) = result {
                failures.push(format!("{}: {}", path.display(), error.message));
            }
        }
        if failures.is_empty() {
            Ok(())
        } else {
            Err(RkError::new(format!("removing the copies failed: {}", failures.join("; "))))
        }
    }

    fn abort(&self, error: RkError) -> RkError {
        match self.undo() {
            Ok(()) => error,
            Err(undo_error) => RkError::new(format!("{}; removing the earlier copies also failed: {}", error.message, undo_error.message)),
        }
    }
}

/// What the split migration did, for the cutover receipt and the receipt file.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SplitReceipt {
    pub copied: Vec<CopiedEntry>,
    /// Every config rewrite, as `<json pointer>: <old> -> <new>`.
    pub rewrites: Vec<String>,
    /// Old copies renamed to `*.migrated-<stamp>`, as `(old name, new name)`.
    pub retired: Vec<(PathBuf, PathBuf)>,
    pub notes: Vec<String>,
    pub receipt_file: Option<PathBuf>,
}

/// UTC `YYYYMMDDTHHMMSSZ` of a Unix time in seconds.
pub fn utc_stamp(secs: u64) -> String {
    let days = (secs / 86_400) as i64;
    let rem = secs % 86_400;
    let (hour, minute, second) = (rem / 3600, (rem % 3600) / 60, rem % 60);
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    format!("{year:04}{month:02}{day:02}T{hour:02}{minute:02}{second:02}Z")
}

fn io_error(path: &Path, error: io::Error) -> RkError {
    RkError::new(format!("{}: {error}", path.display()))
}

fn digest(path: &Path) -> RkResult<(u64, String)> {
    let mut file = fs::File::open(path).map_err(|error| io_error(path, error))?;
    let mut hasher = Sha256::new();
    let mut buffer = vec![0u8; 1 << 20];
    let mut size = 0u64;
    loop {
        let read = file.read(&mut buffer).map_err(|error| io_error(path, error))?;
        if read == 0 {
            break;
        }
        hasher.update(&buffer[..read]);
        size += read as u64;
    }
    Ok((size, hex::encode(hasher.finalize())))
}

/// Entry counts and bytes of a tree, refusing a link: the split migration never follows or copies one.
fn count_tree(path: &Path) -> RkResult<Tally> {
    let metadata = fs::symlink_metadata(path).map_err(|error| io_error(path, error))?;
    if metadata.file_type().is_symlink() {
        return Err(RkError::new(format!("{} is a link; the split migration never follows or copies links", path.display())));
    }
    if !metadata.is_dir() {
        return Ok(Tally { files: 1, dirs: 0, bytes: metadata.len() });
    }
    let mut tally = Tally { files: 0, dirs: 1, bytes: 0 };
    for entry in fs::read_dir(path).map_err(|error| io_error(path, error))? {
        let entry = entry.map_err(|error| io_error(path, error))?;
        let inner = count_tree(&entry.path())?;
        tally.files += inner.files;
        tally.dirs += inner.dirs;
        tally.bytes += inner.bytes;
    }
    Ok(tally)
}

/// Copies `from` to `to`, which must not exist (a directory may exist when `merge`: it is one this run created). Every file is read back and
/// compared by size and SHA-256.
fn copy_verified(from: &Path, to: &Path, merge: bool, tally: &mut Tally) -> RkResult<()> {
    let metadata = fs::symlink_metadata(from).map_err(|error| io_error(from, error))?;
    if metadata.file_type().is_symlink() {
        return Err(RkError::new(format!("{} is a link; the split migration never follows or copies links", from.display())));
    }
    if metadata.is_dir() {
        match fs::symlink_metadata(to) {
            Ok(existing) if merge && existing.is_dir() => {}
            Ok(_) => return Err(RkError::new(format!("the new path {} already exists; nothing is overwritten", to.display()))),
            Err(error) if error.kind() == io::ErrorKind::NotFound => fs::create_dir(to).map_err(|error| io_error(to, error))?,
            Err(error) => return Err(io_error(to, error)),
        }
        tally.dirs += 1;
        for entry in fs::read_dir(from).map_err(|error| io_error(from, error))? {
            let entry = entry.map_err(|error| io_error(from, error))?;
            copy_verified(&entry.path(), &to.join(entry.file_name()), merge, tally)?;
        }
        return Ok(());
    }
    if fs::symlink_metadata(to).is_ok() {
        return Err(RkError::new(format!("the new path {} already exists; nothing is overwritten", to.display())));
    }
    fs::copy(from, to).map_err(|error| RkError::new(format!("cannot copy {} to {}: {error}", from.display(), to.display())))?;
    let (source_size, source_sha) = digest(from)?;
    let (copy_size, copy_sha) = digest(to)?;
    if source_size != copy_size || source_sha != copy_sha {
        return Err(RkError::new(format!("the copy {} differs from {} (size {copy_size} against {source_size}, sha256 {copy_sha} against {source_sha})", to.display(), from.display())));
    }
    tally.files += 1;
    tally.bytes += source_size;
    Ok(())
}

/// The first path component of `rest` (a path tail that may start with a separator) and what follows it (with its leading separator); `None` when
/// `rest` has no component.
fn first_component(rest: &str) -> Option<(&str, &str)> {
    let trimmed = rest.trim_start_matches(['/', '\\']);
    if trimmed.is_empty() {
        return None;
    }
    let end = trimmed.find(['/', '\\']).unwrap_or(trimmed.len());
    Some((&trimmed[..end], &trimmed[end..]))
}

/// The part of `text` strictly under `root`, split by [`first_component`]. The root itself gives `None`.
fn under<'a>(text: &'a str, root: &Path) -> Option<(&'a str, &'a str)> {
    first_component(crate::layout::strip_root(text, &root.to_string_lossy())?)
}

impl SplitPlan {
    pub fn new(old_control: PathBuf, new_control: PathBuf, old_runtime_root: PathBuf, new_runtime_root: PathBuf, stamp: String) -> Self {
        Self { old_control, new_control, old_runtime_root, new_runtime_root, stamp }
    }

    fn moves_name(name: &str) -> bool {
        CONTROL_DIRS.contains(&name) || CONTROL_FILES.contains(&name) || name.starts_with(CONFIG_PREFIX)
    }

    /// The entries to copy, read from the old roots. Read-only. Refuses a link among the entries, a missing config or runtime, and a destination
    /// that already exists (nothing is merged or overwritten).
    fn items(&self) -> RkResult<Vec<Item>> {
        let mut items = Vec::new();
        let mut names: Vec<String> = fs::read_dir(&self.old_control)
            .map_err(|error| io_error(&self.old_control, error))?
            .filter_map(Result::ok)
            .map(|entry| entry.file_name().to_string_lossy().into_owned())
            .filter(|name| Self::moves_name(name))
            .collect();
        names.sort();
        for name in names {
            let from = self.old_control.join(&name);
            let metadata = fs::symlink_metadata(&from).map_err(|error| io_error(&from, error))?;
            if metadata.file_type().is_symlink() {
                return Err(RkError::new(format!("control entry {} is a link; the split migration never follows or copies links", from.display())));
            }
            items.push(Item { from, to: self.new_control.join(&name), merge: false });
        }
        if !items.iter().any(|item| item.from.file_name().is_some_and(|name| name == "config.json")) {
            return Err(RkError::new(format!("{} has no config.json to migrate", self.old_control.display())));
        }
        // The broker's event log sits in the data root's build directory; with a control root declared it is `<control root>\logs`.
        // Each entry is its own item, merged into `logs` next to the control root's own; the per-job logs stay for the operator.
        let events = rustright_core::layout::build_dir(&self.old_control).join("logs");
        if fs::symlink_metadata(&events).is_ok_and(|metadata| metadata.is_dir()) {
            let mut names: Vec<String> = fs::read_dir(&events)
                .map_err(|error| io_error(&events, error))?
                .filter_map(Result::ok)
                .map(|entry| entry.file_name().to_string_lossy().into_owned())
                .filter(|name| name != JOB_LOGS)
                .collect();
            names.sort();
            for name in names {
                items.push(Item { from: events.join(&name), to: self.new_control.join("logs").join(&name), merge: true });
            }
        }
        let runtime = self.old_runtime_root.join(LIVE_DIR);
        match fs::symlink_metadata(&runtime) {
            Ok(metadata) if metadata.is_dir() => items.push(Item { from: runtime, to: self.new_runtime_root.join(LIVE_DIR), merge: false }),
            Ok(_) => return Err(RkError::new(format!("{} is not a real directory; the split migration copies only a real runtime directory", runtime.display()))),
            Err(error) => return Err(RkError::new(format!("no live runtime to copy at {}: {error}", runtime.display()))),
        }
        for item in &items {
            let exists = fs::symlink_metadata(&item.to).is_ok();
            let made_here = item.merge && items.iter().any(|other| !other.merge && other.to == item.to);
            if exists && !made_here {
                return Err(RkError::new(format!("the new path {} already exists; nothing was copied. Resolve it by hand, then rerun", item.to.display())));
            }
        }
        Ok(items)
    }

    /// Read-only checks and counts before anything is stopped: the entries exist, none is a link, no destination exists.
    pub fn preflight(&self) -> RkResult<Vec<(PathBuf, PathBuf, u64, u64)>> {
        let mut report = Vec::new();
        for item in self.items()? {
            let tally = count_tree(&item.from)?;
            report.push((item.from, item.to, tally.files, tally.bytes));
        }
        Ok(report)
    }

    /// Copies every entry, each verified, in the stop window. A failure removes what was copied and returns the error.
    pub fn apply_copies(&self) -> RkResult<SplitTxn> {
        let items = self.items()?;
        let mut txn = SplitTxn::default();
        txn.extra.push(self.new_runtime_root.join(PREVIOUS_DIR));
        for (path, what) in [(&self.new_control, "control root"), (&self.new_runtime_root, "runtime root")] {
            fs::create_dir_all(path).map_err(|error| RkError::new(format!("cannot create the new {what} {}: {error}", path.display())))?;
        }
        for item in &items {
            // A merged entry's `logs` parent exists when the control root had its own `logs`; otherwise this run makes it.
            if let Some(parent) = item.to.parent().filter(|parent| item.merge && fs::symlink_metadata(parent).is_err()) {
                if let Err(error) = fs::create_dir(parent) {
                    return Err(txn.abort(io_error(parent, error)));
                }
                txn.created.push(parent.to_path_buf());
            }
            if fs::symlink_metadata(&item.to).is_err() {
                txn.created.push(item.to.clone());
            }
            let mut tally = Tally::default();
            if let Err(error) = copy_verified(&item.from, &item.to, item.merge, &mut tally) {
                return Err(txn.abort(error));
            }
            if !item.merge {
                // A whole entry: the copy holds exactly the entries the source held.
                match count_tree(&item.to) {
                    Ok(counted) if counted == tally => {}
                    Ok(counted) => {
                        return Err(txn.abort(RkError::new(format!(
                            "the copy {} holds {} files and {} directories ({} bytes) where {} held {} and {} ({} bytes)",
                            item.to.display(),
                            counted.files,
                            counted.dirs,
                            counted.bytes,
                            item.from.display(),
                            tally.files,
                            tally.dirs,
                            tally.bytes
                        ))))
                    }
                    Err(error) => return Err(txn.abort(error)),
                }
            }
            txn.copied.push(CopiedEntry { from: item.from.clone(), to: item.to.clone(), files: tally.files, dirs: tally.dirs, bytes: tally.bytes });
        }
        Ok(txn)
    }

    /// The new path of a config path string that names a moved entry, or `None`: the data root itself, the data-side directories and every path outside the
    /// old roots stay as they are.
    fn rebase(&self, text: &str) -> Option<String> {
        let new_control = self.new_control.to_string_lossy();
        if let Some((first, rest)) = under(text, &self.old_control) {
            if Self::moves_name(first) {
                return Some(format!("{}\\{first}{rest}", new_control.trim_end_matches(['/', '\\'])));
            }
            if first == BUILD_BASE || first == rustright_core::layout::BUILD_DIR {
                if let Some((second, tail)) = first_component(rest) {
                    if second == "logs" {
                        return Some(format!("{}\\logs{tail}", new_control.trim_end_matches(['/', '\\'])));
                    }
                }
            }
        }
        if let Some((first, rest)) = under(text, &self.old_runtime_root) {
            if first == LIVE_DIR {
                return Some(format!("{}\\{LIVE_DIR}{rest}", self.new_runtime_root.to_string_lossy().trim_end_matches(['/', '\\'])));
            }
        }
        None
    }

    fn walk(&self, value: &mut Value, pointer: &str, rewrites: &mut Vec<String>) {
        match value {
            Value::String(text) => {
                if let Some(next) = self.rebase(text) {
                    rewrites.push(format!("{pointer}: {text} -> {next}"));
                    *text = next;
                }
            }
            Value::Array(items) => items.iter_mut().enumerate().for_each(|(index, item)| self.walk(item, &format!("{pointer}/{index}"), rewrites)),
            Value::Object(map) => map.iter_mut().for_each(|(key, item)| self.walk(item, &format!("{pointer}/{key}"), rewrites)),
            _ => {}
        }
    }

    /// The config with every control-side path moved to the new control root and `broker.controlRoot` set to it; data-side paths (`broker.externalRoot`,
    /// `receiptsDir`, the build directory's tools, ...) are left on `D:`. The endpoint is set from the request. Also returns each rewrite.
    pub fn rewrite_config_reporting(&self, config: &Value, endpoint: &str) -> (Value, Vec<String>) {
        let mut out = config.clone();
        let mut rewrites = Vec::new();
        self.walk(&mut out, "", &mut rewrites);
        let control = self.new_control.to_string_lossy().into_owned();
        let previous = config.pointer("/broker/controlRoot").and_then(Value::as_str).unwrap_or("(none)").to_owned();
        if let Some(broker) = out.get_mut("broker").and_then(Value::as_object_mut) {
            broker.insert("controlRoot".to_owned(), Value::String(control.clone()));
            rewrites.push(format!("/broker/controlRoot: {previous} -> {control}"));
        }
        if config.get("windowsPipe").and_then(Value::as_str) != Some(endpoint) {
            rewrites.push(format!("/windowsPipe: {} -> {endpoint}", config.get("windowsPipe").and_then(Value::as_str).unwrap_or("(none)")));
        }
        out["windowsPipe"] = Value::String(endpoint.to_owned());
        (out, rewrites)
    }

    /// Renames each old copy to `<name>.migrated-<stamp>`. Runs only after the new broker passed the install readback. Nothing is deleted, and a
    /// rename that fails is a note: the new layout already runs.
    pub fn retire(&self, copied: &[CopiedEntry]) -> (Vec<(PathBuf, PathBuf)>, Vec<String>) {
        let mut paths: Vec<PathBuf> = copied.iter().map(|entry| entry.from.clone()).collect();
        for name in SUPERSEDED_FILES.iter().chain(std::iter::once(&RUNTIME_CURRENT)) {
            paths.push(self.old_control.join(name));
        }
        let mut retired = Vec::new();
        let mut notes = Vec::new();
        for path in paths {
            if fs::symlink_metadata(&path).is_err() {
                continue;
            }
            let name = path.file_name().map(|name| name.to_string_lossy().into_owned()).unwrap_or_default();
            let target = path.with_file_name(format!("{name}.migrated-{}", self.stamp));
            if fs::symlink_metadata(&target).is_ok() {
                notes.push(format!("{} was not retired: {} already exists", path.display(), target.display()));
                continue;
            }
            match rename_with_retry(&path, &target) {
                Ok(()) => retired.push((path, target)),
                Err(error) => notes.push(format!("{} was not retired: {error}", path.display())),
            }
        }
        (retired, notes)
    }

    /// Writes the receipt file under the new control root: every copied entry with its verified counts, every config rewrite and every retired copy.
    pub fn write_receipt(&self, receipt: &SplitReceipt) -> RkResult<PathBuf> {
        let entries: Vec<Value> = receipt
            .copied
            .iter()
            .map(|entry| json!({ "from": entry.from.to_string_lossy(), "to": entry.to.to_string_lossy(), "files": entry.files, "directories": entry.dirs, "bytes": entry.bytes, "verified": "size and sha256 of every file; entry counts" }))
            .collect();
        let retired: Vec<Value> = receipt.retired.iter().map(|(from, to)| json!({ "from": from.to_string_lossy(), "to": to.to_string_lossy() })).collect();
        let document = json!({
            "schema": "rustright.split-migration.v1",
            "stamp": self.stamp,
            "oldControlRoot": self.old_control.to_string_lossy(),
            "newControlRoot": self.new_control.to_string_lossy(),
            "oldRuntimeRoot": self.old_runtime_root.to_string_lossy(),
            "newRuntimeRoot": self.new_runtime_root.to_string_lossy(),
            "copied": entries,
            "configRewrites": receipt.rewrites,
            "retired": retired,
            "notes": receipt.notes,
        });
        let mut text = serde_json::to_string_pretty(&document).map_err(|error| RkError::new(error.to_string()))?;
        text.push('\n');
        let path = self.new_control.join(format!("split-migration-{}.json", self.stamp));
        crate::fsutil::write_atomic(&path, text.as_bytes(), 0o600, Platform::Windows)?;
        Ok(path)
    }

    /// One line per effect, for the PLAN output.
    pub fn describe(&self) -> String {
        let mut lines = vec![format!(
            "split migration (rustright#54): copy, never move, the installed part of the broker from the data volume to the internal drive; build data stays on {}",
            self.old_control.display()
        )];
        match self.preflight() {
            Ok(report) => {
                for (from, to, files, bytes) in report {
                    lines.push(format!("  copy {} -> {} ({files} files, {bytes} bytes; verified by size and sha256 per file and entry counts per directory)", from.display(), to.display()));
                }
            }
            Err(error) => lines.push(format!("  REFUSED: {}; --apply would refuse before anything is stopped", error.message)),
        }
        lines.push(format!(
            "  copy by hand after the cutover: {} (the per-job logs; new jobs log under the new control root)",
            rustright_core::layout::build_dir(&self.old_control).join("logs").join(JOB_LOGS).display()
        ));
        lines.push(format!("  stays on {}: agent-bin (the broker still resolves its shim directory from the data root), trusted-gates (the pinned gate installs, named by absolute path in the config), build-control (ws, global tools, receipts), receipts, snapshots, pins, build-ownership, checked-trees, tools, scratch, tmp, artifacts and every other build-data entry", self.old_control.display()));
        lines.push(
            "  config: broker.controlRoot, stateFile, activationFencePath and every other control-side path move to the new control root; broker.externalRoot and receiptsDir stay on the data volume"
                .to_owned(),
        );
        lines.push(format!(
            "  scheduled task and launcher: {} and the task XML are written under {} naming the new runtime and config, and the task is registered again from that XML",
            crate::task::LAUNCHER_FILE,
            self.new_control.display()
        ));
        lines.push(format!(
            "  after the new broker passes the install readback each old copy is renamed <name>.migrated-{} (nothing is deleted); any failure before that removes the copies this run made and starts the old broker from its untouched files",
            self.stamp
        ));
        lines.push(format!("  receipt: {}", self.new_control.join(format!("split-migration-{}.json", self.stamp)).display()));
        lines.join("\n             ")
    }
}
