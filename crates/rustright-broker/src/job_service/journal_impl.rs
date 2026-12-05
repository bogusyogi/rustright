//! The request journal as the job service uses it (issue #102). A child of `service` so it reaches `Inner`.
//!
//! Every accepted root stays journaled until its durable terminal receipt exists. Restart recovery ends
//! predecessor process trees by recorded identity, then writes INTERRUPTED (or the saved test-cap outcome).
//! No request is replayed: cancelled or interrupted work needs explicit resubmission under a new id.

use super::*;
use rustright_state::{Idempotency, JournalRecord, PriorityOverride, TestRunCapMark};
use std::collections::HashSet;
use std::time::Instant;

/// What recovery did with one journal record ([`Inner::recover_one`]).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum Recovered {
    /// Left unresolved: already live, predecessor death unproven, or durable state unavailable.
    Skipped,
    Interrupted,
    Stale,
    Capped,
}

/// The journal could not record a request; it is refused rather than accepted without durability.
pub(super) const RK_JOURNAL_UNAVAILABLE: &str = "RK_JOURNAL_UNAVAILABLE";
/// Legacy wire code for a journaled request whose terminal recovery is still pending.
pub(super) const RK_JOB_SUSPENDED: &str = "RK_JOB_SUSPENDED";
const RK_INTERRUPTED: &str = "RK_INTERRUPTED";
const RK_REQUEST_ID_INVALID: &str = "RK_REQUEST_ID_INVALID";
pub(super) const RK_REQUEST_ID_CONFLICT: &str = "RK_REQUEST_ID_CONFLICT";
/// How long a watched job whose last client left waits for a client to come back before it is cancelled. A bare `SUBMIT` is detached and
/// has no grace to run (`outlives_clients`).
pub const DEFAULT_DISCONNECT_GRACE_MS: u64 = 60_000;

/// The longest a gate-owned job (one bound to a gate's snapshot) outlives its last client (GB-52). A gate that was killed hard, or whose
/// process was terminated, never sends CANCEL; its job would otherwise keep the snapshot and its stage owner for the full grace (a configured one can
/// be long). A live gate reconnects within seconds (its reconnect backoff starts at 250 ms and tops out at 5 s), so 30 seconds loses nothing.
pub const GATE_DISCONNECT_GRACE_MS: u64 = 30_000;

/// The grace a job whose last client left gets: the configured one, capped at [`GATE_DISCONNECT_GRACE_MS`] for a gate-owned job. Zero stays zero
/// (cancel at once).
pub fn abandon_grace_ms(configured_ms: u64, gate_owned: bool) -> u64 {
    if gate_owned {
        configured_ms.min(GATE_DISCONNECT_GRACE_MS)
    } else {
        configured_ms
    }
}
/// Legacy configuration default retained for callers; shutdown cancels every job immediately.
pub const DEFAULT_NON_IDEMPOTENT_WAIT_MS: u64 = 10_000;

/// What the broker remembers about a journaled root beside its `Job`.
#[derive(Debug, Clone)]
pub(super) struct JobMeta {
    pub idempotency: Idempotency,
    /// The process was (about to be) started.
    pub started: bool,
    /// Passed the cutover gate: counts as running for `DRAIN_STATUS`.
    pub past_gate: bool,
    /// Historical restart count retained for old receipts; new roots never resume.
    pub resumes: u32,
    /// When the last attached client went away, while the abandon grace runs.
    pub last_detach: Option<Instant>,
    /// ADR-0002: the test run cap stopped it, and whether that verdict reached its journal record (`false`: a broker
    /// death before the receipt would lose its cap evidence). `None` until the cap acts.
    /// GB-74: the fingerprint of the request this id was admitted for (`request_fingerprint`), so a second request under the same id is judged against it.
    pub request_fingerprint: Option<String>,
}

#[derive(Default)]
pub(super) struct JournalState {
    metas: Mutex<HashMap<String, JobMeta>>,
    /// Startup workspace recovery & journal settlement proved no persisted owner remains. New root
    /// admission stays fenced until this is true; unresolved ownership requires reconciliation/restart.
    pub(super) recovered: std::sync::atomic::AtomicBool,
    /// Startup recovery finished and settled: no persisted owner of a predecessor remained. Once true, `recovered` can only be false because a
    /// job of this broker ended with its process tree unproven, which the re-read of pending reaps is allowed to end (`resolve_pending_reaps`).
    /// While false, the broker is closed for what startup found; startup recovery is run again on the periodic tick until it settles (GB-108).
    pub(super) startup_settled: std::sync::atomic::AtomicBool,
    /// The first pass of startup recovery has ended, settled or not. Only then may the periodic tick run it again.
    pub(super) startup_attempted: std::sync::atomic::AtomicBool,
    /// A repeat of startup recovery is running: one at a time.
    pub(super) startup_retrying: std::sync::atomic::AtomicBool,
    /// When a job of this broker closed admission (or when the first job waiting at its spawn found it closed), until it reopens. Every job
    /// waiting at its spawn waits until this instant plus the wait, not for a wait of its own: 150 queued rows behind one tree that stays
    /// unproven are refused within one wait in all, not one wait each (review of eb8df60, R6).
    pub(super) closed_since: Mutex<Option<std::time::Instant>>,
    /// Every normalization entry, including refused/delegated requests. A read-only census
    /// must detect an admission that starts and registers entirely between its samples.
    pub(super) admission_serial: AtomicU64,
}

// ---- durable admission intent (RA-15) ------------------------------------------------------------------------------------------

/// Journal id prefix of an admission intent: `queued/rk-admission-intent.<request id>.json`. A request id may not start with it
/// ([`supplied_request_id`]), so an intent can never be read back as a request record.
pub(super) const ADMISSION_INTENT_PREFIX: &str = "rk-admission-intent.";
/// Receipt reason of a request whose admission the previous broker did not finish and recovery refused (never replayed).
pub(super) const RK_ADMISSION_UNCERTAIN: &str = "RK_ADMISSION_UNCERTAIN";
const INTENT_STATE_INTENT: &str = "INTENT";
const INTENT_STATE_UNKNOWN: &str = "UNKNOWN";

/// The intent is written and normalisation (or its refusal) has not delivered a result yet.
const PHASE_NORMALISING: u8 = 0;
/// Normalisation returned; the request may be in the table or the journal but nobody concluded it.
const PHASE_PAST_NORMALISATION: u8 = 1;
/// `conclude` ran: the request is registered (record written), refused or joined, so the intent has nothing left to say.
const PHASE_CONCLUDED: u8 = 2;

/// The journal id of the intent for `request_id`. A long id is hashed so the name stays inside the journal's 200-character limit; the
/// record carries the real id.
pub(super) fn admission_intent_journal_id(request_id: &str) -> String {
    if request_id.len() + ADMISSION_INTENT_PREFIX.len() <= 200 {
        format!("{ADMISSION_INTENT_PREFIX}{request_id}")
    } else {
        format!("{ADMISSION_INTENT_PREFIX}{}", hex::encode(Sha256::digest(request_id.as_bytes())))
    }
}

/// One counted admission: from arrival until the request is registered, refused or joined, and for as long as the normalisation work it
/// started still runs. It holds one count of [`Inner::admitting`] and, for a root request, the durable intent. The request future and the
/// blocking normalisation each hold the `Arc`; the last to let go decides what the intent becomes ([`Drop`]).
pub(super) struct AdmissionCore {
    inner: Arc<Inner>,
    seq: u64,
    repository: std::sync::OnceLock<Option<String>>,
    workspace_class: std::sync::OnceLock<Option<String>>,
    /// Journal id of the intent record for `request_id` (always computed: the reservation of the identity is keyed by it, before anything is written).
    intent_id: String,
    /// The intent is durable in the journal. A request that has none (a delegated child, a snapshot-context analysis, a re-admission) never sets it.
    intent_written: AtomicBool,
    /// The canonical fingerprint of the request this admission is for, set when it reserves the identity (RA-15, GB-74).
    fingerprint: std::sync::OnceLock<String>,
    request_id: String,
    /// The stopping epoch the intent was written in; a stop closes it.
    epoch: u64,
    phase: std::sync::atomic::AtomicU8,
    /// The intent stays in the journal as UNKNOWN whatever happens next (a stop gave up on it, or its outcome is not known).
    unknown: AtomicBool,
}

impl AdmissionCore {
    /// Publish build-policy identity before Cargo discovery, so a discovery in another
    /// repository cannot hold this repository's FIFO.
    pub(super) fn resolve_repository(inner: &Inner, request_id: &str, repository: Option<String>) {
        let core = lock(&inner.admission_intents).get(&admission_intent_journal_id(request_id)).and_then(std::sync::Weak::upgrade);
        if let Some(core) = core {
            let _ = core.repository.set(repository);
        }
    }

    pub(super) fn enter(inner: &Arc<Inner>, request_id: &str, agent: &ManagedAgentRequest) -> Arc<Self> {
        inner.admitting.fetch_add(1, Ordering::SeqCst);
        inner.journal.admission_serial.fetch_add(1, Ordering::SeqCst);
        // Sequence assignment & reservation publication share one lock: another normalization
        // cannot observe a later arrival without also seeing this earlier unresolved identity.
        let mut reservations = lock(&inner.admission_intents);
        let fingerprint = serde_json::to_value(agent).map(|value| request_fingerprint(&value)).unwrap_or_default();
        let core = Arc::new(Self {
            inner: inner.clone(),
            seq: inner.state.journal_next_seq(),
            repository: std::sync::OnceLock::new(),
            workspace_class: std::sync::OnceLock::new(),
            intent_id: admission_intent_journal_id(request_id),
            intent_written: AtomicBool::new(false),
            fingerprint: std::sync::OnceLock::from(fingerprint),
            request_id: request_id.to_owned(),
            epoch: inner.admission_epoch.load(Ordering::SeqCst),
            phase: std::sync::atomic::AtomicU8::new(PHASE_NORMALISING),
            unknown: AtomicBool::new(false),
        });
        if agent.execution.is_none() && reservations.get(&core.intent_id).and_then(std::sync::Weak::upgrade).is_none() {
            reservations.insert(core.intent_id.clone(), Arc::downgrade(&core));
        }
        core
    }

    /// Leaves the intent in the journal as UNKNOWN: recovery reconciles it, and the drain status counts it.
    fn mark_unknown(&self, reason: &str) {
        self.unknown.store(true, Ordering::SeqCst);
        if !self.intent_written.load(Ordering::SeqCst) {
            return;
        }
        let intent_id = &self.intent_id;
        let reason_text = reason.to_owned();
        let updated = self.inner.state.journal_update(intent_id, move |record| {
            if let Some(intent) = record.request.get_mut("admissionIntent").and_then(Value::as_object_mut) {
                intent.insert("state".to_owned(), json!(INTENT_STATE_UNKNOWN));
                intent.insert("reason".to_owned(), json!(reason_text));
            }
        });
        let error = updated.err().map(|e| e.message);
        self.inner.log(json!({ "type": "ADMISSION_INTENT_UNKNOWN", "id": self.request_id, "epoch": self.epoch, "reason": reason, "journalUpdateError": error }));
    }
}

impl Drop for AdmissionCore {
    fn drop(&mut self) {
        if self.intent_written.load(Ordering::SeqCst) {
            let intent_id = &self.intent_id;
            let phase = self.phase.load(Ordering::SeqCst);
            let panicking = std::thread::panicking();
            if self.unknown.load(Ordering::SeqCst) {
                // Already UNKNOWN in the journal; recovery or an operator reconciles it.
            } else if phase == PHASE_CONCLUDED {
                if let Err(error) = self.inner.state.journal_remove(intent_id) {
                    // The record stays as an INTENT next to a registered record or a receipt: recovery reads that as resolved.
                    self.inner.log(json!({ "type": "ADMISSION_INTENT_REMOVE_FAILED", "id": self.request_id, "error": error.message }));
                }
            } else if phase == PHASE_NORMALISING && !panicking {
                // The request future was dropped while normalisation ran, and the work has now ended: nobody can register its result.
                // Nothing was registered or journaled for this id; the work is over, so nothing is left running for it.
                if let Err(error) = self.inner.state.journal_remove(intent_id) {
                    self.inner.log(json!({ "type": "ADMISSION_INTENT_REMOVE_FAILED", "id": self.request_id, "error": error.message }));
                } else {
                    self.inner.log(json!({ "type": "ADMISSION_ORPHAN_RESOLVED", "id": self.request_id, "epoch": self.epoch }));
                }
            } else {
                self.mark_unknown(if panicking { "normalisation-panicked" } else { "request-dropped-before-conclusion" });
            }
            lock(&self.inner.admission_intents).remove(intent_id);
        }
        self.inner.admitting.fetch_sub(1, Ordering::SeqCst);
    }
}

/// A stop gave up waiting: every admission still open keeps its intent as UNKNOWN. Returns how many.
pub(super) fn mark_open_admissions_unknown(inner: &Inner, reason: &str) -> usize {
    let open: Vec<Arc<AdmissionCore>> = lock(&inner.admission_intents).values().filter_map(std::sync::Weak::upgrade).collect();
    let mut marked = 0;
    for core in open {
        if core.phase.load(Ordering::SeqCst) != PHASE_CONCLUDED {
            core.mark_unknown(reason);
            marked += 1;
        }
    }
    marked
}

/// What [`AdmittingGuard::write_intent`] found for the request id.
pub(super) enum IntentReservation {
    /// This admission holds the identity and its intent is durable.
    Written,
    /// Another admission of the same id is still open; what it is for is read from its reservation (`Inner::reserved_fingerprint`, `None`: not known).
    Held { holder: std::sync::Weak<AdmissionCore> },
}

/// The request future's handle on an [`AdmissionCore`].
pub(super) struct AdmittingGuard(Arc<AdmissionCore>);

impl AdmittingGuard {
    pub(super) fn enter(inner: &Arc<Inner>, request_id: &str, agent: &ManagedAgentRequest) -> Self {
        Self(AdmissionCore::enter(inner, request_id, agent))
    }

    /// RA-15: reserves the request identity and writes the admission intent (request id, canonical execution fingerprint, epoch, boot) to the
    /// journal, before normalisation starts any external activity. The reservation comes first and is atomic: a second admission of the same id
    /// finds the first still held and gets [`IntentReservation::Held`] (it never starts work of its own); the caller joins it when the fingerprints
    /// are equal and refuses when they differ or when the holder's is missing (an unknown identity is never equality). An intent file this admission
    /// did not write (a previous boot's, or one left UNKNOWN) means that id's earlier admission is still uncertain: refused until recovery reconciles
    /// it, never overwritten. A write that fails is an error the caller refuses with: no intent, no admission.
    pub(super) async fn write_intent(&mut self, agent: &ManagedAgentRequest) -> RkResult<IntentReservation> {
        let inner = self.0.inner.clone();
        let request_id = self.0.request_id.clone();
        let epoch = self.0.epoch;
        let fingerprint = serde_json::to_value(agent).map(|value| request_fingerprint(&value)).unwrap_or_default();
        let intent_id = self.0.intent_id.clone();
        let _ = self.0.fingerprint.set(fingerprint.clone());
        // The upgraded holder is dropped only after the lock is let go: if it is the last strong reference, its `Drop` takes this lock.
        let holder = {
            let mut live = lock(&inner.admission_intents);
            let holder = live.get(&intent_id).and_then(std::sync::Weak::upgrade).filter(|holder| !Arc::ptr_eq(holder, &self.0));
            if holder.is_none() {
                live.insert(intent_id.clone(), Arc::downgrade(&self.0));
            }
            holder
        };
        if let Some(holder) = holder {
            return Ok(IntentReservation::Held { holder: Arc::downgrade(&holder) });
        }
        let release = |inner: &Arc<Inner>| {
            let mut live = lock(&inner.admission_intents);
            if live.get(&intent_id).is_some_and(|held| held.as_ptr() == Arc::as_ptr(&self.0)) {
                live.remove(&intent_id);
            }
        };
        // The previous holder of this id may be a moment from finishing: its strong count is gone (so it no longer holds the reservation) while its `Drop`
        // is still removing the intent file. An INTENT of this very boot is that, and is waited for briefly; any other record is an uncertain admission.
        let mut existing = Ok(None);
        for attempt in 0..200 {
            let (probe, probe_id) = (inner.clone(), intent_id.clone());
            existing = tokio::task::spawn_blocking(move || probe.state.journal_read(&probe_id)).await.unwrap_or_else(|e| Err(RkError::new(format!("journal read task failed: {e}"))));
            let finishing = matches!(&existing, Ok(Some(record))
                if record.request["admissionIntent"]["boot"] == json!(inner.admission_boot) && record.request["admissionIntent"]["state"] == json!(INTENT_STATE_INTENT));
            if !finishing || attempt == 199 {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        match existing {
            Ok(None) => {}
            Ok(Some(_)) => {
                release(&inner);
                inner.log(json!({ "type": "ADMISSION_INTENT_UNRECONCILED", "id": request_id, "epoch": epoch }));
                return Err(coded(
                    RK_ADMISSION_UNCERTAIN,
                    format!("{RK_ADMISSION_UNCERTAIN}: an earlier admission of request id {request_id} did not finish and has not been reconciled yet, so whether it began external work is unknown; retry shortly, or submit under a new id"),
                ));
            }
            Err(error) => {
                release(&inner);
                return Err(coded(RK_JOURNAL_UNAVAILABLE, format!("the request journal cannot be read for this admission: {}", error.message)));
            }
        }
        let command = format!("{} {}", agent.shim, redact_credential_argv(&agent.shim, &agent.request.argv).join(" ")).trim().to_owned();
        let workspace = agent.request.workspace.clone();
        let at = inner.now();
        let seq = self.0.seq;
        let mut record = JournalRecord::new(
            intent_id.clone(),
            seq,
            at,
            json!({ "admissionIntent": { "requestId": request_id, "fingerprint": fingerprint, "epoch": epoch, "boot": inner.admission_boot, "state": INTENT_STATE_INTENT, "at": iso(at) } }),
        );
        record.command = command;
        record.workspace = workspace;
        let writer = inner.clone();
        let written = tokio::task::spawn_blocking(move || writer.state.journal_write(&record)).await.unwrap_or_else(|e| Err(RkError::new(format!("journal write task failed: {e}"))));
        if let Err(error) = written {
            release(&inner);
            return Err(coded(RK_JOURNAL_UNAVAILABLE, format!("the request journal cannot record this admission: {}", error.message)));
        }
        self.0.intent_written.store(true, Ordering::SeqCst);
        inner.log(json!({ "type": "ADMISSION_INTENT_WRITTEN", "id": self.0.request_id, "epoch": epoch }));
        Ok(IntentReservation::Written)
    }

    /// The handle the blocking normalisation holds, so the count and the intent outlive a dropped request future until the work ends.
    pub(super) fn work_token(&self) -> Arc<AdmissionCore> {
        self.0.clone()
    }

    pub(super) fn sequence(&self) -> u64 {
        self.0.seq
    }

    /// Normalizations remain parallel. Before registering, wait only for an earlier unresolved
    /// identity or the same canonical workspace; disjoint resolved identities never wait.
    pub(super) async fn order_registration(&self, repository: Option<&str>, workspace_class: Option<String>) -> RkResult<()> {
        let _ = self.0.workspace_class.set(workspace_class.clone());
        // Caller-declared classes are scheduler constraints, not canonical Cargo identities.
        let Some(repository) = repository else { return Ok(()) };
        let Some(workspace_class) = workspace_class else { return Ok(()) };
        let timeout_ms = self.0.inner.config.bounds.workspace_discovery_timeout_ms.unwrap_or(rustright_config::WORKSPACE_DISCOVERY_TIMEOUT_MS).min(120_000);
        let deadline = Instant::now() + Duration::from_millis(timeout_ms);
        loop {
            // Collected, then judged with the lock let go: dropping an upgraded admission that was the last strong reference runs its `Drop`,
            // which takes this same lock (a broker hung every admission behind that self-deadlock, Mac 2026-11-06).
            let others: Vec<Arc<AdmissionCore>> = lock(&self.0.inner.admission_intents).values().filter_map(std::sync::Weak::upgrade).collect();
            let blocked = others.iter().any(|other| {
                other.seq < self.0.seq
                    && other.phase.load(Ordering::SeqCst) != PHASE_CONCLUDED
                    && other.repository.get().is_none_or(|other_repository| other_repository.as_deref() == Some(repository))
                    && other.workspace_class.get().is_none_or(|class| class.as_ref() == Some(&workspace_class))
            });
            // Pending persisted owners must settle before new work is admitted.
            let recovery_pending = !self.0.inner.journal.recovered.load(Ordering::SeqCst);
            if !blocked && !recovery_pending {
                return Ok(());
            }
            if self.0.inner.admission_closed() || self.epoch_closed() {
                return Err(coded("RK_CUTOVER_DRAIN_PENDING", "broker stopped while waiting for an earlier workspace admission"));
            }
            if Instant::now() >= deadline {
                return Err(coded("RK_WORKSPACE_ADMISSION_TIMEOUT", "earlier workspace admission did not resolve within the discovery deadline"));
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
    }

    /// Normalisation delivered its result to the request future.
    pub(super) fn past_normalisation(&self) {
        let _ = self.0.phase.compare_exchange(PHASE_NORMALISING, PHASE_PAST_NORMALISATION, Ordering::SeqCst, Ordering::SeqCst);
    }

    /// A stop closed the epoch this intent was written in: the request is refused at the table, never registered.
    pub(super) fn epoch_closed(&self) -> bool {
        self.0.intent_written.load(Ordering::SeqCst) && self.0.epoch != self.0.inner.admission_epoch.load(Ordering::SeqCst)
    }

    /// The request is registered (its record is written), refused, or joined another job: the intent is resolved and goes.
    pub(super) fn conclude(self) {
        self.0.phase.store(PHASE_CONCLUDED, Ordering::SeqCst);
    }
}

/// The admission intents the journal holds that no live admission is still working on: what a stop timed out on, what a request future
/// dropped mid-way left, and what a broker death left for recovery. A read of the file names only; nothing is quarantined or changed.
pub(super) fn uncertain_admission_ids(inner: &Inner) -> RkResult<Vec<String>> {
    let dir = inner.state.journal_dir();
    let names = admission_journal_names(&dir)?;
    // Upgraded under the lock, judged and dropped after it (see `order_registration`).
    let live: HashMap<String, Arc<AdmissionCore>> = lock(&inner.admission_intents).iter().filter_map(|(name, core)| core.upgrade().map(|core| (name.clone(), core))).collect();
    let mut ids: Vec<String> =
        names.into_iter().filter(|name| !live.get(name).is_some_and(|core| !core.unknown.load(Ordering::SeqCst))).map(|name| name[ADMISSION_INTENT_PREFIX.len()..].to_owned()).collect();
    ids.sort();
    Ok(ids)
}

/// Read-only cutover census, run off the async worker. A terminal receipt is not proof that an
/// unreaped writer stopped. Every retained journal, active/resident writer & unreaped pin counts.
/// Unreadable or quarantined state is a refusal, never an empty drain.
pub(super) fn drain_census(inner: &Inner) -> RkResult<Vec<Value>> {
    persisted_drain_census(&inner.state.journal_dir(), &inner.state.paths().workspaces, &inner.state.paths().active)
}

fn census_entries(dir: &Path) -> RkResult<Vec<std::fs::DirEntry>> {
    match std::fs::read_dir(dir) {
        Ok(entries) => entries.collect::<Result<Vec<_>, _>>().map_err(|error| RkError::new(format!("cannot enumerate drain state {}: {error}", dir.display()))),
        Err(error) => Err(RkError::new(format!("cannot enumerate drain state {}: {error}", dir.display()))),
    }
}

fn persisted_drain_census(journal: &Path, workspaces: &Path, active: &Path) -> RkResult<Vec<Value>> {
    let mut rows = Vec::new();
    for entry in census_entries(journal)? {
        let path = entry.path();
        if entry.file_name() == "quarantine" {
            if !census_entries(&path)?.is_empty() {
                return Err(coded(RK_JOURNAL_UNAVAILABLE, "quarantined journal records require operator reconciliation before restart"));
            }
            continue;
        }
        if path.extension().is_none_or(|extension| extension != "json") {
            continue;
        }
        let bytes = match std::fs::read(&path) {
            Ok(bytes) => bytes,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue, // Concurrent durable removal.
            Err(error) => return Err(coded(RK_JOURNAL_UNAVAILABLE, format!("cannot read drain journal {}: {error}", path.display()))),
        };
        let record: JournalRecord = serde_json::from_slice(&bytes).map_err(|error| coded(RK_JOURNAL_UNAVAILABLE, format!("invalid drain journal {}: {error}", path.display())))?;
        if path.file_stem().and_then(|stem| stem.to_str()) != Some(record.id.as_str()) || record.schema_version != rustright_state::JOURNAL_SCHEMA_VERSION {
            return Err(coded(RK_JOURNAL_UNAVAILABLE, format!("foreign drain journal {}", path.display())));
        }
        rows.push(json!({ "id": record.id, "state": "PENDING", "phase": "JOURNALED", "step": "terminal-receipt-pending", "command": record.command, "workspace": record.workspace, "finishingOwner": record.finishing_owner }));
    }
    for entry in census_entries(active)? {
        let path = entry.path();
        if path.extension().is_none_or(|extension| extension != "json") {
            continue;
        }
        let bytes = match std::fs::read(&path) {
            Ok(bytes) => bytes,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
            Err(error) => return Err(RkError::new(format!("cannot read active drain record {}: {error}", path.display()))),
        };
        let record: Value = serde_json::from_slice(&bytes).map_err(|error| RkError::new(format!("invalid active drain record {}: {error}", path.display())))?;
        let id = record["id"].as_str().filter(|id| !id.is_empty()).ok_or_else(|| RkError::new(format!("active drain record has no identity: {}", path.display())))?;
        rows.push(json!({ "id": id, "state": "PENDING", "phase": "ACTIVE_WRITER", "workspaceKey": record["workspaceKey"] }));
    }
    for entry in census_entries(workspaces)? {
        let kind = entry.file_type().map_err(|error| RkError::new(format!("cannot inspect drain workspace {}: {error}", entry.path().display())))?;
        if !kind.is_dir() {
            continue;
        }
        let path = entry.path().join("state.json");
        let bytes = match std::fs::read(&path) {
            Ok(bytes) => bytes,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
            Err(error) => return Err(RkError::new(format!("cannot read drain workspace {}: {error}", path.display()))),
        };
        let state: rustright_state::State = serde_json::from_slice(&bytes).map_err(|error| RkError::new(format!("invalid drain workspace {}: {error}", path.display())))?;
        if state.schema_version != 1 {
            return Err(RkError::new(format!("unsupported drain workspace schema at {}", path.display())));
        }
        let workspace = entry.file_name().to_string_lossy().into_owned();
        if let Some(active) = state.active {
            rows.push(json!({ "id": active.id, "state": "PENDING", "phase": "ACTIVE_WRITER", "workspaceKey": workspace }));
        }
        for resident in state.residents {
            rows.push(json!({ "id": resident.id, "state": "PENDING", "phase": "RESIDENT", "workspaceKey": workspace }));
        }
        for pin in state.pins.into_iter().filter(|pin| pin.kind == "unreapedWriter") {
            let id = pin.job_id.unwrap_or_else(|| format!("persisted:{workspace}:{}", pin.id));
            rows.push(json!({ "id": id, "state": "PENDING", "phase": "UNREAPED_WRITER", "workspaceKey": workspace, "pin": pin.id }));
        }
    }
    Ok(rows)
}

fn admission_journal_names(dir: &std::path::Path) -> RkResult<Vec<String>> {
    let entries = match std::fs::read_dir(dir) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(error) => return Err(RkError::new(format!("cannot enumerate admission journal {}: {error}", dir.display()))),
    };
    let mut names = Vec::new();
    for entry in entries {
        let entry = entry.map_err(|error| RkError::new(format!("cannot enumerate admission journal {}: {error}", dir.display())))?;
        let file_name = entry.file_name();
        let name = file_name.to_str().ok_or_else(|| RkError::new(format!("invalid admission journal entry in {}", dir.display())))?;
        let Some(name) = name.strip_suffix(".json") else { continue };
        if name.starts_with(ADMISSION_INTENT_PREFIX) {
            names.push(name.to_owned());
        }
    }
    Ok(names)
}

#[cfg(test)]
#[test]
fn admission_census_does_not_report_an_unreadable_directory_as_empty() {
    let dir = tempfile::tempdir().unwrap();
    let journal = dir.path().join("queued");
    assert!(admission_journal_names(&journal).unwrap().is_empty());
    std::fs::write(&journal, b"not a directory").unwrap();
    assert!(admission_journal_names(&journal).is_err());
    std::fs::remove_file(&journal).unwrap();
    std::fs::create_dir(&journal).unwrap();
    std::fs::write(journal.join(format!("{ADMISSION_INTENT_PREFIX}job.json")), b"{}").unwrap();
    assert_eq!(admission_journal_names(&journal).unwrap(), [format!("{ADMISSION_INTENT_PREFIX}job")]);
}

/// Historical command-purity classification retained for receipt compatibility. Recovery never
/// replays either class; scheduling priority also never cancels running work.
pub(crate) fn classify_idempotency(agent: &ManagedAgentRequest) -> Idempotency {
    if agent.credential_stdin.is_some() {
        return Idempotency::NonIdempotent;
    }
    match agent.shim.as_str() {
        "cargo" => {
            let argv = &agent.request.argv;
            // The policy's canonical reader skips `+toolchain` and global flags with their values.
            let Some(index) = rustright_policy::command_policy::command_index(argv) else {
                return Idempotency::Idempotent;
            };
            let subcommand = argv[index].as_str();
            let rest = &argv[index + 1..];
            // Cargo's own flags are the ones before a `--`; a `--fix` anywhere (clippy's own arguments included) is a rewrite.
            let cargo_args = &rest[..rest.iter().position(|arg| arg == "--").unwrap_or(rest.len())];
            let rewrites = rest.iter().any(|arg| arg == "--fix");
            let pure = match subcommand {
                "build" | "b" | "check" | "c" | "doc" | "d" | "clippy" => !rewrites,
                "metadata" | "tree" | "fetch" | "locate-project" | "pkgid" | "read-manifest" | "verify-project" | "rustc" | "rustdoc" | "help" | "version" | "--version" | "-V" | "-vV" | "-Vv" => true,
                // `cargo ndk` takes only build and check (the policy refuses the rest).
                "ndk" => true,
                "fmt" => rest.iter().any(|arg| arg == "--check"),
                // These compile and then run what they built (tests and benches have external side effects), unless told not to.
                "test" | "t" | "bench" | "nextest" | "llvm-cov" => cargo_args.iter().any(|arg| arg == "--no-run"),
                // `fix`, `add`, `remove`, `update`, `package`, `vendor`, `generate-lockfile`, `clean`, `run`, unknown: not replayed.
                _ => false,
            };
            if pure {
                Idempotency::Idempotent
            } else {
                Idempotency::NonIdempotent
            }
        }
        "rustc" | "rustdoc" => Idempotency::Idempotent,
        _ => Idempotency::NonIdempotent,
    }
}

/// A client-chosen request id: what a receipt file name may hold. Windows device names (`con`, `nul`, `com1`,
/// with or without an extension) are refused so no record or receipt path is a device.
fn valid_request_id(id: &str) -> bool {
    let stem = id.split('.').next().unwrap_or("").to_ascii_lowercase();
    let device = matches!(stem.as_str(), "con" | "prn" | "aux" | "nul") || (stem.len() == 4 && (stem.starts_with("com") || stem.starts_with("lpt")) && matches!(stem.as_bytes()[3], b'1'..=b'9'));
    !id.is_empty() && id.len() <= 200 && !device && id.as_bytes()[0].is_ascii_alphanumeric() && id.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

/// What identifies a request's bytes for a supplied id (GB-74): the sha256 of the canonical JSON of the request as it is journaled (the typed
/// `ManagedAgentRequest`, without its credential, test environment, dropped environment names, `id`, `runtime` and `protocol`, none of which is
/// part of what runs, or which are never persisted). Two submits under one id are the same request exactly when their fingerprints are equal.
pub(crate) fn request_fingerprint(request: &Value) -> String {
    // Through the typed request first, so a record written with fields omitted or in another order fingerprints as the same request.
    let mut request = serde_json::from_value::<rustright_protocol::ManagedAgentRequest>(request.clone()).ok().and_then(|typed| serde_json::to_value(typed).ok()).unwrap_or_else(|| request.clone());
    JournalRecord::strip_credential(&mut request);
    JournalRecord::strip_test_environment(&mut request);
    // The one admitted `RUSTDOCFLAGS` value is what the job runs with, so it is part of the request's bytes (the rest of the request's environment is not).
    let rustdoc_flags =
        request.pointer("/request/environment").and_then(Value::as_object).and_then(|map| map.iter().find(|(name, _)| name.eq_ignore_ascii_case("RUSTDOCFLAGS")).map(|(_, value)| value.clone()));
    // The fingerprint is logged and kept: a forwarded secret must not be hashed into it either.
    strip_forwarded_environment(&mut request);
    if let Some(object) = request.as_object_mut() {
        if let Some(flags) = rustdoc_flags {
            object.insert("rustdocFlags".to_owned(), flags);
        }
        // Evidence of what the client did not forward, not request identity: a resubmit from a shell with one more variable is the same request.
        object.remove("droppedEnvironment");
        object.remove("id");
        // The envelope names the runtime that sent it, which legitimately changes across a broker update (a journaled request survives one): it is
        // not part of what the request asks to run.
        object.remove("runtime");
        object.remove("protocol");
    }
    rustright_protocol::attestation::sha256_hex(rustright_protocol::attestation::canonical_json(&request).as_bytes())
}

/// Removes the nested request's `environment` (the variables an adapter run forwards) from a serialised request and reports whether it held any.
fn strip_forwarded_environment(request: &mut Value) -> bool {
    request.get_mut("request").and_then(Value::as_object_mut).and_then(|nested| nested.remove("environment")).is_some_and(|value| value.as_object().is_some_and(|map| !map.is_empty()))
}

/// The id a request names for itself (the envelope's top-level `id`, `SubmitRequest.id`), validated.
pub(crate) fn supplied_request_id(envelope: &Value) -> RkResult<Option<String>> {
    match envelope.get("id") {
        None | Some(Value::Null) => Ok(None),
        // The intent namespace is the broker's own: a client id inside it could be read back as an admission intent (RA-15).
        Some(Value::String(id)) if valid_request_id(id) && !id.starts_with(ADMISSION_INTENT_PREFIX) => Ok(Some(id.clone())),
        Some(_) => Err(coded(RK_REQUEST_ID_INVALID, "id must be 1 to 200 characters of letters, digits, '.', '_' or '-', starting with a letter or digit")),
    }
}

impl Inner {
    fn metas(&self) -> MutexGuard<'_, HashMap<String, JobMeta>> {
        lock(&self.journal.metas)
    }

    /// The fingerprint of the request this id was admitted for, while the broker still holds the job's meta.
    pub(super) fn request_fingerprint_of(&self, id: &str) -> Option<String> {
        self.metas().get(id).and_then(|meta| meta.request_fingerprint.clone())
    }

    /// The idempotency class of a job; a job with no entry (a delegated child) is idempotent.
    pub(super) fn idempotency_of(&self, id: &str) -> Idempotency {
        self.metas().get(id).map_or(Idempotency::Idempotent, |meta| meta.idempotency)
    }

    pub(super) fn resumes_of(&self, id: &str) -> u32 {
        self.metas().get(id).map_or(0, |meta| meta.resumes)
    }

    /// Hold mode: a cutover is in progress, so admitted work is journaled and queued but nothing new starts.
    /// A fence that cannot be read (a sharing violation mid-write) counts as held while it is younger than an
    /// hour: starting a job during a cutover is the costly mistake, waiting one more poll is not. An unreadable
    /// fence older than that is debris and holds nothing, so a broken file can never stall the queue for good.
    pub(super) fn hold_active(&self) -> bool {
        let control_root = Path::new(self.config.broker.control_root.as_deref().unwrap_or(&self.config.broker.external_root.path));
        match rustright_service::cutover::live_cutover_fence(control_root) {
            Ok(fence) => fence.is_some(),
            Err(_) => std::fs::metadata(rustright_service::cutover::cutover_drain_fence_path(control_root))
                .and_then(|meta| meta.modified())
                .ok()
                .and_then(|modified| modified.elapsed().ok())
                .is_none_or(|age| age < Duration::from_secs(3600)),
        }
    }

    // ---- admission --------------------------------------------------------------------------------------------

    /// The `SUBMITTED` answer for a request id that already names a job (in the table, or finished with a receipt).
    /// GB-74: refuses a supplied id that already names a different request, or whose identity cannot be established. The stored fingerprint comes from
    /// the live job's meta, a live admission's reservation, the journal record's request or the receipt's `requestFingerprint`, whichever still exists.
    /// An id that names something with NO fingerprint (a record or receipt written before fingerprints existed or without one, a journal record that
    /// cannot be read) is UNKNOWN, never equal: it is refused with the same typed code, so a changed request is never joined to an old job on the
    /// strength of a missing identity. Call it only for an id that already names something.
    pub(super) fn request_id_conflict(&self, id: &str, fingerprint: &str) -> Option<RkError> {
        let stored = self
            .metas()
            .get(id)
            .and_then(|meta| meta.request_fingerprint.clone())
            .or_else(|| self.reserved_fingerprint(id))
            .or_else(|| self.state.journal_read(id).ok().flatten().map(|record| request_fingerprint(&record.request)))
            .or_else(|| self.state.receipt(id).ok().flatten().and_then(|receipt| receipt["requestFingerprint"].as_str().filter(|known| !known.is_empty()).map(str::to_owned)));
        match stored {
            Some(stored) if stored == fingerprint => None,
            Some(_) => Some(coded(RK_REQUEST_ID_CONFLICT, format!("{RK_REQUEST_ID_CONFLICT}: request id {id} already names a different request; reuse the id only to retry the same request"))),
            None => Some(coded(
                RK_REQUEST_ID_CONFLICT,
                format!("{RK_REQUEST_ID_CONFLICT}: request id {id} already names a request whose identity is not known, so this one cannot be shown to be the same; submit it under a new id"),
            )),
        }
    }

    /// The fingerprint a live admission of `id` reserved (the request it is for), while that admission is open.
    pub(super) fn reserved_fingerprint(&self, id: &str) -> Option<String> {
        // The lock is let go before the upgraded admission can drop (see `order_registration`).
        let core = lock(&self.admission_intents).get(&admission_intent_journal_id(id)).and_then(std::sync::Weak::upgrade);
        core.and_then(|core| core.fingerprint.get().cloned()).filter(|known| !known.is_empty())
    }

    pub(super) fn existing_submission(&self, id: &str) -> Option<Value> {
        if let Some(job) = self.job(id) {
            let live = lock(&job);
            return Some(json!({ "type": "SUBMITTED", "id": id, "state": live.state.wire(), "lane": live.lane, "priority": live.priority, "existing": true }));
        }
        match self.state.receipt(id) {
            Ok(Some(receipt)) => return Some(json!({ "type": "SUBMITTED", "id": id, "state": receipt["state"], "existing": true })),
            Ok(None) => {}
            Err(_) => return None,
        }
        // Recovery owes a terminal outcome; this record is never queued for execution again.
        match self.state.journal_read(id) {
            Ok(Some(_)) => Some(json!({ "type": "SUBMITTED", "id": id, "state": "INTERRUPTED_PENDING", "existing": true, "journaled": true })),
            _ => None,
        }
    }

    /// Cancel a journal-only root only after its predecessor tree is proven stopped. A failed receipt
    /// write leaves the journal intact; CANCEL_REQUESTED never substitutes for terminal durability.
    pub(super) async fn cancel_journaled(self: &Arc<Self>, id: &str, source: &'static str, requester: &Value) -> RkResult<Option<Value>> {
        let _serial = self.recovery_serial.lock().await;
        let Some(record) = self.journal_record_cancel(id, "explicit-cancel", source, requester)? else { return Ok(None) };
        if !self.end_journal_predecessor(&record).await {
            return Err(coded("RK_PROCESS_REAP_PENDING", format!("job {id}: predecessor process death is unproven; cancellation remains pending")));
        }
        if let Some(mark) = record.test_run_cap {
            if !self.write_test_run_capped(&record, mark) {
                return Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: test-cap receipt could not be written")));
            }
            return self.state.receipt(id);
        }
        let receipt = json!({
            "id": record.id,
            "state": "CANCELLED",
            "status": "CANCELLED",
            "command": record.command,
            "workspace": record.workspace,
            "exitCode": 130,
            "signal": null,
            "cancelReason": "USER",
            "reason": "cancelled while journaled; explicit resubmission required",
            "processOwnership": recovered_ownership(&record),
            "startedAt": record.process.and_then(|process| process.start_time_ms).map(iso),
            "reap": recovered_reap(&record),
            "resumes": record.resumes,
            "requestFingerprint": request_fingerprint(&record.request),
            "cache": { "mode": "direct", "status": "NOT_APPLICABLE", "delta": null },
            "cancellation": { "source": source, "reason": "explicit-cancel", "cancelReason": "USER", "requester": requester },
            "coalescedClients": 0,
            "submittedAt": iso(record.submitted_at_ms),
            "terminalAt": iso(self.now()),
            "output": { "bytes": 0, "digest": "", "head": "", "tail": "" },
        });
        self.state.write_receipt(id, receipt.clone()).map_err(|error| coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: cancellation receipt failed: {}", error.message)))?;
        self.journal_forget(id);
        self.log(json!({ "type": "JOURNAL_CANCELLED", "id": id }));
        Ok(Some(receipt))
    }

    /// Persist an admitted root before SUBMITTED; restart never re-admits an old record.
    pub(super) async fn journal_accept(self: &Arc<Self>, job: &Arc<Mutex<Job>>, agent: &ManagedAgentRequest, watch_after: bool) -> RkResult<()> {
        let (id, priority, tier, submitted_at, admission_seq) = {
            let live = lock(job);
            (live.id.clone(), live.priority.to_owned(), live.tier, live.submitted_at, live.admission_seq)
        };
        let idempotency = classify_idempotency(agent);
        let mut request = serde_json::to_value(agent).map_err(|e| coded(RK_JOURNAL_UNAVAILABLE, format!("request cannot be journaled: {e}")))?;
        let fingerprint = request_fingerprint(&request);
        let credential_dropped = JournalRecord::strip_credential(&mut request);
        // An adapter's forwarded variables (`RUSTRIGHT_ADAPTER_ENV`) can be secrets: like the test environment they are never written,
        // and a record that needed them ends INTERRUPTED on recovery (rustright#131).
        let test_env_dropped = JournalRecord::strip_test_environment(&mut request) | strip_forwarded_environment(&mut request);
        let mut record = JournalRecord::new(id.clone(), admission_seq, submitted_at, request);
        record.priority = priority;
        record.tier = tier;
        record.idempotency = idempotency;
        record.command = format!("{} {}", agent.shim, redact_credential_argv(&agent.shim, &agent.request.argv).join(" ")).trim().to_owned();
        record.workspace = agent.request.workspace.clone();
        record.watch_after = watch_after;
        record.credential_not_journaled = credential_dropped;
        record.test_env_not_journaled = test_env_dropped;
        let resumes = 0;
        let inner = self.clone();
        let written = tokio::task::spawn_blocking(move || inner.state.journal_write(&record)).await.unwrap_or_else(|e| Err(RkError::new(format!("journal write task failed: {e}"))));
        match written {
            Ok(()) => {
                self.metas().insert(id, JobMeta { idempotency, started: false, past_gate: false, resumes, last_detach: None, request_fingerprint: Some(fingerprint) });
                Ok(())
            }
            Err(error) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("the request journal cannot record this request: {}", error.message))),
        }
    }

    /// Drops what the broker holds for a job whose receipt is written: its meta entry and its journal record.
    /// Called after the receipt, never before: a crash between the two leaves a record with a receipt, which
    /// recovery deletes.
    pub(super) fn journal_forget(&self, id: &str) {
        self.metas().remove(id);
        if let Err(error) = self.state.journal_remove(id) {
            self.log(json!({ "type": "JOURNAL_REMOVE_FAILED", "id": id, "error": error.message }));
        }
    }

    /// Save cancellation before waking a root. This additive request key uses the existing journal,
    /// so a crash or rollback cannot turn a durable cancel into an ordinary interruption.
    pub(super) fn journal_cancel_intent(&self, id: &str, reason: &str, source: &'static str, requester: &Value) -> RkResult<()> {
        if !self.metas().contains_key(id) {
            return Ok(()); // Nested children are covered by their root's durable request.
        }
        self.journal_record_cancel(id, reason, source, requester)?.ok_or_else(|| coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: cancellation intent has no journaled request")))?;
        Ok(())
    }

    fn journal_record_cancel(&self, id: &str, reason: &str, source: &'static str, requester: &Value) -> RkResult<Option<JournalRecord>> {
        let mut marked = false;
        let updated = self.state.journal_update(id, |record| {
            if let Some(request) = record.request.as_object_mut() {
                request.entry("brokerCancellation".to_owned()).or_insert_with(|| json!({ "source": source, "reason": reason, "at": iso(self.now()), "requester": requester }));
                marked = true;
            }
        });
        match updated {
            Ok(Some(record)) if marked => Ok(Some(record)),
            Ok(None) => Ok(None),
            Ok(Some(_)) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: cancellation intent has no journaled request"))),
            Err(error) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: cancellation intent failed: {}", error.message))),
        }
    }

    /// Persist the spawn boundary for every accepted root before it can run. Unknown legacy starts
    /// remain unresolved after restart; no command's idempotency permits automatic replay.
    pub(super) fn journal_mark_started(&self, id: &str) -> RkResult<()> {
        if !self.metas().get(id).is_some_and(|meta| !meta.started) {
            return Ok(());
        }
        match self.state.journal_update(id, |record| record.started = true) {
            Ok(Some(_)) => {
                if let Some(meta) = self.metas().get_mut(id) {
                    meta.started = true;
                }
                Ok(())
            }
            Ok(None) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: journal disappeared before spawn"))),
            Err(error) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: journal cannot record spawn: {}", error.message))),
        }
    }

    /// Persist process identity before releasing a spawned root to execute. A failure must stop & reap
    /// that child; callers cannot continue with an unrecorded process.
    pub(super) fn journal_record_process(&self, id: &str, process: ProcessIdentity) -> RkResult<()> {
        if !self.metas().contains_key(id) {
            return Ok(());
        }
        match self.state.journal_update(id, |record| record.process = Some(process)) {
            Ok(Some(_)) => Ok(()),
            Ok(None) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: journal disappeared before recording process {}", process.pid))),
            Err(error) => Err(coded(RK_JOURNAL_UNAVAILABLE, format!("job {id}: process {} could not be journaled: {}", process.pid, error.message))),
        }
    }

    /// Ends the tree a crashed predecessor left for a journaled request, before the request is interrupted. A root that
    /// is still the recorded process is reaped (native identity checked first); one that is gone or reused has nothing left to signal. Either
    /// way the request's marked survivors (a grandchild outlives its root) are looked up and stopped as a finished job's are. `ReapPending`
    /// means the old tree may still run, so the request must not run again over it.
    pub(super) fn end_predecessor(&self, id: &str, process: &ProcessIdentity) -> ReapState {
        let root = match rustright_process::identity_state(process) {
            rustright_process::IdentityState::Same | rustright_process::IdentityState::Gone => (self.reaper)(process),
            rustright_process::IdentityState::Reused => ReapState::Reaped,
            rustright_process::IdentityState::Unverifiable => ReapState::ReapPending,
        };
        match root {
            ReapState::Reaped => self.reap_recovered_survivors(id, process),
            pending => pending,
        }
    }

    // ---- recovery ---------------------------------------------------------------------------------------------

    /// Startup ends predecessor trees & settles durable outcomes. Call only after the workspace sweep
    /// has finished, with new root admission fenced before AdmissionCore/intents. That ordering makes
    /// this one-shot census a startup ownership proof instead of sampling live admissions or a sweep
    /// still changing writer records. Controls & cached version answers need no admitted job.
    /// Pending or unreadable ownership stays closed; no replay. A pass that did not settle is run again by [`Self::retry_startup_recovery`].
    pub(super) async fn recover_journal(self: &Arc<Self>) {
        self.recover_journal_records().await;
        let inner = self.clone();
        let settled = match tokio::task::spawn_blocking(move || drain_census(&inner)).await {
            Ok(Ok(pending)) if pending.is_empty() => true,
            Ok(Ok(pending)) => {
                self.log(json!({ "type": "JOURNAL_RECOVERY_PENDING", "pending": pending }));
                false
            }
            Ok(Err(error)) => {
                self.log(json!({ "type": "JOURNAL_RECOVERY_PENDING", "error": error.message }));
                false
            }
            Err(error) => {
                self.log(json!({ "type": "JOURNAL_RECOVERY_PENDING", "error": error.to_string() }));
                false
            }
        };
        self.journal.startup_settled.store(settled, Ordering::SeqCst);
        if settled {
            *lock(&self.journal.closed_since) = None;
        }
        self.journal.recovered.store(settled && !self.stopping.load(Ordering::SeqCst), std::sync::atomic::Ordering::SeqCst);
        self.journal.startup_attempted.store(true, Ordering::SeqCst);
    }

    /// GB-108: startup recovery that did not settle is run again, on the periodic tick, until it does. It used to be one attempt: a predecessor
    /// whose tree could not be proven gone at that moment (a census that failed to read, a process that took longer to die, a root that could
    /// not yet be identified) left the broker closed until somebody restarted it, although the same reap a moment later would have proven it.
    /// Running it again is what that restart did, without the restart. The proof is no weaker: root admission stays fenced the whole time
    /// (`recovered` is false until a pass settles), so no job of this broker exists that a later census could mistake for a predecessor, and
    /// the workspace sweep has already ended. A record that was settled is gone and is not read twice; one that still cannot be settled
    /// stays and keeps the broker closed, with its reason in the log each time. Does nothing before the first pass has ended, once settled,
    /// while another repeat runs, or while the broker stops.
    pub(super) async fn retry_startup_recovery(self: &Arc<Self>) {
        let journal = &self.journal;
        if journal.startup_settled.load(Ordering::SeqCst) || !journal.startup_attempted.load(Ordering::SeqCst) || self.stopping.load(Ordering::SeqCst) {
            return;
        }
        if journal.startup_retrying.swap(true, Ordering::SeqCst) {
            return;
        }
        self.log(json!({ "type": "JOURNAL_RECOVERY_RETRY" }));
        self.recover_journal().await;
        if journal.startup_settled.load(Ordering::SeqCst) {
            self.log(json!({ "type": "JOURNAL_RECOVERY_SETTLED_LATE" }));
        }
        journal.startup_retrying.store(false, Ordering::SeqCst);
    }

    pub(super) async fn recover_journal_records(self: &Arc<Self>) -> u64 {
        let started = std::time::Instant::now();
        let inner = self.clone();
        let listing = match tokio::task::spawn_blocking(move || inner.state.journal_list()).await {
            Ok(Ok(listing)) => listing,
            Ok(Err(error)) => {
                self.log(json!({ "type": "JOURNAL_UNREADABLE", "error": error.message }));
                return 0;
            }
            Err(error) => {
                self.log(json!({ "type": "JOURNAL_UNREADABLE", "error": error.to_string() }));
                return 0;
            }
        };
        for (path, error) in &listing.unreadable {
            self.log(json!({ "type": "JOURNAL_RECORD_UNREADABLE", "path": path.display().to_string(), "error": error }));
        }
        for (path, reason) in &listing.quarantined {
            self.log(json!({ "type": "JOURNAL_QUARANTINED", "path": path.display().to_string(), "reason": reason }));
        }
        let (mut interrupted, mut stale, mut capped) = (0u64, 0u64, 0u64);
        // Admission intents are not requests: they are reconciled after every request record has been dealt with, so a request whose
        // record or receipt exists is seen as registered, and one with neither is the uncertain admission.
        let (intents, records): (Vec<JournalRecord>, Vec<JournalRecord>) = listing.records.into_iter().partition(|record| record.id.starts_with(ADMISSION_INTENT_PREFIX));
        for record in records {
            match self.recover_one(record).await {
                Recovered::Interrupted => interrupted += 1,
                Recovered::Stale => stale += 1,
                Recovered::Capped => capped += 1,
                Recovered::Skipped => {}
            }
        }
        let (intents_resolved, intents_refused) = self.reconcile_admission_intents(intents);
        self.log(json!({
            "type": "JOURNAL_RECOVERED",
            "admissionIntentsResolved": intents_resolved,
            "admissionIntentsRefused": intents_refused,
            "resumed": 0,
            "interrupted": interrupted,
            "testRunCapped": capped,
            "staleRemoved": stale,
            "quarantined": listing.quarantined.len(),
            "ms": started.elapsed().as_millis() as u64,
        }));
        0
    }

    /// A predecessor must be proven gone before either a stale record is forgotten or a new terminal
    /// receipt is written. Legacy ABANDONED receipts are replaced with the owed interrupted/cap outcome.
    pub(super) async fn recover_one(self: &Arc<Self>, record: JournalRecord) -> Recovered {
        let _serial = self.recovery_serial.lock().await;
        let id = record.id.clone();
        if self.job(&id).is_some() || !self.end_journal_predecessor(&record).await {
            return Recovered::Skipped;
        }
        match self.state.receipt(&id) {
            Ok(Some(receipt)) if receipt["state"] != "ABANDONED" && receipt.pointer("/reap/reaped") != Some(&json!(false)) => {
                self.journal_forget(&id);
                self.log(json!({ "type": "JOURNAL_STALE_REMOVED", "id": id }));
                return Recovered::Stale;
            }
            Ok(_) => {}
            Err(error) => {
                self.log(json!({ "type": "JOURNAL_RECEIPT_UNREADABLE", "id": id, "error": error.message }));
                return Recovered::Skipped;
            }
        }
        if let Some(mark) = record.test_run_cap {
            return if self.write_test_run_capped(&record, mark) { Recovered::Capped } else { Recovered::Skipped };
        }
        if self.write_interrupted(&record) {
            Recovered::Interrupted
        } else {
            Recovered::Skipped
        }
    }

    async fn end_journal_predecessor(self: &Arc<Self>, record: &JournalRecord) -> bool {
        // Old handover data may still name an execution owner. A live or unverifiable owner blocks
        // cutover instead of being treated as transferable work; no replacement broker overlaps it.
        if let Some(owner) = record.finishing_owner {
            if owner.process.pid != std::process::id() && rustright_process::is_same_process(&owner.process) {
                self.log(json!({ "type": "JOURNAL_PREDECESSOR_PENDING", "id": record.id, "ownerPid": owner.process.pid, "reason": "legacy broker owner remains" }));
                return false;
            }
        }
        let Some(process) = record.process else {
            if record.started && !matches!(self.state.receipt(&record.id), Ok(Some(receipt)) if receipt_proves_terminal_tree(&receipt)) {
                // The broker died, or the spawn failed unconfirmed, between marking the request started and recording its process. With no
                // identity to read, the job's marker is the proof (`reap_unconfirmed_spawn`). Without that proof the record stays, as before.
                let (inner, id, accepted) = (self.clone(), record.id.clone(), record.submitted_at_ms);
                let ended = tokio::task::spawn_blocking(move || inner.reap_unconfirmed_spawn(&id, accepted)).await.unwrap_or(ReapState::ReapPending);
                if ended != ReapState::Reaped {
                    self.log(
                        json!({ "type": "JOURNAL_PREDECESSOR_PENDING", "id": record.id, "reason": "started request has no recorded process identity and a scan for its marker did not prove it gone" }),
                    );
                    return false;
                }
                self.log(json!({ "type": "JOURNAL_PREDECESSOR", "id": record.id, "pid": null, "reaped": true, "proof": "no process carries the job's marker" }));
            }
            return true;
        };
        let (inner, id) = (self.clone(), record.id.clone());
        let ended = tokio::task::spawn_blocking(move || inner.end_predecessor(&id, &process)).await.unwrap_or(ReapState::ReapPending);
        self.log(json!({ "type": "JOURNAL_PREDECESSOR", "id": record.id, "pid": process.pid, "reaped": ended == ReapState::Reaped }));
        ended == ReapState::Reaped
    }

    /// RA-15: reconciles the admission intents a previous broker left. An intent whose request has a record, a receipt or a live job was
    /// registered (the intent is only stale); one with none of them is an UNKNOWN admission: the client was never told `SUBMITTED`, but
    /// normalisation may have begun external activity. It is refused with a typed receipt and never replayed (its request body was
    /// never journaled, so there is nothing to resume), reported, and only then removed. Returns `(resolved, refused)`.
    fn reconcile_admission_intents(&self, intents: Vec<JournalRecord>) -> (u64, u64) {
        let (mut resolved, mut refused) = (0u64, 0u64);
        for intent_record in intents {
            let Some(intent) = intent_record.request.get("admissionIntent").and_then(Value::as_object) else {
                self.log(json!({ "type": "ADMISSION_INTENT_UNREADABLE", "journalId": intent_record.id }));
                continue;
            };
            let request_id = intent.get("requestId").and_then(Value::as_str).unwrap_or_default().to_owned();
            let fingerprint = intent.get("fingerprint").and_then(Value::as_str).unwrap_or_default().to_owned();
            let epoch = intent.get("epoch").and_then(Value::as_u64).unwrap_or(0);
            // An intent this broker wrote is a live admission (recovery runs beside new requests), never a leftover.
            if intent.get("boot").and_then(Value::as_str) == Some(self.admission_boot.as_str()) {
                continue;
            }
            let recorded_state = intent.get("state").and_then(Value::as_str).unwrap_or(INTENT_STATE_INTENT).to_owned();
            if request_id.is_empty() {
                self.log(json!({ "type": "ADMISSION_INTENT_UNREADABLE", "journalId": intent_record.id }));
                continue;
            }
            let registered = self.job(&request_id).is_some() || matches!(self.state.journal_read(&request_id), Ok(Some(_))) || matches!(self.state.receipt(&request_id), Ok(Some(_)));
            if registered {
                match self.state.journal_remove(&intent_record.id) {
                    Ok(_) => {
                        resolved += 1;
                        self.log(json!({ "type": "ADMISSION_INTENT_RESOLVED", "id": request_id, "epoch": epoch, "outcome": "registered" }));
                    }
                    Err(error) => self.log(json!({ "type": "ADMISSION_INTENT_REMOVE_FAILED", "id": request_id, "error": error.message })),
                }
                continue;
            }
            let now = iso(self.now());
            let receipt = json!({
                "id": request_id,
                "state": "REJECTED",
                "status": "REJECTED",
                "command": intent_record.command,
                "workspace": intent_record.workspace,
                "exitCode": 125,
                "signal": null,
                "reason": RK_ADMISSION_UNCERTAIN,
                "error": format!("{RK_ADMISSION_UNCERTAIN}: the broker stopped while this request was being admitted (epoch {epoch}); whether admission began external work is unknown, so it was not replayed; submit it again under a new id"),
                // An intent that never held a fingerprint signs none: a later submit under the id is then UNKNOWN, never equal.
                "requestFingerprint": if fingerprint.is_empty() { Value::Null } else { json!(fingerprint) },
                "admissionIntent": { "state": recorded_state, "epoch": epoch },
                "cache": { "mode": "direct", "status": "NOT_APPLICABLE", "delta": null },
                "cancellation": null,
                "coalescedClients": 0,
                "submittedAt": iso(intent_record.submitted_at_ms),
                "terminalAt": now,
                "output": { "bytes": 0, "digest": "", "head": "", "tail": "" },
            });
            match self.state.write_receipt(&request_id, receipt) {
                Ok(_) => {
                    refused += 1;
                    self.admissions_reconciled.fetch_add(1, Ordering::SeqCst);
                    self.log(json!({ "type": "ADMISSION_INTENT_RECONCILED", "id": request_id, "epoch": epoch, "state": recorded_state, "outcome": "refused-not-replayed" }));
                    if let Err(error) = self.state.journal_remove(&intent_record.id) {
                        self.log(json!({ "type": "ADMISSION_INTENT_REMOVE_FAILED", "id": request_id, "error": error.message }));
                    }
                }
                // The intent stays, still reported as uncertain: never dropped without the receipt that refuses it.
                Err(error) => self.log(json!({ "type": "ADMISSION_INTENT_RECONCILE_FAILED", "id": request_id, "error": error.message })),
            }
        }
        (resolved, refused)
    }

    /// A request left by a stopped broker is interrupted, regardless of command purity. Only explicit
    /// resubmission starts new work. Returns false when durability failed, leaving its journal record.
    fn write_interrupted(&self, record: &JournalRecord) -> bool {
        let receipt = interrupted_receipt(record, self.now());
        match self.state.write_receipt(&record.id, receipt) {
            Ok(_) => {
                self.journal_forget(&record.id);
                self.log(json!({ "type": "JOURNAL_INTERRUPTED", "id": record.id, "command": record.command }));
                true
            }
            Err(error) => {
                self.log(json!({ "type": "JOURNAL_INTERRUPTED_RECEIPT_FAILED", "id": record.id, "error": error.message }));
                false
            }
        }
    }

    /// A `cargo test` root its run cap stopped, whose receipt the broker died before writing: the live cap receipt,
    /// rebuilt from the journaled mark (never from the current config) and marked `recoveredFromJournal`, then the
    /// record goes. If the receipt cannot be written the record stays for the next start, which still never runs it.
    fn write_test_run_capped(&self, record: &JournalRecord, mark: TestRunCapMark) -> bool {
        let now = iso(self.now());
        let reason = "test-run-cap";
        let cap_code = "RK_TEST_RUN_CAP";
        // Migration reader only: never start a new two-pass or capped test job.
        let test_run = json!({ "capMs": mark.cap_ms, "runStartedAtMs": mark.run_started_at_ms, "cappedAtMs": mark.capped_at_ms, "capped": true, "journalMarked": true });
        let receipt = json!({
            "id": record.id,
            "state": "CANCELLED",
            "status": "CANCELLED",
            "command": record.command,
            "workspace": record.workspace,
            "exitCode": STALL_EXIT_CODE,
            "signal": null,
            "reason": cap_code,
            "error": format!("{cap_code}: the test run passed its cap; the broker stopped before the receipt, and a capped run is never re-run; {}", "run the gate again under a new request id"),
            "cancelReason": cancel_kind_for(reason),
            "cancellation": { "source": provenance_for(reason), "reason": reason, "cancelReason": cancel_kind_for(reason), "requester": { "kind": "broker", "reason": reason, "detail": "the test run passed its cap; the broker stopped before the receipt" } },
            "testRun": test_run,
            "recoveredFromJournal": true,
            "processOwnership": recovered_ownership(record),
            "startedAt": record.process.and_then(|process| process.start_time_ms).map(iso),
            "reap": recovered_reap(record),
            "resumes": record.resumes,
            "requestFingerprint": request_fingerprint(&record.request),
            "cache": { "mode": "direct", "status": "NOT_APPLICABLE", "delta": null },
            "coalescedClients": 0,
            "submittedAt": iso(record.submitted_at_ms),
            "terminalAt": now,
            "output": { "bytes": 0, "digest": "", "head": "", "tail": "" },
        });
        match self.state.write_receipt(&record.id, receipt) {
            Ok(_) => {
                self.journal_forget(&record.id);
                self.log(json!({ "type": "JOURNAL_TEST_RUN_CAPPED", "id": record.id, "command": record.command }));
                true
            }
            Err(error) => {
                self.log(json!({ "type": "JOURNAL_CAP_RECEIPT_FAILED", "id": record.id, "error": error.message }));
                false
            }
        }
    }

    // ---- cutover hold -----------------------------------------------------------------------------------------

    /// Where a root may not start while a cutover holds the broker. `past_gate` is claimed first and the fence
    /// looked at second, so a `DRAIN_STATUS` probe either sees the job running or the job sees the fence.
    pub(super) fn try_pass_gate(&self, job: &Arc<Mutex<Job>>) -> bool {
        let id = lock(job).id.clone();
        self.set_past_gate(&id, true);
        // An earlier registered root may still be resolving its adopted target before joining the
        // scheduler. Its canonical workspace order already exists & must not be overtaken here.
        let (order, classes) = {
            let live = lock(job);
            (live.admission_seq, live.exclusive.iter().filter(|class| class.starts_with("workspace:")).cloned().collect::<Vec<_>>())
        };
        let jobs: Vec<_> = if classes.is_empty() { Vec::new() } else { self.table().jobs.values().cloned().collect() };
        let earlier = jobs.into_iter().find_map(|other| {
            if Arc::ptr_eq(job, &other) {
                return None;
            }
            let other = lock(&other);
            (other.admission_seq < order && other.state == JobState::Queued && other.exclusive.iter().any(|class| classes.contains(class))).then(|| other.id.clone())
        });
        if let Some(earlier) = earlier {
            self.set_past_gate(&id, false);
            let mut live = lock(job);
            // Entered once per hold, as `cutover-hold` is: every scheduler pass lands here while the earlier root waits, and a step per
            // pass grew one receipt's timeline to 20,606 entries (1.6 MB, past the client's 1 MiB frame; Mac, 2026-11-07).
            let announced = live.hold.as_ref().is_some_and(|hold| hold["reason"] == "workspace-admission-order");
            if !announced {
                live.enter_step("workspace-admission-order", self.now());
            }
            live.hold = Some(json!({ "id": earlier, "reason": "workspace-admission-order" }));
            return false;
        }
        if !self.hold_active() {
            let mut live = lock(job);
            if live.hold.as_ref().is_some_and(|hold| hold["reason"] == "cutover-hold" || hold["reason"] == "workspace-admission-order") {
                live.hold = None;
            }
            return true;
        }
        self.set_past_gate(&id, false);
        {
            let mut live = lock(job);
            let announced = live.hold.as_ref().is_some_and(|hold| hold["reason"] == "cutover-hold");
            if !announced {
                live.enter_step("cutover-hold", self.now());
                self.log(json!({ "type": "CUTOVER_HOLD", "id": id }));
            }
            live.hold = Some(json!({ "id": Value::Null, "reason": "cutover-hold" }));
        }
        false
    }

    pub(super) fn set_past_gate(&self, id: &str, value: bool) {
        if let Some(meta) = self.metas().get_mut(id) {
            meta.past_gate = value;
        }
    }

    /// Running summaries include nested jobs & terminal jobs whose process death remains unproven. Residents
    /// are reported separately; persisted pins, queued jobs & receipts are covered by drain_census.
    pub(super) fn running_summaries(&self) -> (Vec<Value>, usize) {
        let queue = self.queue_index();
        let past: HashSet<String> = self.metas().iter().filter(|(_, meta)| meta.past_gate).map(|(id, _)| id.clone()).collect();
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let (mut running, mut resident) = (Vec::new(), 0usize);
        for job in &jobs {
            let live = lock(job);
            if !live.is_live() && !live.tree_unreaped {
                continue;
            }
            if live.state == JobState::Resident {
                resident += 1;
            } else if live.tree_unreaped || live.state != JobState::Queued || past.contains(&live.id) {
                running.push(self.job_summary(&live, &queue));
            }
        }
        running.sort_by(|a, b| a["submittedAt"].as_str().cmp(&b["submittedAt"].as_str()));
        (running, resident)
    }

    /// Root jobs still waiting for a permit or held.
    pub(super) fn queued_roots(&self) -> usize {
        let past: HashSet<String> = self.metas().iter().filter(|(_, meta)| meta.past_gate).map(|(id, _)| id.clone()).collect();
        self.table()
            .jobs
            .values()
            .filter(|job| {
                let live = lock(job);
                live.is_live() && live.parent_id.is_none() && live.state == JobState::Queued && !past.contains(&live.id)
            })
            .count()
    }

    // ---- stopping ---------------------------------------------------------------------------------------------

    /// How long [`Inner::stop_jobs`] waits for in-flight admissions, and why: until the live drain fence's switch deadline
    /// (broker clock), capped at [`ADMISSION_DRAIN_CAP`]; [`JOB_DRAIN_DEADLINE`] when no fence or no deadline is readable.
    pub(super) fn admission_wait_bound(&self) -> (Duration, &'static str) {
        let control_root = Path::new(self.config.broker.control_root.as_deref().unwrap_or(&self.config.broker.external_root.path));
        match rustright_service::cutover::live_cutover_fence(control_root) {
            Ok(Some(rustright_service::cutover::LiveFence { deadline_ms: Some(deadline_ms), .. })) => (admission_bound_for_deadline(deadline_ms, self.clock.now_ms()), "fence-deadline"),
            _ => (JOB_DRAIN_DEADLINE, "default"),
        }
    }

    /// Shutdown cancels queued, running, nested & resident jobs. Receipts settle normally; unfinished
    /// records remain interrupted work for restart recovery, never replay candidates.
    pub(super) async fn stop_jobs(self: &Arc<Self>) {
        // Requests still being normalised or journaled are not in the table yet (or not durable yet). `stopping` is already set, so
        // each one is refused at its table insertion or, past it, is in the census below; wait for them to settle (bounded) so the
        // census is complete, and report any that outlast the bound.
        // The bound follows the cutover switch deadline when a live drain fence carries one (RA-15): an admission still parked
        // when a fixed 10 s passed would otherwise be abandoned while the installer is still entitled to the broker's answer.
        // The stop closes the admission epoch: an intent written before it is refused at the table, whatever the order of events.
        let closed_epoch = self.admission_epoch.fetch_add(1, Ordering::SeqCst);
        let (admission_bound, bound_source) = self.admission_wait_bound();
        self.log(json!({ "type": "SHUTDOWN_ADMISSION_WAIT", "boundMs": admission_bound.as_millis() as u64, "source": bound_source }));
        if !drain_with_deadline(admission_bound, || self.admitting.load(std::sync::atomic::Ordering::SeqCst) > 0).await {
            self.log(json!({
                "type": "SHUTDOWN_ADMISSION_TIMEOUT",
                "deadlineMs": admission_bound.as_millis() as u64,
                "boundSource": bound_source,
                "admitting": self.admitting.load(std::sync::atomic::Ordering::SeqCst),
            }));
            // Gave up: whatever is still being admitted keeps its intent as UNKNOWN in the journal, for the next broker to reconcile
            // and for the installer to read (`DRAIN_STATUS.uncertainAdmissions`). Never dropped silently.
            let unknown = mark_open_admissions_unknown(self, "stop-timeout");
            self.log(json!({ "type": "SHUTDOWN_ADMISSIONS_UNKNOWN", "closedEpoch": closed_epoch, "unknown": unknown }));
        }
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        for job in &jobs {
            if lock(job).terminal.is_none() {
                self.request_cancel(job, "broker-shutdown", Some("OPERATOR_CANCEL"));
                self.watch_cancelled_job(job);
            }
        }
        let pending = || {
            self.table().jobs.values().any(|job| {
                let live = lock(job);
                live.terminal.is_none() || live.tree_unreaped
            })
        };
        if !drain_with_deadline(JOB_DRAIN_DEADLINE, pending).await {
            self.log(json!({ "type": "SHUTDOWN_DRAIN_TIMEOUT", "deadlineMs": JOB_DRAIN_DEADLINE.as_millis() as u64, "reason": "terminal receipt or process death still pending" }));
        }
    }

    // ---- clients ----------------------------------------------------------------------------------------------

    /// The last attached client of `job` went away. With a grace the job is cancelled only if nobody came back
    /// for that long; with none, at once.
    pub(super) fn schedule_abandon(self: &Arc<Self>, job: &Arc<Mutex<Job>>) {
        let gate_owned = {
            let live = lock(job);
            live.gate_binding.is_some()
        };
        let grace = Duration::from_millis(abandon_grace_ms(self.disconnect_grace_ms, gate_owned));
        if grace.is_zero() {
            self.request_cancel(job, "client-disconnected", None);
            return;
        }
        let (id, detached) = (lock(job).id.clone(), Instant::now());
        if let Some(meta) = self.metas().get_mut(&id) {
            meta.last_detach = Some(detached);
        }
        let (inner, job) = (self.clone(), job.clone());
        tokio::spawn(async move {
            tokio::time::sleep(grace).await;
            if inner.stopping.load(Ordering::SeqCst) {
                return;
            }
            // Someone re-attached and left again since: that departure has its own timer.
            let latest = inner.metas().get(&id).and_then(|meta| meta.last_detach);
            if latest.is_some_and(|latest| latest != detached) {
                return;
            }
            let abandoned = {
                let live = lock(&job);
                live.parent_id.is_none()
                    && live.terminal.is_none()
                    && live.is_live()
                    && live.phase != "FINALIZING"
                    && !live.outlives_clients
                    && live.cancel_reason.is_none()
                    && !live.subscribers.iter().any(|watcher| !watcher.is_closed())
            };
            if abandoned {
                inner.log(json!({ "type": "ABANDON_GRACE_EXPIRED", "id": id, "graceMs": grace.as_millis() as u64 }));
                inner.request_cancel(&job, "client-disconnected", None);
            }
        });
    }
}

fn receipt_proves_terminal_tree(receipt: &Value) -> bool {
    if receipt.get("reap") == Some(&Value::Null) {
        return receipt.get("processOwnership") == Some(&Value::Null) && receipt.get("startedAt") == Some(&Value::Null);
    }
    receipt.get("reap").and_then(|proof| serde_json::from_value::<ReapReport>(proof.clone()).ok()).is_some_and(|proof| proof.is_complete())
}

/// These fields are generated only after end_journal_predecessor proved the recorded tree gone.
/// No process was spawned for an unstarted record, so its proof stays null instead of inventing a reap.
fn recovered_reap(record: &JournalRecord) -> Option<ReapReport> {
    record.process.map(|_| ReapReport { status: ReapState::Reaped, reaped: true, escalated: false, reason: Some("journal-predecessor-ended; escalation history unavailable".to_owned()) })
}

fn recovered_ownership(record: &JournalRecord) -> Option<Value> {
    record.process.map(|process| json!({ "pid": process.pid, "startTimeMs": process.start_time_ms, "processGroupId": process.pid, "native": process.native }))
}

/// Durable restart outcome; command purity never changes whether recovery may execute work.
fn interrupted_receipt(record: &JournalRecord, now_ms: u64) -> Value {
    let cancel = record.request.get("brokerCancellation");
    let reason = cancel.and_then(|value| value["reason"].as_str());
    let state = if reason.is_some_and(is_deadline_reason) {
        "TIMED_OUT"
    } else if cancel.is_some() {
        "CANCELLED"
    } else {
        "INTERRUPTED"
    };
    let cancellation = reason
        .map(|reason| {
            let requester = cancel.and_then(|value| value.get("requester")).cloned().unwrap_or_else(|| requester_for(reason, None, Some("recorded before this broker version kept requesters; the cancel was journaled, then the broker stopped".to_owned())));
            json!({ "source": cancel.and_then(|value| value["source"].as_str()).unwrap_or_else(|| provenance_for(reason)), "reason": reason, "cancelReason": cancel_kind_for(reason), "requester": requester })
        });
    json!({
        "id": record.id,
        "state": state,
        "status": state,
        "command": record.command,
        "workspace": record.workspace,
        "exitCode": if state == "CANCELLED" { 130 } else { 125 },
        "signal": null,
        "reason": reason.unwrap_or(RK_INTERRUPTED),
        "error": format!("{RK_INTERRUPTED}: broker stopped before this request completed; submit it under a new id to retry"),
        "idempotency": if record.idempotency == Idempotency::NonIdempotent { "non-idempotent" } else { "idempotent" },
        "resumes": record.resumes,
        "requestFingerprint": request_fingerprint(&record.request),
        "cache": { "mode": "direct", "status": "NOT_APPLICABLE", "delta": null },
        "cancelReason": reason.map(cancel_kind_for),
        "cancellation": cancellation,
        "coalescedClients": 0,
        "submittedAt": iso(record.submitted_at_ms),
        "terminalAt": iso(now_ms),
        "reap": recovered_reap(record),
        "processOwnership": recovered_ownership(record),
        "startedAt": record.process.and_then(|process| process.start_time_ms).map(iso),
        "output": { "bytes": 0, "digest": "", "head": "", "tail": "" },
    })
}

// ---- owner queue control (#103) ---------------------------------------------------------------------------------

const RK_PROMOTE_APPROVAL_REQUIRED: &str = "RK_PROMOTE_APPROVAL_REQUIRED";
const RK_PROMOTE_NOT_QUEUED: &str = "RK_PROMOTE_NOT_QUEUED";

/// The scheduler priority a wire priority names.
fn scheduler_priority(priority: &str) -> rustright_scheduler::Priority {
    match priority {
        "FIRST" => rustright_scheduler::Priority::First,
        "SECOND" => rustright_scheduler::Priority::Second,
        "INTERACTIVE" => rustright_scheduler::Priority::Interactive,
        "INSTALLER" => rustright_scheduler::Priority::Installer,
        _ => rustright_scheduler::Priority::Batch,
    }
}

impl Inner {
    /// The owner's standing promotion of `repository` (`owner/name`), if one is in force at `now_ms`.
    pub(super) fn repo_promotion(&self, repository: Option<&str>, now_ms: u64) -> Option<PriorityOverride> {
        let repository = repository?.to_ascii_lowercase();
        let promotion = self.state.repo_promotions().ok()?.remove(&repository)?;
        let live = promotion.until.as_deref().and_then(rustright_service::time::parse_iso8601_utc_millis).is_none_or(|until| until > now_ms);
        live.then_some(promotion)
    }

    /// `PROMOTE` (#103): the owner moves a queued job, or every job of a repository, to the top of the queue. The
    /// promotion carries the owner's `approvedBy` note, lives in the journal record (a job) or the standing
    /// promotions (a repository) so a restart keeps it, and is announced with `PROMOTED`. It reorders the queue; it
    /// never preempts a running job.
    pub(super) fn promote(self: &Arc<Self>, request: &rustright_protocol::PromoteRequest, emit: &Emitter) -> RkResult<()> {
        let by = request.approved_by.trim();
        if by.is_empty() && !request.clear {
            return Err(coded(RK_PROMOTE_APPROVAL_REQUIRED, "PROMOTE needs the owner's approval note (--approved-by)"));
        }
        let now = self.now();
        let promotion = PriorityOverride { tier: None, priority: Some("FIRST".to_owned()), by: by.to_owned(), at: iso(now), until: request.until_ms.map(iso) };
        let target = request.target.trim();
        if target.contains('/') {
            let stored = self.state.set_repo_promotion(target, (!request.clear).then(|| promotion.clone()))?;
            let mut moved = Vec::new();
            if !request.clear {
                let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
                for job in jobs {
                    let id = {
                        let live = lock(&job);
                        let same = live.origin.as_deref().is_some_and(|origin| origin.eq_ignore_ascii_case(target));
                        if !same || live.parent_id.is_some() || live.state != JobState::Queued || live.terminal.is_some() {
                            continue;
                        }
                        live.id.clone()
                    };
                    if self.promote_job(&job, &id, &promotion) {
                        moved.push(id);
                    }
                }
            }
            self.log(json!({ "type": if request.clear { "PROMOTION_CLEARED" } else { "PROMOTED" }, "repository": target, "by": by, "until": promotion.until, "jobs": moved }));
            Self::emit_value(
                emit,
                json!({ "type": "PROMOTED", "target": target, "repository": true, "cleared": request.clear, "by": by, "until": promotion.until, "jobs": moved, "promotions": stored }),
            );
            return Ok(());
        }
        let id = self.resolve_job_id(target)?;
        let job = self.job(&id).ok_or_else(|| self.unknown_job(&id))?;
        if request.clear {
            let tier_priority = match lock(&job).tier {
                Some(1) => "FIRST",
                Some(_) => "SECOND",
                None => "BATCH",
            };
            lock(&job).priority = tier_priority;
            let requeued = self.scheduler.set_priority(&id, scheduler_priority(tier_priority));
            if let Err(error) = self.state.journal_set_override(&id, None) {
                self.log(json!({ "type": "JOURNAL_UPDATE_FAILED", "id": id, "error": error.message }));
            }
            self.log(json!({ "type": "PROMOTION_CLEARED", "id": id }));
            Self::emit_value(emit, json!({ "type": "PROMOTED", "target": id, "repository": false, "cleared": true, "requeued": requeued }));
            return Ok(());
        }
        if !self.promote_job(&job, &id, &promotion) {
            let state = lock(&job).state.wire();
            return Err(coded(RK_PROMOTE_NOT_QUEUED, format!("{RK_PROMOTE_NOT_QUEUED}: job {id} is not waiting in the queue (it is {state}); only queued work can move up")));
        }
        self.log(json!({ "type": "PROMOTED", "id": id, "by": by, "until": promotion.until }));
        Self::emit_value(emit, json!({ "type": "PROMOTED", "target": id, "repository": false, "cleared": false, "by": by, "jobs": [id] }));
        Ok(())
    }

    /// Moves one queued root to `FIRST`: job, scheduler ticket, journal record, and a `PROMOTED` job event. False
    /// when the job is no longer waiting. A job still being prepared has no ticket yet; its new priority is read
    /// when it asks for one.
    fn promote_job(&self, job: &Arc<Mutex<Job>>, id: &str, promotion: &PriorityOverride) -> bool {
        if lock(job).state != JobState::Queued {
            return false;
        }
        lock(job).priority = "FIRST";
        self.scheduler.set_priority(id, rustright_scheduler::Priority::First);
        if let Err(error) = self.state.journal_set_override(id, Some(promotion.clone())) {
            self.log(json!({ "type": "JOURNAL_UPDATE_FAILED", "id": id, "error": error.message }));
        }
        let now = self.now();
        lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "PROMOTED", "by": promotion.by, "until": promotion.until, "at": iso(now) } }));
        true
    }
}

/// Longest the admission wait follows a fence deadline: a switch budget is hours, a stop must still end.
pub(in crate::job_service) const ADMISSION_DRAIN_CAP: Duration = Duration::from_secs(120);

/// `min(deadline - now, cap)`; a deadline already past waits not at all.
pub(in crate::job_service) fn admission_bound_for_deadline(deadline_ms: u64, now_ms: u64) -> Duration {
    Duration::from_millis(deadline_ms.saturating_sub(now_ms)).min(ADMISSION_DRAIN_CAP)
}

#[cfg(test)]
#[path = "journal_reset_tests.rs"]
mod reset_tests;
