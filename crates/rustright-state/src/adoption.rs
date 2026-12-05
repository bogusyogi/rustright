//! Cache-root adoption: a repository cache root with no warm
//! tree of its own keeps using the single warm workspace below it. Decided once,
//! recorded in `adoption.json`, re-decided only when the judged generation rotates.

use crate::fsops::{self, directory_size, path_exists, read_json, write_json};
use crate::model::{Adoption, Identity, ADOPTION_FILE, IDENTITY_FILE, SCHEMA_VERSION, STATE_FILE};
use crate::{generation_name, ThinState};
use rustright_core::RkResult;
use serde_json::json;
use std::path::{Path, PathBuf};

/// Markers that delimit a nested repository. The renamed marker comes first; the legacy one is
/// still read until task L-1.
const REPOSITORY_MARKERS: [&str; 3] = [
    ".rustright-local-development.json",
    // legacy RightKit spelling: removed by task L-1
    ".rightkit-local-development.json",
    ".git",
];

/// `candidate` is strictly below `root` (not equal, not outside).
pub(crate) fn strictly_within(root: &Path, candidate: &Path) -> bool {
    candidate != root && candidate.starts_with(root)
}

fn nested_repository(root: &Path, candidate: &Path) -> RkResult<bool> {
    let mut current = candidate.to_path_buf();
    while strictly_within(root, &current) {
        for marker in REPOSITORY_MARKERS {
            if path_exists(&current.join(marker))? {
                return Ok(true);
            }
        }
        match current.parent() {
            Some(parent) => current = parent.to_path_buf(),
            None => break,
        }
    }
    Ok(false)
}

fn warm_generation(root: &Path) -> RkResult<bool> {
    Ok(fsops::non_empty_dir(&root.join("target"))? || fsops::non_empty_dir(&root.join("t"))?)
}

/// Result of resolving adoption for one root.
pub(crate) struct AdoptionOutcome {
    pub target: Option<(String, String)>,
    /// Wall time spent deciding (0 when a recorded decision was reused or deciding was skipped).
    pub discovery_ms: u64,
    /// A decision is needed but was skipped because the caller must not walk.
    pub pending: bool,
}

/// Generation size from the persisted measurement when it is current and clean; walks only otherwise.
fn measured_or_walk(state: &crate::model::State, gen_path: &Path) -> RkResult<u64> {
    match (state.last_measured_generation, state.last_measured_bytes, state.size_dirty) {
        (Some(g), Some(b), dirty) if g == state.current_generation && dirty != Some(true) => Ok(b),
        _ => directory_size(gen_path),
    }
}

struct Candidate {
    key: String,
    canonical_root: String,
    last_used_at: Option<String>,
    size_bytes: u64,
    /// Its recorded root now resolves to this root: the tree moved behind an alias (`/Volumes/D/claude` ->
    /// `/Volumes/E/claude`), and this is the same checkout's warm target under its old key.
    moved: bool,
}

impl ThinState {
    /// Adopted `(key, canonicalRoot)` for this root, or `None` to keep its own key.
    /// With `decide == false` (a caller holding a build permit) a stale or missing decision is never
    /// re-decided: no tree walk happens, the root keeps its own key and `pending` is set.
    pub(crate) fn adoption(&self, key: &str, canonical_root: &str, directory: &Path, decide: bool) -> RkResult<AdoptionOutcome> {
        let path = directory.join(ADOPTION_FILE);
        let recorded = read_json::<Adoption>(&path)?;
        if self.adoption_stale(recorded.as_ref(), directory)? {
            if !decide {
                return Ok(AdoptionOutcome { target: None, discovery_ms: 0, pending: true });
            }
            let started = std::time::Instant::now();
            let target = self.transition(key, || {
                let again = read_json::<Adoption>(&path)?;
                let decision = if self.adoption_stale(again.as_ref(), directory)? {
                    let fresh = self.decide_adoption(key, canonical_root, directory)?;
                    write_json(&path, &fresh)?;
                    fresh
                } else {
                    again.expect("non-stale decision exists")
                };
                self.adopted_target(&decision)
            })?;
            return Ok(AdoptionOutcome { target, discovery_ms: started.elapsed().as_millis() as u64, pending: false });
        }
        let target = self.adopted_target(&recorded.expect("non-stale decision exists"))?;
        Ok(AdoptionOutcome { target, discovery_ms: 0, pending: false })
    }

    fn adoption_stale(&self, decision: Option<&Adoption>, directory: &Path) -> RkResult<bool> {
        let Some(decision) = decision else { return Ok(true) };
        if decision.result == "adopted" {
            return Ok(false);
        }
        // A missing state.json compares as undefined, which is stale.
        let current = read_json::<crate::model::State>(&directory.join(STATE_FILE))?.map(|s| s.current_generation);
        Ok(current != decision.own_generation)
    }

    fn adopted_target(&self, decision: &Adoption) -> RkResult<Option<(String, String)>> {
        if decision.result != "adopted" {
            return Ok(None);
        }
        let (Some(key), Some(root)) = (&decision.key, &decision.canonical_root) else { return Ok(None) };
        if key.len() != 12 || !key.bytes().all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase()) {
            return Ok(None);
        }
        let identity = read_json::<Identity>(&self.paths().workspaces.join(key).join(IDENTITY_FILE))?;
        Ok(identity.filter(|i| &i.canonical_root == root).map(|i| (i.key, i.canonical_root)))
    }

    fn decide_adoption(&self, key: &str, canonical_root: &str, directory: &Path) -> RkResult<Adoption> {
        let decided_at = self.timestamp();
        let own = read_json::<crate::model::State>(&directory.join(STATE_FILE))?;
        let own_generation = own.as_ref().map(|s| s.current_generation).unwrap_or(1);
        let own_bytes = match &own {
            Some(s) => measured_or_walk(s, &directory.join("g").join(generation_name(s.current_generation)))?,
            None => 0,
        };
        let mut candidates: Vec<Candidate> = Vec::new();
        for entry in std::fs::read_dir(&self.paths().workspaces).map_err(|e| fsops::io_err(&self.paths().workspaces, e))? {
            let entry = entry.map_err(|e| fsops::io_err(&self.paths().workspaces, e))?;
            if !entry.file_type().is_ok_and(|t| t.is_dir()) || entry.file_name().to_string_lossy() == key {
                continue;
            }
            let candidate_dir = entry.path();
            let Some(identity) = read_json::<Identity>(&candidate_dir.join(IDENTITY_FILE)).ok().flatten() else { continue };
            let candidate_root = PathBuf::from(&identity.canonical_root);
            // A concurrent-root slot is a spare target of its checkout, never a parent to adopt.
            if crate::split_slot(&candidate_root).1 > 0 {
                continue;
            }
            // Moved: recorded outside this tree, yet it resolves here now. A sub-manifest below this root also resolves
            // here (folded into its checkout); it stays under the below-root rules (ambiguity, nested repositories).
            let moved = !candidate_root.starts_with(canonical_root) && crate::root_identity(&candidate_root).is_ok_and(|(_, resolved, _)| resolved == key);
            if !moved && !strictly_within(Path::new(canonical_root), &candidate_root) {
                continue;
            }
            if read_json::<Adoption>(&candidate_dir.join(ADOPTION_FILE)).ok().flatten().is_some_and(|a| a.result == "adopted") {
                continue;
            }
            if !path_exists(&candidate_root)? || nested_repository(Path::new(canonical_root), &candidate_root)? {
                continue;
            }
            let Some(state) = read_json::<crate::model::State>(&candidate_dir.join(STATE_FILE)).ok().flatten() else { continue };
            if state.current_generation < 1 {
                continue;
            }
            let gen_path = candidate_dir.join("g").join(generation_name(state.current_generation));
            if !warm_generation(&gen_path)? {
                continue;
            }
            let size_bytes = measured_or_walk(&state, &gen_path)?;
            candidates.push(Candidate { key: identity.key, canonical_root: identity.canonical_root, last_used_at: state.last_used_at, size_bytes, moved });
        }
        let base = |result: &str| Adoption {
            schema_version: SCHEMA_VERSION,
            own_generation: Some(own_generation),
            own_bytes: Some(own_bytes),
            decided_at: decided_at.clone(),
            result: result.to_string(),
            key: None,
            canonical_root: None,
            reason: None,
            candidates: None,
        };
        let listed = |cs: &[Candidate]| json!(cs.iter().map(|c| json!({"key": c.key, "canonicalRoot": c.canonical_root, "lastUsedAt": c.last_used_at, "sizeBytes": c.size_bytes})).collect::<Vec<_>>());
        // A moved checkout keeps its warm target: the largest one recorded under an old path that now resolves here.
        if let Some(previous) = candidates.iter().filter(|c| c.moved).max_by_key(|c| c.size_bytes).filter(|c| c.size_bytes > 2 * own_bytes) {
            let mut decision = base("adopted");
            decision.key = Some(previous.key.clone());
            decision.canonical_root = Some(previous.canonical_root.clone());
            decision.reason = Some("moved-root".into());
            return Ok(decision);
        }
        candidates.retain(|c| !c.moved);
        if candidates.len() == 1 && candidates[0].size_bytes > 2 * own_bytes {
            let only = &candidates[0];
            let mut decision = base("adopted");
            decision.key = Some(only.key.clone());
            decision.canonical_root = Some(only.canonical_root.clone());
            decision.reason = Some(if own_bytes > 0 { "single-larger-warm-workspace-below-cache-root" } else { "single-warm-workspace-below-cache-root" }.into());
            return Ok(decision);
        }
        if own_bytes > 0 && candidates.iter().all(|c| c.size_bytes <= 2 * own_bytes) {
            let mut decision = base("own-target-warm");
            decision.candidates = Some(listed(&candidates));
            return Ok(decision);
        }
        let mut decision = base(if candidates.is_empty() { "none" } else { "ambiguous" });
        decision.candidates = Some(listed(&candidates));
        Ok(decision)
    }
}
