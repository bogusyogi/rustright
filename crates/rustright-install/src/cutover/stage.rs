//! Staging the candidate and the post-swap probe, under the runtime reservation the cutover holds.

use super::*;

/// The one absolute deadline of a cutover's runtime mutations, read on the cutover's own clock: the stage budget, the whole switch budget (the drain bound
/// plus the rollback margin: 60 minutes by default, a bound and not an ETA) and four probe/restart calls. A phase may spend what is left of
/// it, never more; rollback is inside it.
pub fn cutover_runtime_deadline(request: &CutoverRequest, now_ms: u64) -> RuntimeDeadline {
    let switch = switch_budget_ms(request.cutover_grace_ms);
    let total = DEFAULT_STAGE_TOTAL_MS.saturating_add(switch).saturating_add(request.timeout_ms.saturating_mul(4));
    RuntimeDeadline::new(now_ms, total, switch.max(DEFAULT_STAGE_PHASE_MS).max(request.timeout_ms))
}

/// Takes the per-runtime mutation reservation that covers every step of this cutover that touches `runtime`, `runtime.next`, the unreaped marker, the park
/// journal or the parked tree: staging, the swap, the probe, the rollback, and the recovery of an earlier interrupted cutover. A live holder refuses.
pub(super) fn reserve_runtime(request: &CutoverRequest, deps: &CutoverDeps<'_>) -> Result<RuntimeReservation, CutoverError> {
    RuntimeReservation::acquire(&request.runtime_root, request.platform, deps.clock, cutover_runtime_deadline(request, deps.clock.now_ms()), RuntimePhase::Stage).map_err(CutoverError::before_stop)
}

/// The probe closure the activation runs from the fixed path after the swap (GB-36): the staged client's `--version` self-test, then the functional
/// broker probe, each bounded by what is left of the cutover's absolute deadline. Failing before the broker is launched is a plain failure: nothing was
/// started, so the owned-tree proof is complete.
pub(super) fn post_swap_probe<'a>(request: &'a CutoverRequest, deps: &'a CutoverDeps<'a>, reservation: &'a RuntimeReservation) -> impl Fn(&Path) -> Result<(), HealthFailure> + 'a {
    move |dir: &Path| {
        reservation.ensure_current(deps.clock, RuntimePhase::Probe).map_err(HealthFailure::from)?;
        let bound = request.timeout_ms.min(reservation.deadline().phase_ms(deps.clock.now_ms()));
        self_test_fixed_client(request, deps, dir).map_err(HealthFailure::from)?;
        (deps.health)(dir, bound)
    }
}

/// Before the fence, drain or stop: verify the candidate's expected signing identity (RR-IDENTITY: a bundle is never skippable, a bare binary unless
/// `--allow-unsigned`; the bytes staged into `runtime.next` are read back too) and stage it into `runtime.next`, verifying its pins and content digest,
/// under the reservation the cutover holds. NOTHING is launched here and nothing is ever launched from `runtime.next` (GB-36): the candidate first runs
/// after the swap, from the fixed path. The live service and `runtime/` are never touched on failure.
pub(super) fn stage_candidate(request: &CutoverRequest, deps: &CutoverDeps<'_>, reservation: &RuntimeReservation, live_entry: Option<&str>) -> Result<StagedRuntime, CutoverError> {
    // A `runtime.next` whose candidate could not be proven stopped may still be running from that tree: staging replaces it in place, so refuse.
    refuse_fenced_staged_runtime(&request.runtime_root)?;
    let input = StageInput {
        runtime_root: &request.runtime_root,
        version: &request.version,
        source_revision: &request.source_revision,
        broker_binary: &request.broker_binary,
        broker_sha256: &request.broker_sha256,
        client_binary: &request.client_binary,
        client_sha256: &request.client_sha256,
        watchdog_binary: request.watchdog_binary.as_deref(),
        watchdog_sha256: request.watchdog_sha256.as_deref(),
        source_tree_clean: request.provenance.clean,
        platform: request.platform,
        broker_bundle: request.broker_bundle.as_deref(),
        live_entry,
    };
    match deps.runner {
        Some(runner) => {
            let outcome = stage_verified(reservation, deps.clock, &input, &IdentityGate { runner, allow_unsigned: request.allow_unsigned }).map_err(CutoverError::before_stop)?;
            let RuntimeOutcome::Staged { candidate, .. } = outcome else {
                return Err(CutoverError::before_stop(RkError::new(format!("staging the candidate ended in an unexpected state: {outcome:?}"))));
            };
            let manifest = read_manifest(&candidate.path).map_err(CutoverError::before_stop)?;
            Ok(StagedRuntime { dir: candidate.path, manifest })
        }
        None => {
            let staged = stage_runtime_reserved(reservation, deps.clock, &input).map_err(CutoverError::before_stop)?;
            verify_bundle(&staged.dir, &staged.manifest).map_err(CutoverError::before_stop)?;
            Ok(staged)
        }
    }
}

/// The staged client's `--version` self-test, run from the FIXED path after the swap and before the restart: it reads no data root and opens no volume, so
/// it cannot raise a TCC prompt, and it runs from `runtime`, never from `runtime.next` (GB-36). A failure is a probe failure: the candidate is rolled back.
/// Skipped when no runner is supplied.
fn self_test_fixed_client(request: &CutoverRequest, deps: &CutoverDeps<'_>, live_dir: &Path) -> RkResult<()> {
    let Some(runner) = deps.runner else { return Ok(()) };
    let client = live_dir.join(crate::runtime::binary_name(crate::runtime::CLIENT_STEM, request.platform));
    let output = runner.run(&client.to_string_lossy(), &["--version"]).map_err(|error| RkError::new(format!("candidate self-test could not run {}: {}", client.display(), error.message)))?;
    if output.status != 0 {
        return Err(RkError::new(format!("candidate self-test failed: {} --version exited {} ({})", client.display(), output.status, output.stderr.trim())));
    }
    Ok(())
}
