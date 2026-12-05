//! Runtime identity loading and the cross-runtime rerun handoff.
//!
//! The manifest (`runtime-manifest.json`) sits beside the client binary. A missing
//! manifest means an unpackaged source checkout.

use rustright_config::managed_roots::{resolve_managed_roots, RootOptions};
use rustright_config::paths::Platform;
use rustright_core::{RkError, RkResult};
use rustright_protocol::{RuntimeIdentity, SOURCE_RUNTIME_IDENTITY};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::process::Command;

/// File name of the runtime manifest, next to the client binary.
pub const RUNTIME_MANIFEST_FILE: &str = "runtime-manifest.json";

/// `loadRuntimeIdentity`: the manifest's identity, or the source identity when absent.
pub fn load_runtime_identity(manifest: &Path) -> RkResult<RuntimeIdentity> {
    match fs::read_to_string(manifest) {
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(SOURCE_RUNTIME_IDENTITY.clone()),
        Err(error) => Err(RkError::new(format!("invalid RustRight runtime manifest: {error}"))),
        Ok(text) => serde_json::from_str::<RuntimeIdentity>(&text).map_err(|error| RkError::new(format!("invalid RustRight runtime manifest: {error}"))),
    }
}

/// The manifest path for the running binary: `runtime-manifest.json` beside it.
pub fn default_manifest_path() -> RkResult<PathBuf> {
    let exe = std::env::current_exe().map_err(|error| RkError::new(format!("invalid RustRight runtime manifest: {error}")))?;
    let directory = exe.parent().map(Path::to_path_buf).unwrap_or_else(|| PathBuf::from("."));
    Ok(directory.join(RUNTIME_MANIFEST_FILE))
}

/// The client binary of the current managed runtime (the fixed `runtime` directory), with any
/// link already resolved (see [`resolve_links`]).
pub fn runtime_current_binary() -> PathBuf {
    // A Windows host from before the internal-drive layout keeps its runtime where the defaults do not look (GB-99). Without this the fixed path
    // named a file that is not there, so a client on such a host could neither see that the runtime changed nor hand over to the new one.
    let options = rustright_config::managed_roots::with_installed_windows_roots(RootOptions::from_process(Platform::host()), &|path| Path::new(path).is_file());
    let roots = resolve_managed_roots(&options);
    resolve_links(&PathBuf::from(roots.live_runtime).join(format!("rustright{}", std::env::consts::EXE_SUFFIX)))
}

/// Links followed while resolving one path. A longer chain is a loop and is left unresolved.
const MAX_LINK_HOPS: usize = 16;

/// `path` with every symbolic link or junction in it replaced by its target.
///
/// Each link is read (`read_link` opens the link itself, it never traverses it) instead of opened
/// through. That matters on Windows: a caller that enforces RedirectionGuard
/// (`ProcessRedirectionTrustPolicy`, inherited by every child) cannot traverse a link a non-admin
/// created, and `runtime-current` is such a link. Opening `runtime-current\rustright.exe` fails there
/// with `ERROR_UNTRUSTED_MOUNT_POINT` (448, "The path cannot be traversed because it contains an
/// untrusted mount point."), while the physical `runtime-<digest>` directory it points at opens
/// normally. Components that do not exist, or cannot be inspected, are kept as they are.
pub fn resolve_links(path: &Path) -> PathBuf {
    use std::collections::VecDeque;
    use std::path::Component;
    let mut resolved = PathBuf::new();
    let mut pending: VecDeque<PathBuf> = path.components().map(|part| PathBuf::from(part.as_os_str())).collect();
    let mut hops = 0;
    while let Some(part) = pending.pop_front() {
        match part.components().next() {
            Some(Component::Normal(_)) => {}
            Some(Component::ParentDir) => {
                resolved.pop();
                continue;
            }
            Some(Component::CurDir) | None => continue,
            // A drive prefix or a root starts (or restarts, after an absolute link target) the path.
            Some(Component::Prefix(_) | Component::RootDir) => {
                resolved.push(&part);
                continue;
            }
        }
        let candidate = resolved.join(&part);
        let target = match fs::symlink_metadata(&candidate) {
            Ok(metadata) if metadata.file_type().is_symlink() && hops < MAX_LINK_HOPS => fs::read_link(&candidate).ok(),
            _ => None,
        };
        match target {
            Some(target) => {
                hops += 1;
                if target.has_root() || target.components().next().is_some_and(|first| matches!(first, Component::Prefix(_))) {
                    resolved = PathBuf::new();
                }
                for component in target.components().rev() {
                    pending.push_front(PathBuf::from(component.as_os_str()));
                }
            }
            None => resolved = candidate,
        }
    }
    resolved
}

/// Runs a binary with an `argv[0]` and arguments, returning its exit status if it has one.
pub type RerunRunner<'a> = dyn Fn(&Path, &str, &[String]) -> Option<i32> + 'a;

/// Set to `1` in the environment of a client started by the runtime hand-off. A client that has it never hands off again:
/// a cutover that rolled back, or a manifest that disagrees with its broker, costs at most one extra run (F-43).
pub const RERUN_ENV: &str = "RUSTRIGHT_RUNTIME_RERUN";

/// What the runtime hand-off is judged on after `RK_RUNTIME_CHANGED` (the broker never admitted the request).
pub struct Handoff<'a> {
    /// The running binary, when it can be named.
    pub entry: Option<&'a Path>,
    /// The fixed-path client of the current managed runtime.
    pub target: &'a Path,
    /// The identity this client submitted with.
    pub own: Option<&'a RuntimeIdentity>,
    /// The identity in the manifest beside `target`, read now.
    pub target_identity: Option<&'a RuntimeIdentity>,
    /// This process was itself started by a hand-off ([`RERUN_ENV`]).
    pub rerun_child: bool,
    /// The request consumed a registry token from stdin, which a second process could not read again.
    pub credential_consumed: bool,
}

/// Whether to hand the command to `target`. A cutover swaps the runtime directory in place, so after it the target can have
/// the running binary's own path (macOS and Windows keep the launch path) or the running path cannot be resolved at all
/// (Linux follows the moved inode): the path alone cannot say whether a newer runtime is installed. The manifest identity can.
/// Hand off when the paths differ, or when the target's identity is not the one this client submitted with; never twice,
/// never after a consumed credential, never to a target that is not there.
pub fn should_hand_off(handoff: &Handoff<'_>) -> bool {
    if handoff.rerun_child || handoff.credential_consumed || !handoff.target.exists() {
        return false;
    }
    let same_path = match (handoff.entry.and_then(|entry| fs::canonicalize(entry).ok()), fs::canonicalize(handoff.target).ok()) {
        (Some(left), Some(right)) => left == right,
        _ => true,
    };
    if !same_path {
        return true;
    }
    matches!((handoff.own, handoff.target_identity), (Some(own), Some(target)) if own.ensure_matches(target).is_err())
}

/// Whether the installed runtime's manifest identity is a different one from `own`, the identity a client submitted with. `false` when the manifest
/// is missing or unreadable: nothing then says it changed, so a digest mismatch keeps its wait (#211).
pub fn runtime_changed_since(own: &RuntimeIdentity) -> bool {
    target_runtime_identity(&runtime_current_binary()).is_some_and(|target| own.ensure_matches(&target).is_err())
}

/// `rerunOnCurrentRuntime`: runs `target` with the same arguments, under the same `argv[0]`, when [`should_hand_off`] says so.
/// `None` means no hand-off: the caller reports the request as not run, never as a success. Otherwise the child's status, or
/// 125 when it has none.
pub fn rerun_on_current_runtime(handoff: &Handoff<'_>, argv0: &str, argv: &[String], run: &RerunRunner<'_>) -> Option<i32> {
    should_hand_off(handoff).then(|| run(handoff.target, argv0, argv).unwrap_or(125))
}

/// The identity in the manifest beside `target`, with no fallback: `None` when it is missing or cannot be read.
pub fn target_runtime_identity(target: &Path) -> Option<RuntimeIdentity> {
    let manifest = target.parent()?.join(RUNTIME_MANIFEST_FILE);
    let text = fs::read_to_string(manifest).ok()?;
    serde_json::from_str::<RuntimeIdentity>(&text).ok()
}

/// The command the hand-off runs: the fixed-path runtime binary with inherited stdio and environment, plus [`RERUN_ENV`].
pub fn rerun_command(target: &Path, argv0: &str, argv: &[String]) -> Command {
    let mut command = Command::new(target);
    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        command.arg0(argv0);
    }
    #[cfg(not(unix))]
    {
        let _ = argv0;
    }
    command.args(argv).env(RERUN_ENV, "1");
    rustright_core::spawn::windowless(&mut command);
    command
}

/// Spawns [`rerun_command`]. Returns its exit status.
pub fn spawn_runtime_current(target: &Path, argv0: &str, argv: &[String]) -> Option<i32> {
    rerun_command(target, argv0, argv).status().ok().and_then(|status| status.code())
}
