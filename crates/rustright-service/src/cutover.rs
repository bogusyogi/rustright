//! OS-agnostic cutover contract: the drain fence that refuses new root admissions
//! while a runtime cutover drains, and the proofs that a cutover may activate
//! only when no broker, thin, or client-run work is in flight.
//!
//! The fence file (`<control root>/build-control/state/cutover-drain.json`; `rightkit-build-control` on a root that has not migrated),
//! the run leases (`global/runs/*.json`) and the active markers (`global/active/*.json`)
//! have fixed names and JSON fields.
//!
//! The broker client and identity loader are injected (this crate cannot depend on
//! `rustright-broker`), time comes from [`Clock`], and tokens come from UUIDv4s.

use crate::io_error;
use crate::time::{iso8601_utc_millis, parse_iso8601_utc_millis};
use rustright_core::{Clock, RkError, RkResult};
use rustright_protocol::{BrokerRequest, EnvelopeRequest, RuntimeIdentity, INSTALLED_BROKER_PROTOCOL};
use serde::Serialize;
use serde_json::Value;
use std::fs::{self, File, Metadata, OpenOptions};
use std::io::{self, Write};
use std::path::{Component, Path, PathBuf};

/// Schema string written into the drain fence file. It stays the legacy spelling until task L-1: the live broker
/// reads only that spelling, so a fence written under the new one would be rejected mid-cutover.
// legacy RightKit spelling: removed by task L-1
pub const CUTOVER_DRAIN_SCHEMA: &str = "rightkit.build-control.cutover-drain.v1";
/// The renamed schema. Read wherever the legacy one is, never written yet.
const RUSTRIGHT_CUTOVER_DRAIN_SCHEMA: &str = "rustright.build-control.cutover-drain.v1";

/// Default time budget of one switch, stamped into the fence as an absolute deadline: the installer's 30-minute drain
/// plus its 120-minute grace plus 30 minutes for a rollback. A caller with its own budget uses
/// [`begin_cutover_drain_bounded`].
pub const DEFAULT_SWITCH_BUDGET_MS: u64 = 180 * 60_000;
/// The phase a fence starts in. The owner moves it with [`set_cutover_phase`] (`activate`, `rollback`).
pub const FENCE_PHASE_DRAIN: &str = "drain";

/// `<control root>/<build leaf>`: `build-control`, or `rightkit-build-control` on a root that has not migrated (`rustright_core::layout`).
fn build_control_dir(control_root: &Path) -> PathBuf {
    rustright_core::layout::build_dir(&resolve_path(control_root))
}
const MAX_SAFE_INTEGER: i64 = 9_007_199_254_740_991;
const BROKER_UNAVAILABLE: &str = "rustright broker unavailable:";

/// Ownership of a drain fence. `end_cutover_drain` removes the file only while
/// `token` still matches what is on disk.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CutoverDrainFence {
    pub path: PathBuf,
    pub token: String,
}

/// On-disk fence record. Fields are serialized in declaration order.
#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct FenceFile {
    schema: &'static str,
    pid: u32,
    token: String,
    created_at: String,
    /// The owner's process start time (Unix ms), so a reused pid is told from the owner. Absent when unreadable.
    #[serde(skip_serializing_if = "Option::is_none")]
    owner_start_ms: Option<u64>,
    phase: String,
    /// Absolute instant (Unix ms) by which the whole switch, rollback included, is over.
    deadline_ms: u64,
}

/// What a fence's recorded owner is now. Only `Dead` lets the fence go.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum FenceOwner {
    /// The pid is alive and its start time matches the recording.
    Live,
    /// The pid is gone, or alive with a different start time (pid reuse).
    Dead,
    /// Alive, but the recording or the live start time is missing (an old-schema fence, an unreadable identity):
    /// never age-stolen, never reclaimed.
    Unknown,
}

/// A fence as read from disk, schema and owner already checked.
struct FenceRead {
    token: String,
    pid: i64,
    created_at_ms: Option<u64>,
    owner_start_ms: Option<u64>,
    phase: Option<String>,
    deadline_ms: Option<u64>,
}

/// A directory entry as the injected listers report it. `is_file` mirrors
/// `Dirent.isFile()`; symlinks are not followed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DirEntryInfo {
    pub name: String,
    pub is_file: bool,
}

/// One live client run lease (`global/runs/<id>.json`). `command` and `started_at`
/// are the lease's raw JSON values, `Value::Null` when absent.
#[derive(Debug, Clone, PartialEq)]
pub struct LiveRun {
    pub id: String,
    pub pid: i64,
    pub command: Value,
    pub started_at: Value,
}

/// Result of a successful client-run drain proof. `live` is always empty on success.
#[derive(Debug, Clone, PartialEq)]
pub struct RunsDrain {
    pub runs_directory: PathBuf,
    pub live: Vec<LiveRun>,
    /// Leases whose owner is gone or whose pid was reused, as `stale: <id> (pid N gone)`.
    pub stale: Vec<String>,
}

/// One marker in `global/active` that a thin request still holds.
#[derive(Debug, Clone, PartialEq)]
pub struct ThinRequest {
    pub id: String,
    pub workspace_key: Value,
    pub command: Value,
    pub started_at: Value,
    /// `None` when `startedAt` is missing or not a parseable ISO-8601 instant.
    pub elapsed_ms: Option<u64>,
}

/// Result of a successful thin-request drain proof. `present` is false when the
/// active directory does not exist.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ThinDrain {
    pub active_directory: PathBuf,
    pub present: bool,
    /// Markers whose owner is gone or whose pid was reused, as `stale: <id> (pid N gone)`.
    pub stale: Vec<String>,
}

/// Result of a broker drain proof. `present` is false when the broker socket is
/// unavailable (no broker, so nothing can be in flight).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BrokerDrainProof {
    pub present: bool,
    pub runtime: RuntimeIdentity,
}

/// Sends one `DRAIN_STATUS` request to a broker endpoint and returns the raw reply.
/// The broker crate supplies the socket client. Any error whose message contains `RustRight broker unavailable:`
/// (case-insensitive) is read as "no broker".
pub trait DrainStatusTransport {
    fn drain_status(&self, endpoint: &Path, request: &BrokerRequest) -> RkResult<Value>;
}

impl<F> DrainStatusTransport for F
where
    F: Fn(&Path, &BrokerRequest) -> RkResult<Value>,
{
    fn drain_status(&self, endpoint: &Path, request: &BrokerRequest) -> RkResult<Value> {
        self(endpoint, request)
    }
}

/// Path of the drain fence under `control_root`.
pub fn cutover_drain_fence_path(control_root: &Path) -> PathBuf {
    build_control_dir(control_root).join("state").join("cutover-drain.json")
}

/// Acquires the drain fence using the real process probes and the system clock, with the default switch budget.
pub fn begin_cutover_drain(control_root: &Path, clock: &dyn Clock) -> RkResult<CutoverDrainFence> {
    begin_cutover_drain_bounded(control_root, clock, DEFAULT_SWITCH_BUDGET_MS)
}

/// [`begin_cutover_drain`] with the caller's switch budget: the fence records `now + switch_budget_ms` as the
/// absolute deadline by which the switch, rollback included, is over. Clients wait until then, no longer.
pub fn begin_cutover_drain_bounded(control_root: &Path, clock: &dyn Clock, switch_budget_ms: u64) -> RkResult<CutoverDrainFence> {
    begin_cutover_drain_probed(control_root, clock, switch_budget_ms, &process_alive, &fence_start_time_ms)
}

/// [`begin_cutover_drain`] with an injected liveness probe.
pub fn begin_cutover_drain_with(control_root: &Path, clock: &dyn Clock, alive: &dyn Fn(i64) -> bool) -> RkResult<CutoverDrainFence> {
    begin_cutover_drain_probed(control_root, clock, DEFAULT_SWITCH_BUDGET_MS, alive, &fence_start_time_ms)
}

/// [`begin_cutover_drain`] with injected liveness and start-time probes. Create, reclaim, phase update and release of the fence are serialized by
/// one stable advisory lock ([`lock_fence`]); under it the existing fence is read again, its owner judged, and only then replaced. A fence is replaced
/// only when its owner is positively dead (pid gone, or alive with another start time) and the identity and token read under the lock are the ones
/// judged. A live owner, an unverifiable one (old schema, unreadable identity) and a fence in an unknown schema are refused.
///
/// The new record is written whole to a private temp file and renamed over the fence, so the fence path never goes missing while an owner is
/// live: a reader (the broker's admission check, a client) sees the dead owner's whole record or the new owner's whole record, never an empty
/// path, and a reclaimer that judged a dead owner cannot take a live owner's fence away.
pub fn begin_cutover_drain_probed(control_root: &Path, clock: &dyn Clock, switch_budget_ms: u64, alive: &dyn Fn(i64) -> bool, start_time: &dyn Fn(i64) -> Option<u64>) -> RkResult<CutoverDrainFence> {
    let path = cutover_drain_fence_path(control_root);
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent).map_err(io_error)?;
    }
    let _lock = lock_fence(&path)?;
    match fs::read_to_string(&path) {
        Ok(text) => {
            // Read under the lock: the identity and token judged below are the ones on disk now, and nothing else can replace them until the lock drops.
            let current: Value = serde_json::from_str(&text).map_err(|_| RkError::new("existing cutover drain fence is invalid"))?;
            let Some(read) = parse_fence(&current) else {
                return Err(RkError::new("existing cutover drain fence has no verifiable owner; not replaced"));
            };
            match fence_owner_state(read.pid, read.owner_start_ms, alive, start_time) {
                FenceOwner::Live => return Err(RkError::new(format!("cutover drain already owned by live process {}", read.pid))),
                FenceOwner::Unknown => return Err(RkError::new(format!("cutover drain already owned by live process {} (identity unverifiable; not replaced)", read.pid))),
                FenceOwner::Dead => {}
            }
        }
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(io_error(error)),
    }
    let token = new_token();
    publish_fence(&path, &token, clock, switch_budget_ms, start_time).map_err(io_error)?;
    Ok(CutoverDrainFence { path, token })
}

/// Releases a fence this process owns. Removes nothing when the file is already
/// gone or holds a falsy value. Refuses when another owner's token is on disk.
pub fn end_cutover_drain(fence: &CutoverDrainFence) -> RkResult<()> {
    if fence.path.as_os_str().is_empty() || fence.token.is_empty() {
        return Err(RkError::new("owned cutover drain fence is required"));
    }
    let _lock = lock_fence(&fence.path)?;
    let current = match fs::read_to_string(&fence.path) {
        Ok(text) => Some(serde_json::from_str::<Value>(&text).map_err(|error| RkError::new(format!("cutover drain fence is invalid: {error}")))?),
        Err(error) if error.kind() == io::ErrorKind::NotFound => None,
        Err(error) => return Err(io_error(error)),
    };
    let Some(current) = current.filter(is_truthy) else {
        return Ok(());
    };
    if current.get("token").and_then(Value::as_str) != Some(fence.token.as_str()) {
        return Err(RkError::new("cutover drain fence ownership changed"));
    }
    remove_if_present(&fence.path)
}

/// Moves a fence this process owns to `phase` (`activate`, `rollback`) and, when given, a new absolute deadline
/// (Unix ms). Refuses when another owner's token is on disk. The file is replaced whole, never half-written.
pub fn set_cutover_phase(fence: &CutoverDrainFence, phase: &str, deadline_ms: Option<u64>) -> RkResult<()> {
    let _lock = lock_fence(&fence.path)?;
    let text = fs::read_to_string(&fence.path).map_err(io_error)?;
    let mut current: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("cutover drain fence is invalid: {error}")))?;
    if current.get("token").and_then(Value::as_str) != Some(fence.token.as_str()) {
        return Err(RkError::new("cutover drain fence ownership changed"));
    }
    let object = current.as_object_mut().ok_or_else(|| RkError::new("cutover drain fence is invalid"))?;
    object.insert("phase".to_owned(), Value::String(phase.to_owned()));
    if let Some(deadline) = deadline_ms {
        object.insert("deadlineMs".to_owned(), Value::from(deadline));
    }
    let temp = fence.path.with_file_name(format!("cutover-drain.json.tmp-{}", &fence.token[..fence.token.len().min(8)]));
    remove_if_present(&temp)?;
    let written = (|| -> io::Result<()> {
        let mut file = open_new_private(&temp)?;
        file.write_all(format!("{current}\n").as_bytes())?;
        rustright_core::fs::durable_sync(&file)?;
        drop(file);
        fs::rename(&temp, &fence.path)
    })();
    if written.is_err() {
        let _ = fs::remove_file(&temp);
    }
    written.map_err(io_error)
}

/// Whether a live or unverifiable process holds the drain fence under `control_root`.
/// The broker refuses new root admissions with `RK_CUTOVER_DRAIN_PENDING` when this is `true`.
pub fn cutover_drain_pending(control_root: &Path) -> RkResult<bool> {
    cutover_drain_pending_with(control_root, &process_alive)
}

/// [`cutover_drain_pending`] with an injected liveness probe.
pub fn cutover_drain_pending_with(control_root: &Path, alive: &dyn Fn(i64) -> bool) -> RkResult<bool> {
    cutover_drain_pending_probed(control_root, alive, &fence_start_time_ms)
}

/// [`cutover_drain_pending`] with injected liveness and start-time probes. Only a positively dead owner releases it.
pub fn cutover_drain_pending_probed(control_root: &Path, alive: &dyn Fn(i64) -> bool, start_time: &dyn Fn(i64) -> Option<u64>) -> RkResult<bool> {
    let path = cutover_drain_fence_path(control_root);
    let text = match fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(false),
        Err(error) => return Err(RkError::new(format!("cutover drain fence is invalid: {error}"))),
    };
    let current: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("cutover drain fence is invalid: {error}")))?;
    match parse_fence(&current) {
        Some(read) => Ok(fence_owner_state(read.pid, read.owner_start_ms, alive, start_time) != FenceOwner::Dead),
        None => Err(RkError::new("cutover drain fence is invalid")),
    }
}

/// A drain fence whose owner is not known dead: the cutover the broker is holding for.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LiveFence {
    pub token: String,
    pub pid: i64,
    /// When the fence was taken (Unix ms), `None` when `createdAt` is missing or unparseable.
    pub created_at_ms: Option<u64>,
    /// `Live` or `Unknown`, never `Dead`.
    pub owner: FenceOwner,
    /// The switch phase the owner last recorded; `None` on an old-schema fence.
    pub phase: Option<String>,
    /// Absolute instant (Unix ms) by which the switch, rollback included, is over; `None` on an old-schema fence.
    pub deadline_ms: Option<u64>,
}

/// The live drain fence under `control_root`, if any: `Ok(None)` when there is none or its owner is positively dead.
/// The broker reads this to hold admitted work back (`hold` mode), to time the cutover grace from the moment
/// the fence was taken, and to count a cutover stop only against the fence that began it (`token`).
pub fn live_cutover_fence(control_root: &Path) -> RkResult<Option<LiveFence>> {
    live_cutover_fence_with(control_root, &process_alive)
}

/// [`live_cutover_fence`] with an injected liveness probe.
pub fn live_cutover_fence_with(control_root: &Path, alive: &dyn Fn(i64) -> bool) -> RkResult<Option<LiveFence>> {
    live_cutover_fence_probed(control_root, alive, &fence_start_time_ms)
}

/// [`live_cutover_fence`] with injected liveness and start-time probes.
pub fn live_cutover_fence_probed(control_root: &Path, alive: &dyn Fn(i64) -> bool, start_time: &dyn Fn(i64) -> Option<u64>) -> RkResult<Option<LiveFence>> {
    let path = cutover_drain_fence_path(control_root);
    let text = match fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(RkError::new(format!("cutover drain fence is invalid: {error}"))),
    };
    let current: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("cutover drain fence is invalid: {error}")))?;
    let Some(read) = parse_fence(&current) else {
        return Err(RkError::new("cutover drain fence is invalid"));
    };
    let owner = fence_owner_state(read.pid, read.owner_start_ms, alive, start_time);
    if owner == FenceOwner::Dead {
        return Ok(None);
    }
    Ok(Some(LiveFence { token: read.token, pid: read.pid, created_at_ms: read.created_at_ms, owner, phase: read.phase, deadline_ms: read.deadline_ms }))
}

/// Proves the broker has no open requests, using the broker's `DRAIN_STATUS` reply.
/// `load_identity` reads `<runtime root>/runtime/runtime-manifest.json` (or the one a host not yet cut over to the
/// runtime root still has under the control root). The broker crate supplies
/// the loader and the transport. The runtime root is taken to be the control root; see
/// [`prove_broker_requests_drained_in`] for a runtime root of its own.
pub fn prove_broker_requests_drained<T: DrainStatusTransport>(
    control_root: &Path,
    endpoint: &Path,
    load_identity: impl Fn(&Path) -> RkResult<RuntimeIdentity>,
    transport: &T,
) -> RkResult<BrokerDrainProof> {
    prove_broker_requests_drained_in(control_root, control_root, endpoint, load_identity, transport)
}

/// The live runtime directory whose manifest names the running broker: `<runtime root>/runtime`; before the first
/// cutover to the runtime root, `<control root>/runtime`, or the legacy `runtime-current` link there.
pub fn live_runtime_dir(runtime_root: &Path, control_root: &Path) -> PathBuf {
    let runtime_root = resolve_path(runtime_root);
    let control_root = resolve_path(control_root);
    for root in [&runtime_root, &control_root] {
        if root.join("runtime").is_dir() {
            return root.join("runtime");
        }
    }
    for root in [&runtime_root, &control_root] {
        if root.join("runtime-current").exists() {
            return root.join("runtime-current");
        }
    }
    runtime_root.join("runtime")
}

/// [`prove_broker_requests_drained`] with a runtime root apart from the control root.
pub fn prove_broker_requests_drained_in<T: DrainStatusTransport>(
    control_root: &Path,
    runtime_root: &Path,
    endpoint: &Path,
    load_identity: impl Fn(&Path) -> RkResult<RuntimeIdentity>,
    transport: &T,
) -> RkResult<BrokerDrainProof> {
    // A host that has not yet migrated still has only a runtime under the control root (or the legacy
    // `runtime-current` link), which names the running broker until its next cutover.
    let live = live_runtime_dir(runtime_root, control_root);
    let manifest = live.join("runtime-manifest.json");
    let runtime = load_identity(&manifest)?;
    let request = BrokerRequest::DrainStatus(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: runtime.for_installed_broker() });
    let status = match transport.drain_status(endpoint, &request) {
        Ok(status) => status,
        Err(error) if error.message.to_lowercase().contains(BROKER_UNAVAILABLE) => {
            return Ok(BrokerDrainProof { present: false, runtime });
        }
        Err(error) => return Err(error),
    };
    let invalid = || RkError::new("broker returned invalid cutover drain status");
    let open = safe_integer(status.get("open")).ok_or_else(invalid)?;
    let in_flight = status.get("inFlight").and_then(Value::as_array).ok_or_else(invalid)?;
    // A journaling broker reports `running`: queued and held jobs stay in its journal and run on the next broker, so
    // only jobs that run block an activation. An older broker has no such field and every open job blocks.
    let running = safe_integer(status.get("running"));
    let blocking = running.unwrap_or(open);
    if blocking != 0 {
        let jobs = in_flight
            .iter()
            .filter(|job| running.is_none() || field(job, "state") != Value::String("QUEUED".to_owned()))
            .map(|job| {
                if !job.is_object() {
                    return Err(invalid());
                }
                Ok(format!(
                    "{} ({}, {}ms, {})",
                    text(&field(job, "id")),
                    or_default(&field(job, "state"), "UNKNOWN"),
                    or_default(&field(job, "elapsedMs"), "0"),
                    or_default(&field(job, "command"), "command pending"),
                ))
            })
            .collect::<RkResult<Vec<_>>>()?;
        return Err(RkError::new(format!("cannot activate while {blocking} broker request(s) are in flight: {}. Inspect with 'rustright list' or 'rustright status <request-id>'.", jobs.join("; "))));
    }
    Ok(BrokerDrainProof { present: true, runtime })
}

/// Validates a host-absolute path from a CLI argument and returns it lexically normalized.
/// Only the host's own path rules apply here, which is why this
/// differs from the config crate's path check.
pub fn absolute_host_path(value: &Path, name: &str) -> RkResult<PathBuf> {
    if !value.is_absolute() {
        return Err(RkError::new(format!("--{name} must be an absolute path")));
    }
    Ok(lexical_normalize(value))
}

/// Errors unless `path` is a regular file as reported by `stat`.
pub fn assert_file(path: &Path, label: &str, stat: impl Fn(&Path) -> io::Result<Metadata>) -> RkResult<()> {
    if !stat(path).map_err(io_error)?.is_file() {
        return Err(RkError::new(format!("{label} must be a regular file")));
    }
    Ok(())
}

/// Errors unless `path` is a directory as reported by `stat`.
pub fn assert_directory(path: &Path, label: &str, stat: impl Fn(&Path) -> io::Result<Metadata>) -> RkResult<()> {
    if !stat(path).map_err(io_error)?.is_dir() {
        return Err(RkError::new(format!("{label} must be a directory")));
    }
    Ok(())
}

/// Whether `path` is `root` or lies beneath it, by lexical comparison only.
pub fn contained(path: &Path, root: &Path) -> bool {
    let value = relative(root, path);
    let text = value.to_string_lossy();
    text.is_empty() || (!text.starts_with("..") && !value.is_absolute())
}

/// Proves no client run lease with a live owner exists. Leases whose owner is
/// gone are ignored.
pub fn prove_development_runs_drained(control_root: &Path) -> RkResult<RunsDrain> {
    prove_development_runs_drained_with(control_root, read_entries, read_text, process_alive, process_start_time_ms)
}

/// [`prove_development_runs_drained`] with injected directory listing, file reading and liveness.
pub fn prove_development_runs_drained_with(
    control_root: &Path,
    list: impl Fn(&Path) -> io::Result<Vec<DirEntryInfo>>,
    load: impl Fn(&Path) -> io::Result<String>,
    alive: impl Fn(i64) -> bool,
    start_time: impl Fn(i64) -> Option<u64>,
) -> RkResult<RunsDrain> {
    let runs_directory = build_control_dir(control_root).join("global").join("runs");
    let entries = match list(&runs_directory) {
        Ok(entries) => entries,
        Err(error) if error.kind() == io::ErrorKind::NotFound => {
            return Ok(RunsDrain { runs_directory, live: Vec::new(), stale: Vec::new() });
        }
        Err(error) => return Err(RkError::new(format!("cannot prove client run drain: {error}"))),
    };
    let mut live = Vec::new();
    let mut stale = Vec::new();
    for entry in entries.iter().filter(|entry| entry.name.ends_with(".json")) {
        let Ok(text) = load(&runs_directory.join(&entry.name)) else {
            continue;
        };
        let Ok(lease) = serde_json::from_str::<Value>(&text) else {
            continue;
        };
        let owner = ownership_of(&lease);
        let Some(pid) = safe_integer(lease.get("pid")).filter(|pid| *pid > 0).or(owner.map(|(pid, _)| pid)) else {
            continue;
        };
        let recorded_start = owner.filter(|(owner_pid, _)| *owner_pid == pid).and_then(|(_, start)| start);
        if !owner_is_live(pid, recorded_start, &alive, &start_time) {
            stale.push(format!("stale: {} (pid {pid} gone)", strip_json(&entry.name)));
        } else {
            live.push(LiveRun { id: strip_json(&entry.name).to_owned(), pid, command: field(&lease, "command"), started_at: field(&lease, "startedAt") });
        }
    }
    if !live.is_empty() {
        let runs = live.iter().map(|run| format!("{} (pid {}, {})", run.id, run.pid, or_default(&run.command, "command unavailable"))).collect::<Vec<_>>();
        return Err(RkError::new(format!("cannot activate while {} client run(s) are in progress: {}. Retry after they finish.", live.len(), runs.join("; "))));
    }
    Ok(RunsDrain { runs_directory, live, stale })
}

/// Proves no thin request marker remains in `global/active`, after the client-run proof passes.
pub fn prove_thin_requests_drained(control_root: &Path, clock: &dyn Clock) -> RkResult<ThinDrain> {
    prove_thin_requests_drained_with(control_root, clock, read_entries, read_text, process_alive, process_start_time_ms)
}

/// [`prove_thin_requests_drained`] with injected listing, reading, time and liveness.
pub fn prove_thin_requests_drained_with(
    control_root: &Path,
    clock: &dyn Clock,
    list: impl Fn(&Path) -> io::Result<Vec<DirEntryInfo>>,
    load: impl Fn(&Path) -> io::Result<String>,
    alive: impl Fn(i64) -> bool,
    start_time: impl Fn(i64) -> Option<u64>,
) -> RkResult<ThinDrain> {
    let runs = prove_development_runs_drained_with(control_root, &list, &load, &alive, &start_time)?;
    let mut stale = runs.stale;
    let active_directory = build_control_dir(control_root).join("global").join("active");
    let entries = match list(&active_directory) {
        Ok(entries) => entries,
        Err(error) if error.kind() == io::ErrorKind::NotFound => {
            return Ok(ThinDrain { active_directory, present: false, stale });
        }
        Err(error) => return Err(RkError::new(format!("cannot prove thin request drain: {error}"))),
    };
    let mut in_flight = Vec::new();
    for entry in entries.iter().filter(|entry| entry.is_file && entry.name.ends_with(".json")) {
        let marker: Value = load(&active_directory.join(&entry.name)).ok().and_then(|text| serde_json::from_str(&text).ok()).unwrap_or(Value::Null);
        if let Some((pid, recorded_start)) = ownership_of(&marker) {
            if !owner_is_live(pid, recorded_start, &alive, &start_time) {
                let id = or_default(&field(&marker, "id"), strip_json(&entry.name));
                stale.push(format!("stale: {id} (pid {pid} gone)"));
                continue;
            }
        }
        let started_at = field(&marker, "startedAt");
        let started_ms = started_at.as_str().and_then(parse_iso8601_utc_millis);
        in_flight.push(ThinRequest {
            id: or_default(&field(&marker, "id"), strip_json(&entry.name)),
            workspace_key: field(&marker, "workspaceKey"),
            command: field(&marker, "command"),
            started_at,
            elapsed_ms: started_ms.map(|started| clock.now_ms().saturating_sub(started)),
        });
    }
    if !in_flight.is_empty() {
        let requests = in_flight
            .iter()
            .map(|request| {
                let elapsed = request.elapsed_ms.map_or_else(|| "0".to_owned(), |ms| ms.to_string());
                format!("{} ({elapsed}ms, {})", request.id, or_default(&request.command, "command unavailable"))
            })
            .collect::<Vec<_>>();
        return Err(RkError::new(format!(
            "cannot activate while {} thin request(s) are in flight: {}. Inspect with 'rustright list' or 'rustright status <request-id>'.",
            in_flight.len(),
            requests.join("; ")
        )));
    }
    Ok(ThinDrain { active_directory, present: true, stale })
}

/// Whether a fence file carries a drain schema this broker reads: the current one or the legacy spelling.
fn drain_schema_matches(fence: &Value) -> bool {
    matches!(fence.get("schema").and_then(Value::as_str), Some(CUTOVER_DRAIN_SCHEMA | RUSTRIGHT_CUTOVER_DRAIN_SCHEMA))
}

/// `ownership.pid` / `ownership.startTimeMs` of a request record, when it names a pid.
fn ownership_of(record: &Value) -> Option<(i64, Option<u64>)> {
    let ownership = record.get("ownership")?;
    let pid = safe_integer(ownership.get("pid")).filter(|pid| *pid > 0)?;
    Some((pid, ownership.get("startTimeMs").and_then(Value::as_u64)))
}

/// False when the pid is dead, or alive with a different start time (pid reuse). A missing
/// start time on either side never proves reuse.
fn owner_is_live(pid: i64, recorded_start: Option<u64>, alive: &impl Fn(i64) -> bool, start_time: &impl Fn(i64) -> Option<u64>) -> bool {
    if !alive(pid) {
        return false;
    }
    match (recorded_start, start_time(pid)) {
        (Some(recorded), Some(observed)) => recorded == observed,
        _ => true,
    }
}

/// Writes the new fence record whole to a private temp file beside the fence, makes it durable, and renames it over the fence path (a replace on every
/// platform). Called only under [`lock_fence`]: the caller has already read and judged whatever fence stood there.
fn publish_fence(path: &Path, token: &str, clock: &dyn Clock, switch_budget_ms: u64, start_time: &dyn Fn(i64) -> Option<u64>) -> io::Result<()> {
    let now = clock.now_ms();
    let pid = std::process::id();
    let record = FenceFile {
        schema: CUTOVER_DRAIN_SCHEMA,
        pid,
        token: token.to_owned(),
        created_at: iso8601_utc_millis(now),
        owner_start_ms: start_time(i64::from(pid)),
        phase: FENCE_PHASE_DRAIN.to_owned(),
        deadline_ms: now.saturating_add(switch_budget_ms),
    };
    let line = serde_json::to_string(&record).map_err(io::Error::other)?;
    let temp = path.with_file_name(format!("cutover-drain.json.new-{}", &token[..token.len().min(16)]));
    let written = (|| -> io::Result<()> {
        let mut file = open_new_private(&temp)?;
        file.write_all(format!("{line}\n").as_bytes())?;
        rustright_core::fs::durable_sync(&file)?;
        drop(file);
        fs::rename(&temp, path)
    })();
    if written.is_err() {
        let _ = fs::remove_file(&temp);
    }
    written
}

/// A fence in a schema this broker reads, with a string token and a safe-integer pid. Old fences carry no owner start,
/// phase or deadline; those read as `None`.
fn parse_fence(fence: &Value) -> Option<FenceRead> {
    if !drain_schema_matches(fence) {
        return None;
    }
    let token = fence.get("token").and_then(Value::as_str)?.to_owned();
    let pid = safe_integer(fence.get("pid"))?;
    Some(FenceRead {
        token,
        pid,
        created_at_ms: fence.get("createdAt").and_then(Value::as_str).and_then(parse_iso8601_utc_millis),
        owner_start_ms: fence.get("ownerStartMs").and_then(Value::as_u64),
        phase: fence.get("phase").and_then(Value::as_str).map(str::to_owned),
        deadline_ms: fence.get("deadlineMs").and_then(Value::as_u64),
    })
}

/// `Dead` only when the pid is gone or alive with a start time other than the recorded one. A missing recording,
/// an unreadable live start time or a pid that names no single process (`<= 0`) is `Unknown`, never `Dead`.
pub fn fence_owner_state(pid: i64, recorded_start: Option<u64>, alive: &dyn Fn(i64) -> bool, start_time: &dyn Fn(i64) -> Option<u64>) -> FenceOwner {
    if pid <= 0 {
        return FenceOwner::Unknown;
    }
    if !alive(pid) {
        return FenceOwner::Dead;
    }
    match (recorded_start, start_time(pid)) {
        (Some(recorded), Some(observed)) if recorded == observed => FenceOwner::Live,
        (Some(_), Some(_)) => FenceOwner::Dead,
        _ => FenceOwner::Unknown,
    }
}

/// The stable advisory lock file beside the fence. It is created once and never removed, so no holder can delete another holder's lock and the
/// operating system releases it when its holder's handle closes (a crashed holder never strands it).
const FENCE_LOCK_FILE: &str = "cutover-drain.json.lock";
/// How long a fence operation waits for another one. A fence operation is a few small file operations; a holder that keeps the lock this long is wedged,
/// and the operation then fails closed (the fence is neither created, replaced nor removed) rather than proceed unserialized.
const FENCE_LOCK_WAIT_MS: u64 = 10_000;

/// Exclusive hold on the fence's lock file; dropping it releases the lock.
#[derive(Debug)]
pub struct FenceLock {
    _file: File,
}

/// Takes the fence lock, waiting up to `FENCE_LOCK_WAIT_MS` of real time (a lock wait is not a [`Clock`] quantity). Every create, reclaim, phase update
/// and release of the fence runs under it, and re-reads the fence's identity and token under it.
pub fn lock_fence(fence_path: &Path) -> RkResult<FenceLock> {
    let lock_path = fence_path.with_file_name(FENCE_LOCK_FILE);
    let deadline = std::time::Instant::now() + std::time::Duration::from_millis(FENCE_LOCK_WAIT_MS);
    loop {
        match try_lock_fence(&lock_path).map_err(io_error)? {
            Some(file) => return Ok(FenceLock { _file: file }),
            None if std::time::Instant::now() >= deadline => {
                return Err(RkError::new(format!("the cutover drain fence lock {} stayed held for {FENCE_LOCK_WAIT_MS} ms; the fence was left as it is", lock_path.display())));
            }
            None => std::thread::sleep(std::time::Duration::from_millis(5)),
        }
    }
}

/// One non-blocking attempt: `Some` when this call now holds the lock, `None` when another holder does.
#[cfg(unix)]
fn try_lock_fence(lock_path: &Path) -> io::Result<Option<File>> {
    use std::os::fd::AsRawFd;
    let file = OpenOptions::new().read(true).write(true).create(true).truncate(false).open(lock_path)?;
    // SAFETY: flock on a descriptor `file` owns for the whole call, with no pointers.
    if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } == 0 {
        return Ok(Some(file));
    }
    let error = io::Error::last_os_error();
    if error.kind() == io::ErrorKind::WouldBlock {
        Ok(None)
    } else {
        Err(error)
    }
}

/// Windows: the holder keeps its handle open with `FILE_SHARE_READ` only, so every other open that asks for write access fails with a sharing
/// violation until the handle closes (the same exclusion the producer lock in `rustright-state` uses).
#[cfg(windows)]
fn try_lock_fence(lock_path: &Path) -> io::Result<Option<File>> {
    use std::os::windows::fs::OpenOptionsExt;
    const FILE_SHARE_READ: u32 = 1;
    const ERROR_SHARING_VIOLATION: i32 = 32;
    const ERROR_LOCK_VIOLATION: i32 = 33;
    match OpenOptions::new().read(true).write(true).create(true).truncate(false).share_mode(FILE_SHARE_READ).open(lock_path) {
        Ok(file) => Ok(Some(file)),
        Err(error) if matches!(error.raw_os_error(), Some(ERROR_SHARING_VIOLATION | ERROR_LOCK_VIOLATION)) => Ok(None),
        Err(error) => Err(error),
    }
}

/// Start time of the fence owner for the real probe: the shared process-identity reader (Unix `proc`/`proc_pidinfo`,
/// Windows `GetProcessTimes`). `None` when unreadable, which makes the owner `Unknown`.
fn fence_start_time_ms(pid: i64) -> Option<u64> {
    rustright_process::process_identity(u32::try_from(pid).ok()?).start_time_ms
}

/// Creates a new file that must not already exist, with mode 0600 on Unix.
#[cfg(unix)]
fn open_new_private(path: &Path) -> io::Result<File> {
    use std::os::unix::fs::OpenOptionsExt;
    OpenOptions::new().write(true).create_new(true).mode(0o600).open(path)
}

#[cfg(not(unix))]
fn open_new_private(path: &Path) -> io::Result<File> {
    OpenOptions::new().write(true).create_new(true).open(path)
}

fn remove_if_present(path: &Path) -> RkResult<()> {
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(io_error(error)),
    }
}

/// 244 bits from two UUIDv4s, rendered as 64 lowercase hex characters.
fn new_token() -> String {
    format!("{}{}", uuid::Uuid::new_v4().simple(), uuid::Uuid::new_v4().simple())
}

fn read_entries(path: &Path) -> io::Result<Vec<DirEntryInfo>> {
    fs::read_dir(path)?
        .map(|entry| {
            let entry = entry?;
            Ok(DirEntryInfo { name: entry.file_name().to_string_lossy().into_owned(), is_file: entry.file_type().is_ok_and(|kind| kind.is_file()) })
        })
        .collect()
}

fn read_text(path: &Path) -> io::Result<String> {
    fs::read_to_string(path)
}

fn strip_json(name: &str) -> &str {
    name.strip_suffix(".json").unwrap_or(name)
}

fn field(value: &Value, key: &str) -> Value {
    value.get(key).cloned().unwrap_or(Value::Null)
}

/// Template-literal rendering: strings verbatim, other JSON as its text.
fn text(value: &Value) -> String {
    match value {
        Value::String(string) => string.clone(),
        other => other.to_string(),
    }
}

/// `value ?? fallback`: null and absent both take the fallback.
fn or_default(value: &Value, fallback: &str) -> String {
    match value {
        Value::Null => fallback.to_owned(),
        other => text(other),
    }
}

/// Truthiness (JavaScript semantics) for the JSON shapes a fence file can hold.
fn is_truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(flag) => *flag,
        Value::Number(number) => number.as_f64().is_some_and(|n| n != 0.0),
        Value::String(string) => !string.is_empty(),
        Value::Array(_) | Value::Object(_) => true,
    }
}

/// `Number.isSafeInteger` over an optional JSON value.
fn safe_integer(value: Option<&Value>) -> Option<i64> {
    value?.as_i64().filter(|n| (-MAX_SAFE_INTEGER..=MAX_SAFE_INTEGER).contains(n))
}

/// Absolute form of `path`, relative paths resolved against the current directory, then normalized.
fn resolve_path(path: &Path) -> PathBuf {
    let absolute = if path.is_absolute() { path.to_path_buf() } else { std::env::current_dir().map_or_else(|_| path.to_path_buf(), |cwd| cwd.join(path)) };
    lexical_normalize(&absolute)
}

/// Removes `.` and resolves `..` lexically.
fn lexical_normalize(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

/// Lexical `path.relative(from, to)` over resolved paths.
fn relative(from: &Path, to: &Path) -> PathBuf {
    let from_abs = resolve_path(from);
    let to_abs = resolve_path(to);
    let from_parts: Vec<Component<'_>> = from_abs.components().collect();
    let to_parts: Vec<Component<'_>> = to_abs.components().collect();
    let common = from_parts.iter().zip(&to_parts).take_while(|(a, b)| a == b).count();
    let mut out = PathBuf::new();
    for _ in common..from_parts.len() {
        out.push("..");
    }
    for part in &to_parts[common..] {
        out.push(part.as_os_str());
    }
    out
}

#[cfg(unix)]
fn process_alive(pid: i64) -> bool {
    let Ok(pid) = i32::try_from(pid) else {
        return false;
    };
    // SAFETY: kill with signal 0 delivers nothing; it only reports whether the PID exists.
    if unsafe { libc::kill(pid, 0) } == 0 {
        return true;
    }
    io::Error::last_os_error().raw_os_error() == Some(libc::EPERM)
}

#[cfg(windows)]
fn process_alive(pid: i64) -> bool {
    use windows_sys::Win32::Foundation::{CloseHandle, GetLastError};
    use windows_sys::Win32::System::Threading::{GetExitCodeProcess, OpenProcess};

    const PROCESS_QUERY_LIMITED_INFORMATION: u32 = 0x1000;
    const STILL_ACTIVE: u32 = 259;
    const ERROR_INVALID_PARAMETER: u32 = 87;

    let Ok(pid) = u32::try_from(pid) else {
        return false;
    };
    // SAFETY: OpenProcess takes plain values; the handle is closed on every path.
    unsafe {
        let handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if handle.is_null() {
            // Invalid parameter means no such PID; access denied means it exists.
            return GetLastError() != ERROR_INVALID_PARAMETER;
        }
        let mut code: u32 = 0;
        let ok = GetExitCodeProcess(handle, &mut code);
        CloseHandle(handle);
        ok == 0 || code == STILL_ACTIVE
    }
}

/// Process creation time in Unix milliseconds. Windows reads `GetProcessTimes`; elsewhere
/// there is no local reader, so reuse cannot be proven and a live pid counts as the owner.
#[cfg(windows)]
fn process_start_time_ms(pid: i64) -> Option<u64> {
    use windows_sys::Win32::Foundation::{CloseHandle, FILETIME};
    use windows_sys::Win32::System::Threading::{GetProcessTimes, OpenProcess};

    const PROCESS_QUERY_LIMITED_INFORMATION: u32 = 0x1000;
    const FILETIME_UNIX_EPOCH_TICKS: u64 = 116_444_736_000_000_000;

    let pid = u32::try_from(pid).ok()?;
    let zero = FILETIME { dwLowDateTime: 0, dwHighDateTime: 0 };
    let (mut created, mut exited, mut kernel, mut user) = (zero, zero, zero, zero);
    // SAFETY: every out-pointer targets a local FILETIME; the handle is closed on every path.
    let ok = unsafe {
        let handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if handle.is_null() {
            return None;
        }
        let ok = GetProcessTimes(handle, &mut created, &mut exited, &mut kernel, &mut user);
        CloseHandle(handle);
        ok
    };
    if ok == 0 || exited.dwHighDateTime != 0 || exited.dwLowDateTime != 0 {
        return None;
    }
    let ticks = (u64::from(created.dwHighDateTime) << 32) | u64::from(created.dwLowDateTime);
    ticks.checked_sub(FILETIME_UNIX_EPOCH_TICKS).map(|ticks| ticks / 10_000)
}

#[cfg(not(windows))]
fn process_start_time_ms(_pid: i64) -> Option<u64> {
    None
}

#[cfg(not(any(unix, windows)))]
fn process_alive(_pid: i64) -> bool {
    // Unknown platform: never prove a fence owner dead.
    true
}
