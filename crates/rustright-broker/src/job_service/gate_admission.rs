//! Reset admission: gate-owned snapshot state, passing Class A & live owner lock.

use super::*;
use std::io::Read;

pub(super) const RK_PATH_ERROR: &str = "RK_SNAPSHOT_PATH";

/// Immutable admission identity; no carrier, grant, broker lease or repeated tree hash.
#[derive(Clone, Debug)]
pub(in crate::job_service) struct GateBinding {
    pub primary: PathBuf,
    pub snapshot: PathBuf,
    pub commit: String,
    pub tree: String,
    repo_key: String,
    workspace: String,
    pub class_a: PathBuf,
    /// SHA-256 (lowercase hex) of the exact Class A verdict bytes read at admission; the signed receipt carries it.
    pub class_a_sha256: String,
    pub output_dir: Option<PathBuf>,
    state: PathBuf,
    lock_path: PathBuf,
    owner_pid: u32,
    owner_identity: String,
    token: String,
}

fn refused(message: impl Into<String>) -> RkError {
    coded("RK_SNAPSHOT_PATH", message)
}

/// Classify by the boundary being checked, never by scraping an error message.
fn classified(code: &'static str, error: impl std::fmt::Display) -> RkError {
    coded(code, error.to_string())
}

/// What is known about the gate owner's process.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum OwnerLiveness {
    /// Shown alive: the same process, or one whose recorded start is a zone offset away (a gate that wrote local time before a zone or
    /// daylight-saving change).
    Holds,
    /// Shown gone: no such pid, or another creation time.
    Gone,
    /// Could not be read by the process handle nor by the system process table.
    Unknown,
}

/// Maps the process crate's identity state to a liveness. Where the crate has a handle-less second source (Windows) `Unreadable`
/// means neither source could tell. Elsewhere `Unreadable` has always meant that no process answers at the pid, and stays `Gone`.
fn owner_liveness(state: rustright_process::IdentityTokenState, windows: bool) -> OwnerLiveness {
    use rustright_process::IdentityTokenState as State;
    match state {
        State::Same | State::ZoneShifted => OwnerLiveness::Holds,
        State::Other => OwnerLiveness::Gone,
        State::Unreadable if windows => OwnerLiveness::Unknown,
        State::Unreadable => OwnerLiveness::Gone,
    }
}

fn owner_changed() -> RkError {
    coded("RK_SNAPSHOT_LOCK", "snapshot lock changed or its owning process exited/reused its PID")
}

fn owner_unreadable() -> RkError {
    coded("RK_SNAPSHOT_LOCK", "snapshot lock owner could not be read: its process cannot be opened or found in the process table from this session, so it is not shown to be alive")
}

/// Admission accepts only an owner shown alive.
fn owner_admission(liveness: OwnerLiveness) -> RkResult<()> {
    match liveness {
        OwnerLiveness::Holds => Ok(()),
        OwnerLiveness::Gone => Err(owner_changed()),
        OwnerLiveness::Unknown => Err(owner_unreadable()),
    }
}

/// Monitoring of queued and running work fails only on proof that the owner is gone.
fn owner_recheck(liveness: OwnerLiveness) -> RkResult<()> {
    match liveness {
        OwnerLiveness::Holds | OwnerLiveness::Unknown => Ok(()),
        OwnerLiveness::Gone => Err(owner_changed()),
    }
}

fn full_oid(value: &str) -> bool {
    matches!(value.len(), 40 | 64) && value.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// Walk only named paths, never snapshot contents. Links/reparse points cannot redirect admission files or cwd.
pub(super) fn real_path(path: &Path) -> RkResult<PathBuf> {
    if !path.is_absolute() || path.components().any(|c| matches!(c, std::path::Component::ParentDir)) {
        return Err(refused(format!("{} must be an absolute path without ..", path.display())));
    }
    let mut at = PathBuf::new();
    for component in path.components() {
        at.push(component.as_os_str());
        // A Windows drive/UNC prefix is not itself an openable directory until
        // its following root component has been joined.
        if matches!(component, std::path::Component::Prefix(_)) {
            continue;
        }
        let meta = std::fs::symlink_metadata(&at).map_err(|e| refused(format!("{}: {e}", at.display())))?;
        if super::super::snapshot_paths::is_link(&meta) {
            return Err(refused(format!("{} is a link or reparse point", at.display())));
        }
    }
    std::fs::canonicalize(path).map_err(|e| refused(format!("{}: {e}", path.display())))
}

pub(super) fn read_json(path: &Path, limit: u64) -> RkResult<Value> {
    let bytes = read_bounded(path, limit)?;
    serde_json::from_slice(&bytes).map_err(|e| refused(format!("{}: {e}", path.display())))
}

/// The exact bytes of a bounded regular file, opened without following a link.
pub(super) fn read_bounded(path: &Path, limit: u64) -> RkResult<Vec<u8>> {
    let path = real_path(path)?;
    let mut options = std::fs::OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK);
    }
    #[cfg(windows)]
    {
        use std::os::windows::fs::OpenOptionsExt;
        options.custom_flags(0x0020_0000);
    }
    let file = options.open(&path).map_err(|e| refused(format!("{}: {e}", path.display())))?;
    let meta = file.metadata().map_err(|e| refused(e.to_string()))?;
    if !meta.is_file() || super::super::snapshot_paths::is_link(&meta) || meta.len() > limit {
        return Err(refused(format!("{} must be a bounded regular JSON file", path.display())));
    }
    let mut bytes = Vec::new();
    file.take(limit + 1).read_to_end(&mut bytes).map_err(|e| refused(e.to_string()))?;
    if bytes.len() as u64 > limit {
        return Err(refused(format!("{} exceeds admission size limit", path.display())));
    }
    Ok(bytes)
}

/// Canonical cwd is represented portably in a verdict, without snapshot's host-specific root.
fn workspace_relative(snapshot: &Path, cwd: &Path) -> RkResult<String> {
    let relative = cwd.strip_prefix(snapshot).map_err(|_| refused("working directory must remain inside snapshot"))?;
    let mut parts = Vec::new();
    for component in relative.components() {
        match component {
            std::path::Component::Normal(name) => parts.push(name.to_str().ok_or_else(|| refused("snapshot workspace must be UTF-8"))?),
            _ => return Err(refused("snapshot workspace must be normalized")),
        }
    }
    Ok(if parts.is_empty() { ".".into() } else { parts.join("/") })
}

fn passing_class_a(value: &Value, commit: &str, tree: &str, repo_key: &str, workspace: &str) -> RkResult<()> {
    let refused = |message: String| coded("RK_CLASS_A_INVALID", message);
    if value.get("schema").and_then(Value::as_str) != Some("rightkit.class-a-verdict/1")
        || value.get("commit").and_then(Value::as_str) != Some(commit)
        || value.get("tree").and_then(Value::as_str) != Some(tree)
        || value.get("repoKey").and_then(Value::as_str) != Some(repo_key)
        || value.get("workspace").and_then(Value::as_str) != Some(workspace)
        || value.get("status").and_then(Value::as_str) != Some("pass")
    {
        return Err(refused("Class A verdict schema or commit, tree, repository, workspace or pass status differs from admission".into()));
    }
    let scans = value.get("scans").and_then(Value::as_array).filter(|rows| !rows.is_empty()).ok_or_else(|| refused("Class A scans must be a nonempty array of {id,status}".into()))?;
    // Scan completeness: when the verdict declares how many scans it ran, the rows must account for all of them.
    if let Some(declared) = value.get("scanCount").and_then(Value::as_u64) {
        if declared != scans.len() as u64 {
            return Err(refused(format!("Class A scan rows are incomplete: scanCount is {declared} but {} rows are present", scans.len())));
        }
    }
    let mut ids = std::collections::HashSet::new();
    for scan in scans {
        let id = scan.get("id").and_then(Value::as_str).filter(|id| !id.trim().is_empty()).ok_or_else(|| refused("each Class A scan needs a nonempty id".into()))?;
        if !ids.insert(id) || scan.get("status").and_then(Value::as_str) != Some("pass") {
            return Err(refused(format!("Class A scan {id:?} is duplicated or did not pass")));
        }
    }
    Ok(())
}

impl GateBinding {
    /// Called at admission, before every spawn & by owner-death monitoring while queued/running.
    pub(in crate::job_service) fn recheck(&self) -> RkResult<()> {
        if real_path(&self.snapshot)? != self.snapshot {
            return Err(refused("snapshot path changed after admission"));
        }
        let state = read_json(&self.state, 16 * 1024 * 1024).map_err(|error| classified("RK_SNAPSHOT_STATE", error))?;
        if state.get("schema").and_then(Value::as_str) != Some("rightkit.snapshot-state/1")
            || state.get("commit").and_then(Value::as_str) != Some(self.commit.as_str())
            || state.get("tree").and_then(Value::as_str) != Some(self.tree.as_str())
            || state.get("repoKey").and_then(Value::as_str) != Some(self.repo_key.as_str())
            || state.get("repo").and_then(Value::as_str).and_then(|repo| std::fs::canonicalize(repo).ok()).as_ref() != Some(&self.primary)
        {
            return Err(coded("RK_SNAPSHOT_STATE", "snapshot state changed after admission"));
        }
        self.recheck_owner()?;
        let bytes = read_bounded(&self.class_a, 4 * 1024 * 1024).map_err(|error| classified("RK_CLASS_A_INVALID", error))?;
        if hex::encode(Sha256::digest(&bytes)) != self.class_a_sha256 {
            return Err(coded("RK_CLASS_A_INVALID", "Class A verdict changed after admission"));
        }
        let verdict: Value = serde_json::from_slice(&bytes).map_err(|error| classified("RK_CLASS_A_INVALID", format!("{}: {error}", self.class_a.display())))?;
        passing_class_a(&verdict, &self.commit, &self.tree, &self.repo_key, &self.workspace)
    }

    /// Small owner check for queue/run monitoring: never reads snapshot state or Class A.
    pub(in crate::job_service) fn recheck_owner(&self) -> RkResult<()> {
        let owner = read_json(&self.lock_path, 64 * 1024).map_err(|error| classified("RK_SNAPSHOT_LOCK", error))?;
        if owner.get("pid").and_then(Value::as_u64) != Some(u64::from(self.owner_pid))
            || owner.get("identity").and_then(Value::as_str) != Some(self.owner_identity.as_str())
            || owner.get("commit").and_then(Value::as_str) != Some(self.commit.as_str())
            || owner.get("token").and_then(Value::as_str) != Some(self.token.as_str())
        {
            return Err(owner_changed());
        }
        // Monitoring cancels a job only on proof: the lock changed (above) or the owner is gone. An owner that cannot be read keeps it.
        owner_recheck(self.owner_liveness())
    }

    /// Admission of new work: the owner must be shown to be alive. A lock whose owner cannot be read is refused, with a message that
    /// says so rather than claiming the owner exited.
    fn admit_owner(&self) -> RkResult<()> {
        owner_admission(self.owner_liveness())
    }

    /// The owner's liveness, from the handle when it can be opened and from the system process table when it cannot (another logon
    /// session such as ssh, another user, a higher integrity level).
    fn owner_liveness(&self) -> OwnerLiveness {
        owner_liveness(rustright_process::identity_token_state(self.owner_pid, &self.owner_identity), cfg!(windows))
    }

    pub(in crate::job_service) fn check_paths(&self, cwd: &Path, argv: &[String], output: Option<&Path>) -> RkResult<()> {
        let cwd = real_path(cwd).map_err(|error| classified("RK_SNAPSHOT_CWD", error))?;
        if !cwd.starts_with(&self.snapshot) {
            return Err(coded("RK_SNAPSHOT_CWD", "working directory must remain inside snapshot"));
        }
        // Cargo/rustup may search upward, but never through a manifest/config outside snapshot.
        for ancestor in cwd.ancestors() {
            let inside = ancestor.starts_with(&self.snapshot);
            for name in ["Cargo.toml", ".cargo/config", ".cargo/config.toml", "rust-toolchain", "rust-toolchain.toml"] {
                let path = ancestor.join(name);
                match std::fs::symlink_metadata(&path) {
                    Ok(_) if !inside => return Err(refused(format!("{} is outside snapshot's upward search boundary", path.display()))),
                    Ok(_) => {
                        real_path(&path)?;
                    }
                    Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                    Err(error) => return Err(refused(format!("{}: {error}", path.display()))),
                }
            }
        }
        super::super::snapshot_paths::contain_paths(&self.snapshot, &self.snapshot, output, &cwd, argv).map_err(refused)
    }
}

fn gate_lock_file_override(agent: &ManagedAgentRequest) -> Option<String> {
    if let Some((_, value)) = agent.request.environment.iter().chain(agent.observed_environment.iter()).find(|(key, _)| key.eq_ignore_ascii_case("RUSTRIGHT_GATE_LOCK_FILE")) {
        return (!value.is_empty()).then(|| value.clone());
    }
    std::env::var("RUSTRIGHT_GATE_LOCK_FILE").ok().filter(|value| !value.is_empty())
}

/// Resolves the snapshot lock path under `<gateRoot>/snapshots/`, defaulting to `<repo-key>.lock` when unset.
/// When `RUSTRIGHT_GATE_LOCK_FILE` is set, it must name `<repo-key>.<token>.lock` directly inside `root` with
/// no path separators, traversal, or reparse/symlink redirection.
fn resolve_gate_lock_path(root: &Path, key: &str, override_name: Option<&str>) -> RkResult<PathBuf> {
    let Some(name) = override_name else {
        return Ok(root.join(format!("{key}.lock")));
    };
    let prefix = format!("{key}.");
    let valid_name = !name.contains(['/', '\\', ':', '\0']) && !name.contains("..") && name.strip_prefix(&prefix).and_then(|rest| rest.strip_suffix(".lock")).is_some_and(|token| !token.is_empty());
    if !valid_name {
        return Err(coded("RK_SNAPSHOT_LOCK", format!("RUSTRIGHT_GATE_LOCK_FILE must name {key}.<token>.lock directly inside snapshots root")));
    }
    let resolved = real_path(&root.join(name)).map_err(|error| classified("RK_SNAPSHOT_LOCK", error))?;
    if resolved.parent() != Some(root) {
        return Err(coded("RK_SNAPSHOT_LOCK", "snapshot lock must live directly inside snapshots root"));
    }
    let meta = std::fs::symlink_metadata(&resolved).map_err(|error| classified("RK_SNAPSHOT_LOCK", error))?;
    if !meta.is_file() || super::super::snapshot_paths::is_link(&meta) {
        return Err(coded("RK_SNAPSHOT_LOCK", "snapshot lock must be a regular file"));
    }
    Ok(resolved)
}

impl Inner {
    pub(super) fn prepare_reset_gate(&self, agent: &ManagedAgentRequest) -> RkResult<Option<GateBinding>> {
        if agent.gate_commit.is_none() && agent.class_a.is_none() {
            return Ok(None);
        }
        if !self.journal.recovered.load(Ordering::SeqCst) {
            return Err(coded("RK_RECOVERY_PENDING", format!("prior broker-owned work is unresolved: {}", self.recovery_pending_text())));
        }
        if agent.execution.is_some() {
            return Err(coded("RK_GATE_REQUEST", "nested work inherits its live parent's gate admission"));
        }
        let commit = agent.gate_commit.as_deref().filter(|sha| full_oid(sha)).ok_or_else(|| coded("RK_GATE_REQUEST", "gateCommit must be a full lowercase commit id"))?;
        let class_a = agent.class_a.as_deref().ok_or_else(|| coded("RK_CLASS_A_INVALID", "gate admission requires classA"))?;
        let root = real_path(&Path::new(self.config.broker.gate_root()).join("snapshots")).map_err(|error| classified("RK_SNAPSHOT_CWD", error))?;
        let cwd = real_path(Path::new(&agent.request.workspace)).map_err(|error| classified("RK_SNAPSHOT_CWD", error))?;
        if !cwd.is_dir() {
            return Err(coded("RK_SNAPSHOT_CWD", "snapshot cwd must be a directory"));
        }
        let relative = cwd.strip_prefix(&root).map_err(|_| coded("RK_SNAPSHOT_CWD", "cwd is outside gate snapshots root"))?;
        let key = relative
            .components()
            .next()
            .and_then(|part| match part {
                std::path::Component::Normal(name) => name.to_str(),
                _ => None,
            })
            .ok_or_else(|| coded("RK_SNAPSHOT_CWD", "cwd must name a repository snapshot"))?;
        if key.len() != 16 || !key.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)) {
            return Err(coded("RK_SNAPSHOT_CWD", "snapshot repository key must be 16 lowercase hex digits"));
        }
        let snapshot = root.join(key);
        let workspace = workspace_relative(&snapshot, &cwd).map_err(|error| classified("RK_SNAPSHOT_CWD", error))?;
        let state_path = root.join(format!("{key}.state.json"));
        let state = read_json(&state_path, 16 * 1024 * 1024).map_err(|error| classified("RK_SNAPSHOT_STATE", error))?;
        let primary = real_path(Path::new(state.get("repo").and_then(Value::as_str).ok_or_else(|| coded("RK_SNAPSHOT_STATE", "snapshot state requires repo"))?))
            .map_err(|error| classified("RK_SNAPSHOT_STATE", error))?;
        let repository = rustright_policy::build_rules::repository_of(&primary).ok_or_else(|| coded("RK_SNAPSHOT_STATE", "snapshot state repo must name primary repository"))?;
        if std::fs::canonicalize(&repository.toplevel).ok().as_ref() != Some(&primary) || repository.linked_worktree {
            return Err(coded("RK_SNAPSHOT_STATE", "snapshot state repo must name repository toplevel, never a worktree"));
        }
        let expected_key = hex::encode(Sha256::digest(primary.to_string_lossy().as_bytes()));
        if &expected_key[..16] != key {
            return Err(coded("RK_SNAPSHOT_STATE", "snapshot repository key differs from primary repository identity"));
        }
        let tree = state
            .get("tree")
            .and_then(Value::as_str)
            .filter(|tree| full_oid(tree) && tree.len() == commit.len())
            .ok_or_else(|| coded("RK_SNAPSHOT_STATE", "snapshot state requires full tree id"))?
            .to_owned();
        let lock_override = gate_lock_file_override(agent);
        let lock_path = resolve_gate_lock_path(&root, key, lock_override.as_deref())?;
        let owner = read_json(&lock_path, 64 * 1024).map_err(|error| classified("RK_SNAPSHOT_LOCK", error))?;
        let owner_pid =
            owner.get("pid").and_then(Value::as_u64).and_then(|pid| u32::try_from(pid).ok()).filter(|pid| *pid != 0).ok_or_else(|| coded("RK_SNAPSHOT_LOCK", "snapshot lock requires nonzero pid"))?;
        let owner_identity =
            owner.get("identity").and_then(Value::as_str).filter(|id| !id.is_empty()).ok_or_else(|| coded("RK_SNAPSHOT_LOCK", "snapshot lock requires process birth identity"))?.to_owned();
        let token = owner.get("token").and_then(Value::as_str).filter(|token| !token.trim().is_empty()).ok_or_else(|| coded("RK_SNAPSHOT_LOCK", "snapshot lock requires token"))?.to_owned();
        // Class A verdicts live only under `<gateRoot>/class-a-verdicts`: a verdict anywhere else is not the gate's.
        let verdicts_root = real_path(&Path::new(self.config.broker.gate_root()).join("class-a-verdicts")).map_err(|error| classified("RK_CLASS_A_INVALID", error))?;
        let class_a_path = real_path(Path::new(class_a)).map_err(|error| classified("RK_CLASS_A_INVALID", error))?;
        if !class_a_path.starts_with(&verdicts_root) {
            return Err(coded("RK_CLASS_A_INVALID", "Class A verdict path must be under <gateRoot>/class-a-verdicts"));
        }
        let class_a_bytes = read_bounded(&class_a_path, 4 * 1024 * 1024).map_err(|error| classified("RK_CLASS_A_INVALID", error))?;
        let binding = GateBinding {
            primary,
            snapshot,
            commit: commit.to_owned(),
            tree,
            repo_key: key.to_owned(),
            workspace,
            class_a: class_a_path,
            class_a_sha256: hex::encode(Sha256::digest(&class_a_bytes)),
            output_dir: None,
            state: state_path,
            lock_path,
            owner_pid,
            owner_identity,
            token,
        };
        binding.recheck()?;
        binding.admit_owner()?;
        if agent.shim == "cargo" {
            if let Some(reason) = rustright_policy::command_policy::carried_refusal(&agent.request.argv) {
                return Err(coded("RK_GATE_COMMAND", reason));
            }
            binding.check_paths(&cwd, &agent.request.argv, Some(self.state.paths().workspaces.as_path()))?;
        } else {
            binding.check_paths(&cwd, &[], None)?;
            if let Some((_, spec)) = self.admit_adapter(agent)? {
                super::super::snapshot_paths::check_adapter_snapshot_ancestors(&binding.snapshot).map_err(refused)?;
                rustright_policy::adapter::snapshot_argv_check(
                    &spec,
                    &agent.request.argv,
                    &rustright_policy::adapter::SnapshotArgvRoots { snapshot: &binding.snapshot, output_dir: Some(self.state.paths().workspaces.as_path()), cwd: Some(&cwd) },
                )
                .map_err(refused)?;
            }
        }
        Ok(Some(binding))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn owner_fixture() -> (tempfile::TempDir, GateBinding, Value) {
        let temp = tempfile::tempdir().unwrap();
        let root = std::fs::canonicalize(temp.path()).unwrap();
        let pid = std::process::id();
        let identity = rustright_process::node_identity_token(pid).expect("test process has verifiable birth identity");
        let commit = "a".repeat(40);
        let lock_path = root.join("snapshot.lock");
        let owner = json!({"pid":pid, "identity":identity, "commit":commit, "token":"lock-one"});
        std::fs::write(&lock_path, serde_json::to_vec(&owner).unwrap()).unwrap();
        let mut binding = GateBinding {
            primary: root.clone(),
            snapshot: root.clone(),
            commit,
            tree: "b".repeat(40),
            repo_key: root.file_name().unwrap().to_str().unwrap().into(),
            workspace: ".".into(),
            class_a: root.join("class-a.json"),
            class_a_sha256: String::new(),
            output_dir: None,
            state: root.join("state.json"),
            lock_path,
            owner_pid: pid,
            owner_identity: identity,
            token: "lock-one".into(),
        };
        let state = json!({"schema":"rightkit.snapshot-state/1", "repo":binding.primary, "repoKey":binding.repo_key, "commit":binding.commit, "tree":binding.tree});
        let class_a = json!({"schema":"rightkit.class-a-verdict/1", "commit":binding.commit, "tree":binding.tree, "repoKey":binding.repo_key, "workspace":binding.workspace, "status":"pass", "scans":[{"id":"scan","status":"pass"}]});
        std::fs::write(&binding.state, serde_json::to_vec(&state).unwrap()).unwrap();
        std::fs::write(&binding.class_a, serde_json::to_vec(&class_a).unwrap()).unwrap();
        binding.class_a_sha256 = hex::encode(Sha256::digest(std::fs::read(&binding.class_a).unwrap()));
        (temp, binding, owner)
    }

    #[test]
    fn snapshot_state_and_class_a_are_rechecked_before_spawn() {
        let (_temp, binding, _owner) = owner_fixture();
        assert!(binding.recheck().is_ok());
        let good_state = std::fs::read(&binding.state).unwrap();
        let mut state: Value = serde_json::from_slice(&good_state).unwrap();
        state["commit"] = json!("c".repeat(40));
        std::fs::write(&binding.state, serde_json::to_vec(&state).unwrap()).unwrap();
        assert_eq!(binding.recheck().unwrap_err().code.map(|code| code.as_str()), Some("RK_SNAPSHOT_STATE"));
        std::fs::write(&binding.state, good_state).unwrap();
        let mut verdict: Value = serde_json::from_slice(&std::fs::read(&binding.class_a).unwrap()).unwrap();
        verdict["scans"][0]["status"] = json!("fail");
        std::fs::write(&binding.class_a, serde_json::to_vec(&verdict).unwrap()).unwrap();
        assert_eq!(binding.recheck().unwrap_err().code.map(|code| code.as_str()), Some("RK_CLASS_A_INVALID"));
        std::fs::remove_file(&binding.class_a).unwrap();
        assert_eq!(binding.recheck().unwrap_err().code.map(|code| code.as_str()), Some("RK_CLASS_A_INVALID"));
        std::fs::write(&binding.class_a, b"not-json").unwrap();
        assert_eq!(binding.recheck().unwrap_err().code.map(|code| code.as_str()), Some("RK_CLASS_A_INVALID"));
    }

    #[test]
    fn snapshot_lock_rejects_replacement_wrong_commit_and_reused_pid() {
        let (_temp, binding, owner) = owner_fixture();
        assert!(binding.recheck_owner().is_ok());
        for (key, value) in [("token", json!("lock-two")), ("commit", json!("c".repeat(40))), ("identity", json!("other-process")), ("pid", json!(0))] {
            let mut changed = owner.clone();
            changed[key] = value;
            std::fs::write(&binding.lock_path, serde_json::to_vec(&changed).unwrap()).unwrap();
            assert_eq!(binding.recheck_owner().unwrap_err().code.map(|code| code.as_str()), Some("RK_SNAPSHOT_LOCK"), "accepted changed {key}");
        }
        // Matching file fields cannot turn a stale process birth into live ownership.
        let mut stale = binding.clone();
        stale.owner_identity = "stale-birth".into();
        let mut changed = owner;
        changed["identity"] = json!(stale.owner_identity);
        std::fs::write(&binding.lock_path, serde_json::to_vec(&changed).unwrap()).unwrap();
        assert!(stale.recheck_owner().is_err());
        std::fs::remove_file(&binding.lock_path).unwrap();
        assert_eq!(binding.recheck_owner().unwrap_err().code.map(|code| code.as_str()), Some("RK_SNAPSHOT_LOCK"));
    }

    #[test]
    fn owner_holds_gone_or_unknown_maps_to_admission_and_recheck_outcomes() {
        use rustright_process::IdentityTokenState as State;
        let code = |result: RkResult<()>| result.unwrap_err().code.map(|code| code.as_str());
        // The mapping: only a readable difference is gone; unreadable is unknown on Windows and gone elsewhere (unchanged there).
        for windows in [true, false] {
            assert_eq!(owner_liveness(State::Same, windows), OwnerLiveness::Holds);
            assert_eq!(owner_liveness(State::ZoneShifted, windows), OwnerLiveness::Holds);
            assert_eq!(owner_liveness(State::Other, windows), OwnerLiveness::Gone);
        }
        assert_eq!(owner_liveness(State::Unreadable, true), OwnerLiveness::Unknown);
        assert_eq!(owner_liveness(State::Unreadable, false), OwnerLiveness::Gone);
        // Admission accepts only a live owner; an unreadable one is refused with the lock code and a message that does not say exited or reused.
        assert!(owner_admission(OwnerLiveness::Holds).is_ok());
        assert_eq!(code(owner_admission(OwnerLiveness::Gone)), Some("RK_SNAPSHOT_LOCK"));
        let unknown = owner_admission(OwnerLiveness::Unknown).unwrap_err();
        assert_eq!(unknown.code.map(|code| code.as_str()), Some("RK_SNAPSHOT_LOCK"));
        assert!(unknown.message.contains("could not be read"), "{}", unknown.message);
        assert!(!unknown.message.contains("exited") && !unknown.message.contains("reused"), "{}", unknown.message);
        let gone = owner_admission(OwnerLiveness::Gone).unwrap_err();
        assert!(gone.message.contains("exited/reused"), "{}", gone.message);
        // Monitoring cancels a job only on proof the owner is gone.
        assert!(owner_recheck(OwnerLiveness::Holds).is_ok());
        assert!(owner_recheck(OwnerLiveness::Unknown).is_ok());
        assert_eq!(code(owner_recheck(OwnerLiveness::Gone)), Some("RK_SNAPSHOT_LOCK"));
    }

    /// A gate that wrote its lock in local time, and a host whose zone then changed: the running job's owner check still holds.
    #[cfg(target_os = "macos")]
    #[test]
    fn an_owner_recorded_before_a_time_zone_change_is_still_the_owner() {
        let (_temp, binding, owner) = owner_fixture();
        let pid = std::process::id();
        let read_in = |zone: &str| {
            let output = std::process::Command::new("/bin/ps").args(["-o", "lstart=", "-p", &pid.to_string()]).env("LC_ALL", "C").env("LANG", "C").env("TZ", zone).output().unwrap();
            format!("darwin:{pid}:{}", String::from_utf8(output.stdout).unwrap().trim())
        };
        for zone in ["Asia/Kolkata", "Asia/Bangkok", "Pacific/Kiritimati", "Pacific/Pago_Pago"] {
            let mut shifted = binding.clone();
            shifted.owner_identity = read_in(zone);
            let mut body = owner.clone();
            body["identity"] = json!(shifted.owner_identity);
            std::fs::write(&binding.lock_path, serde_json::to_vec(&body).unwrap()).unwrap();
            assert!(shifted.recheck_owner().is_ok(), "an owner recorded in {zone} was taken for another process");
        }
    }

    #[cfg(unix)]
    #[test]
    fn named_admission_path_cannot_follow_a_link() {
        let temp = tempfile::tempdir().unwrap();
        let root = std::fs::canonicalize(temp.path()).unwrap();
        std::fs::create_dir(root.join("real")).unwrap();
        std::os::unix::fs::symlink(root.join("real"), root.join("link")).unwrap();
        assert!(real_path(&root.join("real")).is_ok());
        assert!(real_path(&root.join("link")).is_err());
    }

    #[test]
    fn class_a_requires_exact_schema_bindings_and_unique_passing_scans() {
        let good =
            json!({"schema":"rightkit.class-a-verdict/1", "commit":"abc", "tree":"def", "repoKey":"0123456789abcdef", "workspace":".", "status":"pass", "scans":[{"id":"ownership","status":"pass"}]});
        let passes = |value: &Value| passing_class_a(value, "abc", "def", "0123456789abcdef", ".");
        assert!(passes(&good).is_ok());
        for field in ["schema", "commit", "tree", "repoKey", "workspace", "status"] {
            let mut bad = good.clone();
            bad.as_object_mut().unwrap().remove(field);
            assert!(passes(&bad).is_err(), "accepted absent {field}");
            bad[field] = json!("other");
            assert!(passes(&bad).is_err(), "accepted wrong {field}");
        }
        for workspace in ["", "./", "./crate", "/", "crate", "crate/..", "crate\\.."] {
            let mut bad = good.clone();
            bad["workspace"] = json!(workspace);
            assert!(passes(&bad).is_err(), "accepted workspace {workspace:?} for root");
        }
        let mut nested_workspace = good.clone();
        nested_workspace["workspace"] = json!("crates/example");
        assert!(passing_class_a(&nested_workspace, "abc", "def", "0123456789abcdef", "crates/example").is_ok());
        assert!(passing_class_a(&nested_workspace, "abc", "def", "0123456789abcdef", "crates/other").is_err());
        for scans in [json!([]), json!([{"id":"x","status":"skip"}]), json!([{"id":"x","status":"pass"},{"id":"x","status":"pass"}]), json!([{"id":"x"}]), json!([{"id":"","status":"pass"}])] {
            let mut bad = good.clone();
            bad["scans"] = scans;
            assert!(passes(&bad).is_err());
        }
    }

    #[test]
    fn a_reserialised_passing_verdict_is_refused_as_changed() {
        let (_temp, binding, _owner) = owner_fixture();
        assert!(binding.recheck().is_ok());
        let same: Value = serde_json::from_slice(&std::fs::read(&binding.class_a).unwrap()).unwrap();
        std::fs::write(&binding.class_a, serde_json::to_vec_pretty(&same).unwrap()).unwrap();
        let error = binding.recheck().unwrap_err();
        assert_eq!(error.code.map(|code| code.as_str()), Some("RK_CLASS_A_INVALID"));
        assert!(error.message.contains("changed after admission"), "{}", error.message);
    }

    #[test]
    fn workspace_binding_uses_snapshot_relative_directory() {
        let (_temp, binding, _owner) = owner_fixture();
        let cwd = binding.snapshot.join("crates").join("example");
        std::fs::create_dir_all(&cwd).unwrap();
        assert_eq!(workspace_relative(&binding.snapshot, &binding.snapshot).unwrap(), ".");
        assert_eq!(workspace_relative(&binding.snapshot, &real_path(&cwd).unwrap()).unwrap(), "crates/example");
        assert!(workspace_relative(&binding.snapshot, &binding.snapshot.parent().unwrap().join("outside")).is_err());
    }

    #[test]
    fn verdict_repository_and_workspace_are_rechecked_before_spawn() {
        let (_temp, binding, _owner) = owner_fixture();
        let good: Value = serde_json::from_slice(&std::fs::read(&binding.class_a).unwrap()).unwrap();
        for (field, value) in [("schema", "rightkit.class-a-verdict/2"), ("repoKey", "other-repository"), ("workspace", "crates/other")] {
            let mut changed = good.clone();
            changed[field] = json!(value);
            std::fs::write(&binding.class_a, serde_json::to_vec(&changed).unwrap()).unwrap();
            assert!(binding.recheck().is_err(), "accepted changed verdict {field}");
        }
        std::fs::write(&binding.class_a, serde_json::to_vec(&good).unwrap()).unwrap();
        assert!(binding.recheck().is_ok());
        let mut state: Value = serde_json::from_slice(&std::fs::read(&binding.state).unwrap()).unwrap();
        state["repoKey"] = json!("other-repository");
        std::fs::write(&binding.state, serde_json::to_vec(&state).unwrap()).unwrap();
        assert!(binding.recheck().is_err());
    }

    #[test]
    fn co_held_lock_file_override_validates_filename_location_and_commit() {
        let temp = tempfile::tempdir().unwrap();
        let root = std::fs::canonicalize(temp.path()).unwrap();
        let key = "0123456789abcdef";
        let default_lock = resolve_gate_lock_path(&root, key, None).unwrap();
        assert_eq!(default_lock, root.join(format!("{key}.lock")));

        let co_name = format!("{key}.kind-build.lock");
        let co_path = root.join(&co_name);
        let pid = std::process::id();
        let identity = rustright_process::node_identity_token(pid).unwrap();
        let commit = "a".repeat(40);
        let owner = json!({"pid": pid, "identity": identity, "commit": commit, "token": "kind-build"});
        std::fs::write(&co_path, serde_json::to_vec(&owner).unwrap()).unwrap();

        let resolved = resolve_gate_lock_path(&root, key, Some(&co_name)).unwrap();
        assert_eq!(resolved, real_path(&co_path).unwrap());

        for bad in [
            format!("../{key}.tok.lock"),
            format!("sub/{key}.tok.lock"),
            format!("sub\\{key}.tok.lock"),
            format!("{key}.lock"),
            format!("{key}..lock"),
            format!("{key}.tok.json"),
            "fedcba9876543210.tok.lock".to_owned(),
            format!("{key}.missing.lock"),
        ] {
            let err = resolve_gate_lock_path(&root, key, Some(&bad)).unwrap_err();
            assert_eq!(err.code.map(|c| c.as_str()), Some("RK_SNAPSHOT_LOCK"), "accepted invalid lock override {bad}");
        }

        std::fs::create_dir(root.join(format!("{key}.dir.lock"))).unwrap();
        assert_eq!(resolve_gate_lock_path(&root, key, Some(&format!("{key}.dir.lock"))).unwrap_err().code.map(|c| c.as_str()), Some("RK_SNAPSHOT_LOCK"));

        #[cfg(unix)]
        {
            std::os::unix::fs::symlink(&co_path, root.join(format!("{key}.link.lock"))).unwrap();
            assert_eq!(resolve_gate_lock_path(&root, key, Some(&format!("{key}.link.lock"))).unwrap_err().code.map(|c| c.as_str()), Some("RK_SNAPSHOT_LOCK"));
        }

        // Binding to the resolved co-held lock enforces matching commit against state.json and live owner.
        let mut binding = GateBinding {
            primary: root.clone(),
            snapshot: root.clone(),
            commit: commit.clone(),
            tree: "b".repeat(40),
            repo_key: key.to_owned(),
            workspace: ".".into(),
            class_a: root.join("class-a.json"),
            class_a_sha256: String::new(),
            output_dir: None,
            state: root.join(format!("{key}.state.json")),
            lock_path: resolved,
            owner_pid: pid,
            owner_identity: identity,
            token: "kind-build".into(),
        };
        std::fs::write(&binding.state, serde_json::to_vec(&json!({"schema":"rightkit.snapshot-state/1","repo":binding.primary,"repoKey":key,"commit":commit,"tree":binding.tree})).unwrap()).unwrap();
        std::fs::write(
            &binding.class_a,
            serde_json::to_vec(
                &json!({"schema":"rightkit.class-a-verdict/1","commit":binding.commit,"tree":binding.tree,"repoKey":key,"workspace":".","status":"pass","scans":[{"id":"s","status":"pass"}]}),
            )
            .unwrap(),
        )
        .unwrap();
        binding.class_a_sha256 = hex::encode(Sha256::digest(std::fs::read(&binding.class_a).unwrap()));
        assert!(binding.recheck().is_ok());
        assert!(binding.admit_owner().is_ok());

        // Mismatched commit between co-held lock and state.json is rejected.
        binding.commit = "c".repeat(40);
        assert!(binding.recheck().is_err());
    }
}
