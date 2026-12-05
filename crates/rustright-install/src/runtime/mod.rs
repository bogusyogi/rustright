//! Immutable runtime bundles: the manifest and identity, content-addressed staging,
//! bundle verification, and retention. Port of the staging half of
//! `build-control-broker/src/runtime.mjs`.
//!
//! The live runtime is ONE fixed directory, `<runtime_root>/runtime/`, holding the
//! `rustright-broker` and `rustright` binaries (macOS: `RustRight Broker.app`), the optional `rustright-watchdog`, and a
//! `runtime-manifest.json`. A candidate is staged into `<runtime_root>/runtime.next/` and swapped
//! in place by the cutover (`selection.rs`), so the path and the code identity the OS sees never
//! change. Adrian, 2026-10-17: no new id, no new folder, for every app.
//! Staging never changes `runtime/` or any service, and keeps no backup: a `runtime.next` left by an earlier stage
//! is replaced in place. No backup of the old runtime survives a committed cutover either (`runtime.previous` is
//! removed at the commit; see `selection::remove_rollback_copies`).

use crate::activation::UNREAPED_DIR;
use crate::approval::validate_commit;
use crate::cutover::{read_unreaped_candidate, unreaped_marker_path, CANDIDATE_UNREAPED_CODE};
use crate::fsutil::{copy_tree, is_hex_digest, is_safe_identifier, random_token, remove_tree_with_retry, set_mode, sha256_file, sha256_hex, sync_directory};
use rustright_config::Platform;
use rustright_core::{Clock, ErrorCode, ProcessIdentity, RkError, RkResult, SystemClock};
use rustright_process::{identity_state, process_identity, IdentityState, PersistedTree};
use rustright_protocol::{RuntimeIdentity, RUNTIME_MANIFEST_SCHEMA};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use uuid::Uuid;

mod bundle;
mod identity;
mod manifest;
mod marker;
mod outcome;
mod park;
mod reservation;
mod stage;

pub use bundle::*;
pub use identity::*;
pub use manifest::*;
pub use marker::*;
pub use outcome::*;
pub use park::*;
pub use reservation::*;
pub use stage::*;

/// Manifest file name inside each runtime directory. Node `runtime-manifest.json`.
pub const RUNTIME_MANIFEST_FILE: &str = "runtime-manifest.json";
/// Prefix of the legacy `runtime-<digest>` directories (pre fixed-path layout).
pub const RUNTIME_PREFIX: &str = "runtime-";
/// The legacy selection link under the control root. Only migration reads it.
pub const LEGACY_LINK: &str = "runtime-current";
/// The one fixed live runtime directory under the control root.
pub const LIVE_DIR: &str = "runtime";
/// Where a verified candidate waits for the swap.
pub const NEXT_DIR: &str = "runtime.next";
/// The runtime the swap displaced; the rollback target for the length of the cutover only. It is removed as soon as
/// the cutover commits: an old runtime is never backed up (Adrian, 2026-10-17).
pub const PREVIOUS_DIR: &str = "runtime.previous";
/// A candidate that failed after the swap, kept for inspection until the next failure replaces it or the next
/// committed cutover removes it.
pub const FAILED_DIR: &str = "runtime.failed";
/// Broker binary stem. The runtime holds `rustright-broker` (`.exe` on Windows).
pub const BROKER_STEM: &str = "rustright-broker";
/// The Apple Developer Team Identifier that signs every broker build: the one enrolled Developer ID
/// identity. The canonical value lives in `rustright_config::identity::signing` and this re-exports it; with [`IdentityForm`] it is the single source of
/// the expected identity. `tools/install/mac-local-stage.sh` reads [`expected_identity_report`] from the installer and
/// carry no copy. A candidate signed by any other team is refused, so TCC grants and BR4's one signing identity hold.
pub const BROKER_TEAM_ID: &str = rustright_config::identity::signing::TEAM_ID;
/// Client binary stem. The runtime holds `rustright` (`.exe` on Windows).
pub const CLIENT_STEM: &str = "rustright";

/// Directory name of the macOS app bundle that wraps the broker executable. TCC keys the
/// removable-volume grant for a bare executable by its absolute path, so every new
/// runtime directory prompted again. Inside a bundle, TCC attributes the grant to the
/// bundle identifier, which does not change between runtimes.
pub const BROKER_BUNDLE_DIR: &str = "RustRight Broker.app";
/// `CFBundleIdentifier` (and code-signing Identifier) of the broker bundle.
pub const BROKER_BUNDLE_ID: &str = rustright_config::identity::BUNDLE_ID;
/// The executable's path inside a runtime directory when the broker is bundled.
pub const BROKER_BUNDLE_EXECUTABLE: &str = "RustRight Broker.app/Contents/MacOS/rustright-broker";
/// The executable's path relative to the bundle directory.
pub const BUNDLE_EXECUTABLE_REL: &str = "Contents/MacOS/rustright-broker";

/// The broker executable inside `runtime_dir`: inside the bundle when the runtime holds one
/// (macOS), otherwise the bare binary (labs, Windows).
pub fn broker_executable(runtime_dir: &Path, platform: Platform) -> PathBuf {
    if platform != Platform::Windows && runtime_dir.join(BROKER_BUNDLE_DIR).is_dir() {
        return runtime_dir.join(BROKER_BUNDLE_EXECUTABLE);
    }
    runtime_dir.join(binary_name(BROKER_STEM, platform))
}

/// The broker executable under the fixed `<runtime_root>/runtime` directory for a known layout.
pub fn live_broker_path(runtime_root: &Path, platform: Platform, bundled: bool) -> PathBuf {
    let base = runtime_root.join(LIVE_DIR);
    if bundled && platform != Platform::Windows {
        base.join(BROKER_BUNDLE_EXECUTABLE)
    } else {
        base.join(binary_name(BROKER_STEM, platform))
    }
}

/// The broker path of a legacy `runtime-current` layout. Only control-plane migration writes it.
pub fn legacy_broker_path(control_root: &Path, platform: Platform, bundled: bool) -> PathBuf {
    let base = control_root.join(LEGACY_LINK);
    if bundled && platform != Platform::Windows {
        base.join(BROKER_BUNDLE_EXECUTABLE)
    } else {
        base.join(binary_name(BROKER_STEM, platform))
    }
}

/// The `runtime-<digest>` directory a legacy `runtime-current` link selects, resolved against the
/// control root, or `None` when there is no such link. The link is read, not traversed.
pub fn legacy_runtime_dir(control_root: &Path) -> Option<PathBuf> {
    let target = fs::read_link(control_root.join(LEGACY_LINK)).ok()?;
    Some(without_verbatim_disk(control_root.join(target)))
}

/// Windows reports an absolute link target in verbatim form (`\\?\D:\x`), which `cmd.exe` cannot run.
fn without_verbatim_disk(path: PathBuf) -> PathBuf {
    match path.to_str().and_then(|text| text.strip_prefix(r"\\?\")) {
        Some(rest) if rest.as_bytes().get(1) == Some(&b':') => PathBuf::from(rest),
        _ => path,
    }
}

/// `<stem>` or `<stem>.exe`, by platform.
pub fn binary_name(stem: &str, platform: Platform) -> String {
    if platform == Platform::Windows {
        format!("{stem}.exe")
    } else {
        stem.to_owned()
    }
}

/// Converts an I/O error into the crate's error type.
fn io_error(error: io::Error) -> RkError {
    RkError::new(error.to_string())
}
