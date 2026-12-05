//! The internal-drive write guard (Orthic-Labs/rustright#93 step 1): agents never write to the system volume.
//! Before spawn the broker resolves the job's effective write locations and refuses the job when one is on the
//! system volume. Read-only toolchain paths (`RUSTUP_HOME`, toolchain binaries) are not write locations.

use rustright_core::{ErrorCode, RkError};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

pub(super) const RK_INTERNAL_DRIVE_REFUSED: &str = "RK_INTERNAL_DRIVE_REFUSED";

/// Environment variables that name a directory the job (or a tool it runs) writes to.
pub(super) const WRITE_KEYS: &[&str] = &[
    "TMPDIR",
    "TMP",
    "TEMP",
    "CARGO_TARGET_DIR",
    "CARGO_BUILD_TARGET_DIR",
    "CARGO_HOME",
    "SCCACHE_DIR",
    "npm_config_cache",
    "PNPM_STORE_DIR",
    "PIP_CACHE_DIR",
    "HF_HOME",
    "XDG_CACHE_HOME",
    "UV_CACHE_DIR",
    "NUGET_PACKAGES",
    // The broker's zig cache for cross-target checks.
    "ZIG_GLOBAL_CACHE_DIR",
    "ZIG_LOCAL_CACHE_DIR",
    // Forwarded to a test's own storage and QA evidence (rustright#116).
    "RUSTRIGHT_MANAGED_ROOT",
    "RUSTRIGHT_QA_EVIDENCE",
    // The earlier `RIGHTKIT_*` spellings of the two variables above; both are write locations.
    "RIGHTKIT_MANAGED_ROOT",
    "RIGHTKIT_QA_EVIDENCE",
];

/// The write locations from the effective environment and the broker-selected compiler output directory.
pub(super) fn write_locations(environment: &BTreeMap<String, String>, output_directory: Option<String>) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    for key in WRITE_KEYS {
        if let Some((_, value)) = environment.iter().find(|(name, value)| name.eq_ignore_ascii_case(key) && !value.is_empty()) {
            out.insert((*key).to_owned(), value.clone());
        }
    }
    if let Some(directory) = output_directory {
        out.insert("OUTPUT_DIR".to_owned(), directory);
    }
    out
}

/// Broker-owned write locations judged before storage/cache preparation writes to them: selected output,
/// generation layout (root/target/temp) & checkout. Final pre-spawn check re-judges with effective env.
pub(super) fn early_write_locations(output_directory: Option<String>, layout: Option<(&Path, &Path, &Path)>, workspace_root: Option<&str>) -> BTreeMap<String, String> {
    let mut out = write_locations(&BTreeMap::new(), output_directory);
    if let Some((root, target, temp)) = layout {
        out.insert("WORKSPACE_LAYOUT_ROOT".to_owned(), root.to_string_lossy().into_owned());
        out.insert("WORKSPACE_TARGET".to_owned(), target.to_string_lossy().into_owned());
        out.insert("WORKSPACE_TEMP".to_owned(), temp.to_string_lossy().into_owned());
    }
    if let Some(root) = workspace_root {
        out.insert("WORKSPACE".to_owned(), root.to_owned());
    }
    out
}

/// State roots judged before workspace resolution provisions under them (identity/state writes, generation
/// target/temp creation): state base, workspaces dir, per-job temp, temp root & checkout.
pub(super) fn pre_resolve_write_locations(base: &Path, workspaces: &Path, job_temp: &Path, temporary: &Path, workspace_root: Option<&str>) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    out.insert("BROKER_STATE_BASE".to_owned(), base.to_string_lossy().into_owned());
    out.insert("BROKER_WORKSPACES".to_owned(), workspaces.to_string_lossy().into_owned());
    out.insert("BROKER_JOB_TEMP".to_owned(), job_temp.to_string_lossy().into_owned());
    out.insert("BROKER_TEMP".to_owned(), temporary.to_string_lossy().into_owned());
    if let Some(root) = workspace_root {
        out.insert("WORKSPACE".to_owned(), root.to_owned());
    }
    out
}

/// Refuses the first location `on_system_volume` reports as being on the system volume.
pub(super) fn refuse_system_volume(locations: &BTreeMap<String, String>, on_system_volume: &dyn Fn(&Path) -> bool) -> Result<(), RkError> {
    for (variable, path) in locations {
        if on_system_volume(Path::new(path)) {
            return Err(RkError::coded(
                ErrorCode::new(RK_INTERNAL_DRIVE_REFUSED),
                format!("{RK_INTERNAL_DRIVE_REFUSED}: {variable}={path} is on the system volume; agents never write to the internal drive (a lab host may set buildRules.allowInternalDriveWrites)"),
            ));
        }
    }
    Ok(())
}

/// Ancestor lookup helpers for volume judgment, including dangling-link handling.
fn nearest_lexisting(path: &Path) -> Option<&Path> {
    path.ancestors().find(|candidate| !candidate.as_os_str().is_empty() && std::fs::symlink_metadata(candidate).is_ok())
}

fn resolved_link_target(link: &Path, target: &Path, suffix: &Path) -> PathBuf {
    let base = if target.is_absolute() { target.to_path_buf() } else { link.parent().map_or_else(|| target.to_path_buf(), |parent| parent.join(target)) };
    base.join(suffix)
}

/// Resolve dangling symlink ancestors so a link to a not-yet-created system-volume path is judged by its
/// destination, not by the external directory that happens to contain the link itself.
fn resolve_dangling_links(path: &Path) -> PathBuf {
    let mut resolved = path.to_path_buf();
    for _ in 0..8 {
        let Some(existing) = nearest_lexisting(&resolved).map(Path::to_path_buf) else { break };
        let Ok(metadata) = std::fs::symlink_metadata(&existing) else { break };
        if !metadata.file_type().is_symlink() || std::fs::metadata(&existing).is_ok() {
            break;
        }
        let Ok(target) = std::fs::read_link(&existing) else { break };
        let suffix = resolved.strip_prefix(&existing).unwrap_or_else(|_| Path::new("")).to_path_buf();
        resolved = resolved_link_target(&existing, &target, &suffix);
    }
    resolved
}

fn nearest_existing(path: &Path) -> Option<&Path> {
    path.ancestors().find(|candidate| !candidate.as_os_str().is_empty() && candidate.exists())
}

/// Whether `path` (or its nearest existing ancestor) is on the system volume of this host.
#[cfg(unix)]
pub(super) fn on_system_volume(path: &Path) -> bool {
    use std::os::unix::fs::MetadataExt;
    let resolved = resolve_dangling_links(path);
    let path = &resolved;
    let Some(existing) = nearest_existing(path) else { return false };
    let Ok(device) = std::fs::metadata(existing).map(|m| m.dev()) else { return false };
    // On macOS `/` is the sealed system volume and user data lives on `/System/Volumes/Data`: both are internal.
    ["/", "/System/Volumes/Data"].iter().filter_map(|root| std::fs::metadata(root).ok()).any(|m| m.dev() == device)
}

/// Whether `path` (or its nearest existing ancestor) is on `%SystemDrive%` (normally `C:`) after canonicalisation.
#[cfg(windows)]
pub(super) fn on_system_volume(path: &Path) -> bool {
    use std::path::{Component, Prefix};
    let resolved = resolve_dangling_links(path);
    let path = &resolved;
    let Some(existing) = nearest_existing(path) else { return false };
    let Ok(real) = std::fs::canonicalize(existing) else { return false };
    let drive = match real.components().next() {
        Some(Component::Prefix(prefix)) => match prefix.kind() {
            Prefix::Disk(letter) | Prefix::VerbatimDisk(letter) => Some(letter.to_ascii_uppercase()),
            _ => None,
        },
        _ => None,
    };
    let system = std::env::var("SystemDrive").ok().and_then(|value| value.bytes().next()).map_or(b'C', |letter| letter.to_ascii_uppercase());
    drive == Some(system)
}

#[cfg(not(any(unix, windows)))]
pub(super) fn on_system_volume(_path: &Path) -> bool {
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn early_refusal_covers_layout_temp_before_cache_preparation() {
        let internal_temp = Path::new("internal-temp");
        let root = Path::new("external-root");
        let target = Path::new("external-target");
        let locations = early_write_locations(None, Some((root, target, internal_temp)), Some("external-checkout"));
        let error = refuse_system_volume(&locations, &|path| path == internal_temp).unwrap_err();
        assert_eq!(error.code, Some(ErrorCode::new(RK_INTERNAL_DRIVE_REFUSED)));
        assert!(error.message.contains("WORKSPACE_TEMP=internal-temp"), "{}", error.message);
    }

    #[test]
    fn pre_resolve_refusal_covers_state_base_before_provisioning() {
        let internal_base = Path::new("internal-base");
        let locations = pre_resolve_write_locations(internal_base, Path::new("external-ws"), Path::new("external-jt"), Path::new("external-tmp"), Some("external-checkout"));
        let error = refuse_system_volume(&locations, &|path| path == internal_base).unwrap_err();
        assert_eq!(error.code, Some(ErrorCode::new(RK_INTERNAL_DRIVE_REFUSED)));
        assert!(error.message.contains("BROKER_STATE_BASE=internal-base"), "{}", error.message);
    }

    #[test]
    fn dangling_link_targets_keep_their_destination_and_suffix() {
        let link = Path::new("external").join("output");
        assert_eq!(resolved_link_target(&link, Path::new("system-target"), Path::new("child")), Path::new("external").join("system-target").join("child"));
        let absolute = if cfg!(windows) { Path::new(r"C:\Windows\probe") } else { Path::new("/probe") };
        assert_eq!(resolved_link_target(&link, absolute, Path::new("")), absolute.to_path_buf());
    }

    #[test]
    fn refuses_a_broker_selected_output_on_the_system_volume() {
        let internal = Path::new("internal-output");
        let environment = BTreeMap::from([("CARGO_TARGET_DIR".to_owned(), "external-target".to_owned())]);
        let locations = write_locations(&environment, Some(internal.to_string_lossy().into_owned()));
        let error = refuse_system_volume(&locations, &|path| path == internal).unwrap_err();

        assert_eq!(error.code, Some(ErrorCode::new(RK_INTERNAL_DRIVE_REFUSED)));
        assert!(error.message.contains("OUTPUT_DIR=internal-output"), "{}", error.message);
    }
}
