//! Request messages a client sends to the broker. Each connection carries one
//! JSON line. Shapes follow `createManagedAgentRequest` and `createJobCommand`
//! in `build-control-clients`, and the envelope checks in `thin-job-service`.

use crate::identity::RuntimeIdentity;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use std::collections::BTreeMap;
use std::fmt;

/// Registered build frontends (`FRONTENDS`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Frontend {
    Cargo,
    Swiftpm,
    NodePnpm,
    NodeGyp,
    Cmake,
    Make,
    RawCompiler,
    /// A broker-registered adapter (`docs/contracts/attested-runs.md`).
    Adapter,
}

/// Request profiles (`PROFILES`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum Profile {
    ManagedAgent,
    StrictSystem,
}

/// Scheduling priority (`BUILD_PRIORITIES`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum BuildPriority {
    Installer,
    Interactive,
    Batch,
}

/// Evidence class (`normalizeEvidenceClass`). An absent value means `class2`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum EvidenceClass {
    Class1,
    Class2,
}

impl EvidenceClass {
    /// The class a request runs under when it does not name one.
    pub fn or_default(value: Option<Self>) -> Self {
        value.unwrap_or(Self::Class2)
    }
}

/// Cancellation provenance (`CANCELLATION_SOURCES`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum CancellationSource {
    UserCancel,
    OperatorCancel,
    ClientSignal,
    ParentCancel,
    BrokerShutdown,
    Deadline,
    StorageFloor,
    StallWatchdog,
    ContainmentFailure,
    ReleasePriorityCancel,
    Unknown,
}

impl CancellationSource {
    /// Sources a client may name in a `CANCEL` command. The broker refuses the others.
    pub fn is_client_source(self) -> bool {
        matches!(self, Self::UserCancel | Self::OperatorCancel | Self::ClientSignal)
    }
}

/// Nesting metadata for a request issued from inside another managed job.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Execution {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mode: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub capability_token: Option<String>,
}

/// The normalised build request nested in a managed-agent message.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BuildRequest {
    pub frontend: Frontend,
    pub argv: Vec<String>,
    pub workspace: String,
    #[serde(default)]
    pub environment: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub profile: Option<Profile>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub configuration: Option<Map<String, Value>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub managed_tool_root: Option<String>,
}

/// A `MANAGED_AGENT` message. This is the body of a top-level `MANAGED_AGENT`
/// request and of `SUBMIT.job`; the `type` tag is supplied by the enclosing
/// enum. `Debug` never prints `credential_stdin`.
#[derive(Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ManagedAgentRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    pub shim: String,
    #[serde(default)]
    pub observed_environment: BTreeMap<String, String>,
    pub request: BuildRequest,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<BuildPriority>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub execution: Option<Execution>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub evidence_class: Option<EvidenceClass>,
    /// The id the client names the request by (`journal-v1`): the same field `SUBMIT` carries, validated and made idempotent the same way. A second
    /// request under one id joins the first when its bytes are the same and is refused (`RK_REQUEST_ID_CONFLICT`) when they are not.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    /// Exclusive classes the submitter declared (`RUSTRIGHT_EXCLUSIVE`): at most one running root holds each.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub exclusive: Vec<String>,
    /// The submitter asked for the job to be cancelled if its connection closes before the job ends
    /// (`RUSTRIGHT_CANCEL_ON_DISCONNECT=1`). Unset, a job outlives its client and can be re-joined.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub cancel_on_disconnect: bool,
    /// Adapter id for shim `adapter`: a broker-registered non-Cargo runner.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub adapter: Option<String>,
    /// Request a signed, nonce-bound receipt (`docs/contracts/attested-runs.md`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub attestation: Option<crate::attestation::Attestation>,
    /// Registry token for `cargo login`, piped to the child. Never logged.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credential_stdin: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub entrypoint: Option<String>,
    /// The caller's values for the names its repository declares as `forwardEnv` in `.rustright/broker.json`, sent only
    /// with a runtime Cargo command. The broker checks each name against the declaration it reads itself.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub test_environment: BTreeMap<String, String>,
    /// Names (never values) of the caller's environment variables the client did not forward for a root request, sorted. Evidence for the
    /// receipt's `environment.dropped`; it is not part of the request's identity.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub dropped_environment: Vec<String>,
    /// The quiet lease this job runs under (`RUSTRIGHT_QUIET_LEASE`). While a lease holds the broker's quiet gate only
    /// a root that names it starts; the rest wait in the queue. A root that names a lease that is gone runs as an
    /// ordinary root.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub quiet_lease: Option<String>,
    /// Selected commit & passing Class A verdict written by the gate. Snapshot identity and
    /// lifetime are read from its persistent state and live lock, not supplied as a carrier.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gate_commit: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub class_a: Option<String>,
    /// Gate invocation identifier, recorded for correlation; priority never cancels another run.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run: Option<String>,
    /// Set when the client asked that a root compile run only on a warm target (`RUSTRIGHT_REQUIRE_WARM=1` in its
    /// environment). The broker judges the target generation before spawning and refuses with `RK_TARGET_COLD`
    /// when it is cold. Absent (false) is today's behaviour.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub require_warm: bool,
}

impl fmt::Debug for ManagedAgentRequest {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ManagedAgentRequest")
            .field("protocol", &self.protocol)
            .field("runtime", &self.runtime)
            .field("shim", &self.shim)
            .field("observed_environment", &self.observed_environment)
            .field("request", &self.request)
            .field("priority", &self.priority)
            .field("execution", &self.execution)
            .field("evidence_class", &self.evidence_class)
            .field("exclusive", &self.exclusive)
            .field("cancel_on_disconnect", &self.cancel_on_disconnect)
            .field("adapter", &self.adapter)
            .field("attestation", &self.attestation)
            .field("credential_stdin", &self.credential_stdin.as_ref().map(|_| "<redacted>"))
            .field("entrypoint", &self.entrypoint)
            .field("test_environment", &self.test_environment.keys().collect::<Vec<_>>())
            .field("quiet_lease", &self.quiet_lease)
            .field("gate_commit", &self.gate_commit)
            .field("class_a", &self.class_a)
            .field("dropped_environment", &self.dropped_environment)
            .field("require_warm", &self.require_warm)
            .field("run", &self.run)
            .finish()
    }
}

/// The `job` payload of `SUBMIT`. Carries the `MANAGED_AGENT` tag the broker checks.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type")]
pub enum ManagedAgentJob {
    #[serde(rename = "MANAGED_AGENT")]
    ManagedAgent(ManagedAgentRequest),
}

/// `SUBMIT`: queue a managed job.
///
/// `id` is the optional client-supplied job id (durable request journal, `journal-v1`). The client
/// generates one UUID per submit, so it can reattach with `WATCH <id>` even when the connection died
/// before it saw `SUBMITTED`. A broker that honours it admits the job under exactly that id, and a
/// repeated `SUBMIT` carrying an id the broker already holds (live, journaled or ended) is idempotent:
/// it answers `SUBMITTED` for the existing job instead of admitting a second one. A broker that
/// predates `journal-v1` ignores the field and mints its own id.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SubmitRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    pub job: ManagedAgentJob,
}

/// `WATCH` and `STATUS`: address one job by request id.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct JobIdRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    pub id: String,
}

/// `LIST` and `DRAIN_STATUS`: envelope only.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct EnvelopeRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
}

/// `PAUSE_ADMISSION` (`rustright pause-admission`): stop admitting new root jobs. `reason` is shown wherever admission is inspected; `holder` is the
/// process whose life holds the pause (the broker lifts it once that process is gone; without one the pause lasts until `RESUME_ADMISSION`).
/// `RESUME_ADMISSION` carries the envelope only. Both are answered by the broker's front gate with one `ADMISSION` event (GB-54). Unknown optional
/// fields are ignored (additive compatibility); a present `reason` or `holder` of the wrong shape is a refusal, never silently dropped.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PauseAdmissionRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub holder: Option<rustright_core::ProcessIdentity>,
}

/// `PROMOTE`: the owner moves a queued job, or every job of a repository, to the top of the queue (#103). `target`
/// is a job id or `owner/name`. `approvedBy` is the owner's note, recorded with the promotion; `untilMs` (epoch ms)
/// ends a repository promotion; `clear` removes one instead.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PromoteRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    pub target: String,
    #[serde(default)]
    pub approved_by: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub until_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub clear: bool,
}

/// `QUIET_ACQUIRE`: take the broker's quiet lease. The broker answers once it is granted (no foreign job is left in
/// flight), or with the typed reason it was not: the wait the client asked for ran out, a cutover took precedence, or
/// another lease is in force. `holderPid` is the process whose life holds the lease (absent or `0`: none, and the TTL
/// alone ends it); `ownerJob` names a broker job that asks for the window, whose own work is never counted as foreign.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct QuietAcquireRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    pub ttl_ms: u64,
    #[serde(default)]
    pub reason: String,
    #[serde(default)]
    pub wait_drain_ms: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub holder_pid: Option<u32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner_job: Option<String>,
}

/// `CANCEL`: request cancellation of one job.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CancelRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source: Option<CancellationSource>,
}

impl CancelRequest {
    /// The source the broker records: the named one, else `USER_CANCEL`.
    pub fn effective_source(&self) -> CancellationSource {
        self.source.unwrap_or(CancellationSource::UserCancel)
    }
}

/// `STORAGE_GC`: plan (dry run) or apply storage garbage collection.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct StorageGcRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub dry_run: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lead: Option<bool>,
}

impl StorageGcRequest {
    /// Whether the request is a dry run. Only an explicit `false` applies.
    pub fn is_dry_run(&self) -> bool {
        self.dry_run != Some(false)
    }

    /// Whether the lead flag is set. Applying GC requires the lead flag.
    pub fn is_lead(&self) -> bool {
        self.lead == Some(true)
    }
}

/// Gate-owned snapshot lock identity. This is an observation, never a lease or a grant.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct SnapshotOwner {
    pub pid: u32,
    pub identity: String,
    pub commit: String,
    pub token: String,
}

/// Read-only proof that a dead gate holder has no remaining broker-owned use of its snapshot.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct SnapshotStatusRequest {
    pub protocol: String,
    pub runtime: RuntimeIdentity,
    pub snapshot: String,
    pub owner: SnapshotOwner,
}

/// Every request a client may send. The `type` tag selects the variant.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type")]
pub enum BrokerRequest {
    #[serde(rename = "MANAGED_AGENT")]
    ManagedAgent(ManagedAgentRequest),
    #[serde(rename = "SUBMIT")]
    Submit(SubmitRequest),
    #[serde(rename = "WATCH")]
    Watch(JobIdRequest),
    #[serde(rename = "STATUS")]
    Status(JobIdRequest),
    #[serde(rename = "CANCEL")]
    Cancel(CancelRequest),
    #[serde(rename = "LIST")]
    List(EnvelopeRequest),
    #[serde(rename = "DRAIN_STATUS")]
    DrainStatus(EnvelopeRequest),
    /// Stops new root admission (answered by the front gate with `ADMISSION`).
    #[serde(rename = "PAUSE_ADMISSION")]
    PauseAdmission(PauseAdmissionRequest),
    /// Restores root admission (answered by the front gate with `ADMISSION`).
    #[serde(rename = "RESUME_ADMISSION")]
    ResumeAdmission(EnvelopeRequest),
    /// Stops the broker the way a termination signal does (answered by the front gate with `SHUTTING_DOWN`, then the same `shutdown()` runs).
    #[serde(rename = "SHUTDOWN")]
    Shutdown(EnvelopeRequest),
    #[serde(rename = "STORAGE_GC")]
    StorageGc(StorageGcRequest),
    /// Read-only: the retention plan the broker would apply (toolchain prune now; generation plans plug in here).
    #[serde(rename = "PRUNE_PLAN")]
    PrunePlan(EnvelopeRequest),
    /// The owner's queue reorder (#103).
    #[serde(rename = "PROMOTE")]
    Promote(PromoteRequest),
    /// Takes the quiet lease (`rustright quiet acquire`).
    #[serde(rename = "QUIET_ACQUIRE")]
    QuietAcquire(QuietAcquireRequest),
    /// Releases a quiet lease by id; idempotent (`rustright quiet release <id>`).
    #[serde(rename = "QUIET_RELEASE")]
    QuietRelease(JobIdRequest),
    /// Read-only: the lease in force, the load around it and the recent ends (`rustright quiet status`).
    #[serde(rename = "QUIET_STATUS")]
    QuietStatus(EnvelopeRequest),
    #[serde(rename = "SNAPSHOT_STATUS")]
    SnapshotStatus(SnapshotStatusRequest),
}

#[cfg(test)]
mod tests {
    use super::*;

    fn envelope() -> EnvelopeRequest {
        let digest = "a".repeat(64);
        EnvelopeRequest { protocol: crate::BUILD_CONTROL_PROTOCOL.to_owned(), runtime: RuntimeIdentity::new(crate::RUNTIME_MANIFEST_SCHEMA, "1.0.0", &digest, &digest).expect("valid identity") }
    }

    #[test]
    fn shutdown_request_round_trips_with_its_wire_type() {
        let request = BrokerRequest::Shutdown(envelope());
        let wire = serde_json::to_value(&request).expect("serialises");
        assert_eq!(wire["type"], "SHUTDOWN");
        assert!(wire.get("protocol").is_some() && wire.get("runtime").is_some());
        assert_eq!(serde_json::from_value::<BrokerRequest>(wire).expect("decodes"), request);
    }

    #[test]
    fn retired_handover_and_carrier_requests_are_refused() {
        for kind in ["HANDOVER", "RESUME", "FORECAST", "CONSUME_PREPARE", "CONSUME_COMMIT", "QUALIFY", "QUALIFICATION", "SNAPSHOT_LEASE_STATUS", "GRANT_RECEIPTS"] {
            let mut wire = serde_json::to_value(envelope()).expect("serialises");
            wire["type"] = serde_json::json!(kind);
            assert!(serde_json::from_value::<BrokerRequest>(wire).is_err());
        }
    }

    #[test]
    fn retired_priority_cancel_is_readable_but_cannot_be_requested() {
        let source: CancellationSource = serde_json::from_value(serde_json::json!("RELEASE_PRIORITY_CANCEL")).unwrap();
        assert_eq!(source, CancellationSource::ReleasePriorityCancel);
        assert!(!source.is_client_source());
        for source in [CancellationSource::UserCancel, CancellationSource::OperatorCancel, CancellationSource::ClientSignal] {
            assert!(source.is_client_source());
        }
    }

    #[test]
    fn snapshot_status_binds_the_observed_gate_owner_without_a_legacy_lease() {
        let envelope = envelope();
        let request = BrokerRequest::SnapshotStatus(SnapshotStatusRequest {
            protocol: envelope.protocol,
            runtime: envelope.runtime,
            snapshot: "/managed/snapshots/0123456789abcdef".into(),
            owner: SnapshotOwner { pid: 42, identity: "linux:42:123".into(), commit: "a".repeat(40), token: "owner".into() },
        });
        let wire = serde_json::to_value(&request).unwrap();
        assert_eq!(wire["type"], "SNAPSHOT_STATUS");
        assert_eq!(wire["owner"]["token"], "owner");
        assert!(wire.get("ownership").is_none());
        assert_eq!(serde_json::from_value::<BrokerRequest>(wire).unwrap(), request);
    }

    #[test]
    fn shutdown_request_without_a_runtime_is_refused() {
        let wire = serde_json::json!({"type": "SHUTDOWN", "protocol": crate::BUILD_CONTROL_PROTOCOL});
        assert!(serde_json::from_value::<BrokerRequest>(wire).is_err());
    }
}
