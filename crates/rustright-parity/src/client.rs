//! Synchronous client for the broker's NDJSON protocol.
//!
//! A reduced client: only what the parity suite needs. The request shapes and the handshake
//! checks are the same as the CLI's (`client.rs` and `shims.rs` in `rustright-cli`). The CLI's crate is not a dependency, so the exchange is
//! copied here.
//!
//! Every connection has a deadline. On Unix a blocked read wakes every 500 ms to
//! check it. On Windows the named pipe is blocking, so the deadline is checked
//! between reads only. Cancel a job from a second thread instead of relying on a
//! timeout there.

use rustright_core::{ErrorCode, RkError, RkResult};
use rustright_protocol::{
    BrokerRequest, BuildRequest, CancelRequest, EnvelopeRequest, Frontend, JobIdRequest, ManagedAgentJob, ManagedAgentRequest, Profile, RuntimeIdentity, SubmitRequest, BUILD_CONTROL_PROTOCOL,
    MAX_BROKER_LINE_BYTES,
};
use serde_json::{Map, Value};
use std::collections::BTreeMap;
use std::io::{self, Read, Write};
use std::path::Path;
use std::thread;
use std::time::{Duration, Instant};

/// Largest build a single `submit_managed` call waits for by default (2 hours).
pub const DEFAULT_DEADLINE: Duration = Duration::from_secs(2 * 60 * 60);
/// How often blocked reads wake to check the deadline.
const POLL_INTERVAL: Duration = Duration::from_millis(500);
/// Largest request id, in UTF-16 code units (`jobId`).
const MAX_JOB_ID_UTF16: usize = 200;
/// `RK_BROKER_UNAVAILABLE`: the code the broker's clients get on connection failures.
const BROKER_UNAVAILABLE: ErrorCode = ErrorCode::new("RK_BROKER_UNAVAILABLE");
const IDENTITY_REQUIRED: &str = "immutable RustRight runtime v2 identity is required";

/// Environment keys captured into `observedEnvironment` (`MANAGED_RUST_ENVIRONMENT_KEYS`).
const MANAGED_RUST_ENVIRONMENT_KEYS: [&str; 19] = [
    "CARGO_HOME",
    "CARGO_TARGET_DIR",
    "CARGO_BUILD_TARGET",
    "CARGO_BUILD_TARGET_DIR",
    "CARGO_BUILD_BUILD_DIR",
    "CARGO_BUILD_RUSTC",
    "CARGO_BUILD_RUSTDOC",
    "CARGO_BUILD_RUSTC_WRAPPER",
    "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER",
    "CARGO_BUILD_RUSTFLAGS",
    "CARGO_ENCODED_RUSTFLAGS",
    "CARGO_INSTALL_ROOT",
    "RUSTUP_HOME",
    "RUSTC",
    "RUSTDOC",
    "RUSTFLAGS",
    "RUSTDOCFLAGS",
    "RUSTC_WRAPPER",
    "RUSTC_WORKSPACE_WRAPPER",
];

/// The connection type: a Unix socket, or a named pipe opened as a file.
#[cfg(unix)]
pub(crate) type Conn = std::os::unix::net::UnixStream;
/// The connection type: a Unix socket, or a named pipe opened as a file.
#[cfg(windows)]
pub(crate) type Conn = std::fs::File;

/// Opens one connection to the broker endpoint.
#[cfg(unix)]
pub(crate) fn connect(endpoint: &str) -> RkResult<Conn> {
    let stream = std::os::unix::net::UnixStream::connect(endpoint).map_err(unavailable)?;
    stream.set_read_timeout(Some(POLL_INTERVAL)).map_err(unavailable)?;
    Ok(stream)
}

/// Opens one connection to the broker endpoint.
#[cfg(windows)]
pub(crate) fn connect(endpoint: &str) -> RkResult<Conn> {
    std::fs::OpenOptions::new().read(true).write(true).open(endpoint).map_err(unavailable)
}

/// How often a Windows read polls the pipe for bytes before the deadline.
#[cfg(windows)]
const PEEK_INTERVAL: Duration = Duration::from_millis(20);
#[cfg(unix)]
const PEEK_INTERVAL: Duration = Duration::ZERO;

/// Unix reads already time out (`set_read_timeout`), so a read never outlives the deadline.
#[cfg(unix)]
fn readable(_conn: &Conn) -> RkResult<bool> {
    Ok(true)
}

/// Whether the pipe has bytes (or has closed). A synchronous pipe `read` blocks with
/// no timeout, so reading only when `PeekNamedPipe` reports data keeps the deadline
/// enforceable when a broker accepts a connection but never answers.
#[cfg(windows)]
fn readable(conn: &Conn) -> RkResult<bool> {
    use std::os::windows::io::AsRawHandle;
    use windows_sys::Win32::System::Pipes::PeekNamedPipe;
    let mut available = 0u32;
    // SAFETY: the handle is a live pipe owned by `conn`; only the byte count is requested.
    let ok = unsafe { PeekNamedPipe(conn.as_raw_handle(), std::ptr::null_mut(), 0, std::ptr::null_mut(), &mut available, std::ptr::null_mut()) };
    // A failed peek means the pipe broke; let `read` report it.
    Ok(ok == 0 || available > 0)
}

fn unavailable(error: io::Error) -> RkError {
    RkError::coded(BROKER_UNAVAILABLE, format!("RustRight broker unavailable: {error}"))
}

/// Writes one request line.
pub(crate) fn send_line(conn: &mut Conn, request: &BrokerRequest) -> RkResult<()> {
    let mut line = serde_json::to_vec(request).map_err(|error| RkError::new(error.to_string()))?;
    line.push(b'\n');
    conn.write_all(&line).and_then(|()| conn.flush()).map_err(unavailable)
}

/// Reads NDJSON events from one connection, bounded by a deadline.
pub(crate) struct Lines {
    conn: Conn,
    pending: Vec<u8>,
    deadline: Instant,
}

impl Lines {
    pub(crate) fn new(conn: Conn, deadline: Instant) -> Self {
        Self { conn, pending: Vec::new(), deadline }
    }

    /// The next complete, non-empty line as JSON.
    pub(crate) fn next_event(&mut self) -> RkResult<Value> {
        let mut chunk = [0u8; 8 * 1024];
        loop {
            if let Some(newline) = self.pending.iter().position(|&byte| byte == b'\n') {
                let line: Vec<u8> = self.pending.drain(..=newline).collect();
                // The limit counts the newline, as the broker's and the CLI client's do (GB-53).
                if line.len() > MAX_BROKER_LINE_BYTES {
                    return Err(RkError::new("RustRight broker response exceeds line limit"));
                }
                let body = &line[..line.len() - 1];
                if body.is_empty() {
                    continue;
                }
                return serde_json::from_slice(body).map_err(|_| RkError::new("RustRight broker returned invalid JSON"));
            }
            if self.pending.len() >= MAX_BROKER_LINE_BYTES {
                return Err(RkError::new("RustRight broker response exceeds line limit"));
            }
            if Instant::now() >= self.deadline {
                return Err(RkError::new("deadline exceeded waiting for the RustRight broker"));
            }
            if !readable(&self.conn)? {
                thread::sleep(PEEK_INTERVAL);
                continue;
            }
            match self.conn.read(&mut chunk) {
                Ok(0) => return Err(RkError::new("RustRight broker closed before typed response")),
                Ok(count) => self.pending.extend_from_slice(&chunk[..count]),
                Err(error) if matches!(error.kind(), io::ErrorKind::WouldBlock | io::ErrorKind::TimedOut | io::ErrorKind::Interrupted) => {}
                Err(error) => return Err(unavailable(error)),
            }
        }
    }
}

/// Sends one request and reads events until one whose `type` is in `complete_on`.
///
/// Checks the HANDSHAKE identity against `runtime` first, as the CLI does. A
/// `REJECTED` RESULT before any handshake is accepted. Every event goes to
/// `on_event`, and the terminal event is returned as data. A `REJECTED` RESULT
/// is returned, not turned into an error, so the caller can read its code.
pub(crate) fn exchange(endpoint: &str, runtime: &RuntimeIdentity, request: &BrokerRequest, complete_on: &[&str], deadline: Instant, on_event: &mut dyn FnMut(&Value)) -> RkResult<Value> {
    let mut conn = connect(endpoint)?;
    send_line(&mut conn, request)?;
    let mut lines = Lines::new(conn, deadline);
    let mut handshake = false;
    loop {
        let event = lines.next_event()?;
        let kind = judge_event(&event, runtime, &mut handshake)?;
        if kind == "TOOL_CHANGED" {
            on_event(&event);
            let tool = event.get("toolId").and_then(Value::as_str).unwrap_or("<unknown>");
            return Err(RkError::coded(ErrorCode::ToolChanged, format!("RustRight tool changed: {tool}")));
        }
        on_event(&event);
        if complete_on.contains(&kind.as_str()) {
            return Ok(event);
        }
    }
}

/// Judges one received `event` against what the exchange has seen so far and returns its `type`.
///
/// `handshake` is whether a HANDSHAKE was accepted already; this sets it when `event` is the HANDSHAKE
/// and its identity matches `runtime`. Refused: an event that is not a typed object, any event before
/// the HANDSHAKE (a `REJECTED` RESULT excepted), a HANDSHAKE of another runtime, and a RESULT whose
/// exit status is not `0..=255`.
fn judge_event(event: &Value, runtime: &RuntimeIdentity, handshake: &mut bool) -> RkResult<String> {
    let kind = match (event.as_object(), event.get("type").and_then(Value::as_str)) {
        (Some(_), Some(kind)) => kind.to_string(),
        _ => return Err(RkError::new("RustRight broker returned untyped response")),
    };
    if !*handshake {
        if kind == "HANDSHAKE" {
            let identity: RuntimeIdentity = serde_json::from_value(event.get("runtime").cloned().unwrap_or(Value::Null)).map_err(|_| RkError::new(IDENTITY_REQUIRED))?;
            identity.ensure_matches(runtime)?;
            *handshake = true;
        } else if !(kind == "RESULT" && event.get("status").and_then(Value::as_str) == Some("REJECTED")) {
            return Err(RkError::new("RustRight broker omitted v2 runtime handshake"));
        }
    }
    // A job a broker restart ended while it ran (`ABANDONED`, `INTERRUPTED`) has no exit status by design: say what happened to it instead of
    // calling the reply invalid, as the CLI client does (crates/rustright-cli/src/client.rs, E2E L1-05).
    if kind == "RESULT" && event.get("exitCode").is_none_or(Value::is_null) {
        if let Some(status) = event.get("status").and_then(Value::as_str).filter(|status| matches!(*status, "ABANDONED" | "INTERRUPTED")) {
            let id = event.get("id").and_then(Value::as_str).unwrap_or("<unknown>");
            return Err(RkError::new(format!("job {id} ended {status} with no exit status: the broker stopped while it ran, and a job that had started is not run again; resubmit it")));
        }
    }
    if kind == "RESULT" && !event.get("exitCode").and_then(Value::as_i64).is_some_and(|code| (0..=255).contains(&code)) {
        return Err(RkError::new("RustRight broker returned invalid exit status"));
    }
    Ok(kind)
}

/// Polls `STATUS runtime-health-probe` until the broker reports `READY`.
pub(crate) fn await_ready(endpoint: &str, runtime: &RuntimeIdentity, deadline: Instant) -> RkResult<()> {
    let probe = BrokerRequest::Status(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone(), id: "runtime-health-probe".to_string() });
    // Keep the broker's own last answer (state + diagnostic): the final attempt
    // often only times out, which says nothing about why startup stalled.
    let mut last = String::from("no STATUS answer");
    loop {
        match exchange(endpoint, runtime, &probe, &["STATUS", "RESULT"], deadline, &mut |_: &Value| {}) {
            Ok(event) if event.get("state").and_then(Value::as_str) == Some("READY") => return Ok(()),
            Ok(event) => last = format!("state {} diagnostic {}", event.get("state").unwrap_or(&Value::Null), event.get("diagnostic").unwrap_or(&Value::Null)),
            Err(error) if Instant::now() < deadline => last = error.message,
            Err(_) => {}
        }
        if Instant::now() >= deadline {
            return Err(RkError::new(format!("broker not READY before the deadline; last answer: {last}")));
        }
        thread::sleep(POLL_INTERVAL);
    }
}

/// The outcome of one managed job.
#[derive(Debug, Clone, PartialEq)]
pub struct JobRun {
    /// The request id the broker assigned. Empty if the broker refused the submit.
    pub id: String,
    /// Every event, in arrival order, including HANDSHAKE, SUBMITTED and the terminal RESULT.
    pub events: Vec<Value>,
    /// Concatenated `STDOUT` data from `JOB_EVENT` envelopes.
    pub stdout: String,
    /// Concatenated `STDERR` data from `JOB_EVENT` envelopes.
    pub stderr: String,
    /// The terminal RESULT event as sent.
    pub result: Value,
    /// `result.exitCode`. A broker refusal is a RESULT too, so it has an exit code.
    pub exit_code: i64,
}

#[derive(Default)]
struct Collector {
    events: Vec<Value>,
    stdout: String,
    stderr: String,
}

impl Collector {
    fn push(&mut self, event: &Value) {
        self.events.push(event.clone());
        if event.get("type").and_then(Value::as_str) != Some("JOB_EVENT") {
            return;
        }
        let Some(inner) = event.get("event") else {
            return;
        };
        let data = inner.get("data").and_then(Value::as_str).unwrap_or("");
        match inner.get("type").and_then(Value::as_str) {
            Some("STDOUT") => self.stdout.push_str(data),
            Some("STDERR") => self.stderr.push_str(data),
            _ => {}
        }
    }
}

/// A client for one broker endpoint. Cheap to clone. Clone it into a second thread to cancel a running job.
#[derive(Debug, Clone)]
pub struct Client {
    endpoint: String,
    runtime: RuntimeIdentity,
    deadline: Duration,
    gate_root: Option<std::path::PathBuf>,
}

impl Client {
    /// A client for `endpoint` that speaks as `runtime`. The deadline is [`DEFAULT_DEADLINE`].
    pub fn new(endpoint: impl Into<String>, runtime: RuntimeIdentity) -> Self {
        Self { endpoint: endpoint.into(), runtime, deadline: DEFAULT_DEADLINE, gate_root: None }
    }

    pub(crate) fn with_gate_fixture(mut self, root: std::path::PathBuf) -> Self {
        self.gate_root = Some(root);
        self
    }

    /// Sets the per-build deadline used by `submit_managed`.
    pub fn with_deadline(mut self, deadline: Duration) -> Self {
        self.deadline = deadline;
        self
    }

    pub fn endpoint(&self) -> &str {
        &self.endpoint
    }

    pub fn runtime(&self) -> &RuntimeIdentity {
        &self.runtime
    }

    /// The `MANAGED_AGENT` message a `cargo` shim sends for `argv` in `workspace`.
    ///
    /// Mirrors `createManagedAgentRequest`: the shim is `cargo`, the frontend is
    /// Cargo, the profile is `MANAGED_AGENT`, and `observedEnvironment` holds the
    /// registered Rust keys from `env`. `workspace` must be absolute.
    pub fn managed_request(&self, argv: &[&str], workspace: &Path, env: &BTreeMap<String, String>) -> RkResult<ManagedAgentRequest> {
        let workspace = workspace.to_str().ok_or_else(|| RkError::new("workspace path is not valid UTF-8"))?;
        if !Path::new(workspace).is_absolute() {
            return Err(RkError::new("workspace must be an absolute path"));
        }
        let observed_environment = env
            .iter()
            .filter(|(key, _)| {
                let upper = key.to_uppercase();
                MANAGED_RUST_ENVIRONMENT_KEYS.contains(&upper.as_str())
            })
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect();
        let mut request = ManagedAgentRequest {
            protocol: BUILD_CONTROL_PROTOCOL.to_string(),
            runtime: self.runtime.clone(),
            shim: "cargo".to_string(),
            observed_environment,
            request: BuildRequest {
                frontend: Frontend::Cargo,
                argv: argv.iter().map(|value| value.to_string()).collect(),
                workspace: workspace.to_string(),
                environment: BTreeMap::new(),
                profile: Some(Profile::ManagedAgent),
                configuration: Some(Map::new()),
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
        if let Some(root) = &self.gate_root {
            crate::gate_fixture::bind(root, &mut request)?;
        }
        Ok(request)
    }

    /// Runs `cargo <argv>` in `workspace` through the broker and waits for the result.
    pub fn submit_managed(&self, argv: &[&str], workspace: &Path, env: &BTreeMap<String, String>) -> RkResult<JobRun> {
        self.submit_managed_with(argv, workspace, env, &mut |_: &Value| {})
    }

    /// As [`Client::submit_managed`], but `on_event` sees every event as it arrives.
    ///
    /// The `SUBMITTED` event carries the request id, so a scenario can start a
    /// cancel from `on_event` on another thread. The whole call (submit plus
    /// watch) shares one deadline.
    ///
    /// The job is submitted with `SUBMIT` and then watched with `WATCH`, as the
    /// CLI does. A broker refusal at submit returns a `JobRun` with an empty id.
    pub fn submit_managed_with(&self, argv: &[&str], workspace: &Path, env: &BTreeMap<String, String>, on_event: &mut dyn FnMut(&Value)) -> RkResult<JobRun> {
        let message = self.managed_request(argv, workspace, env)?;
        let deadline = Instant::now() + self.deadline;
        let mut collector = Collector::default();
        let mut sink = |event: &Value| {
            collector.push(event);
            on_event(event);
        };
        let submit = BrokerRequest::Submit(SubmitRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: self.runtime.clone(), id: None, job: ManagedAgentJob::ManagedAgent(message) });
        let first = exchange(&self.endpoint, &self.runtime, &submit, &["SUBMITTED", "RESULT"], deadline, &mut sink)?;
        let (id, result) = if first.get("type").and_then(Value::as_str) == Some("RESULT") {
            (String::new(), first)
        } else {
            let id = first.get("id").and_then(Value::as_str).filter(|id| !id.trim().is_empty()).ok_or_else(|| RkError::new("RustRight broker returned SUBMITTED without a request id"))?.to_string();
            let watch = BrokerRequest::Watch(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: self.runtime.clone(), id: id.clone() });
            let result = exchange(&self.endpoint, &self.runtime, &watch, &["RESULT"], deadline, &mut sink)?;
            (id, result)
        };
        let exit_code = result.get("exitCode").and_then(Value::as_i64).ok_or_else(|| RkError::new("RustRight broker returned RESULT without an exit code"))?;
        Ok(JobRun { id, events: collector.events, stdout: collector.stdout, stderr: collector.stderr, result, exit_code })
    }

    /// Requests cancellation of job `id` with the default source (`USER_CANCEL`).
    /// Returns the terminal event (`CANCEL_REQUESTED`, or a `RESULT` refusal).
    pub fn cancel(&self, id: &str) -> RkResult<Value> {
        check_job_id(id)?;
        let request = BrokerRequest::Cancel(CancelRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: self.runtime.clone(), id: id.to_string(), source: None });
        self.one_shot(&request, &["CANCEL_REQUESTED", "RESULT"])
    }

    /// `STATUS` for job `id`. Returns the terminal event (`STATUS`, or a `RESULT` refusal).
    pub fn status(&self, id: &str) -> RkResult<Value> {
        check_job_id(id)?;
        let request = BrokerRequest::Status(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: self.runtime.clone(), id: id.to_string() });
        self.one_shot(&request, &["STATUS", "RESULT"])
    }

    /// `LIST` of the broker's active jobs. Returns the `LIST` event.
    pub fn list(&self) -> RkResult<Value> {
        let request = BrokerRequest::List(EnvelopeRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: self.runtime.clone() });
        self.one_shot(&request, &["LIST", "RESULT"])
    }

    fn one_shot(&self, request: &BrokerRequest, complete_on: &[&str]) -> RkResult<Value> {
        let deadline = Instant::now() + self.deadline;
        exchange(&self.endpoint, &self.runtime, request, complete_on, deadline, &mut |_: &Value| {})
    }
}

/// `jobId`: non-empty and at most 200 UTF-16 code units.
fn check_job_id(id: &str) -> RkResult<()> {
    if id.trim().is_empty() || id.encode_utf16().count() > MAX_JOB_ID_UTF16 {
        return Err(RkError::new("non-empty request id is required"));
    }
    Ok(())
}
