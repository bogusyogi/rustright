//! Process identity, contained process trees, reap verification, resource
//! telemetry and the thin-broker singleton guard.
//!
//! Containment and child reaping come
//! from `rustright-process`; group verification, identity and telemetry are local.

mod boot;
#[cfg(unix)]
mod exit_watch;
mod identity;
mod owned;
#[cfg(unix)]
mod owned_identity;
mod process_handle;
#[cfg(unix)]
mod process_unix;
#[cfg(windows)]
mod process_windows;
#[cfg(windows)]
mod spawn_windows;
#[cfg(unix)]
mod unix_child;
// The strict scan's lineage rule: pure, so its tests run on every host; only the macOS scan applies it.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
mod lineage;
mod priority;
pub mod probe;
mod resource_telemetry;
mod singleton;
mod space;
mod survivors;
#[cfg(target_os = "linux")]
mod survivors_linux;
pub mod token_pool;
mod tree;
mod windows_dacl;
pub mod write_confine;

#[cfg(target_os = "macos")]
mod macos;
#[cfg(unix)]
mod unix;
#[cfg(windows)]
mod windows;

pub use boot::{boot_identity, boot_identity_of};
pub use identity::{
    identity_state, identity_token_holds, identity_token_matches, identity_token_state, is_same_process, node_identity_token, node_identity_token_utc, parent_pid, probe_pid, process_identity,
    IdentityState, IdentityTokenState, PidProbe,
};
#[cfg(target_os = "macos")]
pub use macos::exec_disclaimed;
pub use owned::{
    AdoptedProcess, JobAssignmentFailure, JobAssignmentMode, OwnedChild, OwnedCommand, RawHandleOrFd, ReapOutcome, SpawnFailure, TerminationOptions, UnixContainment, WaitOutcome,
    DEFAULT_DROP_REAP_TIMEOUT, DEFAULT_ENV_ALLOWLIST,
};
pub use priority::lower_process_priority;
pub use process_handle::ProcessHandle;
#[cfg(unix)]
pub use process_unix::sweep_inherited_fds;
#[cfg(windows)]
pub use process_windows::{job_object_empty, JobHandle, ReapTimeout};
pub use resource_telemetry::{safe_resource_snapshot, summarize_build_resources, BuildResourceInputs};
pub use singleton::{acquire_thin_broker_singleton, thin_broker_singleton_holder, SingletonError, SingletonGuard, SingletonOwner};
pub use space::{volume_space, VolumeSpace};
#[cfg(windows)]
pub use spawn_windows::{with_windows_spawn_lock, WindowsChild, WindowsSpawnConfig, WindowsStdio};
pub use survivors::{job_coalition, marked_survivors, marked_survivors_strict, LineageAnchors};
pub use tree::{reap_persisted, set_disclaim_trampoline, ContainedProcess, PersistedTree, ReapReport, StartGate, StdinMode, DISCLAIM_EXEC_FLAG};
#[cfg(unix)]
pub use unix_child::UnixChild;
#[cfg(windows)]
pub use windows::live_descendants;
pub use windows_dacl::secure_process_default_dacl;

/// Host memory the OS can hand out without swapping. macOS: free plus inactive pages (free already includes
/// speculative pages on Darwin; purgeable pages are not added, so the figure is conservative). Windows:
/// `GlobalMemoryStatusEx.ullAvailPhys`. Other hosts report `Unsupported`; callers treat that as unknown.
pub fn host_available_memory_bytes() -> std::io::Result<u64> {
    #[cfg(target_os = "macos")]
    {
        macos::host_available_memory_bytes()
    }
    #[cfg(windows)]
    {
        windows::host_available_memory_bytes()
    }
    #[cfg(not(any(target_os = "macos", windows)))]
    {
        Err(std::io::Error::from(std::io::ErrorKind::Unsupported))
    }
}
