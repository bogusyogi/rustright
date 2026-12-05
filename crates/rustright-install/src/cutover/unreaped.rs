//! The fence on a staged runtime whose candidate could not be proven stopped, and the reap proofs that clear it.

use super::*;

/// Typed code of the before-stop failure for a staged candidate that may still be running.
pub const CANDIDATE_UNREAPED_CODE: &str = "CANDIDATE_UNREAPED";

/// The fence file beside `runtime.next` naming a staged runtime whose candidate could not be proven stopped. It sits beside the tree, never inside it,
/// so replacing or removing `runtime.next` cannot take the fence with it.
const UNREAPED_MARKER_FILE: &str = "runtime.next.unreaped.json";

/// The candidate's ownership record inside the probe directory; the probe removes it only when the whole tree is proven gone.
const CANDIDATE_RECORD_FILE: &str = "candidate-process.json";

/// A staged runtime fenced as possibly live: the evidence the probe had when its stop was not confirmed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UnreapedCandidate {
    pub staged_dir: PathBuf,
    /// The probe directory kept for recovery, with the candidate's ownership record.
    pub probe_root: Option<PathBuf>,
    pub endpoint: Option<String>,
    pub detail: String,
    /// The candidate's process tree with its start identity, copied from the probe's ownership record when the fence was written. `None` means the
    /// record was never confirmed written (or could not be read): the reap is then UNKNOWN and never provable, so `clear-unreaped` refuses.
    pub ownership: Option<rustright_process::PersistedTree>,
}

/// Reads the candidate's ownership record the probe persisted before the candidate ran (`probe.rs`, `SystemProbeHost::spawn`). `None` when the probe
/// directory is unknown, the record was never written (its write failed) or it cannot be parsed.
pub(crate) fn read_candidate_ownership(probe_root: Option<&Path>) -> Option<rustright_process::PersistedTree> {
    let bytes = std::fs::read(probe_root?.join(CANDIDATE_RECORD_FILE)).ok()?;
    serde_json::from_slice(&bytes).ok()
}

/// Where the fence sits: beside the runtime directories, never inside one.
pub fn unreaped_marker_path(runtime_root: &Path) -> PathBuf {
    runtime_root.join(UNREAPED_MARKER_FILE)
}

/// The LEGACY generation-less marker writer, kept for fixtures that need an old-format fence on disk. Nothing in the installer's own paths writes a fence
/// with it any more: every fence is written under a [`RuntimeReservation`] by `runtime::write_marker`, bound to the reservation's generation, and
/// refuses to replace another tree's fence.
pub fn write_unreaped_marker(runtime_root: &Path, candidate: &UnreapedCandidate) -> RkResult<PathBuf> {
    let path = unreaped_marker_path(runtime_root);
    let body = json!({
        "stagedDir": candidate.staged_dir.to_string_lossy(),
        "probeRoot": candidate.probe_root.as_ref().map(|root| root.to_string_lossy().into_owned()),
        "endpoint": candidate.endpoint,
        "detail": candidate.detail,
        "ownershipRecorded": candidate.ownership.is_some(),
        "ownership": candidate.ownership,
    });
    let mut bytes = serde_json::to_vec_pretty(&body).map_err(|error| RkError::new(error.to_string()))?;
    bytes.push(b'\n');
    rustright_core::fs::atomic_write_private(&path, &bytes).map_err(|error| RkError::new(format!("cannot write {}: {error}", path.display())))?;
    Ok(path)
}

/// The fence on `runtime.next`, if any. A fence file that cannot be read still fences: failing closed is the point.
pub fn read_unreaped_candidate(runtime_root: &Path) -> RkResult<Option<UnreapedCandidate>> {
    let path = unreaped_marker_path(runtime_root);
    let bytes = match std::fs::read(&path) {
        Ok(bytes) => bytes,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(error) => {
            return Ok(Some(UnreapedCandidate {
                staged_dir: runtime_root.join(NEXT_DIR),
                probe_root: None,
                endpoint: None,
                detail: format!("{} is unreadable: {error}", path.display()),
                ownership: None,
            }))
        }
    };
    let value: Value = match serde_json::from_slice(&bytes) {
        Ok(value) => value,
        Err(error) => {
            return Ok(Some(UnreapedCandidate {
                staged_dir: runtime_root.join(NEXT_DIR),
                probe_root: None,
                endpoint: None,
                detail: format!("{} is not valid JSON: {error}", path.display()),
                ownership: None,
            }))
        }
    };
    let text = |key: &str| value.get(key).and_then(Value::as_str).map(str::to_owned);
    Ok(Some(UnreapedCandidate {
        staged_dir: text("stagedDir").map(PathBuf::from).unwrap_or_else(|| runtime_root.join(NEXT_DIR)),
        probe_root: text("probeRoot").map(PathBuf::from),
        endpoint: text("endpoint"),
        detail: text("detail").unwrap_or_default(),
        ownership: value.get("ownership").and_then(|tree| serde_json::from_value(tree.clone()).ok()),
    }))
}

/// Refuses to stage over a `runtime.next` that is fenced as possibly live.
pub(super) fn refuse_fenced_staged_runtime(runtime_root: &Path) -> Result<(), CutoverError> {
    let Some(candidate) = read_unreaped_candidate(runtime_root).map_err(CutoverError::before_stop)? else { return Ok(()) };
    Err(CutoverError {
        message: format!(
            "{} is fenced as possibly live (an earlier post-swap probe could not confirm its candidate stopped: {}); it is kept intact and not replaced, and the live broker was left untouched. Confirm the candidate stopped (probe directory {}), then clear {}",
            candidate.staged_dir.display(),
            candidate.detail,
            candidate.probe_root.as_ref().map(|root| root.display().to_string()).unwrap_or_else(|| "unknown".to_owned()),
            unreaped_marker_path(runtime_root).display()
        ),
        broker_restored: None,
        code: Some(CANDIDATE_UNREAPED_CODE.to_owned()),
    })
}

/// What the ownership evidence says about a fenced candidate.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ReapVerdict {
    /// Every recorded process is gone, or its pid now has a different start identity and nothing holds the recorded process group.
    Proven,
    /// A recorded process (or its group) may still be running.
    Survivor(String),
    /// The evidence is missing or cannot decide; never proof.
    Unknown(String),
}

/// Passive reap proof from the persisted ownership record (process tree with start identity). `observe` reads the live identity state of the recorded
/// root; `group_live` says whether the recorded process group still has a holder (`None` when it cannot be read, as for a Windows Job Object).
pub fn candidate_reap_verdict(
    candidate: &UnreapedCandidate,
    observe: &dyn Fn(&rustright_core::ProcessIdentity) -> rustright_process::IdentityState,
    group_live: &dyn Fn(&rustright_process::PersistedTree) -> Option<bool>,
) -> ReapVerdict {
    use rustright_process::IdentityState;
    let Some(tree) = &candidate.ownership else {
        return ReapVerdict::Unknown("the candidate's ownership record was never confirmed written, so its processes cannot be identified".to_owned());
    };
    match observe(&tree.identity) {
        IdentityState::Same => return ReapVerdict::Survivor(format!("process {} still runs with the recorded start identity", tree.pid)),
        IdentityState::Unverifiable => return ReapVerdict::Survivor(format!("process {} is alive and its start identity cannot rule out that it is the candidate", tree.pid)),
        IdentityState::Gone | IdentityState::Reused => {}
    }
    match group_live(tree) {
        Some(false) => ReapVerdict::Proven,
        Some(true) => ReapVerdict::Survivor(format!("process group {} of the candidate is still held (run clear-unreaped --reap)", tree.process_group_id.unwrap_or(tree.pid))),
        None => ReapVerdict::Unknown("the recorded tree's survivors cannot be read on this platform without reaping (run clear-unreaped --reap)".to_owned()),
    }
}

/// The passive group probe. Probing the group id as a single pid (`kill(pgid, 0)`) only re-tests the leader, and a descendant can leave the group
/// (setpgid, its own session), so survivors cannot be ruled out without walking the tree. Passive evidence therefore never proves a reap: the verdict is
/// `Unknown` and the operator runs `clear-unreaped --reap`, whose `reap_persisted` verifies identity, terminates the recorded tree and checks every member.
fn recorded_group_live(_tree: &rustright_process::PersistedTree) -> Option<bool> {
    None
}

/// The `clear-unreaped` proof, passive: positive evidence from the persisted ownership record only. A missing record is never proof.
pub fn candidate_ownership_record_gone(candidate: &UnreapedCandidate) -> RkResult<bool> {
    Ok(candidate_reap_verdict(candidate, &rustright_process::identity_state, &recorded_group_live) == ReapVerdict::Proven)
}

/// The owned-tree proof of a fenced candidate for `clear-unreaped`, read from the marker's own copy of the candidate's ownership record (process tree with
/// start identity), never from the probe directory that may be gone. `reap: false` is passive: positive evidence only, and a passive read never proves
/// (the recorded group's survivors cannot be read without walking the tree), so it is `Complete` only when the evidence says every member is gone.
/// `reap: true` terminates the survivors of the recorded tree (only processes matching the recorded start identity and ownership scope;
/// `reap_persisted` verifies identity before it signals) and reports `Complete` only for RR-REAP's complete proof. Survivors and an unknown proof are
/// both `Incomplete`: the marker, the tree and the probe root stay. A marker that never recorded ownership is never proof.
pub fn marker_tree_proof(marker: &RuntimeMarker, reap: bool) -> RkResult<OwnedTreeProof> {
    let Some(tree) = &marker.ownership else {
        return Ok(OwnedTreeProof::Incomplete { detail: "the candidate's ownership record was never confirmed written, so its processes cannot be identified".to_owned() });
    };
    if reap {
        let report = rustright_process::reap_persisted(tree, Duration::from_secs(5));
        return Ok(if report.is_complete() {
            OwnedTreeProof::Complete
        } else {
            OwnedTreeProof::Incomplete { detail: format!("the recorded tree was not proven gone ({:?}: {})", report.proof(), report.reason.as_deref().unwrap_or("no reason recorded")) }
        });
    }
    let candidate = UnreapedCandidate {
        staged_dir: marker.staged_dir.clone(),
        probe_root: marker.probe_root.clone(),
        endpoint: marker.endpoint.clone(),
        detail: marker.detail.clone(),
        ownership: marker.ownership.clone(),
    };
    Ok(match candidate_reap_verdict(&candidate, &rustright_process::identity_state, &recorded_group_live) {
        ReapVerdict::Proven => OwnedTreeProof::Complete,
        ReapVerdict::Survivor(detail) | ReapVerdict::Unknown(detail) => OwnedTreeProof::Incomplete { detail },
    })
}
