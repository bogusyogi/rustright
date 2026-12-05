//! Broker scheduling, mandatory gate/Class A compile admission & durable process ownership.
//! Nested compiler descendants inherit a verified admitted parent's gate binding.
//! Process containment, restart reconciliation, cancellation & signed receipts remain.
//! Legacy snapshot ownership is read only to prove old writers gone.

mod admission;
mod admit;
mod assemble;
pub mod attestation;
mod blocking;
mod cache_handle;
mod cargo_output;
mod contained;
mod gateway;
mod history_file;
mod job;
mod legacy_ownership;
mod limits;
mod native_host;
mod observed_peaks;
mod periodic;
mod ports;
mod recovery;
mod sampling;
mod service;
mod snapshot_guard;
mod snapshot_paths;
mod snapshot_tree;
mod storage_paths;
mod survivors;
mod toolchain_prune;
mod version_probe;

pub use assemble::*;
pub use contained::ContainedRunner;
pub use gateway::{reap_recorded_gateway, reconcile_recorded_gateway, ContainedGatewayLauncher, RecordedGateway};
pub use native_host::{ProcessNativeHost, NATIVE_OUTPUT_LIMIT, STREAM_DRAIN};
pub use ports::{
    resolve_repository_root, CargoLocateResolver, FreeSpace, ProcessEvent, ProcessRunner, ResolvedWorkspace, RunningProcess, SpawnSpec, StreamKind, SystemFreeSpace, WorkspaceResolver,
    CONTAINMENT_UNAVAILABLE,
};
pub use service::{persisted_reaper, InternalDiskFloor, JobService, JobServiceDeps, Reaper, UnavailableQueue, RETAINED_TERMINAL_JOBS, STALL_SAMPLE_MS};

mod target_state;
