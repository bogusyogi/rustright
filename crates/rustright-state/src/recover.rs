//! Restart recovery (P1). Each active writer and resident is checked with an
//! injected reaper. `Reaped` keeps the warm generation. `ReapPending` keeps it too:
//! the build folder never changes (BROKER-CONTRACT §3), so the writer's record is
//! cleared and an unreaped-writer pin on the same generation, persisted in the same
//! state write, says a process may still be using it. Failures are isolated per
//! workspace: one unreapable or corrupt tree never stops the broker from starting.

use crate::fsops::{self, read_json};
use crate::lifecycle::receipt_id;
use crate::model::Identity;
use crate::model::{Active, State, IDENTITY_FILE, STATE_FILE};
use crate::ThinState;
use rustright_core::{ProcessIdentity, ReapState, RkError, RkResult};
use serde_json::{json, Value};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RecoverMode {
    Writer,
    Resident,
}

#[derive(Debug, Clone, PartialEq)]
pub struct Recovered {
    pub workspace_key: String,
    pub mode: RecoverMode,
    pub active: Active,
    /// The generation the workspace is in: always the one it was in before recovery.
    pub generation: u32,
    pub reap: ReapState,
    /// True when an unreaped-writer pin now holds the generation.
    pub pinned: bool,
}

#[derive(Debug, Clone, PartialEq)]
pub struct RecoverFailure {
    pub workspace_key: String,
    pub message: String,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct RecoverReport {
    pub recovered: Vec<Recovered>,
    pub failures: Vec<RecoverFailure>,
    /// Pins released during this pass because their process was verified reaped.
    pub pins_released: usize,
}

/// Reap result as the receipt's `reap` object.
fn reap_value(state: ReapState) -> Value {
    match state {
        ReapState::Reaped => json!({"reaped": true, "reason": "reaped"}),
        ReapState::ReapPending => json!({"reaped": false, "reason": "reap-pending"}),
    }
}

/// Identity from persisted ownership. `None` (no identity) can never prove death.
fn identity(ownership: Option<&Value>) -> Option<ProcessIdentity> {
    ThinState::identity_of(ownership)
}

impl ThinState {
    /// Names the jobs an old broker finishes (replaces the set). Called once at start, before recovery runs.
    pub fn set_finishing_exempt(&self, ids: impl IntoIterator<Item = String>) {
        *self.finishing_exempt.lock().unwrap_or_else(|e| e.into_inner()) = ids.into_iter().collect();
    }

    /// Forgets one finishing job (its old broker wrote the receipt, or is gone and the record is read as after a crash).
    pub fn clear_finishing_exempt(&self, id: &str) {
        self.finishing_exempt.lock().unwrap_or_else(|e| e.into_inner()).remove(id);
    }

    /// The workspace directory key the persisted active record of `id` names, if it has one.
    pub fn active_workspace_key(&self, id: &str) -> Option<String> {
        receipt_id(id).ok()?;
        let record = read_json::<Value>(&self.paths().active.join(format!("{id}.json"))).ok().flatten()?;
        record.get("workspaceKey").and_then(Value::as_str).map(str::to_owned)
    }

    /// `active_workspace_key` that tells an absent record (`Ok(None)`) from one that could not be read (`Err`), for a caller that
    /// must hold rather than proceed when it cannot tell: a record being replaced can fail a read for a moment on Windows.
    pub fn active_workspace_key_strict(&self, id: &str) -> RkResult<Option<String>> {
        receipt_id(id)?;
        Ok(read_json::<Value>(&self.paths().active.join(format!("{id}.json")))?.and_then(|record| record.get("workspaceKey").and_then(Value::as_str).map(str::to_owned)))
    }

    /// Whether `id` is a job an old broker is still finishing.
    pub fn is_finishing_exempt(&self, id: &str) -> bool {
        self.finishing_exempt.lock().unwrap_or_else(|e| e.into_inner()).contains(id)
    }

    /// Recover all workspaces after a broker restart. `reap` is the injected process
    /// reaper; with no identity for an entry it is treated as `ReapPending`.
    pub fn recover_active(&self, reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState) -> RkResult<RecoverReport> {
        let keys = self.workspace_directory_keys()?;
        Ok(self.recover_keys(&keys, reap))
    }

    /// Every workspace directory name. A single `readdir`: nothing inside a directory is opened.
    pub fn workspace_directory_keys(&self) -> RkResult<Vec<String>> {
        let entries = std::fs::read_dir(&self.paths().workspaces).map_err(|e| fsops::io_err(&self.paths().workspaces, e))?;
        let mut keys = Vec::new();
        for entry in entries {
            let entry = entry.map_err(|e| fsops::io_err(&self.paths().workspaces, e))?;
            if entry.file_type().is_ok_and(|t| t.is_dir()) {
                keys.push(entry.file_name().to_string_lossy().into_owned());
            }
        }
        keys.sort();
        Ok(keys)
    }

    /// Workspaces named by the persisted active index (`<state>/active/<id>.json`, written with every
    /// active writer and resident). This is the set that can hold an unreaped process; it is a handful
    /// of small files where the full directory list can be thousands of workspaces.
    ///
    /// The index is written after the workspace state and removed after it is cleared, so a crash can
    /// leave a stale entry (harmless: recovery finds nothing active) or, in the narrow window between
    /// the two writes, a missing one. The caller therefore still recovers every other workspace, lazily
    /// on first use and in the background, before anything may delete a generation.
    pub fn indexed_active_keys(&self) -> Vec<String> {
        let Ok(entries) = std::fs::read_dir(&self.paths().active) else { return Vec::new() };
        let mut keys: Vec<String> = entries
            .flatten()
            .filter(|entry| entry.path().extension().is_some_and(|extension| extension == "json"))
            .filter_map(|entry| read_json::<Value>(&entry.path()).ok().flatten())
            .filter_map(|record| record.get("workspaceKey").and_then(Value::as_str).map(str::to_owned))
            .collect();
        keys.sort();
        keys.dedup();
        keys
    }

    /// The persisted active index as (job id, recorded root pid): which job each recorded process belonged to. A reaper that
    /// is handed only a process identity uses this to find the job (E2E L5-06: a crashed job's detached descendants carry
    /// the job's id in their environment, not the root's pid).
    pub fn indexed_active_jobs(&self) -> Vec<(String, u32)> {
        let Ok(entries) = std::fs::read_dir(&self.paths().active) else { return Vec::new() };
        entries
            .flatten()
            .filter(|entry| entry.path().extension().is_some_and(|extension| extension == "json"))
            .filter_map(|entry| read_json::<Value>(&entry.path()).ok().flatten())
            .filter_map(|record| {
                let id = record.get("id").and_then(Value::as_str)?.to_owned();
                let pid = record.get("ownership").and_then(|ownership| ownership.get("pid")).and_then(Value::as_u64).and_then(|pid| u32::try_from(pid).ok())?;
                Some((id, pid))
            })
            .collect()
    }

    /// Recovers the named workspaces. Failures are isolated per workspace and reported.
    pub fn recover_keys(&self, keys: &[String], reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState) -> RecoverReport {
        let mut report = RecoverReport::default();
        for key in keys {
            let directory = self.paths().workspaces.join(key);
            if !directory.is_dir() {
                continue;
            }
            if let Err(err) = self.recover_workspace(key, &directory, reap, &mut report) {
                report.failures.push(RecoverFailure { workspace_key: key.clone(), message: err.message });
            }
        }
        report
    }

    fn recover_workspace(&self, key: &str, directory: &std::path::Path, reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState, report: &mut RecoverReport) -> RkResult<()> {
        let Some(identity) = read_json::<Identity>(&directory.join(IDENTITY_FILE))? else { return Ok(()) };
        let state_path = directory.join(STATE_FILE);
        let Some(state) = read_json::<State>(&state_path)? else { return Ok(()) };
        if state.active.is_none() && state.residents.is_empty() {
            return Ok(());
        }
        let root = identity.canonical_root.clone();
        // Interface item 22: a root an old broker is still finishing is live work of that broker. Nothing here reaps it, writes its receipt or clears
        // the workspace's active root; its own broker does all three when it ends.
        if state.active.as_ref().is_some_and(|active| self.is_finishing_exempt(&active.id)) {
            return Ok(());
        }
        // Pins from earlier passes are re-checked first; a pin created in this pass is
        // probed again on the next one, so each process is reaped at most once per pass.
        report.pins_released += self.release_verified_pins_for(key, reap)?;

        if let Some(active) = state.active.clone() {
            let reap_state = identity_or_pending(active.ownership.as_ref(), reap);
            let generation = active.generation;
            let (kept_generation, pinned) = self.transition(key, || -> RkResult<(u32, bool)> {
                let current = self.read_state(&state_path)?;
                let mut next = current.clone();
                next.active = None;
                next.updated_at = Some(self.timestamp());
                match reap_state {
                    // Verified dead: the warm generation is kept as-is.
                    ReapState::Reaped => {
                        self.write_state(&state_path, &next)?;
                        Ok((current.current_generation, false))
                    }
                    // Not proven dead: the same generation stays, pinned for the writer. The next build runs in it too.
                    ReapState::ReapPending => {
                        let process = active.ownership.clone().unwrap_or(Value::Null);
                        next.pins.push(self.unreaped_writer_pin(directory, generation, process, &active.id)?);
                        next.size_dirty = Some(true);
                        self.write_state(&state_path, &next)?;
                        Ok((current.current_generation, true))
                    }
                }
            })?;
            // An idempotent request the journal still holds is re-run by the journal replay, so it gets no ABANDONED receipt: a client
            // asking in the meantime is told the job is suspended (retryable), never that it ended.
            let resumable = self
                .journal_read(&active.id)
                .ok()
                .flatten()
                .is_some_and(|record| record.idempotency == crate::journal::Idempotency::Idempotent && record.test_run_cap.is_none() && !record.test_env_not_journaled);
            if !resumable {
                let receipt = json!({
                    "id": active.id,
                    "state": "ABANDONED",
                    "status": "ABANDONED",
                    "workspace": root,
                    "generation": generation,
                    "recoveredAt": self.timestamp(),
                    "reap": reap_value(reap_state),
                });
                self.write_receipt(&active.id, receipt)?;
            }
            remove_active_record(self, &active.id)?;
            report.recovered.push(Recovered { workspace_key: key.into(), mode: RecoverMode::Writer, active: active.clone(), generation: kept_generation, reap: reap_state, pinned });
        }

        let current = self.read_state(&state_path)?;
        for resident in current.residents.clone() {
            let reap_state = identity_or_pending(resident.ownership.as_ref(), reap);
            let mut kept_generation = current.current_generation;
            let mut pinned = false;
            if reap_state == ReapState::ReapPending {
                let generation = resident.generation;
                let (g, p) = self.transition(key, || -> RkResult<(u32, bool)> {
                    let now = self.read_state(&state_path)?;
                    if now.current_generation != generation {
                        return Ok((now.current_generation, false));
                    }
                    // The resident record outlives recovery while its process may be live: a later restart finds the
                    // pin this one wrote and adds no second.
                    if now.pins.iter().any(|pin| pin.job_id.as_deref() == Some(resident.id.as_str())) {
                        return Ok((generation, true));
                    }
                    let process = resident.ownership.clone().unwrap_or(Value::Null);
                    let mut next = now.clone();
                    next.pins.push(self.unreaped_writer_pin(directory, generation, process, &resident.id)?);
                    next.size_dirty = Some(true);
                    next.updated_at = Some(self.timestamp());
                    self.write_state(&state_path, &next)?;
                    Ok((generation, true))
                })?;
                kept_generation = g;
                pinned = p;
            }
            let receipt = json!({
                "id": resident.id,
                "state": "ABANDONED",
                "status": "ABANDONED",
                "workspace": root,
                "generation": resident.generation,
                "recoveredAt": self.timestamp(),
                "processMayBeLive": reap_state == ReapState::ReapPending,
                "reap": reap_value(reap_state),
            });
            if reap_state == ReapState::ReapPending {
                self.write_receipt(&resident.id, receipt)?;
            } else {
                self.finish(std::path::Path::new(&root), &resident.id, receipt)?;
            }
            report.recovered.push(Recovered { workspace_key: key.into(), mode: RecoverMode::Resident, active: resident.clone(), generation: kept_generation, reap: reap_state, pinned });
        }

        Ok(())
    }

    /// Pins held by one workspace, released when their process is verified reaped (the probe runs outside the workspace lock, GB-78).
    fn release_verified_pins_for(&self, key: &str, reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState) -> RkResult<usize> {
        self.release_reaped_pins(key, true, reap)
    }
}

fn identity_or_pending(ownership: Option<&Value>, reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState) -> ReapState {
    match identity(ownership) {
        Some(id) => reap(&id),
        None => ReapState::ReapPending,
    }
}

fn remove_active_record(state: &ThinState, id: &str) -> RkResult<()> {
    receipt_id(id)?;
    let path = state.paths().active.join(format!("{id}.json"));
    match std::fs::remove_file(&path) {
        Ok(()) => Ok(()),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(RkError::new(format!("{}: {e}", path.display()))),
    }
}
