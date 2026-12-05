//! Migration-only readers for ownership persisted by pre-reset brokers.
//! No admission, handle protocol, process recording or job replay is exposed here.
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::collections::HashMap;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, PoisonError};
#[derive(Debug, Default, PartialEq, Eq)]
pub(super) struct Reconciled {
    pub completed: Vec<String>,
    pub retained: Vec<(String, String)>,
    pub changed: bool,
}
fn member_key(path: &Path, handle: &str) -> String {
    hex::encode(Sha256::digest(serde_json::to_vec(&("lease", path.to_string_lossy().as_ref(), handle)).unwrap_or_default()))
}

/// A process a lease records (`process.json`, `admission-process.json`): its identity and, on macOS, the job's resource
/// coalition read at spawn (rustright#186 decision 2), so a broker restarted in another coalition still judges the job's
/// survivors by the job's own. A record written before it has none, and is judged as before.
#[derive(Debug, Clone, Copy, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub(super) struct Recorded {
    #[serde(flatten)]
    pub identity: rustright_core::ProcessIdentity,
    #[serde(rename = "jobCoalition", default, skip_serializing_if = "Option::is_none")]
    pub job_coalition: Option<u64>,
    // The broker that held the job's containment when it was recorded (GB-55): the Windows Job Object lives and dies with it.
    #[serde(rename = "ownerBroker", default, skip_serializing_if = "Option::is_none")]
    pub owner_broker: Option<rustright_core::ProcessIdentity>,
    // The containment kills the whole tree when its owner's handle closes (a Windows Job Object with KILL_ON_JOB_CLOSE).
    #[serde(rename = "killOnClose", default, skip_serializing_if = "std::ops::Not::not")]
    pub kill_on_close: bool,
    // The identity of the boot the process was recorded in (GB-55): under any other boot the whole tree is gone, on every platform.
    #[serde(rename = "bootId", default, skip_serializing_if = "Option::is_none")]
    pub boot: Option<u64>,
    #[serde(rename = "startAttempt", default, skip_serializing_if = "Option::is_none")]
    start_attempt: Option<[u8; 16]>,
}

#[derive(serde::Serialize, serde::Deserialize)]
struct StartAttempt {
    id: [u8; 16],
    #[serde(rename = "bootId")]
    boot: Option<u64>,
}

/// A marker is safe only if its own process identity was persisted, or its boot is gone.
fn start_attempt_proof(record: &Path, boot: Option<u64>) -> Result<bool, String> {
    let marker = match std::fs::read(record.join("start-attempt.json")) {
        Ok(bytes) => bytes,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(false),
        Err(error) => return Err(format!("snapshot process start marker: {error}")),
    };
    let attempt: StartAttempt = serde_json::from_slice(&marker).map_err(|_| "snapshot lease has an unconfirmed process start".to_string())?;
    if matches!((attempt.boot, boot), (Some(old), Some(now)) if old != now) {
        return Ok(true);
    }
    let recorded = std::fs::read(record.join("process.json")).ok().and_then(|bytes| serde_json::from_slice::<Recorded>(&bytes).ok());
    if recorded.is_some_and(|process| process.start_attempt == Some(attempt.id)) {
        return Ok(false);
    }
    Err("snapshot lease has an unconfirmed process start".into())
}

/// Whether a recorded tree is provably gone because the machine rebooted since it was recorded (GB-55): the record names its boot, this boot is named, and
/// they differ. Every process of an earlier boot is gone, with its Job Object or its process group, so no scan is needed and none is trusted over it.
/// `None` when either boot is unknown or they are the same: the platform's own proof (or none) then decides.
pub(super) fn tree_proof_from_reboot(recorded: &Recorded, current_boot: Option<u64>) -> Option<bool> {
    match (recorded.boot, current_boot) {
        (Some(then), Some(now)) if then != now => Some(true),
        _ => None,
    }
}

/// Whether a recorded tree is provably gone when its containment dies with the broker that owned it (Windows Job Object with
/// KILL_ON_JOB_CLOSE; GB-55). Provable only when the record names that containment and its owning broker, and that broker is
/// gone (or its pid was reused, so the original is dead): its handle closed with it and the kernel killed everything in the job.
/// A live owning broker, an unreadable owner, a record without the containment or the owner is `Err`: unknown, never empty.
/// Platform-neutral so every host's tests cover the rule; only Windows installs it as the survivor proof.
#[cfg_attr(not(windows), allow(dead_code))] // installed on Windows only; every host's tests run the rule
pub(super) fn tree_proof_from_job_close(
    recorded: &Recorded,
    current_broker: rustright_core::ProcessIdentity,
    state: &dyn Fn(&rustright_core::ProcessIdentity) -> rustright_process::IdentityState,
) -> Result<bool, String> {
    use rustright_process::IdentityState;
    if !recorded.kill_on_close {
        return Err("the lease record names no kill-on-close containment".into());
    }
    let Some(owner) = recorded.owner_broker else {
        return Err("the lease record names no owning broker".into());
    };
    if owner == current_broker {
        return Err("the containment is owned by this broker, which still holds it".into());
    }
    match state(&owner) {
        IdentityState::Gone | IdentityState::Reused => Ok(true),
        IdentityState::Same => Err("the owning broker is still running and may hold the containment".into()),
        IdentityState::Unverifiable => Err("the owning broker's identity cannot be read".into()),
    }
}

type SurvivorScanner = Arc<dyn Fn(&str, Recorded) -> Result<bool, String> + Send + Sync>;

#[derive(Clone, Copy)]
enum LegacyPredecessor {
    None,
    Known(rustright_core::ProcessIdentity),
    Unreadable,
}

pub(super) struct LegacyOwners {
    // Serialize migration census & record retirement; no new lease records are created.
    records: Mutex<()>,
    directory: PathBuf,
    // Stable lock files are outside the lease-record directory and are never unlinked while a broker may hold one.
    guard_directory: PathBuf,
    legacy_predecessor: Mutex<LegacyPredecessor>,
    handover_path: Option<PathBuf>,
    reaper: super::service::Reaper,
    scan: SurvivorScanner,
    // The identity of the running boot (tests set their own).
    boot: Arc<dyn Fn() -> Option<u64> + Send + Sync>,
    // What the last reconciliation retained, so an unchanged answer is not logged on every status poll.
    last_retained: Mutex<Vec<(String, String)>>,
    // The `claims` and `completed` records by snapshot path, kept in step with every write this broker makes (audit F06, R04): a status
    // poll reads only the queried path's members, never the history.
    index: Mutex<LeaseIndex>,
    // When the stale publish temps were last swept from `claims` and `completed`: a sweep lists both whole directories, so it runs at most
    // once per [`INDEX_RESYNC`], not on every admission (audit R04).
    temps_swept_at: Mutex<Option<std::time::Instant>>,
}

/// How long a loaded index is trusted before maintenance reads it again from disk in full ([`LegacyOwners::resync_index_if_due`], on the
/// bounded blocking pool, never on a request): the pass that also picks up a record written outside this broker (a repair by hand).
/// Every write the broker makes updates the index at once.
const INDEX_RESYNC: std::time::Duration = std::time::Duration::from_secs(600);

/// The members of one snapshot path: who claimed each handle (the job, when the claim names one), and each handle's completion.
#[derive(Default)]
struct PathMembers {
    claims: HashMap<String, Option<String>>,
    completions: HashMap<String, Completion>,
}

/// A write noted while a maintenance resync was reading the disk without the index lock: replayed onto the fresh index before it is
/// swapped in, so a write made during the read is never lost.
enum Note {
    Completion(PathBuf, String, String, Option<bool>, Option<String>),
}

#[derive(Default)]
struct LeaseIndex {
    // When the last full load from disk completed; `None` until one has (or after one failed).
    loaded_at: Option<std::time::Instant>,
    // `Some` while a maintenance resync reads the disk: the writes noted meanwhile.
    journal: Option<Vec<Note>>,
    // A claim file that could not be read or is not a claim was seen at the last load: it may be any handle's, so nothing is settled.
    unreadable_claim: bool,
    paths: HashMap<String, PathMembers>,
}

impl LeaseIndex {
    // Whether the index is a complete view: loaded by maintenance ([`LegacyOwners::resync_index_if_due`], at startup and on every status
    // poll, on the bounded blocking pool) and with no unreadable claim. A request never reads the disk for it: until maintenance has
    // loaded it, every status is UNKNOWN and every handle unsettled, which is the safe answer (audit R04).
    fn complete(&self) -> bool {
        self.loaded_at.is_some() && !self.unreadable_claim
    }

    // A completion this broker published (or found already published with the same content).
    fn note_completion(&mut self, path: &Path, handle: &str, job: &str, spawned: Option<bool>, refused: Option<&str>) {
        if let Some(journal) = self.journal.as_mut() {
            journal.push(Note::Completion(path.to_path_buf(), handle.to_owned(), job.to_owned(), spawned, refused.map(str::to_owned)));
        }
        if self.loaded_at.is_some() {
            let path_text = path.to_string_lossy().into_owned();
            let completion = Completion {
                schema: "rustright.snapshot-reaped.v1".into(),
                path: path_text.clone(),
                handle: handle.to_owned(),
                job: Some(job.to_owned()),
                spawned,
                refused: refused.map(str::to_owned),
            };
            self.paths.entry(path_text).or_default().completions.insert(handle.to_owned(), completion);
        }
    }
}

/// Reads every claim and completion. `None` when a directory cannot be listed (other than not existing yet), a listing entry fails, or a
/// file cannot be stat'ed or read for a reason other than its absence. Dot-names (publish temps, stray `.DS_Store`) are skipped; a file
/// that vanishes mid-read was completed or replaced concurrently. A claim that is not a regular file or not a claim sets the flag. A
/// completion counts only when it is a valid record named by its own key (`completion_key`).
fn load_index(directory: &Path) -> Option<(HashMap<String, PathMembers>, bool)> {
    fn files(dir: &Path) -> Option<Vec<(PathBuf, Option<Vec<u8>>)>> {
        let entries = match std::fs::read_dir(dir) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Some(Vec::new()),
            Err(_) => return None,
        };
        let mut out = Vec::new();
        for entry in entries {
            let entry = entry.ok()?;
            if entry.file_name().to_string_lossy().starts_with('.') {
                continue;
            }
            let meta = match std::fs::symlink_metadata(entry.path()) {
                Ok(meta) => meta,
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
                Err(_) => return None,
            };
            if super::snapshot_paths::is_link(&meta) || !meta.is_file() {
                out.push((entry.path(), None));
                continue;
            }
            match std::fs::read(entry.path()) {
                Ok(bytes) => out.push((entry.path(), Some(bytes))),
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
                Err(_) => return None,
            }
        }
        Some(out)
    }
    let mut paths: HashMap<String, PathMembers> = HashMap::new();
    let mut unreadable_claim = false;
    for (_, bytes) in files(&directory.join("claims"))? {
        let claim = bytes
            .as_deref()
            .and_then(|bytes| serde_json::from_slice::<Value>(bytes).ok())
            .and_then(|value| Some((value["path"].as_str()?.to_owned(), value["handle"].as_str()?.to_owned(), value["job"].as_str().map(str::to_owned))));
        match claim {
            Some((path, handle, job)) => {
                paths.entry(path).or_default().claims.insert(handle, job);
            }
            None => unreadable_claim = true,
        }
    }
    for (file, bytes) in files(&directory.join("completed"))? {
        let Some(record) = bytes.as_deref().and_then(|bytes| serde_json::from_slice::<Completion>(bytes).ok()) else { continue };
        if record.schema == "rustright.snapshot-reaped.v1" && file.file_name().is_some_and(|name| name.to_string_lossy() == completion_key(Path::new(&record.path), &record.handle)) {
            paths.entry(record.path.clone()).or_default().completions.insert(record.handle.clone(), record);
        }
    }
    Some((paths, unreadable_claim))
}

impl LegacyOwners {
    fn guard(&self, name: &str) -> Result<Option<super::snapshot_guard::Guard>, String> {
        std::fs::create_dir_all(&self.guard_directory).map_err(|e| format!("snapshot guard directory: {e}"))?;
        let meta = std::fs::symlink_metadata(&self.guard_directory).map_err(|e| format!("snapshot guard directory: {e}"))?;
        if super::snapshot_paths::is_link(&meta) || !meta.is_dir() {
            return Err("invalid snapshot guard directory".into());
        }
        super::snapshot_guard::try_lock(&self.guard_directory.join(name)).map_err(|e| format!("snapshot guard {name}: {e}"))
    }

    // Serialize filesystem transactions across brokers. Long-lived member guards are separate, so unrelated members may run together.
    fn transaction(&self) -> Result<super::snapshot_guard::Guard, String> {
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(10);
        loop {
            if let Some(guard) = self.guard("transaction")? {
                return Ok(guard);
            }
            if std::time::Instant::now() >= deadline {
                return Err("snapshot guard transaction stayed busy".into());
            }
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
    }

    fn member_guard(&self, key: &str) -> Result<Option<super::snapshot_guard::Guard>, String> {
        if key.len() != 64 || !key.bytes().all(|b| b.is_ascii_hexdigit()) {
            return Err("invalid snapshot member guard name".into());
        }
        self.guard(&format!("member-{key}"))
    }

    pub(super) fn new(external: &Path, control_root: &Path, reaper: super::service::Reaper, predecessor_unreadable: bool) -> Self {
        let mut leases = Self::with_scan(
            external,
            reaper,
            Arc::new(|job, recorded: Recorded| {
                #[cfg(target_os = "macos")]
                {
                    // The durably recorded root and its coalition anchor the lineage rule (rustright#186).
                    let identity = recorded.identity;
                    let anchors = rustright_process::LineageAnchors {
                        job_roots: identity.start_time_ms.map(|start| vec![(identity.pid, start)]).unwrap_or_default(),
                        session: Some(identity.pid),
                        process_group: Some(identity.pid),
                        broker_pid: std::process::id(),
                        job_coalition: recorded.job_coalition,
                    };
                    rustright_process::marked_survivors_strict("RUSTRIGHT_JOB_ID", job, Some(identity.pid), identity.start_time_ms, 1, &anchors).map(|rows| rows.is_empty())
                }
                // Windows: the tree's Job Object died with the broker that owned it (KILL_ON_JOB_CLOSE), which the record names (GB-55).
                #[cfg(windows)]
                {
                    let _ = job;
                    tree_proof_from_job_close(&recorded, rustright_process::process_identity(std::process::id()), &rustright_process::identity_state)
                }
                #[cfg(not(any(target_os = "macos", windows)))]
                {
                    let _ = (job, recorded.identity, recorded.job_coalition);
                    Err("survivor scanning is unavailable on this platform".into())
                }
            }),
        );
        let handover_path = rustright_service::handover::handover_path(control_root);
        *leases.legacy_predecessor.get_mut().unwrap_or_else(|poisoned| poisoned.into_inner()) = match rustright_service::handover::read_handover(&handover_path) {
            Ok(Some(handover)) if handover.owner.pid != std::process::id() && !handover.snapshot_lease_guards => LegacyPredecessor::Known(handover.owner),
            Ok(None) if predecessor_unreadable => LegacyPredecessor::Unreadable,
            Ok(_) => LegacyPredecessor::None,
            Err(_) => LegacyPredecessor::Unreadable,
        };
        leases.handover_path = Some(handover_path);
        leases
    }

    pub(super) fn legacy_may_be_live(&self) -> bool {
        let mut predecessor = self.legacy_predecessor.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
        if matches!(*predecessor, LegacyPredecessor::Unreadable) {
            if let Some(path) = &self.handover_path {
                match rustright_service::handover::read_handover(path) {
                    Ok(Some(handover)) if handover.owner.pid != std::process::id() && !handover.snapshot_lease_guards => *predecessor = LegacyPredecessor::Known(handover.owner),
                    Ok(Some(_)) => *predecessor = LegacyPredecessor::None,
                    Ok(None) => {}
                    Err(_) => {}
                }
            }
        }
        match *predecessor {
            LegacyPredecessor::None => false,
            LegacyPredecessor::Known(owner) => matches!(rustright_process::identity_state(&owner), rustright_process::IdentityState::Same | rustright_process::IdentityState::Unverifiable),
            LegacyPredecessor::Unreadable => true,
        }
    }

    // Read-only migration census. No legacy claim may disappear from stale-lock proof.
    pub(super) fn unsettled_paths(&self) -> Result<Vec<PathBuf>, String> {
        if self.legacy_may_be_live() {
            return Err("legacy broker ownership is live or unverifiable".into());
        }
        // The claims and completions come from the in-memory index that maintenance loads and every broker write updates, never from the
        // history on disk: a status poll must not read thousands of files under the cross-broker transaction guard (audit R04).
        let mut unsettled = {
            let mut index = self.index.lock().unwrap_or_else(PoisonError::into_inner);
            if index.loaded_at.is_none() {
                if index.journal.is_some() {
                    // Maintenance is loading it from disk now: fail closed (UNKNOWN) instead of waiting for it.
                    return Err("legacy ownership index is loading".into());
                }
                drop(index);
                self.resync_index_if_due();
                index = self.index.lock().unwrap_or_else(PoisonError::into_inner);
            }
            if index.loaded_at.is_none() {
                return Err("legacy ownership records are unreadable".into());
            }
            if index.unreadable_claim {
                return Err("legacy ownership claim is unreadable".into());
            }
            let mut unsettled = Vec::new();
            for (path, members) in &index.paths {
                let unsettled_member = members.claims.iter().any(|(handle, job)| !members.completions.get(handle).is_some_and(|completion| completion.job == *job));
                if unsettled_member {
                    unsettled.push(PathBuf::from(path));
                }
            }
            unsettled
        };
        // A standing process record blocks even if its claim is absent or a completion exists.
        // Only reconciliation may remove it after proving all persisted writers dead. Only this top-level listing runs under the guard.
        let _transaction = self.transaction()?;
        let entries = match std::fs::read_dir(&self.directory) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(unsettled),
            Err(error) => return Err(format!("legacy ownership census: {error}")),
        };
        for entry in entries {
            let entry = entry.map_err(|error| format!("legacy ownership census: {error}"))?;
            if entry.file_name() == "claims" || entry.file_name() == "completed" {
                continue;
            }
            let record = entry.path();
            let meta = std::fs::symlink_metadata(&record).map_err(|error| format!("legacy ownership record: {error}"))?;
            if super::snapshot_paths::is_link(&meta) || !meta.is_dir() {
                return Err("invalid legacy ownership record".into());
            }
            let lease: Value = serde_json::from_slice(&std::fs::read(record.join("lease.json")).map_err(|error| format!("legacy ownership record: {error}"))?)
                .map_err(|error| format!("legacy ownership record: {error}"))?;
            let Some((path, _, _)) = record_fields(&lease) else {
                return Err("legacy ownership record has no path, job or handle".into());
            };
            unsettled.push(PathBuf::from(path));
        }
        unsettled.sort();
        unsettled.dedup();
        Ok(unsettled)
    }

    // Whether the tree recorded for `job` is provably gone: a reboot since it was recorded proves it on every platform (GB-55); otherwise the platform's scan.
    fn tree_gone(&self, job: &str, recorded: Recorded) -> Result<bool, String> {
        if let Some(proof) = tree_proof_from_reboot(&recorded, (self.boot)()) {
            return Ok(proof);
        }
        (self.scan)(job, recorded)
    }

    fn with_scan(external: &Path, reaper: super::service::Reaper, scan: SurvivorScanner) -> Self {
        Self {
            records: Mutex::new(()),
            directory: external.join("snapshot-leases"),
            guard_directory: external.join("snapshot-lease-guards"),
            legacy_predecessor: Mutex::new(LegacyPredecessor::None),
            handover_path: None,
            reaper,
            scan,
            boot: Arc::new(rustright_process::boot_identity),
            last_retained: Mutex::new(Vec::new()),
            index: Mutex::new(LeaseIndex::default()),
            temps_swept_at: Mutex::new(None),
        }
    }

    // Reads the whole index again from disk when it was last loaded more than [`INDEX_RESYNC`] ago (or never), without holding the index
    // lock while it reads: maintenance work on the bounded blocking pool (`reconcile_leases`), so a status request never pays for the
    // history (audit R04). Writes noted while it reads are kept in a journal and replayed onto the fresh index before it is swapped in. A
    // read that fails keeps the current index and is tried again on the next pass.
    pub(super) fn resync_index_if_due(&self) {
        {
            let mut index = self.index.lock().unwrap_or_else(PoisonError::into_inner);
            if index.journal.is_some() || index.loaded_at.is_some_and(|at| at.elapsed() < INDEX_RESYNC) {
                return;
            }
            index.journal = Some(Vec::new());
        }
        // Clears the journal if the read panics, so a later pass can resync and the journal does not grow without end.
        struct ClearJournal<'a>(&'a Mutex<LeaseIndex>, bool);
        impl Drop for ClearJournal<'_> {
            fn drop(&mut self) {
                if !self.1 {
                    self.0.lock().unwrap_or_else(PoisonError::into_inner).journal = None;
                }
            }
        }
        let mut guard = ClearJournal(&self.index, false);
        let loaded = load_index(&self.directory);
        guard.1 = true;
        let mut index = self.index.lock().unwrap_or_else(PoisonError::into_inner);
        let journal = index.journal.take().unwrap_or_default();
        let Some((paths, unreadable_claim)) = loaded else { return };
        index.paths = paths;
        index.unreadable_claim = unreadable_claim;
        index.loaded_at = Some(std::time::Instant::now());
        for note in journal {
            match note {
                Note::Completion(path, handle, job, spawned, refused) => index.note_completion(&path, &handle, &job, spawned, refused.as_deref()),
            }
        }
    }

    // Removes stale publish temps from `claims` and `completed` when no sweep ran within [`INDEX_RESYNC`]. Maintenance work on the
    // bounded blocking pool (`reconcile_leases`): a sweep lists both whole directories, so admission never runs it (audit R04).
    pub(super) fn sweep_temps_if_due(&self) {
        let mut swept_at = self.temps_swept_at.lock().unwrap_or_else(PoisonError::into_inner);
        if swept_at.is_none_or(|at| at.elapsed() >= INDEX_RESYNC) {
            remove_stale_temps(&self.directory.join("claims"));
            remove_stale_temps(&self.directory.join("completed"));
            *swept_at = Some(std::time::Instant::now());
        }
    }

    // GB-55: judges every lease record no live lease holds (left by a crash, a restart, a failed completion) and completes the ones
    // whose tree is proven gone. Idempotent: a completion already published is recognised, a record is removed only after its completion is
    // durable, and anything unproven stays exactly as it is.
    //
    // Proof per record: no process recorded and no admission or analysis child (the START gate holds a program until its identity is
    // recorded, so nothing ran) completes `spawned: false`; a recorded process completes `spawned: true` only when the reaper
    // confirms the root gone and the survivor scan proves the rest of the tree gone. A missing or unreadable record, an unconfirmed
    // admission, an unreaped root, an incomplete scan or a survivor are retained with their reason; record absence alone proves nothing.
    pub(super) fn reconcile_orphans(&self, cancel: &super::blocking::Cancel, never_spawned: &dyn Fn(&str) -> bool) -> Reconciled {
        let _transaction = match self.transaction() {
            Ok(guard) => guard,
            Err(reason) => return Reconciled { retained: vec![("*".into(), reason)], ..Reconciled::default() },
        };
        let _records = self.records.lock().unwrap_or_else(PoisonError::into_inner);
        let mut report = Reconciled::default();
        if !self.legacy_may_be_live() {
            self.complete_unspawned_claims(never_spawned, &mut report);
        }
        let Ok(entries) = std::fs::read_dir(&self.directory) else {
            return report;
        };
        for entry in entries.flatten() {
            if cancel.is_set() {
                report.retained.push(("*".into(), "reconciliation was cancelled".into()));
                break;
            }
            let name = entry.file_name();
            if name == "claims" || name == "completed" {
                continue;
            }
            let record = entry.path();
            let label = name.to_string_lossy().into_owned();
            let Ok(Some(_member)) = self.member_guard(&label) else {
                report.retained.push((label, "snapshot member is held or its guard is unreadable".into()));
                continue;
            };
            match self.reconcile_record(&record) {
                Ok(Some(handle)) if handle.is_empty() => report.changed = true,
                Ok(Some(handle)) => report.completed.push(handle),
                Ok(None) => {}
                Err(reason) => report.retained.push((label, reason)),
            }
        }
        report.retained.sort();
        let mut last = self.last_retained.lock().unwrap_or_else(PoisonError::into_inner);
        report.changed = report.changed || *last != report.retained || !report.completed.is_empty();
        last.clone_from(&report.retained);
        report
    }

    // A claim with no completion and no lease record, held by no live lease, whose job was refused at admission (`never_spawned`, its
    // receipt a pre-execution rejection): a job refused on its re-admission after a restart, before refusals completed their own claims.
    // A start whose outcome is unknown (`start_refused(false)`) also leaves a claim with no record, but its job is never a rejection, so
    // it stays UNKNOWN. Only a complete index is judged; the caller holds `records` while checking records &
    // creating the next one.
    fn complete_unspawned_claims(&self, never_spawned: &dyn Fn(&str) -> bool, report: &mut Reconciled) {
        let candidates: Vec<(PathBuf, String, String)> = {
            let index = self.index.lock().unwrap_or_else(PoisonError::into_inner);
            if !index.complete() {
                return;
            }
            index
                .paths
                .iter()
                .flat_map(|(path, members)| {
                    members.claims.iter().filter(|(handle, _)| !members.completions.contains_key(*handle)).filter_map(move |(handle, job)| Some((PathBuf::from(path), handle.clone(), job.clone()?)))
                })
                .collect()
        };
        for (path, handle, job) in candidates {
            let Ok(Some(_member)) = self.member_guard(&member_key(&path, &handle)) else { continue };
            if self.directory.join(member_key(&path, &handle)).exists() || !never_spawned(&job) {
                continue;
            }
            match self.publish_completion(&path, &handle, &job, Some(false)) {
                Ok(()) => report.completed.push(handle),
                Err(reason) => report.retained.push((handle, reason)),
            }
        }
    }

    // One record of [`LegacyOwners::reconcile_orphans`]: `Ok(Some(handle))` completed now, `Ok(None)` skipped (held live), `Err` retained.
    fn reconcile_record(&self, record: &Path) -> Result<Option<String>, String> {
        let meta = std::fs::symlink_metadata(record).map_err(|e| format!("lease record: {e}"))?;
        if super::snapshot_paths::is_link(&meta) || !meta.is_dir() {
            return Err("invalid snapshot lease record".into());
        }
        if !record.join("child-lease-owner.json").is_file() && self.legacy_may_be_live() {
            return Err("snapshot lease may still belong to the previous broker".into());
        }
        // A record directory holding nothing but the temp of an unfinished lease.json: the crash came before the lease was published, which
        // precedes every claim and every process, so nothing ever ran under it. It is retired; anything else unreadable is retained.
        if self.retire_partial_record(record)? {
            return Ok(Some(String::new()));
        }
        let lease: Value =
            serde_json::from_slice(&std::fs::read(record.join("lease.json")).map_err(|e| format!("unreadable snapshot lease: {e}"))?).map_err(|e| format!("invalid snapshot lease: {e}"))?;
        let Some((path, job, handle)) = record_fields(&lease) else {
            return Err("snapshot lease has no path, job or handle".into());
        };
        let path_buf = PathBuf::from(path);

        let mut recorded_process = false;
        let prior_boot = start_attempt_proof(record, (self.boot)())?;
        for member in std::fs::read_dir(record).map_err(|e| format!("snapshot lease members: {e}"))? {
            let member = member.map_err(|e| e.to_string())?;
            let member = member.file_name();
            let member = member.to_string_lossy();
            if member == "start-attempt.json" {
                continue;
            }
            if member == "admission-process.json" || (member.starts_with("child-") && member != "child-lease-owner.json") {
                return Err("snapshot lease has unconfirmed admission work".into());
            }
            recorded_process |= member == "process.json";
        }
        let spawned = if recorded_process {
            let recorded: Recorded = serde_json::from_slice(&std::fs::read(record.join("process.json")).map_err(|e| format!("snapshot process record: {e}"))?)
                .map_err(|e| format!("invalid snapshot process identity: {e}"))?;
            let recorded_boot_gone = tree_proof_from_reboot(&recorded, (self.boot)()) == Some(true);
            if !recorded_boot_gone && (self.reaper)(&recorded.identity) != rustright_core::ReapState::Reaped {
                return Err("the recorded process is not confirmed reaped".into());
            }
            match if recorded_boot_gone { Ok(true) } else { self.tree_gone(job, recorded) } {
                Ok(true) => {}
                Ok(false) => return Err("a descendant of the recorded process survives".into()),
                Err(reason) => return Err(format!("the survivor scan is incomplete: {reason}")),
            }
            Some(true)
        } else {
            if prior_boot {
                None
            } else {
                Some(false)
            }
        };
        self.publish_completion(&path_buf, handle, job, spawned)?;
        std::fs::remove_dir_all(record).map_err(|e| format!("remove reconciled snapshot lease record {}: {e}", record.display()))?;
        sync_directory(&self.directory).map_err(|e| format!("persist snapshot lease directory: {e}"))?;
        Ok(Some(handle.to_owned()))
    }

    // Retires a record directory that holds nothing but the temp of an unfinished `lease.json`: the crash came before the lease was
    // published, which precedes every claim and every process, so nothing ran under it. `Ok(false)` for anything else (a published lease,
    // any other member, a link): such a record is judged, never retired here. The caller holds `records`.
    fn retire_partial_record(&self, record: &Path) -> Result<bool, String> {
        let meta = std::fs::symlink_metadata(record).map_err(|e| format!("lease record: {e}"))?;
        if super::snapshot_paths::is_link(&meta) || !meta.is_dir() || record.join("lease.json").exists() {
            return Ok(false);
        }
        if !record.join("child-lease-owner.json").is_file() && self.legacy_may_be_live() {
            return Ok(false);
        }
        let only_temps = std::fs::read_dir(record).map_err(|e| format!("snapshot lease members: {e}"))?.flatten().all(|entry| {
            let name = entry.file_name();
            let name = name.to_string_lossy();
            name == "child-lease-owner.json" || (name.starts_with(".lease.json.") && name.ends_with(".tmp")) || (name.starts_with(".child-lease-owner.json.") && name.ends_with(".tmp"))
        });
        if !only_temps {
            return Ok(false);
        }
        std::fs::remove_dir_all(record).map_err(|e| format!("remove empty snapshot lease record {}: {e}", record.display()))?;
        sync_directory(&self.directory).map_err(|e| format!("persist snapshot lease directory: {e}"))?;
        Ok(true)
    }

    // Publishes the durable completion of (`path`, `handle`) and notes it in the index; a completion this same job already published is
    // recognised and made durable. The lease record is removed by the caller, only after this returns.
    fn publish_completion(&self, path: &Path, handle: &str, job: &str, spawned: Option<bool>) -> Result<(), String> {
        let completed = self.directory.join("completed");
        std::fs::create_dir_all(&completed).map_err(|e| format!("snapshot completion directory: {e}"))?;
        let completion = completed.join(completion_key(path, handle));
        let body = serde_json::json!({"schema": "rustright.snapshot-reaped.v1", "path": path, "handle": handle, "job": job, "spawned": spawned}).to_string();
        match publish_new(&completion, body.as_bytes()) {
            Ok(()) => {}
            Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists && completion_names(&completion, path, handle, job) => {
                sync_directory(&completed).map_err(|e| format!("persist snapshot completion directory {}: {e}", completion.display()))?;
            }
            Err(error) => return Err(format!("write snapshot completion {}: {error}", completion.display())),
        }
        self.index.lock().unwrap_or_else(PoisonError::into_inner).note_completion(path, handle, job, spawned, None);
        Ok(())
    }
}

fn sync_directory(path: &Path) -> std::io::Result<()> {
    #[cfg(unix)]
    {
        rustright_core::fs::durable_sync(&std::fs::File::open(path)?)
    }
    #[cfg(not(unix))]
    {
        let _ = path;
        Ok(())
    }
}

#[derive(Clone, serde::Deserialize)]
#[serde(deny_unknown_fields)]
struct Completion {
    schema: String,
    path: String,
    handle: String,
    // The job that held the lease; absent in a record written before resume existed, which never matches a resume.
    #[serde(default)]
    job: Option<String>,
    // False when nothing ever ran under the lease (refused after admission, or before it: `record_refused`). Absent in older records.
    #[serde(default)]
    #[allow(dead_code)]
    spawned: Option<bool>,
    // The refusal code, for a handle refused before its lease was acquired (`record_refused`).
    #[serde(default)]
    #[allow(dead_code)]
    refused: Option<String>,
}

/// The snapshot path, job and handle a standing lease record names: the fields every record is published with. A record without all
/// three cannot be assigned to a submission, so reconciliation retains it and status settles nothing while it stands (audit R03).
fn record_fields(record: &Value) -> Option<(&str, &str, &str)> {
    Some((record["path"].as_str()?, record["job"].as_str()?, record["handle"].as_str()?))
}

/// Publishes `bytes` at `final_path` atomically and without clobbering: a temp file `.<name>.<pid>.<nanos>.tmp` in the same
/// directory is written and synced, hard-linked to `final_path` (fails `AlreadyExists` if that exists, on Unix and NTFS), the
/// temp is removed, and the directory is synced. A crash or error at any stage leaves at most a temp, never a partial
/// `final_path`; an error after the link leaves the complete `final_path`, which a retry recognises (`AlreadyExists` with its own
/// content). An `AlreadyExists` error is returned only when `final_path` exists; a temp-creation clash is reported as another kind.
fn publish_new(final_path: &Path, bytes: &[u8]) -> std::io::Result<()> {
    let parent = final_path.parent().ok_or_else(|| std::io::Error::new(std::io::ErrorKind::InvalidInput, "publish path has no parent directory"))?;
    let name = final_path.file_name().ok_or_else(|| std::io::Error::new(std::io::ErrorKind::InvalidInput, "publish path has no file name"))?.to_string_lossy();
    let nanos = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |d| d.as_nanos());
    let temp = parent.join(format!(".{name}.{}.{nanos}.tmp", std::process::id()));
    {
        let mut file = std::fs::OpenOptions::new().write(true).create_new(true).open(&temp).map_err(|e| std::io::Error::other(format!("temp {}: {e}", temp.display())))?;
        let written = file.write_all(bytes).and_then(|()| rustright_core::fs::durable_sync(&file));
        if let Err(error) = written {
            drop(file);
            let _ = std::fs::remove_file(&temp);
            return Err(error);
        }
    }
    let linked = std::fs::hard_link(&temp, final_path);
    let _ = std::fs::remove_file(&temp);
    linked?;
    sync_directory(parent)
}

/// `name` is exactly a temp of `publish_new` for a completion key or claim: `.<64 lowercase hex>.<pid>.<nanos>.tmp`. Its pid.
fn temp_pid(name: &str) -> Option<u32> {
    let mut parts = name.strip_prefix('.')?.strip_suffix(".tmp")?.split('.');
    let (key, pid, nanos) = (parts.next()?, parts.next()?, parts.next()?);
    let digits = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
    if parts.next().is_some() || key.len() != 64 || !key.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f')) || !digits(pid) || !digits(nanos) {
        return None;
    }
    pid.parse().ok()
}

/// Best-effort removal of leftover `publish_new` temps in `dir` (the claims and completed directories), called under the
/// lease lock. Only a regular file whose name is exactly a temp of that format goes, and only one idle for an hour or one this
/// process left more than a minute ago (`OWN_TEMP_GRACE`). A completion is published WITHOUT the lease lock (`complete_now_inner`), so a
/// fresh temp of this process may be in flight on another thread: removing it made that thread's `hard_link` fail with ENOENT, the
/// lease completion fail, and the snapshot stay "leased by an unreaped process" for every later admission (Mac, 2026-11-03 14:38Z).
fn remove_stale_temps(dir: &Path) {
    // A publish takes milliseconds; a minute is far past any in-flight one and still clears what a crashed attempt left.
    const OWN_TEMP_GRACE: std::time::Duration = std::time::Duration::from_secs(60);
    let Ok(entries) = std::fs::read_dir(dir) else {
        return;
    };
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(pid) = name.to_str().and_then(temp_pid) else {
            continue;
        };
        let file = entry.path();
        let Ok(meta) = std::fs::symlink_metadata(&file) else {
            continue;
        };
        if super::snapshot_paths::is_link(&meta) || !meta.is_file() {
            continue;
        }
        let age = meta.modified().ok().and_then(|m| m.elapsed().ok());
        let idle = age.is_some_and(|age| age >= std::time::Duration::from_secs(3600));
        let own_and_old = pid == std::process::id() && age.is_some_and(|age| age >= OWN_TEMP_GRACE);
        if own_and_old || idle {
            let _ = std::fs::remove_file(&file);
        }
    }
}

/// The completion at `file` is a valid reaped record of `handle` on `path` written by exactly `job`.
fn completion_names(file: &Path, path: &Path, handle: &str, job: &str) -> bool {
    std::fs::read(file)
        .ok()
        .and_then(|bytes| serde_json::from_slice::<Completion>(&bytes).ok())
        .is_some_and(|c| c.schema == "rustright.snapshot-reaped.v1" && c.path == path.to_string_lossy() && c.handle == handle && c.job.as_deref() == Some(job))
}

fn completion_key(path: &Path, handle: &str) -> String {
    hex::encode(Sha256::digest(serde_json::to_vec(&(path.to_string_lossy().as_ref(), handle)).unwrap_or_default()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    fn table(root: &Path) -> LegacyOwners {
        LegacyOwners::with_scan(root, Arc::new(|_| rustright_core::ReapState::Reaped), Arc::new(|_, _| Ok(false)))
    }
    fn save(path: &Path, value: Value) {
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, serde_json::to_vec(&value).unwrap()).unwrap();
    }
    #[test]
    fn standing_old_record_blocks_even_without_claim_or_with_completion() {
        let dir = tempfile::tempdir().unwrap();
        let owners = table(dir.path());
        let snapshot = dir.path().join("snapshot");
        let record = owners.directory.join(member_key(&snapshot, "handle"));
        save(&record.join("lease.json"), json!({"path":snapshot,"job":"job","handle":"handle"}));
        assert_eq!(owners.unsettled_paths().unwrap(), vec![snapshot.clone()]);
        owners.publish_completion(&snapshot, "handle", "job", Some(true)).unwrap();
        assert_eq!(owners.unsettled_paths().unwrap(), vec![snapshot]);
    }
    #[test]
    fn unsettled_paths_read_the_index_not_the_history() {
        let dir = tempfile::tempdir().unwrap();
        let owners = table(dir.path());
        let snapshot = dir.path().join("snapshot");
        save(&owners.directory.join("claims").join("c1"), json!({"path":snapshot,"handle":"handle","job":"job"}));
        assert_eq!(owners.unsettled_paths().unwrap(), vec![snapshot.clone()]);
        owners.publish_completion(&snapshot, "handle", "job", Some(true)).unwrap();
        // The disk history is gone, so only the index (updated by the write) can answer.
        std::fs::remove_dir_all(owners.directory.join("claims")).unwrap();
        std::fs::remove_dir_all(owners.directory.join("completed")).unwrap();
        assert_eq!(owners.unsettled_paths().unwrap(), Vec::<PathBuf>::new());
        // While maintenance is loading, a status fails closed.
        let loading = table(dir.path());
        loading.index.lock().unwrap().journal = Some(Vec::new());
        assert!(loading.unsettled_paths().is_err());
    }
    #[test]
    fn unreadable_standing_record_never_proves_snapshot_idle() {
        let dir = tempfile::tempdir().unwrap();
        let owners = table(dir.path());
        std::fs::create_dir_all(owners.directory.join("broken")).unwrap();
        assert!(owners.unsettled_paths().is_err());
    }
    #[test]
    fn unknown_start_attempt_and_live_predecessor_remain_unsettled() {
        let dir = tempfile::tempdir().unwrap();
        let owners = table(dir.path());
        let record = owners.directory.join("record");
        save(&record.join("start-attempt.json"), json!({"id":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0],"bootId":42}));
        assert!(start_attempt_proof(&record, Some(42)).is_err());
        assert_eq!(start_attempt_proof(&record, Some(43)), Ok(true));
        *owners.legacy_predecessor.lock().unwrap() = LegacyPredecessor::Known(rustright_process::process_identity(std::process::id()));
        assert!(owners.unsettled_paths().is_err());
    }
    #[test]
    fn reboot_and_dead_job_owner_are_positive_proof_only() {
        use rustright_core::ProcessIdentity;
        use rustright_process::IdentityState;
        let identity = ProcessIdentity { pid: 42, start_time_ms: Some(1), native: None };
        let owner = ProcessIdentity { pid: 43, start_time_ms: Some(2), native: None };
        let recorded = Recorded { identity, owner_broker: Some(owner), kill_on_close: true, boot: Some(1), job_coalition: None, start_attempt: None };
        assert_eq!(tree_proof_from_reboot(&recorded, Some(2)), Some(true));
        assert_eq!(tree_proof_from_reboot(&recorded, None), None);
        for state in [IdentityState::Same, IdentityState::Unverifiable] {
            assert!(tree_proof_from_job_close(&recorded, identity, &|_| state).is_err());
        }
        for state in [IdentityState::Gone, IdentityState::Reused] {
            assert_eq!(tree_proof_from_job_close(&recorded, identity, &|_| state), Ok(true));
        }
    }
}
