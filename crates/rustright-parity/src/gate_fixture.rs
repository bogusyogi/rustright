//! Lab-only gate inputs for existing real-broker scenarios.
//! These fixture verdicts exercise broker admission; they do not claim gate scans ran.
use crate::lab::write_atomic;
use rustright_core::{RkError, RkResult};
use rustright_protocol::ManagedAgentRequest;
use serde_json::json;
use sha2::{Digest, Sha256};
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::{Mutex, OnceLock};

pub(crate) fn bind(root: &Path, request: &mut ManagedAgentRequest) -> RkResult<()> {
    static PREPARE: OnceLock<Mutex<()>> = OnceLock::new();
    let _guard = PREPARE.get_or_init(|| Mutex::new(())).lock().map_err(|_| RkError::new("fixture admission lock poisoned"))?;
    let cwd = std::fs::canonicalize(&request.request.workspace).map_err(io)?;
    let snapshots = root.join("snapshots");
    std::fs::create_dir_all(&snapshots).map_err(io)?;
    let snapshots = std::fs::canonicalize(snapshots).map_err(io)?;
    // Reset scenarios construct their own independent owner & intentionally broken proofs.
    if cwd.starts_with(&snapshots) {
        return Ok(());
    }
    let primary = std::fs::canonicalize(git(&cwd, &["rev-parse", "--show-toplevel"])?).map_err(io)?;
    let workspace = cwd.strip_prefix(&primary).map_err(io)?.to_string_lossy().replace('\\', "/");
    let workspace = if workspace.is_empty() { ".".to_owned() } else { workspace };
    if !git(&primary, &["status", "--porcelain", "--untracked-files=no"])?.is_empty() {
        return Err(RkError::new("fixture primary has uncommitted changes; refusing to change scenario source intent"));
    }
    let commit = git(&primary, &["rev-parse", "HEAD"])?;
    let tree = git(&primary, &["rev-parse", "HEAD^{tree}"])?;
    let repo_key = hex::encode(Sha256::digest(primary.to_string_lossy().as_bytes()))[..16].to_owned();
    let snapshot = snapshots.join(&repo_key);
    let state = snapshots.join(format!("{repo_key}.state.json"));
    if !state.exists() {
        std::fs::create_dir_all(&snapshot).map_err(io)?;
        let mut archive = command("git").current_dir(&primary).args(["archive", "--format=tar", &commit]).stdout(Stdio::piped()).spawn().map_err(io)?;
        let status = command("tar")
            .args(["-xf", "-", "-C"])
            .arg(rustright_core::strip_verbatim_prefix(&snapshot.to_string_lossy()))
            .stdin(archive.stdout.take().ok_or_else(|| RkError::new("fixture archive has no stdout"))?)
            .status()
            .map_err(io)?;
        if !status.success() || !archive.wait().map_err(io)?.success() {
            return Err(RkError::new("fixture snapshot export failed"));
        }
        save(&state, &json!({"schema":"rightkit.snapshot-state/1", "repo":primary,"repoKey":repo_key,"commit":commit,"tree":tree}))?;
        let pid = std::process::id();
        let identity = rustright_process::node_identity_token(pid).ok_or_else(|| RkError::new("fixture gate owner identity unavailable"))?;
        save(&snapshots.join(format!("{repo_key}.lock")), &json!({"pid":pid,"identity":identity,"commit":commit,"token":uuid::Uuid::new_v4().to_string()}))?;
    } else {
        let value: serde_json::Value = serde_json::from_slice(&std::fs::read(&state).map_err(io)?).map_err(io)?;
        if value["commit"] != commit || value["tree"] != tree {
            return Err(RkError::new("fixture primary changed while snapshot owner is live"));
        }
    }
    // One immutable proof per workspace so concurrent different-workspace jobs never overwrite a binding.
    let proof_key = hex::encode(Sha256::digest(workspace.as_bytes()));
    let class_a = snapshots.join(format!("{repo_key}.{proof_key}.class-a.json"));
    if !class_a.exists() {
        save(
            &class_a,
            &json!({"schema":"rightkit.class-a-verdict/1","repoKey":repo_key,"commit":commit,"tree":tree,"workspace":workspace,"status":"pass","scans":[{"id":"parity-admission-fixture","status":"pass"}]}),
        )?;
    }
    request.request.workspace = if workspace == "." { snapshot } else { snapshot.join(&workspace) }.to_string_lossy().into_owned();
    request.gate_commit = Some(commit);
    request.class_a = Some(class_a.to_string_lossy().into_owned());
    Ok(())
}
fn save(path: &Path, value: &serde_json::Value) -> RkResult<()> {
    write_atomic(path, &serde_json::to_vec(value).map_err(io)?)
}
fn io(error: impl std::fmt::Display) -> RkError {
    RkError::new(error.to_string())
}
fn command(program: &str) -> Command {
    #[allow(unused_mut)]
    let mut command = Command::new(program);
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        command.creation_flags(0x0800_0000);
    }
    command.env_remove("GIT_DIR").env_remove("GIT_WORK_TREE").env_remove("GIT_INDEX_FILE").env_remove("GIT_CONFIG_COUNT").env_remove("GIT_OBJECT_DIRECTORY");
    command
}
fn git(root: &Path, args: &[&str]) -> RkResult<String> {
    let output = command("git").current_dir(root).args(args).output().map_err(io)?;
    if !output.status.success() {
        return Err(RkError::new(format!("fixture git failed: {}", String::from_utf8_lossy(&output.stderr))));
    }
    Ok(String::from_utf8_lossy(&output.stdout).trim().into())
}
