//! Read-only stale snapshot-lock proof. No lease, lock transfer or replay is created here.

use super::*;
use rustright_protocol::{SnapshotOwner, SnapshotStatusRequest};

/// Start of the "unknown" reason that is only about timing: a request being admitted somewhere on the host.
const ADMISSION_IN_PROGRESS: &str = "an admission is in progress";
/// How long `SNAPSHOT_STATUS` waits out admissions before it answers "unknown" for them, and how often it looks again. The gate's query
/// allows 60 s (RECLAIM_QUERY_MS), so the answer always arrives inside it.
const SNAPSHOT_STATUS_SETTLE: Duration = Duration::from_secs(20);
const SNAPSHOT_STATUS_RETRY: Duration = Duration::from_millis(250);

const SCHEMA: &str = "rustright.snapshot-status/1";

fn answer(query: &SnapshotStatusRequest, state: &str, reasons: Vec<String>) -> Value {
    json!({"type":"SNAPSHOT_STATUS", "schema":SCHEMA, "snapshot":query.snapshot, "owner":query.owner, "state":state, "reasons":reasons})
}

pub(super) fn unknown(query: &SnapshotStatusRequest, reason: impl Into<String>) -> Value {
    answer(query, "UNKNOWN", vec![reason.into()])
}

struct Scope {
    snapshot: PathBuf,
    primary: Option<PathBuf>,
    lock_path: PathBuf,
    lock: Value,
    co_locks: Vec<(PathBuf, Value)>,
    state_path: PathBuf,
    state: Option<Value>,
    workspace_keys: Vec<String>,
}

fn optional_json(path: &Path, limit: u64) -> RkResult<Option<Value>> {
    match std::fs::symlink_metadata(path) {
        Ok(_) => super::gate_admission::read_json(path, limit).map(Some),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(RkError::new(format!("cannot inspect {}: {error}", path.display()))),
    }
}

fn valid_owner(owner: &SnapshotOwner) -> bool {
    let platform = if cfg!(target_os = "macos") {
        "darwin"
    } else if cfg!(windows) {
        "win32"
    } else if cfg!(target_os = "linux") {
        "linux"
    } else {
        "unsupported"
    };
    let prefix = format!("{platform}:{}:", owner.pid);
    owner.pid > 0
        && owner.pid <= i32::MAX as u32
        && owner.identity.strip_prefix(&prefix).is_some_and(|birth| !birth.is_empty())
        && matches!(owner.commit.len(), 40 | 64)
        && owner.commit.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        && !owner.token.trim().is_empty()
}

fn lock_matches(lock: &Value, owner: &SnapshotOwner) -> bool {
    lock["pid"].as_u64() == Some(u64::from(owner.pid))
        && lock["identity"].as_str() == Some(owner.identity.as_str())
        && lock["commit"].as_str() == Some(owner.commit.as_str())
        && lock["token"].as_str() == Some(owner.token.as_str())
}

fn parse_lock_owner(lock: &Value) -> Option<SnapshotOwner> {
    Some(SnapshotOwner {
        pid: u32::try_from(lock.get("pid")?.as_u64()?).ok()?,
        identity: lock.get("identity")?.as_str()?.to_owned(),
        commit: lock.get("commit")?.as_str()?.to_owned(),
        token: lock.get("token")?.as_str()?.to_owned(),
    })
}

/// Read every `<repo-key>*.lock` file directly inside `root` (`<gateRoot>/snapshots/`), sorted by path.
fn read_snapshot_locks(root: &Path, key: &str) -> RkResult<Vec<(PathBuf, Value)>> {
    let entries = std::fs::read_dir(root).map_err(|error| RkError::new(format!("cannot inspect snapshot locks in {}: {error}", root.display())))?;
    let mut paths = Vec::new();
    for entry in entries {
        let entry = entry.map_err(|error| RkError::new(format!("cannot read snapshot lock entry in {}: {error}", root.display())))?;
        let name = entry.file_name();
        let Some(name) = name.to_str() else { continue };
        if name.starts_with(key) && name.ends_with(".lock") {
            paths.push(entry.path());
        }
    }
    paths.sort();
    let mut locks = Vec::with_capacity(paths.len());
    for path in paths {
        if let Some(lock) = optional_json(&path, 64 * 1024)? {
            locks.push((path, lock));
        }
    }
    Ok(locks)
}

/// An absent PID or a positively different birth identity proves the recorded holder gone.
/// A protected/live process with an unreadable birth identity never does.
fn owner_gone(owner: &SnapshotOwner) -> bool {
    if !valid_owner(owner) {
        return false;
    }
    match rustright_process::probe_pid(u64::from(owner.pid)) {
        rustright_process::PidProbe::Absent => true,
        // Gone only when the process reads as another one in both spellings; an identity that cannot be read proves nothing.
        rustright_process::PidProbe::Present { .. } => rustright_process::identity_token_matches(owner.pid, &owner.identity) == Some(false),
    }
}

impl Scope {
    fn read(gate_root: &Path, query: &SnapshotStatusRequest) -> RkResult<Self> {
        if !valid_owner(&query.owner) {
            return Err(RkError::new("snapshot owner needs this host's process-birth identity, commit & token"));
        }
        let root = super::gate_admission::real_path(&gate_root.join("snapshots"))?;
        let requested = Path::new(&query.snapshot);
        let key = requested
            .file_name()
            .and_then(|key| key.to_str())
            .filter(|key| key.len() == 16 && key.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)))
            .ok_or_else(|| RkError::new("snapshot must name one managed repository key"))?;
        if !requested.is_absolute()
            || requested.components().any(|part| matches!(part, std::path::Component::ParentDir))
            || super::gate_admission::real_path(requested.parent().ok_or_else(|| RkError::new("snapshot needs its managed parent"))?)? != root
        {
            return Err(RkError::new("snapshot is outside this broker's snapshots root"));
        }
        let snapshot = root.join(key);
        // A holder can die during the first sync, before either directory/state file exists.
        // Existing paths still must be real, unredirected directories.
        match std::fs::symlink_metadata(&snapshot) {
            Ok(_) if super::gate_admission::real_path(&snapshot)? == snapshot && snapshot.is_dir() => {}
            Ok(_) => return Err(RkError::new("snapshot is not an unredirected directory")),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(RkError::new(format!("cannot inspect snapshot: {error}"))),
        }
        let locks = read_snapshot_locks(&root, key)?;
        let Some((lock_path, lock)) = locks.iter().find(|(_, lock)| lock_matches(lock, &query.owner)).cloned() else {
            return Err(RkError::new("snapshot lock no longer names the queried owner"));
        };
        let mut co_locks = Vec::new();
        for (other_path, other_lock) in locks {
            if other_path == lock_path {
                continue;
            }
            let Some(co_owner) = parse_lock_owner(&other_lock) else {
                return Err(RkError::new(format!("co-held snapshot lock {} has invalid owner metadata", other_path.display())));
            };
            if !owner_gone(&co_owner) {
                return Err(RkError::new(format!("snapshot still has an active co-held lock owner in {}", other_path.display())));
            }
            co_locks.push((other_path, other_lock));
        }
        let state_path = root.join(format!("{key}.state.json"));
        let state = optional_json(&state_path, 16 * 1024 * 1024)?;
        let primary = match &state {
            Some(state) => {
                if state["schema"] != "rightkit.snapshot-state/1" || state["repoKey"] != key {
                    return Err(RkError::new("snapshot state does not name this repository key"));
                }
                let repo = state["repo"].as_str().ok_or_else(|| RkError::new("snapshot state has no primary repository"))?;
                let primary = super::gate_admission::real_path(Path::new(repo))?;
                let digest = hex::encode(Sha256::digest(primary.to_string_lossy().as_bytes()));
                if &digest[..16] != key {
                    return Err(RkError::new("snapshot repository key differs from its primary repository"));
                }
                Some(primary)
            }
            None => None,
        };
        Ok(Self { snapshot, primary, lock_path, lock, co_locks, state_path, state, workspace_keys: Vec::new() })
    }

    fn unchanged(&self, owner: &SnapshotOwner) -> RkResult<bool> {
        let Some(root) = self.snapshot.parent() else { return Ok(false) };
        let Some(key) = self.snapshot.file_name().and_then(|k| k.to_str()) else { return Ok(false) };
        let mut expected_locks = self.co_locks.clone();
        expected_locks.push((self.lock_path.clone(), self.lock.clone()));
        expected_locks.sort_by(|a, b| a.0.cmp(&b.0));
        let current_locks = read_snapshot_locks(root, key)?;
        Ok(current_locks == expected_locks
            && super::gate_admission::read_json(&self.lock_path, 64 * 1024)? == self.lock
            && optional_json(&self.state_path, 16 * 1024 * 1024)? == self.state
            && owner_gone(owner))
    }

    fn contains(&self, path: &Path) -> RkResult<bool> {
        let (path, _) = rustright_state::split_slot(path);
        let path = path.as_path();
        if !path.is_absolute() || path.components().any(|part| matches!(part, std::path::Component::ParentDir)) {
            return Err(RkError::new("ownership record contains a relative or non-normalized workspace"));
        }
        let inside = |path: &Path| path.starts_with(&self.snapshot) || self.primary.as_ref().is_some_and(|primary| path.starts_with(primary));
        if inside(path) {
            return Ok(true);
        }
        // A missing descendant is still a blocker; a missing outside root is not positive
        // evidence of an unrelated app (it may have moved or named an alias).
        let canonical = std::fs::canonicalize(path).map_err(|error| RkError::new(format!("cannot attribute ownership workspace {}: {error}", path.display())))?;
        Ok(inside(&canonical))
    }

    fn job_uses(&self, job: &Job) -> RkResult<bool> {
        if !(job.is_live() || job.tree_unreaped || job.phase == "FINALIZING" || job.terminal.is_none()) {
            return Ok(false);
        }
        if let Some(binding) = &job.gate_binding {
            return Ok(binding.snapshot == self.snapshot);
        }
        if let Some(root) = &job.workspace_root {
            if self.contains(Path::new(root))? {
                return Ok(true);
            }
            if self.primary.is_none() && job.capability.compile {
                return Err(RkError::new("snapshot has no repository state yet; an unbound compile cannot be attributed"));
            }
        }
        self.contains(Path::new(&job.execution_cwd))
    }

    fn persisted_uses(&self, row: &Value, workspaces: &Path) -> RkResult<bool> {
        if let Some(workspace) = row["workspace"].as_str().filter(|workspace| !workspace.is_empty()) {
            return self.contains(Path::new(workspace));
        }
        if let Some(key) = row["workspaceKey"].as_str().filter(|key| !key.is_empty()) {
            if self.primary.is_none() {
                return Err(RkError::new("snapshot has no repository state yet; persisted writer ownership cannot be attributed"));
            }
            if self.workspace_keys.iter().any(|target| target == key) {
                return Ok(true);
            }
            if key.len() != 12 || !key.bytes().all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte)) {
                return Err(RkError::new("persisted writer has an invalid workspace key"));
            }
            // Older slot/nested/adopted workspace keys can differ while still naming this
            // app. A different key alone never proves unrelated ownership.
            let identity = super::gate_admission::read_json(&workspaces.join(key).join("identity.json"), 64 * 1024)?;
            let root = identity["canonicalRoot"].as_str().ok_or_else(|| RkError::new("persisted writer identity has no canonical root"))?;
            if identity["schemaVersion"] != 1 || identity["key"] != key || rustright_state::workspace_key(root) != key {
                return Err(RkError::new("persisted writer workspace identity is inconsistent"));
            }
            return self.contains(Path::new(root));
        }
        Err(RkError::new("persisted ownership has no workspace identity"))
    }
}

impl Inner {
    /// Blocking (it reads the disk and may wait): call from `spawn_blocking`.
    ///
    /// A request being admitted anywhere on the host, or one that came and went during the count, says nothing about this snapshot, yet it used
    /// to answer "unknown" at once; the gate asks once, so on a busy host a dead run's lock was never taken back. The proof is now tried again
    /// while that is the only thing in the way, for at most [`SNAPSHOT_STATUS_SETTLE`]. Every other doubt still answers "unknown" at once.
    pub(super) fn snapshot_status(&self, query: &SnapshotStatusRequest) -> Value {
        let deadline = std::time::Instant::now() + SNAPSHOT_STATUS_SETTLE;
        loop {
            match self.snapshot_idle_proof(query) {
                Ok(reasons) if reasons.is_empty() => return answer(query, "IDLE", reasons),
                Ok(reasons) => return answer(query, "BUSY", reasons),
                Err(error) if error.message.starts_with(ADMISSION_IN_PROGRESS) && std::time::Instant::now() < deadline => std::thread::sleep(SNAPSHOT_STATUS_RETRY),
                Err(error) => return unknown(query, error.message),
            }
        }
    }

    /// Whether the broker's own state is settled apart from requests being admitted: recovery done, not stopping.
    fn settled_apart_from_admissions(&self) -> bool {
        self.journal.recovered.load(Ordering::SeqCst) && self.recovery.is_complete() && !self.stopping.load(Ordering::SeqCst)
    }

    fn snapshot_idle_proof(&self, query: &SnapshotStatusRequest) -> RkResult<Vec<String>> {
        let mut scope = Scope::read(Path::new(self.config.broker.gate_root()), query)?;
        if !owner_gone(&query.owner) {
            return Err(RkError::new("snapshot owner is live or its death cannot be verified"));
        }
        let serial = self.journal.admission_serial.load(Ordering::SeqCst);
        if !self.settled_apart_from_admissions() {
            return Err(RkError::new("startup recovery is pending or the broker is stopping"));
        }
        if self.admitting.load(Ordering::SeqCst) != 0 {
            return Err(RkError::new(format!("{ADMISSION_IN_PROGRESS}: a request is being admitted")));
        }
        if !super::journal_impl::uncertain_admission_ids(self)?.is_empty() {
            return Err(RkError::new("uncertain persisted admissions remain"));
        }
        if let Some(primary) = &scope.primary {
            let normal = rustright_core::canonicalize(primary).map_err(|error| RkError::new(error.to_string()))?;
            scope.workspace_keys.push(rustright_state::workspace_key(&normal.to_string_lossy()));
            if let Some(workspace) = self.state.workspace_observed(primary)? {
                scope.workspace_keys.push(workspace.key);
            }
        }
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let mut reasons = Vec::new();
        for job in jobs {
            let job = lock(&job);
            if scope.job_uses(&job)? {
                reasons.push(format!("request {} still owns snapshot work ({})", job.id, job.phase));
            }
        }
        for row in super::journal_impl::drain_census(self)? {
            if scope.persisted_uses(&row, &self.state.paths().workspaces)? {
                reasons.push(format!("persisted request {} still owns snapshot work ({})", row["id"], row["phase"]));
            }
        }
        for path in self.legacy_owners.unsettled_paths().map_err(RkError::new)? {
            if scope.contains(&path)? {
                reasons.push(format!("persisted legacy owner still holds {}", path.display()));
            }
        }
        // No lock is held across the disk census. An admission that enters and leaves
        // entirely inside it is detected by the serial, not lost between two zero counts.
        if !scope.unchanged(&query.owner)? || !self.settled_apart_from_admissions() {
            return Err(RkError::new("snapshot identity or recovery changed during ownership census"));
        }
        if self.admitting.load(Ordering::SeqCst) != 0 || self.journal.admission_serial.load(Ordering::SeqCst) != serial {
            return Err(RkError::new(format!("{ADMISSION_IN_PROGRESS}: a request was admitted during the ownership count")));
        }
        Ok(reasons)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn fixture() -> (tempfile::TempDir, PathBuf, SnapshotStatusRequest) {
        let temp = tempfile::tempdir().unwrap();
        let base = std::fs::canonicalize(temp.path()).unwrap();
        let primary = base.join("primary");
        let gate = base.join("gate");
        std::fs::create_dir_all(&primary).unwrap();
        std::fs::create_dir_all(gate.join("snapshots")).unwrap();
        let digest = hex::encode(Sha256::digest(primary.to_string_lossy().as_bytes()));
        let key = &digest[..16];
        let snapshot = gate.join("snapshots").join(key);
        std::fs::create_dir(&snapshot).unwrap();
        let pid = std::process::id();
        let owner = SnapshotOwner { pid, identity: rustright_process::node_identity_token(pid).unwrap(), commit: "a".repeat(40), token: "old-owner".into() };
        std::fs::write(snapshot.with_extension("lock"), serde_json::to_vec(&owner).unwrap()).unwrap();
        let state = json!({"schema":"rightkit.snapshot-state/1", "repo":primary, "repoKey":key, "commit":"a".repeat(40), "tree":"b".repeat(40)});
        std::fs::write(snapshot.with_extension("state.json"), serde_json::to_vec(&state).unwrap()).unwrap();
        let query =
            SnapshotStatusRequest { protocol: rustright_protocol::BUILD_CONTROL_PROTOCOL.into(), runtime: SOURCE_RUNTIME_IDENTITY.clone(), snapshot: snapshot.to_string_lossy().into_owned(), owner };
        (temp, gate, query)
    }

    fn job(cwd: &Path, state: JobState, phase: &'static str, unreaped: bool) -> Job {
        let capability = rustright_policy::ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &["check".into()]).unwrap();
        let mut job = Job::new("job".into(), "cargo".into(), vec!["check".into()], cwd.to_string_lossy().into_owned(), capability, 0, 1024);
        job.state = state;
        job.phase = phase;
        job.tree_unreaped = unreaped;
        if state.is_terminal() {
            job.terminal = Some(json!({"receipt":{}}));
        }
        job
    }

    #[test]
    fn queued_running_finalizing_and_terminal_unreaped_work_block_snapshot_reclaim() {
        let (_temp, gate, query) = fixture();
        let scope = Scope::read(&gate, &query).unwrap();
        for (state, phase, unreaped) in
            [(JobState::Queued, "QUEUED", false), (JobState::Running, "RUNNING", false), (JobState::Succeeded, "FINALIZING", false), (JobState::Cancelled, "TERMINAL", true)]
        {
            assert!(scope.job_uses(&job(&scope.snapshot, state, phase, unreaped)).unwrap());
        }
        assert!(!scope.job_uses(&job(&scope.snapshot, JobState::Succeeded, "TERMINAL", false)).unwrap());
        assert!(!scope.job_uses(&job(scope.snapshot.parent().unwrap(), JobState::Running, "RUNNING", false)).unwrap());
    }

    #[test]
    fn unrelated_app_jobs_do_not_hold_this_snapshots_reclaim() {
        let (_temp, gate, query) = fixture();
        let scope = Scope::read(&gate, &query).unwrap();
        let unrelated = scope.primary.as_ref().unwrap().parent().unwrap().join("other-app");
        std::fs::create_dir(&unrelated).unwrap();
        let mut other = job(&unrelated, JobState::Running, "RUNNING", false);
        other.workspace_root = Some(unrelated.to_string_lossy().into_owned());
        assert!(!scope.job_uses(&other).unwrap());
    }

    #[test]
    fn persisted_writers_and_journals_are_scoped_and_unattributed_ownership_refuses() {
        let (_temp, gate, query) = fixture();
        let mut scope = Scope::read(&gate, &query).unwrap();
        let workspaces = gate.join("workspaces");
        let primary = scope.primary.as_ref().unwrap().clone();
        let target_key = rustright_state::workspace_key(&primary.to_string_lossy());
        scope.workspace_keys.push(target_key.clone());
        let other = primary.parent().unwrap().join("other");
        std::fs::create_dir(&other).unwrap();
        let identity_key = |root: &Path| {
            let canonical_root = root.to_string_lossy();
            let key = rustright_state::workspace_key(&canonical_root);
            std::fs::create_dir_all(workspaces.join(&key)).unwrap();
            std::fs::write(workspaces.join(&key).join("identity.json"), serde_json::to_vec(&json!({"schemaVersion":1,"key":key,"canonicalRoot":canonical_root})).unwrap()).unwrap();
            key
        };
        let other_key = identity_key(&other);
        let slot_key = identity_key(&rustright_state::slot_root(&primary, 2));
        assert!(scope.persisted_uses(&json!({"phase":"JOURNALED", "workspace":scope.snapshot}), &workspaces).unwrap());
        for phase in ["ACTIVE_WRITER", "RESIDENT", "UNREAPED_WRITER"] {
            assert!(scope.persisted_uses(&json!({"phase":phase, "workspaceKey":target_key}), &workspaces).unwrap());
            assert!(scope.persisted_uses(&json!({"phase":phase, "workspaceKey":slot_key}), &workspaces).unwrap());
            assert!(!scope.persisted_uses(&json!({"phase":phase, "workspaceKey":other_key}), &workspaces).unwrap());
        }
        assert!(scope.persisted_uses(&json!({"phase":"UNREAPED_WRITER"}), &workspaces).is_err());
        assert!(scope.persisted_uses(&json!({"phase":"UNREAPED_WRITER", "workspaceKey":"0123456789ab"}), &workspaces).is_err());
    }

    #[test]
    fn exact_owner_and_managed_snapshot_are_required_and_live_holder_never_proves_idle() {
        let (_temp, gate, mut query) = fixture();
        assert!(!owner_gone(&query.owner));
        query.owner.token = "different-owner".into();
        assert!(Scope::read(&gate, &query).is_err());
        query.owner.token = "old-owner".into();
        query.snapshot = gate.parent().unwrap().join("primary").to_string_lossy().into_owned();
        assert!(Scope::read(&gate, &query).is_err());
    }

    #[cfg(unix)]
    #[test]
    fn real_dead_holder_empty_scope_is_stable_until_the_lock_changes() {
        let (_temp, gate, mut query) = fixture();
        let mut child = std::process::Command::new("/bin/sleep").arg("60").spawn().unwrap();
        query.owner.pid = child.id();
        query.owner.identity = rustright_process::node_identity_token(child.id()).unwrap();
        std::fs::write(Path::new(&query.snapshot).with_extension("lock"), serde_json::to_vec(&query.owner).unwrap()).unwrap();
        let scope = Scope::read(&gate, &query).unwrap();
        assert!(!scope.unchanged(&query.owner).unwrap(), "a live holder cannot authorize reuse");
        child.kill().unwrap();
        child.wait().unwrap();
        assert!(scope.unchanged(&query.owner).unwrap(), "exact dead owner with unchanged state permits a completed empty census");
        let mut changed = query.owner.clone();
        changed.token = "successor".into();
        std::fs::write(Path::new(&query.snapshot).with_extension("lock"), serde_json::to_vec(&changed).unwrap()).unwrap();
        assert!(!scope.unchanged(&query.owner).unwrap(), "a replaced lock invalidates the earlier census");
    }

    #[test]
    fn live_co_held_lock_blocks_snapshot_reclaim_even_when_queried_owner_is_dead() {
        let (_temp, gate, mut query) = fixture();
        let pid = std::process::id();
        let platform = if cfg!(target_os = "macos") {
            "darwin"
        } else if cfg!(windows) {
            "win32"
        } else {
            "linux"
        };
        // Queried primary lock owner is proven gone (reused PID / mismatched birth identity).
        query.owner.identity = format!("{platform}:{pid}:stale-birth");
        let snapshot_path = PathBuf::from(&query.snapshot);
        std::fs::write(snapshot_path.with_extension("lock"), serde_json::to_vec(&query.owner).unwrap()).unwrap();

        // A live co-held `<repo-key>.<token>.lock` exists alongside it.
        let key = snapshot_path.file_name().unwrap().to_str().unwrap();
        let co_lock_path = snapshot_path.parent().unwrap().join(format!("{key}.kind-build.lock"));
        let live_co_owner = SnapshotOwner { pid, identity: rustright_process::node_identity_token(pid).unwrap(), commit: query.owner.commit.clone(), token: "kind-build".into() };
        std::fs::write(&co_lock_path, serde_json::to_vec(&live_co_owner).unwrap()).unwrap();
        assert!(Scope::read(&gate, &query).is_err(), "live co-held lock must block reclaim");

        // Once the co-held lock's owner is also dead, Scope::read succeeds and unchanged detects new co-locks.
        let dead_co_owner = SnapshotOwner { pid, identity: format!("{platform}:{pid}:dead-co-birth"), commit: query.owner.commit.clone(), token: "kind-build".into() };
        std::fs::write(&co_lock_path, serde_json::to_vec(&dead_co_owner).unwrap()).unwrap();
        let scope = Scope::read(&gate, &query).unwrap();
        assert!(scope.unchanged(&query.owner).unwrap());

        let new_co_lock = snapshot_path.parent().unwrap().join(format!("{key}.kind-test.lock"));
        std::fs::write(&new_co_lock, serde_json::to_vec(&live_co_owner).unwrap()).unwrap();
        assert!(!scope.unchanged(&query.owner).unwrap(), "new co-held lock during census invalidates unchanged()");
    }
}
