//! Synchronous broker client.
//!
//! One NDJSON request per connection. The client reads response lines until a
//! terminal event, checks the HANDSHAKE runtime identity, and fails closed on
//! protocol violations.

use crate::cutover;
use crate::shims::{env_var, job_id};
use rustright_config::managed_roots::{discover_broker_socket, RootOptions};
use rustright_core::{Clock, ErrorCode, RkError, RkResult};
use rustright_protocol::{
    BrokerRequest, CancelRequest, CancellationSource, EnvelopeRequest, JobIdRequest, ManagedAgentJob, ManagedAgentRequest, RuntimeIdentity, SubmitRequest, BUILD_CONTROL_PROTOCOL,
    CAPABILITY_JOURNAL_V1, MAX_BROKER_LINE_BYTES, MAX_REQUEST_BYTES,
};
use serde_json::Value;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::io::{self, Read, Write};
use std::time::Duration;

/// `RK_BROKER_UNAVAILABLE`: the client-side code attached to connection failures.
pub const BROKER_UNAVAILABLE: ErrorCode = ErrorCode::new("RK_BROKER_UNAVAILABLE");

/// `RK_BROKER_BUSY`: the broker is up but accepts no connection right now (every pipe instance stayed busy). A wait, not an outage, and reported apart from
/// `RK_BROKER_UNAVAILABLE` (GB-52).
pub const BROKER_BUSY: ErrorCode = ErrorCode::new("RK_BROKER_BUSY");

/// `RK_OPERATION_DEADLINE`: the client's own operation deadline passed before the broker's terminal answer. The job is not abandoned: the client cancels
/// it and waits for the terminal state (GB-52).
pub const OPERATION_DEADLINE: ErrorCode = ErrorCode::new("RK_OPERATION_DEADLINE");

const READ_CHUNK_BYTES: usize = 8 * 1024;

/// The protocol's refusal for a runtime identity it cannot accept. Its text is owned by `rustright-protocol`, so it is
/// read from there rather than copied: `RuntimeIdentity::new` refuses an empty schema with that text.
fn identity_required() -> RkError {
    RuntimeIdentity::new("", "", "", "").err().unwrap_or_else(|| RkError::new("runtime identity refused"))
}

/// Anything a broker connection can be read from and written to.
pub trait Transport: Read + Write {
    /// Bounds each following read to `timeout` (`None`: unbounded). `Err(Unsupported)` when the connection cannot (a Windows pipe), in which
    /// case the caller bounds the read another way.
    fn set_read_timeout(&mut self, _timeout: Option<Duration>) -> io::Result<()> {
        Err(io::Error::from(io::ErrorKind::Unsupported))
    }
}

#[cfg(unix)]
impl Transport for std::os::unix::net::UnixStream {
    fn set_read_timeout(&mut self, timeout: Option<Duration>) -> io::Result<()> {
        std::os::unix::net::UnixStream::set_read_timeout(self, timeout)
    }
}

#[cfg(not(unix))]
impl<T: Read + Write> Transport for T {}

/// A terminal event and the exact line the broker sent for it.
#[derive(Debug, Clone, PartialEq)]
pub struct Completed {
    pub event: Value,
    pub raw: String,
}

/// Which client a conversation belongs to.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Flavor {
    /// `sendJobCommand`: a `REJECTED` RESULT fails the call with its error text.
    Job,
}

/// `RK_JOB_NOT_FOUND`: the broker holds no live job, journal entry or receipt under that id.
pub const JOB_NOT_FOUND: ErrorCode = ErrorCode::new("RK_JOB_NOT_FOUND");

/// `RK_JOB_SUSPENDED`: the broker holds the id only in its journal (stopped for a restart); it re-runs on the next start.
pub const JOB_SUSPENDED: ErrorCode = ErrorCode::new("RK_JOB_SUSPENDED");

/// `RK_ACTIVATION_PENDING`: a new runtime is starting behind the cutover fence; it answers once it is healthy.
pub const ACTIVATION_PENDING: ErrorCode = ErrorCode::new("RK_ACTIVATION_PENDING");

/// Suffix on an "unavailable" error whose cause will not clear by waiting (for example a permission denial).
const PERMANENT_MARK: &str = " [permanent]";

/// Whether an open or read failure is the broker being absent or between instances (a restart, a
/// reboot, a burst of clients) rather than something waiting cannot fix. On Windows a missing pipe is
/// `NotFound` (2/3), a busy one is 231, and a pipe being torn down is 109/232/233/535/536.
pub fn is_transient_open_error(error: &io::Error) -> bool {
    use io::ErrorKind::*;
    if matches!(error.kind(), NotFound | ConnectionRefused | ConnectionReset | ConnectionAborted | BrokenPipe | UnexpectedEof | TimedOut | WouldBlock | Interrupted) {
        return true;
    }
    cfg!(windows) && matches!(error.raw_os_error(), Some(2 | 3 | 109 | 231 | 232 | 233 | 535 | 536))
}

fn unavailable(error: io::Error) -> RkError {
    let mark = if is_transient_open_error(&error) { "" } else { PERMANENT_MARK };
    RkError::coded(BROKER_UNAVAILABLE, format!("RustRight broker unavailable: {error}{mark}"))
}

/// Opens a connection to the broker endpoint: a Unix socket, or a named pipe on Windows.
///
/// A full accept backlog (`EAGAIN`) is a wait, not an outage: it is retried with a short backoff for up to [`PIPE_BUSY_WAIT`], or until the operation
/// deadline when that is sooner. A refused connection is retried only for `UNIX_REFUSED_WAIT`, because a stopped broker's stale socket refuses too.
#[cfg(unix)]
pub fn connect(endpoint: &str) -> RkResult<Box<dyn Transport>> {
    connect_unix(endpoint, PIPE_BUSY_WAIT, || std::os::unix::net::UnixStream::connect(endpoint))
}

/// How long a client keeps retrying a Unix socket that refuses the connection (a broker between instances).
#[cfg(unix)]
const UNIX_REFUSED_WAIT: Duration = Duration::from_secs(2);

#[cfg(unix)]
fn connect_unix(endpoint: &str, limit: Duration, mut open: impl FnMut() -> io::Result<std::os::unix::net::UnixStream>) -> RkResult<Box<dyn Transport>> {
    let (until, by_deadline) = connect_until(limit);
    let refused_until = (std::time::Instant::now() + UNIX_REFUSED_WAIT).min(until);
    let mut pause = Duration::from_millis(20);
    loop {
        let error = match open() {
            Ok(stream) => return Ok(Box::new(stream)),
            Err(error) => error,
        };
        let kind = error.kind();
        let retry_until = match kind {
            io::ErrorKind::WouldBlock => until,
            io::ErrorKind::ConnectionRefused => refused_until,
            _ => return Err(unavailable(error)),
        };
        let now = std::time::Instant::now();
        let left = retry_until.saturating_duration_since(now);
        if left.is_zero() {
            return Err(if by_deadline && now >= until {
                deadline_connect_error(endpoint)
            } else if kind == io::ErrorKind::WouldBlock {
                busy_error(endpoint, limit, &error)
            } else {
                unavailable(error)
            });
        }
        std::thread::sleep(pause.min(left));
        pause = (pause * 2).min(Duration::from_millis(250));
    }
}

/// Opens a connection to the broker endpoint: a Unix socket, or a named pipe on Windows.
///
/// ERROR_PIPE_BUSY means the broker is up but no instance is free to accept right now (a burst of
/// clients, or a broker slow to post its next instance). That is a wait, not an outage: retry with
/// backoff for up to [`PIPE_BUSY_WAIT`] before reporting the broker unavailable.
#[cfg(windows)]
pub fn connect(endpoint: &str) -> RkResult<Box<dyn Transport>> {
    connect_pipe(endpoint, PIPE_BUSY_WAIT, || std::fs::OpenOptions::new().read(true).write(true).open(endpoint))
}

/// How long a client keeps retrying a busy broker endpoint, when no operation deadline ends the wait sooner.
pub const PIPE_BUSY_WAIT: std::time::Duration = std::time::Duration::from_secs(120);

#[cfg(windows)]
const ERROR_PIPE_BUSY: i32 = 231;

/// The instant a connect retry stops: `limit` from now, or the operation deadline when that comes first (`true` says it did).
fn connect_until(limit: Duration) -> (std::time::Instant, bool) {
    let until = std::time::Instant::now() + limit;
    match CURRENT_DEADLINE.with(Cell::get) {
        Some(deadline) if deadline < until => (deadline, true),
        _ => (until, false),
    }
}

/// The operation deadline passed while the client was still waiting for the broker to accept it.
fn deadline_connect_error(endpoint: &str) -> RkError {
    RkError::coded(OPERATION_DEADLINE, format!("RustRight operation deadline passed while waiting for the broker at {endpoint} to accept the connection"))
}

/// The error for an endpoint that stayed busy for `limit`: `RK_BROKER_BUSY`, distinct from an absent or failed broker.
fn busy_error(endpoint: &str, limit: std::time::Duration, error: &io::Error) -> RkError {
    RkError::coded(BROKER_BUSY, format!("RustRight broker busy: every pipe instance of {endpoint} stayed busy for {}s: {error}", limit.as_secs()))
}

#[cfg(windows)]
fn connect_pipe(endpoint: &str, limit: std::time::Duration, mut open: impl FnMut() -> io::Result<std::fs::File>) -> RkResult<Box<dyn Transport>> {
    let (until, by_deadline) = connect_until(limit);
    let mut pause = std::time::Duration::from_millis(20);
    loop {
        match open() {
            Ok(pipe) => return Ok(Box::new(pipe)),
            Err(error) if error.raw_os_error() == Some(ERROR_PIPE_BUSY) => {
                let left = until.saturating_duration_since(std::time::Instant::now());
                if left.is_zero() {
                    return Err(if by_deadline { deadline_connect_error(endpoint) } else { busy_error(endpoint, limit, &error) });
                }
                std::thread::sleep(pause.min(left));
                pause = (pause * 2).min(std::time::Duration::from_secs(1));
            }
            Err(error) => return Err(unavailable(error)),
        }
    }
}

/// `brokerEndpoint`: `RUSTRIGHT_BUILD_BROKER_SOCKET` if set, else the first existing
/// managed-root socket. Windows never discovers one implicitly.
pub fn broker_endpoint(options: &RootOptions, exists: &dyn Fn(&str) -> bool) -> RkResult<String> {
    discover_broker_socket(options, exists).ok_or_else(|| RkError::coded(BROKER_UNAVAILABLE, "RustRight broker endpoint is not configured"))
}

/// The integer value of a JSON number that is integral, including `7.0`.
fn js_integer(value: &Value) -> Option<i64> {
    if let Some(number) = value.as_i64() {
        return Some(number);
    }
    value.as_f64().filter(|number| number.is_finite() && number.fract() == 0.0).map(|number| number as i64)
}

fn tool_changed_error(event: &Value) -> RkError {
    let tool_id = event.get("toolId").and_then(Value::as_str).unwrap_or("<unknown>");
    let action = event.get("registrationAction").and_then(Value::as_str).unwrap_or("register the pinned tool before retrying");
    RkError::coded(ErrorCode::ToolChanged, format!("RustRight tool changed: {tool_id}; {action}"))
}

/// What a client does when the broker's HANDSHAKE identity differs from its own.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DigestPolicy {
    /// Fail with the digest-mismatch error (every command that starts work).
    Strict,
    /// Carry on when the broker advertises [`CAPABILITY_JOURNAL_V1`]: commands addressed by job id
    /// (`WATCH`, `STATUS`, `CANCEL`) stay valid across a runtime change, because the journal keeps the job.
    AllowWithJournal,
}

/// The capability strings a HANDSHAKE event advertises. Absent or malformed means none.
pub fn handshake_capabilities(event: &Value) -> Vec<String> {
    event.get("capabilities").and_then(Value::as_array).map(|items| items.iter().filter_map(Value::as_str).map(str::to_owned).collect()).unwrap_or_default()
}

std::thread_local! {
    /// The absolute deadline of the operation running on this thread (GB-52); `None` is unbounded, as every call was before.
    static CURRENT_DEADLINE: Cell<Option<std::time::Instant>> = const { Cell::new(None) };
}

/// Runs `f` with `deadline` as this thread's operation deadline: every broker read inside it ends, with `RK_OPERATION_DEADLINE`, once the deadline has
/// passed, however slowly the broker trickles events. The previous deadline is restored after.
pub fn with_operation_deadline<T>(deadline: Option<std::time::Instant>, f: impl FnOnce() -> T) -> T {
    let previous = CURRENT_DEADLINE.with(|cell| cell.replace(deadline));
    let result = f();
    CURRENT_DEADLINE.with(|cell| cell.set(previous));
    result
}

/// How long a one-shot control command (`list`, `status`, `cancel`, `prune`, `pause-admission`, `resume-admission`, and the `doctor` probe)
/// waits for the broker's single answer (E2E L6-04). A broker that accepts the connection but never answers (stopped, wedged, a full accept backlog) used to
/// hold these forever, `doctor` included. A streaming `attach`/`watch`/submit is not bounded here: those follow a job as long as it lives.
pub const CONTROL_REPLY_BOUND: Duration = Duration::from_secs(30);

/// Runs one control exchange with the thread's operation deadline tightened to `bound` from now (never loosened: an earlier deadline of an enclosing operation wins),
/// and says so when the bound is what expired.
pub fn within_control_bound<T>(bound: Duration, what: &str, f: impl FnOnce() -> RkResult<T>) -> RkResult<T> {
    let limit = std::time::Instant::now() + bound;
    let enclosing = CURRENT_DEADLINE.with(Cell::get);
    let ours = enclosing.is_none_or(|existing| existing > limit);
    let result = with_operation_deadline(Some(if ours { limit } else { enclosing.unwrap_or(limit) }), f);
    match result {
        Err(error) if ours && error.code == Some(OPERATION_DEADLINE) => {
            Err(RkError::coded(OPERATION_DEADLINE, format!("RustRight broker accepted the connection but did not answer {what} within {} s (stopped or wedged?)", bound.as_secs_f64())))
        }
        other => other,
    }
}

/// Marks an I/O error as the operation deadline expiring.
#[derive(Debug)]
struct DeadlineExpired;

impl std::fmt::Display for DeadlineExpired {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("the operation deadline passed")
    }
}

impl std::error::Error for DeadlineExpired {}

fn deadline_error() -> io::Error {
    io::Error::new(io::ErrorKind::TimedOut, DeadlineExpired)
}

fn is_deadline_error(error: &io::Error) -> bool {
    error.get_ref().is_some_and(|inner| inner.is::<DeadlineExpired>())
}

/// A reader that stops at an absolute deadline: before each read it bounds the transport to the time left (Unix: the socket's read timeout; a
/// transport that cannot, such as a Windows pipe: a watchdog that cancels the blocked read at the deadline) and fails with the deadline error
/// when none is left, so a broker that trickles bytes forever still ends the operation on time.
struct DeadlineReader<'a> {
    inner: &'a mut dyn Transport,
    deadline: std::time::Instant,
    #[cfg(windows)]
    watchdog: Option<windows_watchdog::Watchdog>,
}

impl<'a> DeadlineReader<'a> {
    fn new(inner: &'a mut dyn Transport, deadline: std::time::Instant) -> Self {
        Self {
            inner,
            deadline,
            #[cfg(windows)]
            watchdog: None,
        }
    }
}

impl Read for DeadlineReader<'_> {
    fn read(&mut self, buffer: &mut [u8]) -> io::Result<usize> {
        let left = self.deadline.saturating_duration_since(std::time::Instant::now());
        if left.is_zero() {
            return Err(deadline_error());
        }
        match self.inner.set_read_timeout(Some(left)) {
            Ok(()) => {}
            Err(error) if error.kind() == io::ErrorKind::Unsupported =>
            {
                #[cfg(windows)]
                if self.watchdog.is_none() {
                    self.watchdog = Some(windows_watchdog::Watchdog::arm(self.deadline)?);
                }
            }
            // The peer has closed: the socket can no longer be given a timeout, and it cannot block either. Read what it left buffered (and then its end).
            Err(error) if peer_closed_refusal(&error) => {}
            Err(error) => return Err(error),
        }
        match self.inner.read(buffer) {
            Err(error) if matches!(error.kind(), io::ErrorKind::TimedOut | io::ErrorKind::WouldBlock) || is_aborted_read(&error) => {
                if std::time::Instant::now() >= self.deadline {
                    Err(deadline_error())
                } else {
                    // A timeout that did not reach the deadline (a coarse timer): read again with what is left.
                    self.read(buffer)
                }
            }
            other => other,
        }
    }
}

/// Whether `error` is the refusal to set a read timeout on a connection whose peer has closed. macOS answers `setsockopt` with EINVAL once a Unix
/// socket is shut down in both directions, even though the answer the peer wrote before it closed is still buffered. A broker closes the connection
/// right after its last line, so a client that arms the timeout before each read can find it closed between two reads of one answer (the
/// `rustright status`/`list`/`cancel` failure `RK_BROKER_UNAVAILABLE: Invalid argument (os error 22)`).
fn peer_closed_refusal(error: &io::Error) -> bool {
    #[cfg(unix)]
    {
        error.raw_os_error() == Some(libc::EINVAL)
    }
    #[cfg(not(unix))]
    {
        let _ = error;
        false
    }
}

/// A read cancelled by the Windows watchdog (`ERROR_OPERATION_ABORTED`).
fn is_aborted_read(error: &io::Error) -> bool {
    cfg!(windows) && error.raw_os_error() == Some(995)
}

#[cfg(windows)]
mod windows_watchdog {
    use std::io;
    use std::sync::mpsc;
    use std::time::Instant;
    use windows_sys::Win32::Foundation::{CloseHandle, DuplicateHandle, DUPLICATE_SAME_ACCESS, HANDLE};
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, GetCurrentThread};
    use windows_sys::Win32::System::IO::CancelSynchronousIo;

    /// Cancels the blocking read of the thread that armed it when the deadline passes; dropped (disarmed) when the read is done.
    pub(super) struct Watchdog {
        stop: Option<mpsc::Sender<()>>,
        thread: Option<std::thread::JoinHandle<()>>,
    }

    impl Watchdog {
        pub(super) fn arm(deadline: Instant) -> io::Result<Self> {
            let mut real: HANDLE = std::ptr::null_mut();
            // SAFETY: the pseudo-handle of this thread is duplicated into a real handle the watchdog thread can use; it is closed there.
            let ok = unsafe { DuplicateHandle(GetCurrentProcess(), GetCurrentThread(), GetCurrentProcess(), &mut real, 0, 0, DUPLICATE_SAME_ACCESS) };
            if ok == 0 {
                return Err(io::Error::last_os_error());
            }
            let target = real as usize;
            let (stop, wait) = mpsc::channel::<()>();
            let thread = std::thread::spawn(move || {
                let handle = target as HANDLE;
                if wait.recv_timeout(deadline.saturating_duration_since(Instant::now())) == Err(mpsc::RecvTimeoutError::Timeout) {
                    // SAFETY: `handle` is a live thread handle owned by this watchdog.
                    unsafe { CancelSynchronousIo(handle) };
                }
                // SAFETY: closes the duplicate made in `arm`.
                unsafe { CloseHandle(handle) };
            });
            Ok(Self { stop: Some(stop), thread: Some(thread) })
        }
    }

    impl Drop for Watchdog {
        fn drop(&mut self) {
            drop(self.stop.take());
            if let Some(thread) = self.thread.take() {
                let _ = thread.join();
            }
        }
    }
}

/// Reads response lines until a terminal event (`complete_on`), applying its checks in
/// a fixed order. Returns the terminal event with its raw line.
pub fn exchange<R: Read + ?Sized>(reader: &mut R, expected: &RuntimeIdentity, complete_on: &[&str], flavor: Flavor, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    exchange_with(reader, expected, complete_on, flavor, DigestPolicy::Strict, on_event)
}

/// [`exchange`] with an explicit handshake digest policy.
pub fn exchange_with<R: Read + ?Sized>(
    reader: &mut R,
    expected: &RuntimeIdentity,
    complete_on: &[&str],
    flavor: Flavor,
    digest: DigestPolicy,
    on_event: &mut dyn FnMut(&Value),
) -> RkResult<Completed> {
    let (after_terminal, closed) = match flavor {
        Flavor::Job => ("RustRight broker sent event after terminal job response", "RustRight broker closed before typed job response"),
    };
    let mut pending: Vec<u8> = Vec::new();
    let mut handshake = false;
    let mut completed: Option<Completed> = None;
    let mut chunk = [0u8; READ_CHUNK_BYTES];
    loop {
        let read = match reader.read(&mut chunk) {
            Ok(0) => return Err(RkError::new(closed)),
            Ok(count) => count,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) if is_deadline_error(&error) => return Err(RkError::coded(OPERATION_DEADLINE, "RustRight operation deadline passed before the broker's terminal answer")),
            Err(error) => return Err(unavailable(error)),
        };
        pending.extend_from_slice(&chunk[..read]);
        while let Some(newline) = pending.iter().position(|&byte| byte == b'\n') {
            let line_bytes: Vec<u8> = pending.drain(..=newline).collect();
            // The limit counts the newline (GB-53): a line of exactly `MAX_BROKER_LINE_BYTES` is the longest.
            if line_bytes.len() > MAX_BROKER_LINE_BYTES {
                return Err(RkError::new("RustRight broker response exceeds line limit"));
            }
            let line_bytes = &line_bytes[..line_bytes.len() - 1];
            if line_bytes.is_empty() {
                continue;
            }
            let raw = String::from_utf8_lossy(line_bytes).into_owned();
            let event: Value = serde_json::from_str(&raw).map_err(|_| RkError::new("RustRight broker returned invalid JSON"))?;
            let kind = match (event.as_object(), event.get("type").and_then(Value::as_str)) {
                (Some(_), Some(kind)) => kind.to_string(),
                _ => return Err(RkError::new("RustRight broker returned untyped response")),
            };
            if completed.is_some() {
                return Err(RkError::new(after_terminal));
            }
            if kind == "TOOL_CHANGED" {
                let valid = |key: &str| event.get(key).and_then(Value::as_str).is_some_and(|value| !value.is_empty());
                if !valid("toolId") || !valid("registrationAction") {
                    return Err(RkError::new("RustRight broker returned malformed TOOL_CHANGED event"));
                }
                on_event(&event);
                return Err(tool_changed_error(&event));
            }
            if !handshake && kind == "HANDSHAKE" {
                let identity: RuntimeIdentity = serde_json::from_value(event.get("runtime").cloned().unwrap_or(Value::Null)).map_err(|_| identity_required())?;
                if let Err(mismatch) = identity.ensure_matches(expected) {
                    let journaled = handshake_capabilities(&event).iter().any(|capability| capability == CAPABILITY_JOURNAL_V1);
                    if !(digest == DigestPolicy::AllowWithJournal && journaled) {
                        return Err(mismatch);
                    }
                }
                handshake = true;
            } else if !handshake && !(kind == "RESULT" && event.get("status").and_then(Value::as_str) == Some("REJECTED")) {
                return Err(RkError::new("RustRight broker omitted v2 runtime handshake"));
            }
            // A job a broker restart ended while it ran (`ABANDONED`, `INTERRUPTED`) has no exit status by design: say what happened to it
            // instead of calling the broker's reply invalid (E2E L1-05).
            if kind == "RESULT" && event.get("exitCode").is_none_or(Value::is_null) {
                if let Some(status) = event.get("status").and_then(Value::as_str).filter(|status| matches!(*status, "ABANDONED" | "INTERRUPTED")) {
                    on_event(&event);
                    let id = event.get("id").and_then(Value::as_str).unwrap_or("<unknown>");
                    return Err(RkError::new(format!("job {id} ended {status} with no exit status: the broker stopped while it ran, and a job that had started is not run again; resubmit it")));
                }
            }
            if kind == "RESULT" && !js_integer(event.get("exitCode").unwrap_or(&Value::Null)).is_some_and(|code| (0..=255).contains(&code)) {
                return Err(RkError::new("RustRight broker returned invalid exit status"));
            }
            if flavor == Flavor::Job && kind == "RESULT" && event.get("status").and_then(Value::as_str) == Some("REJECTED") {
                on_event(&event);
                // A job refused after admission (a cache or policy refusal at start) is a terminal RESULT whose reason sits in its
                // receipt, not at the top level: without this fallback every such refusal prints the generic text (E2E L0-01).
                let receipt_error = event.get("receipt").and_then(|receipt| receipt.get("error")).and_then(Value::as_str).filter(|text| !text.is_empty());
                let message = event.get("error").and_then(Value::as_str).or(receipt_error).unwrap_or("RustRight broker rejected job command");
                // Only the codes the journal flow branches on keep their code; every other rejection stays plain.
                return Err(match event.get("code").and_then(Value::as_str) {
                    Some("RK_JOB_NOT_FOUND") => RkError::coded(JOB_NOT_FOUND, message),
                    Some("RK_JOB_SUSPENDED") => RkError::coded(JOB_SUSPENDED, message),
                    Some("RK_ACTIVATION_PENDING") => RkError::coded(ACTIVATION_PENDING, message),
                    Some("RK_BROKER_BUSY") => RkError::coded(BROKER_BUSY, message),
                    Some("RK_CUTOVER_DRAIN_PENDING") => RkError::coded(ErrorCode::CutoverDrainPending, message),
                    Some("RK_SNAPSHOT_LEASE_PENDING") => RkError::coded(ErrorCode::new("RK_SNAPSHOT_LEASE_PENDING"), message),
                    _ => RkError::new(message),
                });
            }
            on_event(&event);
            if complete_on.contains(&kind.as_str()) {
                completed = Some(Completed { event, raw });
            }
        }
        if let Some(done) = completed {
            return Ok(done);
        }
        // Only the part of a frame still waiting for its newline is bounded here: complete frames were drained above, so a limit-sized
        // frame followed by the start of the next one is not an overflow. An incomplete frame that already fills the limit cannot fit its newline.
        if pending.len() >= MAX_BROKER_LINE_BYTES {
            return Err(RkError::new("RustRight broker response exceeds line limit"));
        }
    }
}

/// Writes one request to the endpoint and streams its response through [`exchange`].
pub fn send(endpoint: &str, request: &BrokerRequest, expected: &RuntimeIdentity, complete_on: &[&str], flavor: Flavor, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let value = serde_json::to_value(request).map_err(|error| RkError::new(error.to_string()))?;
    send_value(endpoint, &value, expected, complete_on, flavor, on_event)
}

/// [`send`] for a request already built as JSON (requests the protocol crate does not type).
pub fn send_value(endpoint: &str, request: &Value, expected: &RuntimeIdentity, complete_on: &[&str], flavor: Flavor, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    send_value_with(endpoint, request, expected, complete_on, flavor, DigestPolicy::Strict, None, on_event)
}

/// [`send_value`] with a digest policy. `written` is set once the request line is handed to the
/// connection, from which point the broker may have acted on it even if no answer ever arrives.
#[allow(clippy::too_many_arguments)]
pub fn send_value_with(
    endpoint: &str,
    request: &Value,
    expected: &RuntimeIdentity,
    complete_on: &[&str],
    flavor: Flavor,
    digest: DigestPolicy,
    written: Option<&Cell<bool>>,
    on_event: &mut dyn FnMut(&Value),
) -> RkResult<Completed> {
    let mut line = serde_json::to_string(request).map_err(|error| RkError::new(error.to_string()))?;
    line.push('\n');
    // The broker's input cap counts the newline. A longer line is refused here, before a connection or the written flag: it would only be
    // rejected after being sent, and no job may exist for it (GB-53).
    if line.len() > MAX_REQUEST_BYTES {
        return Err(RkError::new(format!("request exceeds input cap ({} bytes with its newline; the broker accepts {MAX_REQUEST_BYTES})", line.len())));
    }
    let connection = connect(endpoint);
    let mut stream = connection?;
    // A partial write may already have delivered the request, so the flag is set before the write.
    if let Some(flag) = written {
        flag.set(true);
    }
    stream.write_all(line.as_bytes()).and_then(|()| stream.flush()).map_err(unavailable)?;
    let result = match CURRENT_DEADLINE.with(Cell::get) {
        Some(deadline) => {
            let mut bounded = DeadlineReader::new(&mut *stream, deadline);
            exchange_with(&mut bounded, expected, complete_on, flavor, digest, on_event)
        }
        None => exchange_with(&mut *stream, expected, complete_on, flavor, digest, on_event),
    };
    result
}

/// `submitManagedAgentJob`: `SUBMIT` completes on `SUBMITTED` or an immediate `RESULT`.
pub fn submit_job(endpoint: &str, message: &ManagedAgentRequest, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    submit_job_with_id(endpoint, message, None, None, on_event)
}

/// `SUBMIT` carrying a client-supplied job id (`journal-v1`). `written` is set once the request line
/// was handed to the connection. Resubmitting the same id is idempotent at a journaling broker.
pub fn submit_job_with_id(endpoint: &str, message: &ManagedAgentRequest, id: Option<&str>, written: Option<&Cell<bool>>, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let request = BrokerRequest::Submit(SubmitRequest {
        protocol: BUILD_CONTROL_PROTOCOL.to_string(),
        runtime: message.runtime.clone(),
        id: id.map(str::to_owned),
        job: ManagedAgentJob::ManagedAgent(message.clone()),
    });
    let value = serde_json::to_value(&request).map_err(|error| RkError::new(error.to_string()))?;
    send_value_with(endpoint, &value, &message.runtime, &["SUBMITTED", "RESULT"], Flavor::Job, DigestPolicy::Strict, written, on_event)
}

/// `watchManagedAgentJob`: streams one job by request id until its `RESULT`. A job that already ended
/// answers with its receipt as the `RESULT`. A runtime digest change is tolerated when the broker
/// advertises `journal-v1`.
pub fn watch_job(endpoint: &str, id: &str, runtime: &RuntimeIdentity, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let id = job_id(id)?;
    let request = BrokerRequest::Watch(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone(), id });
    send_by_id(endpoint, &request, runtime, &["RESULT"], on_event)
}

/// `statusManagedAgentJob`.
pub fn status_job(endpoint: &str, id: &str, runtime: &RuntimeIdentity, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let id = job_id(id)?;
    let request = BrokerRequest::Status(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone(), id });
    within_control_bound(CONTROL_REPLY_BOUND, "STATUS", || send_by_id(endpoint, &request, runtime, &["STATUS"], on_event))
}

/// A request addressed by job id: the digest check relaxes for a `journal-v1` broker.
fn send_by_id(endpoint: &str, request: &BrokerRequest, runtime: &RuntimeIdentity, complete_on: &[&str], on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let value = serde_json::to_value(request).map_err(|error| RkError::new(error.to_string()))?;
    send_value_with(endpoint, &value, runtime, complete_on, Flavor::Job, DigestPolicy::AllowWithJournal, None, on_event)
}

/// `listManagedAgentJobs`.
pub fn list_jobs(endpoint: &str, runtime: &RuntimeIdentity, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let request = BrokerRequest::List(EnvelopeRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone() });
    within_control_bound(CONTROL_REPLY_BOUND, "LIST", || send(endpoint, &request, runtime, &["LIST"], Flavor::Job, on_event))
}

/// `PRUNE_PLAN`: asks the broker for the retention plan it would apply. Read-only.
pub fn prune_plan(endpoint: &str, runtime: &RuntimeIdentity, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    let request = BrokerRequest::PrunePlan(EnvelopeRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone() });
    within_control_bound(CONTROL_REPLY_BOUND, "PRUNE_PLAN", || send(endpoint, &request, runtime, &["PRUNE_PLAN"], Flavor::Job, on_event))
}

/// `cancelManagedAgentJob`. Only client-visible sources are accepted.
pub fn cancel_job(endpoint: &str, id: &str, runtime: &RuntimeIdentity, source: Option<CancellationSource>, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    if source.is_some_and(|source| !source.is_client_source()) {
        return Err(RkError::new("registered cancellation source is required"));
    }
    let id = job_id(id)?;
    let request = BrokerRequest::Cancel(CancelRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone(), id, source });
    within_control_bound(CONTROL_REPLY_BOUND, "CANCEL", || send_by_id(endpoint, &request, runtime, &["CANCEL_REQUESTED"], on_event))
}

/// What a pause carries: why, and the process that holds it (the broker lifts the pause once it is gone).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PauseRequest {
    pub reason: Option<String>,
    pub holder: Option<rustright_core::ProcessIdentity>,
}

/// The wire request for `PAUSE_ADMISSION` (with `pause`) / `RESUME_ADMISSION` (without).
pub fn admission_request(pause: Option<&PauseRequest>, runtime: &RuntimeIdentity) -> Value {
    let mut request = serde_json::json!({
        "type": if pause.is_some() { "PAUSE_ADMISSION" } else { "RESUME_ADMISSION" },
        "protocol": BUILD_CONTROL_PROTOCOL,
        "runtime": runtime,
    });
    if let Some(pause) = pause {
        if let Some(reason) = &pause.reason {
            request["reason"] = serde_json::json!(reason);
        }
        if let Some(holder) = &pause.holder {
            request["holder"] = serde_json::json!(holder);
        }
    }
    request
}

/// Pauses (with `pause`) or resumes new root admission at the broker gate; completes on its `ADMISSION` reply.
pub fn set_admission(endpoint: &str, pause: Option<&PauseRequest>, runtime: &RuntimeIdentity, on_event: &mut dyn FnMut(&Value)) -> RkResult<Completed> {
    within_control_bound(CONTROL_REPLY_BOUND, "ADMISSION", || send_value(endpoint, &admission_request(pause, runtime), runtime, &["ADMISSION"], Flavor::Job, on_event))
}

// ---- Durable request journal client (`journal-v1`, rustright#102) -------------------------------
//
// The client names every job itself (one UUID per submit), so it can reattach by id whatever it saw:
// the broker journals an admitted request, and any restart (cutover, crash, reboot) re-runs it under
// the same id. The client therefore treats a dropped connection, a draining broker and an absent
// endpoint as "wait and `WATCH <id>`", bounded by the reconnect budget, and never as a reason to
// start the command over.

/// `RUSTRIGHT_RECONNECT_WAIT_MS`: how long a client that holds a job id keeps trying to reach the broker.
pub const ENV_RECONNECT_WAIT_MS: &str = "RUSTRIGHT_RECONNECT_WAIT_MS";

/// Default reconnect budget: 15 minutes.
pub const DEFAULT_RECONNECT_WAIT_MS: u64 = 15 * 60_000;

/// The reconnect budget and its backoff.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Reconnect {
    /// Total time to keep retrying before giving up (the job stays journaled; `rustright attach <id>` rejoins it).
    pub wait_ms: u64,
    pub first_pause_ms: u64,
    pub max_pause_ms: u64,
}

impl Default for Reconnect {
    fn default() -> Self {
        Self { wait_ms: DEFAULT_RECONNECT_WAIT_MS, first_pause_ms: 250, max_pause_ms: 5_000 }
    }
}

impl Reconnect {
    /// `RUSTRIGHT_RECONNECT_WAIT_MS` read like `RUSTRIGHT_CUTOVER_WAIT_MS`: a safe non-negative integer
    /// (empty is 0), anything else the default.
    pub fn from_environment(environment: &BTreeMap<String, String>) -> Self {
        let wait_ms = match env_var(environment, ENV_RECONNECT_WAIT_MS).map(|raw| raw.trim()) {
            None => DEFAULT_RECONNECT_WAIT_MS,
            Some("") => 0,
            Some(raw) => match raw.parse::<u64>() {
                Ok(value) if value <= 9_007_199_254_740_991 => value,
                _ => DEFAULT_RECONNECT_WAIT_MS,
            },
        };
        Self { wait_ms, ..Self::default() }
    }
}

/// `RUSTRIGHT_OPERATION_DEADLINE_MS`: the client's own bound on one submit-and-watch operation (absent: none; a user-set test cap or stall limit is
/// never replaced by a universal duration).
pub const ENV_OPERATION_DEADLINE_MS: &str = "RUSTRIGHT_OPERATION_DEADLINE_MS";

/// `RUSTRIGHT_CANCEL_WAIT_MS`: how long the client, once its deadline passed, tries to cancel the job and waits for its terminal state.
pub const ENV_CANCEL_WAIT_MS: &str = "RUSTRIGHT_CANCEL_WAIT_MS";

/// Default bound on the cancel and the wait for the terminal state after an operation deadline: 30 seconds.
pub const DEFAULT_CANCEL_WAIT_MS: u64 = 30_000;

/// The client's operation bound and the bound on its cancel (GB-52).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct OperationBudget {
    pub deadline: Option<Duration>,
    pub cancel_wait: Duration,
}

impl OperationBudget {
    /// Reads both variables as safe non-negative integers; a missing or malformed deadline is none, a malformed cancel wait the default.
    pub fn from_environment(environment: &BTreeMap<String, String>) -> Self {
        let number = |name: &str| env_var(environment, name).and_then(|raw| raw.trim().parse::<u64>().ok()).filter(|value| *value <= 9_007_199_254_740_991);
        Self {
            deadline: number(ENV_OPERATION_DEADLINE_MS).filter(|ms| *ms > 0).map(Duration::from_millis),
            cancel_wait: Duration::from_millis(number(ENV_CANCEL_WAIT_MS).unwrap_or(DEFAULT_CANCEL_WAIT_MS)),
        }
    }
}

/// What a client learned after its operation deadline passed and it cancelled the job.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DeadlineOutcome {
    /// The broker confirmed the CANCEL (`CANCEL_REQUESTED`).
    pub cancel_confirmed: bool,
    /// The job's terminal state when it was observed within the wait; `None` keeps the job's ownership unknown to the caller.
    pub terminal_state: Option<String>,
}

/// After an operation deadline: cancels the job (retried while the broker is unreachable, within `wait`) and then waits, within what is left of
/// `wait`, for its terminal state by `STATUS`. Never resubmits and never reads a timeout as a result: the caller reports exactly what was confirmed.
#[allow(clippy::too_many_arguments)]
pub fn cancel_and_await_terminal(endpoint: &str, id: &str, wait: Duration, clock: &dyn Clock, sleep: &mut dyn FnMut(u64), current_runtime: &mut dyn FnMut() -> RuntimeIdentity) -> DeadlineOutcome {
    let started = clock.now_ms();
    let budget = Reconnect { wait_ms: wait.as_millis() as u64, ..Reconnect::default() };
    let cancel_confirmed = cancel_job_patiently(endpoint, id, Some(CancellationSource::UserCancel), &budget, clock, sleep, current_runtime, &mut |_| {}).is_ok();
    let mut terminal_state = None;
    loop {
        let runtime = current_runtime();
        if let Ok(done) = status_job(endpoint, id, &runtime, &mut |_| {}) {
            let state = done.event.get("state").and_then(Value::as_str).unwrap_or("");
            if matches!(state, "SUCCEEDED" | "FAILED" | "CANCELLED" | "TIMED_OUT" | "REJECTED") {
                terminal_state = Some(state.to_owned());
                break;
            }
        }
        if clock.now_ms().saturating_sub(started) >= wait.as_millis() as u64 {
            break;
        }
        sleep(100);
    }
    DeadlineOutcome { cancel_confirmed, terminal_state }
}

/// A fresh request id for one submit.
pub fn new_request_id() -> String {
    uuid::Uuid::new_v4().to_string()
}

/// The broker has no live job, journal entry or receipt under the id.
pub fn is_job_not_found(error: &RkError) -> bool {
    error.code == Some(JOB_NOT_FOUND) || error.message.to_lowercase().contains("job not found")
}

/// Failures that mean "the broker is not answering right now": a dropped connection, an absent or busy
/// endpoint, a draining or half-switched broker. Waiting can fix them; a permission denial cannot.
pub fn is_reconnectable(error: &RkError) -> bool {
    if error.code == Some(ErrorCode::CutoverDrainPending) || error.code == Some(JOB_SUSPENDED) || error.code == Some(ACTIVATION_PENDING) {
        return true;
    }
    let lower = error.message.to_lowercase();
    if lower.contains("[permanent]") {
        return false;
    }
    error.code == Some(BROKER_UNAVAILABLE)
        || error.code == Some(BROKER_BUSY)
        || [
            "runtime cutover drain is pending",
            "runtime activation is pending",
            "closed before typed job response",
            "closed before typed result",
            "client/broker runtime digest mismatch",
            "broker unavailable",
            "rk_data_root_initializing",
            "data_root_unavailable",
            "external_root_unreadable",
            "all pipe instances are busy",
            "broken pipe",
            "connection reset",
        ]
        .iter()
        .any(|needle| lower.contains(needle))
}

/// The failures of one SUBMIT attempt that leave the broker's decision unknown: the request was written and
/// the connection then failed. A drain refusal or a digest mismatch is the broker answering "not admitted".
fn is_transport_failure(error: &RkError) -> bool {
    let lower = error.message.to_lowercase();
    is_reconnectable(error) && !lower.contains("digest mismatch") && !lower.contains("drain is pending") && error.code != Some(ErrorCode::CutoverDrainPending)
}

/// What a SUBMIT that finally failed means once an earlier attempt left the broker's decision unknown: the
/// job may be admitted, so the only safe next step is to look it up by id, never to start the command over.
fn submit_outcome_unknown(error: &RkError) -> bool {
    error.code == Some(cutover::RUNTIME_CHANGED) || error.message.starts_with("RustRight runtime cutover did not finish") || is_reconnectable(error)
}

fn is_result(done: &Completed) -> bool {
    done.event.get("type").and_then(Value::as_str) == Some("RESULT")
}

/// The wire operations [`drive_journaled`] needs. Tests script it; [`submit_and_watch_journaled`] runs it on the endpoint.
pub trait JournalPort {
    /// `SUBMIT` under `id` with the client's own runtime identity. Sets `written` once the request line was sent.
    fn submit(&mut self, id: &str, written: &Cell<bool>) -> RkResult<Completed>;
    /// `WATCH id` with the given runtime identity, tolerating a digest change at a `journal-v1` broker.
    fn watch(&mut self, id: &str, runtime: &RuntimeIdentity) -> RkResult<Completed>;
    /// Whether the last `watch` attached and streamed job events (anything past the HANDSHAKE): the job made
    /// progress, so a reconnect after it gets a fresh budget.
    fn progressed(&self) -> bool {
        false
    }
}

/// Callbacks for the reconnect path.
pub struct ReconnectHooks<'a> {
    /// Called once, with the job id, the first time the broker cannot be reached while the job is held.
    pub on_reconnecting: &'a mut dyn FnMut(&str),
    /// The runtime identity to present on the next `WATCH`: the broker may have switched runtime, so the
    /// manifest is read again before every re-watch. `None` keeps the identity in use.
    pub reload_runtime: &'a mut dyn FnMut() -> Option<RuntimeIdentity>,
}

/// Exponential pause bounded by a deadline.
struct Backoff {
    deadline_ms: u64,
    pause_ms: u64,
    max_pause_ms: u64,
}

impl Backoff {
    fn new(clock: &dyn Clock, reconnect: &Reconnect) -> Self {
        Self { deadline_ms: clock.now_ms().saturating_add(reconnect.wait_ms), pause_ms: reconnect.first_pause_ms, max_pause_ms: reconnect.max_pause_ms }
    }

    fn expired(&self, clock: &dyn Clock) -> bool {
        clock.now_ms() >= self.deadline_ms
    }

    fn pause(&mut self, sleep: &mut dyn FnMut(u64)) {
        sleep(self.pause_ms);
        self.pause_ms = self.pause_ms.saturating_mul(2).min(self.max_pause_ms);
    }
}

fn gave_up(id: &str, wait_ms: u64, last: &RkError) -> RkError {
    RkError::coded(
        BROKER_UNAVAILABLE,
        format!("RustRight broker did not come back within the {}ms reconnect wait; job {id} stays journaled and resumes when it does (rustright attach {id}); last error: {}", wait_ms, last.message),
    )
}

/// Submits under a client-chosen id and follows the job to its result across broker restarts.
///
/// While the client holds `id` (the broker said SUBMITTED, or a SUBMIT was written and its answer lost) it
/// never starts the command over: a restart, a runtime change or a drain only ever leads to `WATCH id`
/// (after reloading the runtime identity), and the error that tells the caller to rerun on the current
/// runtime is never produced. A SUBMIT the broker plainly refused (drain, digest gate) holds nothing.
#[allow(clippy::too_many_arguments)]
pub fn drive_journaled(
    port: &mut dyn JournalPort,
    id: &str,
    runtime: &RuntimeIdentity,
    clock: &dyn Clock,
    explicit_wait: Option<u64>,
    fence_deadline: &dyn Fn() -> Option<u64>,
    in_cutover: &dyn Fn() -> bool,
    reconnect: &Reconnect,
    sleep: &mut dyn FnMut(u64),
    on_waiting: &mut dyn FnMut(&str),
    on_submitted: &mut dyn FnMut(&str, &str),
    hooks: ReconnectHooks<'_>,
) -> RkResult<Completed> {
    let ReconnectHooks { on_reconnecting, reload_runtime } = hooks;
    let written = Cell::new(false);
    // Some attempt wrote the request and then lost the connection: the broker may have admitted it.
    let uncertain = Cell::new(false);
    let submitted = {
        let mut attempt = || {
            written.set(false);
            let outcome = port.submit(id, &written);
            if written.get() && outcome.as_ref().err().is_some_and(is_transport_failure) {
                uncertain.set(true);
            }
            outcome
        };
        cutover::submit_across_cutover_bounded(clock, explicit_wait, fence_deadline, in_cutover, &|| crate::runtime::runtime_changed_since(runtime), &mut *sleep, on_waiting, &mut attempt)
    };
    // `lookup_first`: the SUBMITTED line was never seen, so the first WATCH may find nothing and must resubmit.
    let (job, lookup_first) = match submitted {
        Ok(done) if is_result(&done) => return Ok(done),
        Ok(done) => {
            // A broker without `journal-v1` ignores the supplied id and names the job itself.
            let named = job_id(done.event.get("id").and_then(Value::as_str).unwrap_or(""))?;
            on_submitted(&named, done.event.get("state").and_then(Value::as_str).unwrap_or(""));
            (named, false)
        }
        Err(error) if uncertain.get() && submit_outcome_unknown(&error) => {
            on_submitted(id, "");
            (id.to_string(), true)
        }
        Err(error) => {
            // A deadline or another non-reconnectable read failure can arrive after SUBMIT
            // was written but before SUBMITTED. Keep correlation for cancellation and the
            // gate's lock proof even when this client cannot continue watching the request.
            if written.get() || uncertain.get() {
                on_submitted(id, "");
            }
            return Err(error);
        }
    };

    let mut runtime = runtime.clone();
    let mut resubmit = lookup_first;
    let mut reload = lookup_first;
    let mut announced = false;
    // The budget runs from the first failure of an outage, not from the submit: a job watched for longer
    // than the budget and then drain-stopped still gets the whole wait.
    let mut backoff: Option<Backoff> = None;
    loop {
        if reload {
            if let Some(current) = reload_runtime() {
                runtime = current;
            }
        }
        let failure = match port.watch(&job, &runtime) {
            Ok(done) => return Ok(done),
            Err(error) if resubmit && is_job_not_found(&error) => {
                // The broker never admitted it (the request was lost with the connection): same id, once.
                match port.submit(&job, &Cell::new(false)) {
                    Ok(done) if is_result(&done) => return Ok(done),
                    Ok(_) => {
                        resubmit = false;
                        continue;
                    }
                    Err(error) => error,
                }
            }
            Err(error) => error,
        };
        if !is_reconnectable(&failure) {
            return Err(failure);
        }
        if port.progressed() {
            backoff = None;
        }
        let outage = backoff.get_or_insert_with(|| Backoff::new(clock, reconnect));
        if outage.expired(clock) {
            return Err(gave_up(&job, reconnect.wait_ms, &failure));
        }
        if !announced {
            announced = true;
            on_reconnecting(&job);
        }
        reload = true;
        outage.pause(sleep);
    }
}

/// How far one `WATCH` attempt of an attach got before it ended.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Reached {
    /// The broker was never reached (no connection, or no HANDSHAKE).
    Nothing,
    /// The broker answered with its HANDSHAKE and nothing more.
    Handshake,
    /// Job events streamed: the job made progress, so the next outage gets a fresh budget.
    Progress,
}

/// `rustright attach <id>` that follows the job across broker restarts (E2E L6-10). A bare [`watch_job`] ended with the generic
/// `RustRight broker closed before typed job response` (exit 125) when the broker was stopped for a restart or a cutover, although the broker keeps the
/// job journaled and resumes it: the submitting client already waited and re-watched by id, the attaching one gave up. Every reconnectable failure
/// (the same set the submit path rides out) is now announced once and followed by another `WATCH id` after the backoff, within the reconnect budget;
/// anything else, and the end of the budget, return as before (the budget error names the id and says it stays journaled). Only an attach that has reached the
/// broker once follows it: an attach whose very first attempt finds no broker still fails at once with `RK_BROKER_UNAVAILABLE`, not after the 15 minute budget.
#[allow(clippy::too_many_arguments)]
pub fn watch_across_restarts(
    id: &str,
    runtime: &RuntimeIdentity,
    clock: &dyn Clock,
    reconnect: &Reconnect,
    sleep: &mut dyn FnMut(u64),
    on_reconnecting: &mut dyn FnMut(&str),
    reload_runtime: &mut dyn FnMut() -> Option<RuntimeIdentity>,
    watch: &mut dyn FnMut(&RuntimeIdentity) -> (RkResult<Completed>, Reached),
) -> RkResult<Completed> {
    let mut runtime = runtime.clone();
    let mut backoff: Option<Backoff> = None;
    let mut announced = false;
    let mut reached_before = false;
    loop {
        let (outcome, reached) = watch(&runtime);
        let failure = match outcome {
            Ok(done) => return Ok(done),
            Err(error) => error,
        };
        reached_before |= reached != Reached::Nothing;
        if !is_reconnectable(&failure) || !reached_before {
            return Err(failure);
        }
        if reached == Reached::Progress {
            backoff = None;
        }
        let outage = backoff.get_or_insert_with(|| Backoff::new(clock, reconnect));
        if outage.expired(clock) {
            return Err(gave_up(id, reconnect.wait_ms, &failure));
        }
        if !announced {
            announced = true;
            on_reconnecting(id);
        }
        outage.pause(sleep);
        if let Some(current) = reload_runtime() {
            runtime = current;
        }
    }
}

/// [`JournalPort`] on a broker endpoint.
struct WirePort<'a> {
    endpoint: &'a str,
    message: &'a ManagedAgentRequest,
    on_event: &'a mut dyn FnMut(&Value),
    progressed: bool,
    /// The operation's absolute deadline (GB-52); every submit and watch of this port is bounded by it.
    deadline: Option<std::time::Instant>,
}

impl JournalPort for WirePort<'_> {
    fn submit(&mut self, id: &str, written: &Cell<bool>) -> RkResult<Completed> {
        let (endpoint, message, on_event) = (self.endpoint, self.message, &mut *self.on_event);
        with_operation_deadline(self.deadline, || submit_job_with_id(endpoint, message, Some(id), Some(written), on_event))
    }

    fn watch(&mut self, id: &str, runtime: &RuntimeIdentity) -> RkResult<Completed> {
        let mut progressed = false;
        let on_event = &mut *self.on_event;
        let endpoint = self.endpoint;
        let result = with_operation_deadline(self.deadline, || {
            watch_job(endpoint, id, runtime, &mut |event: &Value| {
                progressed |= event.get("type").and_then(Value::as_str) != Some("HANDSHAKE");
                on_event(event)
            })
        });
        self.progressed = progressed;
        result
    }

    fn progressed(&self) -> bool {
        self.progressed
    }
}

/// Callbacks for [`submit_and_watch`].
pub struct WatchHooks<'a> {
    /// Every event, including HANDSHAKE, JOB_EVENT and the terminal RESULT.
    pub on_event: &'a mut dyn FnMut(&Value),
    /// Called once when a cutover makes the submit wait.
    pub on_waiting: &'a mut dyn FnMut(&str),
    /// Called with the request id once the broker accepted the job (or, when the SUBMITTED line was
    /// lost, as soon as the client starts looking the job up by its own id).
    pub on_submitted: &'a mut dyn FnMut(&str, &str),
}

/// `submitAndWatchManagedAgentJob`: submit across a runtime cutover, then watch by id, riding out
/// broker restarts for the default reconnect budget.
pub fn submit_and_watch(endpoint: &str, message: &ManagedAgentRequest, clock: &dyn Clock, wait_ms: u64, in_cutover: &dyn Fn() -> bool, hooks: WatchHooks<'_>) -> RkResult<Completed> {
    submit_and_watch_journaled(endpoint, message, clock, wait_ms, in_cutover, hooks, &Reconnect::default(), ReconnectHooks { on_reconnecting: &mut |_| {}, reload_runtime: &mut || None })
}

/// [`submit_and_watch`] with an explicit reconnect budget and the reconnect hooks.
#[allow(clippy::too_many_arguments)]
pub fn submit_and_watch_journaled(
    endpoint: &str,
    message: &ManagedAgentRequest,
    clock: &dyn Clock,
    wait_ms: u64,
    in_cutover: &dyn Fn() -> bool,
    hooks: WatchHooks<'_>,
    reconnect: &Reconnect,
    reconnect_hooks: ReconnectHooks<'_>,
) -> RkResult<Completed> {
    submit_and_watch_bounded(endpoint, message, clock, Some(wait_ms), &|| None, in_cutover, hooks, reconnect, reconnect_hooks, None)
}

/// [`submit_and_watch_journaled`] bounded by an absolute operation `deadline` (GB-52): every read of the operation, across reconnects, ends with
/// `RK_OPERATION_DEADLINE` once it has passed. The error is not reconnectable; the caller cancels the job by id ([`cancel_and_await_terminal`]).
#[allow(clippy::too_many_arguments)]
pub fn submit_and_watch_bounded(
    endpoint: &str,
    message: &ManagedAgentRequest,
    clock: &dyn Clock,
    explicit_wait: Option<u64>,
    fence_deadline: &dyn Fn() -> Option<u64>,
    in_cutover: &dyn Fn() -> bool,
    hooks: WatchHooks<'_>,
    reconnect: &Reconnect,
    reconnect_hooks: ReconnectHooks<'_>,
    deadline: Option<std::time::Instant>,
) -> RkResult<Completed> {
    let WatchHooks { on_event, on_waiting, on_submitted } = hooks;
    let id = new_request_id();
    let mut port = WirePort { endpoint, message, on_event, progressed: false, deadline };
    drive_journaled(
        &mut port,
        &id,
        &message.runtime,
        clock,
        explicit_wait,
        fence_deadline,
        in_cutover,
        reconnect,
        &mut |ms| std::thread::sleep(Duration::from_millis(ms)),
        on_waiting,
        on_submitted,
        reconnect_hooks,
    )
}

/// `CANCEL` that outlasts a broker restart: retried with backoff while the broker is unreachable, for
/// the reconnect budget. `current_runtime` is read before every attempt.
#[allow(clippy::too_many_arguments)]
pub fn cancel_job_patiently(
    endpoint: &str,
    id: &str,
    source: Option<CancellationSource>,
    reconnect: &Reconnect,
    clock: &dyn Clock,
    sleep: &mut dyn FnMut(u64),
    current_runtime: &mut dyn FnMut() -> RuntimeIdentity,
    on_event: &mut dyn FnMut(&Value),
) -> RkResult<Completed> {
    let mut backoff = Backoff::new(clock, reconnect);
    loop {
        let runtime = current_runtime();
        match cancel_job(endpoint, id, &runtime, source, on_event) {
            Err(error) if is_reconnectable(&error) && !backoff.expired(clock) => backoff.pause(sleep),
            other => return other,
        }
    }
}

/// `CODE: message` when the error carries a code, else just the message.
pub fn error_code_text(error: &RkError) -> String {
    match error.code {
        Some(code) => format!("{code}: {}", error.message),
        None => error.message.clone(),
    }
}
