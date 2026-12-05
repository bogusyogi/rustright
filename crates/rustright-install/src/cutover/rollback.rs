//! What a failed cutover restores, and how it reports a candidate that may still run.

use super::*;

/// Why an activation, or a step before it, failed after the old broker stopped: the activation's message and its typed runtime outcome (the actual
/// candidate path, the proof, the prior readback, the fence), so the rollback names them and a candidate that may still run is never moved over.
pub(super) struct Failed {
    pub(super) message: String,
    pub(super) commit_uncertain: bool,
    pub(super) runtime_restored: bool,
    pub(super) unreaped: Option<UnreapedHealth>,
    pub(super) kept_at: Option<PathBuf>,
    pub(super) runtime: Option<RuntimeOutcome>,
}

impl Failed {
    pub(super) fn plain(message: String) -> Self {
        Self { message, commit_uncertain: false, runtime_restored: false, unreaped: None, kept_at: None, runtime: None }
    }
}

impl From<ActivationError> for Failed {
    fn from(error: ActivationError) -> Self {
        Self {
            message: error.message,
            commit_uncertain: error.commit_uncertain,
            runtime_restored: error.runtime_restored,
            unreaped: error.unreaped,
            kept_at: error.unreaped_kept_at,
            runtime: error.runtime,
        }
    }
}

/// What the typed runtime outcome of a failed activation says about the fence and the candidate, for the operator: the marker that fences the candidate (written
/// under the reservation, naming the actual candidate path and probe root) or why it could not be written.
fn fence_note(failed: &Failed) -> String {
    match &failed.runtime {
        Some(RuntimeOutcome::Uncertain { candidate, marker, fence_error, probe_root, .. }) => {
            let probe = probe_root.as_ref().map(|root| format!(", probe directory {}", root.display())).unwrap_or_default();
            match (marker, fence_error) {
                (Some(path), _) => format!("fenced as possibly live by {} (candidate at {}{probe}); no later cutover restores, stages or replaces it until a verified reap clears that fence (rustright-install clear-unreaped)", path.display(), candidate.path.display()),
                (None, Some(why)) => format!("it could NOT be fenced ({why}); do not run another cutover until the candidate is confirmed stopped (candidate at {}{probe})", candidate.path.display()),
                (None, None) => format!("it could NOT be fenced; do not run another cutover until the candidate is confirmed stopped (candidate at {}{probe})", candidate.path.display()),
            }
        }
        Some(RuntimeOutcome::Parked { candidate, marker, prior, .. }) => format!(
            "{}; the candidate tree is at {} and the prior runtime reads back at {} (matches the expected prior: {})",
            marker.as_ref().map(|path| format!("fenced by {} until a verified reap clears it (rustright-install clear-unreaped)", path.display())).unwrap_or_else(|| "not fenced".to_owned()),
            candidate.path.display(),
            prior.runtime_dir.display(),
            prior.matches_expected
        ),
        _ => "it may be fenced by the marker beside the runtime directories; run clear-unreaped for the exact state".to_owned(),
    }
}

/// The failure of a cutover whose post-swap probe candidate was not confirmed stopped (RA-20): the live runtime it runs from is fenced as possibly live
/// and nothing is restored, restarted or deleted. The activation already wrote the generation-bound fence under the reservation. The rollback journal and
/// the replaced config stay for recovery, which the fence also refuses to run before a verified reap clears it (`clear-unreaped`).
pub(super) fn unreaped_failure(runtime_root: &Path, failed: &Failed) -> CutoverError {
    let live = runtime_root.join(LIVE_DIR);
    CutoverError {
        message: format!("{}; the live runtime {} is KEPT intact (nothing was swapped back, restored, restarted or deleted) and {}", failed.message, live.display(), fence_note(failed)),
        broker_restored: Some(false),
        code: Some(CANDIDATE_UNREAPED_CODE.to_owned()),
    }
}

/// What a failed cutover restores: the rollback snapshot, the config replacement it made (`swap`) and the exact prior bytes the gate read
/// (`restore_plan`).
pub(super) struct RestoreTarget<'a> {
    pub(super) snapshot: Option<&'a RollbackSnapshot>,
    pub(super) swap: Option<&'a ConfigSwap>,
    pub(super) restore_plan: Option<&'a ConfigChangePlan>,
}

/// The failure of a cutover whose post-swap candidate may still run but whose prior runtime was swapped back (Unix, where renaming a running tree does
/// not disturb it): the candidate's tree is held at `runtime.unreaped`, fenced against deletion and later stages until a verified reap, and the
/// prior config, definition and runtime are restored and the prior broker restarted. The typed code stays `CANDIDATE_UNREAPED`; `broker_restored` is the
/// restart's own outcome.
pub(super) fn unreaped_failure_with_restore(
    request: &CutoverRequest,
    deps: &CutoverDeps<'_>,
    restore: RestoreTarget<'_>,
    failed: Failed,
    fence: &CutoverDrainFence,
    reservation: &RuntimeReservation,
) -> CutoverError {
    let note = fence_note(&failed);
    let held_at = failed.kept_at.clone().unwrap_or_else(|| request.runtime_root.join(crate::activation::UNREAPED_DIR));
    let restored = restart_after_failure(request, deps, restore.snapshot, restore.swap, restore.restore_plan, failed.message, false, fence, reservation);
    CutoverError {
        message: format!("{}; the unreaped candidate tree was moved to {} (never deleted) and {note}; the prior runtime was swapped back", restored.message, held_at.display()),
        broker_restored: restored.broker_restored,
        code: Some(CANDIDATE_UNREAPED_CODE.to_owned()),
    }
}

/// The signing identity of the restored prior runtime, read back after a rollback (RR-IDENTITY `require_runtime_identity`) so the prior identity is shown,
/// not assumed. Evidence for the operator, never a gate: a prior that was never signed (a Node-era runtime, a lab install) reports why, and the rollback
/// has already restored it. `allow_unsigned` is the request's. Empty off macOS and when no runner is supplied.
fn prior_identity_note(request: &CutoverRequest, deps: &CutoverDeps<'_>, snapshot: Option<&RollbackSnapshot>) -> String {
    let (Some(runner), Some(snapshot)) = (deps.runner, snapshot) else { return String::new() };
    if request.platform != Platform::Darwin {
        return String::new();
    }
    let prior_dir = request.runtime_root.join(snapshot.prior());
    match require_runtime_identity(runner, &prior_dir, request.platform, request.allow_unsigned) {
        Ok(Some(readback)) => format!("; the restored prior runtime {} reads back as {} (team {})", prior_dir.display(), readback.identifier, readback.team_identifier),
        Ok(None) => String::new(),
        Err(error) => format!("; the restored prior runtime {} did NOT read back an expected identity: {}", prior_dir.display(), error.message),
    }
}

/// Restarts the broker after a failed cutover. On macOS, a snapshot is restored first unless
/// activation already rolled back. A failure here is appended to the message and marks the broker not restored. The replaced config is put back from the
/// exact prior bytes the gate read (`restore_plan`), with a readback that must equal them.
#[allow(clippy::too_many_arguments)]
pub(super) fn restart_after_failure(
    request: &CutoverRequest,
    deps: &CutoverDeps<'_>,
    snapshot: Option<&RollbackSnapshot>,
    swap: Option<&ConfigSwap>,
    restore_plan: Option<&ConfigChangePlan>,
    message: String,
    runtime_restored: bool,
    fence: &CutoverDrainFence,
    reservation: &RuntimeReservation,
) -> CutoverError {
    mark_rollback(fence, deps.clock);
    // The prior runtime is restored here when the activation could not (on every platform: the Windows restore no
    // longer fails on a running agent shim, see `fsutil::write_atomic`). Only a restored prior counts as
    // "broker restored", and only then does the rollback journal go (rustright#132): starting whatever is in place
    // after a failed restore is not a rollback.
    // No snapshot: nothing was installed before, so there is no prior to restore; a first install's config comes back byte-exact (BR3), and the scheduled
    // task is registered again from the restored task XML.
    let mut config_note = String::new();
    let config_restored = match restore_plan {
        Some(plan) => match plan.restore(&request.config_path, request.platform) {
            Ok(_) => true,
            Err(error) => {
                config_note = format!("; {}", error.message);
                false
            }
        },
        None => true,
    };
    // The journal restore moves the candidate out of the fixed path, so it runs only while the reservation is still ours and inside the cutover's absolute
    // deadline. When it is not, nothing more is moved: the journal, the fence and the reservation's record stay as the durable statement of what is left.
    let restore_allowed =
        runtime_restored || snapshot.is_none() || reservation.ensure_current(deps.clock, RuntimePhase::Restore).map_err(|error| config_note.push_str(&format!("; {}", error.message))).is_ok();
    let restored = config_restored
        && restore_allowed
        && (runtime_restored || snapshot.is_none_or(|snapshot| deps.service.stop().and_then(|_| restore_selection(snapshot, &request.config_path, request.platform)).is_ok()));
    let restored = restored && (snapshot.is_none() || deps.service.reregister_definition().is_ok());
    // Never restart or RESUME against a runtime/config pair that was not restored.
    let started = if restored { Some(deps.service.start()) } else { None };
    // BR3: a rollback of a replaced config says so in the event log, with the same receipt id as the migration line.
    let event = match swap {
        Some(swap) if config_restored => {
            log_config_event("CONFIG_KEYS_RESTORED", Some(swap)).err().map(|error| format!("; the event log could not record the rollback: {}", error.message)).unwrap_or_default()
        }
        _ => String::new(),
    };
    let identity = if restored { prior_identity_note(request, deps, snapshot) } else { String::new() };
    let message = format!("{message}{config_note}{event}{identity}");
    match started {
        Some(Ok(())) => {
            if let Some(snapshot) = snapshot {
                let _ = discard_snapshot(snapshot);
            }
            CutoverError { message, broker_restored: Some(true), code: None }
        }
        None => CutoverError {
            message: format!("{message}; the prior runtime was not restored; restart was withheld and the rollback journal is kept for recovery"),
            broker_restored: Some(false),
            code: None,
        },
        Some(Err(error)) => CutoverError { message: format!("{message}; broker restart also failed: {}", error.message), broker_restored: Some(false), code: None },
    }
}
