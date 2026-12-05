//! Gate-trampoline mode (rustright#215, for rightkit#1350). On Windows the gate's broker-route `cargo.exe` is a copy of
//! the live RustRight client that runs `node <module> --map <map> -- <args>` and nothing else.
//!
//! The mode is chosen from one fact: a file `gate-trampoline.json` beside `std::env::current_exe()`, canonicalized. Never
//! `argv[0]`, `PATH` or the environment, so none of them can switch the mode on or off. A sidecar inside a managed root
//! (agent-bin, runtime) is refused: a client installed there must never run a gate-supplied script.
//!
//! The sidecar pins `node`, the module and the map by absolute path and SHA-256. All three are hashed before the child
//! starts; any mismatch, missing file or malformed sidecar refuses with `rustright: RK_TRAMPOLINE_...` and exit 101.
//! In this mode the client never connects to the broker and never runs a toolchain.

use rustright_config::managed_roots::{resolve_managed_roots, RootOptions};
use rustright_config::paths::Platform;
use serde::Deserialize;
use std::collections::BTreeMap;
use std::ffi::OsString;
use std::io::Write;
use std::path::{Path, PathBuf};

/// The sidecar file name, beside the client executable.
pub const SIDECAR_FILE: &str = "gate-trampoline.json";
/// The sidecar schema, and what `rustright trampoline-capability` prints.
pub const SCHEMA: &str = "rustright.gate-trampoline/1";
/// Exit status of every refusal.
pub const EXIT_REFUSED: i32 = 101;

/// The sidecar sits in a managed root.
pub const MISPLACED: &str = "RK_TRAMPOLINE_MISPLACED";
/// The sidecar is unreadable, not JSON, has an unknown field, a wrong schema, or a relative path.
pub const SIDECAR: &str = "RK_TRAMPOLINE_SIDECAR";
/// A pinned file is missing or unreadable.
pub const MISSING: &str = "RK_TRAMPOLINE_MISSING";
/// A pinned file's SHA-256 differs from the sidecar's.
pub const MISMATCH: &str = "RK_TRAMPOLINE_MISMATCH";
/// The child could not be started or waited for.
pub const SPAWN: &str = "RK_TRAMPOLINE_SPAWN";

/// A refusal: printed as one line on stderr, exit 101.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Refusal {
    pub code: &'static str,
    pub message: String,
}

impl Refusal {
    fn new(code: &'static str, message: impl Into<String>) -> Self {
        Self { code, message: message.into() }
    }

    /// The one stderr line.
    pub fn line(&self) -> String {
        let message = self.message.replace(['\r', '\n'], " ");
        format!("rustright: {}: {message}", self.code)
    }
}

/// A sidecar found beside the executable.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Selection {
    /// The sidecar file, in the executable's canonical directory.
    pub sidecar: PathBuf,
    /// That directory is inside a managed root: the run is refused with [`MISPLACED`].
    pub misplaced: bool,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Pin {
    path: String,
    sha256: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Sidecar {
    schema: String,
    node: Pin,
    module: Pin,
    map: Pin,
}

/// A verified sidecar: every file hashed and matching.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Plan {
    pub node: PathBuf,
    pub module: PathBuf,
    pub map: PathBuf,
}

/// Canonical form for a containment comparison: no Windows verbatim prefix, lowercase on Windows.
fn comparable(path: &Path) -> PathBuf {
    let canonical = std::fs::canonicalize(path).unwrap_or_else(|_| path.to_path_buf());
    if cfg!(windows) {
        let text = canonical.to_string_lossy().to_lowercase();
        PathBuf::from(text.strip_prefix(r"\\?\").unwrap_or(&text).to_string())
    } else {
        canonical
    }
}

/// The managed directories a trampoline must never sit in: agent-bin and the runtime directories, resolved the way the
/// client resolves them. Resolved twice, from `environment` and from the platform defaults with an empty environment and
/// the account's home as the OS records it, so neither an override nor `HOME` can move a root out from under the check.
pub fn managed_directories(environment: &BTreeMap<String, String>) -> Vec<PathBuf> {
    let platform = Platform::host();
    let home_key = if platform.is_windows() { "USERPROFILE" } else { "HOME" };
    let env_home = environment.get(home_key).cloned().unwrap_or_default();
    let from_environment = RootOptions::new(platform, env_home.clone(), environment.clone());
    let defaults = RootOptions::new(platform, account_home().unwrap_or(env_home), BTreeMap::new());
    let mut roots = Vec::new();
    // Both layouts, whichever the host is on: the RustRight directories, and the pre-migration ones (`<gate root>/agent-bin` is a forwarding link
    // after the migration, but a trampoline must never sit in either name).
    for options in [from_environment, defaults] {
        for layout in [rustright_config::RootsLayout::RustRight, rustright_config::RootsLayout::Legacy] {
            let mut options = options.clone();
            options.layout = layout;
            let resolved = resolve_managed_roots(&options);
            for directory in [resolved.agent_bin, resolved.shared_agent_bin, resolved.forwarded_agent_bin, resolved.live_runtime, resolved.runtime_current] {
                let directory = PathBuf::from(directory);
                if !directory.as_os_str().is_empty() && !roots.contains(&directory) {
                    roots.push(directory);
                }
            }
        }
    }
    roots
}

/// The account's home directory from the user database (`getpwuid_r`), never from `HOME`.
#[cfg(unix)]
fn account_home() -> Option<String> {
    use std::ffi::CStr;
    let mut buffer = vec![0 as libc::c_char; 16 * 1024];
    let mut entry: libc::passwd = unsafe { std::mem::zeroed() };
    let mut found: *mut libc::passwd = std::ptr::null_mut();
    // SAFETY: every pointer refers to a live local of the stated size; on success `found` points at `entry`, whose strings live in `buffer`.
    let status = unsafe { libc::getpwuid_r(libc::getuid(), &mut entry, buffer.as_mut_ptr(), buffer.len(), &mut found) };
    if status != 0 || found.is_null() || entry.pw_dir.is_null() {
        return None;
    }
    // SAFETY: `pw_dir` is a NUL-terminated string inside `buffer`, which outlives this read.
    let home = unsafe { CStr::from_ptr(entry.pw_dir) }.to_string_lossy().into_owned();
    (!home.is_empty()).then_some(home)
}

/// Windows: the managed roots there are fixed drive paths with an empty environment, so the home does not move them.
#[cfg(not(unix))]
fn account_home() -> Option<String> {
    None
}

/// The sidecar beside `exe`, if there is one.
fn sidecar_beside(exe: &Path) -> Option<PathBuf> {
    let exe = std::fs::canonicalize(exe).unwrap_or_else(|_| exe.to_path_buf());
    let sidecar = exe.parent()?.join(SIDECAR_FILE);
    sidecar.is_file().then_some(sidecar)
}

/// Selection from an executable path and the managed directories. Pure of the process: `exe` is the only evidence.
pub fn selection_for(exe: &Path, managed: &[PathBuf]) -> Option<Selection> {
    let sidecar = sidecar_beside(exe)?;
    let here = comparable(sidecar.parent()?);
    let misplaced = managed.iter().any(|root| here.starts_with(comparable(root)));
    Some(Selection { sidecar, misplaced })
}

/// Selection for this process: `std::env::current_exe()` only. Roots are resolved only when a sidecar is there, so an
/// ordinary client run pays one `is_file`.
pub fn selection(environment: &BTreeMap<String, String>) -> Option<Selection> {
    let exe = std::env::current_exe().ok()?;
    sidecar_beside(&exe)?;
    selection_for(&exe, &managed_directories(environment))
}

fn verified(pin: &Pin, what: &str) -> Result<PathBuf, Refusal> {
    let path = PathBuf::from(&pin.path);
    let bytes = std::fs::read(&path).map_err(|error| Refusal::new(MISSING, format!("{what} {}: {error}", path.display())))?;
    let actual = rustright_core::sha256_hex(&bytes);
    if !actual.eq_ignore_ascii_case(pin.sha256.trim()) {
        return Err(Refusal::new(MISMATCH, format!("{what} {} has sha256 {actual}, the sidecar pins {}", path.display(), pin.sha256)));
    }
    Ok(path)
}

/// Reads the sidecar and verifies all three files.
pub fn load(sidecar: &Path) -> Result<Plan, Refusal> {
    let text = std::fs::read_to_string(sidecar).map_err(|error| Refusal::new(SIDECAR, format!("cannot read {}: {error}", sidecar.display())))?;
    let parsed: Sidecar = serde_json::from_str(&text).map_err(|error| Refusal::new(SIDECAR, format!("{}: {error}", sidecar.display())))?;
    if parsed.schema != SCHEMA {
        return Err(Refusal::new(SIDECAR, format!("schema {:?}, expected {SCHEMA}", parsed.schema)));
    }
    // Every path is checked for shape before any file is read.
    for (pin, what) in [(&parsed.node, "node"), (&parsed.module, "module"), (&parsed.map, "map")] {
        if !Path::new(&pin.path).is_absolute() {
            return Err(Refusal::new(SIDECAR, format!("{what} path is not absolute: {}", pin.path)));
        }
    }
    Ok(Plan { node: verified(&parsed.node, "node")?, module: verified(&parsed.module, "module")?, map: verified(&parsed.map, "map")? })
}

#[cfg(unix)]
fn exit_code(status: std::process::ExitStatus) -> i32 {
    use std::os::unix::process::ExitStatusExt;
    status.code().or_else(|| status.signal().map(|signal| 128 + signal)).unwrap_or(EXIT_REFUSED)
}

#[cfg(not(unix))]
fn exit_code(status: std::process::ExitStatus) -> i32 {
    status.code().unwrap_or(EXIT_REFUSED)
}

/// Windows: `OwnedCommand` starts the child inside a kill-on-close Job Object (strict assignment: a failed assignment is
/// an error, never an untied child), so killing this client kills node. Stdio and environment are inherited.
#[cfg(windows)]
fn run_child(plan: &Plan, args: &[OsString]) -> Result<i32, Refusal> {
    use rustright_process::{OwnedCommand, WindowsSpawnConfig};
    let mut command = OwnedCommand::new(&plan.node);
    command.command_mut().arg(&plan.module).arg("--map").arg(&plan.map).arg("--").args(args);
    strip_node_loader(command.command_mut());
    command.windows_spawn_config(WindowsSpawnConfig::default());
    let mut child = command.spawn().map_err(|error| Refusal::new(SPAWN, format!("cannot start {}: {error}", plan.node.display())))?;
    let status = child.wait().map_err(|error| Refusal::new(SPAWN, format!("cannot wait for {}: {error}", plan.node.display())))?;
    Ok(exit_code(status))
}

/// Elsewhere (the Mac test path): the same spawn with no job object.
#[cfg(not(windows))]
fn run_child(plan: &Plan, args: &[OsString]) -> Result<i32, Refusal> {
    let mut command = std::process::Command::new(&plan.node);
    command.arg(&plan.module).arg("--map").arg(&plan.map).arg("--").args(args);
    strip_node_loader(&mut command);
    rustright_core::spawn::windowless(&mut command);
    let status = command.status().map_err(|error| Refusal::new(SPAWN, format!("cannot start {}: {error}", plan.node.display())))?;
    Ok(exit_code(status))
}

/// Removes every `NODE_*` variable (`NODE_OPTIONS --require`, `NODE_PATH`, ...) from the child, so only the pinned node and module run:
/// a loader variable would put unpinned code inside the gate's wrapper.
fn strip_node_loader(command: &mut std::process::Command) {
    for (name, _) in std::env::vars_os() {
        if name.to_string_lossy().to_ascii_uppercase().starts_with("NODE_") {
            command.env_remove(&name);
        }
    }
}

/// Verifies the sidecar and runs `node module --map map -- args`; returns the child's exit status.
pub fn execute(sidecar: &Path, args: &[OsString]) -> Result<i32, Refusal> {
    run_child(&load(sidecar)?, args)
}

/// Runs a selected trampoline: refuses a misplaced sidecar, else [`execute`]. Prints a refusal on stderr and returns 101.
pub fn run(selection: &Selection, args: &[OsString]) -> i32 {
    let outcome = if selection.misplaced {
        Err(Refusal::new(MISPLACED, format!("{} sits in a managed root (agent-bin or runtime); a trampoline belongs in the gate's own bin", selection.sidecar.display())))
    } else {
        execute(&selection.sidecar, args)
    };
    match outcome {
        Ok(code) => code,
        Err(refusal) => {
            let mut err = std::io::stderr().lock();
            let _ = writeln!(err, "{}", refusal.line());
            let _ = err.flush();
            EXIT_REFUSED
        }
    }
}

/// The entry `main` calls before anything else: the exit status when this process is a trampoline, else `None`.
pub fn run_if_selected(environment: &BTreeMap<String, String>, args: &[OsString]) -> Option<i32> {
    selection(environment).map(|selected| run(&selected, args))
}
