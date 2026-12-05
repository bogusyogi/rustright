//! Uninstall: removes the managed service definition and RightKit-owned agent shims, and
//! keeps data roots unless explicitly asked to remove them. Architecture section 16 lists
//! uninstall as a delivery gate ("define removal for the qualified service model, shim/PATH
//! restoration and retained generations"); this module is that definition.
//!
//! What it does, in order:
//! 1. Refuses while the drain fence shows in-flight requests (the caller proves this).
//! 2. Stops and removes the service, the broker watchdogs first: `launchctl disable/bootout` and removing the plist on
//!    macOS; `schtasks /End` and `/Delete` on Windows (the watchdog's launcher, task XML and cooldown record go with it). Both of the host's alternating
//!    broker entries (interface item 22: `dev.rustright.broker` and `.b`, `RustRightBroker` and `RustRightBrokerB`) go, each with its watchdog,
//!    whichever one is live. Removing the LaunchAgent also removes the
//!    PATH it carried, which is how the broker's environment is restored. Shell profiles are
//!    never written by RustRight tooling, so there is nothing to revert there.
//! 3. Removes only shims that carry the RightKit marker. Foreign files in the shim directory stay.
//! 4. Removes data only with `--remove-data`: the managed `rightkit-build-control` tree, the
//!    receipts directory, and the control root. Retained runtimes and caches are kept otherwise.
//!
//! Every effect goes through the injected runner, and every path is an explicit argument.

use crate::bootstrap::{LEGACY_SHIM_MARKER, SHIM_MANIFEST, SHIM_MARKER};
use crate::fsutil::remove_tree_with_retry;
use crate::runner::{run_ok, CommandRunner};
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use std::fs;
use std::path::{Path, PathBuf};

/// What uninstall will do, computed without side effects.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UninstallPlan {
    pub platform: Platform,
    /// Commands that stop and remove the service, in order.
    pub service_commands: Vec<Vec<String>>,
    /// Files removed outright: the plist or launcher and task XML.
    pub definition_files: Vec<PathBuf>,
    /// Shims carrying the RightKit marker.
    pub owned_shims: Vec<PathBuf>,
    /// Directories removed only with `--remove-data`.
    pub data_paths: Vec<PathBuf>,
    pub remove_data: bool,
}

/// Inputs to [`plan_uninstall`].
#[derive(Debug, Clone)]
pub struct UninstallInput<'a> {
    pub platform: Platform,
    pub control_root: &'a Path,
    pub data_root: &'a Path,
    pub home: &'a Path,
    pub label: &'a str,
    pub uid: Option<u32>,
    pub plist: &'a Path,
    pub task_name: &'a str,
    pub agent_bin: &'a Path,
    pub remove_data: bool,
    /// Whether the drain proofs showed no in-flight requests. Uninstall refuses otherwise.
    pub drained: bool,
}

/// Builds the uninstall plan. Refuses when not drained, or when `--remove-data` would
/// reach `$HOME`, the filesystem root, or an ancestor of `$HOME`.
pub fn plan_uninstall(input: &UninstallInput<'_>) -> RkResult<UninstallPlan> {
    if !input.drained {
        return Err(RkError::new("uninstall refused while requests are in flight; wait for them to finish"));
    }
    // A host has two broker entries that alternate between cutovers (interface item 22), and either may be the live one or hold a finishing old broker.
    // Both go, each with its own watchdog. Every watchdog goes before any broker, so none can restart a broker this uninstall is stopping.
    let pair = crate::entries::EntryPair::new(input.platform, if input.platform == Platform::Windows { input.task_name } else { input.label });
    let entries = [pair.first(), pair.second()];
    let service_commands = if input.platform == Platform::Windows {
        let mut commands = Vec::new();
        for entry in entries {
            let watchdog_task = crate::task::watchdog_task_name(entry);
            commands.push(vec!["schtasks".into(), "/End".into(), "/TN".into(), watchdog_task.clone()]);
            commands.push(vec!["schtasks".into(), "/Delete".into(), "/TN".into(), watchdog_task, "/F".into()]);
        }
        for entry in entries {
            commands.push(vec!["schtasks".into(), "/End".into(), "/TN".into(), entry.into()]);
            commands.push(vec!["schtasks".into(), "/Delete".into(), "/TN".into(), entry.into(), "/F".into()]);
        }
        commands
    } else {
        let domain = input.uid.map_or_else(|| "system".to_owned(), |uid| format!("gui/{uid}"));
        let mut commands = Vec::new();
        for entry in entries {
            let watchdog_label = crate::launchd::watchdog_label(entry);
            let watchdog_plist = crate::launchd::watchdog_plist_path(&entry_plist(input, entry), &watchdog_label);
            commands.push(vec!["launchctl".into(), "disable".into(), format!("{domain}/{watchdog_label}")]);
            commands.push(vec!["launchctl".into(), "bootout".into(), domain.clone(), watchdog_plist.to_string_lossy().into_owned()]);
        }
        for entry in entries {
            commands.push(vec!["launchctl".into(), "disable".into(), format!("{domain}/{entry}")]);
            commands.push(vec!["launchctl".into(), "bootout".into(), domain.clone(), entry_plist(input, entry).to_string_lossy().into_owned()]);
        }
        commands
    };
    let mut definition_files: Vec<PathBuf> = Vec::new();
    for entry in entries {
        let plist = entry_plist(input, entry);
        definition_files.push(plist.clone());
        definition_files.push(crate::launchd::watchdog_plist_path(&plist, &crate::launchd::watchdog_label(entry)));
    }
    if input.platform == Platform::Windows {
        definition_files = vec![
            input.control_root.join(crate::task::LAUNCHER_FILE),
            input.control_root.join(crate::task::TASK_XML_FILE),
            input.control_root.join(crate::watchdog::WATCHDOG_LAUNCHER_FILE),
            input.control_root.join(crate::watchdog::WATCHDOG_TASK_XML_FILE),
            input.control_root.join(crate::watchdog::WATCHDOG_STATE_FILE),
        ];
    } else {
        definition_files.push(input.control_root.join(crate::watchdog::WATCHDOG_STATE_FILE));
    }
    let owned_shims = owned_shims(input.agent_bin)?;
    let data_paths = if input.remove_data {
        guard_data_paths(input.home, &[input.control_root, input.data_root])?;
        let mut paths = vec![rustright_core::layout::build_dir(input.data_root), input.data_root.join("receipts")];
        paths.push(input.control_root.to_path_buf());
        paths.sort();
        paths.dedup();
        paths
    } else {
        Vec::new()
    };
    Ok(UninstallPlan { platform: input.platform, service_commands, definition_files, owned_shims, data_paths, remove_data: input.remove_data })
}

/// The LaunchAgent plist of `entry`: the plist the request names when that is this entry's, else the one beside it.
fn entry_plist(input: &UninstallInput<'_>, entry: &str) -> PathBuf {
    if entry == input.label {
        input.plist.to_path_buf()
    } else {
        crate::entries::plist_for(input.plist, entry)
    }
}

/// Refuses data removal that would touch the home directory, the filesystem root, or an ancestor of home.
fn guard_data_paths(home: &Path, roots: &[&Path]) -> RkResult<()> {
    for root in roots {
        if root.parent().is_none() || home.starts_with(root) {
            return Err(RkError::new(format!("--remove-data refuses to remove {}", root.display())));
        }
    }
    Ok(())
}

/// Shim files in `agent_bin` that carry the RightKit marker. Foreign files are not listed.
pub fn owned_shims(agent_bin: &Path) -> RkResult<Vec<PathBuf>> {
    let entries = match fs::read_dir(agent_bin) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(error) => return Err(RkError::new(error.to_string())),
    };
    let mut owned = Vec::new();
    for entry in entries {
        let path = entry.map_err(|error| RkError::new(error.to_string()))?.path();
        if !path.is_file() || path.file_name().is_some_and(|name| name == SHIM_MANIFEST) {
            continue;
        }
        let bytes = fs::read(&path).map_err(|error| RkError::new(error.to_string()))?;
        let head = String::from_utf8_lossy(&bytes[..bytes.len().min(1024)]);
        if head.contains(SHIM_MARKER) || head.contains(LEGACY_SHIM_MARKER) {
            owned.push(path);
        }
    }
    // The ownership manifest names every installed link, including Windows `.exe` copies that
    // carry no text marker. Only a manifest with the RightKit marker is believed.
    let manifest = agent_bin.join(SHIM_MANIFEST);
    if let Ok(text) = fs::read_to_string(&manifest) {
        if let Ok(value) = serde_json::from_str::<serde_json::Value>(text.trim_start_matches('\u{feff}')) {
            if value.get("marker").and_then(serde_json::Value::as_str).is_some_and(|marker| marker == SHIM_MARKER || marker == LEGACY_SHIM_MARKER) {
                for name in value.get("links").and_then(serde_json::Value::as_array).into_iter().flatten().filter_map(serde_json::Value::as_str) {
                    let path = agent_bin.join(name);
                    if !name.contains(['/', '\\']) && path.is_file() && !owned.contains(&path) {
                        owned.push(path);
                    }
                }
                owned.push(manifest);
            }
        }
    }
    owned.sort();
    Ok(owned)
}

/// Executes the plan. Service commands run through the runner. Files and data are removed directly.
pub fn apply_uninstall(plan: &UninstallPlan, runner: &dyn CommandRunner) -> RkResult<()> {
    for command in &plan.service_commands {
        let (program, args) = command.split_first().ok_or_else(|| RkError::new("empty service command"))?;
        let args: Vec<&str> = args.iter().map(String::as_str).collect();
        // A service that is not loaded makes these commands fail; that is the desired end state.
        let _ = run_ok(runner, program, &args);
    }
    for path in &plan.definition_files {
        remove_if_present(path)?;
    }
    for shim in &plan.owned_shims {
        remove_if_present(shim)?;
    }
    for path in &plan.data_paths {
        if path.symlink_metadata().is_ok() {
            remove_tree_with_retry(path, plan.platform)?;
        }
    }
    Ok(())
}

fn remove_if_present(path: &Path) -> RkResult<()> {
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(RkError::new(error.to_string())),
    }
}
