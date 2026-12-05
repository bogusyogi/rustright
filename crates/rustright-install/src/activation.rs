//! Runtime activation: fence, swap the staged `runtime.next` into the fixed `runtime` directory,
//! prove the candidate from that fixed path, restart the service, then commit the fence or roll
//! back. Port of `installManagedRuntime` and `assertServiceIdentity` in
//! `build-control-broker/src/runtime.mjs`, and of the activation fence functions in the same file.
//! Adrian, 2026-10-17: no new id, no new folder. The path and identity the OS sees never change.
//!
//! Rollback follows Node fb28cca8: when a rollback snapshot exists the service is stopped
//! and the captured config bytes and the prior runtime are restored together (`runtime` goes to
//! `runtime.failed`, `runtime.previous` returns to `runtime`). Without one, only the runtime is
//! swapped back. A failure after the swap that cannot be rolled back leaves the fence `PENDING`,
//! so the broker keeps refusing admissions.
//!
//! `runtime.previous` exists only inside this window (Adrian, 2026-10-17: an old copy is never backed up). Once the
//! fence is `COMMITTED` it is removed, with any `runtime.failed` an earlier failed cutover left.

use crate::config_keys::restore_prior_config;
use crate::fsutil::{random_token, sha256_hex, sync_directory, write_atomic};
use crate::probe::{HealthFailure, UnreapedHealth};
use crate::runtime::{
    broker_executable, no_park_fault, park_candidate, read_manifest, settle_probe, stage_runtime_reserved, verify_bundle, CandidateIdentity, OwnedTreeProof, ParkRequest, PriorState, ProbeEvidence,
    RuntimeDeadline, RuntimeOutcome, RuntimePhase, RuntimeReservation, StageInput, StagedRuntime, DEFAULT_STAGE_PHASE_MS, DEFAULT_STAGE_TOTAL_MS, LIVE_DIR,
};
use crate::selection::{
    current_target_from, discard_snapshot, finish_migration, record_candidate, remove_failed_copy, remove_rollback_copies, restore_selection, swap_back, swap_in, RollbackSnapshot,
};
use crate::service::{ActivationCandidate, ProcessState, Service, ServiceInstance};
use rustright_config::Platform;
use rustright_core::{Clock, ProcessIdentity, RkError, RkResult, SystemClock};
use rustright_protocol::RuntimeIdentity;
use serde::{Deserialize, Serialize};
use std::fs;
use std::path::{Path, PathBuf};

/// Schema of the activation fence file. Node `RUNTIME_ACTIVATION_FENCE_SCHEMA`.
pub const ACTIVATION_FENCE_SCHEMA: &str = "rightkit.build-control.runtime-activation.v1";

/// Fence state while the candidate is unproven.
pub const FENCE_PENDING: &str = "PENDING";
/// Fence state once the candidate has proven itself.
pub const FENCE_COMMITTED: &str = "COMMITTED";

/// On-disk activation fence. Field names match Node's JSON.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FenceFile {
    pub schema: String,
    pub state: String,
    pub runtime: RuntimeIdentity,
    pub token_digest: String,
    /// The installer process that holds the token. Once it is gone a `PENDING` fence is abandoned, and the broker
    /// it names serves instead of refusing every request until someone edits the file (rustright#132).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub owner: Option<ProcessIdentity>,
    /// A handover candidate must not touch live-root work before this decision commits.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub handover: bool,
}

/// A prepared fence and the secret token that authorises committing it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Fence {
    pub path: PathBuf,
    pub token: String,
    pub token_digest: String,
    pub runtime: RuntimeIdentity,
}

/// Writes a `PENDING` fence for `runtime`. Node `prepareRuntimeActivationFence`.
pub fn prepare_fence(path: &Path, runtime: &RuntimeIdentity, platform: Platform) -> RkResult<Fence> {
    prepare_fence_for(path, runtime, platform, false)
}

fn prepare_fence_for(path: &Path, runtime: &RuntimeIdentity, platform: Platform, handover: bool) -> RkResult<Fence> {
    let token = random_token();
    let token_digest = sha256_hex(token.as_bytes());
    let owner = Some(rustright_process::process_identity(std::process::id()));
    write_fence(
        path,
        &FenceFile { schema: ACTIVATION_FENCE_SCHEMA.to_owned(), state: FENCE_PENDING.to_owned(), runtime: runtime.clone(), token_digest: token_digest.clone(), owner, handover },
        platform,
    )?;
    Ok(Fence { path: path.to_path_buf(), token, token_digest, runtime: runtime.clone() })
}

fn write_fence(path: &Path, fence: &FenceFile, platform: Platform) -> RkResult<()> {
    let mut bytes = serde_json::to_vec(fence).map_err(|error| RkError::new(error.to_string()))?;
    bytes.push(b'\n');
    write_atomic(path, &bytes, 0o600, platform)
}

pub(crate) fn read_fence(path: &Path) -> RkResult<Option<FenceFile>> {
    match fs::read_to_string(path) {
        Ok(text) => serde_json::from_str(text.trim_start_matches('\u{feff}')).map(Some).map_err(|error| RkError::new(format!("activation fence is invalid: {error}"))),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(RkError::new(error.to_string())),
    }
}

/// Marks the fence `COMMITTED`. Refuses if the token does not match, if the fence changed
/// since it was prepared, or if it is not `PENDING`. Node `commitRuntimeActivationFence`.
pub fn commit_fence(fence: &Fence, platform: Platform) -> RkResult<()> {
    if sha256_hex(fence.token.as_bytes()) != fence.token_digest {
        return Err(RkError::new("runtime activation token digest mismatch"));
    }
    let current = read_fence(&fence.path)?.ok_or_else(|| RkError::new("runtime activation fence changed before commit"))?;
    if current.schema != ACTIVATION_FENCE_SCHEMA || current.state != FENCE_PENDING || current.token_digest != fence.token_digest || current.runtime != fence.runtime {
        return Err(RkError::new("runtime activation fence changed before commit"));
    }
    write_fence(&fence.path, &FenceFile { state: FENCE_COMMITTED.to_owned(), ..current }, platform)
}

/// Removes the fence if it is still this activation's `PENDING` fence. Node `removeRuntimeActivationFence`.
pub fn remove_fence(fence: &Fence, platform: Platform) -> RkResult<()> {
    if let Some(current) = read_fence(&fence.path)? {
        if current.state == FENCE_PENDING && current.token_digest == fence.token_digest {
            fs::remove_file(&fence.path).map_err(|error| RkError::new(error.to_string()))?;
            sync_directory(fence.path.parent().unwrap_or_else(|| Path::new(".")), platform)?;
        }
    }
    Ok(())
}

/// The state of the fence file at `path`: `None` when there is none.
pub fn fence_state(path: &Path) -> RkResult<Option<String>> {
    Ok(read_fence(path)?.map(|fence| fence.state))
}

/// Removes a `PENDING` fence an interrupted activation left (its owner is gone). A `COMMITTED` fence is never touched.
pub fn abandon_pending_fence(path: &Path, platform: Platform) -> RkResult<()> {
    if read_fence(path)?.is_some_and(|fence| fence.state == FENCE_PENDING) {
        fs::remove_file(path).map_err(|error| RkError::new(error.to_string()))?;
        sync_directory(path.parent().unwrap_or_else(|| Path::new(".")), platform)?;
    }
    Ok(())
}

/// Inputs to one activation.
#[derive(Debug, Clone, Copy)]
pub struct ActivationRequest<'a> {
    /// The control root: holds the fence. A host not yet cut over to the runtime root still has its runtime here.
    pub control_root: &'a Path,
    /// The runtime root: holds `runtime`, `runtime.next`, `runtime.previous`, `runtime.failed` and the rollback
    /// journal. It sits at its final path and does not move with the control root.
    pub runtime_root: &'a Path,
    /// Where the fence is written. Must be inside `control_root`.
    pub fence_path: &'a Path,
    pub config_path: &'a Path,
    pub version: &'a str,
    pub source_revision: &'a str,
    pub broker_binary: &'a Path,
    /// macOS: the pre-signed broker bundle `broker_binary` lives in. `None` stages the bare binary.
    pub broker_bundle: Option<&'a Path>,
    pub broker_sha256: &'a str,
    pub client_binary: &'a Path,
    pub client_sha256: &'a str,
    /// The optional watchdog and its pin: both or neither. `None` stages a runtime without one.
    pub watchdog_binary: Option<&'a Path>,
    pub watchdog_sha256: Option<&'a str>,
    /// Provenance of the checkout the binaries came from. Recorded in the staged manifest.
    pub source_tree_clean: bool,
    pub platform: Platform,
    pub timeout_ms: u64,
    /// Snapshot captured before any config or service change. Required for a full rollback.
    pub rollback: Option<&'a RollbackSnapshot>,
    /// A candidate the caller already staged and verified into `runtime.next` (before the stop).
    /// `None` stages it here from the binaries above.
    pub staged: Option<&'a StagedRuntime>,
    /// When the post-swap probe's candidate cannot be proven stopped: on Unix, park the candidate's tree at `runtime.unreaped` and swap the prior runtime
    /// back (renaming a running tree does not disturb it) so the caller can restart the prior broker. `false` (and always on Windows, where a running
    /// executable's directory may not be renamable) keeps the fail-safe: nothing moves, the fence stays PENDING and the service stays down.
    pub restore_prior_on_unreaped: bool,
    /// The caller's runtime mutation reservation, clock and prior config, held across stage, swap, probe, rollback and clear. `None`: the activation takes
    /// its own reservation (and releases it on return), so no activation ever mutates the runtime root unreserved.
    pub guard: Option<&'a ActivationGuard<'a>>,
    /// Interface item 22: the old broker still runs from `runtime.previous` (a handover, not a stop), so the commit leaves it: it is removed once that
    /// broker has exited, by the broker that took over. `runtime.failed` goes as always.
    pub keep_previous: bool,
}

/// The exact prior config bytes a rollback of this activation puts back BEFORE the failed candidate is moved out of the fixed path, so the prior runtime
/// and config read back together. `None` in the guard: the caller restores the config itself (the migrating cutover, whose rollback renames roots).
#[derive(Debug, Clone, Copy)]
pub struct PriorConfig<'a> {
    pub path: &'a Path,
    pub bytes: &'a [u8],
}

/// What the caller holds across one activation: the per-runtime reservation (generation-bound, deadline-bound), the clock its deadline is read on, and the
/// prior config a rollback restores.
pub struct ActivationGuard<'a> {
    pub reservation: &'a RuntimeReservation,
    pub clock: &'a dyn Clock,
    pub prior_config: Option<PriorConfig<'a>>,
}

impl std::fmt::Debug for ActivationGuard<'_> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ActivationGuard").field("reservation", &self.reservation).field("prior_config", &self.prior_config).finish_non_exhaustive()
    }
}

/// The protected home of a candidate tree that could not be proven stopped: cleanup and later stages never delete it; only a verified reap
/// (`clear-unreaped`) releases it.
pub const UNREAPED_DIR: &str = "runtime.unreaped";

/// A committed activation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ActivationReceipt {
    /// The live runtime: `dir` is the fixed `<control>/runtime`; the manifest records version and digests.
    pub runtime: StagedRuntime,
    pub pid: i64,
    pub fence_state: String,
    /// What the swap displaced into `runtime.previous` for the length of the cutover: `runtime` (fixed layout) or
    /// the legacy `runtime-<digest>` name; `None` on a first install. It is removed once the cutover commits.
    pub displaced: Option<String>,
    /// The old-runtime copies removed at the commit: `runtime.previous`, and a `runtime.failed` an earlier failed
    /// cutover left.
    pub removed: Vec<String>,
    /// Why one of them could not be removed. Never fails the committed cutover.
    pub removal_notes: Vec<String>,
}

/// A failed activation. `runtime_restored` is true when the prior runtime was put back and
/// restarted, so callers must not roll back again.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ActivationError {
    pub message: String,
    pub commit_uncertain: bool,
    pub runtime_restored: bool,
    /// The post-swap health probe's candidate could not be proven stopped: it may still run from the live runtime. Nothing was swapped back, deleted or
    /// restarted, and the activation fence stays `PENDING`; the caller must do the same and fence the tree until a reap is proven (RA-20).
    pub unreaped: Option<UnreapedHealth>,
    /// Set with `unreaped` when the candidate's tree was parked at this protected path and the prior runtime swapped back (Unix): the caller restores the
    /// config and definition and restarts the prior broker, and must keep the tree fenced against deletion until a reap is proven.
    pub unreaped_kept_at: Option<PathBuf>,
    /// The typed end of the runtime operation that failed: the ACTUAL candidate path and identity, the ownership/reap proof kept apart from the functional
    /// result, the exact prior readback after a park, and the fence (marker) written when the candidate may still run. `None` when no runtime operation ran.
    pub runtime: Option<RuntimeOutcome>,
}

impl ActivationError {
    fn plain(error: RkError) -> Self {
        Self { message: error.message, commit_uncertain: false, runtime_restored: false, unreaped: None, unreaped_kept_at: None, runtime: None }
    }
}

fn activation_step(step: &'static str) -> impl FnOnce(RkError) -> ActivationError {
    move |mut error| {
        error.message = format!("{step}: {}", error.message);
        ActivationError::plain(error)
    }
}

/// Node `assertServiceIdentity`: a live PID whose handshake identity and executed runtime
/// both match the candidate.
pub fn assert_service_identity(instance: &ServiceInstance, candidate: &RuntimeIdentity, process: &ProcessState, runtime_dir: &Path) -> RkResult<()> {
    if instance.pid <= 0 {
        return Err(RkError::new("service probe did not return a live PID"));
    }
    if !process.alive {
        return Err(RkError::new("service probe returned a dead PID"));
    }
    let identity = instance.runtime_identity.as_ref().ok_or_else(|| RkError::new("service probe did not return runtime identity"))?;
    if identity.ensure_matches(candidate).is_err() {
        return Err(RkError::new("service runtime identity mismatch"));
    }
    let observed = process.runtime_path.as_ref().ok_or_else(|| RkError::new("service process probe did not prove executed runtime path"))?;
    let expected_dir = canonical(runtime_dir);
    let expected_binary = canonical(&broker_executable(runtime_dir, Platform::host()));
    let observed = canonical(observed);
    if observed != expected_dir && observed != expected_binary {
        return Err(RkError::new("service process runtime path mismatch"));
    }
    Ok(())
}

fn canonical(path: &Path) -> PathBuf {
    rustright_core::canonicalize(path).unwrap_or_else(|_| path.to_path_buf())
}

/// Activates a runtime. GB-36 (Adrian, bogusyogi/rustright#200): the candidate is never launched from `runtime.next`. The caller has drained and stopped the
/// old broker; this swaps the staged candidate into the fixed path and runs the health gate THERE, then restarts the service. A failed probe rolls the
/// candidate back out of the fixed path (see `roll_back_probe`). Every runtime mutation runs under one per-runtime reservation, generation-bound, that
/// the caller holds across the whole cutover or this function takes itself. Node `installManagedRuntime`.
///
/// `health` returns a [`HealthFailure`], which keeps the probe's reap proof: a candidate that survived its stop is never swapped back over or deleted.
pub fn activate(request: &ActivationRequest<'_>, service: &dyn Service, health: &dyn Fn(&Path) -> Result<(), HealthFailure>) -> Result<ActivationReceipt, Box<ActivationError>> {
    if !request.fence_path.starts_with(request.control_root) {
        return Err(Box::new(ActivationError::plain(RkError::new("broker.activationFencePath must remain under the control root"))));
    }
    let system = SystemClock;
    let owned;
    let (reservation, clock, prior_config): (&RuntimeReservation, &dyn Clock, Option<PriorConfig<'_>>) = match request.guard {
        Some(guard) => (guard.reservation, guard.clock, guard.prior_config),
        None => {
            let deadline = RuntimeDeadline::new(system.now_ms(), DEFAULT_STAGE_TOTAL_MS.saturating_add(request.timeout_ms.saturating_mul(4)), DEFAULT_STAGE_PHASE_MS.max(request.timeout_ms));
            owned = RuntimeReservation::acquire(request.runtime_root, request.platform, &system, deadline, RuntimePhase::Stage).map_err(activation_step("reserve runtime"))?;
            (&owned, &system, None)
        }
    };
    if reservation.runtime_root() != request.runtime_root {
        return Err(Box::new(ActivationError::plain(RkError::new("the reservation is for another runtime root"))));
    }
    reservation.enter(clock, RuntimePhase::Stage).map_err(activation_step("enter stage"))?;
    let staged = match request.staged {
        Some(staged) => staged.clone(),
        None => stage_runtime_reserved(
            reservation,
            clock,
            &StageInput {
                runtime_root: request.runtime_root,
                version: request.version,
                source_revision: request.source_revision,
                broker_binary: request.broker_binary,
                broker_sha256: request.broker_sha256,
                client_binary: request.client_binary,
                client_sha256: request.client_sha256,
                watchdog_binary: request.watchdog_binary,
                watchdog_sha256: request.watchdog_sha256,
                source_tree_clean: request.source_tree_clean,
                platform: request.platform,
                broker_bundle: request.broker_bundle,
                live_entry: None,
            },
        )
        .map_err(activation_step("stage runtime"))?,
    };
    verify_bundle(&staged.dir, &staged.manifest).map_err(activation_step("verify staged runtime"))?;
    // Provenance: the candidate's manifest must name the approved commit and a clean build.
    if staged.manifest.source_revision != request.source_revision || !staged.manifest.source_tree_clean {
        return Err(Box::new(ActivationError::plain(RkError::new("runtime manifest commit or provenance differs from the approved source"))));
    }
    let identity = staged.manifest.identity().map_err(ActivationError::plain)?;
    let fence = prepare_fence_for(request.fence_path, &identity, request.platform, request.keep_previous).map_err(activation_step("prepare activation fence"))?;
    let digest = staged.manifest.content_digest.clone();

    // A failure before the swap leaves `runtime` untouched; only the fence is removed.
    let (prior, prior_state) = match swap(request, reservation, clock, &digest, prior_config) {
        Ok(swapped) => swapped,
        Err(error) => {
            let _ = remove_fence(&fence, request.platform);
            return Err(error);
        }
    };
    // From here the candidate lives at the fixed path; every check below runs from there.
    let live = StagedRuntime { dir: request.runtime_root.join(LIVE_DIR), manifest: staged.manifest.clone() };
    let candidate = ActivationCandidate { dir: live.dir.clone(), identity };
    let candidate_identity = CandidateIdentity::of(&live);

    if let Err(error) = reservation.enter(clock, RuntimePhase::Probe) {
        // The reservation was lost or its deadline passed with the candidate at the fixed path and the service stopped: nothing may be written under it
        // any more, so nothing is moved. The activation fence stays PENDING and the broker stays down until the candidate is examined.
        return Err(Box::new(ActivationError {
            message: format!(
                "the candidate was swapped into {} but its reservation ended before the probe: {}; nothing was moved and the activation fence stays PENDING",
                live.dir.display(),
                error.message
            ),
            ..ActivationError::plain(error)
        }));
    }
    let probed = health(&live.dir);
    let settled = settle(reservation, clock, &candidate_identity, &probed, &prior_state);
    if let Err(failure) = probed {
        // The service is still stopped (the caller stopped it): roll the candidate back out of the fixed path, and let the caller restore the config
        // (when it has not been restored here), the definition and shims and restart, as for any failure before the restart.
        return Err(Box::new(roll_back_probe(request, reservation, clock, prior.as_deref(), &prior_state, &candidate_identity, failure, settled, &fence, &live.dir)));
    }
    if let Err(error) = settled {
        return Err(Box::new(ActivationError {
            message: format!(
                "the probe of the candidate at {} passed but its result could not be recorded under the reservation: {}; nothing was moved and the activation fence stays PENDING",
                live.dir.display(),
                error.message
            ),
            ..ActivationError::plain(error)
        }));
    }

    match confirm_candidate(request, service, &live, &candidate, &fence) {
        Ok(pid) => {
            if let Some(snapshot) = request.rollback {
                let _ = discard_snapshot(snapshot);
            }
            // A host that came from the legacy layout drops a `runtime-current` link that still selects an old
            // runtime now; the old `runtime-<digest>` directories are left to the retention collector.
            finish_migration(request.runtime_root, &live.dir);
            if request.control_root != request.runtime_root {
                finish_migration(request.control_root, &live.dir);
            }
            // The fence is committed: nothing can swap back any more, so no backup of the old runtime is kept.
            // A removal failure is reported in the receipt and never fails the committed cutover.
            let removal = if request.keep_previous { remove_failed_copy(request.runtime_root, request.platform) } else { remove_rollback_copies(request.runtime_root, request.platform) };
            Ok(ActivationReceipt { runtime: live, pid, fence_state: FENCE_COMMITTED.to_owned(), displaced: prior, removed: removal.removed, removal_notes: removal.notes })
        }
        Err(error) if error.code.is_some_and(|code| code.as_str() == "RK_ACTIVATION_COMMIT_UNKNOWN") => Err(Box::new(ActivationError { commit_uncertain: true, ..ActivationError::plain(error) })),
        Err(error) => Err(Box::new(rollback_candidate(request, service, prior.as_deref(), &digest, error, &fence))),
    }
}

/// The typed outcome of the post-swap probe, settled under the reservation: the functional result and the owned-tree proof kept apart, with the probe
/// root, endpoint and the ownership record. An incomplete proof writes the generation-bound fence naming the ACTUAL candidate path before anything else
/// happens (`settle_probe`). `Ok(None)` is never returned: a settle that cannot be recorded is an error the caller must not roll back over.
fn settle(reservation: &RuntimeReservation, clock: &dyn Clock, candidate: &CandidateIdentity, probed: &Result<(), HealthFailure>, prior: &PriorState) -> RkResult<RuntimeOutcome> {
    let evidence = match probed {
        Ok(()) => ProbeEvidence { functional: Ok(()), proof: OwnedTreeProof::Complete, probe_root: None, endpoint: None, ownership: None },
        Err(failure) => {
            let proof = match &failure.unreaped {
                Some(unreaped) => OwnedTreeProof::Incomplete { detail: unreaped.detail.clone() },
                None => OwnedTreeProof::Complete,
            };
            ProbeEvidence {
                functional: Err(failure.error.clone()),
                proof,
                probe_root: failure.unreaped.as_ref().and_then(|unreaped| unreaped.probe_root.clone()),
                endpoint: failure.unreaped.as_ref().and_then(|unreaped| unreaped.endpoint.clone()),
                ownership: failure.unreaped.as_ref().and_then(|unreaped| crate::cutover::read_candidate_ownership(unreaped.probe_root.as_deref())),
            }
        }
    };
    settle_probe(reservation, clock, candidate, evidence, Some(prior.clone()))
}

/// Verifies the staged candidate against the prior snapshot, records its digest in the journal, and swaps it in. Returns what was displaced (see
/// [`current_target`]) and what a restore must read back (the prior runtime's content digest, read BEFORE it moved, and the prior config).
fn swap(
    request: &ActivationRequest<'_>,
    reservation: &RuntimeReservation,
    clock: &dyn Clock,
    digest: &str,
    prior_config: Option<PriorConfig<'_>>,
) -> Result<(Option<String>, PriorState), Box<ActivationError>> {
    // The prior runtime is the one in the runtime root, or, on the first cutover, the legacy one under the control root.
    let prior = current_target_from(request.runtime_root, Some(request.control_root)).map_err(activation_step("read prior runtime"))?;
    if let Some(snapshot) = request.rollback {
        if Some(snapshot.prior()) != prior.as_deref() {
            return Err(Box::new(ActivationError::plain(RkError::new("runtime rollback snapshot differs from prior selection"))));
        }
    }
    let prior_state = PriorState {
        runtime_content_digest: prior.as_deref().and_then(|name| read_manifest(&request.runtime_root.join(name)).ok()).map(|manifest| manifest.content_digest),
        config_path: prior_config.map(|config| config.path.to_path_buf()),
        config_sha256: prior_config.map(|config| sha256_hex(config.bytes)),
    };
    reservation.ensure_current(clock, RuntimePhase::Stage).map_err(activation_step("check reservation before swap"))?;
    // The digest goes into the journal first, so a restore can tell whether the candidate went live.
    record_candidate(request.runtime_root, Some(digest), request.platform).map_err(activation_step("record candidate"))?;
    if let Err(error) = swap_in(request.runtime_root, prior.as_deref(), request.platform) {
        let _ = record_candidate(request.runtime_root, None, request.platform);
        return Err(Box::new(activation_step("swap candidate")(error)));
    }
    Ok((prior, prior_state))
}

/// The probe of the candidate at the fixed path failed, before any restart (GB-36): the candidate is rolled back OUT of the fixed path and the prior runtime
/// returns, under the reservation, for a complete proof and an incomplete one alike. `settled` is the outcome of [`settle`].
///
/// - Complete proof (the probe's tree is proven gone): the exact prior config is put back first when the caller handed it over, then
///   [`park_candidate`] moves the candidate to `runtime.failed` and `runtime.previous` back, with typed progress persisted at each journal boundary and
///   the prior runtime and config read back exactly. A first install (no prior) and Windows (a rename of a tree is possible, nothing runs from it) take
///   the plain swap back.
/// - Incomplete proof (the candidate may still run): the fence was already written by [`settle`]. On Unix, when the caller asked, the tree is parked at
///   `runtime.unreaped` (never deleted; a rename does not disturb a running executable) and the prior returns; otherwise, and on Windows, nothing moves.
///   Either way the fence names the actual path, the probe directory and the ownership record, and only a verified reap releases it.
///
/// `runtime_restored` stays false so the caller restores the definition and shims and restarts.
#[allow(clippy::too_many_arguments)]
fn roll_back_probe(
    request: &ActivationRequest<'_>,
    reservation: &RuntimeReservation,
    clock: &dyn Clock,
    prior: Option<&str>,
    prior_state: &PriorState,
    candidate: &CandidateIdentity,
    failure: HealthFailure,
    settled: RkResult<RuntimeOutcome>,
    fence: &Fence,
    live_dir: &Path,
) -> ActivationError {
    let HealthFailure { error, unreaped } = failure;
    let digest = candidate.content_digest.as_str();
    let outcome = match settled {
        Ok(outcome) => outcome,
        Err(settle_error) => {
            // The reservation ended: nothing further may be written under it, so the candidate stays where it is and the fence stays PENDING.
            return ActivationError {
                message: format!(
                    "{}; the probe's result could not be recorded under the reservation ({}): nothing was moved and the activation fence stays PENDING",
                    error.message, settle_error.message
                ),
                ..ActivationError::plain(error)
            };
        }
    };
    match unreaped {
        Some(unreaped) => {
            let RuntimeOutcome::Uncertain { marker, fence_error, .. } = &outcome else {
                return fail_safe_unreaped(error, unreaped, live_dir, Some("the probe settled without a fence".to_owned()), Some(outcome));
            };
            let fenced = match (marker, fence_error) {
                (Some(path), _) => format!("fenced by {}", path.display()),
                (None, Some(why)) => format!("it could NOT be fenced ({why})"),
                (None, None) => "it could NOT be fenced".to_owned(),
            };
            if !may_park_unreaped(request) || prior.is_none() {
                let why = if prior.is_none() { Some("a first install has no prior runtime to restore".to_owned()) } else { None };
                let mut kept = fail_safe_unreaped(error, unreaped, live_dir, why, Some(outcome.clone()));
                kept.message = format!("{} ({fenced})", kept.message);
                return kept;
            }
            if let Err(restore) = restore_config_first(request, prior_state) {
                let mut kept = fail_safe_unreaped(error, unreaped, live_dir, Some(restore), Some(outcome.clone()));
                kept.message = format!("{} ({fenced})", kept.message);
                return kept;
            }
            let proof = OwnedTreeProof::Incomplete { detail: unreaped.detail.clone() };
            let ownership = crate::cutover::read_candidate_ownership(unreaped.probe_root.as_deref());
            let parked = park_candidate(
                reservation,
                clock,
                &ParkRequest {
                    platform: request.platform,
                    candidate,
                    prior_dir_name: prior.unwrap_or_default(),
                    prior: prior_state,
                    proof: &proof,
                    probe_root: unreaped.probe_root.as_deref(),
                    endpoint: unreaped.endpoint.as_deref(),
                    ownership: ownership.as_ref(),
                },
                &no_park_fault,
            );
            match parked {
                Ok(RuntimeOutcome::Parked { candidate: moved, prior: readback, marker, generation }) => {
                    let _ = remove_fence(fence, request.platform);
                    let kept = moved.path.clone();
                    ActivationError {
                        message: format!(
                            "{}; the probe's candidate was not confirmed stopped ({}) and may still run: its tree was moved to {} (never deleted, {fenced}) and the prior runtime was swapped back and read back at {} (matches the expected prior: {})",
                            error.message,
                            unreaped.detail,
                            kept.display(),
                            readback.runtime_dir.display(),
                            readback.matches_expected
                        ),
                        runtime_restored: false,
                        commit_uncertain: false,
                        unreaped: Some(unreaped),
                        unreaped_kept_at: Some(kept),
                        runtime: Some(RuntimeOutcome::Parked { candidate: moved, prior: readback, marker, generation }),
                    }
                }
                Ok(other) => {
                    let named = describe_outcome(&other);
                    let mut kept = fail_safe_unreaped(error, unreaped, live_dir, Some(named), Some(other));
                    kept.message = format!("{} ({fenced})", kept.message);
                    kept
                }
                Err(park_error) => {
                    let mut kept = fail_safe_unreaped(error, unreaped, live_dir, Some(park_error.message), Some(outcome.clone()));
                    kept.message = format!("{} ({fenced})", kept.message);
                    kept
                }
            }
        }
        None => {
            // Complete proof: the probe's tree is gone. Nothing runs from the candidate, so it is moved out of the fixed path without a fence.
            let use_park = prior.is_some() && request.platform != Platform::Windows;
            if !use_park {
                if let Err(restore_error) = swap_back(request.runtime_root, prior, digest, request.platform) {
                    return ActivationError {
                        message: format!("runtime activation selected candidate without rollback: {}; health failure: {}", restore_error.message, error.message),
                        runtime: Some(outcome),
                        ..ActivationError::plain(error)
                    };
                }
                let _ = remove_fence(fence, request.platform);
                return ActivationError { runtime: Some(outcome), ..ActivationError::plain(error) };
            }
            if let Err(restore) = restore_config_first(request, prior_state) {
                return ActivationError {
                    message: format!("{}; {restore}; the candidate was left at {} (its probe tree is proven gone) and the activation fence stays PENDING", error.message, live_dir.display()),
                    runtime: Some(outcome),
                    ..ActivationError::plain(error)
                };
            }
            let proof = OwnedTreeProof::Complete;
            let parked = park_candidate(
                reservation,
                clock,
                &ParkRequest { platform: request.platform, candidate, prior_dir_name: prior.unwrap_or_default(), prior: prior_state, proof: &proof, probe_root: None, endpoint: None, ownership: None },
                &no_park_fault,
            );
            match parked {
                Ok(RuntimeOutcome::Parked { candidate: moved, prior: readback, marker, generation }) => {
                    let _ = remove_fence(fence, request.platform);
                    ActivationError {
                        message: format!(
                            "{}; the candidate was rolled back to {} and the prior runtime read back at {} (matches the expected prior: {})",
                            error.message,
                            moved.path.display(),
                            readback.runtime_dir.display(),
                            readback.matches_expected
                        ),
                        runtime: Some(RuntimeOutcome::Parked { candidate: moved, prior: readback, marker, generation }),
                        ..ActivationError::plain(error)
                    }
                }
                Ok(other) => {
                    let named = describe_outcome(&other);
                    ActivationError {
                        message: format!("runtime activation selected candidate without rollback: {named}; health failure: {}", error.message),
                        runtime: Some(other),
                        ..ActivationError::plain(error)
                    }
                }
                Err(park_error) => ActivationError {
                    message: format!("runtime activation selected candidate without rollback: {}; health failure: {}", park_error.message, error.message),
                    runtime: Some(outcome),
                    ..ActivationError::plain(error)
                },
            }
        }
    }
}

/// Puts the exact prior config back, with a readback, before the candidate is moved out of the fixed path (the service is stopped, so nothing reads the
/// config meanwhile). `Ok` when the caller handed over no prior config: it restores the config itself.
fn restore_config_first(request: &ActivationRequest<'_>, prior: &PriorState) -> Result<(), String> {
    let (Some(path), Some(guard)) = (prior.config_path.as_deref(), request.guard) else { return Ok(()) };
    let Some(config) = guard.prior_config else { return Ok(()) };
    restore_prior_config(path, Some(config.bytes), request.platform).map(|_| ()).map_err(|error| format!("the prior config {} could not be restored and read back: {}", path.display(), error.message))
}

/// A one-line statement of a runtime outcome that is not the one an operation expected, naming the ACTUAL candidate path when it has one.
fn describe_outcome(outcome: &RuntimeOutcome) -> String {
    match outcome {
        RuntimeOutcome::Uncertain { candidate, detail, marker, fence_error, .. } => format!(
            "the candidate is at {} ({detail}){}{}",
            candidate.path.display(),
            marker.as_ref().map(|path| format!("; fenced by {}", path.display())).unwrap_or_default(),
            fence_error.as_ref().map(|why| format!("; fence error: {why}")).unwrap_or_default()
        ),
        RuntimeOutcome::Restored { candidate, .. } => format!("the candidate was rolled back to where it ran from, {}", candidate.path.display()),
        other => format!("unexpected runtime outcome {other:?}"),
    }
}

/// Whether an unreaped post-swap candidate may be parked and the prior runtime swapped back: only when the caller asked, and never on Windows, where a
/// running executable's directory may not be renamable.
pub(crate) fn may_park_unreaped(request: &ActivationRequest<'_>) -> bool {
    request.restore_prior_on_unreaped && request.platform != Platform::Windows
}

/// Nothing is moved or deleted and the fence stays PENDING; the caller leaves the service stopped.
fn fail_safe_unreaped(error: RkError, unreaped: UnreapedHealth, live_dir: &Path, park_error: Option<String>, outcome: Option<RuntimeOutcome>) -> ActivationError {
    let note = park_error.map(|why| format!(" (the prior runtime could not be swapped back: {why})")).unwrap_or_default();
    ActivationError {
        message: format!(
            "{}; the probe's candidate was not confirmed stopped ({}) and may still run from {}: the runtime was NOT swapped back or deleted and the activation fence stays PENDING until the candidate is confirmed stopped{note}",
            error.message,
            unreaped.detail,
            live_dir.display()
        ),
        runtime_restored: false,
        commit_uncertain: false,
        unreaped: Some(unreaped),
        unreaped_kept_at: None,
        runtime: outcome,
    }
}

/// Verifies, starts and proves the swapped candidate, then commits the fence. Every
/// failure here triggers rollback.
fn confirm_candidate(request: &ActivationRequest<'_>, service: &dyn Service, staged: &StagedRuntime, candidate: &ActivationCandidate, fence: &Fence) -> RkResult<i64> {
    verify_bundle(&staged.dir, &staged.manifest)?;
    service.install_definition()?;
    let instance = service.restart_candidate(candidate, request.timeout_ms)?;
    let instance = service.probe_candidate(candidate, &instance, request.timeout_ms)?;
    let process = service.process_state(instance.pid, &staged.dir)?;
    assert_service_identity(&instance, &candidate.identity, &process, &staged.dir)?;
    verify_bundle(&staged.dir, &staged.manifest)?;
    if let Err(error) = commit_fence(fence, request.platform) {
        // A sync error may follow a durable commit. Never roll back a decision already on disk.
        match read_fence(&fence.path) {
            Ok(Some(current)) if current.schema == ACTIVATION_FENCE_SCHEMA && current.token_digest == fence.token_digest && current.runtime == fence.runtime => match current.state.as_str() {
                FENCE_COMMITTED => {
                    // Visibility after rename does not prove the directory entry survived a crash.
                    sync_directory(fence.path.parent().unwrap_or_else(|| Path::new(".")), request.platform)
                        .map_err(|_| RkError::coded(rustright_core::ErrorCode::new("RK_ACTIVATION_COMMIT_UNKNOWN"), "activation commit durability is unknown; retain candidate & journal"))?;
                }
                FENCE_PENDING => return Err(error),
                _ => return Err(RkError::coded(rustright_core::ErrorCode::new("RK_ACTIVATION_COMMIT_UNKNOWN"), "activation commit state is unknown; retain candidate & journal")),
            },
            _ => return Err(RkError::coded(rustright_core::ErrorCode::new("RK_ACTIVATION_COMMIT_UNKNOWN"), "activation commit state is unreadable; retain candidate & journal")),
        }
    }
    Ok(instance.pid)
}

/// Undoes a failed swap. Node `installManagedRuntime`'s catch block and its outer catch.
fn rollback_candidate(request: &ActivationRequest<'_>, service: &dyn Service, prior: Option<&str>, digest: &str, error: RkError, fence: &Fence) -> ActivationError {
    let restore = match request.rollback {
        Some(snapshot) => service.stop().and_then(|_| restore_selection(snapshot, request.config_path, request.platform)),
        None => swap_back(request.runtime_root, prior, digest, request.platform),
    };
    if let Err(restore_error) = restore {
        // Node: an exception here leaves the candidate live and the fence PENDING.
        return ActivationError {
            // Both: the restore's failure, and the failure that made the rollback necessary (rustright#132).
            message: format!("runtime activation selected candidate without rollback: {}; original failure: {}", restore_error.message, error.message),
            runtime_restored: false,
            commit_uncertain: false,
            unreaped: None,
            unreaped_kept_at: None,
            runtime: None,
        };
    }
    if let Err(fence_error) = remove_fence(fence, request.platform) {
        return ActivationError { message: fence_error.message, commit_uncertain: false, runtime_restored: false, unreaped: None, unreaped_kept_at: None, runtime: None };
    }
    match service.rollback(prior, request.timeout_ms) {
        Ok(_) => ActivationError {
            message: format!("runtime activation rolled back: {}", error.message),
            commit_uncertain: false,
            runtime_restored: true,
            unreaped: None,
            unreaped_kept_at: None,
            runtime: None,
        },
        Err(rollback_error) => ActivationError {
            message: format!("runtime activation rollback failed: {}; activation failure: {}", rollback_error.message, error.message),
            runtime_restored: false,
            commit_uncertain: false,
            unreaped: None,
            unreaped_kept_at: None,
            runtime: None,
        },
    }
}
