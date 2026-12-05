//! Data-root gate, load-aware.
//!
//! Probe policy:
//! - A real I/O error on the root itself (`ENOENT`, `EACCES`, ...; see [`HARD_ERRNOS`])
//!   marks the root unavailable immediately.
//! - Anything else (a timeout under load, an unclassified error) counts as a soft
//!   failure. The root is declared unavailable only after `failure_threshold`
//!   consecutive soft failures, so one slow probe never refuses builds.
//! - A successful probe resets the counter and restores the root.
//! - A probe that is still wedged from an earlier deadline is not new evidence: it is
//!   reported as [`ProbeOutcome::Wedged`], never counts toward `failure_threshold`, and
//!   only closes the root once soft failures have lasted `wedge_grace` (a sleeping or
//!   stalled external disk is common; a root silent for minutes is not usable).
//! - [`DataRootMonitor::recheck`] lets a request re-probe a closed root on demand, so a
//!   recovered root reopens at once instead of at the next periodic tick.
//!
//! The probe runs on a helper thread with a deadline rather
//! than in a disposable child process. At most one probe is in flight; while a
//! wedged probe is still running, later probes fail as `timeout` without starting
//! another thread, so a permanently wedged root leaks one thread, not one per interval.
//!
//! The gate owns only the service slot and the diagnostic. Wire response shapes
//! (STATUS/LIST/RESULT envelopes) belong to the protocol and broker crates.

use crate::{lock, EventSink};
use rustright_core::{ErrorCode, RkError, RkResult};
use serde::Serialize;
use serde_json::{json, Value};
#[cfg(unix)]
use std::ffi::CString;
use std::fs::{self, OpenOptions};
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicU8, Ordering};
use std::sync::mpsc::{self, RecvTimeoutError};
use std::sync::{Arc, Mutex};
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant, SystemTime};

pub const DEFAULT_PROBE_TIMEOUT: Duration = Duration::from_secs(10);
pub const DEFAULT_FAILURE_THRESHOLD: u32 = 3;
pub const DEFAULT_INTERVAL: Duration = Duration::from_secs(30);
/// How long soft failures (including a probe still wedged) may last before the root closes.
pub const DEFAULT_WEDGE_GRACE: Duration = Duration::from_secs(120);

/// Errno names that fail the root immediately, without waiting for the threshold.
/// `ENOTREADY` is the Windows name for `ERROR_NOT_READY` (device not ready).
pub const HARD_ERRNOS: &[&str] = &["ENOENT", "EACCES", "EPERM", "ENOTDIR", "EROFS", "EIO", "ENOTREADY"];

/// Win32 system error codes the Windows probe classifies (winerror.h; values
/// confirmed against windows-sys 0.59 `Win32::Foundation`). Plain `i32`s, so no
/// extra windows-sys feature is needed.
#[cfg(windows)]
mod win32 {
    pub const ERROR_FILE_NOT_FOUND: i32 = 2;
    pub const ERROR_PATH_NOT_FOUND: i32 = 3;
    pub const ERROR_ACCESS_DENIED: i32 = 5;
    pub const ERROR_INVALID_DRIVE: i32 = 15;
    pub const ERROR_WRITE_PROTECT: i32 = 19;
    pub const ERROR_NOT_READY: i32 = 21;
    pub const ERROR_IO_DEVICE: i32 = 1117;
    pub const ERROR_DIRECTORY: i32 = 267;
}

/// Sequence number that keeps every probe file name unique within the process.
static PROBE_SEQUENCE: AtomicU64 = AtomicU64::new(0);

/// Name prefix of the broker-created temp marker the round trip writes in the data root.
pub const PROBE_FILE_PREFIX: &str = ".rightkit-probe-";
/// A probe file this old cannot belong to a probe still in flight (the probe deadline is seconds),
/// so it is a leftover from a probe whose process died or whose thread never finished.
pub const STALE_PROBE_AGE: Duration = Duration::from_secs(5 * 60);
/// Minimum gap between leftover sweeps in one process; the first probe sweeps at once (startup).
const PROBE_SWEEP_INTERVAL: Duration = Duration::from_secs(10 * 60);
/// Bounds on one sweep pass, so a huge or hostile directory cannot turn the sweep into a scan.
const PROBE_SWEEP_MAX_SCANNED: usize = 100_000;
const PROBE_SWEEP_MAX_REMOVALS: usize = 5_000;
/// Removing the probe file is retried this often (a scanner or indexer can briefly hold it).
const PROBE_REMOVE_ATTEMPTS: u32 = 4;
const PROBE_REMOVE_BACKOFF: Duration = Duration::from_millis(25);

/// Phases of the round trip, recorded so a hung probe can name where it stuck.
const PHASE_UNKNOWN: u8 = 0;
const PHASE_ACCESS_CHECK: u8 = 1;
const PHASE_READ_DIR: u8 = 2;
const PHASE_CREATE: u8 = 3;
const PHASE_WRITE: u8 = 4;
const PHASE_CLOSE: u8 = 5;
const PHASE_REMOVE: u8 = 6;
const PHASE_DONE: u8 = 7;

fn phase_name(phase: u8) -> &'static str {
    match phase {
        PHASE_ACCESS_CHECK => "access-check",
        PHASE_READ_DIR => "read-dir",
        PHASE_CREATE => "create",
        PHASE_WRITE => "write",
        PHASE_CLOSE => "close",
        PHASE_REMOVE => "remove",
        PHASE_DONE => "done",
        _ => "unknown",
    }
}

/// Local diagnostic codes with no `ErrorCode` variant in `rustright-core` yet.
pub const CODE_INITIALIZING: &str = "RK_DATA_ROOT_INITIALIZING";
pub const CODE_INITIALIZATION_FAILED: &str = "RK_DATA_ROOT_INITIALIZATION_FAILED";

/// Result of one probe of the data root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ProbeOutcome {
    Ok,
    Failed {
        errno: String,
    },
    /// An earlier probe is still running past its deadline, so no new probe was started.
    /// It carries no fresh evidence about the root.
    Wedged,
}

impl ProbeOutcome {
    fn failed(errno: &str) -> Self {
        Self::Failed { errno: errno.to_owned() }
    }
}

/// Anything that can judge whether the data root is usable.
pub trait RootProbe: Send + Sync {
    fn probe(&self, path: &Path, timeout: Duration) -> ProbeOutcome;

    /// Where a probe that is still running past its deadline is stuck. `None` when no probe is
    /// running, or the implementation cannot tell.
    fn hung(&self) -> Option<HungProbe> {
        None
    }
}

/// A probe still running after its deadline: the phase it last entered and how long it has run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HungProbe {
    pub phase: &'static str,
    pub running_ms: u64,
}

/// The diagnostic published while the gate is closed (or initializing).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Diagnostic {
    pub code: String,
    pub path: String,
    pub errno: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    /// Optional remediation tag. `code` and `errno` stay unchanged for compatibility.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub hint: Option<String>,
}

/// Hint tag for a probe that timed out on a removable volume while macOS consent is pending.
pub const HINT_MACOS_REMOVABLE_VOLUME: &str = "macos-removable-volume-permission";

/// Pure decision: a timed-out probe of a root under `/Volumes/` on macOS, before the root has
/// ever answered a probe in this process, is almost always a pending Files and Folders
/// (Removable Volumes) consent for the broker's code identity. Once the root has been readable
/// the consent exists, so a later timeout is a slow or stalled volume, not a permission problem.
pub fn unavailable_hint(is_macos: bool, path: &str, errno: &str, has_been_readable: bool) -> Option<&'static str> {
    (is_macos && !has_been_readable && errno == "timeout" && path.starts_with("/Volumes/")).then_some(HINT_MACOS_REMOVABLE_VOLUME)
}

impl Diagnostic {
    fn unavailable(path: &str, errno: &str, has_been_readable: bool) -> Self {
        Self {
            code: ErrorCode::ExternalRootUnreadable.as_str().to_owned(),
            path: path.to_owned(),
            errno: errno.to_owned(),
            error: None,
            hint: unavailable_hint(cfg!(target_os = "macos"), path, errno, has_been_readable).map(str::to_owned),
        }
    }

    fn initializing(path: &str) -> Self {
        Self { code: CODE_INITIALIZING.to_owned(), path: path.to_owned(), errno: "pending".to_owned(), error: None, hint: None }
    }

    fn initialization_failed(path: &str, error: &RkError) -> Self {
        Self { code: CODE_INITIALIZATION_FAILED.to_owned(), path: path.to_owned(), errno: "UNKNOWN".to_owned(), error: Some(error.message.clone()), hint: None }
    }

    fn is_unreadable(&self) -> bool {
        self.code == ErrorCode::ExternalRootUnreadable.as_str()
    }
}

/// Whether an errno name fails the root immediately.
pub fn is_hard_errno(errno: &str) -> bool {
    HARD_ERRNOS.contains(&errno)
}

/// Operation run against the data root on the probe thread. Returning `Ok` means
/// the root is readable and writable.
pub type ProbeOp = Arc<dyn Fn(&Path) -> io::Result<()> + Send + Sync>;

/// Per-probe bookkeeping shared between the caller and the probe thread.
#[derive(Default)]
struct ProbeState {
    /// The phase the round trip last entered (`PHASE_*`).
    phase: AtomicU8,
    /// When the probe now in flight started.
    started: Mutex<Option<Instant>>,
    /// When the last leftover sweep was started; `None` before the first (the startup sweep).
    last_sweep: Mutex<Option<Instant>>,
    sweeping: AtomicBool,
    /// Leftover probe files removed by sweeps so far.
    swept: AtomicU64,
}

impl ProbeState {
    fn enter(&self, phase: u8) {
        self.phase.store(phase, Ordering::SeqCst);
    }

    /// Whether a sweep should start now; claims the slot when it says yes.
    fn claim_sweep(&self) -> bool {
        let mut last = lock(&self.last_sweep);
        if last.is_some_and(|at| at.elapsed() < PROBE_SWEEP_INTERVAL) {
            return false;
        }
        if self.sweeping.swap(true, Ordering::SeqCst) {
            return false;
        }
        *last = Some(Instant::now());
        true
    }
}

/// Runs a [`ProbeOp`] on a helper thread and waits at most the given deadline.
pub struct DeadlineProbe {
    op: ProbeOp,
    in_flight: Arc<AtomicBool>,
    state: Arc<ProbeState>,
}

impl DeadlineProbe {
    pub fn new(op: ProbeOp) -> Self {
        Self::with_state(op, Arc::new(ProbeState::default()))
    }

    fn with_state(op: ProbeOp, state: Arc<ProbeState>) -> Self {
        Self { op, in_flight: Arc::new(AtomicBool::new(false)), state }
    }

    /// Access check, directory read, and a create-write-remove round trip. After a passing round
    /// trip it also removes stale `.rightkit-probe-*` leftovers: at the first probe (startup) and every
    /// `PROBE_SWEEP_INTERVAL` after, on a detached thread so a slow sweep never delays a verdict.
    pub fn round_trip() -> Self {
        let state = Arc::new(ProbeState::default());
        let op_state = Arc::clone(&state);
        Self::with_state(Arc::new(move |root: &Path| round_trip_root_with(root, Some(&op_state))), state)
    }

    /// Leftover probe files removed by sweeps in this process.
    pub fn swept_files(&self) -> u64 {
        self.state.swept.load(Ordering::SeqCst)
    }
}

/// Clears the in-flight flag when dropped, including on unwind.
struct InFlight(Arc<AtomicBool>);

impl Drop for InFlight {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

impl RootProbe for DeadlineProbe {
    fn probe(&self, path: &Path, timeout: Duration) -> ProbeOutcome {
        if self.in_flight.swap(true, Ordering::SeqCst) {
            // A previous probe is still wedged; do not start another, and do not pretend
            // this is a new timeout.
            return ProbeOutcome::Wedged;
        }
        let guard = InFlight(Arc::clone(&self.in_flight));
        self.state.enter(PHASE_UNKNOWN);
        *lock(&self.state.started) = Some(Instant::now());
        let (sender, receiver) = mpsc::channel();
        let op = Arc::clone(&self.op);
        let path = path.to_path_buf();
        let spawned = thread::Builder::new().name("rk-data-root-probe".to_owned()).spawn(move || {
            let result = op(&path);
            // Clear before reporting so an immediately following probe is not refused.
            drop(guard);
            let _ = sender.send(result);
        });
        if spawned.is_err() {
            return ProbeOutcome::failed("UNKNOWN");
        }
        match receiver.recv_timeout(timeout) {
            Ok(Ok(())) => ProbeOutcome::Ok,
            Ok(Err(error)) => ProbeOutcome::failed(&errno_name(&error)),
            Err(RecvTimeoutError::Timeout) => ProbeOutcome::failed("timeout"),
            Err(RecvTimeoutError::Disconnected) => ProbeOutcome::failed("UNKNOWN"),
        }
    }

    fn hung(&self) -> Option<HungProbe> {
        if !self.in_flight.load(Ordering::SeqCst) {
            return None;
        }
        let running = lock(&self.state.started).map_or(Duration::ZERO, |at| at.elapsed());
        Some(HungProbe { phase: phase_name(self.state.phase.load(Ordering::SeqCst)), running_ms: running.as_millis() as u64 })
    }
}

/// One-shot probe for `rustright-broker --probe-data-root`: runs the same round trip the service
/// uses, with no deadline (the caller's launcher enforces one), and returns the one-line JSON
/// report plus whether the root passed. Touches nothing but the probe file under `root`.
pub fn probe_report(root: &Path) -> (bool, String) {
    match round_trip_root(root) {
        Ok(()) => (true, json!({"type": "DATA_ROOT_PROBE", "ok": true}).to_string()),
        Err(error) => (
            false,
            json!({
                "type": "DATA_ROOT_PROBE",
                "ok": false,
                "code": ErrorCode::ExternalRootUnreadable.as_str(),
                "errno": errno_name(&error),
            })
            .to_string(),
        ),
    }
}

/// Probe body: access check, directory read, and a create-write-remove round trip.
/// The probe file is `0600` on Unix; on Windows it inherits the directory's DACL.
/// The probe file is removed on every path out of this function: success, a failed write, a failed
/// removal (retried, then once more on drop) and a panic. Only a process killed mid-probe, or a
/// thread that never returns, can leave one behind; [`sweep_stale_probe_files`] reclaims those.
pub fn round_trip_root(root: &Path) -> io::Result<()> {
    round_trip_root_with(root, None)
}

fn round_trip_root_with(root: &Path, state: Option<&Arc<ProbeState>>) -> io::Result<()> {
    let enter = |phase: u8| {
        if let Some(state) = state {
            state.enter(phase);
        }
    };
    enter(PHASE_ACCESS_CHECK);
    access_check(root)?;
    enter(PHASE_READ_DIR);
    fs::read_dir(root)?;
    let sequence = PROBE_SEQUENCE.fetch_add(1, Ordering::Relaxed);
    let probe_file = root.join(format!("{PROBE_FILE_PREFIX}{}-{sequence}", std::process::id()));
    let mut options = OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(0o600);
    }
    enter(PHASE_CREATE);
    let mut file = options.open(&probe_file)?;
    // From here the file exists: the guard removes it however this function ends.
    let mut cleanup = ProbeFile { path: probe_file, armed: true };
    enter(PHASE_WRITE);
    let written = file.write_all(b"probe");
    enter(PHASE_CLOSE);
    drop(file);
    enter(PHASE_REMOVE);
    let removed = remove_probe_file(&cleanup.path);
    if removed.is_ok() {
        cleanup.armed = false;
    }
    written?;
    // The root just accepted a write, so a failed removal (a scanner briefly
    // holding the file) is not proof the root is gone: report it as a soft,
    // unclassified failure that only counts toward the consecutive threshold.
    removed.map_err(|error| io::Error::other(format!("probe file removal failed: {error}")))?;
    enter(PHASE_DONE);
    if let Some(state) = state {
        maybe_spawn_sweep(root, state);
    }
    Ok(())
}

/// Removes the probe file when dropped while still armed (a panic, an early return).
struct ProbeFile {
    path: PathBuf,
    armed: bool,
}

impl Drop for ProbeFile {
    fn drop(&mut self) {
        if self.armed {
            let _ = fs::remove_file(&self.path);
        }
    }
}

/// Removes `path`, retrying a few times with a short backoff. A file already gone counts as removed.
fn remove_probe_file(path: &Path) -> io::Result<()> {
    let mut attempt = 1;
    loop {
        match fs::remove_file(path) {
            Ok(()) => return Ok(()),
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
            Err(error) if attempt >= PROBE_REMOVE_ATTEMPTS => return Err(error),
            Err(_) => {
                attempt += 1;
                thread::sleep(PROBE_REMOVE_BACKOFF);
            }
        }
    }
}

/// What one [`sweep_stale_probe_files`] pass did.
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct ProbeSweep {
    pub scanned: usize,
    pub removed: usize,
    pub failed: usize,
}

/// Deletes `.rightkit-probe-*` regular files directly under `root` that were last modified at least
/// `min_age` before `now`. Touches nothing else: no other names, no directories, no symlinks (a
/// symlink with a probe name is left alone, never followed), nothing below or outside `root`.
/// Bounded by `PROBE_SWEEP_MAX_SCANNED` and `PROBE_SWEEP_MAX_REMOVALS`. Never fails: an
/// unreadable root reports zero, and a file that will not go counts as `failed` for a later pass.
pub fn sweep_stale_probe_files(root: &Path, min_age: Duration, now: SystemTime) -> ProbeSweep {
    let mut report = ProbeSweep::default();
    let Ok(entries) = fs::read_dir(root) else { return report };
    for entry in entries {
        if report.scanned >= PROBE_SWEEP_MAX_SCANNED || report.removed + report.failed >= PROBE_SWEEP_MAX_REMOVALS {
            break;
        }
        let Ok(entry) = entry else { continue };
        report.scanned += 1;
        if !entry.file_name().to_str().is_some_and(|name| name.starts_with(PROBE_FILE_PREFIX)) {
            continue;
        }
        let path = entry.path();
        let Ok(meta) = fs::symlink_metadata(&path) else { continue };
        if !meta.is_file() {
            continue;
        }
        // A modification time in the future gives no age: that file is kept.
        let age = meta.modified().ok().and_then(|modified| now.duration_since(modified).ok());
        if !age.is_some_and(|age| age >= min_age) {
            continue;
        }
        match fs::remove_file(&path) {
            Ok(()) => report.removed += 1,
            Err(error) if error.kind() == io::ErrorKind::NotFound => {}
            Err(_) => report.failed += 1,
        }
    }
    report
}

/// Starts the leftover sweep on a detached thread when one is due. Failure to spawn only skips it.
fn maybe_spawn_sweep(root: &Path, state: &Arc<ProbeState>) {
    if !state.claim_sweep() {
        return;
    }
    let root = root.to_path_buf();
    let thread_state = Arc::clone(state);
    let spawned = thread::Builder::new().name("rk-data-root-sweep".to_owned()).spawn(move || {
        let report = sweep_stale_probe_files(&root, STALE_PROBE_AGE, SystemTime::now());
        thread_state.swept.fetch_add(report.removed as u64, Ordering::SeqCst);
        thread_state.sweeping.store(false, Ordering::SeqCst);
        if report.removed > 0 || report.failed > 0 {
            eprintln!("rustright: data-root probe sweep {} scanned={} removed={} failed={}", root.display(), report.scanned, report.removed, report.failed);
        }
    });
    if spawned.is_err() {
        state.sweeping.store(false, Ordering::SeqCst);
    }
}

#[cfg(unix)]
fn access_check(root: &Path) -> io::Result<()> {
    use std::os::unix::ffi::OsStrExt;
    let path = CString::new(root.as_os_str().as_bytes()).map_err(|_| io::Error::from(io::ErrorKind::InvalidInput))?;
    // SAFETY: `path` is a valid NUL-terminated string that outlives the call.
    let status = unsafe { libc::access(path.as_ptr(), libc::R_OK | libc::W_OK | libc::X_OK) };
    if status == 0 {
        Ok(())
    } else {
        Err(io::Error::last_os_error())
    }
}

/// Windows has no `access(2)`. Existence and type are checked here; the probe
/// file round trip in [`round_trip_root`] proves the root is writable, and the
/// directory read proves it is readable. A missing drive or path fails in
/// `metadata` with a classified Win32 code.
#[cfg(windows)]
fn access_check(root: &Path) -> io::Result<()> {
    let metadata = fs::metadata(root)?;
    if metadata.is_dir() {
        Ok(())
    } else {
        Err(io::Error::from_raw_os_error(win32::ERROR_DIRECTORY))
    }
}

#[cfg(not(any(unix, windows)))]
fn access_check(_root: &Path) -> io::Result<()> {
    Ok(())
}

/// Maps an I/O error to the errno name used in diagnostics.
pub fn errno_name(error: &io::Error) -> String {
    #[cfg(unix)]
    {
        if let Some(name) = error.raw_os_error().and_then(unix_errno_name) {
            return name.to_owned();
        }
    }
    #[cfg(windows)]
    {
        if let Some(name) = error.raw_os_error().and_then(win32_errno_name) {
            return name.to_owned();
        }
    }
    match error.kind() {
        io::ErrorKind::NotFound => "ENOENT",
        io::ErrorKind::PermissionDenied => "EACCES",
        _ => "UNKNOWN",
    }
    .to_owned()
}

#[cfg(unix)]
fn unix_errno_name(code: i32) -> Option<&'static str> {
    Some(match code {
        libc::ENOENT => "ENOENT",
        libc::EACCES => "EACCES",
        libc::EPERM => "EPERM",
        libc::ENOTDIR => "ENOTDIR",
        libc::EISDIR => "EISDIR",
        libc::EROFS => "EROFS",
        libc::EIO => "EIO",
        libc::EBUSY => "EBUSY",
        libc::ENOSPC => "ENOSPC",
        libc::EEXIST => "EEXIST",
        libc::ENXIO => "ENXIO",
        libc::ETIMEDOUT => "ETIMEDOUT",
        _ => return None,
    })
}

/// Win32 codes to diagnostic names. Missing drive or path maps to `ENOENT`,
/// access denial to `EACCES`, and `ERROR_NOT_READY` to the hard `ENOTREADY`.
/// Anything else (for example a sharing violation) stays unclassified and soft.
#[cfg(windows)]
fn win32_errno_name(code: i32) -> Option<&'static str> {
    use win32::*;
    Some(match code {
        ERROR_FILE_NOT_FOUND | ERROR_PATH_NOT_FOUND | ERROR_INVALID_DRIVE => "ENOENT",
        ERROR_ACCESS_DENIED => "EACCES",
        ERROR_WRITE_PROTECT => "EROFS",
        ERROR_NOT_READY => "ENOTREADY",
        ERROR_DIRECTORY => "ENOTDIR",
        ERROR_IO_DEVICE => "EIO",
        _ => return None,
    })
}

#[derive(Debug, Clone)]
pub struct DataRootConfig {
    pub path: PathBuf,
    pub probe_timeout: Duration,
    /// Consecutive soft failures (timeouts, unclassified errors) before unavailability.
    pub failure_threshold: u32,
    /// Interval for [`DataRootMonitor::start_periodic`].
    pub interval: Duration,
    /// Soft failures lasting this long close the root even when a wedged probe keeps the
    /// consecutive-failure count from advancing.
    pub wedge_grace: Duration,
}

impl DataRootConfig {
    pub fn new(path: impl Into<PathBuf>) -> Self {
        Self { path: path.into(), probe_timeout: DEFAULT_PROBE_TIMEOUT, failure_threshold: DEFAULT_FAILURE_THRESHOLD, interval: DEFAULT_INTERVAL, wedge_grace: DEFAULT_WEDGE_GRACE }
    }
}

/// A service behind the gate. The broker's job service implements this.
pub trait DataService: Send + Sync + 'static {
    fn shutdown(&self);
    /// The data root became readable again after `DATA_ROOT_UNAVAILABLE`.
    /// Services restart anything that lived on it. Called outside the gate lock.
    fn data_root_restored(&self) {}
}

type Factory<S> = Box<dyn Fn() -> RkResult<S> + Send + Sync>;

struct State<S> {
    diagnostic: Option<Diagnostic>,
    service: Option<Arc<S>>,
    consecutive_failures: u32,
    /// When the current run of soft failures began; cleared by a successful probe.
    soft_since: Option<Instant>,
    /// Whether any probe has succeeded in this process.
    has_been_readable: bool,
    /// When the last probe finished.
    last_probe_at: Option<Instant>,
    /// Whether the current run of hung probes was already logged with its phase (once per episode).
    hung_logged: bool,
    initializing: bool,
    stopping: bool,
}

struct Shared<S> {
    config: DataRootConfig,
    probe: Arc<dyn RootProbe>,
    sink: Arc<dyn EventSink>,
    factory: Factory<S>,
    state: Mutex<State<S>>,
}

struct Periodic {
    stop: mpsc::Sender<()>,
    handle: JoinHandle<()>,
}

/// The data-root gate. Starts closed (`RK_DATA_ROOT_INITIALIZING`) until a probe
/// succeeds and the service factory has run once.
pub struct DataRootMonitor<S: DataService> {
    shared: Arc<Shared<S>>,
    check_gate: Mutex<()>,
    initializer: Mutex<Option<JoinHandle<()>>>,
    periodic: Mutex<Option<Periodic>>,
}

impl<S: DataService> DataRootMonitor<S> {
    pub fn new(config: DataRootConfig, probe: Arc<dyn RootProbe>, sink: Arc<dyn EventSink>, factory: impl Fn() -> RkResult<S> + Send + Sync + 'static) -> Self {
        let path = config.path.display().to_string();
        let state = State {
            diagnostic: Some(Diagnostic::initializing(&path)),
            service: None,
            consecutive_failures: 0,
            soft_since: None,
            has_been_readable: false,
            last_probe_at: None,
            hung_logged: false,
            initializing: false,
            stopping: false,
        };
        Self {
            shared: Arc::new(Shared { config, probe, sink, factory: Box::new(factory), state: Mutex::new(state) }),
            check_gate: Mutex::new(()),
            initializer: Mutex::new(None),
            periodic: Mutex::new(None),
        }
    }

    /// The current diagnostic, or `None` when the gate is open.
    pub fn diagnostic(&self) -> Option<Diagnostic> {
        lock(&self.shared.state).diagnostic.clone()
    }

    /// Consecutive soft failures since the last successful probe.
    pub fn consecutive_failures(&self) -> u32 {
        lock(&self.shared.state).consecutive_failures
    }

    /// The service, only while the gate is open.
    pub fn service(&self) -> Option<Arc<S>> {
        let state = lock(&self.shared.state);
        if state.diagnostic.is_some() {
            return None;
        }
        state.service.clone()
    }

    /// Whether the gate is closed because the root failed its probe.
    pub fn is_unreadable(&self) -> bool {
        lock(&self.shared.state).diagnostic.as_ref().is_some_and(Diagnostic::is_unreadable)
    }

    /// One probe pass. Never waits for initialization to finish.
    pub fn check(&self) {
        let _serial = lock(&self.check_gate);
        self.check_locked();
    }

    /// On-demand probe for a request that finds the root closed. Does nothing unless the gate is
    /// closed by an unreadable root, and skips the probe when one finished within `max_age`
    /// (including while this call waited for another check), so a burst of requests costs one
    /// probe. A failing probe leaves the root closed; a passing one reopens it immediately.
    pub fn recheck(&self, max_age: Duration) {
        if !self.is_unreadable() {
            return;
        }
        let _serial = lock(&self.check_gate);
        {
            let state = lock(&self.shared.state);
            let closed = state.diagnostic.as_ref().is_some_and(Diagnostic::is_unreadable);
            let fresh = state.last_probe_at.is_some_and(|at| at.elapsed() < max_age);
            if !closed || fresh {
                return;
            }
        }
        self.check_locked();
    }

    /// Probe pass body; the caller holds `check_gate`.
    fn check_locked(&self) {
        if lock(&self.shared.state).stopping {
            return;
        }
        let config = &self.shared.config;
        let outcome = self.shared.probe.probe(&config.path, config.probe_timeout);
        let probed_at = Instant::now();
        let path = config.path.display().to_string();
        let mut events = Vec::new();
        let hung_now = matches!(&outcome, ProbeOutcome::Wedged) || matches!(&outcome, ProbeOutcome::Failed { errno } if errno == "timeout");
        if !hung_now {
            lock(&self.shared.state).hung_logged = false;
        }
        if hung_now && !lock(&self.shared.state).hung_logged {
            // Name the phase that hung, so a stalled volume reads as `create` or `remove`, not a bare timeout.
            if let Some(hung) = self.shared.probe.hung() {
                lock(&self.shared.state).hung_logged = true;
                events.push(json!({
                    "type": "DATA_ROOT_PROBE_HUNG",
                    "path": path,
                    "phase": hung.phase,
                    "runningMs": hung.running_ms,
                    "timeoutMs": config.probe_timeout.as_millis() as u64,
                    "wedged": matches!(outcome, ProbeOutcome::Wedged),
                }));
            }
        }
        let mut spawn = false;
        let mut restored: Option<Arc<S>> = None;
        // `(errno, fresh)`: a wedged probe is a soft failure that adds no new evidence.
        let failure = match outcome {
            ProbeOutcome::Ok => None,
            ProbeOutcome::Failed { errno } => Some((errno, true)),
            ProbeOutcome::Wedged => Some(("timeout".to_owned(), false)),
        };
        {
            let mut state = lock(&self.shared.state);
            if state.stopping {
                return;
            }
            state.last_probe_at = Some(probed_at);
            match failure {
                Some((errno, fresh)) => {
                    if fresh {
                        state.consecutive_failures = state.consecutive_failures.saturating_add(1);
                    }
                    let since = *state.soft_since.get_or_insert(probed_at);
                    let hard = is_hard_errno(&errno);
                    let lasted_too_long = probed_at.saturating_duration_since(since) >= config.wedge_grace;
                    if hard || state.consecutive_failures >= config.failure_threshold || lasted_too_long {
                        let next = Diagnostic::unavailable(&path, &errno, state.has_been_readable);
                        let changed = state.diagnostic.as_ref().is_none_or(|previous| previous.code != next.code || previous.errno != next.errno);
                        state.diagnostic = Some(next.clone());
                        if changed {
                            events.push(lifecycle_event("DATA_ROOT_UNAVAILABLE", &next));
                        }
                    }
                }
                None => {
                    state.consecutive_failures = 0;
                    state.hung_logged = false;
                    state.soft_since = None;
                    state.has_been_readable = true;
                    if state.diagnostic.as_ref().is_some_and(Diagnostic::is_unreadable) {
                        events.push(json!({"type": "DATA_ROOT_RESTORED", "path": path}));
                        restored = state.service.clone();
                    }
                    state.diagnostic = if state.service.is_some() { None } else { Some(Diagnostic::initializing(&path)) };
                    spawn = state.service.is_none() && !state.initializing;
                    if spawn {
                        state.initializing = true;
                    }
                }
            }
        }
        for event in events {
            let _ = self.shared.sink.emit(event);
        }
        if let Some(service) = restored {
            service.data_root_restored();
        }
        if spawn {
            self.spawn_initializer();
        }
    }

    /// Blocks until a probe pass and any started initializer have finished.
    pub fn ready(&self) {
        self.check();
        self.join_initializer();
    }

    /// Runs [`check`](Self::check) every `config.interval` on a background thread.
    pub fn start_periodic(self: &Arc<Self>) {
        let mut slot = lock(&self.periodic);
        if slot.is_some() {
            return;
        }
        let (stop, stop_signal) = mpsc::channel::<()>();
        let monitor = Arc::clone(self);
        let interval = self.shared.config.interval;
        let spawned = thread::Builder::new().name("rk-data-root-periodic".to_owned()).spawn(move || {
            while let Err(RecvTimeoutError::Timeout) = stop_signal.recv_timeout(interval) {
                monitor.check();
            }
        });
        if let Ok(handle) = spawned {
            *slot = Some(Periodic { stop, handle });
        }
    }

    /// Stops periodic checks, waits for an in-flight check and initializer, then
    /// shuts the service down. Idempotent.
    pub fn shutdown(&self) {
        self.shutdown_bounded(THREAD_JOIN_WAIT, INITIALIZER_JOIN_WAIT);
    }

    /// [`shutdown_within`](Self::shutdown_within) with its own bound for the initializer (E2E L6-03): a factory that is merely slow
    /// (it starts the cache gateway, claims the singleton) must be waited for, because only then is what it created stopped and released;
    /// abandoning it left the gateway process running and the singleton lock behind with nobody to stop them until the next start.
    fn shutdown_bounded(&self, bound: Duration, initializer_bound: Duration) {
        {
            let mut state = lock(&self.shared.state);
            if state.stopping {
                return;
            }
            state.stopping = true;
        }
        let began = Instant::now();
        let periodic = lock(&self.periodic).take();
        if let Some(Periodic { stop, handle }) = periodic {
            drop(stop);
            let joined = join_bounded(handle, bound);
            self.shutdown_phase("periodic-join", began, joined);
        }
        let phase = Instant::now();
        let gate_free = wait_gate(&self.check_gate, bound);
        self.shutdown_phase("check-gate", phase, gate_free);
        let phase = Instant::now();
        let initializer = lock(&self.initializer).take();
        let joined = initializer.is_none_or(|handle| join_bounded(handle, initializer_bound));
        self.shutdown_phase("initializer-join", phase, joined);
        let phase = Instant::now();
        let service = lock(&self.shared.state).service.clone();
        if let Some(service) = service {
            service.shutdown();
        }
        self.shutdown_phase("service", phase, true);
    }

    fn shutdown_phase(&self, phase: &str, started: Instant, completed: bool) {
        let _ = self.shared.sink.emit(json!({
            "type": "SHUTDOWN_PHASE",
            "component": "data-root",
            "phase": phase,
            "ms": started.elapsed().as_millis() as u64,
            "timedOut": !completed,
        }));
    }

    fn spawn_initializer(&self) {
        self.join_initializer();
        let shared = Arc::clone(&self.shared);
        let spawned = thread::Builder::new().name("rk-data-root-init".to_owned()).spawn(move || run_initializer(&shared));
        match spawned {
            Ok(handle) => *lock(&self.initializer) = Some(handle),
            Err(_) => lock(&self.shared.state).initializing = false,
        }
    }

    fn join_initializer(&self) {
        let handle = lock(&self.initializer).take();
        if let Some(handle) = handle {
            let _ = handle.join();
        }
    }
}

fn run_initializer<S: DataService>(shared: &Shared<S>) {
    let created = (shared.factory)();
    let path = shared.config.path.display().to_string();
    let mut events = Vec::new();
    let mut discard = None;
    {
        let mut state = lock(&shared.state);
        state.initializing = false;
        match created {
            Ok(service) => {
                if state.stopping {
                    discard = Some(service);
                } else {
                    state.service = Some(Arc::new(service));
                    if state.diagnostic.as_ref().is_some_and(|d| d.code == CODE_INITIALIZING) {
                        state.diagnostic = None;
                    }
                }
            }
            Err(error) => {
                let diagnostic = Diagnostic::initialization_failed(&path, &error);
                events.push(lifecycle_event("DATA_ROOT_UNAVAILABLE", &diagnostic));
                state.diagnostic = Some(diagnostic);
            }
        }
    }
    if let Some(service) = discard {
        service.shutdown();
    }
    for event in events {
        let _ = shared.sink.emit(event);
    }
}

fn lifecycle_event(kind: &str, diagnostic: &Diagnostic) -> Value {
    let mut value = serde_json::to_value(diagnostic).unwrap_or_default();
    if let Some(fields) = value.as_object_mut() {
        fields.insert("type".to_owned(), Value::from(kind));
    }
    value
}

/// Longest shutdown waits on any one thread or in-flight check.
const THREAD_JOIN_WAIT: Duration = Duration::from_secs(3);

/// Longest shutdown waits for a service factory that is still creating the service. Longer than [`THREAD_JOIN_WAIT`]: a healthy start that is
/// merely slow finishes and is then shut down cleanly; only a wedged factory is abandoned, and a supervisor's own stop timeout (launchd 20 s)
/// stays above it.
const INITIALIZER_JOIN_WAIT: Duration = Duration::from_secs(15);

/// Joins `handle`, giving up after `bound`. Returns whether it finished. A timed-out join leaves a
/// detached helper thread behind, which is fine only because this is used on the way to exit.
fn join_bounded(handle: JoinHandle<()>, bound: Duration) -> bool {
    let (done, finished) = mpsc::channel::<()>();
    let helper = thread::Builder::new().name("rk-data-root-join".to_owned()).spawn(move || {
        let _ = handle.join();
        let _ = done.send(());
    });
    match helper {
        Ok(_) => finished.recv_timeout(bound).is_ok(),
        Err(_) => false,
    }
}

/// Waits up to `bound` for any in-flight check to release `gate`. Returns whether it was free.
fn wait_gate(gate: &Mutex<()>, bound: Duration) -> bool {
    let deadline = Instant::now() + bound;
    loop {
        match gate.try_lock() {
            Ok(_) => return true,
            Err(std::sync::TryLockError::Poisoned(_)) => return true,
            Err(std::sync::TryLockError::WouldBlock) => {}
        }
        if Instant::now() >= deadline {
            return false;
        }
        thread::sleep(Duration::from_millis(5));
    }
}

/// Startup check for `externalRoot.volumeId` (issue #64). `configured` is the config value and
/// `discovered` the identity of the volume now holding the data root (`discover_managed_volume`
/// in rustright-config). The placeholders written by an unfinished bootstrap (`unknown`, empty)
/// and a platform that cannot report an identity (`None`) are not a mismatch: nothing can be
/// proven either way, and the returned `VolumeCheck` says which case applied so the caller can log it.
/// A differing identity refuses with `EXTERNAL_ROOT_UNREADABLE`: the configured volume is not
/// the one mounted at the path, so building on it would write to the wrong disk.
pub fn verify_volume_identity(configured: &str, discovered: Option<&str>) -> RkResult<VolumeCheck> {
    let configured = configured.trim();
    if configured.is_empty() || configured.eq_ignore_ascii_case("unknown") {
        return Ok(VolumeCheck::ConfiguredUnset);
    }
    match discovered.map(str::trim) {
        None | Some("") => Ok(VolumeCheck::NotDiscoverable),
        Some(found) if found.eq_ignore_ascii_case(configured) => Ok(VolumeCheck::Verified),
        Some(found) => Err(RkError::coded(ErrorCode::ExternalRootUnreadable, format!("data root volume identity {found} does not match configured externalRoot.volumeId {configured}"))),
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum VolumeCheck {
    Verified,
    /// The configured id is a placeholder (`unknown`) or empty, so there is nothing to compare.
    ConfiguredUnset,
    /// The platform could not report an identity for the data root.
    NotDiscoverable,
}
