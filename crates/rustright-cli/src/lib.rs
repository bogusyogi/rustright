//! RustRight client: the `rustright` CLI and managed agent shims.
//!
//! There is no async runtime, so startup stays in milliseconds.

pub mod cli;
pub mod client;
pub mod credential;
pub mod cutover;
pub mod deps_report;
pub mod doctor;
pub mod exit_status;
pub mod install;
pub mod prune;
pub mod queue;
pub mod quiet;
pub mod runtime;
pub mod shims;
pub mod signals;
pub mod storage_cli;
pub mod stray;
pub mod trampoline;
pub mod verify;
