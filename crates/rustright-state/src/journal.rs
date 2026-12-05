//! Durable request journal (issue #102). Every root request the broker accepts is written to
//! `<base>/queued/<id>.json` before the client is told it was accepted, and removed only after the job's
//! terminal receipt is written. A broker that dies, or is stopped for a runtime cutover, therefore loses
//! nothing: the next broker re-admits every record that has no receipt, under the same id, in the original
//! order. The record holds the request exactly as it arrived (minus the registry credential, which is never
//! written), so the observed and declared test environments are on disk for the job's life and are gone with
//! the record.
//!
//! The module is storage only: it does not interpret the request. The broker owns what a record means.
//!
//! * Writes are atomic and owner-only (`fsops::write_json`).
//! * A file that is not valid JSON, names another id than its file, or carries an unknown schema version is
//!   moved to `queued/quarantine/` with the reason as its extension and never read again; nothing is deleted.
//! * `override` is the one field written after admission by someone other than the broker's own lifecycle: an
//!   owner's queue promotion. It is rewritten atomically by [`ThinState::journal_set_override`] and read back
//!   at re-admission.

use crate::fsops::{self, io_err};
use crate::lifecycle::receipt_id;
use crate::ThinState;
use rustright_core::RkResult;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::path::{Path, PathBuf};
use std::sync::atomic::Ordering;

/// Schema version of a journal record.
pub const JOURNAL_SCHEMA_VERSION: u32 = 1;
/// Directory under the state base that holds the records.
pub const JOURNAL_DIR: &str = "queued";
const QUARANTINE_DIR: &str = "quarantine";

/// Whether running a request twice is safe. A non-idempotent request (`cargo run`, `install`, `publish`,
/// `login`) is never re-run by recovery: after a crash that started it, it gets an INTERRUPTED receipt.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Idempotency {
    Idempotent,
    NonIdempotent,
}

/// An owner's promotion of a queued request. `tier` and `priority` replace what admission computed, until
/// `until` (an ISO instant) passes; without `until` they hold for the life of the record.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PriorityOverride {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tier: Option<u8>,
    /// Wire priority (`FIRST`, `SECOND`, `INTERACTIVE`, `INSTALLER`, `BATCH`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    /// Who promoted it.
    pub by: String,
    /// When (ISO instant).
    pub at: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub until: Option<String>,
}

impl PriorityOverride {
    /// Whether the promotion still applies at `now_ms`. An unparseable `until` never expires (fails towards
    /// the owner's intent, which a later rewrite can clear).
    pub fn is_active(&self, now_ms: u64) -> bool {
        match self.until.as_deref().and_then(crate::time::ms_from_iso) {
            Some(until) => now_ms < until,
            None => true,
        }
    }
}

/// What the test run cap decided, as the live receipt's `testRun` needs it (Unix ms). Recovery rebuilds that block from
/// this, never from the current config.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TestRunCapMark {
    pub cap_ms: u64,
    pub run_started_at_ms: u64,
    pub capped_at_ms: u64,
}

/// Interface item 22: the old broker that finishes this job during a handover. Written by that broker, under its own process identity, when
/// it judges the job near completion; the new broker re-admits every record except one whose owner is still the live process this names.
/// An owner that is gone (or reused) leaves the record to be read as after a crash.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FinishingOwner {
    /// The old broker process, kernel identity included when it could be read.
    pub process: rustright_core::ProcessIdentity,
    /// When the old broker marked it (Unix ms, its clock).
    pub marked_at_ms: u64,
}

/// One accepted root request.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct JournalRecord {
    pub schema_version: u32,
    /// The request id, also the file name.
    pub id: String,
    /// Admission order. Re-admission replays records by this, then by `submitted_at_ms`, then by id.
    pub seq: u64,
    /// When the broker accepted it (Unix ms); a resumed job keeps its original queue time.
    pub submitted_at_ms: u64,
    /// Wire priority admission computed.
    pub priority: String,
    /// Tier admission computed (`scheduler.priorityTiers`), when the repository has one.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tier: Option<u8>,
    /// An owner's promotion; see [`PriorityOverride`].
    #[serde(default, skip_serializing_if = "Option::is_none", rename = "override")]
    pub priority_override: Option<PriorityOverride>,
    pub idempotency: Idempotency,
    /// What the job runs, for receipts and listings that need no replay (credentials redacted).
    pub command: String,
    /// The caller's workspace.
    pub workspace: String,
    /// The submitter stays attached (`MANAGED_AGENT`), as opposed to a fire-and-forget `SUBMIT`.
    pub watch_after: bool,
    /// The process was (about to be) started. Written before the spawn for a non-idempotent request, which
    /// is what makes a crash after that point INTERRUPTED rather than re-run.
    #[serde(default)]
    pub started: bool,
    /// The root process the request last ran as, kernel identity included, written once it is spawned and before it runs. A broker that
    /// restarts after a crash ends that tree before it re-admits or interrupts the request: a request that writes nothing (`metadata`,
    /// `fetch`) holds no active-index record, so without this its crashed predecessor's tree would outlive the crash. Absent in older
    /// records and before the first spawn.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub process: Option<rustright_core::ProcessIdentity>,
    /// Times recovery has re-admitted this record.
    #[serde(default)]
    pub resumes: u32,
    /// Times a cutover stopped the job with `DRAIN` and left it for the next broker.
    #[serde(default)]
    pub drain_stops: u32,
    /// Times a higher-priority job preempted it; it went back in the queue each time (rustright#128).
    #[serde(default)]
    pub preemptions: u32,
    /// Set in memory only, on the record a preemption re-admits: that re-run is not a broker restart, so it does not
    /// count toward `resumes` (rustright#128).
    #[serde(skip)]
    pub requeued_after_preemption: bool,
    /// The request carried a registry credential that was not written, so it cannot be re-run.
    #[serde(default)]
    pub credential_not_journaled: bool,
    /// The request carried test-environment values, which are never written (rustright#116): it cannot be re-run
    /// as asked, so recovery ends it INTERRUPTED instead of running the tests without them.
    #[serde(default)]
    pub test_env_not_journaled: bool,
    /// ADR-0002 (Sage C8): the test run cap stopped this `cargo test` root, written before the cancel. Recovery ends
    /// such a record with its cap receipt and never re-runs it, should the broker die before that receipt. Absent in
    /// older records, which read as not capped; no schema change, so an older broker ignores it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub test_run_cap: Option<TestRunCapMark>,
    /// Interface item 22: set by the old broker of a handover for a job it finishes itself. Absent in older records, which read as none.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub finishing_owner: Option<FinishingOwner>,
    /// The `ManagedAgentRequest`, as the client sent it, without `credentialStdin` or `testEnvironment`.
    pub request: Value,
}

impl JournalRecord {
    /// Removes `credentialStdin` from a serialised request and reports whether there was one.
    pub fn strip_credential(request: &mut Value) -> bool {
        request.as_object_mut().and_then(|map| map.remove("credentialStdin")).is_some_and(|value| !value.is_null())
    }

    /// Removes `testEnvironment` (the caller's values for forwarded test variables) from a serialised request
    /// and reports whether it held any.
    pub fn strip_test_environment(request: &mut Value) -> bool {
        request.as_object_mut().and_then(|map| map.remove("testEnvironment")).is_some_and(|value| value.as_object().is_some_and(|map| !map.is_empty()))
    }
}

/// Records found by [`ThinState::journal_list`], in replay order, and the files set aside.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct JournalListing {
    pub records: Vec<JournalRecord>,
    /// `(quarantined path, reason)` for each file moved aside by this call.
    pub quarantined: Vec<(PathBuf, String)>,
    /// `(path, error)` for each record that could not be read this time. It stays where it is for the next pass.
    pub unreadable: Vec<(PathBuf, String)>,
}

impl ThinState {
    /// `<base>/queued`.
    pub fn journal_dir(&self) -> PathBuf {
        self.paths().queued
    }

    fn journal_path(&self, id: &str) -> RkResult<PathBuf> {
        Ok(self.journal_dir().join(format!("{}.json", receipt_id(id)?)))
    }

    /// The next admission sequence number: one more than every number issued or found on disk.
    pub fn journal_next_seq(&self) -> u64 {
        self.journal_seq.fetch_add(1, Ordering::SeqCst) + 1
    }

    /// Moves the sequence counter past the records already on disk. Called once when the state opens.
    pub(crate) fn journal_seed_seq(&self) {
        let Ok(entries) = std::fs::read_dir(self.journal_dir()) else { return };
        let mut highest = 0u64;
        for entry in entries.flatten() {
            if !entry.path().extension().is_some_and(|extension| extension == "json") {
                continue;
            }
            if let Ok(Some(value)) = fsops::read_json::<Value>(&entry.path()) {
                highest = highest.max(value.get("seq").and_then(Value::as_u64).unwrap_or(0));
            }
        }
        self.journal_seq.fetch_max(highest, Ordering::SeqCst);
    }

    /// Writes (or replaces) the record for `record.id`, atomically and owner-only.
    pub fn journal_write(&self, record: &JournalRecord) -> RkResult<()> {
        let path = self.journal_path(&record.id)?;
        let _guard = self.journal_lock.lock().unwrap_or_else(|e| e.into_inner());
        fsops::write_json(&path, record)
    }

    /// The record for `id`, if there is one. A record that cannot be read is an error naming the file.
    pub fn journal_read(&self, id: &str) -> RkResult<Option<JournalRecord>> {
        let path = self.journal_path(id)?;
        fsops::read_json(&path)
    }

    /// Deletes the record for `id`. `Ok(false)` when there was none.
    pub fn journal_remove(&self, id: &str) -> RkResult<bool> {
        let path = self.journal_path(id)?;
        let _guard = self.journal_lock.lock().unwrap_or_else(|e| e.into_inner());
        match std::fs::remove_file(&path) {
            Ok(()) => Ok(true),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(false),
            Err(error) => Err(io_err(&path, error)),
        }
    }

    /// Read-modify-write one record under the journal lock. `Ok(None)` when there is no record.
    pub fn journal_update(&self, id: &str, change: impl FnOnce(&mut JournalRecord)) -> RkResult<Option<JournalRecord>> {
        let path = self.journal_path(id)?;
        let _guard = self.journal_lock.lock().unwrap_or_else(|e| e.into_inner());
        let Some(mut record) = fsops::read_json::<JournalRecord>(&path)? else { return Ok(None) };
        change(&mut record);
        fsops::write_json(&path, &record)?;
        Ok(Some(record))
    }

    /// Sets (`Some`) or clears (`None`) the priority override of a queued request, atomically. Returns whether
    /// the record exists. Re-admission reads the override; a job already running is not affected by it.
    pub fn journal_set_override(&self, id: &str, value: Option<PriorityOverride>) -> RkResult<bool> {
        Ok(self.journal_update(id, |record| record.priority_override = value)?.is_some())
    }

    /// `<base>/queue-promotions.json`: the owner's standing promotions by repository (`owner/name`, lowercase), #103.
    fn promotions_path(&self) -> PathBuf {
        self.paths().base.join("queue-promotions.json")
    }

    /// The owner's standing repository promotions, expired ones included (the caller compares `until`).
    pub fn repo_promotions(&self) -> RkResult<std::collections::BTreeMap<String, PriorityOverride>> {
        Ok(fsops::read_json(&self.promotions_path())?.unwrap_or_default())
    }

    /// Sets (`Some`) or clears (`None`) the promotion of one repository. Returns the promotions now in force.
    pub fn set_repo_promotion(&self, repository: &str, value: Option<PriorityOverride>) -> RkResult<std::collections::BTreeMap<String, PriorityOverride>> {
        let _guard = self.journal_lock.lock().unwrap_or_else(|e| e.into_inner());
        let mut all = self.repo_promotions()?;
        match value {
            Some(value) => {
                all.insert(repository.to_ascii_lowercase(), value);
            }
            None => {
                all.remove(&repository.to_ascii_lowercase());
            }
        }
        fsops::write_json(&self.promotions_path(), &all)?;
        Ok(all)
    }

    /// The records that name a finishing owner (interface item 22), by id, read without quarantining or changing anything: an unreadable or
    /// foreign file is skipped here and left for [`ThinState::journal_list`]. A new broker asks this before its first recovery, to know which active
    /// roots belong to a live old broker.
    pub fn journal_finishing_owners(&self) -> Vec<(String, FinishingOwner)> {
        let Ok(entries) = std::fs::read_dir(self.journal_dir()) else { return Vec::new() };
        let mut found = Vec::new();
        for entry in entries.flatten() {
            let path = entry.path();
            if !path.extension().is_some_and(|extension| extension == "json") {
                continue;
            }
            let Ok(Some(value)) = fsops::read_json::<Value>(&path) else { continue };
            let (Some(id), Some(owner)) = (value.get("id").and_then(Value::as_str), value.get("finishingOwner")) else { continue };
            if let Ok(owner) = serde_json::from_value::<FinishingOwner>(owner.clone()) {
                found.push((id.to_owned(), owner));
            }
        }
        found.sort_by(|a, b| a.0.cmp(&b.0));
        found
    }

    /// Every record in replay order. Files that cannot be used are moved to `queued/quarantine/` and reported.
    pub fn journal_list(&self) -> RkResult<JournalListing> {
        let dir = self.journal_dir();
        let entries = match std::fs::read_dir(&dir) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(JournalListing::default()),
            Err(error) => return Err(io_err(&dir, error)),
        };
        let _guard = self.journal_lock.lock().unwrap_or_else(|e| e.into_inner());
        let mut listing = JournalListing::default();
        for entry in entries.flatten() {
            let path = entry.path();
            if !entry.file_type().is_ok_and(|kind| kind.is_file()) || !path.extension().is_some_and(|extension| extension == "json") {
                continue;
            }
            let stem = path.file_stem().and_then(|stem| stem.to_str()).unwrap_or_default().to_owned();
            let bytes = match std::fs::read(&path) {
                Ok(bytes) => bytes,
                Err(error) => {
                    // Unreadable now is not corrupt: leave it for the next pass.
                    listing.unreadable.push((path.clone(), error.to_string()));
                    continue;
                }
            };
            let value: Value = match serde_json::from_slice(&bytes) {
                Ok(value) => value,
                Err(_) => {
                    listing.quarantined.extend(quarantine(&dir, &path, "corrupt"));
                    continue;
                }
            };
            if value.get("schemaVersion").and_then(Value::as_u64) != Some(u64::from(JOURNAL_SCHEMA_VERSION)) {
                listing.quarantined.extend(quarantine(&dir, &path, "unknown-schema"));
                continue;
            }
            match serde_json::from_value::<JournalRecord>(value) {
                Ok(record) if record.id == stem => listing.records.push(record),
                Ok(_) => listing.quarantined.extend(quarantine(&dir, &path, "id-mismatch")),
                Err(_) => listing.quarantined.extend(quarantine(&dir, &path, "corrupt")),
            }
        }
        listing.records.sort_by(|a, b| a.seq.cmp(&b.seq).then(a.submitted_at_ms.cmp(&b.submitted_at_ms)).then_with(|| a.id.cmp(&b.id)));
        Ok(listing)
    }
}

/// Moves `path` to `<dir>/quarantine/<name>.<reason>`. `None` when the move itself failed (the file stays).
fn quarantine(dir: &Path, path: &Path, reason: &str) -> Option<(PathBuf, String)> {
    let target_dir = dir.join(QUARANTINE_DIR);
    std::fs::create_dir_all(&target_dir).ok()?;
    let name = path.file_name()?.to_string_lossy().into_owned();
    // A second bad file of the same name must not overwrite the first.
    let mut target = target_dir.join(format!("{name}.{reason}"));
    let mut n = 1u32;
    while target.exists() {
        target = target_dir.join(format!("{name}.{reason}.{n}"));
        n += 1;
    }
    std::fs::rename(path, &target).ok()?;
    Some((target, reason.to_owned()))
}

/// Used by tests of other crates to build a record without repeating every field.
impl JournalRecord {
    pub fn new(id: impl Into<String>, seq: u64, submitted_at_ms: u64, request: Value) -> Self {
        Self {
            schema_version: JOURNAL_SCHEMA_VERSION,
            id: id.into(),
            seq,
            submitted_at_ms,
            priority: "BATCH".to_owned(),
            tier: None,
            priority_override: None,
            idempotency: Idempotency::Idempotent,
            command: String::new(),
            workspace: String::new(),
            watch_after: true,
            started: false,
            process: None,
            resumes: 0,
            drain_stops: 0,
            preemptions: 0,
            requeued_after_preemption: false,
            credential_not_journaled: false,
            test_env_not_journaled: false,
            test_run_cap: None,
            finishing_owner: None,
            request,
        }
    }
}
