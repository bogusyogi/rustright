//! Newline-delimited JSON exchange with a broker endpoint: one request line out, events
//! in, until the caller's `complete` predicate is satisfied, the peer closes, or the
//! deadline passes. Node counterpart: the `net.createConnection` loops in
//! `runtime-cutover-macos.mjs` and `runtime-cutover-windows.mjs`.
//!
//! Connection failure is reported as `RustRight broker unavailable: ...`, the text the
//! service crate's drain proofs recognise as "no broker running". Unix uses a domain socket;
//! Windows uses a named pipe opened as a file (the Windows path is unverified on this host).

use rustright_core::{RkError, RkResult};
use serde_json::Value;
use std::time::Duration;

/// Prefix of a connection failure. Matches `rustright_service::cutover`'s check.
pub const BROKER_UNAVAILABLE: &str = "RustRight broker unavailable:";

/// Sends one request and collects the events the broker answers with.
pub trait BrokerTransport {
    /// Writes `request` as one line to `endpoint`, then reads events until `complete`
    /// returns true for the events so far, the peer closes, or `timeout` elapses.
    fn exchange(&self, endpoint: &str, request: &Value, timeout: Duration, complete: &dyn Fn(&[Value]) -> bool) -> RkResult<Vec<Value>>;

    /// Refuses before sending unless this exact pipe connection belongs to the expected process identity.
    #[cfg(windows)]
    fn exchange_verified(&self, _endpoint: &str, _request: &Value, _timeout: Duration, _complete: &dyn Fn(&[Value]) -> bool, _pid: u32, _creation_ticks: u64) -> RkResult<Vec<Value>> {
        Err(RkError::new("transport cannot verify the connected broker process"))
    }
}

/// Unix domain socket transport on POSIX; named-pipe transport on Windows.
#[derive(Debug, Default, Clone, Copy)]
pub struct SocketTransport;

#[cfg(unix)]
impl BrokerTransport for SocketTransport {
    fn exchange(&self, endpoint: &str, request: &Value, timeout: Duration, complete: &dyn Fn(&[Value]) -> bool) -> RkResult<Vec<Value>> {
        use std::io::{BufRead, BufReader, Write};
        use std::os::unix::net::UnixStream;
        use std::time::Instant;

        let deadline = Instant::now() + timeout;
        let mut stream = UnixStream::connect(endpoint).map_err(|error| RkError::new(format!("{BROKER_UNAVAILABLE} connect {error}")))?;
        // One read timeout for the whole exchange (the deadline check below bounds every read), set before the request is written: on macOS
        // setting a socket option on a stream whose peer has already answered and closed fails with EINVAL (run df48167d on the Mac, 2026-10-30).
        stream.set_read_timeout(Some(timeout)).map_err(|error| RkError::new(error.to_string()))?;
        let mut line = serde_json::to_string(request).map_err(|error| RkError::new(error.to_string()))?;
        line.push('\n');
        stream.write_all(line.as_bytes()).map_err(|error| RkError::new(format!("{BROKER_UNAVAILABLE} write {error}")))?;
        let mut reader = BufReader::new(stream);
        let mut events = Vec::new();
        loop {
            if deadline.checked_duration_since(Instant::now()).is_none_or(|left| left.is_zero()) {
                return Err(RkError::new("broker exchange timed out"));
            }
            let mut text = String::new();
            match reader.read_line(&mut text) {
                Ok(0) => break,
                Ok(_) => {
                    let event: Value = serde_json::from_str(text.trim_end()).map_err(|error| RkError::new(format!("broker sent malformed JSON: {error}")))?;
                    events.push(event);
                    if complete(&events) {
                        break;
                    }
                }
                Err(error) if matches!(error.kind(), std::io::ErrorKind::WouldBlock | std::io::ErrorKind::TimedOut) => {
                    return Err(RkError::new("broker exchange timed out"));
                }
                Err(error) => return Err(RkError::new(error.to_string())),
            }
        }
        Ok(events)
    }
}

/// Windows named-pipe transport, the same exchange as the socket transport. UNVERIFIED on
/// Windows: written against std only and not compiled on the macOS build host. std gives a
/// pipe no read timeout, so reads run on a helper thread and the caller waits on a channel
/// bounded by the deadline. A read that outlives its exchange ends when the broker closes the pipe.
#[cfg(windows)]
impl BrokerTransport for SocketTransport {
    fn exchange(&self, endpoint: &str, request: &Value, timeout: Duration, complete: &dyn Fn(&[Value]) -> bool) -> RkResult<Vec<Value>> {
        exchange_windows(endpoint, request, timeout, complete, None)
    }

    fn exchange_verified(&self, endpoint: &str, request: &Value, timeout: Duration, complete: &dyn Fn(&[Value]) -> bool, pid: u32, creation_ticks: u64) -> RkResult<Vec<Value>> {
        exchange_windows(endpoint, request, timeout, complete, Some((pid, creation_ticks)))
    }
}

#[cfg(windows)]
fn exchange_windows(endpoint: &str, request: &Value, timeout: Duration, complete: &dyn Fn(&[Value]) -> bool, expected: Option<(u32, u64)>) -> RkResult<Vec<Value>> {
    use std::fs::OpenOptions;
    use std::io::{BufRead, BufReader, Write};
    use std::sync::mpsc::{channel, RecvTimeoutError};
    use std::time::Instant;

    let deadline = Instant::now() + timeout;
    let mut pipe = OpenOptions::new().read(true).write(true).open(endpoint).map_err(|error| RkError::new(format!("{BROKER_UNAVAILABLE} connect {error}")))?;
    // Verify the peer on this pipe before writing any request; do not reconnect after checking it.
    let _verified_server = if let Some((expected_pid, creation_ticks)) = expected {
        use std::os::windows::io::AsRawHandle;
        use windows_sys::Win32::System::Pipes::GetNamedPipeServerProcessId;
        let mut pid = 0u32;
        // SAFETY: pipe is a live named-pipe handle and pid points to a writable u32.
        if unsafe { GetNamedPipeServerProcessId(pipe.as_raw_handle().cast(), &mut pid) } == 0 {
            return Err(RkError::new(format!("cannot verify broker pipe server: {}", std::io::Error::last_os_error())));
        }
        if pid != expected_pid {
            return Err(RkError::new("broker pipe belongs to a different process"));
        }
        Some(rustright_process::ProcessHandle::open_verified(pid, creation_ticks).map_err(|error| RkError::new(format!("cannot verify broker pipe process identity: {error}")))?)
    } else {
        None
    };
    let mut line = serde_json::to_string(request).map_err(|error| RkError::new(error.to_string()))?;
    line.push('\n');
    pipe.write_all(line.as_bytes()).map_err(|error| RkError::new(format!("{BROKER_UNAVAILABLE} write {error}")))?;
    pipe.flush().map_err(|error| RkError::new(format!("{BROKER_UNAVAILABLE} write {error}")))?;
    let reader_side = pipe.try_clone().map_err(|error| RkError::new(error.to_string()))?;
    let (sender, receiver) = channel::<Option<String>>();
    std::thread::spawn(move || {
        let mut reader = BufReader::new(reader_side);
        loop {
            let mut text = String::new();
            match reader.read_line(&mut text) {
                Ok(0) | Err(_) => {
                    let _ = sender.send(None);
                    break;
                }
                Ok(_) => {
                    if sender.send(Some(text)).is_err() {
                        break;
                    }
                }
            }
        }
    });
    let mut events = Vec::new();
    loop {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            return Err(RkError::new("broker exchange timed out"));
        }
        match receiver.recv_timeout(left) {
            Ok(Some(text)) => {
                let event: Value = serde_json::from_str(text.trim_end()).map_err(|error| RkError::new(format!("broker sent malformed JSON: {error}")))?;
                events.push(event);
                if complete(&events) {
                    return Ok(events);
                }
            }
            Ok(None) | Err(RecvTimeoutError::Disconnected) => return Ok(events),
            Err(RecvTimeoutError::Timeout) => return Err(RkError::new("broker exchange timed out")),
        }
    }
}

#[cfg(not(any(unix, windows)))]
impl BrokerTransport for SocketTransport {
    fn exchange(&self, _endpoint: &str, _request: &Value, _timeout: Duration, _complete: &dyn Fn(&[Value]) -> bool) -> RkResult<Vec<Value>> {
        Err(RkError::new("broker transport is not available on this platform"))
    }
}

/// Whether something accepts a connection on `endpoint` right now. Node's listener probe
/// after a stop: a successful connect means the broker still listens.
#[cfg(unix)]
pub fn listener_open(endpoint: &str) -> bool {
    std::os::unix::net::UnixStream::connect(endpoint).is_ok()
}

/// Named-pipe variant: opening the pipe as a file succeeds when a server holds it. ERROR_PIPE_BUSY
/// (231) also means a server holds the pipe, with every instance connected, so it counts as open.
/// Any other failure is treated as closed.
#[cfg(windows)]
pub fn listener_open(endpoint: &str) -> bool {
    match std::fs::OpenOptions::new().read(true).write(true).open(endpoint) {
        Ok(_) => true,
        Err(error) => error.raw_os_error() == Some(ERROR_PIPE_BUSY),
    }
}

/// Windows ERROR_PIPE_BUSY.
#[cfg(windows)]
const ERROR_PIPE_BUSY: i32 = 231;

#[cfg(not(any(unix, windows)))]
pub fn listener_open(_endpoint: &str) -> bool {
    false
}

#[cfg(all(test, windows))]
mod verified_pipe_tests {
    use super::{BrokerTransport, SocketTransport};
    use std::io::{BufRead, BufReader, Write};
    use std::os::windows::io::FromRawHandle;
    use std::time::Duration;
    use windows_sys::Win32::Foundation::FILETIME;
    use windows_sys::Win32::Storage::FileSystem::PIPE_ACCESS_DUPLEX;
    use windows_sys::Win32::System::Pipes::{ConnectNamedPipe, CreateNamedPipeW, PIPE_READMODE_BYTE, PIPE_TYPE_BYTE, PIPE_WAIT};
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, GetProcessTimes};

    fn creation_ticks() -> u64 {
        let zero = FILETIME { dwLowDateTime: 0, dwHighDateTime: 0 };
        let (mut creation, mut exit, mut kernel, mut user) = (zero, zero, zero, zero);
        // SAFETY: the pseudo-handle refers to this process and the output pointers are valid.
        assert_ne!(unsafe { GetProcessTimes(GetCurrentProcess(), &mut creation, &mut exit, &mut kernel, &mut user) }, 0);
        (u64::from(creation.dwHighDateTime) << 32) | u64::from(creation.dwLowDateTime)
    }

    fn server() -> (String, std::thread::JoinHandle<bool>) {
        let name = format!(r"\\.\pipe\rustright-verified-{}", uuid::Uuid::new_v4());
        let wide: Vec<u16> = name.encode_utf16().chain(std::iter::once(0)).collect();
        // SAFETY: wide is NUL-terminated and the optional security attributes are absent.
        let raw = unsafe { CreateNamedPipeW(wide.as_ptr(), PIPE_ACCESS_DUPLEX, PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT, 1, 4096, 4096, 0, std::ptr::null()) };
        assert_ne!(raw, windows_sys::Win32::Foundation::INVALID_HANDLE_VALUE);
        // SAFETY: successful CreateNamedPipeW returned a newly owned handle.
        let file = unsafe { std::fs::File::from_raw_handle(raw.cast()) };
        let join = std::thread::spawn(move || {
            use std::os::windows::io::AsRawHandle;
            // A client may connect between CreateNamedPipeW and ConnectNamedPipe; ERROR_PIPE_CONNECTED is success.
            let result = unsafe { ConnectNamedPipe(file.as_raw_handle().cast(), std::ptr::null_mut()) };
            if result == 0 {
                let error = std::io::Error::last_os_error().raw_os_error();
                if error == Some(232) {
                    return false;
                }
                assert_eq!(error, Some(535));
            }
            let mut reader = BufReader::new(file);
            let mut line = String::new();
            if reader.read_line(&mut line).unwrap_or(0) == 0 {
                return false;
            }
            reader.get_mut().write_all(b"{\"type\":\"OK\"}\n").unwrap();
            true
        });
        (name, join)
    }

    #[test]
    fn verified_exchange_checks_the_connected_server_before_writing() {
        let pid = std::process::id();
        let ticks = creation_ticks();
        let (name, peer) = server();
        let result = SocketTransport.exchange_verified(&name, &serde_json::json!({"type":"SHUTDOWN"}), Duration::from_secs(5), &|events| !events.is_empty(), pid, ticks + 1);
        assert!(result.is_err());
        assert!(!peer.join().unwrap(), "no request may reach a mismatched process");
        let (name, peer) = server();
        let result = SocketTransport.exchange_verified(&name, &serde_json::json!({"type":"HEALTH"}), Duration::from_secs(5), &|events| !events.is_empty(), pid, ticks).unwrap();
        assert_eq!(result[0]["type"], "OK");
        assert!(peer.join().unwrap());
    }
}
