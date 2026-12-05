//! Types shared by every RustRight crate. Keep this crate dependency-light:
//! it must never pull in tokio or platform APIs.

pub mod fs;
#[cfg(windows)]
mod fs_windows;
pub mod layout;
pub mod spawn;

use serde::{Deserialize, Serialize};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;

/// A process identified by PID *and* start time. PID alone is never proof of
/// identity because PIDs are reused (architecture §6).
///
/// `native` is extra evidence taken from the live process when its owner spawned it. It is not part of the identity's equality or hash:
/// two values that name the same pid and start time are equal whether or not one of them carries it.
#[derive(Debug, Clone, Copy, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ProcessIdentity {
    pub pid: u32,
    /// Platform start time in milliseconds since the Unix epoch, or `None`
    /// when the platform could not report it. `None` must be treated
    /// conservatively: it never proves death or reuse.
    pub start_time_ms: Option<u64>,
    /// The kernel's own name for this one process, when its owner could read it at spawn. A restarted owner checks it against the
    /// process at `pid` before it signals anything. Records written without it still load.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub native: Option<NativeIdentity>,
}

impl PartialEq for ProcessIdentity {
    fn eq(&self, other: &Self) -> bool {
        self.pid == other.pid && self.start_time_ms == other.start_time_ms
    }
}

impl Eq for ProcessIdentity {}

impl std::hash::Hash for ProcessIdentity {
    fn hash<H: std::hash::Hasher>(&self, state: &mut H) {
        self.pid.hash(state);
        self.start_time_ms.hash(state);
    }
}

/// A kernel-level process identity that outlives the owner that read it, for the platforms that have one.
///
/// Linux has none: a process descriptor cannot outlive its owner, so a restarted Linux owner binds a fresh descriptor to the process at the
/// recorded pid and requires the recorded start time of that same process.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(tag = "platform", rename_all = "lowercase", rename_all_fields = "camelCase")]
pub enum NativeIdentity {
    /// The boot and the kernel's `unique_id` of the process. `unique_id` is stable across `exec` and never given to a reused pid; the
    /// audit token's `pid_version` is not recorded because every `exec` changes it.
    Macos { boot_identity: u64, unique_id: u64 },
}

/// Outcome of trying to prove a process tree is gone.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum ReapState {
    /// Every member is verified dead (or its PID was verified reused).
    Reaped,
    /// Death could not be proven; ownership must be preserved.
    ReapPending,
}

/// A wire error code carried as `code`.
/// Shared codes are associated constants; a crate may define its own
/// code with [`ErrorCode::new`] so no specific code is ever flattened.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct ErrorCode(&'static str);

#[allow(non_upper_case_globals)]
impl ErrorCode {
    pub const ActivationPending: ErrorCode = ErrorCode("RK_ACTIVATION_PENDING");
    pub const ActivationFenceInvalid: ErrorCode = ErrorCode("RK_ACTIVATION_FENCE_INVALID");
    pub const CutoverDrainPending: ErrorCode = ErrorCode("RK_CUTOVER_DRAIN_PENDING");
    pub const StorageFloor: ErrorCode = ErrorCode("RK_STORAGE_FLOOR");
    pub const RuntimeChanged: ErrorCode = ErrorCode("RK_RUNTIME_CHANGED");
    pub const ExternalRootUnreadable: ErrorCode = ErrorCode("EXTERNAL_ROOT_UNREADABLE");
    pub const CacheAdmissionBlocked: ErrorCode = ErrorCode("CACHE_ADMISSION_BLOCKED");
    pub const ToolChanged: ErrorCode = ErrorCode("TOOL_CHANGED");
    pub const PolicyDenied: ErrorCode = ErrorCode("RK_POLICY_DENIED");
    pub const ConfigInvalid: ErrorCode = ErrorCode("RK_CONFIG_INVALID");
    pub const GenerationPinned: ErrorCode = ErrorCode("RK_GENERATION_PINNED");

    pub const fn new(code: &'static str) -> Self {
        Self(code)
    }
    pub const fn as_str(self) -> &'static str {
        self.0
    }
}

impl std::fmt::Display for ErrorCode {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.0)
    }
}

impl Serialize for ErrorCode {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(self.0)
    }
}

/// An error with an optional wire code. Every crate may return this at its
/// public boundary; internal errors convert into it.
#[derive(Debug, Clone, thiserror::Error)]
#[error("{message}")]
pub struct RkError {
    pub code: Option<ErrorCode>,
    pub message: String,
}

impl RkError {
    pub fn new(message: impl Into<String>) -> Self {
        Self { code: None, message: message.into() }
    }
    pub fn coded(code: ErrorCode, message: impl Into<String>) -> Self {
        Self { code: Some(code), message: message.into() }
    }
}

pub type RkResult<T> = Result<T, RkError>;

/// Injectable wall clock in Unix milliseconds. Tests use [`ManualClock`];
/// production uses [`SystemClock`].
pub trait Clock: Send + Sync + 'static {
    fn now_ms(&self) -> u64;
}

#[derive(Debug, Default, Clone, Copy)]
pub struct SystemClock;

impl Clock for SystemClock {
    fn now_ms(&self) -> u64 {
        system_now_ms()
    }
}

/// Milliseconds since the Unix epoch on the system clock, for callers that have no [`Clock`] of their own. `0` when the clock reads
/// before the epoch.
pub fn system_now_ms() -> u64 {
    std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|age| u64::try_from(age.as_millis()).unwrap_or(u64::MAX)).unwrap_or(0)
}

/// Lowercase hex SHA-256 of `bytes`.
pub fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::{Digest, Sha256};
    hex::encode(Sha256::digest(bytes))
}

/// Locks `mutex`, recovering the guard when a panicking holder poisoned it: every state this guards stays valid after a panic, so a poisoned
/// lock must not take the rest of the process down with it.
pub fn lock<T>(mutex: &std::sync::Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(std::sync::PoisonError::into_inner)
}

#[derive(Debug, Default, Clone)]
pub struct ManualClock(Arc<AtomicU64>);

impl ManualClock {
    pub fn new(start_ms: u64) -> Self {
        Self(Arc::new(AtomicU64::new(start_ms)))
    }
    pub fn advance(&self, ms: u64) {
        self.0.fetch_add(ms, Ordering::SeqCst);
    }
    pub fn set(&self, ms: u64) {
        self.0.store(ms, Ordering::SeqCst);
    }
}

impl Clock for ManualClock {
    fn now_ms(&self) -> u64 {
        self.0.load(Ordering::SeqCst)
    }
}

/// ISO-8601 UTC with milliseconds.
/// Every on-disk/log `at` field uses this.
pub fn iso8601_utc_millis(ms: u64) -> String {
    let secs = (ms / 1000) as i64;
    let (days, of_day) = (secs.div_euclid(86_400), secs.rem_euclid(86_400));
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    format!("{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}.{:03}Z", of_day / 3600, (of_day % 3600) / 60, of_day % 60, ms % 1000)
}

/// Removes the Windows verbatim prefix that `std::fs::canonicalize` adds, giving the
/// plain form: `\\?\D:\x` becomes `D:\x` and `\\?\UNC\server\share`
/// becomes `\\server\share`. Any other string, including other verbatim forms such as
/// `\\?\Volume{..}`, is returned unchanged. Pure string logic, identical on every host.
pub fn strip_verbatim_prefix(path: &str) -> String {
    if let Some(unc) = path.strip_prefix(r"\\?\UNC\") {
        return format!(r"\\{unc}");
    }
    if let Some(rest) = path.strip_prefix(r"\\?\") {
        let bytes = rest.as_bytes();
        if bytes.len() >= 2 && bytes[0].is_ascii_alphabetic() && bytes[1] == b':' && (bytes.len() == 2 || bytes[2] == b'\\') {
            return rest.to_owned();
        }
    }
    path.to_owned()
}

/// [`strip_verbatim_prefix`] for a path. A path that is not UTF-8 is returned unchanged.
pub fn strip_verbatim_path(path: &std::path::Path) -> std::path::PathBuf {
    match path.to_str() {
        Some(text) => std::path::PathBuf::from(strip_verbatim_prefix(text)),
        None => path.to_path_buf(),
    }
}

/// `std::fs::canonicalize` without the verbatim prefix. Every canonical
/// path that feeds a workspace key, receipt or child working directory goes through this,
/// so a Windows root hashes and compares the same wherever it was resolved.
pub fn canonicalize(path: impl AsRef<std::path::Path>) -> std::io::Result<std::path::PathBuf> {
    Ok(strip_verbatim_path(&std::fs::canonicalize(path)?))
}
