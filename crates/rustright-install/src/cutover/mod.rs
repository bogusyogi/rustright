//! Runtime cutover: the single supported activation boundary, per platform. Port of
//! `runMacOSCutover` (runtime-cutover-macos-cli.mjs), `runWindowsCutover`
//! (runtime-cutover-windows-cli.mjs) and `parseMacOSCutoverArgs` / `parseWindowsCutoverArgs`.
//!
//! In place, at one fixed path (Adrian, 2026-10-17: "No new id, no new folder, for every app"). The
//! live runtime is always `<runtime_root>/runtime/`, at its final RustRight path and apart from the control root
//! (macOS `~/Library/Application Support/RustRight`, Windows `D:\.rustright`); the LaunchAgent plist, the Windows launcher and
//! task, and every shim name it directly. TCC keys the Removable-Volume grant partly to the
//! executable path, so a path that never changes never re-prompts, and Windows RedirectionGuard has
//! no link to refuse (#9).
//!
//! Order:
//! 1. Activation approval for the exact commit (architecture section 12.9). Nothing else runs without it.
//! 2. Config and plist identity checks. The GUI domain must exist on macOS. On macOS a signed bundle's
//!    Developer-ID identity is verified.
//!    Then the candidate is staged and verified (sha256 pins, bundle layout, content digest, expected signing identity read back) into
//!    `<runtime_root>/runtime.next/`, under the per-runtime mutation reservation the cutover holds from its first mutation to its last. It is
//!    never launched from there (GB-36, Adrian, bogusyogi/rustright#200: "fixed path only"): a launch from a new path is what prompted TCC and
//!    wedged the broker in `open()` on 11 October 2026 (issue #47). The candidate first runs after the swap, from the fixed path.
//! 3. Close admission, cancel every queued/running/resident request with OPERATOR_CANCEL, and require durable terminal
//!    receipts plus complete process-tree reap proofs. The bounded drain refuses on missing or uncertain evidence;
//!    it never transfers or replays jobs. Thin requests must also be clear before the service stops.
//! 4. Rollback snapshot of the prior runtime, the config bytes, the prior service definition
//!    (plist on macOS; launcher and task XML on Windows) and the prior agent shims. It is taken
//!    before any of them is rewritten, and one restore puts all of them back.
//! 5. Stop the service, then swap: `runtime` -> `runtime.previous` (replacing an older one, which only a crashed
//!    earlier cutover can have left), `runtime.next` -> `runtime`. `runtime.previous` exists only inside this
//!    cutover window, as the swap's atomicity and the rollback target; Adrian, 2026-10-17: "when installing dev,
//!    old copy must never be backedup. we always have older dmgs to install". Once the fence is `COMMITTED`,
//!    `runtime.previous` is removed, with any `runtime.failed` an earlier failed cutover left; a removal failure is
//!    reported in the receipt and never fails the committed cutover. Staging keeps no backup either: a
//!    `runtime.next` left by an earlier stage is replaced in place. The health probe, and the staged client's `--version` self-test, run from the
//!    fixed path after the swap and before the restart (drain -> stop -> swap -> probe at the fixed path -> roll back on failure). Before the restart, the
//!    service definition (macOS plist) and the Rust agent shims are written. The service starts from the
//!    fixed path and is health-checked. Any failure after the stop swaps back (`runtime` ->
//!    `runtime.failed`, `runtime.previous` -> `runtime`) and restarts the broker; on macOS the
//!    snapshot is restored first (Node fb28cca8). A failed probe rolls back through `runtime::park_candidate` with typed progress at every rename,
//!    sync and journal boundary and the exact prior runtime and config read back; a candidate whose process tree is not proven gone is parked at
//!    `runtime.unreaped`, fenced by the generation-bound marker (`runtime::write_marker`) and never deleted.
//!    A host still on the legacy `runtime-current` -> `runtime-<digest>` layout migrates here: the link's
//!    target becomes `runtime.previous` (removed at the commit like any other), the definition and shims are
//!    rewritten to the fixed path, and the link is removed once the cutover commits. Other `runtime-*`
//!    directories are left to the retention collector.
//!    The first cutover into the runtime root also moves the runtime a host still has under the control root
//!    (`<control_root>/runtime`, or the `runtime-current` target) into `<runtime_root>/runtime.previous`, by
//!    rename on the same volume; a failure moves it back, a commit deletes it. The journal lives in the runtime root.
//! 6. The fence is always released.
//!
//! `--config-next FILE` (optional) is for a config whose shape the running broker refuses (a changed trusted-gate pin).
//! The candidate is validated with this build's validator in place of the live config, which only has to parse as JSON,
//! and must keep the endpoint, data root and activation fence path the running broker is bound to. After the stop the
//! original config bytes go into the rollback journal (`configSwap`, durably, before the config is touched) and
//! `config.json` is replaced by temp file, fsync and rename. Every rollback restores those bytes before the prior
//! runtime restarts; a cutover that dies before COMMITTED is undone first thing by the next cutover
//! (`recover_interrupted_config_swap`); the journal, and the saved original with it, is deleted at COMMITTED.
//!
//! The data and control roots do NOT move by default: other tools share them (`agent-policy/`, `agent-bin/`,
//! `scratch/`, `tmp/`, `artifacts/`). Only the explicit `--migrate-roots` flag runs the rename migration. A host still
//! under the pre-rename "rightkit" names (issue #91) migrates by [`run_migrating_cutover`]: the data and control roots
//! are renamed in place on their own volume (never copied), a forwarding alias (a directory junction on Windows, a
//! symlink on macOS) is left at each old root path, the config paths and the service definition are rewritten to the
//! RustRight names, and the old definition is removed. See `layout`.
//!
//! The config keys this build removed or renamed (`REMOVED_KEYS`, `RENAMED_KEYS`, BR3) are migrated in the stop window
//! by [`config_plan`]: the config the new broker reads is the live one (or the `--config-next` candidate) with those
//! keys applied as a byte splice (see `config_keys`). Each change is written to the progress log and to the receipt
//! (`CutoverReceipt::config_keys`), the dry run lists them, and the original bytes go into the rollback journal, so every
//! rollback restores them.

use crate::activation::{abandon_pending_fence, activate, ActivationError, ActivationGuard, ActivationReceipt, ActivationRequest, PriorConfig, FENCE_COMMITTED};
use crate::approval::{check_approval, require_approved_binaries, ApprovalRecord};
use crate::bootstrap::DEFAULT_SERVICE_PATH;
use crate::config_keys::{gate_config_change, migrate_key_bytes, restore_prior_config, ConfigChangePlan, ConfigGateInput, ConfigRefusal, KeyChange, ReleaseMigration};
use crate::fsutil::{is_safe_identifier, random_token, sha256_hex, write_atomic};
use crate::launchd::{plist_env_path, plist_has_label, plist_program_arguments, render_plist};
use crate::layout::{self, LegacyNames, MigrationPlan, MigrationReceipt, MigrationTxn};
use crate::probe::{HealthFailure, UnreapedHealth};
use crate::provenance::{require_provenance, SourceProvenance};
use crate::runner::CommandRunner;
use crate::runtime::{
    live_broker_path, read_manifest, require_runtime_identity, stage_runtime_reserved, stage_verified, verify_bundle, IdentityGate, OwnedTreeProof, RuntimeDeadline, RuntimeMarker, RuntimeOutcome,
    RuntimePhase, RuntimeReservation, StageInput, StagedRuntime, DEFAULT_STAGE_PHASE_MS, DEFAULT_STAGE_TOTAL_MS, LIVE_DIR, NEXT_DIR, RUNTIME_MANIFEST_FILE,
};
use crate::selection::{discard_snapshot, load_snapshot, record_config_swap, restore_selection, snapshot_selection_split, RollbackSnapshot, SwapReceipt};
use crate::service::{ActivationCandidate, ProcessState, RollbackOutcome, Service, ServiceInstance, StopProof};
use crate::shims::{plan_with_client_entries, ShimSet};
use crate::transport::{BrokerTransport, BROKER_UNAVAILABLE};
use rustright_config::config::ChangeContext;
use rustright_config::{identity, BrokerConfig, Platform, WORKSPACE_DISCOVERY_TIMEOUT_MS};
use rustright_core::{Clock, RkError, RkResult};
use rustright_protocol::{BrokerRequest, EnvelopeRequest, RuntimeIdentity, INSTALLED_BROKER_PROTOCOL, SOURCE_RUNTIME_IDENTITY};
use rustright_service::cutover::{begin_cutover_drain_bounded, end_cutover_drain, prove_thin_requests_drained, set_cutover_phase, BrokerDrainProof, CutoverDrainFence, ThinDrain};
use serde_json::{json, Value};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::time::Duration;

mod cancellation;
mod config_swap;
mod definition;
mod drain;
mod install_readback;
mod migrating;
mod preflight;
mod request;
mod rollback;
mod run;
mod stage;
mod unreaped;

pub use config_swap::*;
pub use definition::*;
pub use drain::*;
pub use migrating::*;
pub use preflight::*;
pub use request::*;
pub use run::*;
pub use stage::*;
pub use unreaped::*;

use cancellation::*;
use install_readback::*;
use rollback::*;

/// Dependencies a cutover needs beyond the request. Tests supply fakes for each.
pub struct CutoverDeps<'a> {
    pub service: &'a dyn Service,
    pub broker: &'a dyn BrokerTransport,
    pub clock: &'a dyn Clock,
    pub sleep_ms: &'a dyn Fn(u64),
    /// The post-swap health gate, run from the fixed path (GB-36: the candidate is never launched from `runtime.next`). The second argument is the time, in
    /// milliseconds, this one probe may spend: the request's `timeout_ms` capped by what is left of the cutover's absolute deadline, so a transport or call
    /// bound can never run past the total. A [`HealthFailure`] keeps the probe's reap proof: a candidate that survived its stop is never swapped back over or
    /// deleted.
    pub health: &'a dyn Fn(&Path, u64) -> Result<(), HealthFailure>,
    /// The candidate config, already read and validated by the caller.
    pub config: BrokerConfig,
    /// Runs the macOS signing readbacks (`codesign`) and the staged client's `--version` self-test. `None` skips them (tests).
    pub runner: Option<&'a dyn CommandRunner>,
}

/// A successful cutover.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CutoverReceipt {
    pub config_path: PathBuf,
    pub control_root: PathBuf,
    pub data_root: PathBuf,
    pub broker_drain: BrokerDrainProof,
    /// The thin-request proof, retained on every cancellation/restart cutover.
    pub thin_drain: Option<ThinDrain>,
    /// Which drain ran.
    pub drain_path: DrainPath,
    pub stop: StopProof,
    pub activation: ActivationReceipt,
    /// What the rename migration did, when this cutover ran one.
    pub migration: Option<MigrationReceipt>,
    /// The removed and renamed config keys this cutover applied, each with its old value (BR3). Empty when the config
    /// named none of them.
    pub config_keys: Vec<KeyChange>,
    /// The complete record of the config change this cutover made: the migration identifiers, the full semantic diff and the digests of the exact prior and
    /// installed bytes (RR-CONFIG). `None` for a migrating cutover, whose config rewrite is the root move itself.
    pub config_change: Option<crate::config_keys::ConfigChangeRecord>,
    /// Where the install readback was written (design D2) on either cutover path (#209); a failed write fails the install.
    pub readback: Option<PathBuf>,
}

/// A failed cutover. `broker_restored` is `None` when the failure came before the service was stopped.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CutoverError {
    pub message: String,
    pub broker_restored: Option<bool>,
    /// Typed code when the failure has one (for example `DATA_ROOT_PREFLIGHT_TIMED_OUT`).
    pub code: Option<String>,
}

impl CutoverError {
    fn before_stop(error: RkError) -> Self {
        Self { message: error.message, broker_restored: None, code: error.code.map(|code| code.as_str().to_owned()) }
    }
}

/// GB-113: the end of a cutover attempt, for the admission pause it applied. Admission is reopened whenever a broker is running: after a
/// commit, after a proved restore (`Some(true)`), and when the attempt failed before the stop (`None`: the old broker was never touched). A
/// refused cutover used to keep the pause in that last case, so every later job on the host was refused while `doctor` said healthy (the Dell,
/// 17 November, two refused cutovers). Only `Some(false)` (no broker proved running) keeps it, and then the message says so and how to reopen.
/// `reopen` releases the pause, `end` the drain fence; both always run in that order when they apply.
pub(super) fn settle_admission<T>(result: Result<T, CutoverError>, reopen: impl FnOnce() -> RkResult<()>, end: impl FnOnce() -> RkResult<()>) -> Result<T, CutoverError> {
    let running = match &result {
        Ok(_) => true,
        Err(error) => error.broker_restored != Some(false),
    };
    let reopened = if running { Some(reopen()) } else { None };
    let ended = end();
    match result {
        Ok(receipt) => match (reopened, ended) {
            (Some(Ok(())), Ok(())) => Ok(receipt),
            (Some(Err(error)), _) | (_, Err(error)) => Err(CutoverError { message: error.message, broker_restored: Some(true), code: None }),
            (None, Ok(())) => Ok(receipt),
        },
        Err(mut error) => {
            error.message.push_str(&match reopened {
                Some(Ok(())) => "; admission reopened".to_owned(),
                Some(Err(why)) => format!("; admission is STILL PAUSED ({}): once the cause is cleared, run `rustright resume-admission`", why.message),
                None => "; admission stays paused: once the broker runs again, run `rustright resume-admission`".to_owned(),
            });
            if let Err(why) = ended {
                error.message.push_str(&format!("; the cutover drain fence was not released: {}", why.message));
            }
            Err(error)
        }
    }
}

/// Progress for the operator, on stderr: a drain can wait for half an hour.
fn say(line: &str) {
    eprintln!("cutover: {line}");
}

#[cfg(test)]
mod settle_admission_tests {
    use super::*;
    use std::cell::Cell;

    fn refused(restored: Option<bool>) -> Result<(), CutoverError> {
        Err(CutoverError { message: "census refused".into(), broker_restored: restored, code: None })
    }

    #[test]
    fn a_cutover_refused_before_the_stop_reopens_the_admission_it_paused() {
        let reopened = Cell::new(false);
        let ended = Cell::new(false);
        let error = settle_admission(
            refused(None),
            || {
                reopened.set(true);
                Ok(())
            },
            || {
                ended.set(true);
                Ok(())
            },
        )
        .unwrap_err();
        assert!(reopened.get() && ended.get());
        assert_eq!(error.message, "census refused; admission reopened");
        assert_eq!(error.broker_restored, None);
        // A proved restore reopens too.
        assert_eq!(settle_admission(refused(Some(true)), || Ok(()), || Ok(())).unwrap_err().message, "census refused; admission reopened");
    }

    #[test]
    fn a_pause_that_stays_is_said_with_how_to_reopen_it() {
        let reopened = Cell::new(false);
        let error = settle_admission(
            refused(Some(false)),
            || {
                reopened.set(true);
                Ok(())
            },
            || Ok(()),
        )
        .unwrap_err();
        assert!(!reopened.get(), "no broker is proved running, so nothing is asked to reopen");
        assert!(error.message.contains("admission stays paused") && error.message.contains("rustright resume-admission"), "{}", error.message);
        let error = settle_admission(refused(None), || Err(RkError::new("broker did not answer")), || Err(RkError::new("fence busy"))).unwrap_err();
        assert!(error.message.contains("admission is STILL PAUSED (broker did not answer)") && error.message.contains("rustright resume-admission"), "{}", error.message);
        assert!(error.message.contains("drain fence was not released: fence busy"), "{}", error.message);
    }

    #[test]
    fn a_committed_cutover_reports_a_reopen_failure_as_its_own_error() {
        assert_eq!(settle_admission(Ok(7), || Ok(()), || Ok(())), Ok(7));
        let error = settle_admission(Ok(7), || Err(RkError::new("pause kept")), || Ok(())).unwrap_err();
        assert_eq!((error.message.as_str(), error.broker_restored), ("pause kept", Some(true)));
    }
}
