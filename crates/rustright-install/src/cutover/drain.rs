//! The drain: what the running broker is asked, how long the cutover waits for its jobs, and the budget the fence records.

use super::*;

/// Loads the candidate identity from a manifest path. A missing manifest means the source
/// identity, as Node's `loadRuntimeIdentity` does. Only the identity fields are read, so a
/// Node runtime's manifest (no `clientBinary`/`brokerBinary`) works: the first Rust cutover
/// drains a Node broker.
pub fn load_manifest_identity(path: &Path) -> RkResult<RuntimeIdentity> {
    match std::fs::read_to_string(path) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(SOURCE_RUNTIME_IDENTITY.clone()),
        Err(error) => Err(RkError::new(error.to_string())),
        Ok(text) => serde_json::from_str::<RuntimeIdentity>(&text).map_err(|error| RkError::new(format!("runtime manifest is malformed: {error}"))),
    }
}

/// Sends `DRAIN_STATUS` and returns the events up to and including its reply: the `HANDSHAKE` first, then
/// `DRAIN_STATUS`. Node `sendJobCommand` with `completeOn: DRAIN_STATUS`.
fn drain_events(broker: &dyn BrokerTransport, endpoint: &Path, request: &BrokerRequest) -> RkResult<Vec<Value>> {
    let value = serde_json::to_value(request).map_err(|error| RkError::new(error.to_string()))?;
    let events =
        broker.exchange(&endpoint.to_string_lossy(), &value, Duration::from_millis(10_000), &|events| events.iter().any(|event| event.get("type").and_then(Value::as_str) == Some("DRAIN_STATUS")))?;
    if events.iter().any(|event| event.get("type").and_then(Value::as_str) == Some("DRAIN_STATUS")) {
        Ok(events)
    } else if events.is_empty() {
        Err(RkError::new(format!("{BROKER_UNAVAILABLE} no DRAIN_STATUS reply")))
    } else {
        // A broker answered (a HANDSHAKE, a refusal) but gave no drain status: it is running, so it is never read as absent,
        // which would skip the drain and stop its jobs.
        let refusal = events.iter().find_map(|event| event.get("error").and_then(Value::as_str)).unwrap_or("no DRAIN_STATUS reply");
        Err(RkError::new(format!("the running broker answered without a drain status: {refusal}")))
    }
}

/// Sends `DRAIN_STATUS` and returns its reply. Node `sendJobCommand` with `completeOn: DRAIN_STATUS`.
pub fn drain_status(broker: &dyn BrokerTransport, endpoint: &Path, request: &BrokerRequest) -> RkResult<Value> {
    drain_events(broker, endpoint, request)?
        .into_iter()
        .find(|event| event.get("type").and_then(Value::as_str) == Some("DRAIN_STATUS"))
        .ok_or_else(|| RkError::new(format!("{BROKER_UNAVAILABLE} no DRAIN_STATUS reply")))
}

/// Complete census of accepted requests before a service can stop.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DrainProbe {
    pub present: bool,
    pub running: u64,
    pub open: u64,
    pub admitting: u64,
    pub resident: u64,
    pub uncertain_admissions: Vec<String>,
    pub admissions_reconciled: u64,
    pub jobs: Vec<Value>,
    pub runtime: RuntimeIdentity,
}

/// An absent listener is only informational here. Once cancellation starts, losing contact is a failure.
pub fn probe_drain(broker: &dyn BrokerTransport, endpoint: &Path, control_root: &Path, runtime_root: &Path) -> RkResult<DrainProbe> {
    let live = rustright_service::cutover::live_runtime_dir(runtime_root, control_root);
    let runtime = load_manifest_identity(&live.join(RUNTIME_MANIFEST_FILE))?;
    let request = BrokerRequest::DrainStatus(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: runtime.for_installed_broker() });
    match drain_status(broker, endpoint, &request) {
        Ok(status) => parse_drain(status, runtime),
        Err(error) if error.message.starts_with(BROKER_UNAVAILABLE) => {
            Ok(DrainProbe { present: false, running: 0, open: 0, admitting: 0, resident: 0, uncertain_admissions: Vec::new(), admissions_reconciled: 0, jobs: Vec::new(), runtime })
        }
        Err(error) => Err(error),
    }
}

/// Missing census fields are unknown, never zero. Installed brokers already expose this wire shape.
pub(super) fn parse_drain(status: Value, runtime: RuntimeIdentity) -> RkResult<DrainProbe> {
    let invalid = || RkError::new("broker cannot prove cancel/restart safety: incomplete or inconsistent DRAIN_STATUS census");
    let count = |key: &str| status.get(key).and_then(Value::as_u64).ok_or_else(invalid);
    let open = count("open")?;
    let running = count("running")?;
    let admitting = count("admitting")?;
    let resident = count("resident")?;
    let admissions_reconciled = count("admissionsReconciled")?;
    let uncertain_admissions = status
        .get("uncertainAdmissions")
        .and_then(Value::as_array)
        .ok_or_else(invalid)?
        .iter()
        .map(|id| id.as_str().filter(|id| !id.is_empty()).map(str::to_owned).ok_or_else(invalid))
        .collect::<RkResult<Vec<_>>>()?;
    let jobs = status.get("inFlight").and_then(Value::as_array).ok_or_else(invalid)?.clone();
    let mut ids = std::collections::BTreeSet::new();
    for job in &jobs {
        let id = job.get("id").and_then(Value::as_str).filter(|id| !id.is_empty()).ok_or_else(invalid)?;
        if id.starts_with("persisted:") && job["phase"] == "UNREAPED_WRITER" {
            return Err(RkError::new(format!(
                "broker reports persisted ownership {id} without a cancellable request id (workspace {}, pin {}); reconcile its recorded process tree through its owning broker, then retry cancel/restart",
                job["workspaceKey"], job["pin"]
            )));
        }
        if !is_safe_identifier(id) || !ids.insert(id) {
            return Err(invalid());
        }
        match job.get("state").and_then(Value::as_str) {
            Some("QUEUED" | "RUNNING" | "RESIDENT") => {}
            Some("CANCELLED" | "SUCCEEDED" | "FAILED" | "TIMED_OUT" | "REJECTED" | "INTERRUPTED") if job["treeUnreaped"] == true => {}
            Some("PENDING") if matches!(job.get("phase").and_then(Value::as_str), Some("JOURNALED" | "ACTIVE_WRITER" | "RESIDENT" | "UNREAPED_WRITER")) => {}
            _ => return Err(invalid()),
        }
    }
    // Counts are sampled independently by installed brokers, so a moving census may disagree. It cannot pass as empty.
    if open == 0 && (!jobs.is_empty() || running != 0 || resident != 0 || admitting != 0) {
        return Err(invalid());
    }
    Ok(DrainProbe { present: true, running, open, admitting, resident, uncertain_admissions, admissions_reconciled, jobs, runtime })
}

/// Cancellation bound, including durable terminal receipts & complete process-tree proofs (30 minutes).
pub const DEFAULT_CUTOVER_GRACE_MS: u64 = 1_800_000;

/// The time the fence's switch budget reserves for a rollback after the drain bound (30 minutes, as the service crate's default budget does).
pub const CUTOVER_ROLLBACK_MARGIN_MS: u64 = 1_800_000;

/// The phase a fence moves to when the cutover starts to roll back (the service crate's `set_cutover_phase` names it; clients read it).
const FENCE_PHASE_ROLLBACK: &str = "rollback";

/// The phase a fence moves to once the drain is over and the cutover is about to stop the old broker, swap, probe and restart.
pub(super) const FENCE_PHASE_ACTIVATE: &str = "activate";

/// Records the actual phase the cutover is in on its fence, so a client (and the next operator) reads where a cutover that dies stopped. The deadline is
/// left as it is: it is the one absolute switch deadline. A fence that cannot be updated is reported and never stops the cutover.
pub(super) fn mark_phase(fence: &CutoverDrainFence, phase: &str) {
    if let Err(error) = set_cutover_phase(fence, phase, None) {
        say(&format!("the cutover fence could not be moved to the {phase} phase: {}", error.message));
    }
}

/// The switch budget the cutover fence records: the drain bound and the rollback margin. The only place the budget is computed, from the same
/// flag the drain itself waits by, so the deadline clients read never disagrees with the drain.
pub fn switch_budget_ms(cutover_grace_ms: u64) -> u64 {
    cutover_grace_ms.saturating_add(CUTOVER_ROLLBACK_MARGIN_MS)
}

/// The budget of a fence that only waits for `drain_timeout_ms` (restart, uninstall): the legacy drain bound and the rollback margin.
pub fn drain_budget_ms(drain_timeout_ms: u64) -> u64 {
    drain_timeout_ms.saturating_add(CUTOVER_ROLLBACK_MARGIN_MS)
}

/// Moves the fence to the `rollback` phase with a new deadline of the rollback margin from now, so a client waiting on the fence sees the bound of the
/// rollback, not the stale drain bound. A fence that cannot be updated is reported and never stops the rollback.
pub(super) fn mark_rollback(fence: &CutoverDrainFence, clock: &dyn Clock) {
    let deadline = clock.now_ms().saturating_add(CUTOVER_ROLLBACK_MARGIN_MS);
    if let Err(error) = set_cutover_phase(fence, FENCE_PHASE_ROLLBACK, Some(deadline)) {
        say(&format!("the cutover fence could not be moved to the rollback phase: {}", error.message));
    }
}

/// Which cancellation/restart proof a cutover recorded.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum DrainPath {
    NoBroker,
    Cancelled { requests: u64 },
}

impl DrainPath {
    pub fn describe(&self, _request: &CutoverRequest) -> String {
        match self {
            Self::NoBroker => "no broker was listening; thin requests were clear".to_owned(),
            Self::Cancelled { requests } => format!("cancel/restart: {requests} request(s) have durable terminal receipts & complete stop proofs; explicit resubmission required"),
        }
    }
}

pub(super) struct Drained {
    pub(super) broker: BrokerDrainProof,
    pub(super) thin: Option<ThinDrain>,
    pub(super) path: DrainPath,
}

/// With the runtime fence raised, pause admission & explicitly cancel all broker-owned work before service stop.
pub(super) fn drain_for_cutover(request: &CutoverRequest, deps: &CutoverDeps<'_>) -> RkResult<Drained> {
    cancel_and_drain(request, deps)
}

/// Open requests the running broker reports on `DRAIN_STATUS`. An absent broker has none open.
/// Node `drainProbe`. The identity is the one the fixed `<runtime root>/runtime` manifest names (or, on a host not yet
/// cut over to the runtime root, the runtime under the control root: `runtime`, or the legacy `runtime-current`), or
/// the source identity.
pub fn broker_open_requests(broker: &dyn BrokerTransport, endpoint: &Path, control_root: &Path, runtime_root: &Path) -> RkResult<u64> {
    let live = rustright_service::cutover::live_runtime_dir(runtime_root, control_root);
    let identity = load_manifest_identity(&live.join(RUNTIME_MANIFEST_FILE))?;
    let request = BrokerRequest::DrainStatus(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: identity.for_installed_broker() });
    match drain_status(broker, endpoint, &request) {
        Ok(status) => status.get("open").and_then(Value::as_u64).ok_or_else(|| RkError::new("broker returned an invalid drain status")),
        Err(error) if error.message.starts_with(BROKER_UNAVAILABLE) => Ok(0),
        Err(error) => Err(error),
    }
}

/// The running broker's whole `DRAIN_STATUS` answer, for a restart of the same runtime (`restart::restart_drain` reads it). An absent broker
/// has nothing open. Same request and identity as [`broker_open_requests`].
pub fn broker_drain_status(broker: &dyn BrokerTransport, endpoint: &Path, control_root: &Path, runtime_root: &Path) -> RkResult<Value> {
    let live = rustright_service::cutover::live_runtime_dir(runtime_root, control_root);
    let identity = load_manifest_identity(&live.join(RUNTIME_MANIFEST_FILE))?;
    let request = BrokerRequest::DrainStatus(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: identity.for_installed_broker() });
    match drain_status(broker, endpoint, &request) {
        Ok(status) => Ok(status),
        Err(error) if error.message.starts_with(BROKER_UNAVAILABLE) => Ok(serde_json::json!({ "type": "DRAIN_STATUS", "open": 0, "inFlight": [] })),
        Err(error) => Err(error),
    }
}

#[cfg(test)]
mod census_tests {
    use super::*;

    fn empty() -> Value {
        json!({ "type": "DRAIN_STATUS", "open": 0, "running": 0, "admitting": 0, "resident": 0,
            "uncertainAdmissions": [], "admissionsReconciled": 0, "inFlight": [] })
    }

    #[test]
    fn absent_census_fields_never_become_zero() {
        assert!(parse_drain(empty(), SOURCE_RUNTIME_IDENTITY.clone()).is_ok());
        let mut reconciled = empty();
        reconciled["admissionsReconciled"] = json!(3);
        assert_eq!(parse_drain(reconciled, SOURCE_RUNTIME_IDENTITY.clone()).unwrap().admissions_reconciled, 3);
        let mut invalid = empty();
        invalid["admissionsReconciled"] = json!(true);
        assert!(parse_drain(invalid, SOURCE_RUNTIME_IDENTITY.clone()).is_err());
        for field in ["open", "running", "admitting", "resident", "uncertainAdmissions", "admissionsReconciled", "inFlight"] {
            let mut sparse = empty();
            sparse.as_object_mut().unwrap().remove(field);
            assert!(parse_drain(sparse, SOURCE_RUNTIME_IDENTITY.clone()).is_err(), "{field}");
        }
    }

    #[test]
    fn zero_open_cannot_hide_running_resident_or_admitting_work() {
        for field in ["running", "resident", "admitting"] {
            let mut inconsistent = empty();
            inconsistent[field] = json!(1);
            assert!(parse_drain(inconsistent, SOURCE_RUNTIME_IDENTITY.clone()).is_err());
        }
        let mut inconsistent = empty();
        inconsistent["inFlight"] = json!([{ "id": "running-1", "state": "RUNNING" }]);
        assert!(parse_drain(inconsistent, SOURCE_RUNTIME_IDENTITY.clone()).is_err());
    }
}

#[cfg(test)]
mod recovered_census_tests {
    use super::*;

    fn census(job: Value) -> Value {
        json!({ "type": "DRAIN_STATUS", "open": 1, "running": 1, "admitting": 0, "resident": 0,
            "uncertainAdmissions": [], "admissionsReconciled": 0, "inFlight": [job] })
    }

    #[test]
    fn recovered_and_unreaped_requests_remain_cancellable_instead_of_malformed() {
        for state in ["CANCELLED", "FAILED", "INTERRUPTED"] {
            assert!(parse_drain(census(json!({ "id": "prior-1", "state": state, "treeUnreaped": true })), SOURCE_RUNTIME_IDENTITY.clone()).is_ok());
        }
        for phase in ["JOURNALED", "ACTIVE_WRITER", "RESIDENT", "UNREAPED_WRITER"] {
            assert!(parse_drain(census(json!({ "id": "prior-1", "state": "PENDING", "phase": phase })), SOURCE_RUNTIME_IDENTITY.clone()).is_ok());
        }
        assert!(parse_drain(census(json!({ "id": "prior-1", "state": "PENDING" })), SOURCE_RUNTIME_IDENTITY.clone()).is_err());
        assert!(parse_drain(census(json!({ "id": "prior-1", "state": "CANCELLED" })), SOURCE_RUNTIME_IDENTITY.clone()).is_err());
    }

    #[test]
    fn anonymous_persisted_pin_requires_actionable_tree_reconciliation() {
        let error = parse_drain(
            census(json!({ "id": "persisted:workspace-1:pin-1", "state": "PENDING", "phase": "UNREAPED_WRITER", "workspaceKey": "workspace-1", "pin": "pin-1" })),
            SOURCE_RUNTIME_IDENTITY.clone(),
        )
        .unwrap_err();
        assert!(error.message.contains("without a cancellable request id"));
        assert!(error.message.contains("reconcile its recorded process tree"));
    }
}
