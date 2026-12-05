//! The typed end of a runtime operation: staging under the identity gate, the settled probe, and the clearing of a fence.

use super::*;

/// The typed proof that the candidate's owned process tree is gone (`Complete`) or may still run (`Incomplete`). Anything short of a complete proof is
/// `Incomplete`: a missing record, an unreadable identity and an unconfirmed stop are never "stopped".
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum OwnedTreeProof {
    Complete,
    Incomplete { detail: String },
}

/// The end of the post-swap probe of the candidate at the fixed path: the functional result and the tree proof kept apart.
#[derive(Debug)]
pub struct ProbeEvidence {
    pub functional: RkResult<()>,
    pub proof: OwnedTreeProof,
    pub probe_root: Option<PathBuf>,
    pub endpoint: Option<String>,
    pub ownership: Option<PersistedTree>,
}

/// The typed end of one runtime operation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RuntimeOutcome {
    /// Verified (identity, digests) and staged in `runtime.next`.
    Staged { candidate: CandidateIdentity, generation: u64 },
    /// The post-swap functional probe of the candidate at the fixed path passed and its owned tree is proven gone.
    Probed { candidate: CandidateIdentity, generation: u64 },
    /// The post-swap probe failed with a complete tree proof. Nothing was deleted or moved: the caller rolls back with [`park_candidate`] and a
    /// `Complete` proof, which restores the exact prior runtime.
    Rejected { candidate: CandidateIdentity, generation: u64, error: String },
    /// The candidate tree was moved out of the fixed path (to `runtime.unreaped` for an incomplete proof, to `runtime.failed` for a complete one), the
    /// prior runtime is back at its name, and `prior` is the exact readback. `marker` is the fence, present only for an incomplete proof.
    Parked { candidate: CandidateIdentity, generation: u64, prior: PriorReadback, marker: Option<PathBuf> },
    /// A park that found nothing to do or finished rolling the candidate back to where it ran from; the candidate stays fenced.
    Restored { candidate: CandidateIdentity, generation: u64 },
    /// The candidate may still run, or the state is not one this operation may act on: nothing was deleted or replaced, the tree and probe root are
    /// retained, `candidate` is its ACTUAL current path and identity, and `prior` is what the restore must read back. `marker` is the fence when one was written.
    Uncertain { candidate: CandidateIdentity, generation: u64, detail: String, marker: Option<PathBuf>, fence_error: Option<String>, probe_root: Option<PathBuf>, prior: Option<PriorState> },
}

impl RuntimeOutcome {
    pub fn generation(&self) -> u64 {
        match self {
            Self::Staged { generation, .. }
            | Self::Probed { generation, .. }
            | Self::Rejected { generation, .. }
            | Self::Parked { generation, .. }
            | Self::Restored { generation, .. }
            | Self::Uncertain { generation, .. } => *generation,
        }
    }
}

/// The identity gate inputs of a stage: the command runner that reads signatures and whether unsigned bare brokers are allowed (tests and labs).
#[derive(Clone, Copy)]
pub struct IdentityGate<'a> {
    pub runner: &'a dyn crate::runner::CommandRunner,
    pub allow_unsigned: bool,
}

/// Stages under an already held reservation, after the expected-identity gate: identity of the candidate (bare or bundle) is read back and compared
/// BEFORE `runtime.next` is touched, then the staged copy's own identity is read back too (the bytes that will go live). Both reads are static
/// `codesign` readbacks: nothing is executed from `runtime.next` (GB-36), which is only ever swapped into the fixed path and probed there. A refusal changes nothing live.
pub fn stage_verified(reservation: &RuntimeReservation, clock: &dyn Clock, input: &StageInput<'_>, gate: &IdentityGate<'_>) -> RkResult<RuntimeOutcome> {
    reservation.enter(clock, RuntimePhase::Stage)?;
    require_install_identity(gate.runner, input.platform, input.broker_bundle, input.broker_binary, gate.allow_unsigned)?;
    let staged = stage_runtime_reserved(reservation, clock, input)?;
    verify_bundle(&staged.dir, &staged.manifest)?;
    require_runtime_identity(gate.runner, &staged.dir, input.platform, gate.allow_unsigned)?;
    Ok(RuntimeOutcome::Staged { candidate: CandidateIdentity::of(&staged), generation: reservation.generation() })
}

/// Settles the end of the post-swap probe under the reservation. GB-36 (Adrian): a candidate is never launched or probed from `runtime.next`; the update
/// drains, stops the old broker, swaps the candidate into the fixed path and probes it THERE, so `candidate.path` must be `<runtime_root>/runtime` and any
/// other path is refused. An incomplete tree proof writes the generation-bound fence naming the actual candidate, its probe root and the prior
/// runtime/config, and returns `Uncertain`; it never deletes or replaces the tree (the caller then parks it with [`park_candidate`]). A complete proof
/// with a passed functional job is `Probed`; with a failed one the outcome is `Rejected` and the caller rolls back with [`park_candidate`] and a
/// `Complete` proof. This function deletes and moves nothing.
pub fn settle_probe(reservation: &RuntimeReservation, clock: &dyn Clock, candidate: &CandidateIdentity, evidence: ProbeEvidence, prior: Option<PriorState>) -> RkResult<RuntimeOutcome> {
    if candidate.path != reservation.runtime_root().join(LIVE_DIR) {
        return Err(RkError::new(format!(
            "{} is not the fixed runtime path: a candidate is probed only after the swap, at {}, and never from {NEXT_DIR}",
            candidate.path.display(),
            reservation.runtime_root().join(LIVE_DIR).display()
        )));
    }
    reservation.enter(clock, RuntimePhase::Probe)?;
    let candidate = candidate.clone();
    let generation = reservation.generation();
    match evidence.proof {
        OwnedTreeProof::Incomplete { detail } => {
            let functional = match &evidence.functional {
                Ok(()) => "the functional job passed".to_owned(),
                Err(error) => format!("the functional probe failed: {}", error.message),
            };
            let mut marker = RuntimeMarker::for_candidate(&candidate, &detail);
            marker.probe_root = evidence.probe_root.clone();
            marker.endpoint = evidence.endpoint.clone();
            marker.ownership = evidence.ownership.clone();
            marker.prior = prior.clone();
            let (written, fence_error) = match write_marker(reservation, clock, RuntimePhase::Probe, marker) {
                Ok(path) => (Some(path), None),
                Err(error) => (None, Some(error.message)),
            };
            Ok(RuntimeOutcome::Uncertain { candidate, generation, detail: format!("{detail}; {functional}"), marker: written, fence_error, probe_root: evidence.probe_root, prior })
        }
        OwnedTreeProof::Complete => match evidence.functional {
            Ok(()) => Ok(RuntimeOutcome::Probed { candidate, generation }),
            Err(error) => Ok(RuntimeOutcome::Rejected { candidate, generation, error: error.message }),
        },
    }
}

/// What `clear` did.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ClearOutcome {
    /// There was no marker.
    NothingToClear,
    /// The proof was complete; the marker (and the parked tree, if this installer parked it) was removed.
    Cleared { generation: u64 },
    /// The proof was incomplete; the marker and tree stay.
    Retained { detail: String },
}

/// Clears the marker under the reservation, only for a complete proof about the marker that was read, and only if that same marker (every field,
/// including generation and token) is still there when it is removed: a newer marker is never deleted. An unreadable marker, or one newer than this
/// reservation, refuses. A proven reap also releases a tree this installer parked at `runtime.unreaped`.
pub fn clear_marker(reservation: &RuntimeReservation, clock: &dyn Clock, proof: &dyn Fn(&RuntimeMarker) -> RkResult<OwnedTreeProof>) -> RkResult<ClearOutcome> {
    reservation.enter(clock, RuntimePhase::Clear)?;
    let root = reservation.runtime_root();
    let marker = match read_marker(root) {
        MarkerState::Absent => return Ok(ClearOutcome::NothingToClear),
        MarkerState::Unreadable { detail } => return Err(RkError::new(format!("the fence cannot be cleared: {detail}; it stays"))),
        MarkerState::Present(marker) => marker,
    };
    if marker.generation > reservation.generation() {
        return Err(RkError::new(format!("the fence is generation {}, newer than this reservation ({}); it stays", marker.generation, reservation.generation())));
    }
    if let OwnedTreeProof::Incomplete { detail } = proof(&marker)? {
        return Ok(ClearOutcome::Retained { detail });
    }
    reservation.ensure_current(clock, RuntimePhase::Clear)?;
    if read_marker(root) != MarkerState::Present(marker.clone()) {
        return Err(RkError::new("the fence changed while its proof was read; it stays"));
    }
    // The parked tree goes first: a tree that cannot be removed keeps its fence, so the marker never outlives a clear that did not happen.
    let parked = root.join(UNREAPED_DIR);
    if marker.staged_dir == parked {
        if let Err(error) = remove_tree_with_retry(&parked, reservation.platform) {
            return Ok(ClearOutcome::Retained { detail: format!("the parked tree {} could not be removed ({}); the fence and the tree stay", parked.display(), error.message) });
        }
    }
    let path = unreaped_marker_path(root);
    fs::remove_file(&path).map_err(|error| RkError::new(format!("cannot clear the fence {}: {error}", path.display())))?;
    let _ = fs::remove_file(root.join(PARK_PROGRESS_FILE));
    sync_directory(root, reservation.platform)?;
    Ok(ClearOutcome::Cleared { generation: marker.generation })
}
