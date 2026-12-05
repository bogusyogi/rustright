//! The generation-bound fence on a candidate that may still run, and what the prior runtime and config must read back as.

use super::*;

/// The actual candidate: where it is and what it is.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CandidateIdentity {
    pub path: PathBuf,
    pub version: String,
    pub content_digest: String,
    pub broker_digest: String,
    pub client_digest: String,
}

impl CandidateIdentity {
    pub fn of(staged: &StagedRuntime) -> Self {
        Self {
            path: staged.dir.clone(),
            version: staged.manifest.version.clone(),
            content_digest: staged.manifest.content_digest.clone(),
            broker_digest: staged.manifest.broker_digest.clone(),
            client_digest: staged.manifest.client_digest.clone(),
        }
    }

    /// The same candidate at another path (after a park).
    pub fn at(&self, path: &Path) -> Self {
        Self { path: path.to_path_buf(), ..self.clone() }
    }
}

/// What the prior runtime and config must read back as after a restore.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PriorState {
    pub runtime_content_digest: Option<String>,
    pub config_path: Option<PathBuf>,
    pub config_sha256: Option<String>,
}

/// The actual prior runtime and config as read back, and whether they equal what was expected.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PriorReadback {
    pub runtime_dir: PathBuf,
    pub runtime_content_digest: Option<String>,
    pub config_sha256: Option<String>,
    pub matches_expected: bool,
}

/// Reads the prior runtime (`<runtime_root>/<prior_dir_name>`) and config back and compares them with `expected`. A digest the expectation does not
/// carry is not compared.
pub fn readback_prior(runtime_root: &Path, prior_dir_name: &str, expected: &PriorState) -> PriorReadback {
    let runtime_dir = runtime_root.join(prior_dir_name);
    let runtime_content_digest = read_manifest(&runtime_dir).ok().map(|manifest| manifest.content_digest);
    let config_sha256 = expected.config_path.as_ref().and_then(|path| sha256_file(path).ok());
    let runtime_ok = expected.runtime_content_digest.as_ref().is_none_or(|digest| runtime_content_digest.as_ref() == Some(digest));
    let config_ok = expected.config_sha256.as_ref().is_none_or(|digest| config_sha256.as_ref() == Some(digest));
    PriorReadback { runtime_dir, runtime_content_digest, config_sha256, matches_expected: runtime_ok && config_ok }
}

/// The unreaped marker (`runtime.next.unreaped.json`), generation-bound. Its first six fields are the legacy marker's, so the caller-facing readers keep
/// working; a legacy marker (no generation) reads with generation 0.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RuntimeMarker {
    pub staged_dir: PathBuf,
    #[serde(default)]
    pub probe_root: Option<PathBuf>,
    #[serde(default)]
    pub endpoint: Option<String>,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub ownership_recorded: bool,
    #[serde(default)]
    pub ownership: Option<PersistedTree>,
    #[serde(default)]
    pub generation: u64,
    #[serde(default)]
    pub token_digest: String,
    #[serde(default)]
    pub phase: Option<RuntimePhase>,
    /// The actual candidate this marker fences, at its actual current path.
    #[serde(default)]
    pub candidate: Option<CandidateIdentity>,
    /// The exact prior runtime/config the restore must read back.
    #[serde(default)]
    pub prior: Option<PriorState>,
    /// Where the candidate tree was parked, once it was.
    #[serde(default)]
    pub parked_at: Option<PathBuf>,
}

impl RuntimeMarker {
    /// A fresh marker for `candidate`; the reservation stamps generation, token and phase when it is written.
    pub fn for_candidate(candidate: &CandidateIdentity, detail: &str) -> Self {
        Self {
            staged_dir: candidate.path.clone(),
            probe_root: None,
            endpoint: None,
            detail: detail.to_owned(),
            ownership_recorded: false,
            ownership: None,
            generation: 0,
            token_digest: String::new(),
            phase: None,
            candidate: Some(candidate.clone()),
            prior: None,
            parked_at: None,
        }
    }

    /// Whether `other` fences the same tree (the same path, a path this one is being parked to, or the same content).
    fn same_tree(&self, other: &RuntimeMarker) -> bool {
        self.staged_dir == other.staged_dir
            || self.parked_at.as_ref() == Some(&other.staged_dir)
            || other.parked_at.as_ref() == Some(&self.staged_dir)
            || matches!((&self.candidate, &other.candidate), (Some(a), Some(b)) if a.content_digest == b.content_digest && !a.content_digest.is_empty())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum MarkerState {
    Absent,
    Present(Box<RuntimeMarker>),
    /// The marker file exists but cannot be read or parsed. It still fences; nothing may rewrite or clear it.
    Unreadable {
        detail: String,
    },
}

/// Reads the marker. An unreadable marker is [`MarkerState::Unreadable`], never `Absent`.
pub fn read_marker(runtime_root: &Path) -> MarkerState {
    let path = unreaped_marker_path(runtime_root);
    match fs::read(&path) {
        Ok(bytes) => match serde_json::from_slice::<RuntimeMarker>(&bytes) {
            Ok(marker) => MarkerState::Present(Box::new(marker)),
            Err(error) => MarkerState::Unreadable { detail: format!("{} is not a valid marker: {error}", path.display()) },
        },
        Err(error) if error.kind() == io::ErrorKind::NotFound => MarkerState::Absent,
        Err(error) => MarkerState::Unreadable { detail: format!("{} is unreadable: {error}", path.display()) },
    }
}

pub(super) fn marker_generation(runtime_root: &Path) -> u64 {
    match read_marker(runtime_root) {
        MarkerState::Present(marker) => marker.generation,
        _ => 0,
    }
}

/// Writes the marker under the reservation, after re-reading the reservation. Refuses when the existing marker is unreadable, is newer than this
/// reservation, or fences a different tree: a fence is only ever rewritten by progress on the same tree, never replaced by another candidate's.
pub fn write_marker(reservation: &RuntimeReservation, clock: &dyn Clock, phase: RuntimePhase, mut marker: RuntimeMarker) -> RkResult<PathBuf> {
    reservation.ensure_current(clock, phase)?;
    let root = reservation.runtime_root();
    let path = unreaped_marker_path(root);
    let code = ErrorCode::new(CANDIDATE_UNREAPED_CODE);
    match read_marker(root) {
        MarkerState::Absent => {}
        MarkerState::Unreadable { detail } => return Err(RkError::coded(code, format!("{CANDIDATE_UNREAPED_CODE}: the existing fence cannot be read ({detail}); it is kept and not rewritten"))),
        MarkerState::Present(existing) => {
            if existing.generation > reservation.generation() {
                return Err(RkError::coded(code, format!("{CANDIDATE_UNREAPED_CODE}: {} is a newer fence (generation {}); it is kept", path.display(), existing.generation)));
            }
            if !existing.same_tree(&marker) {
                return Err(RkError::coded(code, format!("{CANDIDATE_UNREAPED_CODE}: {} already fences {}; another tree's fence is never replaced", path.display(), existing.staged_dir.display())));
            }
        }
    }
    marker.generation = reservation.generation();
    marker.token_digest = reservation.token_digest().to_owned();
    marker.phase = Some(phase);
    marker.ownership_recorded = marker.ownership.is_some();
    let mut bytes = serde_json::to_vec_pretty(&marker).map_err(|error| RkError::new(error.to_string()))?;
    bytes.push(b'\n');
    rustright_core::fs::atomic_write_private(&path, &bytes).map_err(|error| RkError::new(format!("cannot write {}: {error}", path.display())))?;
    Ok(path)
}
