//! The service-control contract shared by the launchd (macOS) and scheduled-task (Windows)
//! backends. Activation and cutover call only these methods, so both platforms run one
//! orchestration and differ only in how they start, stop and probe the broker.
//!
//! Node counterparts: the `restartService`, `probeService`, `processProbe`,
//! `rollbackService` and `stopService` callbacks of `runtime-cutover-macos.mjs` and
//! `runtime-cutover-windows.mjs`.

use rustright_core::RkResult;
use rustright_protocol::RuntimeIdentity;
use std::path::PathBuf;

/// A running broker as the service reports it: its PID and the identity its handshake proved.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ServiceInstance {
    pub pid: i64,
    pub runtime_identity: Option<RuntimeIdentity>,
}

/// What the process table says about a PID: whether it is alive and which runtime it executes.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct ProcessState {
    pub alive: bool,
    pub runtime_path: Option<PathBuf>,
}

/// Result of rolling a service back to the prior runtime.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RollbackOutcome {
    pub pid: Option<i64>,
    /// The prior runtime predates the manifest protocol. The service is left stopped, so
    /// legacy admission stays closed (Node "first cutover rollback keeps legacy admission stopped").
    pub legacy: bool,
    pub stopped: bool,
}

/// Proof that the managed broker stopped and its listener is closed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StopProof {
    pub target: String,
    pub listener_open: bool,
}

/// A candidate runtime about to be activated.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ActivationCandidate {
    pub dir: PathBuf,
    pub identity: RuntimeIdentity,
}

/// Service control for one platform. Every method is synchronous and may run commands
/// through an injected runner.
pub trait Service {
    /// Whether the per-user service domain exists (a GUI login session on macOS).
    fn domain_available(&self) -> RkResult<bool>;

    /// Stops the managed broker and proves its listener is closed. Node `stopManaged` / `stopService`.
    fn stop(&self) -> RkResult<StopProof>;

    /// Starts the managed broker from the fixed `runtime` directory. Node `restartManaged`.
    fn start(&self) -> RkResult<()>;

    /// Writes the platform definition before the switch, if the platform needs one. The definitions
    /// name the fixed `runtime` path, so they do not depend on the candidate.
    fn install_definition(&self) -> RkResult<()>;

    /// Starts the candidate and waits for a new PID and a matching handshake. Node `restartService`.
    fn restart_candidate(&self, candidate: &ActivationCandidate, timeout_ms: u64) -> RkResult<ServiceInstance>;

    /// Re-proves the running candidate after the switch. Node `probeService`.
    fn probe_candidate(&self, candidate: &ActivationCandidate, restart: &ServiceInstance, timeout_ms: u64) -> RkResult<ServiceInstance>;

    /// Reads the process table for `pid`. Node `processProbe`.
    fn process_state(&self, pid: i64, runtime_dir: &std::path::Path) -> RkResult<ProcessState>;

    /// Restarts the prior runtime after a failed activation. `prior` is `None` when nothing was selected before.
    fn rollback(&self, prior: Option<&str>, timeout_ms: u64) -> RkResult<RollbackOutcome>;

    /// Removes the service definition this instance names: the macOS plist and its loaded job, or the
    /// Windows scheduled task. The migrating cutover calls it on the pre-rename service once the new
    /// one is live. A definition that is already gone is not an error. The default does nothing.
    fn remove_definition(&self) -> RkResult<()> {
        Ok(())
    }

    /// Registers again the definition files as they are on disk now: the Windows scheduled task from its task XML. A
    /// rollback calls it after the prior task XML is restored, so the task runs as the prior definition says (BR14 set
    /// the priority to 5; the rollback puts back the prior 7). The default does nothing.
    fn reregister_definition(&self) -> RkResult<()> {
        Ok(())
    }
}
