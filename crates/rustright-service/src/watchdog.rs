//! Broker heartbeat and watchdog.
//!
//! A broker is wedged when its socket (Windows: named pipe) refuses connections, it
//! stays silent past the probe deadline, it answers with garbage, or its newest
//! `HEARTBEAT` in the lifecycle log is older than the bound. A missing socket or pipe
//! is reported, never restarted: launchd `KeepAlive` (Windows: the launcher) owns starting it.
//!
//! Behaviour notes:
//! - Cooldown state (`lastRestartAt`) is persisted to a file, so it holds across
//!   watchdog invocations. If it cannot be persisted, no restart happens.
//! - Both `system/<label>` and per-user `gui/<uid>/<label>` domains are supported.
//! - Responsive-but-degraded (`STATUS` with a state other than `READY`, e.g. the
//!   data root is closed) is observed as `DEGRADED` and not restarted. Restarting a
//!   broker cannot fix an external volume.
//! - Restarts run through [`Restarter`] and [`CommandRunner`]; tests never invoke `launchctl` or `schtasks`.
//! - On Windows the probe is a named-pipe probe and the restart is the scheduled-task
//!   sequence in `crate::watchdog_pipe`.

use crate::time::{iso8601_utc_millis, parse_iso8601_utc_millis};
use crate::{io_error, EventSink};
use rustright_core::{Clock, RkError, RkResult};
use rustright_protocol::RuntimeIdentity;
use serde::Deserialize;
use serde_json::{json, Value};
use std::fs::{self, File};
use std::io::{self, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::mpsc::{self, RecvTimeoutError};
use std::sync::Arc;
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant};

pub const BUILD_CONTROL_PROTOCOL: &str = rustright_protocol::BUILD_CONTROL_PROTOCOL;
pub const DEFAULT_LABEL: &str = "dev.rustright.broker";
pub const DEFAULT_PROBE_TIMEOUT: Duration = Duration::from_secs(5);
pub const DEFAULT_HEARTBEAT_MAX_AGE: Duration = Duration::from_secs(120);
pub const DEFAULT_RESTART_COOLDOWN: Duration = Duration::from_secs(300);
pub const HEARTBEAT_INTERVAL: Duration = Duration::from_secs(30);
const TAIL_BYTES: u64 = 256 * 1024;
#[cfg(any(unix, windows))]
pub(crate) const MAX_REPLY_BYTES: usize = 64 * 1024;
/// Upper bound on one service-manager command (`launchctl`, `schtasks`, `taskkill`); a command still running then is killed.
pub const COMMAND_TIMEOUT: Duration = Duration::from_secs(60);

/// launchd service domain of the broker.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ServiceDomain {
    /// `system/<label>`: LaunchDaemon (class-1 installer).
    System,
    /// `gui/<uid>/<label>`: per-user LaunchAgent (the per-user baseline).
    Gui { uid: u32 },
}

impl ServiceDomain {
    /// The `launchctl` service target, for example `gui/501/dev.rustright.broker`.
    pub fn target(&self, label: &str) -> String {
        match self {
            Self::System => format!("system/{label}"),
            Self::Gui { uid } => format!("gui/{uid}/{label}"),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WatchdogOptions {
    pub probe_timeout: Duration,
    pub heartbeat_max_age: Duration,
    pub restart_cooldown: Duration,
}

impl Default for WatchdogOptions {
    fn default() -> Self {
        Self { probe_timeout: DEFAULT_PROBE_TIMEOUT, heartbeat_max_age: DEFAULT_HEARTBEAT_MAX_AGE, restart_cooldown: DEFAULT_RESTART_COOLDOWN }
    }
}

/// Why a probe did or did not prove the broker alive.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ProbeReason {
    Replied,
    SocketAbsent,
    ConnectFailed,
    NoReply,
    MalformedReply,
}

impl ProbeReason {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Replied => "REPLIED",
            Self::SocketAbsent => "SOCKET_ABSENT",
            Self::ConnectFailed => "CONNECT_FAILED",
            Self::NoReply => "NO_REPLY",
            Self::MalformedReply => "MALFORMED_REPLY",
        }
    }
}

/// What a live broker reported about its own readiness.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BrokerHealth {
    /// `STATUS` reported `READY`.
    Ready,
    /// `STATUS` reported something other than `READY`: responsive but degraded.
    Degraded,
    /// Alive, but no `STATUS` reply was seen (only `HANDSHAKE` or `RESULT`).
    Unknown,
}

impl BrokerHealth {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Ready => "READY",
            Self::Degraded => "DEGRADED",
            Self::Unknown => "UNKNOWN",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProbeVerdict {
    pub alive: bool,
    pub reason: ProbeReason,
    pub reply_type: Option<String>,
    pub health: BrokerHealth,
    pub detail: Option<String>,
}

impl ProbeVerdict {
    #[cfg_attr(not(any(unix, windows)), allow(dead_code))]
    pub(crate) fn down(reason: ProbeReason, detail: impl Into<String>) -> Self {
        Self { alive: false, reason, reply_type: None, health: BrokerHealth::Unknown, detail: Some(detail.into()) }
    }

    #[cfg_attr(not(any(unix, windows)), allow(dead_code))]
    pub(crate) fn alive(reply_type: &str, health: BrokerHealth) -> Self {
        Self { alive: true, reason: ProbeReason::Replied, reply_type: Some(reply_type.to_owned()), health, detail: None }
    }
}

/// Sends a `STATUS` probe and classifies the reply.
pub trait SocketProbe: Send + Sync {
    fn probe(&self, endpoint: &Path, timeout: Duration) -> ProbeVerdict;
}

/// The `STATUS` request every probe sends.
#[cfg(any(unix, windows))]
pub(crate) fn status_probe_request(runtime: &Value) -> Value {
    json!({
        "type": "STATUS",
        "id": "runtime-health-probe",
        "protocol": BUILD_CONTROL_PROTOCOL,
        "runtime": runtime,
    })
}

/// Probes a Unix socket. Replies are newline-delimited JSON.
#[cfg(unix)]
pub struct UnixSocketProbe {
    /// Runtime identity sent with the probe; `Value::Null` if unknown.
    pub runtime: Value,
}

#[cfg(unix)]
impl SocketProbe for UnixSocketProbe {
    fn probe(&self, endpoint: &Path, timeout: Duration) -> ProbeVerdict {
        use std::os::unix::net::UnixStream;

        let deadline = Instant::now() + timeout;
        let mut stream = match UnixStream::connect(endpoint) {
            Ok(stream) => stream,
            Err(error) if error.kind() == io::ErrorKind::NotFound => {
                return ProbeVerdict::down(ProbeReason::SocketAbsent, error.to_string());
            }
            Err(error) => return ProbeVerdict::down(ProbeReason::ConnectFailed, error.to_string()),
        };
        let request = status_probe_request(&self.runtime);
        if let Err(error) = stream.set_read_timeout(Some(timeout.max(Duration::from_millis(1)))) {
            return ProbeVerdict::down(ProbeReason::ConnectFailed, error.to_string());
        }
        if let Err(error) = stream.write_all(format!("{request}\n").as_bytes()) {
            return ProbeVerdict::down(ProbeReason::ConnectFailed, error.to_string());
        }

        let mut pending: Vec<u8> = Vec::new();
        let mut chunk = [0_u8; 4096];
        let mut handshake_seen = false;
        loop {
            while let Some(newline) = pending.iter().position(|byte| *byte == b'\n') {
                let line: Vec<u8> = pending.drain(..=newline).collect();
                match classify_reply_line(&line[..line.len() - 1], &self.runtime) {
                    ReplyLine::Handshake => handshake_seen = true,
                    ReplyLine::Final(verdict) => return verdict,
                }
            }
            if pending.len() > MAX_REPLY_BYTES {
                return ProbeVerdict::down(ProbeReason::MalformedReply, "reply line exceeds bound");
            }
            let now = Instant::now();
            if now >= deadline {
                return silent_verdict(handshake_seen, timeout);
            }
            // macOS rejects SO_RCVTIMEO with EINVAL once the peer has closed,
            // even with a reply still buffered; keep the earlier timeout and read.
            let _ = stream.set_read_timeout(Some(deadline - now));
            match stream.read(&mut chunk) {
                Ok(0) => {
                    return if handshake_seen { ProbeVerdict::alive("HANDSHAKE", BrokerHealth::Unknown) } else { ProbeVerdict::down(ProbeReason::NoReply, "connection closed before any reply") };
                }
                Ok(read) => pending.extend_from_slice(&chunk[..read]),
                Err(error) if matches!(error.kind(), io::ErrorKind::WouldBlock | io::ErrorKind::TimedOut | io::ErrorKind::Interrupted) => {}
                Err(error) => return ProbeVerdict::down(ProbeReason::NoReply, error.to_string()),
            }
        }
    }
}

/// One reply line of a `STATUS` probe: a `HANDSHAKE` to read past, or the line that settles the verdict.
#[cfg_attr(not(any(unix, windows)), allow(dead_code))]
#[derive(Debug, PartialEq)]
pub(crate) enum ReplyLine {
    Handshake,
    Final(ProbeVerdict),
}

/// Classifies one reply line (without its newline). A `STATUS` is the broker's own health, provided the answering runtime matches.
/// A `RESULT` means the broker answered but refused
/// the probe (a runtime the broker does not accept, admission refused): it is alive, never healthy, so it is `Degraded` with the refusal as
/// the detail. Anything else is a malformed reply.
#[cfg_attr(not(any(unix, windows)), allow(dead_code))]
pub(crate) fn classify_reply_line(line: &[u8], expected_runtime: &Value) -> ReplyLine {
    let message: Value = match serde_json::from_slice(line) {
        Ok(message) => message,
        Err(_) => return ReplyLine::Final(ProbeVerdict::down(ProbeReason::MalformedReply, "reply line was not JSON")),
    };
    match message["type"].as_str() {
        Some(kind @ ("HANDSHAKE" | "STATUS")) => {
            // By-ID STATUS requests survive cutover. The broker can answer even when it differs from the watchdog's pin.
            if !expected_runtime.is_null() {
                let expected = RuntimeIdentity::deserialize(expected_runtime).ok();
                let actual = RuntimeIdentity::deserialize(&message["runtime"]).ok();
                if expected.is_none() || expected != actual {
                    let mut verdict = ProbeVerdict::alive(kind, BrokerHealth::Degraded);
                    verdict.detail = Some("the health probe reached a different runtime identity".to_owned());
                    return ReplyLine::Final(verdict);
                }
            }
            if kind == "HANDSHAKE" {
                return ReplyLine::Handshake;
            }
            // A broker that answers READY and refuses every job is degraded, and the observation says why (`admission`, rustright#241).
            let closed = message.pointer("/admission/open") == Some(&Value::Bool(false));
            let health = if message["state"] == "READY" && !closed { BrokerHealth::Ready } else { BrokerHealth::Degraded };
            let mut verdict = ProbeVerdict::alive("STATUS", health);
            if closed {
                verdict.detail = Some(format!("admission is closed: {}", message.pointer("/admission/reason").and_then(Value::as_str).unwrap_or("no reason given")));
            }
            ReplyLine::Final(verdict)
        }
        Some("RESULT") => {
            let code = message["code"].as_str().unwrap_or("no code");
            let status = message["status"].as_str().unwrap_or("no status");
            let error = message["error"].as_str().unwrap_or("");
            let mut verdict = ProbeVerdict::alive("RESULT", BrokerHealth::Degraded);
            verdict.detail = Some(format!("the broker refused the health probe ({status} {code}): {error}"));
            ReplyLine::Final(verdict)
        }
        other => ReplyLine::Final(ProbeVerdict::down(ProbeReason::MalformedReply, format!("unexpected reply type {other:?}"))),
    }
}

#[cfg(any(unix, windows))]
pub(crate) fn silent_verdict(handshake_seen: bool, timeout: Duration) -> ProbeVerdict {
    if handshake_seen {
        ProbeVerdict::alive("HANDSHAKE", BrokerHealth::Unknown)
    } else {
        ProbeVerdict::down(ProbeReason::NoReply, format!("no HANDSHAKE/STATUS reply within {} ms", timeout.as_millis()))
    }
}

/// Newest `HEARTBEAT` timestamp in the lifecycle log, read from a bounded tail.
/// Torn or unparseable lines are skipped. A missing file yields `None`.
pub fn last_heartbeat(lifecycle: &Path) -> RkResult<Option<u64>> {
    let mut file = match File::open(lifecycle) {
        Ok(file) => file,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(io_error(error)),
    };
    let size = file.metadata().map_err(io_error)?.len();
    file.seek(SeekFrom::Start(size.saturating_sub(TAIL_BYTES))).map_err(io_error)?;
    let mut buffer = Vec::new();
    file.read_to_end(&mut buffer).map_err(io_error)?;
    let text = String::from_utf8_lossy(&buffer);
    for line in text.split('\n').rev() {
        if !line.contains("\"HEARTBEAT\"") {
            continue;
        }
        if let Ok(event) = serde_json::from_str::<Value>(line) {
            if event["type"] == "HEARTBEAT" {
                if let Some(at) = event["at"].as_str().and_then(parse_iso8601_utc_millis) {
                    return Ok(Some(at));
                }
            }
        }
    }
    Ok(None)
}

/// Runs a service-manager command. Injected so tests never call `launchctl`.
pub trait CommandRunner: Send + Sync {
    fn run(&self, program: &str, args: &[&str]) -> Result<(), CommandFailure>;
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CommandFailure {
    pub exit_code: i32,
    pub stderr: String,
}

/// Runs the real command with `std::process::Command`: windowless on Windows, killed after [`COMMAND_TIMEOUT`].
#[derive(Debug, Default, Clone, Copy)]
pub struct SystemCommandRunner;

impl CommandRunner for SystemCommandRunner {
    fn run(&self, program: &str, args: &[&str]) -> Result<(), CommandFailure> {
        let failure = |exit_code: i32, stderr: String| CommandFailure { exit_code, stderr };
        let mut command = std::process::Command::new(program);
        command.args(args).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::piped());
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            command.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
        }
        let mut child = command.spawn().map_err(|error| failure(1, error.to_string()))?;
        let stderr = child.stderr.take();
        let reader = thread::spawn(move || {
            let mut bytes = Vec::new();
            if let Some(mut stderr) = stderr {
                let _ = stderr.read_to_end(&mut bytes);
            }
            String::from_utf8_lossy(&bytes).chars().take(500).collect::<String>()
        });
        let deadline = Instant::now() + COMMAND_TIMEOUT;
        loop {
            match child.try_wait() {
                Ok(Some(status)) => {
                    let stderr = reader.join().unwrap_or_default();
                    return if status.success() { Ok(()) } else { Err(failure(status.code().unwrap_or(1), stderr)) };
                }
                Ok(None) if Instant::now() >= deadline => {
                    // The reader ends on its own when the killed process closes its stderr; it is not waited for.
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err(failure(1, format!("{program} did not finish within {} s and was killed", COMMAND_TIMEOUT.as_secs())));
                }
                Ok(None) => thread::sleep(Duration::from_millis(20)),
                Err(error) => {
                    let _ = child.kill();
                    return Err(failure(1, error.to_string()));
                }
            }
        }
    }
}

/// Restarts the supervised broker. Injected so tests never touch a service manager.
pub trait Restarter: Send + Sync {
    /// What is restarted, for the event (`gui/501/dev.rustright.broker`, a task name).
    fn target(&self) -> String;
    /// Restarts it; `Err` carries the failing command's exit code and stderr.
    fn restart(&self, endpoint: &Path) -> Result<(), CommandFailure>;
}

/// macOS: `launchctl kickstart -k <domain target>`.
pub struct LaunchctlRestarter {
    pub runner: Arc<dyn CommandRunner>,
    pub label: String,
    pub domain: ServiceDomain,
}

impl Restarter for LaunchctlRestarter {
    fn target(&self) -> String {
        self.domain.target(&self.label)
    }

    fn restart(&self, _endpoint: &Path) -> Result<(), CommandFailure> {
        let target = self.target();
        self.runner.run("launchctl", &["kickstart", "-k", target.as_str()])
    }
}

/// Persistent record of the last restart attempt.
pub trait CooldownStore: Send + Sync {
    /// `Ok(None)` when no restart was ever recorded.
    fn last_restart_at(&self) -> RkResult<Option<u64>>;
    fn save(&self, restarted_at_ms: u64) -> RkResult<()>;
}

/// JSON file `{"schemaVersion":1,"lastRestartAt":<ms>}`, written temp-then-rename.
#[derive(Debug, Clone)]
pub struct FileCooldownStore {
    path: PathBuf,
}

impl FileCooldownStore {
    pub fn new(path: impl Into<PathBuf>) -> Self {
        Self { path: path.into() }
    }
}

impl CooldownStore for FileCooldownStore {
    fn last_restart_at(&self) -> RkResult<Option<u64>> {
        let text = match fs::read_to_string(&self.path) {
            Ok(text) => text,
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
            Err(error) => return Err(io_error(error)),
        };
        let value: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("cooldown state is not valid JSON: {error}")))?;
        value["lastRestartAt"].as_u64().map(Some).ok_or_else(|| RkError::new("cooldown state has no numeric lastRestartAt"))
    }

    fn save(&self, restarted_at_ms: u64) -> RkResult<()> {
        if let Some(parent) = self.path.parent().filter(|parent| !parent.as_os_str().is_empty()) {
            fs::create_dir_all(parent).map_err(io_error)?;
        }
        let temporary = self.path.with_extension(format!("tmp-{}", std::process::id()));
        let body = json!({"schemaVersion": 1, "lastRestartAt": restarted_at_ms}).to_string();
        let mut file = File::create(&temporary).map_err(io_error)?;
        file.write_all(body.as_bytes()).map_err(io_error)?;
        rustright_core::fs::durable_sync(&file).map_err(io_error)?;
        drop(file);
        fs::rename(&temporary, &self.path).map_err(io_error)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum WatchdogAction {
    Observed,
    Restarted,
}

#[derive(Debug, Clone, PartialEq)]
pub struct WatchdogOutcome {
    pub action: WatchdogAction,
    /// The event emitted for this pass.
    pub event: Value,
}

/// One watchdog pass per [`Watchdog::run_once`] call.
pub struct Watchdog {
    pub options: WatchdogOptions,
    pub probe: Arc<dyn SocketProbe>,
    pub restarter: Arc<dyn Restarter>,
    pub cooldown: Arc<dyn CooldownStore>,
    pub sink: Arc<dyn EventSink>,
    pub clock: Arc<dyn Clock>,
}

impl Watchdog {
    pub fn run_once(&self, endpoint: &Path, lifecycle: &Path) -> RkResult<WatchdogOutcome> {
        let at = self.clock.now_ms();
        let at_text = iso8601_utc_millis(at);
        let endpoint_text = endpoint.display().to_string();

        // A named pipe is not a path to stat: opening it to ask can miss a busy instance, so on Windows only the probe's own connect says whether it exists.
        if cfg!(unix) && !endpoint.exists() {
            return self.observed(json!({
                "type": "WATCHDOG_OBSERVED", "at": at_text, "state": "SOCKET_ABSENT", "endpoint": endpoint_text,
            }));
        }
        let verdict = self.probe.probe(endpoint, self.options.probe_timeout);
        if verdict.reason == ProbeReason::SocketAbsent {
            return self.observed(json!({
                "type": "WATCHDOG_OBSERVED", "at": at_text, "state": "SOCKET_ABSENT", "endpoint": endpoint_text,
            }));
        }

        let beat = if verdict.alive { last_heartbeat(lifecycle)? } else { None };
        let max_age = i64::try_from(self.options.heartbeat_max_age.as_millis()).unwrap_or(i64::MAX);
        let stale = verdict.alive
            && match beat {
                None => true,
                Some(beat) => i64::try_from(at).unwrap_or(i64::MAX).saturating_sub(i64::try_from(beat).unwrap_or(0)) > max_age,
            };
        let wedged = if !verdict.alive {
            Some(verdict.reason.as_str())
        } else if stale {
            Some("HEARTBEAT_STALE")
        } else {
            None
        };
        let Some(reason) = wedged else {
            let state = if verdict.health == BrokerHealth::Degraded { "DEGRADED" } else { "HEALTHY" };
            let mut event = json!({
                "type": "WATCHDOG_OBSERVED",
                "at": at_text,
                "state": state,
                "health": verdict.health.as_str(),
                "endpoint": endpoint_text,
                "heartbeatAt": beat.map(iso8601_utc_millis),
            });
            if let Some(detail) = verdict.detail {
                event["detail"] = json!(detail);
            }
            return self.observed(event);
        };

        let (last, state_error) = match self.cooldown.last_restart_at() {
            Ok(last) => (last, None),
            Err(error) => (None, Some(error.message)),
        };
        let cooldown_ms = i64::try_from(self.options.restart_cooldown.as_millis()).unwrap_or(i64::MAX);
        if let Some(last) = last {
            let elapsed = i64::try_from(at).unwrap_or(i64::MAX).saturating_sub(i64::try_from(last).unwrap_or(0));
            if elapsed < cooldown_ms {
                return self.observed(json!({
                    "type": "WATCHDOG_SUPPRESSED", "at": at_text, "reason": reason,
                    "cooldownMs": cooldown_ms, "endpoint": endpoint_text,
                }));
            }
        }

        // Persist the attempt before running it, so a crash mid-restart still
        // enforces the cooldown. If the attempt cannot be recorded, do not restart:
        // an unenforceable cooldown is how restart storms happen.
        if let Err(error) = self.cooldown.save(at) {
            return self.observed(json!({
                "type": "WATCHDOG_SUPPRESSED", "at": at_text, "reason": reason,
                "cooldownMs": cooldown_ms, "endpoint": endpoint_text,
                "detail": format!("cooldown state could not be persisted: {}", error.message),
            }));
        }

        let target = self.restarter.target();
        let (exit_code, stderr) = match self.restarter.restart(endpoint) {
            Ok(()) => (0, None),
            Err(failure) => (failure.exit_code, Some(failure.stderr)),
        };
        let event = json!({
            "type": "WATCHDOG_RESTART",
            "at": at_text,
            "reason": reason,
            "probe": verdict.reason.as_str(),
            "detail": verdict.detail,
            "target": target,
            "exitCode": exit_code,
            "stderr": stderr,
            "endpoint": endpoint_text,
            "restartedAt": at,
            "cooldownStateError": state_error,
        });
        let _ = self.sink.emit(event.clone());
        Ok(WatchdogOutcome { action: WatchdogAction::Restarted, event })
    }

    /// Emits a non-restart event (observation or suppression) and returns it.
    fn observed(&self, event: Value) -> RkResult<WatchdogOutcome> {
        let _ = self.sink.emit(event.clone());
        Ok(WatchdogOutcome { action: WatchdogAction::Observed, event })
    }
}

/// Stops the heartbeat thread when dropped or stopped.
pub struct Heartbeat {
    stop: Option<mpsc::Sender<()>>,
    handle: Option<JoinHandle<()>>,
}

impl Heartbeat {
    pub fn stop(mut self) {
        self.shutdown();
    }

    fn shutdown(&mut self) {
        drop(self.stop.take());
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}

impl Drop for Heartbeat {
    fn drop(&mut self) {
        self.shutdown();
    }
}

/// Emits `{"type":"HEARTBEAT","at":...,"pid":...}` every `interval` until stopped.
pub fn start_heartbeat(sink: Arc<dyn EventSink>, interval: Duration, clock: Arc<dyn Clock>, pid: u32) -> Heartbeat {
    let (stop, stop_signal) = mpsc::channel::<()>();
    let handle = thread::Builder::new().name("rk-heartbeat".to_owned()).spawn(move || {
        while let Err(RecvTimeoutError::Timeout) = stop_signal.recv_timeout(interval) {
            let at = iso8601_utc_millis(clock.now_ms());
            let _ = sink.emit(json!({"type": "HEARTBEAT", "at": at, "pid": pid}));
        }
    });
    Heartbeat { stop: Some(stop), handle: handle.ok() }
}

#[cfg(test)]
mod admission_probe_tests {
    use super::*;

    fn settle(line: Value) -> ProbeVerdict {
        match classify_reply_line(line.to_string().as_bytes(), &Value::Null) {
            ReplyLine::Final(verdict) => verdict,
            ReplyLine::Handshake => panic!("a STATUS line settles the probe"),
        }
    }

    #[test]
    fn a_broker_that_answers_ready_and_refuses_work_is_observed_degraded_with_the_reason() {
        let closed = settle(json!({ "type": "STATUS", "state": "READY", "admission": { "open": false, "reason": "job 3b1f1364: reap pending: process-session-enumeration-unavailable" } }));
        assert_eq!(closed.health, BrokerHealth::Degraded);
        assert_eq!(closed.detail.as_deref(), Some("admission is closed: job 3b1f1364: reap pending: process-session-enumeration-unavailable"));
        // Open admission, and an older broker that says nothing about admission, are healthy as before.
        assert_eq!(settle(json!({ "type": "STATUS", "state": "READY", "admission": { "open": true } })).health, BrokerHealth::Ready);
        let old = settle(json!({ "type": "STATUS", "state": "READY" }));
        assert_eq!((old.health, old.detail), (BrokerHealth::Ready, None));
    }
}
