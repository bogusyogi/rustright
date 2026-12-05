//! Broker-owned sccache gateway containment.
//!
//! The gateway must die with its broker. A plain `std::process::Child` does not: a hard-killed
//! broker left its gateway holding the endpoint, which broke the next broker on the same
//! roots. [`ContainedGatewayLauncher`] spawns the gateway through
//! `rustright_process::ContainedProcess` instead.
//!
//! - Windows: the gateway is assigned to a kill-on-close Job Object whose only handle the broker
//!   holds, so `TerminateProcess` or a crash of the broker kills the gateway with it.
//! - Unix (macOS): no kernel mechanism ties a child to its parent's death, so the gateway runs in
//!   its own session and its identity (PID plus start time) is persisted before the broker
//!   relies on it. [`reap_recorded_gateway`] runs at the next broker start and kills a recorded
//!   gateway whose identity still matches. A SIGKILLed broker therefore leaves its gateway until
//!   the next broker starts, which reaps it before the cache binds the endpoint.

use rustright_cache::{GatewayLauncher, GatewayProcess};
use rustright_core::RkError;
use rustright_process::{reap_persisted, ContainedProcess, IdentityState, OwnedCommand, PersistedTree, StdinMode};
use std::collections::BTreeMap;
use std::io::Read;
use std::path::{Path, PathBuf};
use std::time::Duration;

/// Grace between TERM and KILL when stopping a gateway.
const GATEWAY_GRACE: Duration = Duration::from_secs(2);

/// Spawns each gateway contained and records its identity at `record`.
#[derive(Debug, Clone)]
pub struct ContainedGatewayLauncher {
    record: PathBuf,
    /// Why this launcher refuses to start a gateway: the recorded one of an earlier broker could not be reconciled (GB-38).
    blocked: Option<String>,
}

impl ContainedGatewayLauncher {
    pub fn new(record: impl Into<PathBuf>) -> Self {
        Self { record: record.into(), blocked: None }
    }

    /// A launcher that starts no gateway, for the reason `RR_GATEWAY_RECORD_UNRESOLVED: ...`: the endpoint may still be held by the recorded
    /// gateway, which stays recorded until it is proven gone.
    pub fn blocked_by(record: impl Into<PathBuf>, outcome: &RecordedGateway) -> Self {
        Self { record: record.into(), blocked: outcome.blocking_reason() }
    }
}

struct ContainedGateway {
    process: ContainedProcess,
    record: PathBuf,
    exited: bool,
}

impl GatewayProcess for ContainedGateway {
    fn owner_pid(&self) -> u32 {
        self.process.pid()
    }

    fn is_alive(&mut self) -> bool {
        if self.exited {
            return false;
        }
        match self.process.child_mut().try_wait() {
            Ok(None) => true,
            Ok(Some(_)) => {
                self.exited = true;
                false
            }
            Err(_) => !self.exited,
        }
    }

    fn terminate(&mut self) {
        let report = self.process.terminate(GATEWAY_GRACE);
        self.exited = report.reaped;
        settle_record(&self.record, &report);
    }
}

impl Drop for ContainedGateway {
    fn drop(&mut self) {
        if !self.exited {
            let report = self.process.terminate(GATEWAY_GRACE);
            settle_record(&self.record, &report);
            return;
        }
        // Already stopped (terminate settled the record, or the gateway exited on its own and its wait reaped it): nothing left to protect.
        remove_record(&self.record);
    }
}

impl GatewayLauncher for ContainedGatewayLauncher {
    fn spawn(&mut self, tool: &str, environment: &BTreeMap<String, String>, _timeout_ms: u64) -> Result<Box<dyn GatewayProcess>, RkError> {
        if let Some(reason) = &self.blocked {
            return Err(RkError::new(reason.clone()));
        }
        // GB-38: a record that still stands names a gateway no one has proven gone. A second one would overwrite that identity, so the
        // earlier one is reconciled first and anything unproven refuses the start.
        let earlier = reconcile_recorded_gateway(&self.record);
        if let Some(reason) = earlier.blocking_reason() {
            return Err(RkError::new(reason));
        }
        let mut command = OwnedCommand::new(tool);
        command.command_mut().env_clear().envs(environment);
        // Held at its START gate: the gateway runs only after its identity is durable on disk.
        let (mut process, gate) = ContainedProcess::spawn_gated(command, StdinMode::Null).map_err(|error| RkError::new(format!("{}: {error}", io_code(&error))))?;
        let held_failure = |mut process: ContainedProcess, gate: rustright_process::StartGate, reason: String| -> RkError {
            // Never released: the program did not run. Dropping the gate ends it, and the stop is confirmed before the record question arises.
            drop(gate);
            let report = process.terminate(GATEWAY_GRACE);
            let tail = if report.reaped { "the held gateway was stopped and never ran" } else { "the held gateway could not be confirmed stopped; it stays unreleased" };
            RkError::new(format!("{RK_GATEWAY_OWNERSHIP_UNPERSISTED}: {reason}; {tail}"))
        };
        if let Err(error) = write_record(&self.record, &process.persisted()) {
            return Err(held_failure(process, gate, format!("the gateway's ownership record {} was not written ({error})", self.record.display())));
        }
        if let Err(error) = gate.release() {
            // The record names a held gateway that never ran and is being torn down with its gate; it stays only if the stop is unproven.
            let report = process.terminate(GATEWAY_GRACE);
            if report.reaped {
                remove_record(&self.record);
            }
            return Err(RkError::new(format!("{RK_GATEWAY_OWNERSHIP_UNPERSISTED}: the gateway could not be released ({error})")));
        }
        // The gateway's output is not used, and an unread pipe would eventually block it.
        if let Some(pipe) = process.child_mut().take_stdout() {
            drain(pipe);
        }
        if let Some(pipe) = process.child_mut().take_stderr() {
            drain(pipe);
        }
        Ok(Box::new(ContainedGateway { process, record: self.record.clone(), exited: false }))
    }
}

/// The gateway's ownership could not be made durable before it ran, so it was not started (GB-38).
pub const RK_GATEWAY_OWNERSHIP_UNPERSISTED: &str = "RR_GATEWAY_OWNERSHIP_UNPERSISTED";
/// A recorded gateway of an earlier broker could not be proven gone, so no new gateway is started over its endpoint (GB-38).
pub const RK_GATEWAY_RECORD_UNRESOLVED: &str = "RR_GATEWAY_RECORD_UNRESOLVED";

/// What reconciling the gateway an earlier broker recorded found (GB-38). The record is removed only when the recorded process is proven gone:
/// `Reaped` (this call stopped it and the stop is confirmed), `Gone` (it had already exited) or `PidReused` (the pid now belongs to another
/// process, so the original is dead). `Unknown`, `Unreaped`, `Malformed` and `Unreadable` keep the record exactly as it was.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RecordedGateway {
    NoRecord,
    Reaped,
    Gone,
    PidReused,
    /// The recorded process's identity could not be read, so it can be neither cleared nor signalled.
    Unknown(String),
    /// The recorded process is the same and could not be confirmed stopped.
    Unreaped(String),
    /// The record is not a persisted tree: it cannot be judged, and is kept for an operator.
    Malformed(String),
    /// The record exists and could not be read.
    Unreadable(String),
}

impl RecordedGateway {
    /// The reason no gateway may start over this outcome, or `None` when the endpoint is not held by a recorded gateway.
    pub fn blocking_reason(&self) -> Option<String> {
        let why = match self {
            Self::NoRecord | Self::Reaped | Self::Gone | Self::PidReused => return None,
            Self::Unknown(why) => format!("the recorded gateway's identity cannot be read ({why})"),
            Self::Unreaped(why) => format!("the recorded gateway could not be confirmed stopped ({why})"),
            Self::Malformed(why) => format!("the gateway record is not a persisted tree ({why})"),
            Self::Unreadable(why) => format!("the gateway record cannot be read ({why})"),
        };
        Some(format!("{RK_GATEWAY_RECORD_UNRESOLVED}: {why}; no gateway is started over its endpoint until it is resolved"))
    }

    /// The log event for an outcome worth an operator's attention (anything but a clean or absent record).
    pub fn event(&self) -> Option<serde_json::Value> {
        let (kind, detail) = match self {
            Self::NoRecord => return None,
            Self::Reaped => ("reaped", String::new()),
            Self::Gone => ("gone", String::new()),
            Self::PidReused => ("pid-reused", String::new()),
            Self::Unknown(why) => ("unknown", why.clone()),
            Self::Unreaped(why) => ("unreaped", why.clone()),
            Self::Malformed(why) => ("malformed", why.clone()),
            Self::Unreadable(why) => ("unreadable", why.clone()),
        };
        Some(serde_json::json!({ "type": "GATEWAY_RECORD_RECONCILED", "outcome": kind, "detail": detail, "blocksEndpoint": self.blocking_reason().is_some() }))
    }
}

/// Reconciles the gateway a previous broker recorded: kills it when that exact process still runs, and removes the record only once the
/// process is proven gone. Anything unproven keeps the record and is returned typed, so the caller can log it and refuse a conflicting
/// start (GB-38).
pub fn reconcile_recorded_gateway(record: &Path) -> RecordedGateway {
    reconcile_with(record, &rustright_process::identity_state, &|tree| reap_persisted(tree, GATEWAY_GRACE))
}

/// [`reconcile_recorded_gateway`] with the identity read and the reap injected, so every outcome is exercised on every host.
fn reconcile_with(record: &Path, identity_state: &dyn Fn(&rustright_core::ProcessIdentity) -> IdentityState, reap: &dyn Fn(&PersistedTree) -> rustright_process::ReapReport) -> RecordedGateway {
    let bytes = match std::fs::read(record) {
        Ok(bytes) => bytes,
        // A record under a parent that is not a directory cannot exist.
        Err(error) if matches!(error.kind(), std::io::ErrorKind::NotFound | std::io::ErrorKind::NotADirectory) => return RecordedGateway::NoRecord,
        Err(error) => return RecordedGateway::Unreadable(error.to_string()),
    };
    let tree = match serde_json::from_slice::<PersistedTree>(&bytes) {
        Ok(tree) => tree,
        Err(error) => return RecordedGateway::Malformed(error.to_string()),
    };
    match identity_state(&tree.identity) {
        IdentityState::Gone => {
            remove_record(record);
            RecordedGateway::Gone
        }
        IdentityState::Reused => {
            remove_record(record);
            RecordedGateway::PidReused
        }
        IdentityState::Unverifiable => RecordedGateway::Unknown("the process start time could not be read".into()),
        IdentityState::Same => {
            let report = reap(&tree);
            if report.reaped {
                remove_record(record);
                RecordedGateway::Reaped
            } else {
                RecordedGateway::Unreaped(report.reason.unwrap_or_else(|| "the recorded process is still live".into()))
            }
        }
    }
}

/// Kills the gateway a previous broker recorded, if that exact process still runs. True when a recorded gateway was found alive and
/// reaped. The record is removed only once the process is proven gone (see [`reconcile_recorded_gateway`]).
pub fn reap_recorded_gateway(record: &Path) -> bool {
    reconcile_recorded_gateway(record) == RecordedGateway::Reaped
}

/// Writes the ownership record with the shared durable primitive: a synced temp, an atomic replace, a synced directory.
fn write_record(record: &Path, tree: &PersistedTree) -> std::io::Result<()> {
    if let Some(parent) = record.parent() {
        std::fs::create_dir_all(parent)?;
    }
    rustright_core::fs::atomic_write_private(record, &serde_json::to_vec(tree).map_err(std::io::Error::other)?)
}

/// GB-38: the ownership record is dropped only when the tree is proven gone; an unproven stop keeps it for the next reconciliation.
fn settle_record(record: &Path, report: &rustright_process::ReapReport) {
    if report.reaped {
        remove_record(record);
    }
}

fn remove_record(record: &Path) {
    let _ = std::fs::remove_file(record);
}

fn drain(mut pipe: impl Read + Send + 'static) {
    std::thread::spawn(move || {
        let mut sink = [0u8; 8192];
        while matches!(pipe.read(&mut sink), Ok(n) if n > 0) {}
    });
}

fn io_code(error: &std::io::Error) -> &'static str {
    match error.kind() {
        std::io::ErrorKind::NotFound => "ENOENT",
        std::io::ErrorKind::PermissionDenied => "EACCES",
        _ => "EIO",
    }
}
