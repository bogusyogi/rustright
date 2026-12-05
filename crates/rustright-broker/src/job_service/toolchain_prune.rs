//! Toolchain retention (#94): registered-toolchain directories that nothing pins.
//!
//! A rustup home reachable from a registered tool holds `toolchains/<name>/`. A directory is kept when it is
//! pinned by the broker's `defaults.toolchain`, by a primary checkout's `rust-toolchain.toml` (or legacy
//! `rust-toolchain`), or when a registered tool lives inside it. Anything else is reported, and removed only
//! when the store is RustRight-owned (inside the managed external root) and every pin could be read.
//!
//! Planning only reads. Applying moves one directory at a time into the managed trash (or deletes it in place
//! when the trash is on another volume), after re-checking containment and that it is a real directory.

use serde_json::{json, Value};
use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};

/// What the plan is computed from. Plain data, so the rules are testable without a broker.
#[derive(Debug, Clone)]
pub(super) struct ToolchainInputs {
    /// Absolute paths of every registered tool executable.
    pub registered_tools: Vec<PathBuf>,
    /// `defaults.toolchain`.
    pub default_toolchain: Option<String>,
    /// `buildRules.primaryCheckoutRoots`. Empty means pins are unknowable, so nothing is removed.
    pub primary_roots: Vec<PathBuf>,
    /// The managed external root; a rustup home inside it is RustRight-owned.
    pub owned_root: PathBuf,
    /// Managed trash directory (inside `owned_root`).
    pub trash: PathBuf,
    /// `retention.pruneToolchains`.
    pub prune_enabled: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum Action {
    Keep,
    /// Unpinned but not removable here (not owned, pins unknown, or pruning off).
    Report,
    Remove,
}

#[derive(Debug, Clone)]
pub(super) struct ToolchainEntry {
    pub path: PathBuf,
    pub name: String,
    pub owned: bool,
    pub pinned_by: Vec<String>,
    pub action: Action,
    /// Measured only for unpinned entries.
    pub bytes: u64,
}

#[derive(Debug, Clone, Default)]
pub(super) struct ToolchainPlan {
    pub entries: Vec<ToolchainEntry>,
    /// Every primary checkout's pin could be read, and at least one root is configured.
    pub pins_complete: bool,
    pub prune_enabled: bool,
}

impl ToolchainPlan {
    pub fn reclaim_bytes(&self) -> u64 {
        self.entries.iter().filter(|e| e.action != Action::Keep).map(|e| e.bytes).sum()
    }

    pub fn to_json(&self) -> Value {
        json!({
            "pruneEnabled": self.prune_enabled,
            "pinsComplete": self.pins_complete,
            "reclaimBytes": self.reclaim_bytes(),
            "toolchains": self.entries.iter().map(|e| json!({
                "path": e.path.display().to_string(),
                "name": e.name,
                "owned": e.owned,
                "pinnedBy": e.pinned_by,
                "action": match e.action { Action::Keep => "keep", Action::Report => "report", Action::Remove => "remove" },
                "bytes": e.bytes,
                "reason": if e.action == Action::Keep { Value::Null } else { json!("toolchain-unpinned") },
            })).collect::<Vec<_>>(),
        })
    }
}

/// `(rustup home, toolchain name)` when `exe` sits in `<home>/toolchains/<name>/bin/`.
fn toolchain_of(exe: &Path) -> Option<(PathBuf, String)> {
    let bin = exe.parent()?;
    let root = bin.parent()?;
    let toolchains = root.parent()?;
    let lower = |p: &Path| p.file_name().map(|n| n.to_string_lossy().to_ascii_lowercase());
    if lower(bin).as_deref() != Some("bin") || lower(toolchains).as_deref() != Some("toolchains") {
        return None;
    }
    Some((toolchains.parent()?.to_path_buf(), root.file_name()?.to_string_lossy().into_owned()))
}

/// A pinned channel keeps a directory named exactly that, or that name followed by `-` (rustup appends the
/// host triple, and a bare `nightly` keeps every dated nightly: over-keeping is the safe error).
fn channel_keeps(channel: &str, directory: &str) -> bool {
    let (channel, directory) = (channel.to_ascii_lowercase(), directory.to_ascii_lowercase());
    !channel.is_empty() && (directory == channel || directory.starts_with(&format!("{channel}-")))
}

/// The `channel` a `rust-toolchain.toml` / `rust-toolchain` file in `dir` pins. `Ok(None)` when neither
/// exists or a file names a path toolchain; `Err` when one exists but cannot be read.
fn pinned_channel(dir: &Path) -> Result<Option<String>, ()> {
    for file in ["rust-toolchain.toml", "rust-toolchain"] {
        let text = match fs::read_to_string(dir.join(file)) {
            Ok(text) => text,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
            Err(_) => return Err(()),
        };
        let quoted = text.lines().find_map(|line| {
            let line = line.trim();
            let rest = line.strip_prefix("channel")?.trim_start().strip_prefix('=')?;
            Some(rest.split('#').next().unwrap_or("").trim().trim_matches(|c| c == '"' || c == '\'').to_owned())
        });
        let channel = match quoted {
            Some(channel) => channel,
            // Legacy `rust-toolchain`: the channel is the whole file.
            None if file == "rust-toolchain" && !text.contains('=') => text.lines().map(str::trim).find(|l| !l.is_empty() && !l.starts_with('#')).unwrap_or("").to_owned(),
            None => String::new(),
        };
        return Ok(Some(channel).filter(|c| !c.is_empty()));
    }
    Ok(None)
}

/// Channels pinned by primary checkouts: each root and its direct children that hold a `.git` directory,
/// reading the checkout root and its direct subdirectories. `None` when any read failed or no root is configured.
fn primary_pins(roots: &[PathBuf]) -> Option<BTreeSet<String>> {
    if roots.is_empty() {
        return None;
    }
    let mut channels = BTreeSet::new();
    for root in roots {
        let mut checkouts = vec![root.clone()];
        match fs::read_dir(root) {
            Ok(children) => checkouts.extend(children.flatten().map(|c| c.path())),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
            Err(_) => return None,
        }
        for checkout in checkouts {
            if !fs::symlink_metadata(checkout.join(".git")).is_ok_and(|m| m.is_dir()) {
                continue;
            }
            let mut places = vec![checkout.clone()];
            match fs::read_dir(&checkout) {
                Ok(children) => places.extend(
                    children
                        .flatten()
                        .filter(|c| c.file_type().is_ok_and(|t| t.is_dir()))
                        .filter(|c| !matches!(c.file_name().to_string_lossy().as_ref(), ".git" | "target" | "node_modules"))
                        .map(|c| c.path()),
                ),
                Err(_) => return None,
            }
            for place in places {
                match pinned_channel(&place) {
                    Ok(Some(channel)) => {
                        channels.insert(channel);
                    }
                    Ok(None) => {}
                    Err(()) => return None,
                }
            }
        }
    }
    Some(channels)
}

fn tree_bytes(path: &Path) -> u64 {
    let Ok(meta) = fs::symlink_metadata(path) else { return 0 };
    if meta.is_file() {
        return meta.len();
    }
    if !meta.is_dir() {
        return 0;
    }
    fs::read_dir(path).map(|entries| entries.flatten().map(|e| tree_bytes(&e.path())).sum()).unwrap_or(0)
}

/// Plan the toolchain pass. Reads only.
pub(super) fn plan(inputs: &ToolchainInputs) -> ToolchainPlan {
    let pins = primary_pins(&inputs.primary_roots);
    let mut homes: Vec<PathBuf> = Vec::new();
    let mut registered: BTreeSet<(PathBuf, String)> = BTreeSet::new();
    for tool in &inputs.registered_tools {
        if let Some((home, name)) = toolchain_of(tool) {
            if !homes.contains(&home) {
                homes.push(home.clone());
            }
            registered.insert((home, name));
        }
    }
    let owned_root = fs::canonicalize(&inputs.owned_root).unwrap_or_else(|_| inputs.owned_root.clone());
    let mut plan = ToolchainPlan { entries: Vec::new(), pins_complete: pins.is_some(), prune_enabled: inputs.prune_enabled };
    for home in homes {
        let owned = fs::canonicalize(&home).is_ok_and(|h| h.starts_with(&owned_root));
        let Ok(listing) = fs::read_dir(home.join("toolchains")) else { continue };
        let mut names: Vec<(String, PathBuf)> =
            listing.flatten().filter(|e| fs::symlink_metadata(e.path()).is_ok_and(|m| m.is_dir())).map(|e| (e.file_name().to_string_lossy().into_owned(), e.path())).collect();
        names.sort();
        for (name, path) in names {
            let mut pinned_by = Vec::new();
            if registered.contains(&(home.clone(), name.clone())) {
                pinned_by.push("registered-tool".to_owned());
            }
            if inputs.default_toolchain.as_deref().is_some_and(|d| channel_keeps(d, &name)) {
                pinned_by.push("defaults.toolchain".to_owned());
            }
            for channel in pins.iter().flatten().filter(|c| channel_keeps(c, &name)) {
                pinned_by.push(format!("rust-toolchain:{channel}"));
            }
            let action = if !pinned_by.is_empty() {
                Action::Keep
            } else if inputs.prune_enabled && owned && pins.is_some() {
                Action::Remove
            } else {
                Action::Report
            };
            let bytes = if action == Action::Keep { 0 } else { tree_bytes(&path) };
            plan.entries.push(ToolchainEntry { path, name, owned, pinned_by, action, bytes });
        }
    }
    plan
}

/// Move one planned toolchain out and delete it. Containment is re-checked here: the directory must be a real
/// directory (never a symlink) directly under a `toolchains` directory inside the owned root.
fn remove_one(entry: &ToolchainEntry, inputs: &ToolchainInputs) -> Result<(), String> {
    let meta = fs::symlink_metadata(&entry.path).map_err(|e| e.to_string())?;
    if meta.file_type().is_symlink() || !meta.is_dir() {
        return Err("not a real directory".into());
    }
    let canonical = fs::canonicalize(&entry.path).map_err(|e| e.to_string())?;
    let owned_root = fs::canonicalize(&inputs.owned_root).map_err(|e| e.to_string())?;
    let parent = canonical.parent().ok_or("no parent")?;
    if !canonical.starts_with(&owned_root) || parent.file_name().map(|n| n.to_string_lossy().to_ascii_lowercase()).as_deref() != Some("toolchains") {
        return Err("outside the RustRight-owned toolchain store".into());
    }
    let staged = fs::create_dir_all(&inputs.trash).ok().and_then(|()| {
        let target = inputs.trash.join(format!("toolchain-{}-{}", entry.name, uuid::Uuid::new_v4().simple()));
        fs::rename(&canonical, &target).ok().map(|()| target)
    });
    let doomed = staged.unwrap_or(canonical);
    fs::remove_dir_all(&doomed).map_err(|e| format!("{}: {e}", doomed.display()))
}

/// What one apply removed or failed to remove.
pub(super) struct Applied {
    pub removed: Vec<ToolchainEntry>,
    pub failed: Vec<(ToolchainEntry, String)>,
}

/// Remove every `Remove` entry of `plan`. Failures are collected; one never stops the rest.
pub(super) fn apply(plan: &ToolchainPlan, inputs: &ToolchainInputs) -> Applied {
    let mut out = Applied { removed: Vec::new(), failed: Vec::new() };
    for entry in plan.entries.iter().filter(|e| e.action == Action::Remove) {
        match remove_one(entry, inputs) {
            Ok(()) => out.removed.push(entry.clone()),
            Err(error) => out.failed.push((entry.clone(), error)),
        }
    }
    out
}
