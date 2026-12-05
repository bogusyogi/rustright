//! Agent shims at the cutover boundary. The Node shims exec `runtime-current/build-control-clients/...`,
//! which the Rust runtime does not contain, so the Rust shims are written at the cutover. They name
//! the fixed `<runtime_root>/runtime/` directly on every platform: no link, and no path that changes
//! between versions, so a shim written once stays correct (Adrian, 2026-10-17: no new id, no new folder). The plan comes from `rustright_cli::install::plan_shim_install`; this module reads the
//! directory, applies the plan, and lists every file the rollback must be able to restore.
//!
//! Ownership: only names the previous ownership manifest lists are replaced or removed. A foreign
//! file under a shim name makes the plan fail before anything is stopped.

use crate::fsutil::write_atomic;
use crate::runtime::LIVE_DIR;
use rustright_cli::install::{plan_shim_install, ShimInstallRequest, ShimPlan, ShimWrite, INSTALL_MANIFEST, INSTALL_MARKER, LEGACY_INSTALL_MARKER};
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};

/// A computed shim install for one agent directory.
#[derive(Debug, Clone)]
pub struct ShimSet {
    pub directory: PathBuf,
    pub plan: ShimPlan,
    /// The `rustright` entry (and any RustRight tool shim already there), written into a second agent directory: the data
    /// root's `agent-bin`, which is the PATH entry other tools share (`right-ctl` lives there). Only these names are ever
    /// written or replaced there, and only over a RustRight shim. The one thing removed is a retired `rightkit` forwarder
    /// (#91) that carries the install marker; everything else in that directory is left alone.
    pub client_entries: Option<ClientEntries>,
}

/// The client entries to write into a second agent directory (see [`ShimSet::client_entries`]).
#[derive(Debug, Clone)]
pub struct ClientEntries {
    pub directory: PathBuf,
    pub names: Vec<String>,
    /// Owned entries to remove: the retired `rightkit` forwarder (#91) an earlier install left here.
    pub removals: Vec<String>,
    writes: Vec<ShimWrite>,
}

fn node_platform(platform: Platform) -> &'static str {
    if platform == Platform::Windows {
        "win32"
    } else {
        "darwin"
    }
}

/// Plans the shim install for `agent_bin`, pointing at the fixed `<runtime_root>/runtime`. Reads the
/// directory, writes nothing. Fails on a foreign file under a shim name. A caller that enforces
/// RedirectionGuard (an elevated SSH session) traverses no link here, so the plan needs no per-switch rewrite.
pub fn plan_for(platform: Platform, agent_bin: &Path, runtime_root: &Path) -> RkResult<ShimSet> {
    plan_for_runtime(platform, agent_bin, &runtime_root.join(LIVE_DIR))
}

/// [`plan_for`] that also plans the `rustright` entry for `client_dir` (the data root's `agent-bin`), and the removal
/// of a retired `rightkit` forwarder there, when that is a different directory from `agent_bin`.
pub fn plan_with_client_entries(platform: Platform, agent_bin: &Path, runtime_root: &Path, client_dir: Option<&Path>) -> RkResult<ShimSet> {
    let mut set = plan_for(platform, agent_bin, runtime_root)?;
    if let Some(dir) = client_dir.filter(|dir| dir.components().collect::<PathBuf>() != agent_bin.components().collect::<PathBuf>()) {
        set.client_entries = Some(plan_client_entries(platform, dir, &runtime_root.join(LIVE_DIR))?);
    }
    Ok(set)
}

fn client_entry_names(platform: Platform) -> Vec<String> {
    let suffix = if platform == Platform::Windows { ".cmd" } else { "" };
    vec![format!("rustright{suffix}")]
}

/// The retired client name (#91). An install no longer writes it, and removes one it finds carrying the install marker.
const RETIRED_CLIENT_ENTRY: &str = "rightkit";

/// Whether an existing entry is one an install of ours wrote: it carries the install marker, or the marker an install from
/// before the rename wrote (legacy RightKit spelling: removed by task L-1), so an upgrade replaces it instead of refusing it.
fn ours(bytes: &[u8]) -> bool {
    let text = String::from_utf8_lossy(bytes);
    text.contains(INSTALL_MARKER) || text.contains(LEGACY_INSTALL_MARKER)
}

/// Plans the client entries for `dir`: `rustright` is written, and a retired `rightkit` forwarder is removed. An entry to
/// be written that is already there must be a RustRight shim (it carries the install marker): anything else under those
/// names is somebody else's and fails the plan before anything is stopped. A `rightkit` file without the marker is
/// somebody else's too, and is left alone.
fn plan_client_entries(platform: Platform, dir: &Path, runtime: &Path) -> RkResult<ClientEntries> {
    let mut names = client_entry_names(platform);
    // Tool shims an earlier install left here are re-pointed too, or they keep exec'ing a runtime that is gone.
    // Only ones that exist and carry the marker: this directory never gains a tool shim it did not have.
    let suffix = if platform == Platform::Windows { ".cmd" } else { "" };
    for tool in ["cargo", "rustc", "rustdoc", "rustup"] {
        let name = format!("{tool}{suffix}");
        if fs::read(dir.join(&name)).is_ok_and(|bytes| ours(&bytes)) {
            names.push(name);
        }
    }
    let retired = format!("{RETIRED_CLIENT_ENTRY}{suffix}");
    let removals: Vec<String> = if fs::read(dir.join(&retired)).is_ok_and(|bytes| ours(&bytes)) { vec![retired] } else { Vec::new() };
    for name in &names {
        let path = dir.join(name);
        match fs::read(&path) {
            Ok(bytes) => {
                if !ours(&bytes) {
                    return Err(RkError::new(format!("refusing to overwrite foreign agent entry {} (not a RustRight shim)", path.display())));
                }
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(RkError::new(format!("cannot read agent entry {}: {error}", path.display()))),
        }
    }
    let directory = dir.to_string_lossy().into_owned();
    let runtime_current = runtime.to_string_lossy().into_owned();
    let request = ShimInstallRequest { platform: node_platform(platform), directory: &directory, runtime_current: &runtime_current };
    let full = plan_shim_install(&request, &BTreeSet::new(), None)?;
    let writes = full.writes.into_iter().filter(|write| matches!(write, ShimWrite::Text { name, .. } if names.contains(name))).collect();
    Ok(ClientEntries { directory: dir.to_path_buf(), names, removals, writes })
}

fn plan_for_runtime(platform: Platform, agent_bin: &Path, runtime: &Path) -> RkResult<ShimSet> {
    let existing: BTreeSet<String> = match fs::read_dir(agent_bin) {
        Ok(entries) => entries.filter_map(Result::ok).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect(),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => BTreeSet::new(),
        Err(error) => return Err(RkError::new(format!("cannot read agent shim directory {}: {error}", agent_bin.display()))),
    };
    let previous = if existing.contains(INSTALL_MANIFEST) { Some(fs::read_to_string(agent_bin.join(INSTALL_MANIFEST)).map_err(|error| RkError::new(error.to_string()))?) } else { None };
    let directory = agent_bin.to_string_lossy().into_owned();
    let runtime_current = runtime.to_string_lossy().into_owned();
    let request = ShimInstallRequest { platform: node_platform(platform), directory: &directory, runtime_current: &runtime_current };
    let plan = plan_shim_install(&request, &existing, previous.as_deref())?;
    Ok(ShimSet { directory: agent_bin.to_path_buf(), plan, client_entries: None })
}

/// One installed file must hold exactly `expected`.
fn verify_file(path: &Path, expected: &[u8]) -> RkResult<()> {
    let actual = fs::read(path).map_err(|error| RkError::new(format!("install readback: shim {} cannot be read back: {error}", path.display())))?;
    if actual != expected {
        return Err(RkError::new(format!("install readback: shim {} on disk differs from what the install wrote", path.display())));
    }
    Ok(())
}

/// Every planned write holds its planned bytes and every planned removal is gone.
fn verify_directory(directory: &Path, writes: &[ShimWrite], removals: &[String]) -> RkResult<()> {
    for name in removals {
        if directory.join(name).exists() {
            return Err(RkError::new(format!("install readback: the retired shim {} is still there", directory.join(name).display())));
        }
    }
    for write in writes {
        match write {
            ShimWrite::Text { name, contents, .. } => verify_file(&directory.join(name), contents.as_bytes())?,
            ShimWrite::CopyRunner { name, from } => {
                let runner = fs::read(from).map_err(|error| RkError::new(format!("install readback: runner {from} cannot be read: {error}")))?;
                verify_file(&directory.join(name), &runner)?;
            }
        }
    }
    Ok(())
}

impl ShimSet {
    /// Every file the install touches: written, removed, and the manifest. The rollback captures these.
    pub fn touched_files(&self) -> Vec<PathBuf> {
        let mut names: Vec<&String> = self.plan.links.iter().chain(self.plan.removals.iter()).collect();
        names.sort();
        names.dedup();
        let mut files: Vec<PathBuf> = names.into_iter().map(|name| self.directory.join(name)).collect();
        files.push(self.directory.join(INSTALL_MANIFEST));
        if let Some(entries) = &self.client_entries {
            files.extend(entries.names.iter().chain(entries.removals.iter()).map(|name| entries.directory.join(name)));
        }
        files
    }

    /// One line per effect, for the PLAN output.
    pub fn describe(&self) -> String {
        let base = format!("{}: write {} files and the ownership manifest, remove {} owned files", self.directory.display(), self.plan.writes.len(), self.plan.removals.len());
        match &self.client_entries {
            Some(entries) if entries.removals.is_empty() => format!("{base}; {}: write {} (nothing else there is touched)", entries.directory.display(), entries.names.join(", ")),
            Some(entries) => format!("{base}; {}: write {}, remove the retired {} (nothing else there is touched)", entries.directory.display(), entries.names.join(", "), entries.removals.join(", ")),
            None => base,
        }
    }

    /// Re-reads every shim from disk and compares it with what [`ShimSet::apply`] was planned to write (BR3, B13): each written file's bytes, the
    /// ownership manifest, the absence of each removed name, and the client entries of the second agent directory. Any difference is an error naming
    /// the file. Reads only.
    pub fn verify(&self) -> RkResult<()> {
        verify_directory(&self.directory, &self.plan.writes, &self.plan.removals)?;
        verify_file(&self.directory.join(INSTALL_MANIFEST), self.plan.manifest_json.as_bytes())?;
        if let Some(entries) = &self.client_entries {
            verify_directory(&entries.directory, &entries.writes, &entries.removals)?;
        }
        Ok(())
    }

    /// Removes stale owned names, writes the shims, then the manifest last.
    pub fn apply(&self, platform: Platform) -> RkResult<()> {
        fs::create_dir_all(&self.directory).map_err(|error| RkError::new(error.to_string()))?;
        for name in &self.plan.removals {
            match fs::remove_file(self.directory.join(name)) {
                Ok(()) => {}
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                Err(error) => return Err(RkError::new(error.to_string())),
            }
        }
        for write in &self.plan.writes {
            match write {
                ShimWrite::Text { name, contents, mode } => {
                    write_atomic(&self.directory.join(name), contents.as_bytes(), mode.unwrap_or(0o644), platform)?;
                }
                ShimWrite::CopyRunner { name, from } => {
                    let bytes = fs::read(from).map_err(|error| RkError::new(format!("cannot read runner {from}: {error}")))?;
                    rustright_cli::install::ensure_pe_image(&bytes)?;
                    write_atomic(&self.directory.join(name), &bytes, 0o755, platform)?;
                }
            }
        }
        write_atomic(&self.directory.join(INSTALL_MANIFEST), self.plan.manifest_json.as_bytes(), 0o644, platform)?;
        if let Some(entries) = &self.client_entries {
            fs::create_dir_all(&entries.directory).map_err(|error| RkError::new(error.to_string()))?;
            for name in &entries.removals {
                match fs::remove_file(entries.directory.join(name)) {
                    Ok(()) => {}
                    Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                    Err(error) => return Err(RkError::new(error.to_string())),
                }
            }
            for write in &entries.writes {
                if let ShimWrite::Text { name, contents, mode } = write {
                    write_atomic(&entries.directory.join(name), contents.as_bytes(), mode.unwrap_or(0o644), platform)?;
                }
            }
        }
        Ok(())
    }
}
