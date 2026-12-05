//! Explicit cancellation through the installed protocol. A lost listener or an acknowledgement is never a stop proof.

use super::*;
use rustright_process::ReapReport;
use rustright_protocol::{CancelRequest, CancellationSource, JobIdRequest, PauseAdmissionRequest};
use std::collections::BTreeMap;

const CANCEL_POLL_MS: u64 = 250;
const CONTROL_REPLY_MS: u64 = 10_000;

#[path = "history.rs"]
mod history;

struct CancelledRequest {
    accepted: bool,
    observed_execution: bool,
    complete: bool,
}

/// One bounded control exchange, including explicit refusals in its completion predicate.
fn control_reply(deps: &CutoverDeps<'_>, endpoint: &str, wire: &BrokerRequest, reply_type: &str, deadline: u64) -> RkResult<Value> {
    let left = deadline.saturating_sub(deps.clock.now_ms());
    if left == 0 {
        return Err(RkError::new("cancel/restart deadline expired before all durable terminal & process proofs were complete"));
    }
    let request = serde_json::to_value(wire).map_err(|error| RkError::new(error.to_string()))?;
    let events = deps.broker.exchange(endpoint, &request, Duration::from_millis(left.min(CONTROL_REPLY_MS)), &|events| {
        events.iter().any(|event| matches!(event.get("type").and_then(Value::as_str), Some("RESULT")) || event.get("type").and_then(Value::as_str) == Some(reply_type))
    })?;
    events.iter().find(|event| event.get("type").and_then(Value::as_str) == Some(reply_type)).cloned().ok_or_else(|| {
        let why = events.iter().rev().find_map(|event| event.get("error").and_then(Value::as_str)).unwrap_or("missing reply");
        RkError::new(format!("broker did not prove {reply_type}: {why}"))
    })
}

pub(super) fn cancel_and_drain(request: &CutoverRequest, deps: &CutoverDeps<'_>) -> RkResult<Drained> {
    let deadline = deps.clock.now_ms().saturating_add(request.cutover_grace_ms);
    reconcile_legacy_handover(request, false)?;
    let first = probe_drain(deps.broker, Path::new(&request.endpoint), &request.control_root, &request.runtime_root)?;
    if !first.present {
        reconcile_legacy_handover(request, true)?;
        require_empty_job_journal(&request.data_root, deps.clock, deadline)?;
        require_no_unreaped_receipts(&request.data_root, deps.clock, deadline)?;
        let thin = prove_thin_requests_drained(&request.data_root, deps.clock)?;
        return Ok(Drained { broker: BrokerDrainProof { present: false, runtime: first.runtime }, thin: Some(thin), path: DrainPath::NoBroker });
    }
    let runtime = first.runtime;
    let pause = BrokerRequest::PauseAdmission(PauseAdmissionRequest {
        protocol: INSTALLED_BROKER_PROTOCOL.to_owned(),
        runtime: runtime.for_installed_broker(),
        reason: Some("installer cancel/restart; canceled work requires explicit resubmission".to_owned()),
        holder: None,
    });
    let paused = control_reply(deps, &request.endpoint, &pause, "ADMISSION", deadline)?;
    if paused.get("paused").and_then(Value::as_bool) != Some(true) || paused.get("persistError").is_some() {
        return Err(RkError::new("broker did not durably pause admission; cancel/restart refused"));
    }
    say("admission paused; cancelling queued, running & resident requests before service stop");
    let mut cancelled: BTreeMap<String, CancelledRequest> = BTreeMap::new();
    loop {
        let drain = BrokerRequest::DrainStatus(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: runtime.for_installed_broker() });
        let status = control_reply(deps, &request.endpoint, &drain, "DRAIN_STATUS", deadline)?;
        let census = super::drain::parse_drain(status, runtime.clone())?;
        let list = BrokerRequest::List(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: runtime.for_installed_broker() });
        let listed = control_reply(deps, &request.endpoint, &list, "LIST", deadline)?;
        let recovery_complete =
            listed.pointer("/broker/recovery/complete").and_then(Value::as_bool).ok_or_else(|| RkError::new("broker cannot prove journal recovery complete before cancel/restart"))?;
        for job in &census.jobs {
            let id = job["id"].as_str().ok_or_else(|| RkError::new("drain request id is missing"))?;
            let executed = matches!(job["state"].as_str(), Some("RUNNING" | "RESIDENT"))
                || job["treeUnreaped"] == true
                || matches!(job["phase"].as_str(), Some("ACTIVE_WRITER" | "RESIDENT" | "UNREAPED_WRITER"))
                || job.get("startedAt").is_some_and(|started| !started.is_null());
            if let Some(known) = cancelled.get_mut(id) {
                if known.complete && matches!(job["state"].as_str(), Some("QUEUED" | "RUNNING" | "RESIDENT")) {
                    return Err(RkError::new(format!("terminal request {id} reappeared as live; cancel/restart refused")));
                }
                known.observed_execution |= executed;
                continue;
            }
            let wire = BrokerRequest::Cancel(CancelRequest {
                protocol: INSTALLED_BROKER_PROTOCOL.to_owned(),
                runtime: runtime.for_installed_broker(),
                id: id.to_owned(),
                source: Some(CancellationSource::OperatorCancel),
            });
            let reply = control_reply(deps, &request.endpoint, &wire, "CANCEL_REQUESTED", deadline)?;
            if reply.get("id").and_then(Value::as_str) != Some(id) {
                return Err(RkError::new("broker cancellation acknowledgement names another request"));
            }
            let accepted = reply.get("accepted").and_then(Value::as_bool).ok_or_else(|| RkError::new("broker did not confirm whether cancellation was accepted"))?;
            // The census phase predates CANCEL. Only the resulting receipt can prove which outcome won.
            cancelled.insert(id.to_owned(), CancelledRequest { accepted, observed_execution: executed, complete: false });
        }
        for (id, pending) in &mut cancelled {
            if pending.complete {
                continue;
            }
            let wire = BrokerRequest::Status(JobIdRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: runtime.for_installed_broker(), id: id.clone() });
            let status = control_reply(deps, &request.endpoint, &wire, "STATUS", deadline)?;
            if status.get("id").and_then(Value::as_str) != Some(id.as_str()) {
                return Err(RkError::new("broker status names another request"));
            }
            let state = status.get("state").and_then(Value::as_str).ok_or_else(|| RkError::new("broker status has no request state"))?;
            if matches!(state, "QUEUED" | "RUNNING" | "RESIDENT") {
                continue;
            }
            let receipt = status.get("receipt").ok_or_else(|| RkError::new(format!("terminal request {id} has no receipt")))?;
            prove_terminal_receipt(id, state, receipt, pending.accepted, pending.observed_execution)?;
            // STATUS may publish a terminal result while a failed disk write is retrying. Activation requires the durable file too.
            let path = rustright_state::receipts_dir(&request.data_root).join(format!("{id}.json"));
            match std::fs::read(&path) {
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
                Err(error) => return Err(RkError::new(format!("cannot read durable terminal receipt for {id}: {error}"))),
                Ok(bytes) => {
                    let durable: Value = serde_json::from_slice(&bytes).map_err(|error| RkError::new(format!("durable receipt for {id} is malformed: {error}")))?;
                    if &durable != receipt {
                        return Err(RkError::new(format!("durable receipt for {id} differs from broker terminal proof")));
                    }
                    pending.complete = true;
                }
            }
        }
        if census.open == 0
            && census.running == 0
            && census.resident == 0
            && census.admitting == 0
            && census.uncertain_admissions.is_empty()
            && recovery_complete
            && census.jobs.is_empty()
            && cancelled.values().all(|job| job.complete)
        {
            reconcile_legacy_handover(request, true)?;
            require_empty_job_journal(&request.data_root, deps.clock, deadline)?;
            require_no_unreaped_receipts(&request.data_root, deps.clock, deadline)?;
            let thin = prove_thin_requests_drained(&request.data_root, deps.clock)?;
            proof_time_remaining(deps.clock, deadline)?;
            let path = DrainPath::Cancelled { requests: cancelled.len() as u64 };
            say(&path.describe(request));
            return Ok(Drained { broker: BrokerDrainProof { present: true, runtime }, thin: Some(thin), path });
        }
        let left = deadline.saturating_sub(deps.clock.now_ms());
        if left == 0 {
            return Err(RkError::new(format!(
                "cancel/restart refused before service stop: open={}, running={}, resident={}, admitting={}, uncertain={:?}; terminal receipts & process proofs must all be complete",
                census.open, census.running, census.resident, census.admitting, census.uncertain_admissions
            )));
        }
        (deps.sleep_ms)(left.min(CANCEL_POLL_MS));
    }
}

/// Terminal is not synonymous with stopped: a failed reap or missing spawn evidence blocks activation.
fn prove_terminal_receipt(id: &str, state: &str, receipt: &Value, accepted_cancel: bool, observed_execution: bool) -> RkResult<()> {
    let invalid = |why: &str| RkError::new(format!("request {id} cannot prove cancel/restart safety: {why}"));
    if !matches!(state, "CANCELLED" | "SUCCEEDED" | "FAILED" | "TIMED_OUT" | "REJECTED" | "INTERRUPTED")
        || receipt.get("id").and_then(Value::as_str) != Some(id)
        || receipt.get("state").and_then(Value::as_str) != Some(state)
    {
        return Err(invalid("unknown or inconsistent terminal receipt"));
    }
    // request_cancel_by records a cancel arriving after outcome selection as lateCancelRequest;
    // finish seals it into this same receipt only when no cancellation selected the outcome.
    // This works even when the drain census saw RUNNING just before FINALIZING began (#236).
    let completed_before_cancel = receipt.get("cancellation") == Some(&Value::Null)
        && receipt.get("lateCancelRequest").is_some_and(|late| {
            ["requestedAt", "step"].iter().all(|field| late.get(*field).and_then(Value::as_str).is_some_and(|value| !value.trim().is_empty()))
                && late.get("source").and_then(|source| serde_json::from_value::<CancellationSource>(source.clone()).ok()).is_some_and(|source| source != CancellationSource::Unknown)
        });
    if accepted_cancel && state != "CANCELLED" && !completed_before_cancel {
        return Err(invalid("accepted cancellation has neither a canceled outcome nor proof completion won the race"));
    }
    if let Some(reap) = receipt.get("reap").filter(|value| !value.is_null()) {
        let reap: ReapReport = serde_json::from_value(reap.clone()).map_err(|_| invalid("malformed process-tree reap proof"))?;
        if !reap.is_complete() {
            return Err(invalid("owned process tree is unreaped or unknown; reconcile it through its owning broker, then retry cancellation"));
        }
    } else if observed_execution || receipt.get("reap") != Some(&Value::Null) || receipt.get("processOwnership") != Some(&Value::Null) || receipt.get("startedAt") != Some(&Value::Null) {
        return Err(invalid("no complete reap proof or explicit never-started evidence"));
    }
    Ok(())
}

/// Only called after activation or a proved service rollback. A durable pause survives interrupted/uncertain cutover.
pub(super) fn resume_cutover_admission(request: &CutoverRequest, deps: &CutoverDeps<'_>) -> RkResult<()> {
    let live = rustright_service::cutover::live_runtime_dir(&request.runtime_root, &request.control_root);
    let runtime = load_manifest_identity(&live.join(RUNTIME_MANIFEST_FILE))?;
    let wire = BrokerRequest::ResumeAdmission(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: runtime.for_installed_broker() });
    let reply = control_reply(deps, &request.endpoint, &wire, "ADMISSION", deps.clock.now_ms().saturating_add(request.timeout_ms))?;
    if reply.get("paused").and_then(Value::as_bool) != Some(false) || reply.get("persistError").is_some() {
        return Err(RkError::new("service is running but its durable admission pause could not be released"));
    }
    Ok(())
}

/// Legacy overlap is never inferred safe from the current listener's empty census. A dead record is cleared only after its jobs have durable stop proofs.
fn reconcile_legacy_handover(request: &CutoverRequest, settle: bool) -> RkResult<()> {
    let path = rustright_service::cutover::cutover_drain_fence_path(&request.control_root).with_file_name("handover.json");
    let invalid =
        |why: &str| RkError::new(format!("legacy ownership at {} cannot be reconciled: {why}; stop & reconcile recorded service entries, watchdogs & owned processes, then retry", path.display()));
    let bytes = match std::fs::read(&path) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(invalid(&error.to_string())),
        Ok(bytes) => bytes,
    };
    let record: Value = serde_json::from_slice(&bytes).map_err(|_| invalid("malformed handover record"))?;
    if record["schema"] != "rustright.broker-handover.v1" {
        return Err(invalid("unknown handover schema"));
    }
    let owner: rustright_core::ProcessIdentity = serde_json::from_value(record["owner"].clone()).map_err(|_| invalid("missing process identity"))?;
    match rustright_process::identity_state(&owner) {
        rustright_process::IdentityState::Gone | rustright_process::IdentityState::Reused => {}
        _ => return Err(invalid("previous broker owner is live or unverifiable")),
    }
    if !settle {
        return Ok(());
    }
    for field in ["moved", "finishing"] {
        let ids = record.get(field).and_then(Value::as_array).ok_or_else(|| invalid("missing job census"))?;
        for id in ids {
            let id = id.as_str().filter(|id| is_safe_identifier(id)).ok_or_else(|| invalid("invalid job id"))?;
            let receipt_path = rustright_state::receipts_dir(&request.data_root).join(format!("{id}.json"));
            let receipt: Value = serde_json::from_slice(&std::fs::read(&receipt_path).map_err(|_| invalid("recorded job has no durable terminal receipt"))?)
                .map_err(|_| invalid("recorded job receipt is malformed"))?;
            let state = receipt.get("state").and_then(Value::as_str).ok_or_else(|| invalid("recorded job has no terminal state"))?;
            prove_terminal_receipt(id, state, &receipt, false, false)?;
        }
    }
    if record.get("gateway").is_some_and(|gateway| !gateway.is_null()) {
        return Err(invalid("recorded legacy cache gateway needs complete ownership reconciliation"));
    }
    // Do not erase a concurrently rewritten record, even if its first owner was dead.
    if std::fs::read(&path).map_err(|error| invalid(&error.to_string()))? != bytes {
        return Err(invalid("ownership record changed during reconciliation"));
    }
    std::fs::remove_file(&path).map_err(|error| invalid(&error.to_string()))?;
    Ok(())
}

fn proof_time_remaining(clock: &dyn Clock, deadline: u64) -> RkResult<()> {
    if clock.now_ms() >= deadline {
        return Err(RkError::new("cancel/restart proof census exceeded its deadline; service stop refused"));
    }
    Ok(())
}

fn directory_entries(path: &Path, clock: &dyn Clock, deadline: u64) -> RkResult<Vec<PathBuf>> {
    proof_time_remaining(clock, deadline)?;
    match std::fs::read_dir(path) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(Vec::new()),
        Err(error) => Err(RkError::new(format!("cannot prove owned execution stopped at {}: {error}", path.display()))),
        Ok(entries) => entries
            .map(|entry| {
                proof_time_remaining(clock, deadline)?;
                entry.map(|entry| entry.path()).map_err(|error| RkError::new(error.to_string()))
            })
            .collect(),
    }
}

/// Hidden or suspended journal records must not be replayed by activation. Do not rewrite them from the installer.
fn require_empty_job_journal(data_root: &Path, clock: &dyn Clock, deadline: u64) -> RkResult<()> {
    let dir = rustright_state::build_dir(data_root).join("queued");
    for path in directory_entries(&dir, clock, deadline)? {
        if path.extension().is_some_and(|extension| extension == "json") {
            return Err(RkError::new(format!("unsettled job journal remains at {}; cancel & reconcile this request through its owning broker, then retry", path.display())));
        }
    }
    Ok(())
}

/// A terminal failure can leave an owned tree alive even after DRAIN_STATUS becomes zero.
fn require_no_unreaped_receipts(data_root: &Path, clock: &dyn Clock, deadline: u64) -> RkResult<()> {
    use std::io::Read;
    let mut history: Option<history::History> = None;
    // A receipt whose file predates the current boot is not opened (history::file_precedes_boot): no process of that job can be alive.
    let boot_ms = history::boot_ms();
    let managed = std::fs::symlink_metadata(data_root).ok();
    let mut unopened = 0u64;
    let mut expired = 0u64;
    for path in directory_entries(&rustright_state::receipts_dir(data_root), clock, deadline)? {
        proof_time_remaining(clock, deadline)?;
        if path.extension().is_none_or(|extension| extension != "json") {
            continue;
        }
        if let (Some(managed), Ok(file)) = (&managed, std::fs::symlink_metadata(&path)) {
            if history::file_precedes_boot(&file, managed, boot_ms) {
                unopened += 1;
                continue;
            }
        }
        let Some(mut file) = open_listed_receipt(&path)? else {
            expired += 1;
            continue;
        };
        let metadata = file.metadata().map_err(|error| RkError::new(error.to_string()))?;
        let mut bytes = Vec::new();
        file.read_to_end(&mut bytes).map_err(|error| RkError::new(error.to_string()))?;
        let receipt: Value = serde_json::from_slice(&bytes).map_err(|error| RkError::new(format!("cannot read owned-process history {}: {error}", path.display())))?;
        let reap = receipt.get("reap").filter(|reap| !reap.is_null());
        let complete = reap.and_then(|reap| serde_json::from_value::<ReapReport>(reap.clone()).ok()).is_some_and(|reap| reap.is_complete());
        let owned = receipt.get("processOwnership").is_some_and(|owner| !owner.is_null());
        if (reap.is_some() || owned) && !complete {
            if history.is_none() {
                history = Some(history::History::load(data_root, clock, deadline)?);
            }
            let history = history.as_ref().ok_or_else(|| RkError::new("historical ownership census unavailable"))?;
            if let Some(proof) = history.prove(&path, &bytes, &metadata, &receipt, clock, deadline)? {
                say(&format!("historical process-stop proof {}: {proof}", path.display()));
                continue;
            }
            return Err(RkError::new(format!("owned execution is unreaped or unknown in {}; stop & reconcile its recorded process tree, then retry", path.display())));
        }
    }
    if unopened > 0 {
        say(&format!("{unopened} receipt(s) written before the current boot were not opened: no process of those jobs can be alive"));
    }
    if expired > 0 {
        say(&format!("{expired} receipt(s) listed were gone when opened: the running broker's retention expired them during the census (it never expires one whose reap is open)"));
    }
    Ok(())
}

/// GB-111: a receipt that was listed but is gone when opened. The running broker's maintenance expires receipts past their age
/// (`expire_receipts`) while this census runs, and a Windows census opens every receipt, so it can take minutes. Retention never removes a
/// receipt whose reap is open or whose job is active, and the next census would not list it at all, so refusing here could only be cleared by
/// retrying: `None` (skip), not an error. Any other failure to open is still a refusal.
fn open_listed_receipt(path: &Path) -> RkResult<Option<std::fs::File>> {
    match std::fs::File::open(path) {
        Ok(file) => Ok(Some(file)),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(RkError::new(format!("cannot read owned-process history {}: {error}", path.display()))),
    }
}

// Selective adversarial evidence coverage: real successful runs cannot reliably emit malformed or contradictory stop proofs.
#[cfg(test)]
mod proof_tests {
    use super::*;

    fn receipt() -> Value {
        json!({ "id": "queued-1", "state": "CANCELLED", "processOwnership": null, "startedAt": null, "reap": null })
    }

    #[test]
    fn a_listed_receipt_the_broker_expired_is_skipped_and_any_other_open_failure_refuses() {
        let directory = tempfile::tempdir().unwrap();
        let receipt = directory.path().join("a.json");
        std::fs::write(&receipt, b"{}").unwrap();
        assert!(open_listed_receipt(&receipt).unwrap().is_some());
        // Listed, then expired by the running broker before it was opened.
        std::fs::remove_file(&receipt).unwrap();
        assert!(open_listed_receipt(&receipt).unwrap().is_none());
        // A folder where a receipt was listed is not "gone": it cannot be read and still refuses.
        let folder = directory.path().join("b.json");
        std::fs::create_dir(&folder).unwrap();
        let opened = open_listed_receipt(&folder);
        assert!(opened.is_err() || opened.as_ref().is_ok_and(|file| file.as_ref().is_some_and(|file| file.metadata().is_ok_and(|meta| meta.is_dir()))));
    }

    #[test]
    fn a_whole_census_passes_when_receipts_vanish_and_refuses_on_an_unproven_one() {
        let data = tempfile::tempdir().unwrap();
        let receipts = rustright_state::receipts_dir(data.path());
        std::fs::create_dir_all(&receipts).unwrap();
        std::fs::write(receipts.join("done.json"), serde_json::to_vec(&json!({"id": "done", "state": "SUCCEEDED", "processOwnership": null, "reap": null})).unwrap()).unwrap();
        let clock = rustright_core::SystemClock;
        let deadline = rustright_core::Clock::now_ms(&clock) + 60_000;
        assert!(require_no_unreaped_receipts(data.path(), &clock, deadline).is_ok());
        // An owned execution whose reap is open and that nothing proves stopped still refuses.
        std::fs::write(receipts.join("open.json"), serde_json::to_vec(&json!({"id": "open", "state": "RUNNING", "processOwnership": {"pid": 1}, "reap": {"reaped": false}})).unwrap()).unwrap();
        assert!(require_no_unreaped_receipts(data.path(), &clock, deadline).unwrap_err().message.contains("owned execution is unreaped or unknown"));
    }

    #[test]
    fn never_started_requires_explicit_null_spawn_evidence() {
        let receipt = receipt();
        assert!(prove_terminal_receipt("queued-1", "CANCELLED", &receipt, true, false).is_ok());
        for field in ["reap", "processOwnership", "startedAt"] {
            let mut missing = receipt.clone();
            missing.as_object_mut().unwrap().remove(field);
            assert!(prove_terminal_receipt("queued-1", "CANCELLED", &missing, true, false).is_err());
        }
        assert!(prove_terminal_receipt("queued-1", "CANCELLED", &receipt, true, true).is_err());
    }

    #[test]
    fn terminal_cancellation_needs_complete_matching_tree_proof() {
        let mut receipt = receipt();
        receipt["startedAt"] = json!("2026-11-08T00:00:00Z");
        receipt["processOwnership"] = json!({ "pid": 42 });
        receipt["reap"] = serde_json::to_value(ReapReport::verified(true)).unwrap();
        assert!(prove_terminal_receipt("queued-1", "CANCELLED", &receipt, true, true).is_ok());
        for report in
            [json!({ "status": "REAPED", "reaped": false, "escalated": true }), json!({ "status": "REAP_PENDING", "reaped": true, "escalated": true }), json!({ "reaped": true }), Value::Null]
        {
            receipt["reap"] = report;
            assert!(prove_terminal_receipt("queued-1", "CANCELLED", &receipt, true, true).is_err());
        }
    }

    #[test]
    fn recovered_interruption_requires_stop_proof_and_cannot_satisfy_accepted_cancel() {
        let mut receipt = receipt();
        receipt["state"] = json!("INTERRUPTED");
        assert!(prove_terminal_receipt("queued-1", "INTERRUPTED", &receipt, false, false).is_ok());
        assert!(prove_terminal_receipt("queued-1", "INTERRUPTED", &receipt, false, true).is_err());
        receipt["reap"] = json!({ "reaped": true, "reason": "journal-predecessor-ended" });
        assert!(prove_terminal_receipt("queued-1", "INTERRUPTED", &receipt, false, false).is_err());
        receipt["reap"] = serde_json::to_value(ReapReport::verified(false)).unwrap();
        assert!(prove_terminal_receipt("queued-1", "INTERRUPTED", &receipt, false, true).is_ok());
        assert!(prove_terminal_receipt("queued-1", "INTERRUPTED", &receipt, true, true).is_err());
    }

    #[test]
    fn cancel_acknowledgement_never_substitutes_for_terminal_cancellation() {
        let mut receipt = receipt();
        for state in ["RUNNING", "UNKNOWN", "SUCCEEDED", "FAILED"] {
            receipt["state"] = json!(state);
            assert!(prove_terminal_receipt("queued-1", state, &receipt, true, false).is_err());
        }
        receipt["state"] = json!("SUCCEEDED");
        assert!(prove_terminal_receipt("queued-1", "SUCCEEDED", &receipt, false, false).is_ok());
        assert!(prove_terminal_receipt("another-id", "SUCCEEDED", &receipt, false, false).is_err());
    }

    #[test]
    fn completion_winning_after_running_census_keeps_its_outcome_with_full_stop_proof() {
        let mut receipt = receipt();
        receipt["startedAt"] = json!("2026-11-09T00:00:00Z");
        receipt["processOwnership"] = json!({ "pid": 42 });
        receipt["reap"] = serde_json::to_value(ReapReport::verified(false)).unwrap();
        receipt["cancellation"] = Value::Null;
        receipt["lateCancelRequest"] = json!({ "requestedAt": "2026-11-09T00:00:01Z", "step": "post-checks", "source": "OPERATOR_CANCEL" });
        for state in ["SUCCEEDED", "FAILED", "TIMED_OUT"] {
            receipt["state"] = json!(state);
            assert!(prove_terminal_receipt("queued-1", state, &receipt, true, true).is_ok());
        }
        receipt["reap"] = Value::Null;
        assert!(prove_terminal_receipt("queued-1", "TIMED_OUT", &receipt, true, true).is_err());
        receipt["reap"] = json!({ "status": "REAP_PENDING", "reaped": false, "escalated": true });
        assert!(prove_terminal_receipt("queued-1", "TIMED_OUT", &receipt, true, true).is_err());
    }

    #[test]
    fn completion_race_requires_brokers_consistent_late_cancel_evidence() {
        let mut receipt = receipt();
        receipt["state"] = json!("SUCCEEDED");
        receipt["cancellation"] = Value::Null;
        receipt["reap"] = serde_json::to_value(ReapReport::verified(false)).unwrap();
        let late = json!({ "requestedAt": "2026-11-09T00:00:01Z", "step": "post-checks", "source": "OPERATOR_CANCEL" });
        for field in ["requestedAt", "step", "source"] {
            let mut missing = late.clone();
            missing.as_object_mut().unwrap().remove(field);
            receipt["lateCancelRequest"] = missing;
            assert!(prove_terminal_receipt("queued-1", "SUCCEEDED", &receipt, true, true).is_err());
        }
        receipt["lateCancelRequest"] = late;
        receipt["cancellation"] = json!({ "source": "OPERATOR_CANCEL" });
        assert!(prove_terminal_receipt("queued-1", "SUCCEEDED", &receipt, true, true).is_err());
        receipt["cancellation"] = Value::Null;
        receipt["lateCancelRequest"]["source"] = json!("UNKNOWN");
        assert!(prove_terminal_receipt("queued-1", "SUCCEEDED", &receipt, true, true).is_err());
    }
}
