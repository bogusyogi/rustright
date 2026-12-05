//! Runtime cutover handling.
//!
//! A submit may ride out a cutover: a drain rejection, or the broker briefly
//! unavailable while a cutover fence names a live process, is retried until the
//! wait budget runs out. A digest mismatch after a wait means the runtime
//! changed underneath the client, which must rerun on the current runtime.
//!
//! Once a client has entered the wait, every transient endpoint failure is "still cutting over":
//! the endpoint vanishing during the restart gap (pipe or socket not found, refused), the data
//! root still initializing, and a digest mismatch against a half-switched runtime. They are
//! retried until the wait budget runs out; only then does the client give up (a digest mismatch
//! hands off to the runtime-current client as `RK_RUNTIME_CHANGED`).

//!
//! How long a client waits is the fence's own absolute deadline (`deadlineMs`, switch and rollback included), capped by
//! `RUSTRIGHT_CUTOVER_WAIT_MS` when that is set. A fence with no deadline (an old-schema fence) leaves the client's own
//! wait ([`DEFAULT_CUTOVER_WAIT_MS`]) as the only bound, and the timeout message says so. Whether a fence still holds is
//! decided by its owner's identity (pid plus start time), never by file age: only a positively dead owner releases it.

use rustright_core::{Clock, ErrorCode, RkError, RkResult};
use std::collections::BTreeMap;
use std::io;
use std::path::Path;

/// `RK_RUNTIME_CHANGED`: the caller must rerun on the current runtime client.
pub const RUNTIME_CHANGED: ErrorCode = ErrorCode::RuntimeChanged;

/// Default cutover wait budget: 20 minutes.
pub const DEFAULT_CUTOVER_WAIT_MS: u64 = 20 * 60_000;

/// Delay between submit attempts while waiting out a cutover.
pub const CUTOVER_RETRY_MS: u64 = 2_000;

/// `RUSTRIGHT_CUTOVER_WAIT_MS` as read here: a safe non-negative integer,
/// else the default. An empty value is 0.
pub fn cutover_wait_ms(environment: &BTreeMap<String, String>) -> u64 {
    cutover_wait_override_ms(environment).unwrap_or(DEFAULT_CUTOVER_WAIT_MS)
}

/// The client's own wait cap when `RUSTRIGHT_CUTOVER_WAIT_MS` names one; `None` when it is unset or not a safe
/// non-negative integer, so the fence's deadline (else the default) decides.
pub fn cutover_wait_override_ms(environment: &BTreeMap<String, String>) -> Option<u64> {
    let raw = crate::shims::env_var(environment, "RUSTRIGHT_CUTOVER_WAIT_MS")?;
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Some(0);
    }
    trimmed.parse::<u64>().ok().filter(|value| *value <= MAX_SAFE_INTEGER)
}

const MAX_SAFE_INTEGER: u64 = 9_007_199_254_740_991;

/// The instant (Unix ms) a wait that began at `started` ends: the fence's absolute deadline once one has been seen
/// (capped by the client's explicit wait), else the client's own wait from `started`.
fn effective_deadline(started: u64, explicit_wait_ms: Option<u64>, fence_deadline_ms: Option<u64>) -> u64 {
    let own = started.saturating_add(explicit_wait_ms.unwrap_or(DEFAULT_CUTOVER_WAIT_MS));
    match (fence_deadline_ms, explicit_wait_ms) {
        (Some(fence), Some(_)) => fence.min(own),
        (Some(fence), None) => fence,
        (None, _) => own,
    }
}

/// Submits through a cutover with the client's own wait budget. `submit` is one attempt. `sleep` and `clock` are
/// injected so tests can run the wait budget without real time.
pub fn submit_across_cutover<T>(
    clock: &dyn Clock,
    wait_ms: u64,
    in_cutover: &dyn Fn() -> bool,
    sleep: &mut dyn FnMut(u64),
    on_waiting: &mut dyn FnMut(&str),
    submit: &mut dyn FnMut() -> RkResult<T>,
) -> RkResult<T> {
    submit_across_cutover_bounded(clock, Some(wait_ms), &|| None, in_cutover, &|| false, sleep, on_waiting, submit)
}

/// [`submit_across_cutover`] bounded by the fence: `fence_deadline` reports the live fence's absolute deadline (Unix
/// ms) when it has one, and the wait ends there. The last deadline seen is kept across the restart gap, when the
/// fence is briefly gone. `explicit_wait_ms` (from [`cutover_wait_override_ms`]) caps it; `None` leaves the fence
/// in charge, and with no fence deadline either the wait is [`DEFAULT_CUTOVER_WAIT_MS`] and the timeout says so.
/// `runtime_replaced` says the current runtime's manifest identity is no longer the one submitted with
/// ([`crate::runtime::runtime_changed_since`]): a digest mismatch then ends the wait at once, first attempt or not,
/// as `RK_RUNTIME_CHANGED`, so the hand-off runs instead of the client stalling to the fence deadline (#211).
#[allow(clippy::too_many_arguments)]
pub fn submit_across_cutover_bounded<T>(
    clock: &dyn Clock,
    explicit_wait_ms: Option<u64>,
    fence_deadline: &dyn Fn() -> Option<u64>,
    in_cutover: &dyn Fn() -> bool,
    runtime_replaced: &dyn Fn() -> bool,
    sleep: &mut dyn FnMut(u64),
    on_waiting: &mut dyn FnMut(&str),
    submit: &mut dyn FnMut() -> RkResult<T>,
) -> RkResult<T> {
    let started = clock.now_ms();
    let mut fence_seen: Option<u64> = None;
    let mut waiting = false;
    let mut runtime_changed = false;
    loop {
        let error = match submit() {
            Ok(value) => return Ok(value),
            Err(error) => error,
        };
        if let Some(deadline) = fence_deadline() {
            fence_seen = Some(deadline);
        }
        let deadline = effective_deadline(started, explicit_wait_ms, fence_seen);
        let text = error.message.clone();
        let lower = text.to_lowercase();
        let mismatch = lower.contains("client/broker runtime digest mismatch");
        // The runtime this client submitted with is not the installed one: no retry can match it, so hand off now.
        if mismatch && runtime_replaced() {
            return Err(RkError::coded(RUNTIME_CHANGED, "RustRight broker runtime changed; rerun with the current runtime client"));
        }
        // Before the first wait only a drain refusal, or an absent endpoint while a live fence
        // says a cutover is running, starts it. Afterwards any transient failure continues it.
        let lease_pending = error.code.is_some_and(|code| code.as_str() == "RK_SNAPSHOT_LEASE_PENDING");
        let retryable = if waiting {
            lease_pending || mismatch || is_drain_pending(&lower) || is_transient_endpoint_error(&error, &lower)
        } else {
            lease_pending || is_drain_pending(&lower) || (is_endpoint_absent(&error, &lower) && in_cutover())
        };
        if mismatch && waiting {
            runtime_changed = true;
        } else if waiting && !mismatch {
            runtime_changed = false;
        }
        if !retryable || clock.now_ms() >= deadline {
            if mismatch && waiting {
                return Err(RkError::coded(RUNTIME_CHANGED, "RustRight broker runtime changed; rerun with the current runtime client"));
            }
            if waiting && retryable {
                let state = if runtime_changed { "runtime changed" } else { "broker still unavailable" };
                let bound = match fence_seen {
                    Some(fence) => format!("by the fence deadline (unix ms {fence})"),
                    None => format!("within the {}ms cutover wait; the fence recorded no deadline", explicit_wait_ms.unwrap_or(DEFAULT_CUTOVER_WAIT_MS)),
                };
                return Err(RkError::new(format!("RustRight runtime cutover did not finish {bound} ({state}); last error: {text}")));
            }
            return Err(error);
        }
        if !waiting {
            waiting = true;
            on_waiting(&text);
        }
        sleep(CUTOVER_RETRY_MS);
    }
}

/// Endpoint discovery through a cutover: while a live fence says a runtime is being swapped, a socket that is not
/// there yet (the stop-and-restart gap) is waited for instead of failing the command (rustright#114).
pub fn endpoint_across_cutover(
    clock: &dyn Clock,
    wait_ms: u64,
    in_cutover: &dyn Fn() -> bool,
    sleep: &mut dyn FnMut(u64),
    on_waiting: &mut dyn FnMut(&str),
    discover: &mut dyn FnMut() -> RkResult<String>,
) -> RkResult<String> {
    endpoint_across_cutover_bounded(clock, Some(wait_ms), &|| None, in_cutover, sleep, on_waiting, discover)
}

/// [`endpoint_across_cutover`] bounded by the fence's absolute deadline, as [`submit_across_cutover_bounded`] is.
pub fn endpoint_across_cutover_bounded(
    clock: &dyn Clock,
    explicit_wait_ms: Option<u64>,
    fence_deadline: &dyn Fn() -> Option<u64>,
    in_cutover: &dyn Fn() -> bool,
    sleep: &mut dyn FnMut(u64),
    on_waiting: &mut dyn FnMut(&str),
    discover: &mut dyn FnMut() -> RkResult<String>,
) -> RkResult<String> {
    let started = clock.now_ms();
    let mut fence_seen: Option<u64> = None;
    let mut waiting = false;
    loop {
        let error = match discover() {
            Ok(endpoint) => return Ok(endpoint),
            Err(error) => error,
        };
        if let Some(deadline) = fence_deadline() {
            fence_seen = Some(deadline);
        }
        let deadline = effective_deadline(started, explicit_wait_ms, fence_seen);
        if !is_endpoint_absent(&error, &error.message.to_lowercase()) || clock.now_ms() >= deadline || !in_cutover() {
            return Err(error);
        }
        if !waiting {
            waiting = true;
            on_waiting(&error.message);
        }
        sleep(CUTOVER_RETRY_MS);
    }
}

/// [`cutover_in_progress`] under any of `roots`. The runtime has had its own root since the 55fc2c8 migration, so
/// the client binary's parent is no longer the control root that holds the fence.
pub fn cutover_in_progress_under(roots: &[std::path::PathBuf]) -> bool {
    roots.iter().any(|root| cutover_in_progress(root))
}

fn is_drain_pending(lower: &str) -> bool {
    lower.contains("runtime cutover drain is pending")
}

/// The endpoint is not there or refuses connections.
fn is_endpoint_absent(error: &RkError, lower: &str) -> bool {
    error.code.is_some_and(|code| code.as_str() == "RK_BROKER_UNAVAILABLE")
        || lower.contains("broker unavailable")
        || lower.contains("rk_broker_unavailable")
        || lower.contains("cannot find the file")
        || lower.contains("cannot find the path")
        || lower.contains("os error 2")
        || lower.contains("no such file")
        || lower.contains("connection refused")
        || lower.contains("os error 61")
        || lower.contains("os error 111")
}

/// Everything a restart can produce while the new runtime comes up.
fn is_transient_endpoint_error(error: &RkError, lower: &str) -> bool {
    is_endpoint_absent(error, lower)
        || lower.contains("rk_data_root_initializing")
        || lower.contains("runtime activation is pending")
        || lower.contains("data_root_unavailable")
        || lower.contains("external_root_unreadable")
        || lower.contains("all pipe instances are busy")
        || lower.contains("broken pipe")
        || lower.contains("connection reset")
}

/// What the fence's recorded owner is now. Only `Dead` releases the fence.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum FenceOwner {
    Live,
    Dead,
    /// Alive, but its identity cannot be checked (old-schema fence, unreadable start time): never age-stolen.
    Unknown,
}

/// A fence that still holds, and the absolute deadline (Unix ms) it recorded; `None` on an old-schema fence.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct HeldFence {
    pub deadline_ms: Option<u64>,
}

/// `cutoverInProgress`: a fence file at `<external_root>/build-control/state/cutover-drain.json` (`rightkit-build-control` on a root that has not migrated) whose owner is
/// not positively dead.
pub fn cutover_in_progress(external_root: &Path) -> bool {
    held_fence(external_root).is_some()
}

/// The fence under `external_root` while its owner is not positively dead, with the deadline it recorded.
pub fn held_fence(external_root: &Path) -> Option<HeldFence> {
    held_fence_with(external_root, &|path| std::fs::read_to_string(path), &process_alive, &fence_start_time_ms)
}

/// The deadline (Unix ms) a client should wait until across all `roots`: the latest recorded by a held fence, and
/// `None` when no fence holds or any held fence recorded none. Unknown stays unknown, never a guessed deadline.
pub fn cutover_deadline_under(roots: &[std::path::PathBuf]) -> Option<u64> {
    let held: Vec<HeldFence> = roots.iter().filter_map(|root| held_fence(root)).collect();
    if held.is_empty() {
        return None;
    }
    held.iter().map(|fence| fence.deadline_ms).collect::<Option<Vec<u64>>>()?.into_iter().max()
}

/// [`cutover_in_progress`] with the file read and liveness probe injected. Without a start-time probe an alive owner is
/// `Unknown`, which still holds.
pub fn cutover_in_progress_with(external_root: &Path, read: &dyn Fn(&Path) -> io::Result<String>, alive: &dyn Fn(i64) -> bool) -> bool {
    held_fence_with(external_root, read, alive, &|_| None).is_some()
}

/// [`held_fence`] with the file read, liveness and start-time probes injected. An unreadable or invalid fence holds
/// nothing, as before.
pub fn held_fence_with(external_root: &Path, read: &dyn Fn(&Path) -> io::Result<String>, alive: &dyn Fn(i64) -> bool, start_time: &dyn Fn(i64) -> Option<u64>) -> Option<HeldFence> {
    let fence_path = rustright_core::layout::build_dir(external_root).join("state").join("cutover-drain.json");
    let text = read(&fence_path).ok()?;
    let fence = serde_json::from_str::<serde_json::Value>(&text).ok()?;
    let pid = fence.get("pid").and_then(serde_json::Value::as_i64).filter(|pid| pid.unsigned_abs() <= MAX_SAFE_INTEGER)?;
    let recorded_start = fence.get("ownerStartMs").and_then(serde_json::Value::as_u64);
    let owner = if pid <= 0 {
        FenceOwner::Unknown
    } else if !alive(pid) {
        FenceOwner::Dead
    } else {
        match (recorded_start, start_time(pid)) {
            (Some(recorded), Some(observed)) if recorded == observed => FenceOwner::Live,
            (Some(_), Some(_)) => FenceOwner::Dead,
            _ => FenceOwner::Unknown,
        }
    };
    (owner != FenceOwner::Dead).then(|| HeldFence { deadline_ms: fence.get("deadlineMs").and_then(serde_json::Value::as_u64) })
}

/// Start time of the pid from the shared process-identity reader; `None` when unreadable.
fn fence_start_time_ms(pid: i64) -> Option<u64> {
    rustright_process::process_identity(u32::try_from(pid).ok()?).start_time_ms
}

/// `kill(pid, 0)`: alive, or alive but owned by someone else (EPERM).
#[cfg(unix)]
fn process_alive(pid: i64) -> bool {
    let Ok(pid) = i32::try_from(pid) else {
        return false;
    };
    // SAFETY: signal 0 performs only the existence and permission check and sends nothing.
    let status = unsafe { libc::kill(pid, 0) };
    status == 0 || io::Error::last_os_error().raw_os_error() == Some(libc::EPERM)
}

/// Windows liveness: `OpenProcess` + `GetExitCodeProcess`. A pid that cannot be opened is dead, unless
/// access was denied (alive, owned by someone else). Pid reuse is told apart by the fence's recorded owner start time.
#[cfg(windows)]
fn process_alive(pid: i64) -> bool {
    use std::ffi::c_void;
    const PROCESS_QUERY_LIMITED_INFORMATION: u32 = 0x1000;
    const STILL_ACTIVE: u32 = 259;
    const ERROR_ACCESS_DENIED: i32 = 5;
    extern "system" {
        fn OpenProcess(access: u32, inherit: i32, pid: u32) -> *mut c_void;
        fn GetExitCodeProcess(handle: *mut c_void, code: *mut u32) -> i32;
        fn CloseHandle(handle: *mut c_void) -> i32;
    }
    let Ok(pid) = u32::try_from(pid) else {
        return false;
    };
    if pid == 0 {
        return false;
    }
    // SAFETY: plain Win32 calls; the handle is closed before returning and `code` outlives the call.
    unsafe {
        let handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if handle.is_null() {
            return io::Error::last_os_error().raw_os_error() == Some(ERROR_ACCESS_DENIED);
        }
        let mut code = 0u32;
        let ok = GetExitCodeProcess(handle, &mut code);
        CloseHandle(handle);
        ok == 0 || code == STILL_ACTIVE
    }
}

#[cfg(all(not(unix), not(windows)))]
fn process_alive(_pid: i64) -> bool {
    true
}
