//! The rollback of a candidate that failed its post-swap probe at the fixed path: typed progress at every boundary.

use super::*;

/// Typed progress of a park/restore, persisted at each journal boundary.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum ParkStep {
    Begun,
    CandidateParked,
    PriorRestored,
    Done,
    RolledBack,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ParkProgress {
    pub generation: u64,
    pub token_digest: String,
    pub step: ParkStep,
    pub candidate: CandidateIdentity,
    pub parked: PathBuf,
    pub prior_dir_name: String,
}

/// Reads the park journal. `Ok(None)` when there is none.
pub fn read_park_progress(runtime_root: &Path) -> RkResult<Option<ParkProgress>> {
    match fs::read(runtime_root.join(PARK_PROGRESS_FILE)) {
        Ok(bytes) => serde_json::from_slice(&bytes).map(Some).map_err(|error| RkError::new(format!("the park journal is invalid: {error}"))),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(io_error(error)),
    }
}

/// Every boundary of park/restore where a fault is injected in tests: before each rename, sync and journal write.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ParkBoundary {
    MarkerWrite,
    JournalBegun,
    RenameCandidate,
    SyncCandidate,
    JournalParked,
    RenamePrior,
    SyncPrior,
    JournalRestored,
    ClearCandidateRecord,
    JournalDone,
}

/// The fault seam of [`park_candidate`]: returning `Err` makes that boundary fail as if its syscall had. Production passes [`no_park_fault`].
pub type ParkFault<'a> = dyn Fn(ParkBoundary) -> io::Result<()> + 'a;

pub fn no_park_fault(_: ParkBoundary) -> io::Result<()> {
    Ok(())
}

/// One park of an unreaped candidate tree.
pub struct ParkRequest<'a> {
    pub platform: Platform,
    /// The candidate, `path` being where it runs from now (the live `runtime`, or `runtime.unreaped` when resuming).
    pub candidate: &'a CandidateIdentity,
    /// The selection name `runtime.previous` returns to (`runtime` in the fixed layout).
    pub prior_dir_name: &'a str,
    pub prior: &'a PriorState,
    /// The tree proof; parking only applies to an `Incomplete` one.
    pub proof: &'a OwnedTreeProof,
    pub probe_root: Option<&'a Path>,
    pub endpoint: Option<&'a str>,
    pub ownership: Option<&'a PersistedTree>,
}

/// The rollback of a candidate that failed its post-swap probe at the fixed path (GB-36), Unix: moves the candidate tree out of `runtime` and swaps
/// `runtime.previous` back to the prior name, under the reservation, with typed progress persisted at every journal boundary. With an `Incomplete` proof
/// the tree may still run: it goes to `runtime.unreaped` (a rename does not disturb a running executable) and is fenced. With a `Complete` proof (the
/// failed probe's tree is proven gone) it goes to `runtime.failed` and no fence is written; an older `runtime.failed` is replaced, as the swap-back does,
/// only when no fence exists. For an incomplete proof the fence is written FIRST, naming the candidate at its actual path, and follows it. The operation acts on disk facts, so calling it again resumes an interrupted park from the exact state it left
/// (candidate parked and prior not yet back, or prior back and the journal not finished). It never deletes a tree and never replaces `runtime.unreaped`
/// or an existing prior. A failure after the candidate moved but before the prior returned renames the candidate back to where it ran from, when that
/// is still safe. Every failure after the fence is `Uncertain` with the actual candidate path. Windows (a running tree's directory may not be renamed)
/// moves nothing: the fence is written and `Uncertain` returned, the migrating state stays as it was.
pub fn park_candidate(reservation: &RuntimeReservation, clock: &dyn Clock, request: &ParkRequest<'_>, fault: &ParkFault<'_>) -> RkResult<RuntimeOutcome> {
    let (fenced, detail) = match request.proof {
        OwnedTreeProof::Incomplete { detail } => (true, detail.clone()),
        OwnedTreeProof::Complete => (false, "the candidate's owned tree is proven gone; its failed post-swap probe is rolled back".to_owned()),
    };
    let detail = &detail;
    reservation.enter(clock, RuntimePhase::Park)?;
    let root = reservation.runtime_root().to_path_buf();
    let generation = reservation.generation();
    let live = root.join(LIVE_DIR);
    let previous = root.join(PREVIOUS_DIR);
    let parked = root.join(if fenced { UNREAPED_DIR } else { FAILED_DIR });
    let source = root.join(request.prior_dir_name);
    let platform = request.platform;
    let digest = request.candidate.content_digest.as_str();
    let is_candidate = |dir: &Path| fs::symlink_metadata(dir).is_ok() && read_manifest(dir).is_ok_and(|manifest| manifest.content_digest == digest);
    let at_live = is_candidate(&live);
    let at_parked = is_candidate(&parked);
    let exists = |path: &Path| fs::symlink_metadata(path).is_ok();
    let mut at = if at_parked { parked.clone() } else { request.candidate.path.clone() };
    let identity_at = |path: &Path| request.candidate.at(path);
    let marker_at = |path: &Path| {
        let mut marker = RuntimeMarker::for_candidate(&identity_at(path), detail);
        marker.probe_root = request.probe_root.map(Path::to_path_buf);
        marker.endpoint = request.endpoint.map(str::to_owned);
        marker.ownership = request.ownership.cloned();
        marker.prior = Some(request.prior.clone());
        marker.parked_at = if path == parked { Some(parked.clone()) } else { None };
        marker
    };
    // The fence is written only for an incomplete proof; a complete one has no tree left to fence.
    let put_marker = |phase: RuntimePhase, path: &Path| -> RkResult<Option<PathBuf>> {
        if fenced {
            write_marker(reservation, clock, phase, marker_at(path)).map(Some)
        } else {
            reservation.ensure_current(clock, phase).map(|()| None)
        }
    };
    let uncertain = |at: &Path, why: String, marker: Option<PathBuf>, fence_error: Option<String>| RuntimeOutcome::Uncertain {
        candidate: identity_at(at),
        generation,
        detail: format!("{detail}; {why}"),
        marker,
        fence_error,
        probe_root: request.probe_root.map(Path::to_path_buf),
        prior: Some(request.prior.clone()),
    };
    // The fence first. Without one nothing moves.
    if let Err(error) = fault(ParkBoundary::MarkerWrite) {
        return Ok(uncertain(&at, format!("the fence could not be written ({error}); nothing was moved"), None, Some(error.to_string())));
    }
    let marker_path = match put_marker(RuntimePhase::Park, &at) {
        Ok(path) => path,
        Err(error) => return Ok(uncertain(&at, "the fence could not be written; nothing was moved".to_owned(), None, Some(error.message))),
    };
    if platform == Platform::Windows {
        return Ok(uncertain(&at, format!("Windows cannot rename a running tree: it stays at {} and the service stays down", at.display()), marker_path.clone(), None));
    }
    // A complete proof has no fence to protect an older `runtime.failed`, which the swap-back also replaces: it is an old rejected candidate kept for
    // inspection. A fenced (incomplete) park never replaces anything at `runtime.unreaped`.
    if !fenced && at_live && !at_parked && previous.is_dir() && exists(&parked) && read_marker(&root) == MarkerState::Absent {
        if let Err(error) = remove_tree_with_retry(&parked, platform) {
            return Ok(uncertain(&at, format!("an older {} could not be replaced ({}); nothing was moved", parked.display(), error.message), marker_path.clone(), None));
        }
    }
    // Which disk state this is. Anything else is not acted on.
    let fresh = at_live && !at_parked && !exists(&parked) && !exists(&root.join(NEXT_DIR)) && previous.is_dir() && (request.prior_dir_name == LIVE_DIR || !exists(&source));
    let parked_prior_pending = at_parked && !at_live && previous.is_dir() && !exists(&source);
    let prior_back = at_parked && !at_live && !exists(&previous) && exists(&source);
    if !(fresh || parked_prior_pending || prior_back) {
        return Ok(uncertain(
            &at,
            "the runtime directories are not in a state a park may act on (candidate, runtime.previous, the park target and the prior name disagree); nothing was moved".to_owned(),
            marker_path.clone(),
            None,
        ));
    }
    let progress = |step: ParkStep| -> Result<(), String> {
        let record = ParkProgress {
            generation,
            token_digest: reservation.token_digest().to_owned(),
            step,
            candidate: request.candidate.clone(),
            parked: parked.clone(),
            prior_dir_name: request.prior_dir_name.to_owned(),
        };
        let mut bytes = serde_json::to_vec_pretty(&record).map_err(|error| error.to_string())?;
        bytes.push(b'\n');
        reservation.ensure_current(clock, RuntimePhase::Park).map_err(|error| error.message)?;
        rustright_core::fs::atomic_write_private(&root.join(PARK_PROGRESS_FILE), &bytes).map_err(|error| error.to_string())
    };
    let run = |at: &mut PathBuf| -> Result<(), String> {
        let io_text = |error: io::Error| error.to_string();
        let check = |phase: RuntimePhase| reservation.ensure_current(clock, phase).map_err(|error| error.message);
        if fresh {
            fault(ParkBoundary::JournalBegun).map_err(io_text)?;
            progress(ParkStep::Begun)?;
            check(RuntimePhase::Park)?;
            fault(ParkBoundary::RenameCandidate).map_err(io_text)?;
            fs::rename(&live, &parked).map_err(|error| format!("cannot move {} to {}: {error}", live.display(), parked.display()))?;
            *at = parked.clone();
            fault(ParkBoundary::SyncCandidate).map_err(io_text)?;
            sync_directory(&root, platform).map_err(|error| error.message)?;
        }
        if fresh || parked_prior_pending {
            // The fence follows the tree before the journal says it moved.
            fault(ParkBoundary::JournalParked).map_err(io_text)?;
            put_marker(RuntimePhase::Park, &parked).map_err(|error| error.message)?;
            progress(ParkStep::CandidateParked)?;
            if exists(&source) {
                return Err(format!("{} exists after the candidate moved away", source.display()));
            }
            check(RuntimePhase::Restore)?;
            fault(ParkBoundary::RenamePrior).map_err(io_text)?;
            fs::rename(&previous, &source).map_err(|error| format!("cannot restore {} to {}: {error}", previous.display(), source.display()))?;
        }
        fault(ParkBoundary::SyncPrior).map_err(io_text)?;
        sync_directory(&root, platform).map_err(|error| error.message)?;
        fault(ParkBoundary::JournalRestored).map_err(io_text)?;
        put_marker(RuntimePhase::Restore, &parked).map_err(|error| error.message)?;
        progress(ParkStep::PriorRestored)?;
        fault(ParkBoundary::ClearCandidateRecord).map_err(io_text)?;
        crate::selection::record_candidate(&root, None, platform).map_err(|error| error.message)?;
        fault(ParkBoundary::JournalDone).map_err(io_text)?;
        progress(ParkStep::Done)
    };
    if let Err(why) = run(&mut at) {
        // The candidate moved but the prior did not come back: put the candidate back where it ran from, when nothing else took that name.
        let mut note = String::new();
        if at == parked && previous.is_dir() && !exists(&live) && !exists(&source) && !exists(&root.join(NEXT_DIR)) {
            match fs::rename(&parked, &live) {
                Ok(()) => {
                    at = live.clone();
                    let _ = sync_directory(&root, platform);
                    let _ = put_marker(RuntimePhase::Park, &live);
                    let _ = progress(ParkStep::RolledBack);
                    note = format!("; the candidate was moved back to {}", live.display());
                }
                Err(error) => note = format!("; moving the candidate back to {} also failed ({error}); it stays at {}", live.display(), parked.display()),
            }
        }
        return Ok(uncertain(&at, format!("the park stopped: {why}{note}; it is resumable and the tree was never deleted"), marker_path.clone(), None));
    }
    let prior = readback_prior(&root, request.prior_dir_name, request.prior);
    if !prior.matches_expected {
        return Ok(uncertain(
            &parked,
            format!("the prior runtime or config does not read back as expected (runtime {:?}, config {:?})", prior.runtime_content_digest, prior.config_sha256),
            marker_path.clone(),
            None,
        ));
    }
    Ok(RuntimeOutcome::Parked { candidate: identity_at(&parked), generation, prior, marker: marker_path })
}
