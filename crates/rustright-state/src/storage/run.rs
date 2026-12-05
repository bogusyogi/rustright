//! Managed run lifecycle and explicit run Trash.

use super::trash::TrashReceipt;
use super::{
    entries, err, inside, io_at, measure_tree, no_symlink_path, owner_alive, pid_alive, read_value, resolve, retention_plan, safe_key, unique_suffix, valid_meta, with_storage_lock, Ctx, Kind, Policy,
};
use rustright_core::RkResult;
use serde::Serialize;
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::fs;
use std::io::{ErrorKind, Write};
use std::path::{Path, PathBuf};

fn non_null(value: Option<&Value>) -> Option<&Value> {
    value.filter(|v| !v.is_null())
}

fn qa_base(ctx: &Ctx) -> PathBuf {
    if cfg!(target_os = "macos") {
        PathBuf::from("/private/tmp").join("rightkit-qa")
    } else {
        ctx.temp_dir.join("rightkit-qa")
    }
}

/// Legacy QA temp root check: a direct child of `<managed>/tmp/rightkit-qa` whose
/// basename matches `^[A-Za-z0-9][A-Za-z0-9._-]*-[A-Za-z0-9][A-Za-z0-9._-]*$`.
pub fn is_legacy_qa_temp_root(path: &Path, managed_root: &Path) -> bool {
    let Ok(resolved) = resolve(path) else { return false };
    let Ok(managed) = resolve(managed_root) else { return false };
    let Some(parent) = resolved.parent() else { return false };
    if parent != managed.join("tmp").join("rightkit-qa") {
        return false;
    }
    let Some(name) = resolved.file_name().and_then(|n| n.to_str()) else { return false };
    let set = |c: char| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-');
    let bytes: Vec<char> = name.chars().collect();
    let first_alnum = bytes.first().is_some_and(|c| c.is_ascii_alphanumeric());
    first_alnum && name.chars().all(set) && bytes.iter().enumerate().any(|(i, c)| *c == '-' && bytes.get(i + 1).is_some_and(|n| n.is_ascii_alphanumeric()))
}

/// Legacy QA owner check. `Some(reason)` means "not safe to move"; `Err` is an
/// unreadable owner, which callers map to `unreadable-owner`.
fn legacy_qa_owner(ctx: &Ctx, path: &Path) -> RkResult<Option<&'static str>> {
    let binding_path = path.join(".rightkit-app.json");
    if binding_path.exists() {
        let binding = read_value(&no_symlink_path(&binding_path)?)?;
        let (Some(run_root), Some(app), Some(run_id)) = (binding.get("runRoot").and_then(Value::as_str), binding.get("app").and_then(Value::as_str), binding.get("runId").and_then(Value::as_str))
        else {
            return Ok(Some("unknown-lock-owner"));
        };
        let run_root = no_symlink_path(Path::new(run_root))?;
        let meta = read_value(&no_symlink_path(&run_root.join(".rightkit-run.json"))?)?;
        let real_path = fs::canonicalize(path).map_err(|e| io_at(path, e))?;
        let app_root_matches = meta.get("appRoot").and_then(Value::as_str).map(PathBuf::from).as_deref() == Some(real_path.as_path());
        if !valid_meta(&meta, Kind::Runs, app, run_id) || !app_root_matches {
            return Ok(Some("unknown-lock-owner"));
        }
        if owner_alive(ctx, &meta) {
            return Ok(Some("live-owner-or-lock"));
        }
    }
    for entry in entries(path)? {
        let name = entry.file_name().to_string_lossy().into_owned();
        let child = path.join(&name);
        let file_type = entry.file_type().map_err(|e| io_at(&child, e))?;
        if file_type.is_symlink() {
            return Ok(Some("symlink-or-unknown-owner"));
        }
        if file_type.is_dir() {
            let lock_named = name.to_ascii_lowercase().ends_with("lock");
            if lock_named && !entries(&child)?.iter().any(|e| e.file_name() == "owner.json") {
                return Ok(Some("unknown-lock-owner"));
            }
            if let Some(reason) = legacy_qa_owner(ctx, &child)? {
                return Ok(Some(reason));
            }
        } else {
            let lower = name.to_ascii_lowercase();
            let owner_like = ["owner", "service", "pid", "lock"].iter().any(|k| lower.contains(k));
            if owner_like || name == ".rightkit-run.json" {
                let text = fs::read_to_string(&child).map_err(|e| io_at(&child, e))?;
                // JSON first; otherwise a bare decimal pid; otherwise unknown.
                let owner: Option<Value> = serde_json::from_str(&text).ok().or_else(|| {
                    let trimmed = text.trim();
                    (!trimmed.is_empty() && trimmed.bytes().all(|b| b.is_ascii_digit())).then(|| trimmed.parse::<u64>().ok().map(|n| json!(n))).flatten()
                });
                let pid = match &owner {
                    Some(Value::Number(n)) => n.as_f64(),
                    Some(value) => non_null(value.get("ownerPid")).or_else(|| non_null(value.get("pid"))).or_else(|| non_null(value.get("processId"))).and_then(Value::as_f64),
                    None => None,
                };
                let Some(pid) = pid.filter(|p| p.fract() == 0.0 && *p >= 0.0) else {
                    return Ok(Some("unknown-lock-owner"));
                };
                let lease = owner.as_ref().and_then(|v| v.get("leaseUntil")).and_then(Value::as_f64);
                // The owner file is written after its process starts, so its mtime bounds a recycled PID.
                let written_at = mtime_of(&child).ok().filter(|t| *t > 0.0);
                if pid_alive(ctx, pid as u64, written_at) || lease.is_some_and(|l| l > ctx.now) {
                    return Ok(Some("live-owner-or-lock"));
                }
            }
        }
    }
    Ok(None)
}

/// QA app root removal: removes a registered QA companion home only when its
/// binding points back at this run, and only when it sits under the QA temp area.
pub(crate) fn remove_qa_app_root(ctx: &Ctx, run_root: &Path, meta: &Value) -> RkResult<()> {
    let Some(app_root) = meta.get("appRoot") else { return Ok(()) };
    let Some(app_root) = app_root.as_str() else {
        return Err(err("invalid QA app temp root"));
    };
    let home = no_symlink_path(Path::new(app_root))?;
    let stat = match fs::symlink_metadata(&home) {
        Ok(stat) => stat,
        Err(e) if e.kind() == ErrorKind::NotFound => return Ok(()),
        Err(e) => return Err(io_at(&home, e)),
    };
    let mut temp = fs::canonicalize(&ctx.temp_dir).map_err(|e| io_at(&ctx.temp_dir, e))?;
    if cfg!(target_os = "macos") && !inside(&temp, Path::new("/private/tmp")) && !inside(&temp, Path::new("/private/var/folders")) {
        temp = PathBuf::from("/private/tmp");
    }
    let parent = home.parent().map(Path::to_path_buf).unwrap_or_default();
    let candidate_temp = parent.parent().map(Path::to_path_buf).unwrap_or_default();
    let mac_allowed = cfg!(target_os = "macos")
        && (candidate_temp == Path::new("/private/tmp") || (inside(&candidate_temp, Path::new("/private/var/folders")) && candidate_temp.file_name().is_some_and(|n| n == "T")));
    let allowed_temp = candidate_temp == temp || mac_allowed;
    let base_ok = parent.file_name().is_some_and(|n| n == "rightkit-qa");
    if !base_ok || !allowed_temp || !stat.is_dir() {
        return Err(err("invalid QA app temp root"));
    }
    let binding = read_value(&home.join(".rightkit-app.json"))?;
    let run_root_real = fs::canonicalize(run_root).map_err(|e| io_at(run_root, e))?;
    let binding_run_root = binding.get("runRoot").and_then(Value::as_str).map(PathBuf::from);
    let matches = binding_run_root.as_deref() == Some(run_root_real.as_path()) && binding.get("app") == meta.get("app") && binding.get("runId") == meta.get("runId");
    if !matches {
        return Err(err("QA app temp ownership mismatch"));
    }
    fs::remove_dir_all(&home).map_err(|e| io_at(&home, e))
}

/// Result of [`trash_run`]. Skipped rows carry `skipped: true` and a reason; moved
/// rows carry the Trash receipt fields and the measured byte count.
#[derive(Debug, Clone, Serialize)]
pub struct RunTrash {
    pub source: PathBuf,
    pub kind: &'static str,
    pub applied: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub skipped: Option<bool>,
    pub reason: &'static str,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub destination: Option<PathBuf>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub action: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub bytes: Option<u64>,
}

pub struct RunTrashRequest<'a> {
    pub path: &'a Path,
    pub managed_root: &'a Path,
    pub apply: bool,
    pub min_age_ms: f64,
}

pub(crate) fn mtime_of(path: &Path) -> RkResult<f64> {
    let meta = fs::symlink_metadata(path).map_err(|e| io_at(path, e))?;
    Ok(meta.modified().ok().and_then(|t| t.duration_since(std::time::UNIX_EPOCH).ok()).map(|d| d.as_millis() as f64).unwrap_or(0.0))
}

/// Owner uid mismatch. Only checked when the caller supplied a uid; Windows has no
/// uid in this model.
pub(crate) fn different_owner(ctx: &Ctx, meta: &fs::Metadata) -> bool {
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        ctx.uid.is_some_and(|uid| meta.uid() != uid)
    }
    #[cfg(not(unix))]
    {
        let _ = (ctx, meta);
        false
    }
}

/// Run trashing: explicit app cache runs, legacy QA runs, or marked completed
/// runs only. Owner checks run before and again immediately before the move.
pub fn trash_run(ctx: &Ctx, req: &RunTrashRequest, move_fn: &dyn Fn(&Path, bool) -> RkResult<TrashReceipt>) -> RkResult<RunTrash> {
    if !req.min_age_ms.is_finite() || req.min_age_ms < 0.0 {
        return Err(err("invalid run minimum age"));
    }
    let path = no_symlink_path(req.path)?;
    let marker_path = path.join(".rightkit-run.json");
    let marked = marker_path.exists();
    let parent_name = path.parent().and_then(Path::file_name).map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
    let cache_run = parent_name == ".cache" || parent_name == ".audit";
    let legacy_run = parent_name == "rightkit-qa" || is_legacy_qa_temp_root(&path, req.managed_root);
    if !marked && !cache_run && !legacy_run {
        return Err(err("run Trash requires an app cache run, legacy QA run, or completed run marker"));
    }

    let check = || -> RkResult<Option<&'static str>> {
        let stat = fs::symlink_metadata(&path).map_err(|e| io_at(&path, e))?;
        if !stat.is_dir() || stat.file_type().is_symlink() {
            return Ok(Some("symlink-or-not-directory"));
        }
        if different_owner(ctx, &stat) {
            return Ok(Some("different-owner"));
        }
        let mut completed_at = 0.0;
        if marked {
            let meta = read_value(&no_symlink_path(&marker_path)?)?;
            let app = meta.get("app").and_then(Value::as_str).unwrap_or("").to_string();
            let key = path.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
            let completed = meta.get("completedAt").and_then(Value::as_f64).filter(|t| t.is_finite() && *t > 0.0);
            if meta.get("app").and_then(Value::as_str).is_none() || !valid_meta(&meta, Kind::Runs, &app, &key) || completed.is_none() {
                return Ok(Some("incomplete-or-invalid-run"));
            }
            completed_at = completed.unwrap_or(0.0);
            if owner_alive(ctx, &meta) {
                return Ok(Some("live-owner-or-lock"));
            }
            if meta.get("appRoot").is_some() {
                return Ok(Some("registered-companion-use-managed-retention"));
            }
        }
        if let Some(owner) = legacy_qa_owner(ctx, &path)? {
            return Ok(Some(owner));
        }
        let newest = mtime_of(&path)?.max(completed_at);
        if ctx.now - newest < req.min_age_ms {
            return Ok(Some("younger-than-minimum"));
        }
        Ok(None)
    };
    let inspect = || check().unwrap_or(Some("unreadable-owner"));

    if let Some(reason) = inspect() {
        return Ok(RunTrash { source: path, kind: "run", applied: false, skipped: Some(true), reason, destination: None, action: None, bytes: None });
    }
    let bytes = measure_tree(&path, &mut None)?;
    if req.apply && inspect().is_some() {
        return Err(err(format!("run Trash owner changed: {}", path.display())));
    }
    let receipt = move_fn(&path, req.apply)?;
    Ok(RunTrash {
        source: receipt.source,
        kind: "run",
        applied: receipt.applied,
        skipped: None,
        reason: "completed-app-run",
        destination: Some(receipt.destination),
        action: Some(receipt.action),
        bytes: Some(bytes),
    })
}

#[derive(Debug, Clone, Serialize)]
pub struct LegacyQaRemove {
    pub path: PathBuf,
    pub bytes: u64,
    pub reason: &'static str,
}

#[derive(Debug, Clone, Serialize)]
pub struct LegacyQaSkip {
    pub path: PathBuf,
    pub reason: &'static str,
}

#[derive(Debug, Clone, Serialize)]
pub struct LegacyQaReport {
    pub root: PathBuf,
    pub remove: Vec<LegacyQaRemove>,
    pub skipped: Vec<LegacyQaSkip>,
    pub moves: Vec<TrashReceipt>,
}

/// Legacy QA temp prune: unmarked legacy QA roots under `<managed>/tmp/rightkit-qa`.
pub fn prune_legacy_qa_temp(ctx: &Ctx, managed_root: &Path, apply: bool, min_age_ms: f64, move_fn: &dyn Fn(&Path, bool) -> RkResult<TrashReceipt>) -> RkResult<LegacyQaReport> {
    if !min_age_ms.is_finite() || min_age_ms < 0.0 {
        return Err(err("invalid run minimum age"));
    }
    let parent = no_symlink_path(&managed_root.join("tmp").join("rightkit-qa"))?;
    let mut report = LegacyQaReport { root: parent.clone(), remove: vec![], skipped: vec![], moves: vec![] };
    for entry in entries(&parent)? {
        let path = parent.join(entry.file_name());
        if !is_legacy_qa_temp_root(&path, managed_root) {
            continue;
        }
        let is_dir = entry.file_type().map(|t| t.is_dir() && !t.is_symlink()).unwrap_or(false);
        if !is_dir {
            report.skipped.push(LegacyQaSkip { path, reason: "symlink-or-not-directory" });
            continue;
        }
        no_symlink_path(&path)?;
        let check = || -> RkResult<Option<&'static str>> {
            let stat = fs::symlink_metadata(&path).map_err(|e| io_at(&path, e))?;
            if !stat.is_dir() || stat.file_type().is_symlink() {
                return Ok(Some("symlink-or-not-directory"));
            }
            if ctx.now - mtime_of(&path)? < min_age_ms {
                return Ok(Some("younger-than-minimum"));
            }
            if different_owner(ctx, &stat) {
                return Ok(Some("different-owner"));
            }
            legacy_qa_owner(ctx, &path)
        };
        match check() {
            Err(_) => {
                report.skipped.push(LegacyQaSkip { path, reason: "unreadable-owner" });
                continue;
            }
            Ok(Some(reason)) => {
                report.skipped.push(LegacyQaSkip { path, reason });
                continue;
            }
            Ok(None) => {}
        }
        let bytes = measure_tree(&path, &mut None)?;
        report.remove.push(LegacyQaRemove { path: path.clone(), bytes, reason: "legacy-qa-temp" });
        if apply && check()?.is_some() {
            return Err(err(format!("legacy QA temp owner changed: {}", path.display())));
        }
        report.moves.push(move_fn(&path, apply)?);
    }
    Ok(report)
}

/// Receipt for a managed run started by [`start_storage_run`].
#[derive(Debug, Clone)]
pub struct StorageRun {
    pub root: PathBuf,
    pub env: BTreeMap<String, String>,
    marker: PathBuf,
    pub app_root: PathBuf,
}

impl StorageRun {
    /// Finish: records completion and releases the owner lease. Marker is
    /// replaced atomically via a unique temp file.
    pub fn finish(&self, ctx: &Ctx) -> RkResult<()> {
        no_symlink_path(&self.root)?;
        let mut current = read_value(&self.marker)?;
        if let Some(object) = current.as_object_mut() {
            object.insert("ownerPid".into(), json!(0));
            object.insert("leaseUntil".into(), json!(0));
            object.insert("completedAt".into(), json!(ctx.now as u64));
        }
        rustright_core::fs::atomic_write_private(&self.marker, current.to_string().as_bytes()).map_err(|e| io_at(&self.marker, e))
    }
}

pub struct StartRun<'a> {
    pub managed_root: &'a Path,
    pub app: &'a str,
    /// Defaults to `<now>-<unique>`.
    pub run_id: Option<&'a str>,
    pub retention: Policy,
}

/// Start a storage run. Prunes under the creation lock, creates a run root with
/// an owner marker, and a short-path QA companion home for Unix sockets.
pub fn start_storage_run(ctx: &Ctx, req: &StartRun) -> RkResult<StorageRun> {
    safe_key(req.app)?;
    let generated;
    let run_id = match req.run_id {
        Some(id) => id,
        None => {
            generated = format!("{}-{}", ctx.now as u64, unique_suffix());
            &generated
        }
    };
    safe_key(run_id)?;
    let lock_parent = req.managed_root.join("runs").join(req.app);
    with_storage_lock(ctx, &lock_parent, || {
        let plan = retention_plan(ctx, req.managed_root, req.app, Kind::Runs, &req.retention)?;
        if plan.over_cap_bytes > 0 {
            return Err(err(format!("managed run budget blocked by protected or unknown data: {} bytes over cap", plan.over_cap_bytes)));
        }
        for row in &plan.remove {
            remove_qa_app_root(ctx, &row.path, &row.meta)?;
            let tomb = plan.root.join(format!(".pruning-{}", unique_suffix()));
            fs::rename(&row.path, &tomb).map_err(|e| io_at(&row.path, e))?;
            fs::remove_dir_all(&tomb).map_err(|e| io_at(&tomb, e))?;
        }

        let root = req.managed_root.join("runs").join(req.app).join(run_id);
        fs::create_dir(&root).map_err(|e| io_at(&root, e))?;
        let marker = root.join(".rightkit-run.json");
        let mut meta = json!({
            "schemaVersion": 1,
            "app": req.app,
            "runId": run_id,
            "createdAt": ctx.now as u64,
            "ownerPid": std::process::id(),
            "leaseUntil": 0,
        });
        write_new(&marker, &meta.to_string())?;
        for dir in ["scratch", "captures", "evidence", "DerivedData"] {
            fs::create_dir(root.join(dir)).map_err(|e| io_at(&root.join(dir), e))?;
        }

        let parent = qa_base(ctx);
        no_symlink_path(&parent)?;
        fs::create_dir_all(&parent).map_err(|e| io_at(&parent, e))?;
        let home = create_unique_dir(&parent, &req.app.chars().take(16).collect::<String>())?;
        let setup = (|| -> RkResult<()> {
            let real_root = fs::canonicalize(&root).map_err(|e| io_at(&root, e))?;
            let binding = json!({ "runRoot": real_root, "app": req.app, "runId": run_id });
            write_new(&home.join(".rightkit-app.json"), &binding.to_string())?;
            for dir in ["tmp", "evidence", "captures"] {
                fs::create_dir(home.join(dir)).map_err(|e| io_at(&home.join(dir), e))?;
            }
            meta["appRoot"] = json!(home);
            rustright_core::fs::atomic_write_private(&marker, meta.to_string().as_bytes()).map_err(|e| io_at(&marker, e))
        })();
        if let Err(error) = setup {
            let _ = fs::remove_dir_all(&home);
            return Err(error);
        }

        let temp = home.join("tmp");
        let mut env = BTreeMap::new();
        env.insert("RUSTRIGHT_RUN_ROOT".into(), root.display().to_string());
        env.insert("RUSTRIGHT_QA_RUN_ID".into(), run_id.to_string());
        env.insert("RUSTRIGHT_QA_EVIDENCE_DIR".into(), root.join("evidence").display().to_string());
        // legacy RightKit spelling: removed by task L-1 (kept for RightKit's QA harness)
        env.insert("RIGHTKIT_RUN_ROOT".into(), root.display().to_string());
        // legacy RightKit spelling: removed by task L-1 (kept for RightKit's QA harness)
        env.insert("RIGHTKIT_QA_RUN_ID".into(), run_id.to_string());
        // legacy RightKit spelling: removed by task L-1 (kept for RightKit's QA harness)
        env.insert("RIGHTKIT_QA_EVIDENCE_DIR".into(), root.join("evidence").display().to_string());
        for key in ["TMPDIR", "TMP", "TEMP"] {
            env.insert(key.into(), temp.display().to_string());
        }
        Ok(StorageRun { root, env, marker, app_root: home })
    })
}

fn write_new(path: &Path, text: &str) -> RkResult<()> {
    let mut file = fs::OpenOptions::new().write(true).create_new(true).open(path).map_err(|e| io_at(path, e))?;
    file.write_all(text.as_bytes()).map_err(|e| io_at(path, e))
}

fn create_unique_dir(parent: &Path, prefix: &str) -> RkResult<PathBuf> {
    for _ in 0..16 {
        let candidate = parent.join(format!("{prefix}-{}", unique_suffix()));
        match fs::create_dir(&candidate) {
            Ok(()) => return Ok(candidate),
            Err(e) if e.kind() == ErrorKind::AlreadyExists => continue,
            Err(e) => return Err(io_at(&candidate, e)),
        }
    }
    Err(err(format!("could not create a unique directory under {}", parent.display())))
}
