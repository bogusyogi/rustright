//! Managed root resolution.
//!
//! The shared contract and fixtures live in `docs/contracts/managed-roots.md`.
//! The Windows control-root default is explicit ([`WindowsControlDefault`]): `LocalAppData`, because the installed broker lives on the
//! internal drive like every app (Adrian, 2026-11-02, rustright#54). `Legacy` (the data root) stays selectable for a host not yet migrated.
//!
//! The roots are RustRight's own (Adrian, 2026-11-04: the broker's data is not under `.rightkit-managed`): the data root is `.rustright`, the
//! control root lives under `RustRight`, and RightKit's gate data keeps a root of its own, the gate root. [`RootsLayout::Legacy`] resolves the
//! pre-migration names; [`RootOptions::from_process`] picks it ([`detect_layout`]) while a host has only the old layout.

use crate::identity;
use crate::paths::{join, Platform};
use rustright_core::layout::{BUILD_DIR, LEGACY_BUILD_DIR};
use std::collections::BTreeMap;

/// Which default the Windows control root uses when nothing overrides it.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum WindowsControlDefault {
    /// The data root (`D:\.rustright`, or `D:\.rightkit-managed` on the legacy layout), the pre-#54 layout; only an explicit option selects it.
    Legacy,
    /// `%LOCALAPPDATA%\RustRight\build-control` (`...\RightKit\build-control` on the legacy layout; architecture §15), the default.
    #[default]
    LocalAppData,
}

/// Which generation of the managed layout the defaults name (`docs/contracts/managed-roots.md`, input `layout`).
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum RootsLayout {
    /// The RustRight layout: data root `.rustright`, control root `RustRight/build-control`, RightKit's gate data in its own root, the build
    /// directory `build-control`. The default of every pure resolution.
    #[default]
    RustRight,
    /// The layout before the managed-roots migration: one data root `.rightkit-managed` for everything, control root `RightKit/build-control`, build
    /// directory `rightkit-build-control`. A host that has not migrated is on it.
    Legacy,
}

/// The environment and host facts that root resolution reads. Tests build this
/// directly; production uses [`RootOptions::from_process`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RootOptions {
    pub env: BTreeMap<String, String>,
    pub platform: Platform,
    /// The user's home directory.
    pub home: String,
    pub control_root: Option<String>,
    pub data_root: Option<String>,
    /// RightKit's gate root, when explicit (see [`ManagedRoots::gate_root`]).
    pub gate_root: Option<String>,
    pub client_root: Option<String>,
    /// The runtime root, when explicit (see [`ManagedRoots::runtime_root`]).
    pub runtime_root: Option<String>,
    pub windows_control_default: WindowsControlDefault,
    /// The layout the platform defaults name. [`RootOptions::new`] gives [`RootsLayout::RustRight`] (the contract's pure default);
    /// [`RootOptions::from_process`] detects the host's.
    pub layout: RootsLayout,
}

impl RootOptions {
    pub fn new(platform: Platform, home: impl Into<String>, env: BTreeMap<String, String>) -> Self {
        Self {
            env,
            platform,
            home: home.into(),
            control_root: None,
            data_root: None,
            gate_root: None,
            client_root: None,
            runtime_root: None,
            windows_control_default: WindowsControlDefault::default(),
            layout: RootsLayout::default(),
        }
    }

    /// Reads the real process environment and home directory for the given platform. For this host's own platform the layout is detected
    /// ([`detect_layout`]): a host that still has only the pre-migration layout resolves the old names, so nothing is stranded until the
    /// installer's migration moves it.
    pub fn from_process(platform: Platform) -> Self {
        let env: BTreeMap<String, String> = std::env::vars().collect();
        let home = process_home(platform);
        let mut options = Self::new(platform, home, env);
        if platform == Platform::host() {
            options.layout = detect_layout(&options, &|path| std::path::Path::new(path).is_dir());
        }
        options
    }
}

/// The layout a host is on, read from the file system through `is_dir`: [`RootsLayout::RustRight`] when `<data root>/build-control` exists,
/// else [`RootsLayout::Legacy`] when only the legacy `<data root>/rightkit-build-control` exists, else (a fresh host, or a root that holds neither)
/// [`RootsLayout::RustRight`]. The data root is the one `options` resolve to under each layout. The installer's migration renames the legacy build
/// directory in one step, so a host is never on both.
pub fn detect_layout(options: &RootOptions, is_dir: &dyn Fn(&str) -> bool) -> RootsLayout {
    let mut probe = options.clone();
    probe.layout = RootsLayout::RustRight;
    let current = resolve_managed_roots(&probe);
    if is_dir(&join(options.platform, &current.data_root, &[BUILD_DIR])) {
        return RootsLayout::RustRight;
    }
    probe.layout = RootsLayout::Legacy;
    let previous = resolve_managed_roots(&probe);
    if is_dir(&join(options.platform, &previous.data_root, &[LEGACY_BUILD_DIR])) {
        return RootsLayout::Legacy;
    }
    RootsLayout::RustRight
}

/// The home directory root resolution starts from. On a Unix host resolving for that host it is the account's home from the user database
/// ([`account_home`]), never `HOME`: a profile session whose `HOME` points elsewhere must not move the control and runtime roots (#193).
/// Explicit options and `RUSTRIGHT_*` keys keep precedence over it. Where the database gives none (and on Windows, whose managed roots are fixed
/// drive paths) it falls back to `HOME`/`USERPROFILE`, empty when unset.
pub fn process_home(platform: Platform) -> String {
    if !platform.is_windows() && platform == Platform::host() {
        if let Some(home) = account_home() {
            return home;
        }
    }
    std::env::var(if platform.is_windows() { "USERPROFILE" } else { "HOME" }).unwrap_or_default()
}

/// The effective user's home directory from the user database (`getpwuid_r`), never from the environment. `None` when the database has no entry.
#[cfg(unix)]
pub fn account_home() -> Option<String> {
    use std::ffi::CStr;
    let mut buffer = vec![0 as libc::c_char; 16 * 1024];
    let mut entry: libc::passwd = unsafe { std::mem::zeroed() };
    let mut found: *mut libc::passwd = std::ptr::null_mut();
    // SAFETY: every pointer refers to a live local of the stated size; on success `found` points at `entry`, whose strings live in `buffer`.
    let status = unsafe { libc::getpwuid_r(libc::geteuid(), &mut entry, buffer.as_mut_ptr(), buffer.len(), &mut found) };
    if status != 0 || found.is_null() || entry.pw_dir.is_null() {
        return None;
    }
    // SAFETY: `pw_dir` is a NUL-terminated string inside `buffer`, which outlives this read.
    let home = unsafe { CStr::from_ptr(entry.pw_dir) }.to_string_lossy().into_owned();
    (!home.is_empty()).then_some(home)
}

/// Windows: the account's profile folder from the operating system (`GetUserProfileDirectoryW` on this process's token), never from `USERPROFILE`.
/// `None` when Windows gives none. [`process_home`] does not use it: the commands that resolve roots from the environment are unchanged. A reader that
/// must find the installed broker whatever session it runs in (the installer's `installed_broker`) does, with [`with_account_folders`]: an agent chat
/// runs with `USERPROFILE`, `LOCALAPPDATA` and `APPDATA` pointed at its own profile folder (H3, H4).
#[cfg(windows)]
pub fn account_home() -> Option<String> {
    use windows_sys::Win32::Foundation::{CloseHandle, HANDLE};
    use windows_sys::Win32::Security::TOKEN_QUERY;
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};
    use windows_sys::Win32::UI::Shell::GetUserProfileDirectoryW;
    let mut token: HANDLE = std::ptr::null_mut();
    // SAFETY: this process's pseudo-handle is always valid; `token` is a live local the call writes an open handle into on success.
    if unsafe { OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) } == 0 {
        return None;
    }
    let mut length: u32 = 0;
    // SAFETY: a null buffer with a zero length asks for the length needed, in characters with the terminating NUL; nothing is written but `length`.
    unsafe { GetUserProfileDirectoryW(token, std::ptr::null_mut(), &mut length) };
    let mut buffer = vec![0u16; length as usize];
    // SAFETY: `buffer` holds `length` characters, the size the call is told; `token` is the handle opened above.
    let found = length > 0 && unsafe { GetUserProfileDirectoryW(token, buffer.as_mut_ptr(), &mut length) } != 0;
    // SAFETY: `token` was opened above and is closed exactly once.
    unsafe { CloseHandle(token) };
    let end = buffer.iter().position(|unit| *unit == 0).unwrap_or(buffer.len());
    let home = String::from_utf16(&buffer[..end]).ok()?;
    (found && !home.is_empty()).then_some(home)
}

/// Neither Unix nor Windows: no account lookup.
#[cfg(not(any(unix, windows)))]
pub fn account_home() -> Option<String> {
    None
}

/// `env` with the three Windows profile variables root resolution reads (`USERPROFILE`, `LOCALAPPDATA`, `APPDATA`) set from the account's profile
/// folder `home`, whatever the session had: the folders are the default ones under the profile (`AppData\Local`, `AppData\Roaming`). An account whose
/// folders were moved elsewhere is not found this way, and a reader that depends on it then finds no installed broker. Names are matched without
/// regard to case, as Windows matches them.
pub fn with_account_folders(mut env: BTreeMap<String, String>, home: &str) -> BTreeMap<String, String> {
    env.retain(|name, _| !["USERPROFILE", "LOCALAPPDATA", "APPDATA"].iter().any(|profile| name.eq_ignore_ascii_case(profile)));
    env.insert("USERPROFILE".to_owned(), home.to_owned());
    env.insert("LOCALAPPDATA".to_owned(), join(Platform::Windows, home, &["AppData", "Local"]));
    env.insert("APPDATA".to_owned(), join(Platform::Windows, home, &["AppData", "Roaming"]));
    env
}

/// Resolved managed locations. Field names are part of the shared fixture contract.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ManagedRoots {
    pub control_root: String,
    /// RustRight's data root: everything the broker and the installer own (`build-control`, `state`, `logs`, `receipts`, `snapshot-leases`,
    /// `snapshot-requests`, `attestation`, `tmp`, `agent-bin`, `agent-policy`, `zig`, `ownership-install`, ...).
    pub data_root: String,
    /// RightKit's gate root: `snapshots`, `trusted-gates`, `pins`, `build-ownership`, `scan-tools`, `checkers`, `runs`. The broker reads
    /// `<gate_root>/snapshots` to bind a snapshot. Equal to the data root on the legacy layout and whenever a data root is named without a gate root.
    pub gate_root: String,
    /// `<data_root>/build-control` (`rightkit-build-control` on the legacy layout): the broker's targets, compiler cache, `ws`, logs and events.
    pub build_control: String,
    /// `<data_root>/agent-bin`, the agent directory every app's PATH reaches (directly, or through the forwarding link at [`Self::forwarded_agent_bin`]).
    pub shared_agent_bin: String,
    /// `<gate_root>/agent-bin`: the pre-migration PATH entry. After the installer's migration it is a link to [`Self::shared_agent_bin`].
    pub forwarded_agent_bin: String,
    /// The pre-rename data root, pinned: `/Volumes/D/.rightkit-managed` (`D:\.rightkit-managed` on Windows) on every platform. Not a default.
    pub legacy_root: String,
    /// The live runtime directory (`<control>/runtime`); the name is the wire key `runtimeCurrent`, kept for compatibility.
    pub runtime_current: String,
    /// The directory holding the live `runtime/` and its siblings `runtime.next` and `runtime.previous`. It is at its final
    /// RustRight path and independent of the control root: explicit option, else `RUSTRIGHT_RUNTIME_ROOT`, else
    /// `~/Library/Application Support/RustRight` (macOS) or `%LOCALAPPDATA%\RustRight` (Windows), else the control root. Not part
    /// of the shared fixtures.
    pub runtime_root: String,
    /// The live runtime directory the installer swaps into and every client and shim runs: `<runtime_root>/runtime`.
    /// It supersedes `runtime_current` (`<control>/runtime`), which stays as the wire key of the shared contract and
    /// is where a host not yet cut over still has its runtime.
    pub live_runtime: String,
    pub config_path: String,
    /// `None` on Windows, where the broker listens on a named pipe.
    pub socket: Option<String>,
    pub logs: String,
    pub agent_bin: String,
    pub agent_policy: String,
    pub ownership_install: String,
    pub signing_agent: String,
    /// The canonical default `broker.stateFile`: `<control_root>/state/broker.json`, what the installer writes today
    /// (`install/bootstrap.rs`). It is always below the control root, as `config.rs` requires of `broker.stateFile`.
    /// A default for callers to derive or compare against, never a rewrite of a declared config value. Not part of the shared fixtures.
    pub state_file: String,
    /// The canonical default `broker.receiptsDir`: `<data_root>/build-control/receipts` (`rightkit-build-control` on the legacy layout), where the broker's state writes
    /// receipts (`rustright_state::receipts_dir`) and what the installer writes (`install/bootstrap.rs`). It is always below the data root (`broker.externalRoot.path`), as `config.rs` requires of
    /// `broker.receiptsDir`; on Windows-legacy and `Other` the control root is the data root, so it is below both. Not part of the shared fixtures.
    pub receipts_dir: String,
}

/// The canonical default `broker.stateFile` for a control root: `<control_root>/state/broker.json`.
/// Use this when only a declared control root is known (it needs no [`RootOptions`]).
pub fn default_state_file(platform: Platform, control_root: &str) -> String {
    join(platform, control_root, &["state", "broker.json"])
}

/// The canonical default `broker.receiptsDir` for a data root (`broker.externalRoot.path`): `<data_root>/build-control/receipts`,
/// where the broker writes them. `<data_root>/receipts` was the default until 2026-11-04 and nothing ever wrote there (audit F07).
pub fn default_receipts_dir(platform: Platform, data_root: &str) -> String {
    join(platform, data_root, &[BUILD_DIR, "receipts"])
}

fn env_value<'a>(env: &'a BTreeMap<String, String>, key: &str) -> Option<&'a str> {
    env.get(key).map(String::as_str).filter(|value| !value.is_empty())
}

/// The value of `RUSTRIGHT_<name>`, else of its legacy `RIGHTKIT_<name>` spelling. Shared with `storage_root`.
pub(crate) fn env_named<'a>(env: &'a BTreeMap<String, String>, name: &str) -> Option<&'a str> {
    // legacy RightKit spelling: removed by task L-1
    env_value(env, &format!("RUSTRIGHT_{name}")).or_else(|| env_value(env, &format!("RIGHTKIT_{name}")))
}

fn legacy_root(platform: Platform) -> &'static str {
    if platform.is_windows() {
        r"D:\.rightkit-managed"
    } else {
        "/Volumes/D/.rightkit-managed"
    }
}

/// The data root of RightKit's pre-migration layout, which is also the gate root's default: the legacy root on macOS and Windows (the managed
/// platforms), and on every other platform the account's own state directory `<home>/.local/state/rightkit`, never the Mac volume
/// `/Volumes/D/.rightkit-managed`. There is no `XDG_STATE_HOME` lookup, and an unknown (empty) home gives the relative `.local/state/rightkit`.
/// `legacy_root` stays the pre-rename name the shared fixtures pin on every platform; it is not this default.
fn previous_data_root(platform: Platform, home: &str) -> String {
    match platform {
        Platform::Darwin | Platform::Windows => legacy_root(platform).to_string(),
        Platform::Other => join(platform, home, &[".local", "state", "rightkit"]),
    }
}

/// The data root of a host that names none. [`RootsLayout::RustRight`]: `/Volumes/D/.rustright` on macOS, `D:\.rustright` on Windows and
/// `<home>/.local/state/rustright` elsewhere. [`RootsLayout::Legacy`]: [`previous_data_root`].
fn default_data_root(platform: Platform, home: &str, layout: RootsLayout) -> String {
    match (layout, platform) {
        (RootsLayout::Legacy, _) => previous_data_root(platform, home),
        (RootsLayout::RustRight, Platform::Darwin | Platform::Windows) => identity::renamed::data_root(platform),
        (RootsLayout::RustRight, Platform::Other) => join(platform, home, &[".local", "state", "rustright"]),
    }
}

/// Resolves the managed roots. Explicit options win over the environment, and the environment
/// wins over the platform defaults.
pub fn resolve_managed_roots(options: &RootOptions) -> ManagedRoots {
    let platform = options.platform;
    let env = &options.env;
    let home = options.home.as_str();

    let legacy_layout = options.layout == RootsLayout::Legacy;
    let named_data_root = options.data_root.clone().or_else(|| env_named(env, "DATA_ROOT").or_else(|| env_named(env, "MANAGED_ROOT")).or_else(|| env_named(env, "EXTERNAL_ROOT")).map(str::to_string));
    let data_root = named_data_root.clone().unwrap_or_else(|| default_data_root(platform, home, options.layout));
    // RightKit's gate data: explicit, else `RUSTRIGHT_GATE_ROOT` (or its legacy spelling), else the data root when one was named (a lab or test names
    // one root for everything), else RightKit's own default root. The legacy layout has one root.
    let gate_root = if legacy_layout {
        data_root.clone()
    } else {
        options.gate_root.clone().or_else(|| env_named(env, "GATE_ROOT").map(str::to_string)).or(named_data_root).unwrap_or_else(|| previous_data_root(platform, home))
    };
    let leaf = if legacy_layout { LEGACY_BUILD_DIR } else { BUILD_DIR };
    let control_root = options.control_root.clone().or_else(|| env_named(env, "CONTROL_ROOT").map(str::to_string)).unwrap_or_else(|| match platform {
        // The Mac control plane lives on the internal disk. Bulk data stays on the external volume.
        Platform::Darwin if legacy_layout => join(platform, home, &["Library", "Application Support", "RightKit", "build-control"]),
        Platform::Darwin => identity::renamed::control_root(platform, home),
        Platform::Windows if options.windows_control_default == WindowsControlDefault::Legacy => data_root.clone(),
        Platform::Windows if legacy_layout => identity::legacy::windows_default_control_root(platform, home, env_value(env, "LOCALAPPDATA")),
        Platform::Windows => identity::windows_default_control_root(platform, home, env_value(env, "LOCALAPPDATA")),
        Platform::Other => data_root.clone(),
    });

    // The Mac signing agent already lives on the internal disk; moving it would force a re-provision.
    let signing_agent = match platform {
        Platform::Darwin => join(platform, home, &["Library", "Application Support", "Orthic Labs", "shared", "signing-agent"]),
        _ => join(platform, &control_root, &["signing-agent"]),
    };
    let socket = (!platform.is_windows()).then(|| join(platform, &control_root, &["broker.sock"]));
    let runtime_root = options
        .runtime_root
        .clone()
        .or_else(|| env_value(env, crate::identity::RUNTIME_ROOT_ENV).map(str::to_string))
        .or_else(|| crate::identity::default_runtime_root(platform, home, env_value(env, "LOCALAPPDATA")))
        .unwrap_or_else(|| control_root.clone());

    ManagedRoots {
        state_file: default_state_file(platform, &control_root),
        receipts_dir: join(platform, &data_root, &[leaf, "receipts"]),
        build_control: join(platform, &data_root, &[leaf]),
        shared_agent_bin: join(platform, &data_root, &["agent-bin"]),
        forwarded_agent_bin: join(platform, &gate_root, &["agent-bin"]),
        live_runtime: join(platform, &runtime_root, &["runtime"]),
        runtime_root,
        runtime_current: join(platform, &control_root, &["runtime"]),
        config_path: join(platform, &control_root, &["config.json"]),
        logs: join(platform, &control_root, &["logs"]),
        // Windows keeps the shims on the data root: agents' PATH and the broker's job PATH name `<data root>\agent-bin` (service.rs; `D:\.rightkit-managed\agent-bin`
        // before the managed-roots migration, where it is a forwarding link now), and the split migration leaves it there (#54).
        agent_bin: if platform.is_windows() { join(platform, &data_root, &["agent-bin"]) } else { join(platform, &control_root, &["agent-bin"]) },
        agent_policy: join(platform, &control_root, &["agent-policy"]),
        ownership_install: join(platform, &control_root, &["ownership-install"]),
        legacy_root: legacy_root(platform).to_string(),
        socket,
        signing_agent,
        control_root,
        data_root,
        gate_root,
    }
}

/// The control root and runtime root of the broker installed on a Windows host whose platform defaults do not describe it, read through `is_file`.
///
/// The defaults name `%LOCALAPPDATA%` for both roots (the internal-drive layout, rustright#54). A host from before it keeps its control root on the
/// data drive and its runtime at `D:\.rustright` (the Dell on 2026-11-17: `D:\.rightkit-managed\config.json`, `D:\.rustright\runtime`), and nothing in
/// its environment says so. The control root is the first candidate root that holds `config.json`, the rule pipe discovery already uses
/// ([`managed_control_candidates`], [`configured_windows_pipe`]); the runtime root is the default one when that control root is a `%LOCALAPPDATA%`
/// one, else `D:\.rustright`.
///
/// `None`, and so no change, when the platform is not Windows; when a control, data or runtime root is named by option or environment (a lab or a
/// test keeps the roots it names); when the defaults already hold a `config.json`; or when no candidate does.
pub fn installed_windows_roots(options: &RootOptions, is_file: &dyn Fn(&str) -> bool) -> Option<(String, String)> {
    let env = &options.env;
    let named = options.control_root.is_some()
        || options.data_root.is_some()
        || options.runtime_root.is_some()
        || ["CONTROL_ROOT", "DATA_ROOT", "MANAGED_ROOT", "EXTERNAL_ROOT"].iter().any(|name| env_named(env, name).is_some())
        || env_value(env, identity::RUNTIME_ROOT_ENV).is_some();
    if !options.platform.is_windows() || named {
        return None;
    }
    let config_in = |root: &str| is_file(&join(options.platform, root, &["config.json"]));
    if config_in(&resolve_managed_roots(options).control_root) {
        return None;
    }
    let control_root = managed_control_candidates(options).into_iter().find(|root| config_in(root))?;
    let under = |layout: RootsLayout| resolve_managed_roots(&RootOptions { layout, ..options.clone() });
    let (current, previous) = (under(RootsLayout::RustRight), under(RootsLayout::Legacy));
    let internal_drive = control_root == current.control_root || control_root == previous.control_root;
    let runtime_root = if internal_drive { current.runtime_root } else { identity::legacy::WINDOWS_RUNTIME_ROOT.to_owned() };
    Some((control_root, runtime_root))
}

/// `options` naming the roots [`installed_windows_roots`] finds; unchanged when it finds none.
pub fn with_installed_windows_roots(mut options: RootOptions, is_file: &dyn Fn(&str) -> bool) -> RootOptions {
    if let Some((control_root, runtime_root)) = installed_windows_roots(&options, is_file) {
        options.control_root = Some(control_root);
        options.runtime_root = Some(runtime_root);
    }
    options
}

/// Candidate roots for broker socket discovery, in priority order and without duplicates.
pub fn managed_control_candidates(options: &RootOptions) -> Vec<String> {
    let env = &options.env;
    let raw: Vec<Option<String>> = if matches!(options.platform, Platform::Darwin | Platform::Windows) {
        // Both layouts are tried, the RustRight roots first: a host that migrated its roots (`rustright-install cutover --migrate-managed-roots`) has
        // its broker there, and a host that has not has it at the old ones. The old paths of a migrated host are forwarding links, so they
        // still reach it. A path a host does not have is skipped by the probe.
        let home_known = options.platform.is_windows() || !options.home.is_empty();
        let mut current = options.clone();
        current.layout = RootsLayout::RustRight;
        let current = resolve_managed_roots(&current);
        let mut previous = options.clone();
        previous.layout = RootsLayout::Legacy;
        let previous = resolve_managed_roots(&previous);
        let previous_control = home_known.then(|| previous.control_root.clone());
        vec![Some(current.control_root), Some(current.data_root), options.client_root.clone(), previous_control, Some(previous.data_root), Some(current.legacy_root)]
    } else {
        vec![
            options.control_root.clone(),
            env_named(env, "CONTROL_ROOT").map(str::to_string),
            options.data_root.clone(),
            env_named(env, "DATA_ROOT").map(str::to_string),
            env_named(env, "MANAGED_ROOT").map(str::to_string),
            env_named(env, "EXTERNAL_ROOT").map(str::to_string),
            options.client_root.clone(),
        ]
    };
    let mut seen = Vec::new();
    for root in raw.into_iter().flatten().filter(|root| !root.is_empty()) {
        if !seen.contains(&root) {
            seen.push(root);
        }
    }
    seen
}

/// Finds the broker socket. An explicit `RUSTRIGHT_BUILD_BROKER_SOCKET` is authoritative and
/// is returned without touching the filesystem, except that on Windows the pre-rename pipe (still named by
/// processes started before the cutover renamed it) means the broker's pipe. Windows never has a socket path.
pub fn discover_broker_socket(options: &RootOptions, exists: &dyn Fn(&str) -> bool) -> Option<String> {
    if let Some(explicit) = env_named(&options.env, "BUILD_BROKER_SOCKET") {
        if options.platform.is_windows() && explicit.eq_ignore_ascii_case(identity::legacy::WINDOWS_PIPE) {
            return Some(identity::WINDOWS_PIPE.to_owned());
        }
        return Some(explicit.to_string());
    }
    if options.platform.is_windows() {
        // GB-63: a Windows host has no socket file, but it has an endpoint: the pipe its installed config names (a custom or migrated name is
        // never ignored), else the canonical RustRight pipe the installer enforces. A shell with no environment still finds the broker.
        return Some(configured_windows_pipe(&managed_control_candidates(options)).unwrap_or_else(|| identity::WINDOWS_PIPE.to_owned()));
    }
    managed_control_candidates(options).into_iter().map(|root| join(Platform::Other, &root, &["broker.sock"])).find(|socket| exists(socket))
}

/// The `windowsPipe` an installed broker config names, read from `config.json` in the first candidate root that has a valid one. A pre-rename name maps
/// to the canonical pipe. Only a `\\.\pipe\<name>` path is accepted: anything else is not an endpoint and is ignored.
pub fn configured_windows_pipe(roots: &[String]) -> Option<String> {
    roots.iter().find_map(|root| {
        let text = std::fs::read_to_string(std::path::Path::new(root).join("config.json")).ok()?;
        let value: serde_json::Value = serde_json::from_str(&text).ok()?;
        let pipe = value.get("windowsPipe")?.as_str()?;
        let name = pipe.strip_prefix(r"\\.\pipe\")?;
        if name.is_empty() || name.contains(['\\', '/']) {
            return None;
        }
        Some(if pipe.eq_ignore_ascii_case(identity::legacy::WINDOWS_PIPE) { identity::WINDOWS_PIPE.to_owned() } else { pipe.to_owned() })
    })
}

#[cfg(test)]
mod installed_windows_roots_tests {
    use super::*;

    /// A Windows host whose chat session redirects `USERPROFILE` and `LOCALAPPDATA` to a profile folder, as the Dell's agent chats do.
    fn redirected_windows() -> RootOptions {
        let home = r"C:\Users\adrds\ClaudeProfiles\claude-b\home";
        let env = [("LOCALAPPDATA".to_owned(), format!(r"{home}\AppData\Local"))].into_iter().collect();
        RootOptions::new(Platform::Windows, home, env)
    }

    const DELL_CONFIG: &str = r"D:\.rightkit-managed\config.json";

    #[test]
    fn a_host_from_before_the_internal_drive_layout_is_found_on_its_data_drive() {
        // The Dell, read on 2026-11-17: the only config.json is D:\.rightkit-managed\config.json; the runtime is D:\.rustright\runtime.
        let found = installed_windows_roots(&redirected_windows(), &|path| path == DELL_CONFIG);
        assert_eq!(found, Some((r"D:\.rightkit-managed".to_owned(), r"D:\.rustright".to_owned())));
        let roots = resolve_managed_roots(&with_installed_windows_roots(redirected_windows(), &|path| path == DELL_CONFIG));
        assert_eq!((roots.config_path.as_str(), roots.live_runtime.as_str()), (DELL_CONFIG, r"D:\.rustright\runtime"));
    }

    #[test]
    fn nothing_changes_when_the_defaults_hold_a_config_or_no_root_does() {
        let options = redirected_windows();
        let default_config = resolve_managed_roots(&options).config_path;
        assert_eq!(installed_windows_roots(&options, &|path| path == default_config || path == DELL_CONFIG), None);
        assert_eq!(installed_windows_roots(&options, &|_| false), None);
        assert_eq!(with_installed_windows_roots(options.clone(), &|_| false), options);
    }

    #[test]
    fn the_accounts_folders_replace_a_sessions_redirected_ones_whatever_their_case() {
        let session = [("UserProfile", r"C:\Users\a\profiles\chat"), ("LocalAppData", r"C:\Users\a\profiles\chat\AppData\Local"), ("APPDATA", "x"), ("PATH", "p")];
        let env = with_account_folders(session.iter().map(|(name, value)| ((*name).to_owned(), (*value).to_owned())).collect(), r"C:\Users\a");
        let expected = [("APPDATA", r"C:\Users\a\AppData\Roaming"), ("LOCALAPPDATA", r"C:\Users\a\AppData\Local"), ("PATH", "p"), ("USERPROFILE", r"C:\Users\a")];
        let expected: BTreeMap<String, String> = expected.iter().map(|(name, value)| ((*name).to_owned(), (*value).to_owned())).collect();
        assert_eq!(env, expected);
        // With them, a host on the internal-drive layout is found from a redirected session: its config is under the real profile.
        let options = RootOptions::new(Platform::Windows, r"C:\Users\a", env);
        assert_eq!(resolve_managed_roots(&options).config_path, r"C:\Users\a\AppData\Local\RustRight\build-control\config.json");
    }

    #[cfg(windows)]
    #[test]
    fn windows_names_the_accounts_profile_folder() {
        let home = account_home().expect("Windows names the profile folder of the account running the test");
        assert!(std::path::Path::new(&home).is_dir(), "{home}");
    }

    #[test]
    fn a_named_root_or_another_platform_is_left_alone() {
        let found = |options: &RootOptions| installed_windows_roots(options, &|path| path == DELL_CONFIG);
        for name in ["RUSTRIGHT_CONTROL_ROOT", "RIGHTKIT_DATA_ROOT", "RUSTRIGHT_MANAGED_ROOT", "RUSTRIGHT_EXTERNAL_ROOT", "RUSTRIGHT_RUNTIME_ROOT"] {
            let mut options = redirected_windows();
            options.env.insert(name.to_owned(), r"D:\lab".to_owned());
            assert_eq!(found(&options), None, "{name}");
        }
        let lab = || Some(r"D:\lab".to_owned());
        assert_eq!(found(&RootOptions { control_root: lab(), ..redirected_windows() }), None);
        assert_eq!(found(&RootOptions { data_root: lab(), ..redirected_windows() }), None);
        assert_eq!(found(&RootOptions { runtime_root: lab(), ..redirected_windows() }), None);
        assert_eq!(found(&RootOptions::new(Platform::Darwin, "/Users/a", BTreeMap::new())), None);
    }
}
