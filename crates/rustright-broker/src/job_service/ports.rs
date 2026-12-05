//! Injected collaborators of the job service. Production wiring and tests
//! implement the same traits, so the service never names a concrete spawner.

use rustright_core::{ProcessIdentity, RkError, RkResult};
use rustright_process::ReapReport;
use serde_json::Value;
use std::collections::VecDeque;
use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Condvar, Mutex};
use std::time::{Duration, Instant};
use tokio::sync::Notify;

/// Wire code when no contained spawner is available. Fail closed: a job
/// never runs uncontained because containment is missing.
pub const CONTAINMENT_UNAVAILABLE: &str = "RK_PROCESS_CONTAINMENT_UNAVAILABLE";

/// Wire codes of a refused [`ProcessRunner::spawn`], by what is known about the process it may have created.
/// The OS created no process (NeverCreated).
pub const SPAWN_FAILED: &str = "RK_SPAWN_FAILED";
/// A process was created and held at the START gate, never ran user code, and is confirmed gone (CreatedHeldAndReaped).
pub const SPAWN_HELD_REAPED: &str = "RK_SPAWN_HELD_REAPED";
/// A process was created and may have run user code, or its death is not confirmed (MayHaveRun).
pub const SPAWN_MAY_HAVE_RUN: &str = "RK_SPAWN_MAY_HAVE_RUN";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum StreamKind {
    Stdout,
    Stderr,
}

/// Events a running child produces, delivered in order on one channel.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ProcessEvent {
    Output(StreamKind, Vec<u8>),
    // Sent once, after the root exited and its stdio drained, or after
    // the stdio drain bound (`contained::STDIO_DRAIN`, 2 s) when a surviving descendant holds the pipes open
    // (`stdio_held_open`; CodeRight incident 2026-10-06).
    Exited { code: Option<i32>, signal: Option<i32>, stdio_held_open: bool },
}

#[derive(Clone, PartialEq, Eq)]
pub struct SpawnSpec {
    pub program: String,
    pub args: Vec<String>,
    pub cwd: String,
    pub env: BTreeMap<String, String>,
    // Bytes written to the child's stdin, then closed. Carries a registry token for `cargo login`; never printed.
    pub stdin: Option<String>,
    // Descriptors the child inherits beyond its stdio (Unix): the compile-token pool's pipe for a child that joins it (interface item 21).
    // Empty inherits none.
    pub inherit_fds: Vec<i32>,
}

impl std::fmt::Debug for SpawnSpec {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("SpawnSpec")
            .field("program", &self.program)
            .field("args", &self.args)
            .field("cwd", &self.cwd)
            .field("env", &self.env)
            .field("stdin", &self.stdin.as_ref().map(|_| "<redacted>"))
            .field("inherit_fds", &self.inherit_fds)
            .finish()
    }
}

/// Starts a contained process tree. Implementations must ensure that
/// [`RunningProcess::terminate`] can reap every member.
pub trait ProcessRunner: Send + Sync {
    fn spawn(&self, spec: &SpawnSpec, events: EventSender) -> RkResult<Box<dyn RunningProcess>>;
}

pub trait RunningProcess: Send {
    fn identity(&self) -> ProcessIdentity;
    // Let a held tree run (the START gate). Called once,
    // after the tree's identity and ownership are persisted. A runner that starts
    // its child at spawn has nothing to release, so the default is a no-op.
    fn release(&mut self) -> RkResult<()> {
        Ok(())
    }
    // Terminate the tree and report whether death was verified.
    fn terminate(&mut self, grace: Duration) -> ReapReport;
    // Windows: a second handle to process containment. None for a runner that keeps no Job Object.
    #[cfg(windows)]
    fn job(&self) -> Option<rustright_process::JobHandle> {
        None
    }
    // The tree's current resources, as the sampler reports them.
    // `None` when the runner cannot sample; stalls then confirm with CPU reported as unavailable.
    fn sample_resources(&mut self) -> Option<Value> {
        None
    }
    // Whether the root process has already exited, even though its output may still be draining (a descendant that
    // holds the pipes open delays `ProcessEvent::Exited` by up to the stdio drain bound, `contained::STDIO_DRAIN`). A runner that cannot tell says no.
    fn root_exited(&mut self) -> bool {
        false
    }
}

/// Output bytes at the start of a stream that the bounded event queue never evicts (the receipt's head window).
const PROTECTED_HEAD_BYTES: u64 = super::job::DEFAULT_HEAD_BYTES as u64;

struct EventState {
    queue: VecDeque<(ProcessEvent, bool)>,
    // Output bytes queued and not yet received.
    queued_bytes: usize,
    // Output bytes ever offered, to know which events belong to the protected head.
    offered_bytes: u64,
    dropped_bytes: u64,
    // Whether the drop has been reported to the receiver (one `OUTPUT_TRUNCATED` event per stream).
    drop_reported: bool,
    senders: usize,
    receiver_gone: bool,
    // `Exited` was queued: the stream is over, so later output (a surviving descendant holding the pipe) is
    // discarded and `Exited` stays the last event.
    exited: bool,
}

/// Sees every output chunk and the stream it came from, in queue order, before any drop decision. The job's byte count, digest, head and
/// tail windows and log files are fed here, so thinning the live stream never loses recorded output.
pub type OutputTap = Arc<dyn Fn(StreamKind, &[u8]) + Send + Sync>;

struct EventShared {
    state: Mutex<EventState>,
    wake: Notify,
    limit: usize,
    tap: Option<OutputTap>,
}

impl EventShared {
    fn state(&self) -> std::sync::MutexGuard<'_, EventState> {
        self.state.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
    }
}

/// Producer half of the bounded process-event channel. `send` never blocks the child's pipe: when the queued
/// output exceeds the limit, the oldest queued output after the protected head is dropped and counted (the optional
/// tap has already seen it). `Exited` is never dropped and is always the last event.
pub struct EventSender(Arc<EventShared>);

/// Consumer half; see [`process_events_tapped`].
pub struct EventReceiver(Arc<EventShared>);

/// A bounded event channel with an optional tap observing all output before live-stream drops.
pub fn process_events_tapped(limit_bytes: usize, tap: Option<OutputTap>) -> (EventSender, EventReceiver) {
    let shared = Arc::new(EventShared {
        state: Mutex::new(EventState { queue: VecDeque::new(), queued_bytes: 0, offered_bytes: 0, dropped_bytes: 0, drop_reported: false, senders: 1, receiver_gone: false, exited: false }),
        wake: Notify::new(),
        limit: limit_bytes.max(1),
        tap,
    });
    (EventSender(shared.clone()), EventReceiver(shared))
}

impl Clone for EventSender {
    fn clone(&self) -> Self {
        self.0.state().senders += 1;
        Self(self.0.clone())
    }
}

impl Drop for EventSender {
    fn drop(&mut self) {
        let last = {
            let mut state = self.0.state();
            state.senders -= 1;
            state.senders == 0
        };
        if last {
            self.0.wake.notify_one();
        }
    }
}

impl Drop for EventReceiver {
    fn drop(&mut self) {
        self.0.state().receiver_gone = true;
    }
}

impl EventSender {
    // Queues `event`. `Err` once the receiver is gone.
    pub fn send(&self, event: ProcessEvent) -> Result<(), ProcessEvent> {
        {
            let mut state = self.0.state();
            if state.receiver_gone {
                return Err(event);
            }
            if state.exited {
                return Ok(());
            }
            let protected = match &event {
                ProcessEvent::Output(stream, data) => {
                    // Under the state lock, so the tap sees chunks in exactly the queue's order.
                    if let Some(tap) = &self.0.tap {
                        tap(*stream, data);
                    }
                    let protected = state.offered_bytes < PROTECTED_HEAD_BYTES;
                    state.offered_bytes += data.len() as u64;
                    state.queued_bytes += data.len();
                    protected
                }
                ProcessEvent::Exited { .. } => {
                    state.exited = true;
                    true
                }
            };
            state.queue.push_back((event, protected));
            while state.queued_bytes > self.0.limit {
                let Some(index) = state.queue.iter().position(|(event, protected)| !protected && matches!(event, ProcessEvent::Output(..))) else {
                    break;
                };
                // Never evict the event just queued: the tail stays intact.
                if index + 1 == state.queue.len() {
                    break;
                }
                if let Some((ProcessEvent::Output(_, data), _)) = state.queue.remove(index) {
                    state.queued_bytes -= data.len();
                    state.dropped_bytes += data.len() as u64;
                }
            }
        }
        self.0.wake.notify_one();
        Ok(())
    }
}

impl EventReceiver {
    // The next event, or `None` once every sender is gone and the queue is empty. Cancel safe.
    pub async fn recv(&mut self) -> Option<ProcessEvent> {
        loop {
            let notified = self.0.wake.notified();
            {
                let mut state = self.0.state();
                if let Some((event, _)) = state.queue.pop_front() {
                    if let ProcessEvent::Output(_, data) = &event {
                        state.queued_bytes -= data.len();
                    }
                    return Some(event);
                }
                if state.senders == 0 {
                    return None;
                }
            }
            notified.await;
        }
    }

    // Output bytes dropped so far, and whether this is the first call after a drop began (true exactly once,
    // so the caller emits a single `OUTPUT_TRUNCATED` event).
    pub fn take_drop_report(&self) -> (u64, bool) {
        let mut state = self.0.state();
        let first = state.dropped_bytes > 0 && !state.drop_reported;
        if first {
            state.drop_reported = true;
        }
        (state.dropped_bytes, first)
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ResolvedWorkspace {
    pub execution_cwd: String,
    pub workspace_root: String,
}

/// Cargo workspace discovery (`cargo locate-project --workspace`).
pub trait WorkspaceResolver: Send + Sync {
    fn resolve(&self, cwd: &Path, cargo_path: &str, environment: &BTreeMap<String, String>) -> RkResult<ResolvedWorkspace>;
}

/// Defaults for workspace discovery.
/// Guards against a hung `cargo locate-project` only.
pub const DISCOVERY_TIMEOUT: Duration = Duration::from_millis(rustright_config::WORKSPACE_DISCOVERY_TIMEOUT_MS);
pub const DISCOVERY_TTL: Duration = Duration::from_secs(10 * 60);
pub const DISCOVERY_CONCURRENCY: usize = 4;

fn discovery_error(code: &'static str, message: String) -> RkError {
    RkError::coded(rustright_core::ErrorCode::new(code), message)
}

/// Runs the registered cargo executable for workspace discovery:
/// a per-path result cache with a TTL, one in-flight discovery per path (concurrent callers share its
/// answer), at most `DISCOVERY_CONCURRENCY` discoveries at once, and a hard timeout per invocation
/// that kills the cargo child. The caller's environment is used as given (the process environment
/// plus `CARGO_HOME`).
pub struct CargoLocateResolver {
    ttl: Duration,
    timeout: Duration,
    concurrency: usize,
    shared: Mutex<DiscoveryState>,
    wakeup: Condvar,
}

#[derive(Default)]
struct DiscoveryState {
    cache: HashMap<PathBuf, (Instant, ResolvedWorkspace)>,
    inflight: HashMap<PathBuf, Arc<Inflight>>,
    active: usize,
}

#[derive(Default)]
struct Inflight {
    result: Mutex<Option<Result<ResolvedWorkspace, RkError>>>,
    done: Condvar,
}

impl Default for CargoLocateResolver {
    fn default() -> Self {
        Self::new(DISCOVERY_TTL, DISCOVERY_TIMEOUT, DISCOVERY_CONCURRENCY)
    }
}

impl CargoLocateResolver {
    // A zero `ttl` disables caching; a zero `timeout` or `concurrency` falls back to its default.
    pub fn new(ttl: Duration, timeout: Duration, concurrency: usize) -> Self {
        Self {
            ttl,
            timeout: if timeout.is_zero() { DISCOVERY_TIMEOUT } else { timeout },
            concurrency: if concurrency == 0 { DISCOVERY_CONCURRENCY } else { concurrency },
            shared: Mutex::new(DiscoveryState::default()),
            wakeup: Condvar::new(),
        }
    }

    fn state(&self) -> std::sync::MutexGuard<'_, DiscoveryState> {
        self.shared.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    // One bounded `cargo locate-project`. Takes a concurrency slot first.
    fn locate(&self, execution_cwd: &Path, cargo_path: &str, environment: &BTreeMap<String, String>) -> RkResult<ResolvedWorkspace> {
        {
            let mut state = self.state();
            while state.active >= self.concurrency {
                state = self.wakeup.wait(state).unwrap_or_else(|poisoned| poisoned.into_inner());
            }
            state.active += 1;
        }
        let outcome = run_locate_project(execution_cwd, cargo_path, environment, self.timeout);
        self.state().active -= 1;
        self.wakeup.notify_one();
        outcome
    }
}

/// `cargo locate-project --workspace` with a wall-clock bound. Stdout and stderr are drained on their own
/// threads so a chatty cargo cannot fill a pipe, and the child is killed when the timeout elapses.
fn run_locate_project(execution_cwd: &Path, cargo_path: &str, environment: &BTreeMap<String, String>, timeout: Duration) -> RkResult<ResolvedWorkspace> {
    let started = Instant::now();
    let mut command = std::process::Command::new(cargo_path);
    // The broker has no console, so without this each discovery had Windows make a new console for cargo. On the Dell that began to
    // fail at 02:06 IST on 2026-11-04: every discovery cargo died in DLL initialisation (0xc0000142, a modal "Application Error" per
    // attempt) until the broker was restarted. Every other broker spawn already sets it (`run_bounded`, the job spawns).
    rustright_core::spawn::windowless(&mut command);
    command
        .args(["locate-project", "--workspace", "--message-format", "plain"])
        .current_dir(execution_cwd)
        .env_clear()
        .envs(environment)
        .stdin(std::process::Stdio::null())
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped());
    let mut child = command.spawn().map_err(|e| discovery_error("RK_WORKSPACE_DISCOVERY_FAILED", format!("Cargo workspace discovery failed: {e}")))?;
    fn drain(pipe: Option<impl std::io::Read + Send + 'static>) -> std::thread::JoinHandle<Vec<u8>> {
        std::thread::spawn(move || {
            let mut buffer = Vec::new();
            if let Some(pipe) = pipe {
                let _ = std::io::Read::read_to_end(&mut std::io::Read::take(pipe, 64 * 1024), &mut buffer);
            }
            buffer
        })
    }
    let stdout = drain(child.stdout.take());
    let stderr = drain(child.stderr.take());
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break status,
            Ok(None) if started.elapsed() >= timeout => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(discovery_error("RK_WORKSPACE_DISCOVERY_TIMEOUT", format!("Cargo workspace discovery exceeded {}ms for {}", timeout.as_millis(), execution_cwd.display())));
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(10)),
            Err(e) => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(discovery_error("RK_WORKSPACE_DISCOVERY_FAILED", format!("Cargo workspace discovery failed: {e}")));
            }
        }
    };
    let stdout = stdout.join().unwrap_or_default();
    let stderr = stderr.join().unwrap_or_default();
    if !status.success() {
        let detail: String = String::from_utf8_lossy(&stderr).trim().chars().take(2_048).collect();
        let suffix = if detail.is_empty() { String::new() } else { format!(": {detail}") };
        return Err(discovery_error("RK_WORKSPACE_DISCOVERY_FAILED", format!("Cargo workspace discovery failed for {}{suffix}", execution_cwd.display())));
    }
    let manifest = PathBuf::from(String::from_utf8_lossy(&stdout).trim());
    if !manifest.is_absolute() || manifest.file_name().and_then(|n| n.to_str()) != Some("Cargo.toml") {
        return Err(discovery_error("RK_WORKSPACE_UNRESOLVED", "Cargo workspace root could not be resolved".to_owned()));
    }
    let root = manifest.parent().map(Path::to_path_buf).unwrap_or_default();
    let workspace_root = rustright_core::canonicalize(&root).map_err(|e| RkError::new(format!("workspace root cannot be resolved: {e}")))?;
    Ok(ResolvedWorkspace { execution_cwd: execution_cwd.to_string_lossy().into_owned(), workspace_root: workspace_root.to_string_lossy().into_owned() })
}

impl WorkspaceResolver for CargoLocateResolver {
    fn resolve(&self, cwd: &Path, cargo_path: &str, environment: &BTreeMap<String, String>) -> RkResult<ResolvedWorkspace> {
        let execution_cwd = rustright_core::canonicalize(cwd).map_err(|e| RkError::new(format!("workspace cannot be resolved: {e}")))?;
        if !self.ttl.is_zero() {
            if let Some((at, found)) = self.state().cache.get(&execution_cwd) {
                if at.elapsed() < self.ttl {
                    return Ok(found.clone());
                }
            }
        }
        // One discovery per path at a time: later callers wait for its answer.
        let (flight, leader) = {
            let mut state = self.state();
            match state.inflight.get(&execution_cwd) {
                Some(existing) => (existing.clone(), false),
                None => {
                    let flight = Arc::new(Inflight::default());
                    state.inflight.insert(execution_cwd.clone(), flight.clone());
                    (flight, true)
                }
            }
        };
        if !leader {
            let mut result = flight.result.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
            while result.is_none() {
                result = flight.done.wait(result).unwrap_or_else(|poisoned| poisoned.into_inner());
            }
            return result.clone().unwrap_or_else(|| Err(RkError::new("workspace discovery ended without a result")));
        }
        let outcome = self.locate(&execution_cwd, cargo_path, environment);
        {
            let mut state = self.state();
            state.inflight.remove(&execution_cwd);
            if let (Ok(found), false) = (&outcome, self.ttl.is_zero()) {
                state.cache.insert(execution_cwd.clone(), (Instant::now(), found.clone()));
            }
        }
        *flight.result.lock().unwrap_or_else(|poisoned| poisoned.into_inner()) = Some(outcome.clone());
        flight.done.notify_all();
        outcome
    }
}

/// Nearest ancestor holding a RustRight or Git marker.
pub fn resolve_repository_root(workspace: &Path) -> RkResult<String> {
    let fallback = match rustright_core::canonicalize(workspace) {
        Ok(resolved) => resolved,
        // GB-16: a snapshot-bound request may name the counterpart of a directory the checkout no longer holds. Its repository is the one of the nearest
        // directory that still exists; the path itself is kept as written below it (no `..`).
        Err(error)
            if matches!(error.kind(), std::io::ErrorKind::NotFound | std::io::ErrorKind::NotADirectory)
                && !workspace.components().any(|part| matches!(part, std::path::Component::ParentDir | std::path::Component::CurDir)) =>
        {
            let nearest =
                workspace.ancestors().find(|ancestor| std::fs::metadata(ancestor).is_ok_and(|m| m.is_dir())).ok_or_else(|| RkError::new(format!("repository root cannot be resolved: {error}")))?;
            let resolved = rustright_core::canonicalize(nearest).map_err(|e| RkError::new(format!("repository root cannot be resolved: {e}")))?;
            resolved.join(workspace.strip_prefix(nearest).unwrap_or(Path::new("")))
        }
        Err(error) => return Err(RkError::new(format!("repository root cannot be resolved: {error}"))),
    };
    let mut candidate = fallback.as_path();
    loop {
        // Both the `.rustright` and the earlier `.rightkit` spelling of the local-development marker end the walk.
        for marker in [".rustright-local-development.json", ".rightkit-local-development.json", ".git"] {
            if candidate.join(marker).symlink_metadata().is_ok() {
                return Ok(candidate.to_string_lossy().into_owned());
            }
        }
        match candidate.parent() {
            Some(parent) => candidate = parent,
            None => return Ok(fallback.to_string_lossy().into_owned()),
        }
    }
}

/// Free bytes available to unprivileged writers on the volume holding `path`.
pub trait FreeSpace: Send + Sync {
    fn available_bytes(&self, path: &str) -> RkResult<u64>;
}

#[derive(Debug, Default, Clone, Copy)]
pub struct SystemFreeSpace;

impl FreeSpace for SystemFreeSpace {
    // `statvfs` on Unix, `GetDiskFreeSpaceExW` on Windows: the one shared probe in `rustright-process`.
    fn available_bytes(&self, path: &str) -> RkResult<u64> {
        rustright_process::volume_space(Path::new(path)).map(|space| space.free_bytes)
    }
}
