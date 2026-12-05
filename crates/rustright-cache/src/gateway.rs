//! Gateway boundary: the seams the cache state machine uses to talk to the
//! sccache gateway process, its endpoint, the tool verifier, and the clock for
//! retry sleeps. The std-based defaults here are the production
//! implementations until `rustright-process` is wired in.

use rustright_core::RkError;
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::time::Duration;

/// Where clients reach the gateway. Windows uses loopback TCP; other
/// platforms use a Unix socket inside the managed temporary root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Endpoint {
    Tcp { port: u16 },
    Pipe { path: PathBuf },
}

impl Endpoint {
    /// Human-readable endpoint used in receipts (`127.0.0.1:4227` or a path).
    pub fn display(&self) -> String {
        match self {
            Self::Tcp { port } => format!("127.0.0.1:{port}"),
            Self::Pipe { path } => path.display().to_string(),
        }
    }

    /// Environment variables that point a compiler client at this endpoint.
    pub fn environment(&self) -> BTreeMap<String, String> {
        match self {
            Self::Pipe { path } => BTreeMap::from([("SCCACHE_SERVER_UDS".to_string(), path.display().to_string())]),
            Self::Tcp { port } => BTreeMap::from([("SCCACHE_SERVER_PORT".to_string(), port.to_string())]),
        }
    }
}

/// A gateway process owned by the broker.
pub trait GatewayProcess: Send {
    /// PID of the broker-owned child.
    fn owner_pid(&self) -> u32;
    /// PID of the gateway itself; defaults to the owner PID.
    fn gateway_pid(&self) -> u32 {
        self.owner_pid()
    }
    /// True only while the process is not known to have exited. Liveness is
    /// the sole evidence of death used by recovery.
    fn is_alive(&mut self) -> bool;
    /// Best-effort termination. Errors are swallowed by the caller.
    fn terminate(&mut self);
    /// Typed resource measurement; telemetry only, never a health signal.
    fn resource_usage(&self) -> Value {
        json!({ "status": "UNAVAILABLE", "reason": "resource-measurement-unsupported" })
    }
}

/// Starts gateway processes.
pub trait GatewayLauncher: Send {
    fn spawn(&mut self, tool: &str, environment: &BTreeMap<String, String>, timeout_ms: u64) -> Result<Box<dyn GatewayProcess>, RkError>;
}

/// Failure of a single probe. `code` is an error code (for example
/// `ETIMEDOUT`, `ENOENT`, `RK_SCCACHE_STORAGE_MISMATCH`) when known.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProbeError {
    pub code: Option<String>,
    pub message: String,
}

impl ProbeError {
    pub fn new(code: Option<&str>, message: impl Into<String>) -> Self {
        Self { code: code.map(str::to_string), message: message.into() }
    }
    /// Stable cause string: the code if present, else the message.
    pub fn cause(&self) -> String {
        self.code.clone().unwrap_or_else(|| self.message.clone())
    }
}

/// Connects to the endpoint and queries gateway statistics.
pub trait GatewayProbe: Send {
    fn connect(&mut self, endpoint: &Endpoint, timeout_ms: u64) -> Result<(), ProbeError>;
    /// Raw `--show-stats --stats-format=json` output, bounded by the probe.
    fn stats(&mut self, tool: &str, environment: &BTreeMap<String, String>, timeout_ms: u64) -> Result<String, ProbeError>;
}

/// Verifies that the registered sccache executable is still the pinned one.
/// Returns the verified path.
pub trait ToolVerifier: Send {
    fn verify(&mut self) -> Result<String, RkError>;
}

/// Sleep between retry attempts. Tests implement this by advancing a
/// `ManualClock`, so no test waits in real time.
pub trait Sleeper: Send {
    fn sleep_ms(&mut self, ms: u64);
}

/// Real sleep using the thread scheduler.
#[derive(Debug, Default, Clone, Copy)]
pub struct ThreadSleeper;

impl Sleeper for ThreadSleeper {
    fn sleep_ms(&mut self, ms: u64) {
        std::thread::sleep(Duration::from_millis(ms));
    }
}

/// Std-based probe. Both the TCP and the Unix-socket connect honour the timeout: a gateway
/// whose accept queue is full or whose loop is wedged must never park the caller forever
/// (production symptom S1/S2: a connect with no deadline held the cache for 40+ minutes).
#[derive(Debug, Default, Clone, Copy)]
pub struct StdGatewayProbe;

impl GatewayProbe for StdGatewayProbe {
    fn connect(&mut self, endpoint: &Endpoint, timeout_ms: u64) -> Result<(), ProbeError> {
        match endpoint {
            Endpoint::Tcp { port } => {
                let addr = std::net::SocketAddr::from(([127, 0, 0, 1], *port));
                std::net::TcpStream::connect_timeout(&addr, Duration::from_millis(timeout_ms.max(1))).map(drop).map_err(|e| ProbeError::new(Some(io_code(&e)), e.to_string()))
            }
            #[cfg(unix)]
            Endpoint::Pipe { path } => connect_unix_bounded(path, Duration::from_millis(timeout_ms.max(1))).map_err(|e| ProbeError::new(Some(io_code(&e)), e.to_string())),
            #[cfg(not(unix))]
            Endpoint::Pipe { .. } => Err(ProbeError::new(Some("ENOTSUP"), "unix socket endpoints are unsupported on this platform")),
        }
    }

    /// GB-71: `sccache --show-stats` runs as an owned tree with its stdout drained continuously into a capped buffer, under one deadline covering the
    /// root, its descendants and the pipe. A descendant that keeps the pipe after the root exited, an oversized stream and a hung root are each one bounded
    /// error with the tree stopped; no reader is joined after the deadline, so the cache lock this runs under is never held past it.
    fn stats(&mut self, tool: &str, environment: &BTreeMap<String, String>, timeout_ms: u64) -> Result<String, ProbeError> {
        use rustright_process::probe::{run_probe, ProbeFailure};
        let output =
            run_probe(tool, &["--show-stats", "--stats-format=json"], Some(environment), None, Duration::from_millis(timeout_ms.max(1)), MAX_STATS_BYTES).map_err(|failure| match failure {
                ProbeFailure::Spawn(why) => ProbeError::new(Some("ENOENT"), why),
                ProbeFailure::Timeout { .. } => ProbeError::new(Some("ETIMEDOUT"), "sccache stats timed out"),
                ProbeFailure::Overflow { .. } => ProbeError::new(Some("ERR_CHILD_PROCESS_STDIO_MAXBUFFER"), "stats output too large"),
                ProbeFailure::Held { .. } => ProbeError::new(Some("ETIMEDOUT"), "sccache stats left a descendant holding its output; the tree was stopped"),
                ProbeFailure::Wait(why) => ProbeError::new(Some("EIO"), why),
            })?;
        if output.code == 0 {
            Ok(String::from_utf8_lossy(&output.stdout).into_owned())
        } else {
            Err(ProbeError::new(Some("EXIT"), format!("sccache exited with code {}", output.code)))
        }
    }
}

/// Connects to a Unix socket without ever blocking past `timeout`. The socket is non-blocking, so a
/// full accept queue answers `EAGAIN` (or refuses) at once instead of parking the thread; the call
/// retries until the deadline.
#[cfg(unix)]
fn connect_unix_bounded(path: &Path, timeout: Duration) -> std::io::Result<()> {
    use std::os::unix::ffi::OsStrExt;
    struct Fd(libc::c_int);
    impl Drop for Fd {
        fn drop(&mut self) {
            // SAFETY: the descriptor is owned by this guard and closed exactly once.
            unsafe { libc::close(self.0) };
        }
    }
    let bytes = path.as_os_str().as_bytes();
    // SAFETY: an all-zero `sockaddr_un` is a valid value; the fields are filled in below.
    let mut address: libc::sockaddr_un = unsafe { std::mem::zeroed() };
    if bytes.len() >= address.sun_path.len() || bytes.contains(&0) {
        return Err(std::io::Error::new(std::io::ErrorKind::InvalidInput, "unix socket path is too long or contains NUL"));
    }
    address.sun_family = libc::AF_UNIX as libc::sa_family_t;
    for (slot, byte) in address.sun_path.iter_mut().zip(bytes) {
        *slot = *byte as libc::c_char;
    }
    // SAFETY: plain syscalls on a descriptor created here; every return value is checked.
    let fd = unsafe { libc::socket(libc::AF_UNIX, libc::SOCK_STREAM, 0) };
    if fd < 0 {
        return Err(std::io::Error::last_os_error());
    }
    let fd = Fd(fd);
    // SAFETY: as above.
    unsafe {
        let flags = libc::fcntl(fd.0, libc::F_GETFL);
        if flags < 0 || libc::fcntl(fd.0, libc::F_SETFL, flags | libc::O_NONBLOCK) < 0 {
            return Err(std::io::Error::last_os_error());
        }
        libc::fcntl(fd.0, libc::F_SETFD, libc::FD_CLOEXEC);
    }
    let deadline = std::time::Instant::now() + timeout;
    loop {
        // SAFETY: `address` is a fully initialised `sockaddr_un` and the length is its size.
        let rc = unsafe { libc::connect(fd.0, std::ptr::addr_of!(address).cast::<libc::sockaddr>(), std::mem::size_of::<libc::sockaddr_un>() as libc::socklen_t) };
        if rc == 0 {
            return Ok(());
        }
        let error = std::io::Error::last_os_error();
        match error.raw_os_error() {
            Some(libc::EINTR) => continue,
            Some(libc::EISCONN) => return Ok(()),
            Some(libc::EAGAIN) | Some(libc::EALREADY) | Some(libc::EINPROGRESS) => {
                let now = std::time::Instant::now();
                if now >= deadline {
                    return Err(std::io::Error::new(std::io::ErrorKind::TimedOut, "unix socket connect timed out"));
                }
                std::thread::sleep(Duration::from_millis(5).min(deadline - now));
            }
            _ => return Err(error),
        }
    }
}

/// Maximum stats payload accepted from the gateway.
pub const MAX_STATS_BYTES: usize = 256 * 1024;

/// Verifier that checks an on-disk path exists and reports it unchanged.
/// Production callers should replace this with the registry digest check.
#[derive(Debug, Clone)]
pub struct PathToolVerifier {
    pub path: PathBuf,
}

impl ToolVerifier for PathToolVerifier {
    fn verify(&mut self) -> Result<String, RkError> {
        if Path::new(&self.path).is_file() {
            Ok(self.path.display().to_string())
        } else {
            Err(RkError::new(format!("ENOENT: {}", self.path.display())))
        }
    }
}

fn io_code(error: &std::io::Error) -> &'static str {
    match error.kind() {
        std::io::ErrorKind::NotFound => "ENOENT",
        std::io::ErrorKind::PermissionDenied => "EACCES",
        std::io::ErrorKind::TimedOut => "ETIMEDOUT",
        std::io::ErrorKind::ConnectionRefused => "ECONNREFUSED",
        _ => "EIO",
    }
}
