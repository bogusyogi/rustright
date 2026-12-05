//! Layout migration, run ONLY when `--migrate-roots` is given (never by detection): the data root, control root,
//! service identity and agent shims move from the "rightkit" names to the RustRight names, in place, inside the
//! cutover's stop window (issue #91; Adrian, 2026-10-17: RustRight is the proper name).
//!
//! Nothing is copied. A root moves with one rename on its own volume, which is atomic, so receipts,
//! caches, state and the control files (config, approval, `runtime`, `agent-bin`, `agent-policy`, `scratch/`,
//! `tmp/`, `artifacts/`) arrive intact and no cache is cold. A rename across volumes is refused with a clear
//! error. The caller has already drained the broker and stopped the old service, so nothing is running inside
//! either root.
//!
//! One case is a merge, not a rename. On Windows the renamed root `D:\.rustright` is also the runtime root, and
//! the stage step has already put `runtime.next` (and, after an earlier cutover, `runtime`; a
//! `runtime.previous` only if a cutover crashed, since a commit removes it) there. A directory cannot be renamed onto a non-empty one, so each top-level entry of the old root is renamed
//! into the new root beside the runtime entries (same volume, atomic each), and the emptied old root is removed.
//! A name present in both roots refuses the migration before the stop.
//!
//! This module owns the file-system half: detect what has to move, rename, leave a forwarding alias at every
//! old root, rewrite the config paths, and undo all of it. `cutover::run_migrating_cutover` owns the order of
//! those steps against the service.
//!
//! The forwarding aliases: right after the renames, still inside the stop window, each old root path becomes a
//! directory junction (Windows) or a symlink (macOS) to the new root. Everything that still names an old path
//! keeps working: an agent's `PATH` entry to the old `agent-bin`, a RightKit hook that names `agent-policy`, a config
//! that names the old data root, the old `runtime-current` link. An alias is never made over a real directory
//! (the migration is refused and rolled back), and a rollback removes the aliases before it renames the roots
//! back. On Windows a junction made by a non-elevated process is one that RedirectionGuard refuses to traverse from
//! an elevated session (rustright#9), so the migration is refused unless the cutover itself runs elevated.

use crate::cutover::CutoverRequest;
use crate::fsutil::{create_dir_alias, remove_link, rename_with_retry};
use crate::managed_move::{ManagedPlan, ManagedTxn};
use crate::runner::CommandRunner;
use crate::runtime::{FAILED_DIR, LIVE_DIR, NEXT_DIR, PREVIOUS_DIR};
use crate::selection::ROLLBACK_FILE;
use crate::service::Service;
use crate::split::{SplitPlan, SplitReceipt, SplitTxn};
use rustright_config::identity;
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::ffi::OsString;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

/// The previous scheduled-task definition file, removed once the new one is live.
const OLD_TASK_XML_FILE: &str = "rightkit-broker-task.xml";
/// The names a runtime root holds. A new root that holds only these (it is the runtime root) takes the old root's
/// entries by merge.
const RUNTIME_ROOT_ENTRIES: [&str; 4] = [LIVE_DIR, NEXT_DIR, PREVIOUS_DIR, FAILED_DIR];
/// The most entry names a plan lists for one root.
const MAX_LISTED_ENTRIES: usize = 80;

/// The pre-rename names of one host: where its roots, service definition and endpoint were.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LegacyNames {
    pub data_root: PathBuf,
    pub control_root: PathBuf,
    /// macOS launchd label.
    pub label: Option<String>,
    /// macOS LaunchAgent plist of the old label.
    pub plist: Option<PathBuf>,
    /// Windows scheduled-task name.
    pub task_name: Option<String>,
    /// The socket (macOS) or pipe (Windows) the old broker listens on. The caller replaces it with the
    /// live config's own value when it reads that config.
    pub endpoint: String,
    /// The runtime root the old broker runs from (Windows: `D:\.rustright`; elsewhere the old control root). Only the split migration reads it.
    pub runtime_root: PathBuf,
}

/// The pre-rename defaults for a host. `plist` is the new plist path: the old one is its sibling.
pub fn default_legacy_names(platform: Platform, home: &str, new_plist: Option<&Path>) -> LegacyNames {
    let windows = platform.is_windows();
    let label = (!windows).then(|| identity::legacy::LAUNCHD_LABEL.to_owned());
    let control_root = PathBuf::from(identity::legacy::control_root(platform, home));
    let endpoint = if windows { identity::legacy::WINDOWS_PIPE.to_owned() } else { control_root.join("broker.sock").to_string_lossy().into_owned() };
    let plist = match (&label, new_plist) {
        (Some(label), Some(new_plist)) => Some(new_plist.parent().unwrap_or_else(|| Path::new("")).join(format!("{label}.plist"))),
        _ => None,
    };
    let runtime_root = if windows { PathBuf::from(identity::legacy::WINDOWS_RUNTIME_ROOT) } else { control_root.clone() };
    LegacyNames {
        data_root: PathBuf::from(identity::legacy::data_root(platform)),
        control_root,
        label,
        plist,
        task_name: windows.then(|| identity::legacy::WINDOWS_TASK_NAME.to_owned()),
        endpoint,
        runtime_root,
    }
}

/// Applies the optional `--legacy-*` flags over the defaults.
pub fn apply_legacy_overrides(names: &mut LegacyNames, values: &BTreeMap<String, String>) {
    if let Some(value) = values.get("legacy-external-root") {
        names.data_root = PathBuf::from(value);
    }
    if let Some(value) = values.get("legacy-control-root") {
        names.control_root = PathBuf::from(value);
        if !names.endpoint.starts_with(r"\\") {
            names.endpoint = names.control_root.join("broker.sock").to_string_lossy().into_owned();
        }
    }
    if let Some(value) = values.get("legacy-runtime-root") {
        names.runtime_root = PathBuf::from(value);
    }
    if let Some(value) = values.get("legacy-label") {
        names.label = Some(value.clone());
    }
    if let Some(value) = values.get("legacy-plist") {
        names.plist = Some(PathBuf::from(value));
    }
    if let Some(value) = values.get("legacy-task-name") {
        names.task_name = Some(value.clone());
    }
}

/// One root that moves.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RootMove {
    pub from: PathBuf,
    pub to: PathBuf,
}

/// What a cutover has to migrate. `None` from [`detect`] means the host is already on the new layout.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MigrationPlan {
    pub legacy: LegacyNames,
    pub data: Option<RootMove>,
    /// `None` when the control root is the data root (Windows), which `data` already moves.
    pub control: Option<RootMove>,
    /// The old data and control roots are one directory (Windows).
    pub one_root: bool,
    /// The runtime root of the request. A new root that is this directory takes the old root by merge.
    pub runtime_root: PathBuf,
    /// The Windows split migration (rustright#54): the installed part of the broker is copied to the internal drive and the build data stays. No root
    /// is renamed (`data` and `control` are `None`), and no forwarding alias is made.
    pub split: Option<SplitPlan>,
    /// The managed-roots migration (`--migrate-managed-roots`): the entries the broker and the installer own are renamed from the old data root to the
    /// new one, RightKit's stay, and `agent-bin` is left forwarded. The service keeps its name, so no definition is renamed or removed.
    pub managed: Option<ManagedPlan>,
}

fn same_path(a: &Path, b: &Path) -> bool {
    a.components().collect::<PathBuf>() == b.components().collect::<PathBuf>()
}

/// A link (symlink or, on Windows, a junction) at `path`, which is not followed.
fn is_link(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|metadata| metadata.file_type().is_symlink())
}

/// A real directory at `path`: not a link to one.
fn is_real_dir(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|metadata| metadata.is_dir())
}

fn is_empty_dir(path: &Path) -> bool {
    is_real_dir(path) && fs::read_dir(path).map(|mut entries| entries.next().is_none()).unwrap_or(false)
}

/// Whether `link` resolves to the same directory as `target`.
fn resolves_to(link: &Path, target: &Path) -> bool {
    matches!((fs::canonicalize(link), fs::canonicalize(target)), (Ok(a), Ok(b)) if a == b)
}

/// How a root's new path takes it.
enum Landing {
    /// The new path is free (or an empty directory): one rename.
    Rename,
    /// The new path is the runtime root and holds only runtime entries: the old root's entries move in beside them.
    Merge,
}

/// Whether every entry of the new root is a runtime entry that the old root has no entry of the same name for.
fn merges_cleanly(from: &Path, to: &Path) -> bool {
    let Ok(existing) = fs::read_dir(to) else { return false };
    existing.filter_map(Result::ok).all(|entry| {
        let name = entry.file_name();
        name.to_str().is_some_and(|text| RUNTIME_ROOT_ENTRIES.contains(&text)) && fs::symlink_metadata(from.join(name)).is_err()
    })
}

/// Decides how `from` reaches `to`, or refuses: both hold data. Read-only.
fn landing(from: &Path, to: &Path, what: &str, runtime_root: &Path) -> RkResult<Landing> {
    match fs::symlink_metadata(to) {
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Landing::Rename),
        Err(error) => return Err(RkError::new(format!("cannot inspect the new {what} {}: {error}", to.display()))),
        Ok(_) => {}
    }
    if is_empty_dir(to) {
        return Ok(Landing::Rename);
    }
    if is_real_dir(to) && same_path(to, runtime_root) && merges_cleanly(from, to) {
        return Ok(Landing::Merge);
    }
    Err(RkError::new(format!("the old {what} {} and the new one {} both exist; nothing was moved. Resolve it by hand (keep the one holding the receipts), then rerun", from.display(), to.display())))
}

fn root_move(from: &Path, to: &Path, what: &str, runtime_root: &Path) -> RkResult<Option<RootMove>> {
    if same_path(from, to) {
        return Ok(None);
    }
    let metadata = match fs::symlink_metadata(from) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(RkError::new(format!("cannot inspect the old {what} {}: {error}", from.display()))),
    };
    if metadata.file_type().is_symlink() {
        // The forwarding alias of an earlier migration: this root already moved.
        if resolves_to(from, to) {
            return Ok(None);
        }
        return Err(RkError::new(format!("the old {what} {} is a link to somewhere else than {}; refusing to move it", from.display(), to.display())));
    }
    if !metadata.is_dir() {
        return Ok(None);
    }
    landing(from, to, what, runtime_root)?;
    Ok(Some(RootMove { from: from.to_path_buf(), to: to.to_path_buf() }))
}

/// Whether the host still runs the broker under a pre-rename service name that this cutover replaces: macOS, the
/// old LaunchAgent plist exists under a different label; Windows, the old task's definition file is in the old control
/// root and the task name differs. Read-only. A host already renamed (the old definition removed) reports false.
fn legacy_service_present(legacy: &LegacyNames, request: &CutoverRequest) -> bool {
    let mac = match (&legacy.label, &request.label) {
        (Some(old), Some(new)) if old != new => legacy.plist.as_ref().is_some_and(|plist| plist.is_file()),
        _ => false,
    };
    let windows = match (&legacy.task_name, &request.task_name) {
        (Some(old), Some(new)) if !old.eq_ignore_ascii_case(new) => legacy.control_root.join(OLD_TASK_XML_FILE).is_file(),
        _ => false,
    };
    mac || windows
}

/// Decides whether this cutover also migrates the pre-rename layout: the old root exists, is not already
/// an alias of the new one, and the new one is free (or the runtime root, see the module doc). Read-only.
pub fn detect(request: &CutoverRequest) -> RkResult<Option<MigrationPlan>> {
    if request.split_control {
        return detect_split(request);
    }
    if request.managed_move {
        return detect_managed(request);
    }
    let Some(legacy) = request.legacy.clone() else { return Ok(None) };
    let one_root = same_path(&legacy.data_root, &legacy.control_root);
    if one_root != same_path(&request.data_root, &request.control_root) {
        return Err(RkError::new("cannot migrate: the old data and control roots are one directory but the new ones are not (or the reverse); pass --legacy-external-root and --legacy-control-root"));
    }
    let runtime_root = request.runtime_root.clone();
    let data = root_move(&legacy.data_root, &request.data_root, "data root", &runtime_root)?;
    let control = if one_root { None } else { root_move(&legacy.control_root, &request.control_root, "control root", &runtime_root)? };
    if data.is_none() && control.is_none() {
        // No root moves (the default: roots migrate only with `--migrate-roots`). The service still changes name: the old
        // label or task is stopped, removed once the new one is live, and the runtime moves into the runtime root.
        return Ok(legacy_service_present(&legacy, request).then_some(MigrationPlan { legacy, data: None, control: None, one_root, runtime_root, split: None, managed: None }));
    }
    let control_move = if one_root { data.as_ref() } else { control.as_ref() };
    if let Some(moving) = control_move {
        // The journal lives in the runtime root now; an older one may still sit in the old control root.
        if moving.from.join(ROLLBACK_FILE).exists() || request.runtime_root.join(ROLLBACK_FILE).exists() {
            return Err(RkError::new(format!("a rollback journal from an earlier run is present in {}; finish or discard that run before migrating", moving.from.display())));
        }
    }
    Ok(Some(MigrationPlan { legacy, data, control, one_root, runtime_root, split: None, managed: None }))
}

/// Decides whether this cutover also runs the managed-roots migration (`--migrate-managed-roots`): the old data root still holds entries the broker or the
/// installer own, or a control root that is its own directory still sits under its old name. A host already migrated (nothing left to move, the new build
/// directory present) reports `None`, so a second run changes nothing; a host with neither layout is refused. Read-only.
fn detect_managed(request: &CutoverRequest) -> RkResult<Option<MigrationPlan>> {
    let Some(legacy) = request.legacy.clone() else { return Ok(None) };
    let one_root = same_path(&legacy.data_root, &legacy.control_root);
    if one_root != same_path(&request.data_root, &request.control_root) {
        return Err(RkError::new("cannot migrate: the old data and control roots are one directory but the new ones are not (or the reverse); pass --legacy-external-root and --legacy-control-root"));
    }
    let managed = ManagedPlan::new(legacy.data_root.clone(), request.data_root.clone(), legacy.control_root.clone(), request.control_root.clone(), crate::managed_move::stamp_now());
    if managed.pending()?.is_none() {
        return Ok(None);
    }
    if request.runtime_root.join(ROLLBACK_FILE).exists() {
        return Err(RkError::new(format!("a rollback journal from an earlier run is present in {}; finish or discard that run before migrating", request.runtime_root.display())));
    }
    let runtime_root = request.runtime_root.clone();
    Ok(Some(MigrationPlan { legacy, data: None, control: None, one_root, runtime_root, split: None, managed: Some(managed) }))
}

/// Decides whether this cutover also runs the Windows split migration (`--split-control-root`): the old control state still sits in the data root and the new
/// control root holds none yet. A host already migrated (the old config retired, the new one present) reports `None`, so a second run changes nothing; a host with
/// both configs, or neither, is refused. Read-only.
fn detect_split(request: &CutoverRequest) -> RkResult<Option<MigrationPlan>> {
    let Some(legacy) = request.legacy.clone() else { return Ok(None) };
    if !request.platform.is_windows() {
        return Err(RkError::new("--split-control-root is a Windows migration"));
    }
    if same_path(&request.control_root, &legacy.control_root) {
        return Err(RkError::new("--split-control-root needs --control-root to name the new internal-drive root, not the data root"));
    }
    let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|elapsed| elapsed.as_secs()).unwrap_or_default();
    let split = SplitPlan::new(legacy.control_root.clone(), request.control_root.clone(), legacy.runtime_root.clone(), request.runtime_root.clone(), crate::split::utc_stamp(now));
    match (split.old_control.join("config.json").is_file(), split.new_control.join("config.json").is_file()) {
        (false, true) => return Ok(None),
        (true, true) => {
            return Err(RkError::new(format!(
                "both {} and {} hold a config.json; nothing was moved. Keep the one the broker runs with, retire the other by hand, then rerun",
                split.old_control.display(),
                split.new_control.display()
            )))
        }
        (false, false) => return Err(RkError::new(format!("neither {} nor {} holds a config.json; there is nothing to migrate", split.old_control.display(), split.new_control.display()))),
        (true, false) => {}
    }
    if split.old_runtime_root.join(ROLLBACK_FILE).exists() || request.runtime_root.join(ROLLBACK_FILE).exists() {
        return Err(RkError::new("a rollback journal from an earlier run is present; finish or discard that run before migrating"));
    }
    let runtime_root = request.runtime_root.clone();
    Ok(Some(MigrationPlan { legacy, data: None, control: None, one_root: true, runtime_root, split: Some(split), managed: None }))
}

pub(crate) fn rebase(path: &Path, from_root: &Path, to_root: &Path) -> PathBuf {
    match path.strip_prefix(from_root) {
        Ok(relative) => to_root.join(relative),
        Err(_) => path.to_path_buf(),
    }
}

/// The top-level entry names of a directory, sorted, for a plan line.
fn entry_names(dir: &Path) -> Vec<String> {
    let mut names: Vec<String> = fs::read_dir(dir).map(|entries| entries.filter_map(Result::ok).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect()).unwrap_or_default();
    names.sort();
    names
}

/// Whether this Windows process runs elevated (High or System mandatory level), read from `whoami /groups`. A
/// directory junction made by a non-elevated process is untrusted by RedirectionGuard, which refuses to traverse it
/// from an elevated session (rustright#9); one made by an elevated process is trusted.
pub fn windows_elevated(runner: &dyn CommandRunner) -> RkResult<bool> {
    let output = runner.run("whoami", &["/groups"])?;
    if output.status != 0 {
        return Err(RkError::new(format!("cannot tell whether this process is elevated: whoami /groups exited {}: {}", output.status, output.stderr.trim())));
    }
    Ok(output.stdout.contains("S-1-16-12288") || output.stdout.contains("S-1-16-16384"))
}

impl MigrationPlan {
    fn moves(&self) -> Vec<&RootMove> {
        [self.data.as_ref(), self.control.as_ref()].into_iter().flatten().collect()
    }

    /// Whether any root moves or any forwarding link is made (a service-only rename moves none, and leaves no alias).
    pub fn has_moves(&self) -> bool {
        self.data.is_some() || self.control.is_some() || self.managed.is_some()
    }

    /// Whether the migrated service keeps its name (the split and the managed-roots migrations): there is no old definition to remove once the new one is
    /// live, and a failed migration registers the old definition again instead of deleting the new one.
    pub fn keeps_service_name(&self) -> bool {
        self.split.is_some() || self.managed.is_some()
    }

    /// Where a path under the old roots is after the migration: the managed-roots migration renames entries (and the build directory), every other
    /// migration moves a whole root. `from_root` and `to_root` are the old and new control roots.
    pub fn moved_path(&self, path: &Path, from_root: &Path, to_root: &Path) -> PathBuf {
        match &self.managed {
            Some(managed) => managed.moved_path(path),
            None => rebase(path, from_root, to_root),
        }
    }

    /// The request as the host stands before the move: the old roots, config, endpoint, service
    /// definition and agent directory. The gates, staging and the drain run against this view. Reads the
    /// old plist, which the cutover checks before it stops anything.
    pub fn legacy_request(&self, request: &CutoverRequest) -> RkResult<CutoverRequest> {
        let legacy = &self.legacy;
        let mut view = request.clone();
        view.data_root = legacy.data_root.clone();
        view.control_root = legacy.control_root.clone();
        view.config_path = rebase(&request.config_path, &request.control_root, &legacy.control_root);
        view.agent_bin = rebase(&request.agent_bin, &request.control_root, &legacy.control_root);
        view.endpoint = legacy.endpoint.clone();
        view.label = legacy.label.clone();
        view.plist = legacy.plist.clone();
        view.task_name = legacy.task_name.clone();
        view.prior_snapshot = None;
        if self.split.is_some() {
            // The old broker runs from the old runtime root; the candidate is staged into the new one (the caller overrides this for staging).
            view.runtime_root = legacy.runtime_root.clone();
        }
        view.plist_contents = match &legacy.plist {
            Some(plist) => Some(fs::read_to_string(plist).map_err(|error| RkError::new(format!("cannot read the old plist {}: {error}", plist.display())))?),
            None => None,
        };
        Ok(view)
    }

    /// The old config file, which the cutover reads and validates before the move.
    pub fn legacy_config_path(&self, request: &CutoverRequest) -> PathBuf {
        rebase(&request.config_path, &request.control_root, &self.legacy.control_root)
    }

    /// Refuses, before anything is stopped, a migration whose aliases would be untrusted: on Windows the process must
    /// run elevated (see [`windows_elevated`]). Nothing else needs a privilege, and a plan with no root move makes no alias.
    pub fn require_alias_trust(&self, platform: Platform, runner: &dyn CommandRunner) -> RkResult<()> {
        if !self.has_moves() || !platform.is_windows() {
            return Ok(());
        }
        if windows_elevated(runner)? {
            return Ok(());
        }
        Err(RkError::new(
            "--migrate-roots and --migrate-managed-roots must run elevated on Windows: a directory junction left at an old root by a non-elevated process is untrusted, and RedirectionGuard refuses to traverse it from an elevated session (rustright#9). Nothing was touched; rerun from an elevated shell",
        ))
    }

    /// One line per effect, for the PLAN output: every pre-flight, rename or merge, alias, config rewrite and service
    /// rename, and what is deliberately left under a rightkit name.
    pub fn describe(&self, request: &CutoverRequest) -> String {
        if let Some(split) = &self.split {
            return split.describe();
        }
        if let Some(managed) = &self.managed {
            let mut lines = vec![managed.describe()];
            if request.platform.is_windows() {
                lines.push("pre-flight: this process runs elevated, so the junctions it makes are trusted by RedirectionGuard (rustright#9); checked again before the stop".to_owned());
            }
            lines.push(format!(
                "service: {} keeps its name and endpoint; its definition is written again under {}",
                self.legacy.label.as_deref().or(self.legacy.task_name.as_deref()).unwrap_or("the service"),
                request.control_root.display()
            ));
            lines.push(format!("rewrite the config under {} to the new roots", request.config_path.display()));
            return lines.join("\n             ");
        }
        let mut lines = Vec::new();
        let windows = request.platform.is_windows();
        if self.has_moves() && windows {
            lines.push("pre-flight: this process runs elevated, so the junctions it makes are trusted by RedirectionGuard (rustright#9); checked again before the stop".to_owned());
        }
        for mv in self.moves() {
            lines.push(format!("rename {} to {} (same volume, atomic; nothing is copied)", mv.from.display(), mv.to.display()));
            if same_path(&mv.to, &self.runtime_root) {
                lines.push(format!(
                    "  {} is also the runtime root. When it already holds only {}, the rename is a merge: each top-level entry of {} is renamed into it, beside the runtime entries, and the emptied {} is removed. A name in both refuses the cutover before the stop",
                    mv.to.display(),
                    RUNTIME_ROOT_ENTRIES.join(", "),
                    mv.from.display(),
                    mv.from.display()
                ));
            }
            let names = entry_names(&mv.from);
            let shown: Vec<&str> = names.iter().take(MAX_LISTED_ENTRIES).map(String::as_str).collect();
            let more = names.len().saturating_sub(MAX_LISTED_ENTRIES);
            let tail = if more > 0 { format!(", and {more} more") } else { String::new() };
            lines.push(format!("  carried inside {} ({} entries): {}{tail}", mv.from.display(), names.len(), shown.join(", ")));
        }
        let kind = if windows { "directory junction" } else { "symlink" };
        for mv in self.moves() {
            lines.push(format!(
                "alias {} -> {} ({kind}; made right after the renames, inside the stop window; removed again on rollback; refused if {} still exists as a real directory)",
                mv.from.display(),
                mv.to.display(),
                mv.from.display()
            ));
        }
        if self.has_moves() {
            let old_agent_bin = rebase(&request.agent_bin, &request.control_root, &self.legacy.control_root);
            lines.push(format!("old PATH entry {} reaches the same entries as {} through the alias", old_agent_bin.display(), request.agent_bin.display()));
        } else {
            lines.push(format!("no root moves: the roots stay at {} and {}", self.legacy.data_root.display(), self.legacy.control_root.display()));
        }
        lines.push(format!("rewrite the config under {} to the new roots and endpoint", request.config_path.display()));
        if self.legacy.endpoint != request.endpoint {
            lines.push(format!("endpoint: {} becomes {}", self.legacy.endpoint, request.endpoint));
        }
        if let (Some(old), Some(new)) = (&self.legacy.label, &request.label) {
            lines.push(format!("service: write {new}, boot out and remove {old}"));
        }
        if let (Some(old), Some(new)) = (&self.legacy.plist, &request.plist) {
            lines.push(format!("plist: {} is written; {} is removed once the new service is live", new.display(), old.display()));
        }
        if let (Some(old), Some(new)) = (&self.legacy.task_name, &request.task_name) {
            lines.push(format!("service: register {new}, delete {old}"));
        }
        if self.has_moves() {
            lines.push(
                "left under a rightkit name on purpose: the bundle id dev.rightkit.rustright-broker (the macOS privacy grant is keyed to it), the rightkit-build-control/ directory inside the roots, the legacy RIGHTKIT_* environment variable spellings (still read), and the retired rightkit shim, which the cutover removes"
                    .to_owned(),
            );
        }
        lines.join("\n             ")
    }

    /// Renames each old root to its new path, then leaves a forwarding alias at each old path. On any failure
    /// every step already made is undone (aliases first).
    pub fn apply_renames(&self) -> RkResult<MigrationTxn> {
        self.apply_renames_with(&|| {})
    }

    /// [`Self::apply_renames`] with a hook between the renames and the aliases (a test recreates an old path there).
    fn apply_renames_with(&self, between: &dyn Fn()) -> RkResult<MigrationTxn> {
        if let Some(split) = &self.split {
            // The split migration copies instead of renaming (the volumes differ), each copy verified; a failure removed the copies already.
            return Ok(MigrationTxn { split: Some(split.apply_copies()?), ..MigrationTxn::default() });
        }
        if let Some(managed) = &self.managed {
            // The managed-roots migration renames each owned entry in place and journals every step; a failure inside already undid what it made.
            return Ok(MigrationTxn { managed: Some(managed.apply()?), ..MigrationTxn::default() });
        }
        let mut txn = MigrationTxn::default();
        for mv in self.moves() {
            match move_root(mv, &self.runtime_root) {
                Ok(applied) => txn.applied.push(applied),
                Err(error) => return Err(txn.abort(error)),
            }
        }
        between();
        for applied in txn.applied.clone() {
            let emptied_by_merge = matches!(applied, Applied::Merged { .. });
            match create_alias(applied.root(), emptied_by_merge) {
                Ok(()) => txn.aliases.push(applied.root().clone()),
                Err(error) => return Err(txn.abort(error)),
            }
        }
        Ok(txn)
    }

    /// The config with every old root, the old socket and the old pipe replaced. Paths are replaced by
    /// prefix, at a path-segment boundary; the endpoint is set from the request.
    pub fn rewrite_config(&self, config: &Value, request: &CutoverRequest) -> Value {
        if let Some(split) = &self.split {
            return split.rewrite_config_reporting(config, &request.endpoint).0;
        }
        if let Some(managed) = &self.managed {
            return managed.rewrite_config_reporting(config, &request.endpoint, request.platform.is_windows()).0;
        }
        let mut pairs: Vec<(String, String)> = vec![
            (self.legacy.control_root.to_string_lossy().into_owned(), request.control_root.to_string_lossy().into_owned()),
            (self.legacy.data_root.to_string_lossy().into_owned(), request.data_root.to_string_lossy().into_owned()),
        ];
        pairs.sort_by_key(|(from, _)| std::cmp::Reverse(from.len()));
        pairs.dedup();
        let mut out = config.clone();
        walk(&mut out, &pairs);
        if request.platform.is_windows() {
            out["windowsPipe"] = json!(request.endpoint);
        } else {
            out["unixSocket"] = json!(request.endpoint);
        }
        out
    }

    /// Runs after the new service is live and verified: retires the old service definition and checks that every
    /// forwarding alias still resolves. None of it is fatal, because the new layout is already running; a failure is a
    /// note.
    pub fn commit(&self, request: &CutoverRequest, legacy_service: &dyn Service, txn: &MigrationTxn) -> MigrationReceipt {
        if let Some(split) = &self.split {
            return self.commit_split(split, request, txn);
        }
        if let Some(managed) = &self.managed {
            return self.commit_managed(managed, txn);
        }
        let mut notes = Vec::new();
        let legacy_definition_removed = match legacy_service.remove_definition() {
            Ok(()) => true,
            Err(error) => {
                let name = self.legacy.label.as_deref().or(self.legacy.task_name.as_deref()).unwrap_or("the previous service");
                notes.push(format!("the previous service definition {name} was not removed ({}); remove it by hand", error.message));
                false
            }
        };
        for alias in &txn.aliases {
            if !resolves_to(&alias.from, &alias.to) {
                notes.push(format!("the forwarding alias {} no longer resolves to {}; recreate it by hand", alias.from.display(), alias.to.display()));
            }
        }
        let _ = fs::remove_file(request.control_root.join(OLD_TASK_XML_FILE));
        MigrationReceipt {
            moved: self.moves().into_iter().map(|mv| (mv.from.clone(), mv.to.clone())).collect(),
            aliases: txn.aliases.iter().map(|alias| (alias.from.clone(), alias.to.clone())).collect(),
            legacy_definition_removed,
            notes,
            split: None,
        }
    }
}

impl MigrationPlan {
    /// The commit of the managed-roots migration: the new broker passed the install readback, so the journal is marked `committed` and every forwarding
    /// link is checked. The service keeps its name, so no old definition is removed. Nothing here is fatal, because the new layout already runs; a failure
    /// is a note.
    fn commit_managed(&self, managed: &ManagedPlan, txn: &MigrationTxn) -> MigrationReceipt {
        let Some(applied) = txn.managed.as_ref() else {
            return MigrationReceipt { moved: Vec::new(), aliases: Vec::new(), legacy_definition_removed: false, notes: vec!["no managed-roots migration was applied".to_owned()], split: None };
        };
        let mut notes = managed.commit(applied);
        if let Some(journal) = applied.journal() {
            notes.push(format!("the managed-roots migration journal is {}", journal.display()));
        }
        MigrationReceipt { moved: applied.renames(), aliases: applied.links(), legacy_definition_removed: false, notes, split: None }
    }

    /// The commit of the split migration: the new broker passed the install readback, so each old copy is renamed `*.migrated-<stamp>` (never deleted)
    /// and the receipt file is written. The old service is NOT removed: it is the same scheduled task, now registered from the new definition. Nothing here is
    /// fatal, because the new layout already runs; a failure is a note.
    fn commit_split(&self, split: &SplitPlan, request: &CutoverRequest, txn: &MigrationTxn) -> MigrationReceipt {
        let copied = txn.split.as_ref().map(|txn| txn.copied.clone()).unwrap_or_default();
        // Read before the old config is retired: the rewrites the activation applied to it, for the receipt.
        let rewrites = fs::read(split.old_control.join("config.json"))
            .ok()
            .and_then(|bytes| serde_json::from_slice::<Value>(String::from_utf8_lossy(&bytes).trim_start_matches('\u{feff}').as_bytes()).ok())
            .map(|value| split.rewrite_config_reporting(&value, &request.endpoint).1)
            .unwrap_or_default();
        let (retired, mut notes) = split.retire(&copied);
        let mut receipt = SplitReceipt { copied, rewrites, retired, notes: Vec::new(), receipt_file: None };
        match split.write_receipt(&receipt) {
            Ok(path) => receipt.receipt_file = Some(path),
            Err(error) => notes.push(format!("the split-migration receipt file was not written: {}", error.message)),
        }
        receipt.notes = notes.clone();
        MigrationReceipt { moved: Vec::new(), aliases: Vec::new(), legacy_definition_removed: false, notes, split: Some(receipt) }
    }
}

/// One root move that was made.
#[derive(Debug, Clone, PartialEq, Eq)]
enum Applied {
    /// The old root was renamed to the new path.
    Renamed(RootMove),
    /// The old root's entries (named here) were renamed into the new root; the emptied old root is left in place.
    Merged { mv: RootMove, entries: Vec<OsString> },
}

impl Applied {
    fn root(&self) -> &RootMove {
        match self {
            Applied::Renamed(mv) | Applied::Merged { mv, .. } => mv,
        }
    }
}

/// The moves and aliases made so far, so they can be reversed.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct MigrationTxn {
    applied: Vec<Applied>,
    /// The forwarding aliases: `from` is the alias (the old path), `to` the directory it names.
    aliases: Vec<RootMove>,
    /// The copies of the split migration, removed again by [`Self::undo`].
    split: Option<SplitTxn>,
    /// The renames and forwarding links of the managed-roots migration, reversed again by [`Self::undo`].
    managed: Option<ManagedTxn>,
}

impl MigrationTxn {
    /// Reverses every step, last first: an alias is removed before its root is renamed back (the old path must be
    /// free). Every reversal is attempted; failures are reported together. A root that cannot be renamed back keeps its
    /// alias, so the old path still works while the root stays at its new name.
    pub fn undo(&self) -> RkResult<()> {
        let mut failures = Vec::new();
        if let Some(split) = &self.split {
            if let Err(error) = split.undo() {
                failures.push(error.message);
            }
        }
        if let Some(managed) = &self.managed {
            if let Err(error) = managed.undo() {
                failures.push(error.message);
            }
        }
        for applied in self.applied.iter().rev() {
            let root = applied.root();
            let has_alias = self.aliases.iter().any(|alias| alias.from == root.from);
            if has_alias {
                if let Err(message) = remove_alias(&root.from) {
                    failures.push(message);
                    continue;
                }
            }
            let restored = match applied {
                Applied::Renamed(moved) => restore_rename(moved),
                Applied::Merged { mv, entries } => restore_entries(mv, entries),
            };
            if let Err(error) = restored {
                failures.push(error.message);
                if has_alias && fs::symlink_metadata(&root.from).is_err() {
                    let _ = create_dir_alias(&root.to, &root.from);
                }
            }
        }
        if failures.is_empty() {
            Ok(())
        } else {
            Err(RkError::new(failures.join("; ")))
        }
    }

    pub fn is_empty(&self) -> bool {
        self.applied.is_empty() && self.split.is_none() && self.managed.is_none()
    }

    /// Whether this is the split migration's copies (no root was renamed).
    pub fn is_split(&self) -> bool {
        self.split.is_some()
    }

    /// Whether this is the managed-roots migration (entries renamed, the service keeps its name).
    pub fn is_managed(&self) -> bool {
        self.managed.is_some()
    }

    /// Whether the migrated service keeps its name (the split and the managed-roots migrations).
    pub fn keeps_service_name(&self) -> bool {
        self.split.is_some() || self.managed.is_some()
    }

    /// The alias paths, as `(old path, new root)`.
    pub fn aliases(&self) -> Vec<(PathBuf, PathBuf)> {
        self.aliases.iter().map(|alias| (alias.from.clone(), alias.to.clone())).collect()
    }

    /// Undoes what was made and returns `error`, with a note when the undo itself failed.
    fn abort(&self, error: RkError) -> RkError {
        match self.undo() {
            Ok(()) => error,
            Err(undo_error) => RkError::new(format!("{}; undoing the earlier steps also failed: {}", error.message, undo_error.message)),
        }
    }
}

/// What the migration did, for the cutover receipt.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MigrationReceipt {
    pub moved: Vec<(PathBuf, PathBuf)>,
    /// The forwarding aliases left at the old paths, as `(old path, new root)`.
    pub aliases: Vec<(PathBuf, PathBuf)>,
    pub legacy_definition_removed: bool,
    pub notes: Vec<String>,
    /// What the split migration copied, rewrote and retired, when this cutover ran one.
    pub split: Option<SplitReceipt>,
}

fn move_root(mv: &RootMove, runtime_root: &Path) -> RkResult<Applied> {
    if let Some(parent) = mv.to.parent() {
        fs::create_dir_all(parent).map_err(|error| RkError::new(format!("cannot create {}: {error}", parent.display())))?;
        match same_volume(&mv.from, parent) {
            Ok(true) => {}
            Ok(false) => return Err(cross_volume_error(mv, None)),
            Err(error) => return Err(RkError::new(format!("cannot compare the volumes of {} and {}: {error}", mv.from.display(), parent.display()))),
        }
    }
    match landing(&mv.from, &mv.to, "root", runtime_root)? {
        Landing::Merge => merge_root(mv),
        Landing::Rename => {
            if is_empty_dir(&mv.to) {
                fs::remove_dir(&mv.to).map_err(|error| RkError::new(format!("cannot remove the empty {}: {error}", mv.to.display())))?;
            }
            rename_with_retry(&mv.from, &mv.to).map_err(|error| {
                if is_cross_device(&error) {
                    cross_volume_error(mv, Some(&error))
                } else {
                    RkError::new(format!("cannot rename {} to {}: {error}", mv.from.display(), mv.to.display()))
                }
            })?;
            Ok(Applied::Renamed(mv.clone()))
        }
    }
}

/// Renames every top-level entry of the old root into the new root (which already holds the runtime entries). A
/// failure renames the entries already moved back.
fn merge_root(mv: &RootMove) -> RkResult<Applied> {
    let names: Vec<OsString> =
        fs::read_dir(&mv.from).map_err(|error| RkError::new(format!("cannot list the old root {}: {error}", mv.from.display())))?.filter_map(Result::ok).map(|entry| entry.file_name()).collect();
    let mut moved: Vec<OsString> = Vec::new();
    for name in names {
        if let Err(error) = rename_with_retry(&mv.from.join(&name), &mv.to.join(&name)) {
            let failure = if is_cross_device(&error) {
                cross_volume_error(mv, Some(&error)).message
            } else {
                format!("cannot rename {} to {}: {error}", mv.from.join(&name).display(), mv.to.join(&name).display())
            };
            return Err(match restore_entries(mv, &moved) {
                Ok(()) => RkError::new(failure),
                Err(undo_error) => RkError::new(format!("{failure}; undoing the earlier renames also failed: {}", undo_error.message)),
            });
        }
        moved.push(name);
    }
    Ok(Applied::Merged { mv: mv.clone(), entries: moved })
}

/// Renames the old root back to its old path. An empty directory that something recreated there is removed first.
fn restore_rename(mv: &RootMove) -> RkResult<()> {
    if is_empty_dir(&mv.from) {
        let _ = fs::remove_dir(&mv.from);
    }
    if fs::symlink_metadata(&mv.from).is_ok() {
        // Never rename over what is there (Windows would also retry a refusal for seconds).
        return Err(RkError::new(format!("cannot rename {} back to {}: the old path exists and is not empty, so the root stays at its new name", mv.to.display(), mv.from.display())));
    }
    rename_with_retry(&mv.to, &mv.from).map_err(|error| RkError::new(format!("cannot rename {} back to {}: {error}", mv.to.display(), mv.from.display())))
}

/// Renames the entries a merge moved back into the old root, recreating it when the alias step had removed it.
fn restore_entries(mv: &RootMove, entries: &[OsString]) -> RkResult<()> {
    fs::create_dir_all(&mv.from).map_err(|error| RkError::new(format!("cannot recreate {}: {error}", mv.from.display())))?;
    let mut failures = Vec::new();
    for name in entries.iter().rev() {
        if let Err(error) = rename_with_retry(&mv.to.join(name), &mv.from.join(name)) {
            failures.push(format!("cannot rename {} back to {}: {error}", mv.to.join(name).display(), mv.from.join(name).display()));
        }
    }
    if failures.is_empty() {
        Ok(())
    } else {
        Err(RkError::new(failures.join("; ")))
    }
}

/// Leaves the forwarding alias at the old path. Refused when the old path exists: an alias is never made over a real
/// directory (or any other file). The one exception is the old root a merge emptied itself, which is removed first.
fn create_alias(mv: &RootMove, emptied_by_merge: bool) -> RkResult<()> {
    if emptied_by_merge && is_empty_dir(&mv.from) {
        fs::remove_dir(&mv.from).map_err(|error| RkError::new(format!("cannot remove the emptied old root {} to leave an alias there: {error}", mv.from.display())))?;
    }
    match fs::symlink_metadata(&mv.from) {
        Ok(metadata) => {
            let what = if metadata.is_dir() {
                "a real directory"
            } else if metadata.file_type().is_symlink() {
                "a link"
            } else {
                "a file"
            };
            return Err(RkError::new(format!(
                "cannot leave a forwarding alias at {} -> {}: the old path already exists as {what} (something recreated it during the stop window); refusing to replace it",
                mv.from.display(),
                mv.to.display()
            )));
        }
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(RkError::new(format!("cannot inspect {}: {error}", mv.from.display()))),
    }
    create_dir_alias(&mv.to, &mv.from).map_err(|error| RkError::new(format!("cannot leave a forwarding alias at {} -> {}: {error}", mv.from.display(), mv.to.display())))
}

/// Removes an alias. Only a link is ever removed: a real directory at the path is left alone and reported.
fn remove_alias(path: &Path) -> Result<(), String> {
    if !is_link(path) {
        return Err(format!("{} is not a forwarding alias any more; left alone", path.display()));
    }
    remove_link(path).map_err(|error| format!("cannot remove the forwarding alias {}: {error}", path.display()))
}

fn cross_volume_error(mv: &RootMove, error: Option<&io::Error>) -> RkError {
    let detail = error.map(|error| format!(" ({error})")).unwrap_or_default();
    RkError::new(format!(
        "refusing to move {} to {}: they are on different volumes, and the installer only renames in place, never copies{detail}. Choose a new root on the same volume",
        mv.from.display(),
        mv.to.display()
    ))
}

/// Whether a rename failed because the two paths are on different volumes.
pub fn is_cross_device(error: &io::Error) -> bool {
    #[cfg(unix)]
    {
        error.raw_os_error() == Some(18)
    }
    #[cfg(windows)]
    {
        error.raw_os_error() == Some(17)
    }
    #[cfg(not(any(unix, windows)))]
    {
        let _ = error;
        false
    }
}

#[cfg(unix)]
pub(crate) fn same_volume(a: &Path, b: &Path) -> io::Result<bool> {
    use std::os::unix::fs::MetadataExt;
    Ok(fs::metadata(a)?.dev() == fs::metadata(b)?.dev())
}

#[cfg(not(unix))]
pub(crate) fn same_volume(a: &Path, b: &Path) -> io::Result<bool> {
    Ok(volume_key(&a.to_string_lossy()) == volume_key(&b.to_string_lossy()))
}

/// The volume a Windows path names: the lower-cased drive (`d:`), or the UNC share, with any `\\?\`
/// prefix removed. Paths with no drive share the empty key.
pub fn volume_key(path: &str) -> String {
    let path = path.strip_prefix(r"\\?\").unwrap_or(path);
    let path = path.strip_prefix("UNC\\").map(|rest| format!(r"\\{rest}")).unwrap_or_else(|| path.to_owned());
    let bytes = path.as_bytes();
    if bytes.len() >= 2 && bytes[1] == b':' {
        return path[..2].to_ascii_lowercase();
    }
    if path.starts_with(r"\\") {
        let mut parts = path.trim_start_matches('\\').split('\\');
        let host = parts.next().unwrap_or("");
        let share = parts.next().unwrap_or("");
        return format!(r"\\{host}\{share}").to_ascii_lowercase();
    }
    String::new()
}

fn walk(value: &mut Value, pairs: &[(String, String)]) {
    match value {
        Value::String(text) => {
            if let Some(next) = rewrite_path(text, pairs) {
                *text = next;
            }
        }
        Value::Array(items) => items.iter_mut().for_each(|item| walk(item, pairs)),
        Value::Object(map) => map.values_mut().for_each(|item| walk(item, pairs)),
        _ => {}
    }
}

fn rewrite_path(text: &str, pairs: &[(String, String)]) -> Option<String> {
    if text.eq_ignore_ascii_case(identity::legacy::WINDOWS_PIPE) {
        return Some(identity::WINDOWS_PIPE.to_owned());
    }
    pairs.iter().find_map(|(from, to)| strip_root(text, from).map(|rest| format!("{}{rest}", to.trim_end_matches(['/', '\\']))))
}

/// The part of `text` after `root`, when `text` is `root` or lies under it. A Windows-style root matches
/// without regard to case or slash direction.
pub(crate) fn strip_root<'a>(text: &'a str, root: &str) -> Option<&'a str> {
    let root = root.trim_end_matches(['/', '\\']);
    if root.is_empty() {
        return None;
    }
    let windows_like = root.as_bytes().get(1) == Some(&b':') || root.starts_with(r"\\");
    let same = |a: char, b: char| {
        if windows_like {
            a.eq_ignore_ascii_case(&b) || (matches!(a, '/' | '\\') && matches!(b, '/' | '\\'))
        } else {
            a == b
        }
    };
    let mut rest = text.chars();
    for expected in root.chars() {
        match rest.next() {
            Some(actual) if same(actual, expected) => {}
            _ => return None,
        }
    }
    let tail = rest.as_str();
    if tail.is_empty() || tail.starts_with('/') || (windows_like && tail.starts_with('\\')) {
        Some(tail)
    } else {
        None
    }
}
