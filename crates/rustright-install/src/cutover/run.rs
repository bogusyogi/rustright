//! The in-place cutover: the drain, the stop and swap, and the rollback of a failed activation.

use super::*;

/// Runs one cutover.
pub fn run_cutover(request: &CutoverRequest, deps: &CutoverDeps<'_>) -> Result<CutoverReceipt, CutoverError> {
    // A candidate that survived its probe's stop may still run from the live runtime: neither the recovery below nor a stage may swap over it.
    refuse_fenced_staged_runtime(&request.runtime_root)?;
    // One reservation from the first mutation to the last: a concurrent stage, probe, clear or recovery never overwrites a tree in use.
    let reservation = reserve_runtime(request, deps)?;
    // An earlier cutover that replaced the config and never reached COMMITTED is undone before anything else is read,
    // staged or stopped (runtime.next, which the swap back needs absent, is not staged yet).
    recover_interrupted_config_swap(request, deps, &reservation)?;
    // A host that still has the pre-rename layout must go through `run_migrating_cutover`, which names both services.
    if let Some(plan) = layout::detect(request).map_err(CutoverError::before_stop)? {
        return Err(CutoverError::before_stop(RkError::new(format!(
            "this host still has the pre-rename layout (service {} is still defined); run the migrating cutover",
            plan.legacy.label.as_deref().or(plan.legacy.task_name.as_deref()).unwrap_or("of the previous names")
        ))));
    }
    require_windows_pipe(request).map_err(CutoverError::before_stop)?;
    preflight_cutover(request, deps, Some(reservation.deadline().absolute_ms)).map_err(CutoverError::before_stop)?;
    if !deps.service.domain_available().map_err(CutoverError::before_stop)? {
        return Err(CutoverError::before_stop(RkError::new(format!(
            "no GUI login session for uid {} (launchctl gui/{} unavailable); log in at the Mac before bootstrap or cutover — the running broker was left untouched",
            request.uid.unwrap_or_default(),
            request.uid.unwrap_or_default()
        ))));
    }
    let staged = stage_candidate(request, deps, &reservation, entry_name(request))?;
    let fence = begin_cutover_drain_bounded(&request.control_root, deps.clock, switch_budget_ms(request.cutover_grace_ms)).map_err(CutoverError::before_stop)?;
    let result = run_fenced(request, deps, &staged, &fence, &reservation);
    if result.as_ref().is_err_and(|error| error.code.as_deref() == Some("RK_ACTIVATION_COMMIT_UNKNOWN")) {
        return result;
    }
    // GB-113: a running broker (committed, restored, or never stopped) gets its admission back; only an unproved one keeps the pause, and says so.
    settle_admission(result, || resume_cutover_admission(request, deps), || end_cutover_drain(&fence))
}

fn run_fenced(request: &CutoverRequest, deps: &CutoverDeps<'_>, staged: &StagedRuntime, fence: &CutoverDrainFence, reservation: &RuntimeReservation) -> Result<CutoverReceipt, CutoverError> {
    let drained = drain_for_cutover(request, deps).map_err(CutoverError::before_stop)?;
    run_fenced_with(request, deps, staged, fence, reservation, drained)
}

/// The fenced part after cancellation: stop, swap, fixed-path probe, start & commit, or rollback.
pub(super) fn run_fenced_with(
    request: &CutoverRequest,
    deps: &CutoverDeps<'_>,
    staged: &StagedRuntime,
    fence: &CutoverDrainFence,
    reservation: &RuntimeReservation,
    drained: Drained,
) -> Result<CutoverReceipt, CutoverError> {
    // The drain is over: from here the cutover stops the old broker, swaps into the fixed path, probes there and restarts, or rolls back. The fence says so.
    mark_phase(fence, FENCE_PHASE_ACTIVATE);
    let shims = shim_plan(request).map_err(CutoverError::before_stop)?;
    // Everything the cutover rewrites is captured here, before the first rewrite.
    let mut captured = definition_files(request);
    captured.extend(shims.touched_files());
    let mut snapshot = match request.prior_snapshot.clone() {
        Some(snapshot) => Some(snapshot),
        None => snapshot_selection_split(&request.runtime_root, Some(&request.control_root), &request.config_path, None, &captured, request.platform).map_err(CutoverError::before_stop)?,
    };
    // BR3: the one config gate runs here, before the stop, with the live bytes read exactly: the exact prior bytes a rollback restores, the exact bytes
    // installed, and the complete semantic diff with the prior-byte digest. Its deadline is the cutover's absolute deadline.
    let gated = gate_cutover_config(request, deps.clock.now_ms(), Some(reservation.deadline().absolute_ms)).map_err(CutoverError::before_stop)?;
    let replace = request.config_next.is_some() || gated.candidate_bytes != gated.prior_bytes;
    let config = ConfigPlan { bytes: replace.then(|| gated.candidate_bytes.clone()), changes: gated.record.key_changes.clone() };
    for change in &config.changes {
        say(&format!("config key: {}", change.describe()));
    }
    // A replacement gets a receipt id and an event line (BR3). With no snapshot (a first install) there is no journal to restore the original from, so the
    // byte-exact original is also written beside the config first, and kept as the rollback copy.
    let swap = match &config.bytes {
        None => None,
        Some(_) => {
            if snapshot.is_none() {
                backup_config(request).map_err(CutoverError::before_stop)?;
            }
            Some(ConfigSwap {
                receipt_id: random_token(),
                changes: config.changes.clone(),
                from: snapshot.as_ref().map(|snapshot| snapshot.prior().to_owned()),
                to: request.version.clone(),
                event_log: event_log_path(&deps.config),
                path: None,
            })
        }
    };
    let restore_plan = swap.is_some().then_some(&gated);
    let rewrite = || write_definition_and_shims(request);
    // B13, BR3: the shims, config and runtime identity are re-read from disk, and the readback written and re-read, before the commit.
    let readback = InstallReadback {
        request,
        shims: &shims,
        config_bytes: &gated.candidate_bytes,
        manifest: &staged.manifest,
        control_root: history_control_root(&gated.candidate),
        clock: deps.clock,
        prior: std::cell::RefCell::new(None),
        written: std::cell::RefCell::new(None),
    };
    // `after_probe` runs only after the fixed-path probe attested the candidate, so the readback it
    // writes records `attestedProbe: true`; a failed probe rolls back and writes nothing.
    let verify = || readback.verify_and_write(true);
    let hooked = HookedService { inner: deps.service, before_install: &rewrite, after_probe: Some(&verify) };
    let probe = post_swap_probe(request, deps, reservation);
    let stop_and_activate = match reservation
        .ensure_current(deps.clock, RuntimePhase::Stage)
        .map_err(|error| Box::new(Failed::plain(error.message)))
        .and_then(|()| deps.service.stop().map_err(|error| Box::new(Failed::plain(error.message))))
    {
        Err(failed) => Err(failed),
        Ok(stop) if stop.listener_open => Err(Box::new(Failed::plain("the old broker listener is still open after service stop".to_owned()))),
        Ok(stop) => match apply_config_plan(request, snapshot.as_mut(), &config, &gated, swap.as_ref()).and_then(|()| log_config_event("CONFIG_KEYS_MIGRATED", swap.as_ref())) {
            // The old broker is stopped and nothing reads the config: it was replaced, original saved first. Any failure
            // from here on restores the original (`restart_after_failure`, the activation rollback); an interruption is
            // undone by `recover_interrupted_config_swap` at the next cutover.
            Err(error) => Err(Box::new(Failed::plain(error.message))),
            Ok(()) => {
                let guard = ActivationGuard { reservation, clock: deps.clock, prior_config: replace.then_some(PriorConfig { path: &request.config_path, bytes: &gated.prior_bytes }) };
                let activation_request = ActivationRequest {
                    control_root: &request.control_root,
                    runtime_root: &request.runtime_root,
                    fence_path: Path::new(deps.config.broker.activation_fence_path.as_deref().unwrap_or_default()),
                    config_path: &request.config_path,
                    version: &request.version,
                    source_revision: &request.source_revision,
                    broker_binary: &request.broker_binary,
                    broker_bundle: request.broker_bundle.as_deref(),
                    broker_sha256: &request.broker_sha256,
                    client_binary: &request.client_binary,
                    client_sha256: &request.client_sha256,
                    watchdog_binary: request.watchdog_binary.as_deref(),
                    watchdog_sha256: request.watchdog_sha256.as_deref(),
                    source_tree_clean: request.provenance.clean,
                    platform: request.platform,
                    timeout_ms: request.timeout_ms.min(reservation.deadline().phase_ms(deps.clock.now_ms())).max(1),
                    rollback: snapshot.as_ref(),
                    staged: Some(staged),
                    restore_prior_on_unreaped: true,
                    guard: Some(&guard),
                    keep_previous: false,
                };
                activate(&activation_request, &hooked, &probe).map(|activation| (stop, activation)).map_err(|error| Box::new(Failed::from(*error)))
            }
        },
    };

    if stop_and_activate.as_ref().is_err_and(|failed| !failed.commit_uncertain) {
        readback.rollback();
    }
    match stop_and_activate {
        Ok((stop, activation)) => {
            if let Some(snapshot) = &snapshot {
                let _ = discard_snapshot(snapshot);
            }
            // D2: the readback was written, re-read and compared before the commit (`InstallReadback`); a difference or a failed write failed the install.
            let readback = readback.path();
            Ok(CutoverReceipt {
                config_path: request.config_path.clone(),
                control_root: request.control_root.clone(),
                data_root: request.data_root.clone(),
                broker_drain: drained.broker,
                thin_drain: drained.thin,
                drain_path: drained.path,
                stop,
                activation,
                migration: None,
                config_keys: config.changes,
                config_change: Some(gated.record),
                readback,
            })
        }
        Err(failed) if failed.commit_uncertain => Err(CutoverError { message: failed.message, broker_restored: Some(false), code: Some("RK_ACTIVATION_COMMIT_UNKNOWN".to_owned()) }),
        // A post-swap candidate that may still run is fenced and left exactly as it is: no restore, no restart, no deletion (RA-20).
        // On Unix the candidate tree was parked at `runtime.unreaped` and the prior runtime swapped back: restore the config and restart the prior broker.
        Err(failed) if failed.unreaped.is_some() && failed.kept_at.is_some() => {
            Err(unreaped_failure_with_restore(request, deps, RestoreTarget { snapshot: snapshot.as_ref(), swap: swap.as_ref(), restore_plan }, *failed, fence, reservation))
        }
        Err(failed) if failed.unreaped.is_some() => Err(unreaped_failure(&request.runtime_root, &failed)),
        Err(failed) => Err(restart_after_failure(request, deps, snapshot.as_ref(), swap.as_ref(), restore_plan, failed.message, failed.runtime_restored, fence, reservation)),
    }
}
