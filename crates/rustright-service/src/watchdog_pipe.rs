//! Windows side of the watchdog: the named-pipe probe and the scheduled-task restart.
//!
//! The outcome mapping and the restart sequence are platform-neutral, so they are tested everywhere; only
//! the pipe I/O is `cfg(windows)`. The restart is the installer's stop and start (`TaskService::stop` and
//! `start`): a graceful `SHUTDOWN` over the pipe, then `schtasks /End`, a bounded wait for the pipe to
//! release (reaping the broker that still holds it), and `schtasks /Run`.

#[cfg(windows)]
use crate::watchdog::MAX_REPLY_BYTES;
use crate::watchdog::{classify_reply_line, silent_verdict, BrokerHealth, CommandFailure, CommandRunner, ProbeReason, ProbeVerdict, ReplyLine, Restarter};
use rustright_protocol::{BrokerRequest, EnvelopeRequest, RuntimeIdentity, INSTALLED_BROKER_PROTOCOL};
use serde_json::Value;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant};

/// Windows `ERROR_PIPE_BUSY`: every instance of the pipe is connected to a client.
pub(crate) const ERROR_PIPE_BUSY: i32 = 231;

/// How long the probe waits before it asks a busy pipe again.
#[cfg(windows)]
const BUSY_RETRY: Duration = Duration::from_millis(50);

fn is_pipe_busy(error: &io::Error) -> bool {
    error.raw_os_error() == Some(ERROR_PIPE_BUSY)
}

/// A pipe that does not exist is `SocketAbsent` (the launcher owns starting the broker); any other failed connect,
/// a busy pipe included once the probe deadline has passed, is `ConnectFailed`.
pub(crate) fn connect_failure_verdict(error: &io::Error) -> ProbeVerdict {
    let reason = if error.kind() == io::ErrorKind::NotFound { ProbeReason::SocketAbsent } else { ProbeReason::ConnectFailed };
    ProbeVerdict::down(reason, error.to_string())
}

/// What the I/O thread of a pipe exchange reports.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum PipeEvent {
    /// One reply line, without its newline.
    Line(Vec<u8>),
    /// The broker closed the pipe.
    Closed,
    /// A reply line passed [`MAX_REPLY_BYTES`] without a newline.
    TooLong,
    WriteFailed(String),
    ReadFailed(String),
}

/// Turns one pipe event into the probe's verdict, or `None` while the probe should keep reading
/// (a `HANDSHAKE` is read past). The same outcomes as the Unix socket probe.
pub(crate) fn settle(event: PipeEvent, handshake_seen: &mut bool, expected_runtime: &Value) -> Option<ProbeVerdict> {
    match event {
        PipeEvent::Line(line) => match classify_reply_line(&line, expected_runtime) {
            ReplyLine::Handshake => {
                *handshake_seen = true;
                None
            }
            ReplyLine::Final(verdict) => Some(verdict),
        },
        PipeEvent::Closed => {
            Some(if *handshake_seen { ProbeVerdict::alive("HANDSHAKE", BrokerHealth::Unknown) } else { ProbeVerdict::down(ProbeReason::NoReply, "connection closed before any reply") })
        }
        PipeEvent::TooLong => Some(ProbeVerdict::down(ProbeReason::MalformedReply, "reply line exceeds bound")),
        PipeEvent::WriteFailed(detail) => Some(ProbeVerdict::down(ProbeReason::ConnectFailed, detail)),
        PipeEvent::ReadFailed(detail) => Some(ProbeVerdict::down(ProbeReason::NoReply, detail)),
    }
}

/// Reads the answer to `SHUTDOWN` from one reply line: `Some(true)` for `SHUTTING_DOWN`, `Some(false)` for a refusal
/// (`RESULT`) or a line that is not JSON, `None` for anything to read past (`HANDSHAKE`).
pub(crate) fn shutdown_answer(line: &[u8]) -> Option<bool> {
    let Ok(message) = serde_json::from_slice::<Value>(line) else { return Some(false) };
    match message["type"].as_str() {
        Some("SHUTTING_DOWN") => Some(true),
        Some("RESULT") => Some(false),
        _ => None,
    }
}

/// Opens the broker's pipe as a file, asking again while every instance is busy until `deadline`.
#[cfg(windows)]
fn open_pipe(endpoint: &Path, deadline: Instant) -> io::Result<fs::File> {
    loop {
        match fs::OpenOptions::new().read(true).write(true).open(endpoint) {
            Ok(pipe) => return Ok(pipe),
            Err(error) if is_pipe_busy(&error) && Instant::now() < deadline => thread::sleep(BUSY_RETRY.min(deadline.saturating_duration_since(Instant::now()))),
            Err(error) => return Err(error),
        }
    }
}

/// Writes `request` (one line) and then reports every reply line until the pipe closes, fails or a line is too long.
/// Runs on its own thread because a pipe has no read timeout: the caller waits on the channel with a deadline.
#[cfg(windows)]
fn exchange(mut pipe: fs::File, request: String, sender: std::sync::mpsc::Sender<PipeEvent>) {
    use std::io::{Read, Write};

    if let Err(error) = pipe.write_all(request.as_bytes()).and_then(|()| pipe.flush()) {
        let _ = sender.send(PipeEvent::WriteFailed(error.to_string()));
        return;
    }
    let mut pending: Vec<u8> = Vec::new();
    let mut chunk = [0_u8; 4096];
    loop {
        match pipe.read(&mut chunk) {
            Ok(0) => {
                let _ = sender.send(PipeEvent::Closed);
                return;
            }
            Ok(read) => {
                pending.extend_from_slice(&chunk[..read]);
                while let Some(newline) = pending.iter().position(|byte| *byte == b'\n') {
                    let mut line: Vec<u8> = pending.drain(..=newline).collect();
                    line.pop();
                    if sender.send(PipeEvent::Line(line)).is_err() {
                        return;
                    }
                }
                if pending.len() > MAX_REPLY_BYTES {
                    let _ = sender.send(PipeEvent::TooLong);
                    return;
                }
            }
            Err(error) if error.kind() == io::ErrorKind::Interrupted => {}
            Err(error) if error.kind() == io::ErrorKind::BrokenPipe => {
                let _ = sender.send(PipeEvent::Closed);
                return;
            }
            Err(error) => {
                let _ = sender.send(PipeEvent::ReadFailed(error.to_string()));
                return;
            }
        }
    }
}

/// Probes the broker's named pipe with the same `STATUS` request, deadline and verdicts as the Unix socket probe.
#[cfg(windows)]
pub struct NamedPipeProbe {
    /// Runtime identity sent with the probe; `Value::Null` if unknown.
    pub runtime: Value,
}

#[cfg(windows)]
impl crate::watchdog::SocketProbe for NamedPipeProbe {
    fn probe(&self, endpoint: &Path, timeout: Duration) -> ProbeVerdict {
        use std::sync::mpsc::{channel, RecvTimeoutError};

        let deadline = Instant::now() + timeout;
        let pipe = match open_pipe(endpoint, deadline) {
            Ok(pipe) => pipe,
            Err(error) => return connect_failure_verdict(&error),
        };
        let request = format!("{}\n", crate::watchdog::status_probe_request(&self.runtime));
        let (sender, receiver) = channel::<PipeEvent>();
        // A broker that never reads leaves the write, not only the read, blocked: both run off this thread, and an
        // abandoned exchange ends with the process (the watchdog is one pass per run).
        if let Err(error) = thread::Builder::new().name("rk-watchdog-probe".to_owned()).spawn(move || exchange(pipe, request, sender)) {
            return ProbeVerdict::down(ProbeReason::ConnectFailed, error.to_string());
        }
        let mut handshake_seen = false;
        loop {
            let left = deadline.saturating_duration_since(Instant::now());
            if left.is_zero() {
                return silent_verdict(handshake_seen, timeout);
            }
            let event = match receiver.recv_timeout(left) {
                Ok(event) => event,
                Err(RecvTimeoutError::Timeout) => return silent_verdict(handshake_seen, timeout),
                Err(RecvTimeoutError::Disconnected) => PipeEvent::Closed,
            };
            if let Some(verdict) = settle(event, &mut handshake_seen, &self.runtime) {
                return verdict;
            }
        }
    }
}

/// The pipe operations the restart needs. Injected so tests never touch a real pipe.
pub trait PipeControl: Send + Sync {
    /// Whether something still accepts connections on the pipe (a busy pipe counts: a server holds it).
    fn listener_open(&self, endpoint: &Path) -> bool;
    /// The process serving the pipe, when it can be asked.
    fn server_pid(&self, endpoint: &Path) -> Option<u32>;
    /// Sends `request`; true when the broker answers `SHUTTING_DOWN` within `timeout`.
    fn request_shutdown(&self, endpoint: &Path, request: &Value, timeout: Duration) -> bool;
}

/// The real pipe.
#[cfg(windows)]
#[derive(Debug, Default, Clone, Copy)]
pub struct WindowsPipe;

#[cfg(windows)]
impl PipeControl for WindowsPipe {
    fn listener_open(&self, endpoint: &Path) -> bool {
        match fs::OpenOptions::new().read(true).write(true).open(endpoint) {
            Ok(_) => true,
            Err(error) => is_pipe_busy(&error),
        }
    }

    fn server_pid(&self, endpoint: &Path) -> Option<u32> {
        use std::os::windows::io::AsRawHandle;
        use windows_sys::Win32::System::Pipes::GetNamedPipeServerProcessId;

        let pipe = fs::OpenOptions::new().read(true).write(true).open(endpoint).ok()?;
        let mut pid = 0_u32;
        // SAFETY: the handle is open for the whole call and `pid` is a valid out pointer.
        let ok = unsafe { GetNamedPipeServerProcessId(pipe.as_raw_handle() as _, &mut pid) };
        (ok != 0 && pid != 0).then_some(pid)
    }

    fn request_shutdown(&self, endpoint: &Path, request: &Value, timeout: Duration) -> bool {
        use std::sync::mpsc::{channel, RecvTimeoutError};

        let deadline = Instant::now() + timeout;
        let Ok(pipe) = open_pipe(endpoint, deadline) else { return false };
        let line = format!("{request}\n");
        let (sender, receiver) = channel::<PipeEvent>();
        if thread::Builder::new().name("rk-watchdog-shutdown".to_owned()).spawn(move || exchange(pipe, line, sender)).is_err() {
            return false;
        }
        loop {
            let left = deadline.saturating_duration_since(Instant::now());
            if left.is_zero() {
                return false;
            }
            match receiver.recv_timeout(left) {
                Ok(PipeEvent::Line(line)) => {
                    if let Some(answer) = shutdown_answer(&line) {
                        return answer;
                    }
                }
                Ok(_) | Err(RecvTimeoutError::Timeout | RecvTimeoutError::Disconnected) => return false,
            }
        }
    }
}

/// Timeouts of the restart sequence; the defaults are the installer's `StopTiming` ones.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RestartTiming {
    /// How long the broker has to answer `SHUTDOWN`.
    pub shutdown_reply_timeout: Duration,
    /// How long the pipe has to release after a graceful shutdown, and again after `schtasks /End`.
    pub pipe_release_timeout: Duration,
    pub pipe_poll_interval: Duration,
    /// How long after `schtasks /End` before the broker still holding the pipe is killed.
    pub orphan_takeover: Duration,
}

impl Default for RestartTiming {
    fn default() -> Self {
        Self {
            shutdown_reply_timeout: Duration::from_secs(5),
            pipe_release_timeout: Duration::from_millis(20_000),
            pipe_poll_interval: Duration::from_millis(250),
            orphan_takeover: Duration::from_millis(5_000),
        }
    }
}

/// Windows: restarts the broker's scheduled task the way the installer stops and starts it.
pub struct WindowsTaskRestarter {
    pub task_name: String,
    /// `<runtime root>\runtime\runtime-manifest.json`: the identity the broker's `SHUTDOWN` check wants. Without it the graceful step is skipped.
    pub manifest: Option<PathBuf>,
    pub runner: Arc<dyn CommandRunner>,
    pub pipe: Arc<dyn PipeControl>,
    pub timing: RestartTiming,
}

impl WindowsTaskRestarter {
    fn schtasks(&self, args: &[&str]) -> Result<(), CommandFailure> {
        self.runner.run("schtasks", args)
    }

    fn end_task(&self) {
        let _ = self.schtasks(&["/End", "/TN", &self.task_name]);
    }

    fn shutdown_request(&self) -> Option<Value> {
        let text = fs::read_to_string(self.manifest.as_ref()?).ok()?;
        let identity: RuntimeIdentity = serde_json::from_str(&text).ok()?;
        let request = BrokerRequest::Shutdown(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: identity.for_installed_broker() });
        serde_json::to_value(&request).ok()
    }

    /// Polls until the pipe has no listener or `pipe_release_timeout` passes. `on_tick` runs on each poll with the time waited so far.
    fn wait_released(&self, endpoint: &Path, mut on_tick: impl FnMut(Duration)) -> bool {
        let started = Instant::now();
        loop {
            if !self.pipe.listener_open(endpoint) {
                return true;
            }
            let waited = started.elapsed();
            if waited >= self.timing.pipe_release_timeout {
                return false;
            }
            on_tick(waited);
            thread::sleep(self.timing.pipe_poll_interval);
        }
    }

    /// Asks the broker to stop itself, so it winds down as on SIGTERM, and gives it the release timeout to do so. A broker that does not
    /// answer (the usual state of a hung one) is left to `schtasks /End`.
    fn graceful_stop(&self, endpoint: &Path) {
        let Some(request) = self.shutdown_request() else { return };
        if !self.pipe.listener_open(endpoint) || !self.pipe.request_shutdown(endpoint, &request, self.timing.shutdown_reply_timeout) {
            return;
        }
        self.wait_released(endpoint, |_| {});
    }

    /// Kills the broker still serving the pipe, only when it is `rustright-broker.exe`. A failure is not an error here: the wait still sees the pipe.
    fn reap(&self, endpoint: &Path) {
        let Some(pid) = self.pipe.server_pid(endpoint) else { return };
        let _ = self.runner.run("taskkill", &["/PID", &pid.to_string(), "/FI", "IMAGENAME eq rustright-broker.exe", "/T", "/F"]);
    }
}

impl Restarter for WindowsTaskRestarter {
    fn target(&self) -> String {
        self.task_name.clone()
    }

    fn restart(&self, endpoint: &Path) -> Result<(), CommandFailure> {
        self.graceful_stop(endpoint);
        // The stop of `TaskService::stop`: end the launcher, disable the task so nothing starts a broker while the old one is reaped,
        // and wait for the pipe to release.
        self.end_task();
        let _ = self.schtasks(&["/Change", "/TN", &self.task_name, "/DISABLE"]);
        let release = self.timing.pipe_release_timeout;
        let takeover = self.timing.orphan_takeover.min(release / 2);
        let (mut ended_again, mut reaped) = (false, false);
        let released = self.wait_released(endpoint, |waited| {
            if !ended_again && waited > release / 3 {
                self.end_task();
                ended_again = true;
            }
            if !reaped && waited >= takeover {
                self.reap(endpoint);
                reaped = true;
            }
        });
        // The task is enabled again whatever happened, so a failed restart never leaves it disabled.
        let enabled = self.schtasks(&["/Change", "/TN", &self.task_name, "/ENABLE"]);
        if !released {
            // A second broker must not start beside one that still holds the pipe; the next pass retries after the cooldown.
            return Err(CommandFailure { exit_code: 1, stderr: format!("the broker pipe was still held {} ms after the stop; the task was not started", release.as_millis()) });
        }
        enabled?;
        self.schtasks(&["/Run", "/TN", &self.task_name])
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::time::iso8601_utc_millis;
    use crate::watchdog::{CooldownStore, SocketProbe, Watchdog, WatchdogAction, WatchdogOptions};
    use crate::MemorySink;
    use rustright_core::{ManualClock, RkResult};
    use serde_json::json;
    use std::sync::Mutex;

    fn line(value: Value) -> PipeEvent {
        PipeEvent::Line(value.to_string().into_bytes())
    }

    #[test]
    fn a_missing_pipe_is_absent_and_every_other_connect_failure_is_a_failed_connect() {
        assert_eq!(connect_failure_verdict(&io::Error::from(io::ErrorKind::NotFound)).reason, ProbeReason::SocketAbsent);
        for error in [io::Error::from(io::ErrorKind::ConnectionRefused), io::Error::from(io::ErrorKind::PermissionDenied), io::Error::from_raw_os_error(ERROR_PIPE_BUSY)] {
            let verdict = connect_failure_verdict(&error);
            assert_eq!(verdict.reason, ProbeReason::ConnectFailed);
            assert!(!verdict.alive);
        }
        assert!(is_pipe_busy(&io::Error::from_raw_os_error(ERROR_PIPE_BUSY)));
        assert!(!is_pipe_busy(&io::Error::from(io::ErrorKind::NotFound)));
    }

    #[test]
    fn an_answer_is_alive_and_a_ready_status_is_healthy() {
        let mut seen = false;
        let verdict = settle(line(json!({"type": "STATUS", "state": "READY"})), &mut seen, &Value::Null).expect("a STATUS settles the probe");
        assert!(verdict.alive);
        assert_eq!(verdict.health, BrokerHealth::Ready);
        let degraded = settle(line(json!({"type": "STATUS", "state": "DATA_ROOT_CLOSED"})), &mut seen, &Value::Null).expect("settles");
        assert!(degraded.alive);
        assert_eq!(degraded.health, BrokerHealth::Degraded);
        let refused = settle(line(json!({"type": "RESULT", "status": "REFUSED", "code": "X"})), &mut seen, &Value::Null).expect("settles");
        assert!(refused.alive);
        assert_eq!(refused.health, BrokerHealth::Degraded);
    }

    #[test]
    fn watchdog_compares_the_answering_runtime_before_reporting_ready() {
        let expected = serde_json::to_value(&*rustright_protocol::SOURCE_RUNTIME_IDENTITY).unwrap();
        let mut wrong = expected.clone();
        wrong["brokerDigest"] = json!("0".repeat(64));
        let mut seen = false;
        for kind in ["HANDSHAKE", "STATUS"] {
            for runtime in [&wrong, &Value::Null] {
                let verdict = settle(line(json!({"type": kind, "state": "READY", "runtime": runtime})), &mut seen, &expected).expect("identity mismatch settles the probe");
                assert!(verdict.alive);
                assert_eq!(verdict.health, BrokerHealth::Degraded);
            }
        }
        let legacy = rustright_protocol::SOURCE_RUNTIME_IDENTITY.for_installed_broker();
        assert!(settle(line(json!({"type": "HANDSHAKE", "runtime": legacy})), &mut seen, &expected).is_none());
        let ready = settle(line(json!({"type": "STATUS", "state": "READY", "runtime": expected})), &mut seen, &expected).expect("READY settles the probe");
        assert_eq!(ready.health, BrokerHealth::Ready);
    }

    #[test]
    fn a_handshake_is_read_past_and_then_counts_as_an_answer_when_the_pipe_closes_or_goes_silent() {
        let mut seen = false;
        assert!(settle(line(json!({"type": "HANDSHAKE"})), &mut seen, &Value::Null).is_none());
        assert!(seen);
        let closed = settle(PipeEvent::Closed, &mut seen, &Value::Null).expect("settles");
        assert!(closed.alive);
        assert_eq!(closed.reply_type.as_deref(), Some("HANDSHAKE"));
        let silent = silent_verdict(seen, Duration::from_secs(5));
        assert!(silent.alive);
    }

    #[test]
    fn silence_and_a_closed_pipe_without_any_reply_are_no_reply() {
        let mut seen = false;
        let closed = settle(PipeEvent::Closed, &mut seen, &Value::Null).expect("settles");
        assert_eq!((closed.alive, closed.reason), (false, ProbeReason::NoReply));
        let silent = silent_verdict(false, Duration::from_secs(5));
        assert_eq!((silent.alive, silent.reason), (false, ProbeReason::NoReply));
        let failed_read = settle(PipeEvent::ReadFailed("boom".to_owned()), &mut seen, &Value::Null).expect("settles");
        assert_eq!((failed_read.alive, failed_read.reason), (false, ProbeReason::NoReply));
    }

    #[test]
    fn garbage_an_oversize_line_and_a_failed_write_are_not_alive() {
        let mut seen = false;
        let garbage = settle(PipeEvent::Line(b"not json".to_vec()), &mut seen, &Value::Null).expect("settles");
        assert_eq!((garbage.alive, garbage.reason), (false, ProbeReason::MalformedReply));
        let unexpected = settle(line(json!({"type": "PONG"})), &mut seen, &Value::Null).expect("settles");
        assert_eq!((unexpected.alive, unexpected.reason), (false, ProbeReason::MalformedReply));
        let long = settle(PipeEvent::TooLong, &mut seen, &Value::Null).expect("settles");
        assert_eq!((long.alive, long.reason), (false, ProbeReason::MalformedReply));
        let write = settle(PipeEvent::WriteFailed("pipe is being closed".to_owned()), &mut seen, &Value::Null).expect("settles");
        assert_eq!((write.alive, write.reason), (false, ProbeReason::ConnectFailed));
    }

    #[test]
    fn only_shutting_down_acknowledges_a_shutdown() {
        assert_eq!(shutdown_answer(br#"{"type":"SHUTTING_DOWN"}"#), Some(true));
        assert_eq!(shutdown_answer(br#"{"type":"RESULT","status":"REFUSED"}"#), Some(false));
        assert_eq!(shutdown_answer(b"garbage"), Some(false));
        assert_eq!(shutdown_answer(br#"{"type":"HANDSHAKE"}"#), None);
    }

    struct FixedProbe(ProbeVerdict);

    impl SocketProbe for FixedProbe {
        fn probe(&self, _endpoint: &Path, _timeout: Duration) -> ProbeVerdict {
            self.0.clone()
        }
    }

    struct CountingRestarter(Mutex<u32>);

    impl Restarter for CountingRestarter {
        fn target(&self) -> String {
            "RustRightBroker".to_owned()
        }

        fn restart(&self, _endpoint: &Path) -> Result<(), CommandFailure> {
            *self.0.lock().expect("lock") += 1;
            Ok(())
        }
    }

    #[derive(Default)]
    struct MemoryCooldown(Mutex<Option<u64>>);

    impl CooldownStore for MemoryCooldown {
        fn last_restart_at(&self) -> RkResult<Option<u64>> {
            Ok(*self.0.lock().expect("lock"))
        }

        fn save(&self, restarted_at_ms: u64) -> RkResult<()> {
            *self.0.lock().expect("lock") = Some(restarted_at_ms);
            Ok(())
        }
    }

    const NOW_MS: u64 = 1_800_000_000_000;

    /// One watchdog pass over `verdict`; returns the action and how many restarts ran. The lifecycle log holds a fresh heartbeat.
    fn pass(verdict: ProbeVerdict) -> (WatchdogAction, u32) {
        let dir = tempfile::tempdir().expect("tempdir");
        let lifecycle = dir.path().join("lifecycle.ndjson");
        fs::write(&lifecycle, format!("{}\n", json!({"type": "HEARTBEAT", "at": iso8601_utc_millis(NOW_MS - 1_000), "pid": 1}))).expect("write lifecycle");
        let restarter = Arc::new(CountingRestarter(Mutex::new(0)));
        let watchdog = Watchdog {
            options: WatchdogOptions::default(),
            probe: Arc::new(FixedProbe(verdict)),
            restarter: restarter.clone(),
            cooldown: Arc::new(MemoryCooldown::default()),
            sink: Arc::new(MemorySink::default()),
            clock: Arc::new(ManualClock::new(NOW_MS)),
        };
        // On Windows the probe alone decides whether the pipe exists; elsewhere the endpoint must be a path that does.
        let endpoint = dir.path().join("endpoint");
        fs::write(&endpoint, "").expect("write endpoint");
        let outcome = watchdog.run_once(&endpoint, &lifecycle).expect("run_once");
        let restarts = *restarter.0.lock().expect("lock");
        (outcome.action, restarts)
    }

    #[test]
    fn a_refused_connect_a_silent_broker_and_a_garbled_one_restart_and_a_missing_or_answering_one_does_not() {
        let refused = connect_failure_verdict(&io::Error::from(io::ErrorKind::ConnectionRefused));
        let silent = silent_verdict(false, Duration::from_secs(5));
        let mut seen = false;
        let garbled = settle(PipeEvent::Line(b"x".to_vec()), &mut seen, &Value::Null).expect("settles");
        for verdict in [refused, silent, garbled] {
            assert_eq!(pass(verdict), (WatchdogAction::Restarted, 1));
        }
        let absent = connect_failure_verdict(&io::Error::from(io::ErrorKind::NotFound));
        assert_eq!(pass(absent), (WatchdogAction::Observed, 0));
        let answered = ProbeVerdict::alive("STATUS", BrokerHealth::Ready);
        assert_eq!(pass(answered), (WatchdogAction::Observed, 0));
        let degraded = ProbeVerdict::alive("STATUS", BrokerHealth::Degraded);
        assert_eq!(pass(degraded), (WatchdogAction::Observed, 0));
    }

    /// Records every command; `closes_on` is the command prefix after which the fake pipe has no listener.
    struct Script {
        commands: Mutex<Vec<String>>,
        closes_on: Option<&'static str>,
    }

    impl Script {
        fn new(closes_on: Option<&'static str>) -> Arc<Self> {
            Arc::new(Self { commands: Mutex::new(Vec::new()), closes_on })
        }

        fn commands(&self) -> Vec<String> {
            self.commands.lock().expect("lock").clone()
        }
    }

    impl CommandRunner for Script {
        fn run(&self, program: &str, args: &[&str]) -> Result<(), CommandFailure> {
            self.commands.lock().expect("lock").push(format!("{program} {}", args.join(" ")));
            Ok(())
        }
    }

    struct ScriptPipe(Arc<Script>);

    impl PipeControl for ScriptPipe {
        fn listener_open(&self, _endpoint: &Path) -> bool {
            match self.0.closes_on {
                Some(prefix) => !self.0.commands().iter().any(|command| command.starts_with(prefix)),
                None => true,
            }
        }

        fn server_pid(&self, _endpoint: &Path) -> Option<u32> {
            Some(4242)
        }

        fn request_shutdown(&self, _endpoint: &Path, _request: &Value, _timeout: Duration) -> bool {
            false
        }
    }

    fn restarter(script: &Arc<Script>) -> WindowsTaskRestarter {
        let timing = RestartTiming {
            shutdown_reply_timeout: Duration::from_millis(5),
            pipe_release_timeout: Duration::from_millis(90),
            pipe_poll_interval: Duration::from_millis(5),
            orphan_takeover: Duration::from_millis(40),
        };
        WindowsTaskRestarter { task_name: "RustRightBroker".to_owned(), manifest: None, runner: script.clone(), pipe: Arc::new(ScriptPipe(script.clone())), timing }
    }

    #[test]
    fn a_broker_that_releases_the_pipe_after_the_end_is_restarted_without_a_kill() {
        let script = Script::new(Some("schtasks /End"));
        restarter(&script).restart(Path::new(r"\\.\pipe\rustright-broker")).expect("restart");
        assert_eq!(
            script.commands(),
            ["schtasks /End /TN RustRightBroker", "schtasks /Change /TN RustRightBroker /DISABLE", "schtasks /Change /TN RustRightBroker /ENABLE", "schtasks /Run /TN RustRightBroker"]
        );
    }

    #[test]
    fn a_hung_broker_that_holds_the_pipe_is_killed_by_pid_and_image_and_the_task_then_runs() {
        let script = Script::new(Some("taskkill"));
        restarter(&script).restart(Path::new(r"\\.\pipe\rustright-broker")).expect("restart");
        let commands = script.commands();
        let kill = commands.iter().position(|command| command == "taskkill /PID 4242 /FI IMAGENAME eq rustright-broker.exe /T /F").expect("the holder is killed by pid and image name");
        let run = commands.iter().position(|command| command == "schtasks /Run /TN RustRightBroker").expect("the task runs");
        let enable = commands.iter().position(|command| command == "schtasks /Change /TN RustRightBroker /ENABLE").expect("the task is enabled");
        assert!(kill < enable && enable < run);
        assert_eq!(commands.iter().filter(|command| command.as_str() == "schtasks /End /TN RustRightBroker").count(), 2, "the end is repeated once while the pipe is held");
    }

    #[test]
    fn a_pipe_that_never_releases_re_enables_the_task_and_does_not_start_a_second_broker() {
        let script = Script::new(None);
        let error = restarter(&script).restart(Path::new(r"\\.\pipe\rustright-broker")).expect_err("the pipe stays held");
        assert_eq!(error.exit_code, 1);
        let commands = script.commands();
        assert!(commands.iter().any(|command| command == "schtasks /Change /TN RustRightBroker /ENABLE"));
        assert!(!commands.iter().any(|command| command.starts_with("schtasks /Run")));
    }
}
