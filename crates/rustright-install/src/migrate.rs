//! Control-plane migration: rebases a legacy config onto split roots and copies control state
//! to the internal control root. Port of `control-migration.mjs`. Dry-run by default; `apply`
//! refuses to overwrite anything. Node counterpart fb28cca8 ("safe Mac control-plane cutover").
//!
//! This produces the LEGACY layout (`runtime-current` -> `runtime-<digest>`, the Node runtime copied
//! across). The first cutover after it moves the host to the fixed `runtime/` layout (the link target
//! becomes `runtime.previous`; see `selection.rs`), so a migrated host is never left on a link.

use crate::fsutil::{copy_tree, create_symlink};
use crate::launchd::{render_plist, LABEL};
use crate::selection::snapshot_selection;
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use serde_json::Value;
use std::fs;
use std::path::{Component, Path, PathBuf};

/// Top-level entries of the legacy root that belong to the control plane.
pub const CONTROL_ENTRIES: &[&str] = &["config.json", "state.db", "state.db-wal", "state.db-shm", "agent-policy", "ownership-install", "signing-agent", "state", "logs"];

fn within(root: &Path, path: &Path) -> bool {
    path.starts_with(root)
}

/// Rebases every absolute path in `config` that sat under the legacy root or its control
/// root: control entries move under `control_root`, bulk data under `data_root`. The node
/// path is dropped (Node: the plist owns it now). Node `relocateControlConfig`.
pub fn relocate_control_config(config: &Value, control_root: &Path, data_root: &Path) -> RkResult<Value> {
    let old_root = PathBuf::from(config["broker"]["externalRoot"]["path"].as_str().ok_or_else(|| RkError::new("broker.externalRoot.path is required"))?);
    let old_control = config["broker"]["controlRoot"].as_str().map(PathBuf::from);
    let rebase = |text: &str| -> String {
        let path = Path::new(text);
        if !path.is_absolute() {
            return text.to_owned();
        }
        if let Some(old_control) = old_control.as_ref().filter(|c| **c != old_root && within(c, path)) {
            return control_root.join(path.strip_prefix(old_control).unwrap_or(path)).to_string_lossy().into_owned();
        }
        if !within(&old_root, path) {
            return text.to_owned();
        }
        let tail = path.strip_prefix(&old_root).unwrap_or(path);
        let first = tail.components().next().map(|c| c.as_os_str().to_string_lossy().into_owned()).unwrap_or_default();
        let control = first.starts_with("runtime-")
            || matches!(first.as_str(), "agent-policy" | "ownership-install" | "signing-agent" | "state" | "logs" | "broker.sock" | "config.json")
            || first.starts_with("state.db");
        let base = if control { control_root } else { data_root };
        base.join(tail).to_string_lossy().into_owned()
    };
    let mut next = rebase_value(config, &rebase);
    if let Some(object) = next.as_object_mut() {
        object.remove("nodePath");
    }
    let state_root = old_control.clone().unwrap_or_else(|| old_root.clone());
    let state_file = PathBuf::from(config["broker"]["stateFile"].as_str().unwrap_or_default());
    if !within(&state_root, &state_file) {
        return Err(RkError::new("stateFile must be contained by prior control root"));
    }
    next["broker"]["controlRoot"] = Value::String(control_root.to_string_lossy().into_owned());
    next["broker"]["externalRoot"]["path"] = Value::String(data_root.to_string_lossy().into_owned());
    next["broker"]["stateFile"] = Value::String(control_root.join(state_file.strip_prefix(&state_root).unwrap_or(&state_file)).to_string_lossy().into_owned());
    let fence = config["broker"]["activationFencePath"].as_str().map(PathBuf::from);
    next["broker"]["activationFencePath"] = Value::String(match fence.filter(|f| within(&state_root, f)) {
        Some(fence) => control_root.join(fence.strip_prefix(&state_root).unwrap_or(&fence)).to_string_lossy().into_owned(),
        None => control_root.join("state").join("runtime-activation.json").to_string_lossy().into_owned(),
    });
    next["unixSocket"] = Value::String(control_root.join("broker.sock").to_string_lossy().into_owned());
    Ok(next)
}

fn rebase_value(value: &Value, rebase: &dyn Fn(&str) -> String) -> Value {
    match value {
        Value::String(text) => Value::String(rebase(text)),
        Value::Array(items) => Value::Array(items.iter().map(|item| rebase_value(item, rebase)).collect()),
        Value::Object(map) => Value::Object(map.iter().map(|(key, item)| (key.clone(), rebase_value(item, rebase))).collect()),
        other => other.clone(),
    }
}

/// Creates the legacy compatibility symlinks `broker.sock` and `runtime-current` under `data_root`.
/// Refuses if either path is an existing non-symlink, checking both before changing either. Node `ensureLegacyControlLinks`.
pub fn ensure_legacy_control_links(control_root: &Path, data_root: &Path, apply: bool) -> RkResult<Vec<(PathBuf, PathBuf)>> {
    if control_root == data_root {
        return Ok(Vec::new());
    }
    let links: Vec<(PathBuf, PathBuf)> = ["broker.sock", "runtime-current"].iter().map(|name| (data_root.join(name), control_root.join(name))).collect();
    for (path, _) in &links {
        match path.symlink_metadata() {
            Ok(metadata) if !metadata.file_type().is_symlink() => {
                return Err(RkError::new(format!("legacy compatibility path must be a symlink: {}", path.display())));
            }
            _ => {}
        }
    }
    if apply {
        for (path, target) in &links {
            // A Windows directory link is removed with remove_dir, which remove_link handles.
            let _ = crate::fsutil::remove_link(path);
            create_symlink(target, path).map_err(|error| RkError::new(error.to_string()))?;
        }
    }
    Ok(links)
}

/// Inputs to [`migrate_control_plane`].
#[derive(Debug, Clone)]
pub struct MigrationInput<'a> {
    pub old_root: &'a Path,
    pub control_root: &'a Path,
    pub data_root: &'a Path,
    pub home: &'a Path,
    pub node_path: Option<&'a str>,
    pub apply: bool,
}

/// The result of a migration: what would be or was copied, and the plist to install.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MigrationPlan {
    pub dry_run: bool,
    pub copies: Vec<PathBuf>,
    pub runtime_current: String,
    pub config: Value,
    pub plist: String,
}

/// Copies control state from the legacy root into the internal control root, rebasing the
/// config and re-pointing `runtime-current`. Dry-run unless `apply`. Refuses to merge into an
/// existing destination. Node `migrateControlPlane`.
pub fn migrate_control_plane(input: &MigrationInput<'_>) -> RkResult<MigrationPlan> {
    if input.control_root.starts_with(input.old_root) || input.old_root.starts_with(input.control_root) {
        return Err(RkError::new("control root must be separate from legacy root"));
    }
    let config_path = input.old_root.join("config.json");
    let bytes = fs::read(&config_path).map_err(|error| RkError::new(error.to_string()))?;
    let config: Value = serde_json::from_str(String::from_utf8_lossy(&bytes).trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("invalid legacy config: {error}")))?;
    let next = relocate_control_config(&config, input.control_root, input.data_root)?;
    let current = fs::canonicalize(input.old_root.join("runtime-current")).map_err(|error| RkError::new(error.to_string()))?;
    // Compare canonical forms: on Windows canonicalize yields a verbatim `\\?\` path that a
    // plain `old_root` never prefixes.
    let canonical_old = fs::canonicalize(input.old_root).map_err(|error| RkError::new(error.to_string()))?;
    let runtime_name = current.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
    if !current.starts_with(&canonical_old) || !runtime_name.starts_with("runtime-") || !current.is_dir() {
        return Err(RkError::new("runtime-current must select a runtime directory below legacy root"));
    }
    let mut copies = vec![current.clone()];
    for name in CONTROL_ENTRIES {
        let path = input.old_root.join(name);
        match path.symlink_metadata() {
            Ok(metadata) if metadata.file_type().is_symlink() => {
                return Err(RkError::new(format!("control entry must not be a symlink: {name}")));
            }
            Ok(_) if *name != "signing-agent" => copies.push(path),
            _ => {}
        }
    }
    // The service must name the executable inside the signed bundle when the selected runtime holds one:
    // macOS keys the data-volume consent to the bundle, and a bundle runtime has no bare broker beside it.
    let bundled = current.join(crate::runtime::BROKER_BUNDLE_DIR).is_dir();
    let plist_broker = crate::runtime::legacy_broker_path(input.control_root, Platform::Darwin, bundled);
    let node_hint = input.node_path.unwrap_or("");
    let _ = node_hint;
    let plist = render_plist(LABEL, &plist_broker.to_string_lossy(), &input.control_root.join("config.json").to_string_lossy(), "/usr/bin:/bin:/usr/sbin:/sbin");
    if input.apply {
        for name in CONTROL_ENTRIES.iter().chain(std::iter::once(&"runtime-current")) {
            if input.control_root.join(name).symlink_metadata().is_ok() {
                return Err(RkError::new(format!("migration destination already exists: {}", input.control_root.join(name).display())));
            }
        }
        fs::create_dir_all(input.control_root).map_err(|error| RkError::new(error.to_string()))?;
        for path in copies.iter().filter(|p| p.file_name().is_none_or(|n| n != "config.json")) {
            if path.starts_with(&current) || path == &current {
                let destination = input.control_root.join(&runtime_name);
                copy_tree(path, &destination)?;
            } else {
                let name = path.file_name().unwrap_or_default();
                copy_tree(path, &input.control_root.join(name))?;
            }
        }
        let mut json = serde_json::to_string_pretty(&next).map_err(|error| RkError::new(error.to_string()))?;
        json.push('\n');
        fs::write(input.control_root.join("config.json"), json).map_err(|error| RkError::new(error.to_string()))?;
        create_symlink(Path::new(&runtime_name), input.control_root.join("runtime-current")).map_err(|error| RkError::new(error.to_string()))?;
        snapshot_selection(input.control_root, &input.control_root.join("config.json"), Some(&bytes), Platform::Darwin)?;
        ensure_legacy_control_links(input.control_root, input.data_root, true)?;
    }
    let _ = input.home;
    Ok(MigrationPlan { dry_run: !input.apply, copies, runtime_current: runtime_name, config: next, plist })
}

/// True when a path has a component `..`. Used to reject traversal in migration inputs.
pub fn has_parent_component(path: &Path) -> bool {
    path.components().any(|c| matches!(c, Component::ParentDir))
}
