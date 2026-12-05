//! The in-place runtime swap and the rollback snapshot. Replaces the `runtime-current` link of
//! `snapshotRuntimeSelection`, `restoreRuntimeSelection` and `replaceRuntimeSelection` in
//! `build-control-broker/src/runtime.mjs`.
//!
//! Adrian, 2026-10-17: no new id, no new folder. The live runtime is always `<runtime_root>/runtime`; the runtime root is independent of the control root.
//! A swap is `runtime` -> `runtime.previous` (replacing an older one), `runtime.next` -> `runtime`;
//! a swap back is `runtime` -> `runtime.failed`, `runtime.previous` -> `runtime`. No link is
//! involved and the path the OS sees never changes. A host still on the legacy layout
//! (`runtime-current` -> `runtime-<digest>`) migrates on its next swap: the link's target becomes
//! `runtime.previous`, and the link is removed once the cutover commits.
//!
//! No backup of the old runtime survives a commit (Adrian, 2026-10-17: "old copy must never be backedup"):
//! `runtime.previous` exists only inside the cutover window, so the swap is atomic and a failure can swap back,
//! and [`remove_rollback_copies`] deletes it (and any `runtime.failed`) as soon as the fence is committed.
//!
//! One atomic journal (`.runtime-rollback.json`) binds the previous runtime to the exact
//! config bytes it ran with (Node fb28cca8). Bootstrap captures it before rewriting config,
//! so a rollback restores a consistent config and runtime pair.

use crate::config_keys::{ConfigChangeRecord, KeyChange};
use crate::fsutil::{base64_decode, base64_encode, remove_link, remove_tree_with_retry, rename_with_retry, sync_directory, write_atomic};
use crate::runtime::{read_manifest, FAILED_DIR, LEGACY_LINK, LIVE_DIR, NEXT_DIR, PREVIOUS_DIR};
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use serde::{Deserialize, Serialize};
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};

/// Journal file inside the runtime root, beside the directories it describes. Node `.runtime-rollback.json`.
pub const ROLLBACK_FILE: &str = ".runtime-rollback.json";
/// Schema string of the journal. Node `rightkit.runtime-rollback.v1`.
pub const ROLLBACK_SCHEMA: &str = "rightkit.runtime-rollback.v1";

/// On-disk journal. Field names match Node's JSON.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RollbackRecord {
    pub schema: String,
    /// The runtime the swap displaces: `runtime` on the fixed layout, or the legacy
    /// `runtime-<digest>` directory name a `runtime-current` link selected.
    pub prior: String,
    pub config_path: String,
    /// The config file's exact bytes, base64-encoded (Node `configBytes`).
    pub config_bytes: String,
    /// Prior service definition and shim files, captured with the selection. Absent in journals
    /// written before this field existed.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub files: Vec<SnapshotFile>,
    /// Content digest of the candidate a swap is about to put at `runtime`. Written before the
    /// swap and cleared once it is swapped back, so a restore can tell, by the live manifest,
    /// whether the candidate is in place. Absent when no swap was attempted.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub candidate: Option<String>,
    /// Present only while a cutover has replaced the live config with a candidate (`--config-next`). `config_bytes`
    /// then holds the ORIGINAL config, taken before the replacement, and this marks the journal as one a recovery
    /// must act on: a journal without it (bootstrap's) is never restored automatically.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub config_swap: Option<ConfigSwap>,
}

/// The digests of a config replacement a cutover made: what was there before, and what replaced it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ConfigSwap {
    pub original_sha256: String,
    pub candidate_sha256: String,
    /// The receipt id of the replacement, so a recovery's event line carries the one the migration line did. Absent in a
    /// journal an earlier build wrote.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub receipt_id: Option<String>,
    /// The version the cutover installs. Absent in a journal an earlier build wrote.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Each config key the replacement removed or moved, with its old value, for the recovery's event line.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub changes: Vec<KeyChange>,
    /// The complete semantic diff of the replacement with the digests of the exact prior and installed bytes and the migration identifiers
    /// (`config_keys::gate_config_change`), so a recovery or an audit reads what changed and why it was allowed. Absent in a journal an earlier
    /// build wrote.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub record: Option<ConfigChangeRecord>,
}

/// What the journal keeps about a config replacement besides the digests: the receipt id, the version installed, the
/// keys changed and the complete change record.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SwapReceipt {
    pub receipt_id: String,
    pub to: String,
    pub changes: Vec<KeyChange>,
    /// The gate's complete record of the change (diff, prior and installed digests, migration ids); `None` for a replacement the gate did not judge.
    pub record: Option<ConfigChangeRecord>,
}

/// One file captured in the journal: its exact bytes, or its absence.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SnapshotFile {
    pub path: String,
    /// Base64 bytes, or `None` when the file did not exist.
    pub bytes: Option<String>,
    /// POSIX permission bits, when the file existed.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mode: Option<u32>,
}

impl SnapshotFile {
    /// Captures `path` as it is now. A missing file is recorded as absent.
    pub fn capture(path: &Path) -> RkResult<Self> {
        let text = path.to_string_lossy().into_owned();
        match fs::read(path) {
            Ok(bytes) => Ok(Self { path: text, bytes: Some(base64_encode(&bytes)), mode: file_mode(path) }),
            Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(Self { path: text, bytes: None, mode: None }),
            Err(error) => Err(RkError::new(format!("cannot snapshot {}: {error}", path.display()))),
        }
    }

    /// Puts the file back: the exact bytes and mode, or removal when it was absent.
    pub fn restore(&self, platform: Platform) -> RkResult<()> {
        let path = Path::new(&self.path);
        match &self.bytes {
            Some(encoded) => {
                write_atomic(path, &base64_decode(encoded)?, self.mode.unwrap_or(0o644) & 0o777, platform)?;
                #[cfg(unix)]
                if let Some(mode) = self.mode {
                    crate::fsutil::set_mode(path, mode & 0o777).map_err(|error| RkError::new(error.to_string()))?;
                }
                Ok(())
            }
            None => match fs::remove_file(path) {
                Ok(()) => Ok(()),
                Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
                Err(error) => Err(RkError::new(error.to_string())),
            },
        }
    }
}

#[cfg(unix)]
fn file_mode(path: &Path) -> Option<u32> {
    use std::os::unix::fs::PermissionsExt;
    fs::metadata(path).ok().map(|metadata| metadata.permissions().mode() & 0o777)
}

#[cfg(not(unix))]
fn file_mode(_path: &Path) -> Option<u32> {
    None
}

/// A journal loaded for use, with the runtime root it belongs to.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RollbackSnapshot {
    pub root: PathBuf,
    pub path: PathBuf,
    pub record: RollbackRecord,
}

impl RollbackSnapshot {
    /// The prior runtime directory name.
    pub fn prior(&self) -> &str {
        &self.record.prior
    }

    /// The config bytes the prior runtime ran with.
    pub fn config_bytes(&self) -> RkResult<Vec<u8>> {
        base64_decode(&self.record.config_bytes)
    }
}

/// What the control root holds right now: `Some("runtime")` for the fixed layout, `Some("runtime-<digest>")`
/// for a legacy `runtime-current` link (its target's name), or `None` when neither exists.
/// A `runtime` that is a link is refused: the live path must be a real directory.
pub fn current_target(root: &Path) -> RkResult<Option<String>> {
    current_target_from(root, None)
}

/// [`current_target`] for a runtime root that is apart from the control root. `root` is the runtime root, which
/// holds the swap's directories, the journal and the fixed `runtime`. A host that has not been cut over to it yet
/// still has its runtime under `legacy_root` (the control root): `runtime`, or a `runtime-current` link. That
/// runtime is reported by its ABSOLUTE path, so the swap moves it from there into `runtime.previous` (a `join`
/// keeps an absolute path as it is) and a swap back returns it there.
pub fn current_target_from(root: &Path, legacy_root: Option<&Path>) -> RkResult<Option<String>> {
    match fs::symlink_metadata(root.join(LIVE_DIR)) {
        Ok(metadata) if metadata.is_dir() && !metadata.file_type().is_symlink() => return Ok(Some(LIVE_DIR.to_owned())),
        Ok(_) => return Err(RkError::new(format!("{LIVE_DIR} under the runtime root must be a real directory, not a link or file"))),
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(RkError::new(error.to_string())),
    }
    match fs::read_link(root.join(LEGACY_LINK)) {
        Ok(target) => return legacy_name(root, &target).map(Some),
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(RkError::new(error.to_string())),
    }
    let Some(legacy) = legacy_root.filter(|legacy| !same_dir(legacy, root)) else {
        return Ok(None);
    };
    match fs::symlink_metadata(legacy.join(LIVE_DIR)) {
        Ok(metadata) if metadata.is_dir() && !metadata.file_type().is_symlink() => {
            return Ok(Some(legacy.join(LIVE_DIR).to_string_lossy().into_owned()));
        }
        Ok(_) => return Err(RkError::new(format!("{LIVE_DIR} under the control root must be a real directory, not a link or file"))),
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(RkError::new(error.to_string())),
    }
    match fs::read_link(legacy.join(LEGACY_LINK)) {
        Ok(target) => legacy_name(legacy, &target).map(|name| Some(legacy.join(name).to_string_lossy().into_owned())),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(RkError::new(error.to_string())),
    }
}

fn same_dir(a: &Path, b: &Path) -> bool {
    a.components().collect::<PathBuf>() == b.components().collect::<PathBuf>()
}

/// The directory name a legacy link target denotes, which must sit directly under the control root.
fn legacy_name(root: &Path, target: &Path) -> RkResult<String> {
    let relative = target.strip_prefix(root).unwrap_or(target);
    let mut parts = relative.components();
    match (parts.next(), parts.next()) {
        (Some(Component::Normal(name)), None) => Ok(name.to_string_lossy().into_owned()),
        _ => Err(RkError::new("the legacy runtime-current link must select a runtime directory directly under the control root")),
    }
}

/// Captures the prior runtime and the config bytes it runs with. Returns `None` when
/// nothing is installed yet. An existing journal for the same prior and config is reused;
/// one that disagrees is refused. Node `snapshotRuntimeSelection`.
pub fn snapshot_selection(root: &Path, config_path: &Path, config_bytes: Option<&[u8]>, platform: Platform) -> RkResult<Option<RollbackSnapshot>> {
    snapshot_selection_with_files(root, config_path, config_bytes, &[], platform)
}

/// [`snapshot_selection`] that also captures `files` (service definition, shims) as they are now.
/// An existing journal is reused, and any listed file it does not yet hold is added to it, so
/// a journal written by an earlier step (bootstrap) keeps its earlier, truer bytes.
pub fn snapshot_selection_with_files(root: &Path, config_path: &Path, config_bytes: Option<&[u8]>, files: &[PathBuf], platform: Platform) -> RkResult<Option<RollbackSnapshot>> {
    snapshot_selection_split(root, None, config_path, config_bytes, files, platform)
}

/// [`snapshot_selection_with_files`] for a runtime root apart from the control root: `root` is the runtime root
/// (where the journal lives beside the runtime directories), and `legacy_root` is the control root, where a host not
/// yet cut over still has its runtime (see [`current_target_from`]).
pub fn snapshot_selection_split(root: &Path, legacy_root: Option<&Path>, config_path: &Path, config_bytes: Option<&[u8]>, files: &[PathBuf], platform: Platform) -> RkResult<Option<RollbackSnapshot>> {
    let Some(prior) = current_target_from(root, legacy_root)? else {
        return Ok(None);
    };
    let path = root.join(ROLLBACK_FILE);
    let config_text = config_path.to_string_lossy().into_owned();
    match fs::read_to_string(&path) {
        Ok(text) => {
            let mut record: RollbackRecord = serde_json::from_str(&text).map_err(|error| RkError::new(format!("runtime rollback snapshot is malformed: {error}")))?;
            if record.schema != ROLLBACK_SCHEMA || record.config_path != config_text || record.prior != prior {
                return Err(RkError::new("runtime rollback snapshot differs from prior selection"));
            }
            let mut added = false;
            for file in files {
                let text = file.to_string_lossy();
                if !record.files.iter().any(|held| held.path == text) {
                    record.files.push(SnapshotFile::capture(file)?);
                    added = true;
                }
            }
            if added {
                write_journal(&path, &record, root, platform)?;
            }
            return Ok(Some(RollbackSnapshot { root: root.to_path_buf(), path, record }));
        }
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(RkError::new(error.to_string())),
    }
    let bytes = match config_bytes {
        Some(bytes) => bytes.to_vec(),
        None => fs::read(config_path).map_err(|error| RkError::new(error.to_string()))?,
    };
    let record = RollbackRecord {
        schema: ROLLBACK_SCHEMA.to_owned(),
        prior,
        config_path: config_text,
        config_bytes: base64_encode(&bytes),
        files: files.iter().map(|file| SnapshotFile::capture(file)).collect::<RkResult<Vec<_>>>()?,
        candidate: None,
        config_swap: None,
    };
    write_journal(&path, &record, root, platform)?;
    Ok(Some(RollbackSnapshot { root: root.to_path_buf(), path, record }))
}

/// Loads the journal in `root`, if there is one. Used by recovery, which has no snapshot in hand.
pub fn load_snapshot(root: &Path) -> RkResult<Option<RollbackSnapshot>> {
    let path = root.join(ROLLBACK_FILE);
    match fs::read_to_string(&path) {
        Ok(text) => {
            let record: RollbackRecord = serde_json::from_str(&text).map_err(|error| RkError::new(format!("runtime rollback snapshot is malformed: {error}")))?;
            if record.schema != ROLLBACK_SCHEMA {
                return Err(RkError::new("runtime rollback snapshot has an unknown schema"));
            }
            Ok(Some(RollbackSnapshot { root: root.to_path_buf(), path, record }))
        }
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(RkError::new(error.to_string())),
    }
}

/// Persists, durably and BEFORE the live config is replaced, the original config bytes and the digests of the
/// replacement. The snapshot's config bytes become the original exactly as it is on disk now, so every restore path
/// ([`restore_selection`], an activation rollback, a recovery after an interruption) puts these bytes back.
pub fn record_config_swap(snapshot: &mut RollbackSnapshot, original: &[u8], candidate_sha256: &str, receipt: SwapReceipt, platform: Platform) -> RkResult<()> {
    snapshot.record.config_bytes = base64_encode(original);
    snapshot.record.config_swap = Some(ConfigSwap {
        original_sha256: crate::fsutil::sha256_hex(original),
        candidate_sha256: candidate_sha256.to_owned(),
        receipt_id: Some(receipt.receipt_id),
        to: Some(receipt.to),
        changes: receipt.changes,
        record: receipt.record,
    });
    write_journal(&snapshot.path, &snapshot.record, &snapshot.root, platform)
}

fn write_journal(path: &Path, record: &RollbackRecord, root: &Path, platform: Platform) -> RkResult<()> {
    let mut json = serde_json::to_vec(record).map_err(|error| RkError::new(error.to_string()))?;
    json.push(b'\n');
    write_atomic(path, &json, 0o600, platform)?;
    sync_directory(root, platform)
}

/// Restores the config bytes, the service-definition files and the prior runtime. Callers must
/// have stopped the service and hold the admission fence, so no restarted runtime sees a mixed
/// pair. The swap back is a no-op when the candidate is not in place, so a second call after a
/// completed restore is harmless. Node `restoreRuntimeSelection`.
pub fn restore_selection(snapshot: &RollbackSnapshot, config_path: &Path, platform: Platform) -> RkResult<()> {
    let bytes = snapshot.config_bytes()?;
    // Service definition and shims first, runtime last: a crash leaves the journal in place.
    for file in &snapshot.record.files {
        file.restore(platform)?;
    }
    write_atomic(config_path, &bytes, 0o600, platform)?;
    // Read the journal fresh: the swap recorded its candidate there after this snapshot was taken.
    // An unreadable or malformed journal is an error, never "no candidate": the journal stays and the candidate may still be live.
    let text = fs::read_to_string(&snapshot.path).map_err(|error| RkError::new(format!("cannot read the runtime rollback journal {}: {error}; it stays", snapshot.path.display())))?;
    let record: RollbackRecord = serde_json::from_str(&text).map_err(|error| RkError::new(format!("runtime rollback journal {} is malformed: {error}; it stays", snapshot.path.display())))?;
    if let Some(candidate) = record.candidate {
        swap_back(&snapshot.root, Some(snapshot.prior()), &candidate, platform)?;
    }
    sync_directory(&snapshot.root, platform)
}

/// Deletes the journal once activation has succeeded or been fully rolled back. Node `discardRuntimeSnapshot`.
pub fn discard_snapshot(snapshot: &RollbackSnapshot) -> RkResult<()> {
    match fs::remove_file(&snapshot.path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(RkError::new(error.to_string())),
    }
}

/// Records, before the swap, the content digest of the candidate about to go live. A no-op when
/// there is no journal (a fresh install has no prior to restore).
pub fn record_candidate(root: &Path, candidate: Option<&str>, platform: Platform) -> RkResult<()> {
    let path = root.join(ROLLBACK_FILE);
    let text = match fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(RkError::new(error.to_string())),
    };
    let mut record: RollbackRecord = serde_json::from_str(&text).map_err(|error| RkError::new(format!("runtime rollback snapshot is malformed: {error}")))?;
    record.candidate = candidate.map(str::to_owned);
    write_journal(&path, &record, root, platform)
}

fn exists(path: &Path) -> bool {
    path.symlink_metadata().is_ok()
}

fn rename_dir(from: &Path, to: &Path) -> RkResult<()> {
    rename_with_retry(from, to).map_err(|error| RkError::new(format!("cannot rename {} to {}: {error}", from.display(), to.display())))
}

/// The swap: `runtime` (or the legacy target named by `prior`) becomes `runtime.previous`, replacing
/// an older one, then `runtime.next` becomes `runtime`. `prior` is what [`current_target`] reported.
/// If the second rename fails the first is undone, so a failed swap leaves the old runtime live.
/// The caller must have stopped the service. The path of `runtime` never changes.
pub fn swap_in(root: &Path, prior: Option<&str>, platform: Platform) -> RkResult<()> {
    let live = root.join(LIVE_DIR);
    let next = root.join(NEXT_DIR);
    let previous = root.join(PREVIOUS_DIR);
    if !next.is_dir() {
        return Err(RkError::new(format!("{NEXT_DIR} has not been staged under the runtime root")));
    }
    match prior {
        None => rename_dir(&next, &live)?,
        Some(name) => {
            let source = root.join(name);
            if exists(&previous) {
                clear_old_copy(root, &previous, platform)?;
            }
            rename_dir(&source, &previous)?;
            if let Err(error) = rename_dir(&next, &live) {
                let _ = rename_dir(&previous, &source);
                return Err(error);
            }
        }
    }
    sync_directory(root, platform)
}

/// The swap back: the candidate at `runtime` becomes `runtime.failed` (replacing an older one) and
/// `runtime.previous` returns to `prior`. It acts only when the live manifest names `candidate` and
/// `runtime.next` is gone (the swap completed), or when the swap stopped half way (`prior` is
/// missing and `runtime.previous` exists). Otherwise nothing moved and nothing is done, which makes
/// a repeated call safe. Clears the journal's candidate record when it finishes.
pub fn swap_back(root: &Path, prior: Option<&str>, candidate: &str, platform: Platform) -> RkResult<()> {
    let live = root.join(LIVE_DIR);
    let next = root.join(NEXT_DIR);
    let previous = root.join(PREVIOUS_DIR);
    let failed = root.join(FAILED_DIR);
    // The live manifest matters only once the swap completed: while `runtime.next` exists or `runtime` is absent the candidate is provably not live.
    // Otherwise an unreadable manifest is an error (the journal stays), never "not the candidate".
    let live_is_candidate = if exists(&next) || !exists(&live) {
        false
    } else {
        read_manifest(&live).map_err(|error| RkError::new(format!("cannot tell whether the candidate is live: {}; the journal stays", error.message)))?.content_digest == candidate
    };
    let source = prior.map(|name| root.join(name));
    if live_is_candidate && !exists(&next) {
        if exists(&failed) {
            clear_old_copy(root, &failed, platform)?;
        }
        rename_dir(&live, &failed)?;
        if let Some(source) = &source {
            if exists(&previous) && !exists(source) {
                rename_dir(&previous, source)?;
            }
        }
    } else if let Some(source) = &source {
        if !exists(source) && exists(&previous) {
            // Half-finished swap: the old runtime was displaced but the candidate never went live.
            rename_dir(&previous, source)?;
        }
    }
    sync_directory(root, platform)?;
    record_candidate(root, None, platform)
}

/// What [`remove_rollback_copies`] did: the directories it removed and, per directory it could not remove, why.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct RollbackCopiesRemoval {
    pub removed: Vec<String>,
    pub notes: Vec<String>,
}

/// Removes the copies of old runtimes a committed cutover leaves behind: `runtime.previous` (the displaced runtime,
/// which on the first cutover is the legacy `runtime-<digest>` or control-root `runtime` that was moved there) and
/// `runtime.failed` (a candidate an earlier failed cutover kept for inspection). Adrian, 2026-10-17: an old copy is
/// never backed up, older installers always exist. `runtime.previous` exists only inside the cutover window, so
/// that the swap is atomic and a failure can swap back. Never fails the commit: a directory that cannot be removed
/// is reported in `notes` and left for the next cutover (`swap_in` clears it first).
pub fn remove_rollback_copies(root: &Path, platform: Platform) -> RollbackCopiesRemoval {
    remove_old_copies(root, platform, &[PREVIOUS_DIR, FAILED_DIR])
}

/// The commit of a handover (interface item 22): `runtime.failed` goes, `runtime.previous` stays. The old broker still runs from it; the broker that took
/// over removes it once the old one has exited.
pub fn remove_failed_copy(root: &Path, platform: Platform) -> RollbackCopiesRemoval {
    remove_old_copies(root, platform, &[FAILED_DIR])
}

fn remove_old_copies(root: &Path, platform: Platform, names: &[&str]) -> RollbackCopiesRemoval {
    let mut outcome = RollbackCopiesRemoval::default();
    for name in names.iter().copied() {
        let path = root.join(name);
        let Ok(metadata) = path.symlink_metadata() else { continue };
        let result = if metadata.file_type().is_symlink() { remove_link(&path).map_err(|error| RkError::new(error.to_string())).map(|_| None) } else { clear_old_copy(root, &path, platform) };
        match result {
            Ok(None) => outcome.removed.push(name.to_owned()),
            // Moved aside: off the cutover's path, and the next cutover removes it once nothing runs from it.
            Ok(Some(aside)) => outcome.removed.push(format!("{name} (still in use: moved aside to {aside}, removed by a later cutover)")),
            Err(error) => outcome.notes.push(format!("{name} was not removed ({}); remove it by hand", error.message)),
        }
    }
    sweep_stale_copies(root, platform);
    let _ = sync_directory(root, platform);
    outcome
}

/// Prefix of an old runtime copy that could not be removed because something still ran from it.
pub const STALE_PREFIX: &str = "runtime.stale-";

/// Removes the old copy `path` (`runtime.previous` or `runtime.failed`). On Windows a client of that runtime still
/// waiting on a build keeps its executable, and so the directory, from being deleted, while the directory can still
/// be renamed: it is moved aside to `runtime.stale-<id>` so it never blocks a cutover (rustright#132, the Dell
/// cutover of 2026-10-23 that `runtime.previous` failed with "Access is denied"). `Some(name)` when it was moved aside.
fn clear_old_copy(root: &Path, path: &Path, platform: Platform) -> RkResult<Option<String>> {
    let removed = remove_tree_with_retry(path, platform);
    if removed.is_ok() || !exists(path) {
        return Ok(None);
    }
    let name = format!("{STALE_PREFIX}{}", uuid::Uuid::new_v4().simple());
    match rename_with_retry(path, &root.join(&name)) {
        Ok(()) => Ok(Some(name)),
        Err(rename) => Err(RkError::new(format!("{} (moving it aside failed too: {rename})", removed.err().map(|e| e.message).unwrap_or_default()))),
    }
}

/// Removes the copies earlier cutovers moved aside, once nothing runs from them. Best effort and silent: one still
/// in use is tried again by the next cutover.
fn sweep_stale_copies(root: &Path, platform: Platform) {
    let Ok(entries) = fs::read_dir(root) else { return };
    for entry in entries.flatten() {
        if entry.file_name().to_string_lossy().starts_with(STALE_PREFIX) && entry.file_type().is_ok_and(|t| t.is_dir()) {
            let _ = remove_tree_with_retry(&entry.path(), platform);
        }
    }
}

/// Removes the legacy `runtime-current` link once a cutover has committed on the fixed layout. Best effort.
/// A link that already selects the fixed `live` runtime stays: older `@rightkit/release` still finds the client
/// through it (rustright#114), its target never changes, and on Windows only an elevated process can make a junction
/// RedirectionGuard trusts, so dropping it would make every release need elevation to put it back.
pub fn finish_migration(root: &Path, live: &Path) {
    let link = root.join(LEGACY_LINK);
    if link.symlink_metadata().is_err() {
        return;
    }
    let selects_live = matches!((fs::canonicalize(&link), fs::canonicalize(live)), (Ok(a), Ok(b)) if a == b);
    if !selects_live {
        let _ = remove_link(&link);
    }
}
