//! Functional candidate health, the cutover's health gate. Port of `healthProbe`,
//! `waitForSocket` and `functionalProbe` in `build-control-broker/src/runtime.mjs`.
//!
//! The probe starts the CANDIDATE `rustright-broker` from its staged runtime on a private
//! config, a private socket and a private data root under the control root. It never touches
//! the live socket or the live state. It waits for the socket to listen and the broker to
//! report `READY`, submits `cargo --version` through the protocol (`MANAGED_AGENT`), and
//! requires exit 0 with a `cargo ` version line. The child is stopped and the probe directory
//! removed on every path. Every wait is bounded by `timeout_ms`.

use crate::fsutil::{remove_tree_with_retry, set_mode, unique_name, write_atomic};
use crate::health::{functional_failure_detail, health_probe_endpoint, wait_for_broker_data_ready, Timing};
use crate::runtime::{broker_executable, read_manifest, verify_bundle};
use crate::transport::{listener_open, BrokerTransport};
use rustright_config::{validate_broker_config, Platform};
use rustright_core::{RkError, RkResult};
use rustright_process::{ContainedProcess, OwnedCommand, StdinMode};
use rustright_protocol::{BrokerRequest, BuildRequest, Frontend, ManagedAgentRequest, RuntimeIdentity, INSTALLED_BROKER_PROTOCOL};
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::fs::{self, File};
use std::path::Path;
use std::time::Duration;

/// Status id the probe sends, as Node's `runtime-health-probe`.
pub const PROBE_STATUS_ID: &str = "runtime-health-probe";
/// Longest socket path the platform accepts (`sockaddr_un`), without the terminating NUL.
pub const UNIX_SOCKET_PATH_LIMIT: usize = 103;

/// Inputs to one functional probe.
#[derive(Debug, Clone, Copy)]
pub struct ProbeInput<'a> {
    pub platform: Platform,
    /// The staged candidate runtime directory. Its binary is started, and its manifest is the identity.
    pub runtime_dir: &'a Path,
    /// The candidate config as the operator's files define it. The probe rewrites only the
    /// endpoint, the data root, the state and the fence, all under the probe directory.
    pub live_config: &'a Value,
    /// Parent of the isolated probe directory. Under the control root, so the socket path stays short.
    pub control_root: &'a Path,
    /// Workspace the `cargo --version` job runs in. Must hold a regular `Cargo.toml`.
    pub health_workspace: &'a Path,
    /// Bound for each phase: listening, readiness, and the functional job.
    pub timeout_ms: u64,
}

/// Process effects of the probe. Production uses [`SystemProbeHost`]; tests script them.
pub trait ProbeHost {
    /// Starts `broker` with `config`, stdout discarded and stderr written to `stderr_log`.
    fn spawn(&self, broker: &Path, config: &Path, stderr_log: &Path) -> RkResult<Box<dyn ProbeChild>>;
    /// Whether `endpoint` accepts a connection right now.
    fn listening(&self, endpoint: &str) -> bool;
}

/// A started candidate broker.
pub trait ProbeChild {
    /// The exit code once the child has exited, `None` while it runs.
    fn exited(&mut self) -> RkResult<Option<i32>>;
    /// Stops the child and waits, bounded. Graceful first where the platform allows it.
    fn terminate(&mut self) -> RkResult<()>;
}

/// The real process and socket effects.
#[derive(Debug, Default, Clone, Copy)]
pub struct SystemProbeHost;

/// The candidate as an owned, contained tree (a process group on Unix; on Windows a Job Object from creation, no console window), its identity durable
/// in the probe directory before it runs (GB-70). Its stderr is drained into the probe's log.
struct SystemChild {
    process: ContainedProcess,
    record: std::path::PathBuf,
}

/// Text of a spawn failure whose held candidate could not be proven stopped. The probe reads it as an unconfirmed reap, never as "nothing launched".
pub const HELD_CANDIDATE_UNCONFIRMED: &str = "the held candidate was not confirmed stopped";

/// How long the candidate's whole tree gets between the stop signal and the kill.
const CANDIDATE_STOP_GRACE: Duration = Duration::from_secs(5);

impl ProbeHost for SystemProbeHost {
    fn spawn(&self, broker: &Path, config: &Path, stderr_log: &Path) -> RkResult<Box<dyn ProbeChild>> {
        let log = File::create(stderr_log).map_err(|error| RkError::new(error.to_string()))?;
        let mut command = OwnedCommand::new(broker);
        command.command_mut().arg(config);
        // Held at its START gate: it runs only after its identity is recorded, so a crash of the installer never leaves an unrecorded candidate.
        let (mut process, gate) = ContainedProcess::spawn_gated(command, StdinMode::Null).map_err(|error| RkError::new(format!("cannot start candidate broker {}: {error}", broker.display())))?;
        let record = stderr_log.with_file_name("candidate-process.json");
        let written = serde_json::to_vec(&process.persisted()).map_err(|e| e.to_string()).and_then(|bytes| rustright_core::fs::atomic_write_private(&record, &bytes).map_err(|e| e.to_string()));
        if let Err(error) = written {
            drop(gate);
            let stopped = process.terminate(CANDIDATE_STOP_GRACE).is_complete();
            return Err(RkError::new(format!(
                "cannot record the candidate's ownership at {} ({error}); {}",
                record.display(),
                if stopped { "the held candidate was stopped and never ran" } else { HELD_CANDIDATE_UNCONFIRMED }
            )));
        }
        if let Err(error) = gate.release() {
            // The candidate is still held at its gate: stop it, and say so when that cannot be proven.
            let stopped = process.terminate(CANDIDATE_STOP_GRACE).is_complete();
            let outcome = if stopped { "the held candidate was stopped and never ran" } else { HELD_CANDIDATE_UNCONFIRMED };
            return Err(RkError::new(format!("cannot release candidate broker {}: {error}; {outcome}", broker.display())));
        }
        if let Some(mut stdout) = process.child_mut().take_stdout() {
            std::thread::spawn(move || {
                let _ = std::io::copy(&mut stdout, &mut std::io::sink());
            });
        }
        if let Some(mut stderr) = process.child_mut().take_stderr() {
            let mut log = log;
            std::thread::spawn(move || {
                let _ = std::io::copy(&mut stderr, &mut log);
            });
        }
        Ok(Box::new(SystemChild { process, record }))
    }

    fn listening(&self, endpoint: &str) -> bool {
        listener_open(endpoint)
    }
}

impl ProbeChild for SystemChild {
    fn exited(&mut self) -> RkResult<Option<i32>> {
        self.process.child_mut().try_wait().map(|status| status.map(|status| status.code().unwrap_or(-1))).map_err(|error| RkError::new(error.to_string()))
    }

    /// Stops the candidate and every descendant, bounded. `Ok` only when the whole tree is proven gone (then its ownership record is removed); anything
    /// else keeps the record and is an error naming why.
    fn terminate(&mut self) -> RkResult<()> {
        let report = self.process.terminate(CANDIDATE_STOP_GRACE);
        // Only a complete owned-tree proof releases the ownership record: survivors and an unknown proof both keep it (RR-REAP).
        if report.is_complete() {
            let _ = std::fs::remove_file(&self.record);
            Ok(())
        } else {
            Err(RkError::new(format!(
                "the candidate's process tree is not confirmed stopped ({}); its ownership record {} is kept",
                report.reason.as_deref().unwrap_or("unknown"),
                self.record.display()
            )))
        }
    }
}

/// A fresh 12-hex-digit probe id. Short, so the socket path stays under the platform limit.
pub fn new_probe_id() -> String {
    unique_name("")[..12].to_owned()
}

/// Builds the probe config from the candidate's live config. Node `healthProbe`'s `probeConfig`:
/// the endpoint, the data root, the state, the receipts and the fence move under `probe_root`,
/// so the probe cannot read or write the live state, and the fence is absent (no PENDING).
/// The result must pass the broker's own validator.
pub fn probe_config(live: &Value, platform: Platform, endpoint: &str, probe_root: &Path) -> RkResult<Value> {
    let mut config = live.clone();
    let scratch = probe_scratch_root(platform, probe_root, live);
    let data = scratch.join("data");
    if platform == Platform::Windows {
        config["windowsPipe"] = json!(endpoint);
    } else {
        config["unixSocket"] = json!(endpoint);
    }
    if config.get("sccache").and_then(|sccache| sccache.get("mode")).and_then(Value::as_str) == Some("managed") && platform == Platform::Windows {
        config["sccache"]["gatewayPort"] = json!(free_loopback_port()?);
    }
    let broker = config.get_mut("broker").and_then(Value::as_object_mut).ok_or_else(|| RkError::new("candidate config has no broker section"))?;
    broker.insert("activationFencePath".into(), json!(probe_root.join("activation-fence.json").to_string_lossy()));
    broker.insert("stateFile".into(), json!(probe_root.join("state.json").to_string_lossy()));
    broker.insert("receiptsDir".into(), json!(rustright_state::receipts_dir(&data).to_string_lossy()));
    // Always set: without it the control root defaults to the probe data root, and the state file
    // under the probe root would fall outside it.
    broker.insert("controlRoot".into(), json!(probe_root.to_string_lossy()));
    let external = broker.get_mut("externalRoot").and_then(Value::as_object_mut).ok_or_else(|| RkError::new("candidate config has no broker.externalRoot"))?;
    external.insert("path".into(), json!(data.to_string_lossy()));
    // The live config may carry an explicit tempRoot (the installer writes one); the probe gateway
    // would otherwise unlink the live cache socket under it. Isolate it under the probe root.
    config["broker"]["tempRoot"] = json!(scratch.join("tmp").to_string_lossy());
    validate_broker_config(&config).map_err(|error| RkError::new(format!("probe config is not accepted by the broker: {}", error.message)))?;
    Ok(config)
}

/// Where the probe broker writes its data root and temp root. On macOS and Linux that is a short
/// `<live data root>/tmp/rrh-<probe>` directory on the data volume: the control root sits on the internal drive,
/// where the broker refuses job writes (rustright#93), and `~/Library/Application Support/...` is too long for the
/// gateway socket (`sun_path`, 104 bytes). On Windows, or without a live data root, it is the probe root itself.
/// The probe removes it with the probe root.
pub(crate) fn probe_scratch_root(platform: Platform, probe_root: &Path, live: &Value) -> std::path::PathBuf {
    if platform.is_windows() {
        return probe_root.to_path_buf();
    }
    let name = probe_root.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_else(|| "probe".to_owned());
    match live.pointer("/broker/externalRoot/path").and_then(Value::as_str) {
        Some(data_root) => Path::new(data_root).join("tmp").join(format!("rrh-{name}")),
        None => probe_root.to_path_buf(),
    }
}

fn free_loopback_port() -> RkResult<u16> {
    let listener = std::net::TcpListener::bind("127.0.0.1:0").map_err(|error| RkError::new(format!("cannot allocate a probe sccache port: {error}")))?;
    listener.local_addr().map(|address| address.port()).map_err(|error| RkError::new(error.to_string()))
}

/// Endpoint of the probe: a socket inside the probe directory on POSIX, a named pipe on Windows.
fn probe_endpoint(platform: Platform, probe_root: &Path, id: &str) -> RkResult<String> {
    if platform == Platform::Windows {
        return health_probe_endpoint(platform, id);
    }
    let endpoint = probe_root.join("b.sock").to_string_lossy().into_owned();
    if endpoint.len() > UNIX_SOCKET_PATH_LIMIT {
        return Err(RkError::new(format!("probe socket path is {} bytes; the limit is {UNIX_SOCKET_PATH_LIMIT}: shorten the control root", endpoint.len())));
    }
    Ok(endpoint)
}

/// The `MANAGED_AGENT` request the probe submits: `cargo --version` in the health workspace.
pub fn functional_request(identity: &RuntimeIdentity, workspace: &Path) -> RkResult<Value> {
    let request = ManagedAgentRequest {
        protocol: INSTALLED_BROKER_PROTOCOL.to_owned(),
        runtime: identity.for_installed_broker(),
        shim: "cargo".to_owned(),
        observed_environment: BTreeMap::new(),
        request: BuildRequest {
            frontend: Frontend::Cargo,
            // A real job, not a version probe: the broker answers `cargo --version` from the pinned digest without running anything, so it
            // would exercise neither a job session nor the managed root (no receipt). `metadata --no-deps` runs the pinned cargo and fetches nothing.
            argv: ["metadata", "--no-deps", "--format-version", "1"].map(str::to_owned).to_vec(),
            workspace: workspace.to_string_lossy().into_owned(),
            environment: BTreeMap::new(),
            profile: None,
            configuration: None,
            managed_tool_root: None,
        },
        priority: None,
        execution: None,
        evidence_class: None,
        id: None,
        exclusive: Vec::new(),
        cancel_on_disconnect: false,
        adapter: None,
        test_environment: Default::default(),
        quiet_lease: None,
        gate_commit: None,
        class_a: None,
        dropped_environment: Vec::new(),
        run: None,
        require_warm: false,
        attestation: None,
        credential_stdin: None,
        entrypoint: None,
    };
    serde_json::to_value(BrokerRequest::ManagedAgent(request)).map_err(|error| RkError::new(error.to_string()))
}

/// Whether the candidate's whole tree was proven stopped and reaped when the probe ended.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ReapProof {
    /// The tree is proven gone (or nothing was ever launched): the staged runtime and the probe directory may be removed.
    Reaped,
    /// The stop could not be confirmed: the candidate may still be running from its staged runtime. Nothing it runs from may be deleted or replaced.
    Unconfirmed { detail: String },
}

/// The probe's typed end: the functional result AND the reap proof, kept apart so a caller never reads "failed" as "stopped".
#[derive(Debug)]
pub struct ProbeOutcome {
    /// Whether the candidate listened, reported READY and ran the functional job (a failed removal of the probe directory after a proven reap is folded in).
    pub functional: RkResult<()>,
    pub reap: ReapProof,
    /// The probe's private directory, when one was created. It holds the candidate's ownership record and is kept while `reap` is `Unconfirmed`.
    pub probe_root: Option<std::path::PathBuf>,
    /// The probe's private endpoint, when one was allocated.
    pub endpoint: Option<String>,
}

impl ProbeOutcome {
    fn before_launch(error: RkError) -> Self {
        Self { functional: Err(error), reap: ReapProof::Reaped, probe_root: None, endpoint: None }
    }

    /// True only on a positive proof that the candidate is stopped and reaped.
    pub fn is_reaped(&self) -> bool {
        self.reap == ReapProof::Reaped
    }

    /// The collapsed view: an unconfirmed stop turns a pass into an error and joins a failure's message, both naming the kept probe directory.
    pub fn into_result(self) -> RkResult<()> {
        match self.reap {
            ReapProof::Reaped => self.functional,
            ReapProof::Unconfirmed { detail } => {
                let root = self.probe_root.as_deref().map(|root| root.display().to_string()).unwrap_or_default();
                let kept = format!("the probe directory {root} is kept for recovery");
                Err(match self.functional {
                    Err(primary) => RkError::new(format!("{}; cleanup failed too: {detail}; {kept}", primary.message)),
                    Ok(()) => RkError::new(format!("runtime health probe could not stop the candidate: {detail}; {kept}")),
                })
            }
        }
    }
}

/// What the probe kept when its candidate could not be proven stopped: enough for a caller to fence the tree the candidate may still run from.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UnreapedHealth {
    pub detail: String,
    /// The kept probe directory, with the candidate's ownership record when one was written.
    pub probe_root: Option<std::path::PathBuf>,
    pub endpoint: Option<String>,
}

/// A failed health gate. `unreaped` is `Some` when the candidate may still be running from the runtime it was launched from: the caller must then
/// neither delete nor swap that runtime over until a reap is proven. A plain [`RkError`] converts to a failure with a confirmed (or never needed) reap.
#[derive(Debug)]
pub struct HealthFailure {
    pub error: RkError,
    pub unreaped: Option<UnreapedHealth>,
}

impl From<RkError> for HealthFailure {
    fn from(error: RkError) -> Self {
        Self { error, unreaped: None }
    }
}

impl ProbeOutcome {
    /// The typed health-gate view: `Ok` only for a pass with a proven reap; any failure keeps the reap proof apart from the message.
    pub fn into_health(self) -> Result<(), HealthFailure> {
        let unreaped = match &self.reap {
            ReapProof::Reaped => None,
            ReapProof::Unconfirmed { detail } => Some(UnreapedHealth { detail: detail.clone(), probe_root: self.probe_root.clone(), endpoint: self.endpoint.clone() }),
        };
        self.into_result().map_err(|error| HealthFailure { error, unreaped })
    }
}

/// Runs the functional probe against `input.runtime_dir`. Returns `Ok` only when the candidate
/// listened, reported READY, ran `cargo --version` to exit 0 with a version line, and was proven stopped.
/// A caller that decides whether the staged runtime may be deleted uses [`run_functional_probe_outcome`].
pub fn run_functional_probe(input: &ProbeInput<'_>, host: &dyn ProbeHost, transport: &dyn BrokerTransport, timing: &Timing<'_>) -> RkResult<()> {
    run_functional_probe_outcome(input, host, transport, timing).into_result()
}

/// The typed form of [`run_functional_probe`]: the functional result and the reap proof, never collapsed.
pub fn run_functional_probe_outcome(input: &ProbeInput<'_>, host: &dyn ProbeHost, transport: &dyn BrokerTransport, timing: &Timing<'_>) -> ProbeOutcome {
    let prepared = (|| -> RkResult<(RuntimeIdentity, std::path::PathBuf, String, std::path::PathBuf)> {
        let manifest = read_manifest(input.runtime_dir)?;
        verify_bundle(input.runtime_dir, &manifest)?;
        let identity = manifest.identity()?;
        if !input.health_workspace.join("Cargo.toml").is_file() {
            return Err(RkError::new("health workspace must contain a regular Cargo.toml"));
        }
        let id = new_probe_id();
        let probe_root = input.control_root.join(".rh").join(format!("p-{id}"));
        let endpoint = probe_endpoint(input.platform, &probe_root, &id)?;
        let scratch = probe_scratch_root(input.platform, &probe_root, input.live_config);
        fs::create_dir_all(probe_root.join("data")).map_err(|error| RkError::new(error.to_string()))?;
        fs::create_dir_all(scratch.join("data")).map_err(|error| RkError::new(error.to_string()))?;
        set_mode(&probe_root, 0o700).map_err(|error| RkError::new(error.to_string()))?;
        Ok((identity, probe_root, endpoint, scratch))
    })();
    // Nothing was launched on a failure here, so there is nothing to reap.
    let (identity, probe_root, endpoint, scratch) = match prepared {
        Ok(prepared) => prepared,
        Err(error) => return ProbeOutcome::before_launch(error),
    };
    let (outcome, stopped) = probe_in(input, host, transport, timing, &identity, &probe_root, &endpoint);
    // GB-70: the probe directory holds the candidate's ownership record, its config, state and logs. It is removed only once the candidate's whole tree is
    // proven gone; otherwise it stays, with its ownership record, and the outcome says the stop is unconfirmed.
    if let Err(stop_error) = stopped {
        return ProbeOutcome { functional: outcome, reap: ReapProof::Unconfirmed { detail: stop_error.message }, probe_root: Some(probe_root), endpoint: Some(endpoint) };
    }
    if !scratch.starts_with(&probe_root) {
        let _ = remove_tree_with_retry(&scratch, input.platform);
    }
    let removed = remove_tree_with_retry(&probe_root, input.platform);
    let functional = match (outcome, removed) {
        (Err(error), _) => Err(error),
        (Ok(()), Err(error)) => Err(RkError::new(format!("runtime health probe could not remove its directory: {}", error.message))),
        (Ok(()), Ok(())) => Ok(()),
    };
    ProbeOutcome { functional, reap: ReapProof::Reaped, probe_root: Some(probe_root), endpoint: Some(endpoint) }
}

/// The probe's own result, and whether the candidate's tree was proven stopped.
type ProbeEnd = (RkResult<()>, RkResult<()>);

fn probe_in(input: &ProbeInput<'_>, host: &dyn ProbeHost, transport: &dyn BrokerTransport, timing: &Timing<'_>, identity: &RuntimeIdentity, probe_root: &Path, endpoint: &str) -> ProbeEnd {
    let started = (|| -> RkResult<(Value, std::path::PathBuf)> {
        let config = probe_config(input.live_config, input.platform, endpoint, probe_root)?;
        let config_path = probe_root.join("config.json");
        let mut bytes = serde_json::to_vec_pretty(&config).map_err(|error| RkError::new(error.to_string()))?;
        bytes.push(b'\n');
        write_atomic(&config_path, &bytes, 0o600, input.platform)?;
        Ok((config, config_path))
    })();
    let (config, config_path) = match started {
        Ok(started) => started,
        Err(error) => return (Err(error), Ok(())),
    };
    let broker = broker_executable(input.runtime_dir, input.platform);
    let stderr_log = probe_root.join("broker.stderr.log");
    let mut child = match host.spawn(&broker, &config_path, &stderr_log) {
        Ok(child) => child,
        Err(error) => {
            // A held candidate that could not be proven stopped may still run: that is an unconfirmed reap, not "nothing launched".
            let stopped = if error.message.contains(HELD_CANDIDATE_UNCONFIRMED) { Err(RkError::new(error.message.clone())) } else { Ok(()) };
            return (Err(error), stopped);
        }
    };
    // The job receipts the candidate writes under its own state.
    let receipts = config.pointer("/broker/externalRoot/path").and_then(Value::as_str).map(|root| rustright_state::receipts_dir(Path::new(root)));
    let result = drive(input, host, transport, timing, identity, endpoint, child.as_mut(), &stderr_log, receipts.as_deref());
    // Stop the candidate's whole tree on every path; the caller keeps what it owns until that is proven.
    let stopped = child.terminate();
    (result, stopped)
}

#[allow(clippy::too_many_arguments)]
fn drive(
    input: &ProbeInput<'_>,
    host: &dyn ProbeHost,
    transport: &dyn BrokerTransport,
    timing: &Timing<'_>,
    identity: &RuntimeIdentity,
    endpoint: &str,
    child: &mut dyn ProbeChild,
    stderr_log: &Path,
    receipts: Option<&Path>,
) -> RkResult<()> {
    // GB-70: one monotonic deadline for listening, readiness and the functional job together: each phase gets what is left, never a fresh timeout.
    let deadline = timing.clock.now_ms().saturating_add(input.timeout_ms);
    let remaining = || -> RkResult<u64> {
        let left = deadline.saturating_sub(timing.clock.now_ms());
        if left == 0 {
            Err(RkError::new(format!("runtime health probe exceeded its {}ms deadline (one deadline covers listening, readiness and the functional job)", input.timeout_ms)))
        } else {
            Ok(left)
        }
    };
    wait_for_listening(remaining()?, timing, host, endpoint, child, stderr_log)?;
    wait_for_broker_data_ready(remaining()?, timing, &|left| status_query(transport, endpoint, identity, left))?;
    functional_probe(transport, endpoint, identity, input.health_workspace, remaining()?)?;
    write_witness(receipts)
}

/// The functional job ran under the candidate's own job session on its private managed root: the candidate must have written the job's receipt there
/// (a regular, non-empty file in its receipts directory). A job that exits 0 without leaving that write behind did not exercise the managed root.
fn write_witness(receipts: Option<&Path>) -> RkResult<()> {
    let Some(dir) = receipts else {
        return Err(RkError::new("runtime health probe has no receipts directory to witness the candidate's write access"));
    };
    let written = || fs::read_dir(dir).ok().is_some_and(|entries| entries.flatten().any(|entry| entry.metadata().is_ok_and(|meta| meta.is_file() && meta.len() > 0)));
    // The receipt is persisted as the job is finalized, which may complete just after the RESULT reached the client: wait a bounded moment.
    let deadline = std::time::Instant::now() + std::time::Duration::from_secs(10);
    while !written() {
        if std::time::Instant::now() >= deadline {
            let state = dir.parent().unwrap_or(dir);
            let mut seen: Vec<String> = fs::read_dir(state).into_iter().flatten().flatten().map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
            seen.sort();
            return Err(RkError::new(format!(
                "broker functional health left no receipt under the candidate's managed root {}: write access is not witnessed (the state directory {} holds: {})",
                dir.display(),
                state.display(),
                if seen.is_empty() { "nothing".to_owned() } else { seen.join(", ") }
            )));
        }
        std::thread::sleep(std::time::Duration::from_millis(100));
    }
    Ok(())
}

/// Polls until the endpoint accepts a connection. Fails at once if the child exits first.
fn wait_for_listening(timeout_ms: u64, timing: &Timing<'_>, host: &dyn ProbeHost, endpoint: &str, child: &mut dyn ProbeChild, stderr_log: &Path) -> RkResult<()> {
    let deadline = timing.clock.now_ms().saturating_add(timeout_ms);
    loop {
        if let Some(code) = child.exited()? {
            return Err(RkError::new(format!("runtime health probe exited {code}: {}", read_tail(stderr_log))));
        }
        if host.listening(endpoint) {
            return Ok(());
        }
        let now = timing.clock.now_ms();
        if now >= deadline {
            return Err(RkError::new(format!("runtime health probe exceeded {timeout_ms}ms: {}", read_tail(stderr_log))));
        }
        (timing.sleep_ms)(25.min(deadline - now));
    }
}

/// One `STATUS` exchange, returning the status event. Node `queryBrokerHealth`.
fn status_query(transport: &dyn BrokerTransport, endpoint: &str, identity: &RuntimeIdentity, remaining: u64) -> RkResult<Value> {
    let request = json!({
        "type": "STATUS",
        "id": PROBE_STATUS_ID,
        "protocol": INSTALLED_BROKER_PROTOCOL,
        "runtime": identity.for_installed_broker(),
    });
    let events = transport.exchange(endpoint, &request, Duration::from_millis(remaining.max(1)), &|events| events.iter().any(|event| event.get("type").and_then(Value::as_str) == Some("STATUS")))?;
    events.into_iter().find(|event| event.get("type").and_then(Value::as_str) == Some("STATUS")).ok_or_else(|| RkError::new("broker readiness closed without STATUS"))
}

/// Submits `cargo --version` and checks the outcome. Node `functionalProbe`, plus the version line.
fn functional_probe(transport: &dyn BrokerTransport, endpoint: &str, identity: &RuntimeIdentity, workspace: &Path, timeout_ms: u64) -> RkResult<()> {
    let request = functional_request(identity, workspace)?;
    let events = transport.exchange(endpoint, &request, Duration::from_millis(timeout_ms.max(1)), &|events| events.iter().any(|event| event.get("type").and_then(Value::as_str) == Some("RESULT")))?;
    let mut stdout = String::new();
    let mut result = None;
    for event in &events {
        match event.get("type").and_then(Value::as_str) {
            Some("JOB_EVENT") => {
                let inner = event.get("event");
                if inner.and_then(|inner| inner.get("type")).and_then(Value::as_str) == Some("STDOUT") {
                    stdout.push_str(inner.and_then(|inner| inner.get("data")).and_then(Value::as_str).unwrap_or(""));
                }
            }
            Some("RESULT") => result = Some(event.clone()),
            _ => {}
        }
    }
    let result = result.ok_or_else(|| RkError::new("broker functional health closed without RESULT"))?;
    if result.get("exitCode").and_then(Value::as_i64) != Some(0) {
        return Err(RkError::new(format!("broker functional health failed: {}", functional_failure_detail(&result))));
    }
    let metadata: Value = serde_json::from_str(stdout.trim()).map_err(|error| RkError::new(format!("broker functional health produced no cargo metadata document: {error}")))?;
    if metadata.get("workspace_root").and_then(Value::as_str).is_none() {
        return Err(RkError::new("broker functional health: the cargo metadata document names no workspace_root"));
    }
    Ok(())
}

/// The last few hundred bytes of a log, for error messages. Empty when unreadable.
fn read_tail(path: &Path) -> String {
    let text = fs::read_to_string(path).unwrap_or_default();
    let start = text.len().saturating_sub(512);
    let mut boundary = start;
    while boundary < text.len() && !text.is_char_boundary(boundary) {
        boundary += 1;
    }
    text[boundary..].trim().to_owned()
}
