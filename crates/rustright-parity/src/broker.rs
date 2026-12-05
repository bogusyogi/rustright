//! Start, stop and kill a broker under test inside a lab.
//!
//! Startup waits (bounded) for the `LISTENING` line, then learns the broker's
//! runtime identity from the HANDSHAKE and polls `STATUS runtime-health-probe`
//! until `READY`. Stdout and stderr go to lab log files. A broker that is still
//! running when its [`BrokerUnderTest`] is dropped is killed, so a failed
//! scenario cannot leak one.

use crate::client::{await_ready, connect, send_line, Client, Lines};
use crate::lab::Lab;
use rustright_config::{load_broker_config, BrokerConfig};
use rustright_core::{RkError, RkResult};
use rustright_protocol::{BrokerRequest, JobIdRequest, RuntimeIdentity, BUILD_CONTROL_PROTOCOL, SOURCE_RUNTIME_IDENTITY};
use serde_json::Value;
use std::fs::{self, File};
use std::io::{BufRead, BufReader, Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, ExitStatus, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::thread;
use std::time::{Duration, Instant};

/// How long startup may take: `LISTENING`, then the HANDSHAKE, then `READY`.
/// Service creation verifies every tool digest and starts the lab sccache
/// gateway, which takes well over 30 s on a loaded host; override with
/// `RUSTRIGHT_PARITY_STARTUP_SECS`.
pub const STARTUP_TIMEOUT: Duration = Duration::from_secs(180);

/// [`STARTUP_TIMEOUT`], or `RUSTRIGHT_PARITY_STARTUP_SECS` when set to a positive integer.
pub fn startup_timeout() -> Duration {
    std::env::var("RUSTRIGHT_PARITY_STARTUP_SECS").ok().and_then(|value| value.parse::<u64>().ok()).filter(|secs| *secs > 0).map_or(STARTUP_TIMEOUT, Duration::from_secs)
}
/// How long a broker has to exit after SIGTERM before it is killed.
pub const STOP_GRACE: Duration = Duration::from_secs(15);
const POLL: Duration = Duration::from_millis(100);
const LOG_TAIL_BYTES: u64 = 4 * 1024;

/// Which broker to run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum BrokerKind {
    /// The built `rustright-broker` binary.
    Rust { binary: PathBuf },
}

impl BrokerKind {
    /// The `rustright-broker` binary beside the running executable.
    pub fn rust_sibling() -> RkResult<Self> {
        let exe = std::env::current_exe().map_err(|error| RkError::new(format!("cannot locate this binary: {error}")))?;
        let dir = exe.parent().ok_or_else(|| RkError::new("this binary has no parent directory"))?;
        Ok(Self::Rust { binary: dir.join(format!("rustright-broker{}", std::env::consts::EXE_SUFFIX)) })
    }

    /// `"rust"`, as used in log names and reports.
    pub fn label(&self) -> &'static str {
        match self {
            Self::Rust { .. } => "rust",
        }
    }

    /// The runtime manifest the broker reads its identity from: beside the binary. Absent in a source checkout.
    fn manifest_path(&self) -> Option<PathBuf> {
        match self {
            Self::Rust { binary } => binary.parent().map(|dir| dir.join("runtime-manifest.json")),
        }
    }

    fn command(&self, config_path: &Path) -> RkResult<Command> {
        match self {
            Self::Rust { binary } => {
                if !binary.is_file() {
                    return Err(RkError::new(format!("rustright-broker not found: {}", binary.display())));
                }
                let mut command = Command::new(binary);
                command.arg(config_path);
                rustright_core::spawn::windowless(&mut command);
                Ok(command)
            }
        }
    }
}

/// A running broker. See the module docs for its lifecycle.
#[derive(Debug)]
pub struct BrokerUnderTest {
    label: &'static str,
    child: Option<Child>,
    pid: u32,
    endpoint: String,
    runtime: Option<RuntimeIdentity>,
    stdout_log: PathBuf,
    stderr_log: PathBuf,
    gate_root: PathBuf,
}

impl BrokerUnderTest {
    /// Starts `kind` on the lab config at `config_path`.
    ///
    /// Refuses unless the config's external root, control root and endpoint are
    /// the lab's own, so a broker can never be pointed at live roots. Waits up to
    /// [`STARTUP_TIMEOUT`] for `LISTENING`, the HANDSHAKE and `READY`. On any
    /// failure the child is killed and the error includes the stderr tail.
    pub fn start(kind: BrokerKind, lab: &Lab, config_path: &Path) -> RkResult<BrokerUnderTest> {
        Self::start_with_env(kind, lab, config_path, &[])
    }

    /// [`Self::start`] with extra variables in the broker's own environment, such as the `HOME` (macOS) or `USERPROFILE` (Windows) a
    /// scenario points at a fixture profile (GB-114: a personal git configuration must not reach a job).
    pub fn start_with_env(kind: BrokerKind, lab: &Lab, config_path: &Path, env: &[(&str, &Path)]) -> RkResult<BrokerUnderTest> {
        let config = load_broker_config(config_path)?;
        check_lab_roots(&config, lab)?;
        let endpoint = lab_endpoint(&config)?;
        let label = kind.label();

        // Create the log files before spawning, so a log failure never leaves a running broker.
        let sequence = LOG_SEQUENCE.fetch_add(1, Ordering::Relaxed);
        let stdout_log = lab.logs_dir().join(format!("{label}-{}-{sequence}.stdout.log", std::process::id()));
        let stderr_log = lab.logs_dir().join(format!("{label}-{}-{sequence}.stderr.log", std::process::id()));
        let stdout_file = create_log(&stdout_log)?;
        let stderr_file = create_log(&stderr_log)?;

        let mut command = kind.command(config_path)?;
        command.current_dir(lab.run_dir()).stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped());
        for (name, value) in env {
            command.env(name, value);
        }
        let mut child = command.spawn().map_err(|error| RkError::new(format!("cannot start the {label} broker: {error}")))?;
        let pid = child.id();
        register_broker_pid(pid);
        let (Some(stdout), Some(stderr)) = (child.stdout.take(), child.stderr.take()) else {
            let _ = child.kill();
            return Err(RkError::new("broker stdio was not piped"));
        };
        let (listening_tx, listening_rx) = mpsc::channel::<Value>();
        pump(stdout, stdout_file, Some(listening_tx));
        pump(stderr, stderr_file, None);

        let mut broker = BrokerUnderTest { label, child: Some(child), pid, endpoint: endpoint.clone(), runtime: None, stdout_log, stderr_log, gate_root: PathBuf::from(config.broker.gate_root()) };
        let deadline = Instant::now() + startup_timeout();
        broker.await_listening(&listening_rx, deadline)?;
        let identity = probe_identity(&endpoint, &probe_candidates(&kind), deadline).map_err(|error| broker.failure(&error.message))?;
        await_ready(&endpoint, &identity, deadline).map_err(|error| broker.failure(&error.message))?;
        broker.runtime = Some(identity);
        Ok(broker)
    }

    fn await_listening(&mut self, rx: &Receiver<Value>, deadline: Instant) -> RkResult<()> {
        loop {
            if let Some(status) = self.try_exit()? {
                return Err(self.failure(&format!("exited before LISTENING ({status})")));
            }
            let wait = deadline.saturating_duration_since(Instant::now()).min(POLL);
            match rx.recv_timeout(wait) {
                Ok(event) => {
                    let listened = event.get("endpoint").and_then(Value::as_str);
                    if listened != Some(self.endpoint.as_str()) {
                        return Err(self.failure(&format!("LISTENING named {listened:?}, expected {}", self.endpoint)));
                    }
                    return Ok(());
                }
                Err(RecvTimeoutError::Timeout) => {
                    if Instant::now() >= deadline {
                        return Err(self.failure("no LISTENING line within the startup timeout"));
                    }
                }
                Err(RecvTimeoutError::Disconnected) => {
                    return Err(self.failure("stdout closed before LISTENING"));
                }
            }
        }
    }

    /// `"rust"`.
    pub fn label(&self) -> &'static str {
        self.label
    }
    pub fn pid(&self) -> u32 {
        self.pid
    }
    /// The socket path (Unix) or pipe name (Windows) this broker listens on.
    pub fn endpoint(&self) -> &str {
        &self.endpoint
    }
    /// The broker's runtime identity, from its HANDSHAKE. Set once `start` succeeds.
    pub fn runtime_identity(&self) -> &RuntimeIdentity {
        self.runtime.as_ref().expect("runtime identity is set once start succeeds")
    }
    pub fn stdout_log(&self) -> &Path {
        &self.stdout_log
    }
    pub fn stderr_log(&self) -> &Path {
        &self.stderr_log
    }

    /// A client for this broker, speaking with its runtime identity.
    pub fn client(&self) -> Client {
        Client::new(self.endpoint.clone(), self.runtime_identity().clone()).with_gate_fixture(self.gate_root.clone())
    }

    /// The exit status if the broker has exited, without blocking. `None` while it runs.
    pub fn try_exit_status(&mut self) -> RkResult<Option<ExitStatus>> {
        self.try_exit()
    }

    /// Asks the broker to stop with SIGTERM, waits up to [`STOP_GRACE`], then kills it.
    ///
    /// Windows has no graceful signal for a console-less broker, so there the whole process tree
    /// (broker, sccache gateway, any build children) is terminated at once, as Task Scheduler
    /// would stop the live broker, and the stop counts as clean (status 0) because the forced
    /// exit code carries no information.
    pub fn stop(mut self) -> RkResult<ExitStatus> {
        let mut child = self.take_child()?;
        if cfg!(windows) {
            if let Some(status) = child.try_wait().map_err(process_error)? {
                return Ok(status);
            }
            kill_tree(&child);
            let _ = child.kill();
            child.wait().map_err(process_error)?;
            return Ok(forced_stop_status());
        }
        terminate(&child);
        match wait_for(&mut child, STOP_GRACE)? {
            Some(status) => Ok(status),
            None => {
                let _ = child.kill();
                child.wait().map_err(process_error)
            }
        }
    }

    /// Kills the broker with SIGKILL and waits for it to exit. Use for crash scenarios.
    pub fn kill(mut self) -> RkResult<ExitStatus> {
        let mut child = self.take_child()?;
        let _ = child.kill();
        child.wait().map_err(process_error)
    }

    fn take_child(&mut self) -> RkResult<Child> {
        self.child.take().ok_or_else(|| RkError::new("broker is no longer running"))
    }

    fn try_exit(&mut self) -> RkResult<Option<ExitStatus>> {
        match self.child.as_mut() {
            Some(child) => child.try_wait().map_err(process_error),
            None => Err(RkError::new("broker is no longer running")),
        }
    }

    /// An error that carries the broker's identity and the tail of its stderr log.
    fn failure(&self, message: &str) -> RkError {
        RkError::new(format!("{} broker (pid {}): {message}; stderr tail: {}", self.label, self.pid, tail(&self.stderr_log)))
    }
}

impl Drop for BrokerUnderTest {
    fn drop(&mut self) {
        if let Some(mut child) = self.child.take() {
            if matches!(child.try_wait(), Ok(None)) {
                kill_tree(&child);
                let _ = child.kill();
            }
            let _ = child.wait();
        }
    }
}

/// The runtime identities a probe may try, most specific first: the broker's
/// runtime manifest when the layout has one, then the source identity.
fn probe_candidates(kind: &BrokerKind) -> Vec<RuntimeIdentity> {
    let mut candidates = Vec::new();
    let manifest = kind.manifest_path().and_then(|path| fs::read_to_string(path).ok()).and_then(|text| serde_json::from_str::<RuntimeIdentity>(&text).ok());
    candidates.extend(manifest);
    candidates.push(SOURCE_RUNTIME_IDENTITY.clone());
    candidates
}

/// Learns a broker's identity from the HANDSHAKE it sends first. Candidates are
/// tried in turn until one gets a HANDSHAKE, because a broker may send HANDSHAKE
/// only for a matching identity. Retries until the deadline.
fn probe_identity(endpoint: &str, candidates: &[RuntimeIdentity], deadline: Instant) -> RkResult<RuntimeIdentity> {
    loop {
        let mut last = String::from("no candidate identity was accepted");
        for candidate in candidates {
            let probe = BrokerRequest::Status(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: candidate.clone(), id: "runtime-health-probe".to_string() });
            match handshake_once(endpoint, &probe, deadline) {
                Ok(identity) => return Ok(identity),
                Err(error) => last = error.message,
            }
        }
        if Instant::now() >= deadline {
            return Err(RkError::new(format!("no HANDSHAKE before the startup timeout: {last}")));
        }
        thread::sleep(POLL);
    }
}

fn handshake_once(endpoint: &str, request: &BrokerRequest, deadline: Instant) -> RkResult<RuntimeIdentity> {
    let mut conn = connect(endpoint)?;
    send_line(&mut conn, request)?;
    let mut lines = Lines::new(conn, deadline);
    let first = lines.next_event()?;
    if first.get("type").and_then(Value::as_str) != Some("HANDSHAKE") {
        return Err(RkError::new("broker's first response was not HANDSHAKE"));
    }
    serde_json::from_value(first.get("runtime").cloned().unwrap_or(Value::Null)).map_err(|_| RkError::new("broker HANDSHAKE carried no valid runtime identity"))
}

static LOG_SEQUENCE: AtomicU64 = AtomicU64::new(0);

fn process_error(error: std::io::Error) -> RkError {
    RkError::new(format!("broker process: {error}"))
}

fn create_log(path: &Path) -> RkResult<File> {
    File::create(path).map_err(|error| RkError::new(format!("cannot create {}: {error}", path.display())))
}

/// Forwards every line of `reader` to `log`. The LISTENING event also goes to
/// `listening`. The reader is drained until EOF, so the broker never blocks on a
/// full pipe. The thread ends when the broker closes its end.
fn pump<R: Read + Send + 'static>(reader: R, mut log: File, listening: Option<Sender<Value>>) {
    thread::spawn(move || {
        for line in BufReader::new(reader).lines() {
            let Ok(line) = line else { break };
            let _ = writeln!(log, "{line}");
            let _ = log.flush();
            if let Some(tx) = &listening {
                if let Ok(event) = serde_json::from_str::<Value>(&line) {
                    if event.get("type").and_then(Value::as_str) == Some("LISTENING") {
                        let _ = tx.send(event);
                    }
                }
            }
        }
    });
}

fn check_lab_roots(config: &BrokerConfig, lab: &Lab) -> RkResult<()> {
    let external = Path::new(&config.broker.external_root.path);
    let control = config.broker.control_root.as_deref().map(Path::new);
    if external != lab.data_root() || control != Some(lab.control_root()) {
        return Err(RkError::new("broker config does not point at this lab's data and control roots; refusing to start"));
    }
    Ok(())
}

#[cfg(unix)]
fn lab_endpoint(config: &BrokerConfig) -> RkResult<String> {
    let socket = config.unix_socket.clone().ok_or_else(|| RkError::new("lab config has no unixSocket"))?;
    Ok(socket)
}

#[cfg(not(unix))]
fn lab_endpoint(config: &BrokerConfig) -> RkResult<String> {
    config.windows_pipe.clone().ok_or_else(|| RkError::new("lab config has no windowsPipe"))
}

#[cfg(unix)]
fn terminate(child: &Child) {
    // SAFETY: `kill` only sends a signal to the child's pid. The child is still owned by this process.
    unsafe {
        libc::kill(child.id() as libc::pid_t, libc::SIGTERM);
    }
}

#[cfg(not(unix))]
fn terminate(_child: &Child) {}

/// Terminates `child` and every descendant (Windows `taskkill /T /F`). A no-op on Unix, where the
/// broker's own shutdown reaps its tree and a crash scenario wants the orphans left behind.
#[cfg(windows)]
fn kill_tree(child: &Child) {
    let mut command = Command::new("taskkill");
    command.args(["/PID", &child.id().to_string(), "/T", "/F"]).stdout(Stdio::null()).stderr(Stdio::null());
    rustright_core::spawn::windowless(&mut command);
    let _ = command.status();
}

#[cfg(not(windows))]
fn kill_tree(_child: &Child) {}

#[cfg(windows)]
static BROKER_PIDS: std::sync::Mutex<Vec<u32>> = std::sync::Mutex::new(Vec::new());

#[cfg(windows)]
fn register_broker_pid(pid: u32) {
    rustright_core::lock(&BROKER_PIDS).push(pid);
}

#[cfg(not(windows))]
fn register_broker_pid(_pid: u32) {}

/// Windows process listing: `(pid, parent pid, command line)` for every process, from CIM.
#[cfg(windows)]
pub(crate) fn windows_process_rows() -> RkResult<Vec<(u32, u32, String)>> {
    let mut command = Command::new("powershell");
    command.args(["-NoProfile", "-NonInteractive", "-Command", "Get-CimInstance Win32_Process | ForEach-Object { '{0} {1} {2}' -f $_.ProcessId, $_.ParentProcessId, $_.CommandLine }"]);
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| RkError::new(format!("cannot run powershell: {error}")))?;
    if !output.status.success() {
        return Err(RkError::new("process listing failed"));
    }
    let mut rows = Vec::new();
    for line in String::from_utf8_lossy(&output.stdout).lines() {
        let mut fields = line.trim().splitn(3, ' ');
        if let (Some(Ok(pid)), Some(Ok(ppid))) = (fields.next().map(str::parse::<u32>), fields.next().map(str::parse::<u32>)) {
            rows.push((pid, ppid, fields.next().unwrap_or("").to_string()));
        }
    }
    Ok(rows)
}

/// Kills every process still descended from a broker this harness started. A broker killed on purpose
/// (R2) leaves its sccache gateway behind, still holding files in the lab, and Windows keeps a dead
/// parent's pid as `ppid`, so the tree is found by walking those links. Called before a lab is removed.
#[cfg(windows)]
pub(crate) fn reap_windows_orphans() {
    let roots: Vec<u32> = std::mem::take(&mut *rustright_core::lock(&BROKER_PIDS));
    let Ok(rows) = windows_process_rows() else {
        return;
    };
    let own = std::process::id();
    let mut doomed: Vec<u32> = Vec::new();
    let mut frontier = roots;
    while let Some(parent) = frontier.pop() {
        for (pid, ppid, _) in &rows {
            if *ppid == parent && *pid != own && *pid != parent && !doomed.contains(pid) {
                doomed.push(*pid);
                frontier.push(*pid);
            }
        }
    }
    for pid in doomed {
        let mut command = Command::new("taskkill");
        command.args(["/PID", &pid.to_string(), "/T", "/F"]);
        rustright_core::spawn::windowless(&mut command);
        let _ = command.output();
    }
}

#[cfg(not(windows))]
pub(crate) fn reap_windows_orphans() {}

#[cfg(windows)]
fn forced_stop_status() -> ExitStatus {
    use std::os::windows::process::ExitStatusExt;
    ExitStatus::from_raw(0)
}

#[cfg(not(windows))]
fn forced_stop_status() -> ExitStatus {
    unreachable!("a forced stop status is only synthesized on Windows")
}

fn wait_for(child: &mut Child, timeout: Duration) -> RkResult<Option<ExitStatus>> {
    let deadline = Instant::now() + timeout;
    loop {
        if let Some(status) = child.try_wait().map_err(process_error)? {
            return Ok(Some(status));
        }
        if Instant::now() >= deadline {
            return Ok(None);
        }
        thread::sleep(Duration::from_millis(50));
    }
}

/// The last few KiB of a log file, for error messages.
fn tail(path: &Path) -> String {
    let Ok(bytes) = fs::read(path) else {
        return "<no log>".to_string();
    };
    let start = bytes.len().saturating_sub(LOG_TAIL_BYTES as usize);
    String::from_utf8_lossy(&bytes[start..]).trim_end().to_string()
}
