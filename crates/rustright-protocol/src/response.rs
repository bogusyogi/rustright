//! Response events the broker writes, one JSON line each. The order is
//! HANDSHAKE first, then the command's events, and RESULT (or a terminal
//! response such as SUBMITTED, STATUS or LIST) last. Field names are the wire
//! names.
//!
//! Open-ended payloads stay `serde_json::Value`: `JOB_EVENT.event` (its inner
//! `type` selects STDOUT, STDERR, QUEUED, HEARTBEAT, RUNNING, RESIDENT,
//! CACHE_ADMISSION_BLOCKED, INDEX_REFRESH, OWNERSHIP_ADMISSION, COALESCED or
//! the terminal RESULT), receipts and the `STORAGE_GC` result.
//!
//! Several test literals omit fields the broker always sends, so fields
//! the tests omit are `Option`.

use crate::identity::RuntimeIdentity;
use serde::{Deserialize, Serialize};
use serde_json::Value;

/// Every event a request may produce on the wire. The `type` tag selects the variant.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type")]
pub enum BrokerEvent {
    #[serde(rename = "HANDSHAKE")]
    Handshake(Handshake),
    #[serde(rename = "RESULT")]
    Result(ResultEvent),
    #[serde(rename = "STATUS")]
    Status(Box<StatusEvent>),
    #[serde(rename = "SUBMITTED")]
    Submitted(SubmittedEvent),
    #[serde(rename = "LIST")]
    List(ListEvent),
    #[serde(rename = "DRAIN_STATUS")]
    DrainStatus(DrainStatusEvent),
    /// The front gate's answer to `PAUSE_ADMISSION` and `RESUME_ADMISSION`.
    #[serde(rename = "ADMISSION")]
    Admission(AdmissionEvent),
    // The forms below are written by the job service with a fixed `type` and an open body (GB-74). Each is a typed variant so the codec's inventory
    // is complete; the body stays an object because these answers grow additively.
    #[serde(rename = "SNAPSHOT_STATUS")]
    SnapshotStatus(OpenEvent),
    #[serde(rename = "PROMOTED")]
    Promoted(OpenEvent),
    #[serde(rename = "QUIET_LEASE")]
    QuietLease(OpenEvent),
    #[serde(rename = "QUIET_RELEASED")]
    QuietReleased(OpenEvent),
    #[serde(rename = "QUIET_STATUS")]
    QuietStatus(OpenEvent),
    /// The front gate's answer to `SHUTDOWN`, written before the broker begins its ordered shutdown.
    #[serde(rename = "SHUTTING_DOWN")]
    ShuttingDown(OpenEvent),
    #[serde(rename = "STORAGE_GC")]
    StorageGc(StorageGcEvent),
    #[serde(rename = "PRUNE_PLAN")]
    PrunePlan(PrunePlanEvent),
    #[serde(rename = "CANCEL_REQUESTED")]
    CancelRequested(CancelRequestedEvent),
    #[serde(rename = "JOB_EVENT")]
    JobEvent(JobEventEnvelope),
    /// Returned by the job service but never written: the server only writes
    /// events it emitted, and a detached socket receives nothing further.
    #[serde(rename = "WATCH_DETACHED")]
    WatchDetached(WatchDetachedEvent),
    #[serde(rename = "TOOL_CHANGED")]
    ToolChanged(ToolChangedEvent),
}

/// Capability string in `HANDSHAKE.capabilities`: the broker keeps a durable request journal.
/// After restart, unfinished jobs are reaped and receive terminal interruption receipts; callers
/// explicitly submit new work. `WATCH`/`STATUS`/`CANCEL` by id remain available.
pub const CAPABILITY_JOURNAL_V1: &str = "journal-v1";

/// Capability string: the broker admits `cargo check` and `cargo clippy` with `--target` for the gate's cross targets (Linux, macOS and Windows other
/// than the host's own) and hands those jobs its cross C toolchain (`defaults.crossCcDir`). Advertised only while every wrapper is in place; it is not
/// in [`BROKER_CAPABILITIES`] because a host without the toolchain must not claim it.
pub const CAPABILITY_CROSS_TARGET_CHECK_V1: &str = "cross-target-check-v1";

/// Every capability this broker advertises in `HANDSHAKE.capabilities`.
pub const BROKER_CAPABILITIES: &[&str] = &[CAPABILITY_JOURNAL_V1];

/// Inner `type` of the `JOB_EVENT` a journaled job emits to its watchers when the broker restarts it.
pub const EVENT_RESUMED: &str = "RESUMED";

/// The `type` tags of the events [`BrokerEvent`] carries as [`OpenEvent`]: every client-facing form the job service writes besides the ones with
/// fixed typed bodies (GB-74). A new event type is added here and as a variant, or it is not part of the protocol.
pub const OPEN_EVENT_TYPES: [&str; 6] = ["SNAPSHOT_STATUS", "PROMOTED", "QUIET_LEASE", "QUIET_RELEASED", "QUIET_STATUS", "SHUTTING_DOWN"];

/// The body of an event whose fields are an open JSON object (the `type` tag is supplied by [`BrokerEvent`]).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(transparent)]
pub struct OpenEvent(pub serde_json::Map<String, Value>);

/// What a client concludes from one `STATUS` or `RESULT` line about a request it knows by id (GB-84). Only `Terminal` is a build outcome, and
/// only after the receipt's own signed validation; every other variant is a typed, recoverable or malformed state that keeps the broker's
/// code, state and identity instead of collapsing into a generic receipt failure.
#[derive(Debug, Clone, PartialEq)]
pub enum ControlDiagnosis {
    /// The request is known and not finished (`QUEUED`, `RUNNING`, `RESIDENT`, ...), with no receipt yet (absent or null).
    Live { id: Option<String>, state: String },
    /// A terminal state with its receipt object, to be validated (signature, evidence) before anything is concluded from it.
    Terminal { id: Option<String>, state: String, receipt: Value },
    /// The front gate cannot serve now (`STATUS` with state `UNAVAILABLE`); `reason` is its diagnostic code or message.
    Unavailable { id: Option<String>, reason: String },
    /// A `RESULT` with status `REJECTED`: `refusal` is one of `paused`, `suspended`, `not-found`, `activation-pending`, `cutover-drain`, `other`.
    Refused { code: Option<String>, refusal: String, message: String },
    /// Not a well-formed reply for this request (wrong type, id or receipt identity, missing state, a terminal state without a receipt).
    Malformed(String),
}

/// Classifies one reply line. `expected_id` is the request id the caller asked about; a reply naming another is malformed.
pub fn diagnose_control_reply(event: &Value, expected_id: Option<&str>) -> ControlDiagnosis {
    let malformed = |why: &str| ControlDiagnosis::Malformed(why.to_owned());
    let Some(kind) = event.as_object().and_then(|object| object.get("type")).and_then(Value::as_str) else {
        return malformed("the reply is not a typed object");
    };
    let id = event.get("id").and_then(Value::as_str).map(str::to_owned);
    if let (Some(want), Some(got)) = (expected_id, id.as_deref()) {
        if want != got {
            return malformed("the reply names another request");
        }
    }
    let terminal = |state: &str| matches!(state, "SUCCEEDED" | "FAILED" | "CANCELLED" | "TIMED_OUT" | "REJECTED");
    let receipt_of = |state: String| match event.get("receipt") {
        Some(receipt) if receipt.is_object() => {
            let receipt_id = receipt.get("id").and_then(Value::as_str);
            match (expected_id.or(id.as_deref()), receipt_id) {
                (Some(want), Some(got)) if want != got => malformed("the receipt is for another request"),
                (Some(_), None) => malformed("the receipt names no request"),
                _ => ControlDiagnosis::Terminal { id: id.clone(), state, receipt: receipt.clone() },
            }
        }
        Some(Value::Null) | None if !terminal(&state) => ControlDiagnosis::Live { id: id.clone(), state },
        Some(Value::Null) | None => malformed("a finished job's reply carries no receipt"),
        Some(_) => malformed("the receipt is not an object"),
    };
    match kind {
        "STATUS" => {
            let Some(state) = event.get("state").and_then(Value::as_str).filter(|state| !state.is_empty()) else {
                return malformed("the status carries no state");
            };
            if state == "UNAVAILABLE" {
                let diagnostic = event.get("diagnostic");
                let reason = diagnostic.and_then(|d| d.get("code")).or_else(|| event.get("code")).and_then(Value::as_str).unwrap_or("unavailable");
                return ControlDiagnosis::Unavailable { id, reason: reason.to_owned() };
            }
            receipt_of(state.to_owned())
        }
        "RESULT" if event.get("status").and_then(Value::as_str) == Some("REJECTED") => {
            let code = event.get("code").and_then(Value::as_str).map(str::to_owned);
            let refusal = match code.as_deref() {
                Some("RK_ADMISSION_PAUSED") => "paused",
                Some("RK_JOB_SUSPENDED") => "suspended",
                Some("RK_JOB_NOT_FOUND") => "not-found",
                Some("RK_ACTIVATION_PENDING") => "activation-pending",
                Some("RK_CUTOVER_DRAIN_PENDING") => "cutover-drain",
                _ => "other",
            };
            ControlDiagnosis::Refused { code, refusal: refusal.to_owned(), message: event.get("error").and_then(Value::as_str).unwrap_or_default().to_owned() }
        }
        "RESULT" => match event.get("status").and_then(Value::as_str) {
            Some(status) if terminal(status) => receipt_of(status.to_owned()),
            _ => malformed("the result carries no terminal status"),
        },
        _ => malformed("the reply is not a STATUS or RESULT"),
    }
}

/// `ADMISSION` (GB-54): whether new root admission is paused after the command, the reason and holder of a pause, and `persistError` when the pause
/// is in force for this run but could not be written to survive a restart.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AdmissionEvent {
    pub paused: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub holder: Option<rustright_core::ProcessIdentity>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub persist_error: Option<String>,
}

/// First line of every response: the broker's runtime identity and, additively, what it supports.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Handshake {
    pub runtime: RuntimeIdentity,
    /// Capability strings such as [`CAPABILITY_JOURNAL_V1`]. Absent from brokers that predate them.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub capabilities: Vec<String>,
}

impl Handshake {
    /// Whether the broker advertised `capability`.
    pub fn advertises(&self, capability: &str) -> bool {
        self.capabilities.iter().any(|advertised| advertised == capability)
    }
}

/// Terminal rejection or completion. `exit_code` is the wire integer; use
/// [`ResultEvent::has_valid_exit_status`] to apply the client's 0..=255 check.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ResultEvent {
    pub exit_code: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub code: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub in_flight: Option<Vec<JobSummary>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub receipt: Option<Value>,
}

impl ResultEvent {
    /// Client rule: the exit code is an integer in `0..=255`.
    pub fn has_valid_exit_status(&self) -> bool {
        (0..=255).contains(&self.exit_code)
    }
}

/// Job summary used by `STATUS`, `LIST` and `DRAIN_STATUS`. `id` and `state`
/// are always present; the rest appear only when the broker knows them.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct JobSummary {
    pub id: String,
    pub state: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub command: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub workspace: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lane: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub submitted_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub started_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub elapsed_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub queue_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_bytes: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub index_refresh_retried: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_output_at: Option<String>,
    /// Running jobs only.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub stalled_at: Option<String>,
    /// Running jobs only.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub quiet_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub attached_clients: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub coalesced_clients: Option<u64>,
}

/// `STATUS`. Three wire forms share this struct:
/// - runtime health probe: `id`, `state`, `runtime`;
/// - live job: the flattened [`JobSummary`] plus `receipt`;
/// - finished job: `id`, `state`, `coalescedClients`, `receipt`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct StatusEvent {
    #[serde(flatten)]
    pub job: JobSummary,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub runtime: Option<RuntimeIdentity>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub receipt: Option<Value>,
}

/// `SUBMITTED`. `coalesced` is set only when the request joined an identical in-flight job.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SubmittedEvent {
    pub id: String,
    pub state: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lane: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub coalesced: Option<bool>,
}

/// `LIST`: in-flight (including admitting) jobs and up to 20 recent terminal jobs.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ListEvent {
    pub in_flight: Vec<JobSummary>,
    pub recent: Vec<JobSummary>,
}

/// `DRAIN_STATUS`: how many jobs are still open, and how many of them are running.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DrainStatusEvent {
    pub open: u64,
    /// Jobs in the RUNNING state only (a subset of `open`). Absent from older brokers, read as 0.
    #[serde(default)]
    pub running: u64,
    pub in_flight: Vec<JobSummary>,
}

/// `STORAGE_GC`. `result` is the GC report, which is open-ended.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct StorageGcEvent {
    pub dry_run: bool,
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub result: Option<Value>,
}

/// `PRUNE_PLAN`: what retention would delete, computed without deleting. `plan` is open-ended.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PrunePlanEvent {
    pub dry_run: bool,
    pub plan: Value,
}

/// `CANCEL_REQUESTED`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CancelRequestedEvent {
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub accepted: Option<bool>,
    pub state: String,
}

/// `JOB_EVENT`: a streamed event for one job. `event` carries its own `type`.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct JobEventEnvelope {
    pub id: String,
    pub event: Value,
}

/// The inner event of a `JOB_EVENT` with `type: "RESUMED"`: the broker restarted and is re-running an
/// admitted request under the same id. Output the watcher already received belongs to the previous run;
/// the new run's output follows from its start.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ResumedEvent {
    pub id: String,
    /// Run number, 2 for the first re-run.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub attempt: Option<u32>,
    /// Why it was re-run, for example `BROKER_RESTART`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
}

impl ResumedEvent {
    /// The `event` value of the `JOB_EVENT` envelope, with its `type` tag.
    pub fn to_event_value(&self) -> Value {
        let mut value = serde_json::to_value(self).unwrap_or(Value::Null);
        if let Some(object) = value.as_object_mut() {
            object.insert("type".to_owned(), Value::String(EVENT_RESUMED.to_owned()));
        }
        value
    }
}

impl JobEventEnvelope {
    /// The `RESUMED` payload when this envelope carries one.
    pub fn resumed(&self) -> Option<ResumedEvent> {
        if self.event.get("type").and_then(Value::as_str) != Some(EVENT_RESUMED) {
            return None;
        }
        serde_json::from_value(self.event.clone()).ok()
    }
}

/// `WATCH_DETACHED`. See [`BrokerEvent::WatchDetached`] for why it is never written.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct WatchDetachedEvent {
    pub id: String,
    pub reason: String,
}

/// `TOOL_CHANGED`: an immutable tool no longer matches its pinned digest.
/// The client needs only `toolId` and `registrationAction`; the rest is diagnostic.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ToolChangedEvent {
    pub tool_id: String,
    pub registration_action: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub path: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected_sha256: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub observed_sha256: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
}
