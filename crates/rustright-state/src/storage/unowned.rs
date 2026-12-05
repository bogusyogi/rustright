//! Sanctioned Trash route for a directory under managed storage that no record owns
//! (`--trash-kind unowned`). Legacy caches left by older tools sit in this state: inside the
//! managed root, no `.rightkit-run.json`, not reachable by retention, and refused by every
//! other route.
//!
//! The rule is deliberately narrow. The path must be strictly inside the managed root, outside
//! every subtree the broker or retention owns, carry no owner record of its own, be referenced by
//! no workspace state, pin, running job or lease, and be
//! older than the minimum age. Structural refusals are errors (the request is wrong); state
//! refusals are `skipped` rows with a typed reason (the request may be right later). The move
//! itself is the same same-volume Trash as every other prune, and apply re-checks everything
//! immediately before moving.

use super::run::{different_owner, mtime_of};
use super::trash::TrashReceipt;
use super::{err, inside, io_at, no_symlink_path, resolve, Ctx};
use rustright_core::RkResult;
use serde::Serialize;
use serde_json::Value;
use std::fs;
use std::path::{Component, Path, PathBuf};

/// Directories of the former remote worker below `state`. Remote ownership is gone, so these are unowned
/// leftovers like any other, although `state` itself stays a protected root.
const REMOTE_LEFTOVERS: &[&str] = &["remote-requests", "remote-slots", "remote-replicas"];
/// Top-level names under the managed root that other components own outright.
const PROTECTED_ROOTS: &[&str] = &["build-control", "rightkit-build-control", "state", "logs", "receipts", "agent-bin", "agent-policy"];
/// Top-level containers whose children are managed elsewhere (retention, temp sweep).
const CONTAINERS: &[&str] = &["runs", "artifacts", "tmp"];
/// Containers whose first level is an app root that retention owns.
const APP_ROOT_CONTAINERS: &[&str] = &["runs", "artifacts"];
/// Files whose presence means a record owns the directory.
const OWNER_RECORDS: &[&str] = &[".rightkit-run.json", ".rightkit-app.json", ".rightkit-artifact.json", ".retention-lock"];

#[derive(Debug, Clone, Copy)]
pub struct UnownedTrashRequest<'a> {
    pub path: &'a Path,
    pub managed_root: &'a Path,
    /// The broker's data root when it is not the managed root (the managed-roots migration moved the broker's build directory out of the storage root).
    /// Its workspace states and leases are read for references as well. `None` on a single-root host.
    pub data_root: Option<&'a Path>,
    pub apply: bool,
    pub min_age_ms: f64,
}

#[derive(Debug, Clone, Serialize)]
pub struct UnownedTrash {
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

/// Typed refusal: the stable code goes first so callers and logs can match on it.
fn refuse(code: &str, detail: impl std::fmt::Display) -> rustright_core::RkError {
    err(format!("unowned Trash refused ({code}): {detail}"))
}

/// Structural checks on the path alone. Pure: no filesystem access, so every rule is testable
/// with synthetic paths on any platform. `path` and `managed` must already be resolved.
pub fn check_unowned_location(path: &Path, managed: &Path) -> RkResult<()> {
    if path == managed || !inside(path, managed) {
        return Err(refuse("outside-managed-root", path.display()));
    }
    let relative = path.strip_prefix(managed).map_err(|_| refuse("outside-managed-root", path.display()))?;
    let names: Vec<String> = relative
        .components()
        .filter_map(|c| match c {
            Component::Normal(name) => Some(name.to_string_lossy().to_ascii_lowercase()),
            _ => None,
        })
        .collect();
    let Some(first) = names.first() else {
        return Err(refuse("outside-managed-root", path.display()));
    };
    let remote_leftover = first == "state" && names.get(1).is_some_and(|second| REMOTE_LEFTOVERS.contains(&second.as_str()));
    if PROTECTED_ROOTS.contains(&first.as_str()) && !remote_leftover {
        return Err(refuse("protected-subtree", format!("{} is owned by the broker", first)));
    }
    if names.len() == 1 && CONTAINERS.contains(&first.as_str()) {
        return Err(refuse("managed-container", format!("{first} is a managed container, select a directory inside it")));
    }
    if names.len() == 2 && APP_ROOT_CONTAINERS.contains(&first.as_str()) {
        return Err(refuse("managed-app-root", format!("{} is an app root under retention", path.display())));
    }
    let last = names.last().map(String::as_str).unwrap_or("");
    if last.starts_with(".retention-lock") || last.starts_with(".pruning-") {
        return Err(refuse("operation-in-flight", path.display()));
    }
    Ok(())
}

/// Lowercased, forward-slash form used to compare paths found in records.
fn normalize(text: &str) -> String {
    let mut out = text.replace('\\', "/").to_ascii_lowercase();
    if let Some(stripped) = out.strip_prefix("//?/") {
        out = stripped.to_string();
    }
    while out.len() > 1 && out.ends_with('/') {
        out.pop();
    }
    out
}

/// True when `haystack` mentions `needle` as a whole path (or a path beneath it), or `needle`
/// lies beneath a path that `haystack` names exactly. Both are already normalized. A haystack
/// that is the managed root or one of its ancestors never counts as an enclosing path, or every
/// candidate would look referenced.
fn mentions_path(haystack: &str, needle: &str, managed: &str) -> bool {
    if needle.is_empty() || haystack.is_empty() {
        return false;
    }
    let beneath_managed = haystack.len() > managed.len() && haystack.starts_with(managed) && haystack.as_bytes()[managed.len()] == b'/';
    if beneath_managed && needle.len() > haystack.len() && needle.starts_with(haystack) && needle.as_bytes()[haystack.len()] == b'/' {
        return true;
    }
    let name_char = |c: char| c.is_alphanumeric() || matches!(c, '-' | '_' | '.');
    let mut from = 0;
    while let Some(found) = haystack[from..].find(needle) {
        let start = from + found;
        let end = start + needle.len();
        let starts_clean = !haystack[..start].chars().next_back().is_some_and(name_char);
        let ends_clean = !haystack[end..].chars().next().is_some_and(name_char);
        if starts_clean && ends_clean {
            return true;
        }
        from = start + needle.chars().next().map_or(1, char::len_utf8);
        if from >= haystack.len() {
            break;
        }
    }
    false
}

fn strings_of(value: &Value, out: &mut Vec<String>) {
    match value {
        Value::String(text) => out.push(normalize(text)),
        Value::Array(items) => items.iter().for_each(|item| strings_of(item, out)),
        Value::Object(map) => map.values().for_each(|item| strings_of(item, out)),
        _ => {}
    }
}

fn mentioned(value: &Value, needle: &str, managed: &str) -> bool {
    let mut strings = Vec::new();
    strings_of(value, &mut strings);
    strings.iter().any(|text| mentions_path(text, needle, managed))
}

fn read_record(path: &Path) -> Result<Value, &'static str> {
    let meta = fs::metadata(path).map_err(|_| "unreadable-reference-record")?;
    if meta.len() > 8 * 1024 * 1024 {
        return Err("unreadable-reference-record");
    }
    let bytes = fs::read(path).map_err(|_| "unreadable-reference-record")?;
    serde_json::from_slice(&bytes).map_err(|_| "unreadable-reference-record")
}

fn json_files(dir: &Path) -> Result<Vec<PathBuf>, &'static str> {
    match fs::read_dir(dir) {
        Ok(iter) => {
            let mut out = Vec::new();
            for entry in iter {
                let entry = entry.map_err(|_| "unreadable-reference-record")?;
                let path = entry.path();
                if path.extension().is_some_and(|e| e == "json") && entry.file_type().is_ok_and(|t| t.is_file()) {
                    out.push(path);
                }
            }
            Ok(out)
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(Vec::new()),
        Err(_) => Err("unreadable-reference-record"),
    }
}

/// Finds the first record that still refers to `path`. `Ok(Some(reason))` is a typed refusal.
/// Any record that cannot be read refuses too: a reference that cannot be ruled out is one.
///
/// The workspace states and leases it reads live in the broker's build directory. That is `<managed>/build-control` on a single-root host, and
/// `<data_root>/build-control` once the broker's data left the storage root (the managed-roots migration), so both are read when they differ.
pub fn find_reference(path: &Path, managed: &Path, data_root: Option<&Path>) -> Result<Option<&'static str>, &'static str> {
    let mut controls = vec![rustright_core::layout::build_dir(managed)];
    if let Some(data_root) = data_root {
        let extra = rustright_core::layout::build_dir(data_root);
        if !controls.contains(&extra) {
            controls.push(extra);
        }
    }
    for control in &controls {
        if let Some(reason) = find_reference_under(path, managed, control)? {
            return Ok(Some(reason));
        }
    }
    Ok(None)
}

/// [`find_reference`] against one build directory.
fn find_reference_under(path: &Path, managed: &Path, control: &Path) -> Result<Option<&'static str>, &'static str> {
    let needle = normalize(&path.to_string_lossy());
    let managed_norm = normalize(&managed.to_string_lossy());

    // Workspace states: identity (root), state (active writer / resident = running job, pins).
    let ws_root = control.join("ws");
    match fs::read_dir(&ws_root) {
        Ok(workspaces) => {
            for workspace in workspaces {
                let workspace = workspace.map_err(|_| "unreadable-reference-record")?;
                if !workspace.file_type().is_ok_and(|t| t.is_dir()) {
                    continue;
                }
                let dir = workspace.path();
                for name in ["identity.json", "adoption.json"] {
                    let file = dir.join(name);
                    if file.exists() && mentioned(&read_record(&file)?, &needle, &managed_norm) {
                        return Ok(Some("referenced-by-workspace-state"));
                    }
                }
                let state_file = dir.join("state.json");
                if state_file.exists() {
                    let state = read_record(&state_file)?;
                    if let Some(map) = state.as_object() {
                        for (key, value) in map {
                            if !mentioned(value, &needle, &managed_norm) {
                                continue;
                            }
                            return Ok(Some(match key.as_str() {
                                "active" | "residents" => "referenced-by-running-job",
                                "pins" => "referenced-by-pin",
                                _ => "referenced-by-workspace-state",
                            }));
                        }
                    }
                }
            }
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(_) => return Err("unreadable-reference-record"),
    }

    // Broker active jobs (leases).
    for file in json_files(&control.join("global").join("active"))? {
        if mentioned(&read_record(&file)?, &needle, &managed_norm) {
            return Ok(Some("referenced-by-lease"));
        }
    }
    Ok(None)
}

/// Bytes and the newest modification time anywhere beneath `path`. Symlinks are not followed.
fn scan_tree(path: &Path) -> RkResult<(u64, f64)> {
    let meta = fs::symlink_metadata(path).map_err(|e| io_at(path, e))?;
    let mut newest = mtime_of(path)?;
    if meta.file_type().is_symlink() || !meta.is_dir() {
        return Ok((if meta.is_file() { meta.len() } else { 0 }, newest));
    }
    let mut bytes = 0u64;
    for entry in fs::read_dir(path).map_err(|e| io_at(path, e))? {
        let child = entry.map_err(|e| io_at(path, e))?.path();
        match scan_tree(&child) {
            Ok((child_bytes, child_newest)) => {
                bytes += child_bytes;
                newest = newest.max(child_newest);
            }
            // A child that vanished mid-scan (a build still writing) contributes nothing.
            Err(_) if fs::symlink_metadata(&child).is_err() => {}
            Err(error) => return Err(error),
        }
    }
    Ok((bytes, newest))
}

/// One full inspection. `Ok(None)` means the directory may be moved.
fn inspect(ctx: &Ctx, path: &Path, managed: &Path, data_root: Option<&Path>, min_age_ms: f64) -> RkResult<Option<&'static str>> {
    let stat = fs::symlink_metadata(path).map_err(|e| io_at(path, e))?;
    if stat.file_type().is_symlink() || !stat.is_dir() {
        return Err(refuse("not-a-directory", path.display()));
    }
    if different_owner(ctx, &stat) {
        return Ok(Some("different-owner"));
    }
    for name in OWNER_RECORDS {
        if fs::symlink_metadata(path.join(name)).is_ok() {
            return Err(refuse("owner-record-present", format!("{} has {name}; use --trash-kind run or managed retention", path.display())));
        }
    }
    match find_reference(path, managed, data_root) {
        Ok(Some(reason)) => return Ok(Some(reason)),
        Ok(None) => {}
        Err(reason) => return Ok(Some(reason)),
    }
    let (_, newest) = scan_tree(path)?;
    if ctx.now - newest < min_age_ms {
        return Ok(Some("younger-than-minimum"));
    }
    Ok(None)
}

/// `--trash-kind unowned`: see the module comment. Dry run reports; apply re-inspects and moves.
pub fn trash_unowned(ctx: &Ctx, req: &UnownedTrashRequest, move_fn: &dyn Fn(&Path, bool) -> RkResult<TrashReceipt>) -> RkResult<UnownedTrash> {
    if !req.min_age_ms.is_finite() || req.min_age_ms < 0.0 {
        return Err(err("invalid run minimum age"));
    }
    let managed = resolve(req.managed_root)?;
    let path = no_symlink_path(req.path)?;
    check_unowned_location(&path, &managed)?;
    let skipped = |reason: &'static str| UnownedTrash { source: path.clone(), kind: "unowned", applied: false, skipped: Some(true), reason, destination: None, action: None, bytes: None };
    if let Some(reason) = inspect(ctx, &path, &managed, req.data_root, req.min_age_ms)? {
        return Ok(skipped(reason));
    }
    let (bytes, _) = scan_tree(&path)?;
    if req.apply {
        match inspect(ctx, &path, &managed, req.data_root, req.min_age_ms)? {
            None => {}
            Some(reason) => return Err(err(format!("unowned Trash changed ({reason}): {}", path.display()))),
        }
    }
    let receipt = move_fn(&path, req.apply)?;
    Ok(UnownedTrash {
        source: receipt.source,
        kind: "unowned",
        applied: receipt.applied,
        skipped: None,
        reason: "unowned-managed-directory",
        destination: Some(receipt.destination),
        action: Some(receipt.action),
        bytes: Some(bytes),
    })
}
