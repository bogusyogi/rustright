//! Writer/resident lifecycle, receipts and measurement. A workspace's generation never changes here: the build
//! folder is one target for good (BROKER-CONTRACT §3); eviction works inside it (`evict.rs`).
//! Each mutation runs under the per-workspace transition lock. Trash deletion is
//! deliberately outside that lock (see `gc::purge_trash_entry`).

use crate::fsops::{self, contained_for_delete, read_json, write_json};
use crate::model::{Active, LastGoodBuild, State, RECENT_BUILDS_KEPT};
use crate::{ThinState, Workspace};
use rustright_core::{ErrorCode, RkError, RkResult};
use serde_json::{json, Value};
use std::path::{Path, PathBuf};

/// Receipts are free-form JSON objects keyed by job id.
pub type Receipt = Value;

pub(crate) fn receipt_id(value: &str) -> RkResult<&str> {
    let ok = !value.is_empty() && value.len() <= 200 && value.as_bytes()[0].is_ascii_alphanumeric() && value.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'));
    if ok {
        Ok(value)
    } else {
        Err(RkError::new("safe receipt id is required"))
    }
}

/// Unique-enough trash/pin id: SHA-256 over pid, time and a process-local counter.
pub(crate) fn fresh_id(prefix: &str) -> String {
    use std::sync::atomic::{AtomicU64, Ordering};
    static COUNTER: AtomicU64 = AtomicU64::new(0);
    let nanos = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_nanos()).unwrap_or(0);
    let seq = COUNTER.fetch_add(1, Ordering::SeqCst);
    let digest = rustright_core::sha256_hex(format!("{}:{nanos}:{seq}", std::process::id()).as_bytes());
    format!("{prefix}{}", &digest[..24])
}

impl ThinState {
    fn active_record_path(&self, id: &str) -> PathBuf {
        self.paths().active.join(format!("{id}.json"))
    }

    pub(crate) fn remove_active_record(&self, id: &str) -> RkResult<()> {
        let path = self.active_record_path(id);
        match std::fs::remove_file(&path) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(fsops::io_err(&path, e)),
        }
    }

    pub(crate) fn with_state(&self, ws: &Workspace, state: State) -> RkResult<Workspace> {
        let layout = self.layout(&ws.directory, state.current_generation, &state)?;
        Ok(Workspace { state, layout, ..ws.clone() })
    }

    pub fn mark_running(&self, root: &Path, id: &str, ownership: Option<Value>, command: Option<Value>) -> RkResult<Workspace> {
        receipt_id(id)?;
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            if let Some(active) = &state.active {
                return Err(RkError::coded(ErrorCode::new("RK_WORKSPACE_ACTIVE"), format!("workspace already has active root {}", active.id)));
            }
            let now = self.timestamp();
            let active = Active { id: id.into(), generation: state.current_generation, started_at: now.clone(), ownership, command, resident_at: None };
            let mut next = state.clone();
            next.active = Some(active.clone());
            next.last_used_at = Some(now.clone());
            next.updated_at = Some(now);
            self.write_state(&ws.state_path, &next)?;
            write_json(
                &self.active_record_path(id),
                &json!({"workspaceKey": ws.key, "id": active.id, "generation": active.generation, "startedAt": active.started_at, "ownership": active.ownership, "command": active.command}),
            )?;
            self.with_state(&ws, next)
        })
    }

    pub fn mark_resident(&self, root: &Path, id: &str) -> RkResult<Workspace> {
        receipt_id(id)?;
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            let active = match &state.active {
                Some(a) if a.id == id => a.clone(),
                _ => return Err(RkError::coded(ErrorCode::new("RK_JOB_NOT_ACTIVE"), format!("job {id} is not active"))),
            };
            let now = self.timestamp();
            let resident = Active { resident_at: Some(now.clone()), ..active };
            let mut next = state.clone();
            next.active = None;
            next.residents.push(resident.clone());
            next.size_dirty = Some(true);
            next.updated_at = Some(now);
            self.write_state(&ws.state_path, &next)?;
            write_json(&self.active_record_path(id), &json!({"workspaceKey": ws.key, "mode": "RESIDENT", "id": resident.id, "generation": resident.generation, "startedAt": resident.started_at, "residentAt": resident.resident_at, "ownership": resident.ownership, "command": resident.command}))?;
            self.with_state(&ws, next)
        })
    }

    pub fn update_ownership(&self, root: &Path, id: &str, ownership: Option<Value>) -> RkResult<State> {
        receipt_id(id)?;
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            let mut active = match &state.active {
                Some(a) if a.id == id => a.clone(),
                _ => return Err(RkError::coded(ErrorCode::new("RK_JOB_NOT_ACTIVE"), format!("job {id} is not active"))),
            };
            active.ownership = ownership;
            let mut next = state.clone();
            next.active = Some(active.clone());
            next.updated_at = Some(self.timestamp());
            self.write_state(&ws.state_path, &next)?;
            write_json(
                &self.active_record_path(id),
                &json!({"workspaceKey": ws.key, "id": active.id, "generation": active.generation, "startedAt": active.started_at, "ownership": active.ownership, "command": active.command}),
            )?;
            Ok(next)
        })
    }

    /// Clear the active writer / resident for `id`, then write its receipt.
    pub fn finish(&self, root: &Path, id: &str, receipt: Value) -> RkResult<Option<Receipt>> {
        receipt_id(id)?;
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            let mut next = state.clone();
            if next.active.as_ref().is_some_and(|a| a.id == id) {
                next.active = None;
            }
            next.residents.retain(|r| r.id != id);
            next.size_dirty = Some(true);
            next.updated_at = Some(self.timestamp());
            self.write_state(&ws.state_path, &next)
        })?;
        self.write_receipt(id, receipt)?;
        self.remove_active_record(id)?;
        self.receipt(id)
    }

    /// Clears the active writer / resident for `id` and its active-index entry, writing **no** receipt. For a job
    /// the broker stopped on purpose and keeps journaled to run again (a cutover stop): a receipt would say it
    /// had finished. The generation is left as it is, so the re-run finds its warm target.
    pub fn release_writer(&self, root: &Path, id: &str) -> RkResult<()> {
        receipt_id(id)?;
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            let mut next = state.clone();
            if next.active.as_ref().is_some_and(|a| a.id == id) {
                next.active = None;
            }
            next.residents.retain(|r| r.id != id);
            next.size_dirty = Some(true);
            next.updated_at = Some(self.timestamp());
            self.write_state(&ws.state_path, &next)
        })?;
        self.remove_active_record(id)
    }

    pub fn receipt(&self, id: &str) -> RkResult<Option<Receipt>> {
        read_json(&self.paths().receipts.join(format!("{}.json", receipt_id(id)?)))
    }

    /// Ids of the stored receipts that start with `prefix`, sorted. A missing receipts directory is no match.
    pub fn receipt_ids_with_prefix(&self, prefix: &str) -> RkResult<Vec<String>> {
        receipt_id(prefix)?;
        let entries = match std::fs::read_dir(&self.paths().receipts) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(error) => return Err(RkError::new(format!("cannot list receipts: {error}"))),
        };
        let mut ids: Vec<String> = entries
            .filter_map(|entry| entry.ok())
            .filter_map(|entry| entry.file_name().to_str().and_then(|name| name.strip_suffix(".json")).map(str::to_owned))
            .filter(|id| id.starts_with(prefix))
            .collect();
        ids.sort();
        Ok(ids)
    }

    /// Deletes receipts older than `max_age_ms` (by file modification time, relative to `now_ms`)
    /// and returns the ids removed (issue #63). Kept regardless of age: receipts of jobs that still
    /// have an active record, receipts whose reap is not verified (`reap.reaped` is not `true`,
    /// they are the evidence an unreaped writer's pin points at), and the `keep_newest` most
    /// recently written ones. Unreadable or unparseable files are left for diagnosis.
    pub fn expire_receipts(&self, max_age_ms: u64, keep_newest: usize, now_ms: u64) -> RkResult<Vec<String>> {
        let dir = self.paths().receipts;
        let entries = match std::fs::read_dir(&dir) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(error) => return Err(RkError::new(format!("cannot list receipts: {error}"))),
        };
        let mut found: Vec<(String, PathBuf, u64)> = Vec::new();
        for entry in entries.filter_map(|entry| entry.ok()) {
            let Some(id) = entry.file_name().to_str().and_then(|name| name.strip_suffix(".json")).map(str::to_owned) else { continue };
            let Ok(modified) = entry.metadata().and_then(|meta| meta.modified()) else { continue };
            let modified_ms = modified.duration_since(std::time::UNIX_EPOCH).map(|age| u64::try_from(age.as_millis()).unwrap_or(u64::MAX)).unwrap_or(0);
            found.push((id, entry.path(), modified_ms));
        }
        found.sort_by(|a, b| b.2.cmp(&a.2).then_with(|| a.0.cmp(&b.0)));
        let active = self.paths().active;
        let mut removed = Vec::new();
        for (index, (id, path, modified_ms)) in found.into_iter().enumerate() {
            if index < keep_newest || now_ms.saturating_sub(modified_ms) < max_age_ms {
                continue;
            }
            if active.join(format!("{id}.json")).exists() {
                continue;
            }
            // Receipts without a reap object are plain history; reaped=false is an open ownership
            // question, and a file that does not parse is left for diagnosis.
            let Ok(Some(body)) = read_json::<Value>(&path) else { continue };
            if body.get("reap").and_then(|reap| reap.get("reaped")).and_then(Value::as_bool) == Some(false) {
                continue;
            }
            if std::fs::remove_file(&path).is_ok() {
                removed.push(id);
            }
        }
        removed.sort();
        Ok(removed)
    }

    pub fn write_receipt(&self, id: &str, receipt: Value) -> RkResult<Option<Receipt>> {
        receipt_id(id)?;
        let mut body = match receipt {
            Value::Object(map) => map,
            other => return Err(RkError::new(format!("receipt must be an object, got {other}"))),
        };
        body.insert("id".into(), Value::String(id.into()));
        write_json(&self.paths().receipts.join(format!("{id}.json")), &Value::Object(body))?;
        self.receipt(id)
    }

    /// Record an advisory measured size for the current generation.
    pub fn record_measured(&self, root: &Path, generation: u32, size_bytes: u64) -> RkResult<State> {
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            if state.current_generation != generation {
                return Ok(state);
            }
            let mut next = state.clone();
            next.last_measured_generation = Some(generation);
            next.last_measured_bytes = Some(size_bytes);
            next.last_measured_at = Some(self.timestamp());
            next.size_dirty = Some(false);
            // Advisory measurement is not workspace use; leave updated_at intact so grace and LRU reflect real activity.
            self.write_state(&ws.state_path, &next)?;
            Ok(next)
        })
    }

    /// Record what the current generation was last successfully built from (see [`LastGoodBuild`]). A build of a
    /// generation that has since rotated is dropped: the record would describe a target directory that is gone.
    /// Returns whether the record was written.
    pub fn record_last_good_build(&self, root: &Path, build: LastGoodBuild) -> RkResult<bool> {
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let state = self.read_state(&ws.state_path)?;
            if state.current_generation != build.generation {
                return Ok(false);
            }
            let mut next = state.clone();
            next.recent_builds.push(build.at.clone());
            let excess = next.recent_builds.len().saturating_sub(RECENT_BUILDS_KEPT);
            next.recent_builds.drain(..excess);
            next.last_good_build = Some(build);
            next.updated_at = Some(self.timestamp());
            self.write_state(&ws.state_path, &next)?;
            Ok(true)
        })
    }

    /// Rename `path` into the managed trash directory. Caller must hold the workspace
    /// exclusion. Containment is checked first; the trash directory is on the same volume.
    pub(crate) fn retire_to_trash(&self, label: &str, path: &Path) -> RkResult<PathBuf> {
        let base = &self.paths().base;
        contained_for_delete(base, path)?;
        let trash_dir = self.paths().trash.clone();
        std::fs::create_dir_all(&trash_dir).map_err(|e| fsops::io_err(&trash_dir, e))?;
        let target = trash_dir.join(format!("{label}-{}", fresh_id("")));
        std::fs::rename(path, &target).map_err(|e| fsops::io_err(path, e))?;
        Ok(target)
    }
}
