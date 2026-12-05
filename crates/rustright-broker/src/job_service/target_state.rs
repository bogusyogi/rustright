//! Shallow target state for scheduler resource accounting & explicit requireWarm admission.
//!
//! Warm classification only selects scheduler resource accounting & answers explicit requireWarm requests.
//! Every root holds its app's exclusive key before lane selection, so warm analysis cannot overlap Cargo
//! in that same app. Independent apps may use their feasible warm-analysis capacity.
//! Cold roots include missing/empty targets, absent last-good records, changed toolchains or Cargo.lock.
//!
//! The record is [`LastGoodBuild`], written when a root Cargo compile ends successfully (see
//! `JobService::record_good_build`). A generation without one is cold until its first success.

use std::path::Path;

use rustright_policy::cargo_freshness::{probe_target_at_start, TargetLayout};
use rustright_state::Workspace;
use sha2::{Digest, Sha256};

/// The verdict and the reason behind it, for the receipt.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Warmth {
    pub warm: bool,
    pub reason: &'static str,
}

impl Warmth {
    const fn cold(reason: &'static str) -> Self {
        Self { warm: false, reason }
    }
}

/// SHA-256 of `<workspace root>/Cargo.lock`; `None` when there is no lockfile or it cannot be read.
pub(crate) fn cargo_lock_digest(workspace_root: &Path) -> Option<String> {
    let bytes = std::fs::read(workspace_root.join("Cargo.lock")).ok()?;
    Some(hex::encode(Sha256::digest(&bytes)))
}

/// Judges `workspace` against the toolchain registered now and the lockfile under `workspace_root`.
/// Blocking: reads the target directory (one level) and the lockfile.
pub(crate) fn classify(workspace: &Workspace, workspace_root: Option<&Path>, toolchain: &str) -> Warmth {
    let probe = probe_target_at_start(&TargetLayout {
        target: Some(workspace.layout.target.to_string_lossy().into_owned()),
        generation: Some(u64::from(workspace.layout.generation)),
        ..TargetLayout::default()
    });
    match probe.existed_at_start {
        None => return Warmth::cold("target-unreadable"),
        Some(false) => return Warmth::cold("target-missing"),
        Some(true) if !probe.entries_at_start.is_some_and(|entries| entries > 0) => return Warmth::cold("target-empty"),
        Some(true) => {}
    }
    let Some(last) = workspace.state.last_good_build.as_ref() else {
        return Warmth::cold(if workspace.state.rotated_from.is_some() { "generation-rotated" } else { "no-good-build-recorded" });
    };
    if last.generation != workspace.layout.generation {
        return Warmth::cold("generation-rotated");
    }
    if last.toolchain != toolchain {
        return Warmth::cold("toolchain-changed");
    }
    let lock = workspace_root.and_then(cargo_lock_digest);
    if last.cargo_lock_sha256 != lock {
        return Warmth::cold("cargo-lock-changed");
    }
    Warmth { warm: true, reason: "target-built-with-current-toolchain-and-lockfile" }
}
