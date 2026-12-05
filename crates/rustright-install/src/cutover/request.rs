//! The cutover request: the parsed arguments, the candidate config of `--config-next`, and the command line that builds them.

use super::*;

/// Parsed, validated cutover inputs.
#[derive(Debug, Clone)]
pub struct CutoverRequest {
    pub platform: Platform,
    pub config_path: PathBuf,
    pub data_root: PathBuf,
    /// Root holding the approval record, the fence, the config, the service definition and `agent-bin`. Defaults to
    /// the data root. A host not yet cut over to the runtime root still has its runtime here.
    pub control_root: PathBuf,
    /// Root holding the live `runtime/` and its siblings `runtime.next`, `runtime.previous` (only during a cutover,
    /// removed at the commit) and `runtime.failed` (a refused candidate, removed by the next committed cutover), and
    /// the rollback journal. It is at its final RustRight path (macOS `~/Library/Application Support/RustRight`,
    /// Windows `D:\.rustright`) and does not move with the control or data root. The first cutover moves the runtime a host
    /// still has under the control root into `<runtime_root>/runtime.previous` for the swap; the commit removes it.
    pub runtime_root: PathBuf,
    /// `unixSocket` on POSIX, `windowsPipe` on Windows. Must match the config.
    pub endpoint: String,
    pub version: String,
    pub source_revision: String,
    pub broker_binary: PathBuf,
    /// macOS: the pre-signed `RustRight Broker.app` (`broker_binary` is its executable).
    pub broker_bundle: Option<PathBuf>,
    pub broker_sha256: String,
    pub client_binary: PathBuf,
    pub client_sha256: String,
    /// The optional `rustright-watchdog` and its pin: both or neither. Without them the runtime ships no watchdog.
    pub watchdog_binary: Option<PathBuf>,
    pub watchdog_sha256: Option<String>,
    pub health_workspace: PathBuf,
    /// macOS only: the LaunchAgent plist and its contents, which the cutover checks before stopping.
    pub plist: Option<PathBuf>,
    /// The agent shim directory. The Rust shims are written into it at the switch.
    pub agent_bin: PathBuf,
    pub plist_contents: Option<String>,
    pub label: Option<String>,
    pub uid: Option<u32>,
    /// Windows only: the scheduled task name.
    pub task_name: Option<String>,
    pub timeout_ms: u64,
    /// Compatibility flag for callers of the retired legacy drain. Cancellation uses `cutover_grace_ms`.
    pub drain_timeout_ms: u64,
    /// Maximum time for explicit cancellation, durable terminal receipts & complete process-tree proofs.
    /// A timeout refuses before service stop; canceled work is never replayed.
    pub cutover_grace_ms: u64,
    /// Accepted for command-line compatibility and ignored: the candidate is never launched from a
    /// new path (that launch itself raised a TCC prompt, issue #47; GB-36: fixed path only).
    pub preflight_timeout_ms: u64,
    /// Snapshot captured before any config rewrite. Taken inside the cutover when absent.
    pub prior_snapshot: Option<RollbackSnapshot>,
    /// The checkout the candidate binaries were built from. Parsed as unverified; the CLI
    /// fills it in by reading the checkout, and cutover refuses unless it is clean and matches.
    pub source_checkout: PathBuf,
    pub provenance: SourceProvenance,
    /// `--config-next`: the candidate config the cutover installs in the stop window, read once when the arguments are
    /// parsed so the bytes that were validated are the bytes that are written. `None`: the live config is validated and
    /// left as it is.
    pub config_next: Option<ConfigNext>,
    /// The pre-rename names of this host (issue #91). Set only by the explicit `--migrate-roots` flag, never by
    /// detection: [`run_migrating_cutover`] then moves the old roots to the request's roots in place. `None`
    /// (the default) moves no root: the control and data roots keep their locations, because other tools share them.
    pub legacy: Option<LegacyNames>,
    /// `--split-control-root` (Windows only, rustright#54): the installed part of the broker (control state and runtime) is copied from the data volume to
    /// the internal drive in the stop window, and the build data stays. Never set by detection. See [`crate::split`].
    pub split_control: bool,
    /// `--migrate-managed-roots` (the managed-roots migration, Adrian 2026-11-04): the broker's and the installer's entries are renamed from the old data root
    /// (`.rightkit-managed`) to the new one (`.rustright`), RightKit's gate data stays, and `agent-bin` is left forwarded. Never set by detection. See
    /// [`crate::managed_move`].
    pub managed_move: bool,
    /// `--allow-unsigned` (tests and labs): a bare broker binary is not required to carry the enrolled Developer-ID identity. A bundle is never skippable.
    pub allow_unsigned: bool,
}

/// The candidate config of `--config-next`: its path and exact bytes.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConfigNext {
    pub path: PathBuf,
    pub bytes: Vec<u8>,
}

impl ConfigNext {
    /// Reads the candidate file.
    pub fn from_file(path: &Path) -> RkResult<Self> {
        let bytes = std::fs::read(path).map_err(|error| RkError::new(format!("cannot read --config-next {}: {error}", path.display())))?;
        Ok(Self { path: path.to_path_buf(), bytes })
    }

    /// The bytes the cutover installs for this candidate: its own bytes with the removed and renamed keys migrated (BR3),
    /// and the changes made.
    pub fn installed(&self) -> RkResult<(Vec<u8>, Vec<KeyChange>)> {
        migrate_key_bytes(&self.bytes).map_err(|error| RkError::new(format!("--config-next {}: {}", self.path.display(), error.message)))
    }

    /// The sha256 of the bytes that will be written, [`ConfigNext::installed`]. A candidate that cannot be migrated is
    /// refused by the validation before any caller reads this, so the candidate's own bytes are the fallback.
    pub fn sha256(&self) -> String {
        match self.installed() {
            Ok((bytes, _)) => sha256_hex(&bytes),
            Err(_) => sha256_hex(&self.bytes),
        }
    }

    /// The candidate as JSON, as the new broker will read it: the removed and renamed keys already migrated.
    pub fn value(&self) -> RkResult<Value> {
        let (bytes, _) = self.installed()?;
        let text = std::str::from_utf8(&bytes).map_err(|_| RkError::new(format!("--config-next {} is not UTF-8", self.path.display())))?;
        serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("--config-next {} is not valid JSON: {error}", self.path.display())))
    }

    /// Validates the candidate with the validator of THIS build, which the broker it installs also uses.
    pub fn validate(&self) -> RkResult<BrokerConfig> {
        rustright_config::validate_broker_config(&self.value()?).map_err(|error| RkError::new(format!("--config-next {} is invalid: {}", self.path.display(), error.message)))
    }
}

const REQUIRED_MAC: &[&str] = &[
    "config",
    "external-root",
    "source-revision",
    "source-checkout",
    "version",
    "label",
    "uid",
    "endpoint",
    "plist",
    "agent-bin",
    "health-workspace",
    "client-binary",
    "broker-sha256",
    "client-sha256",
];

const REQUIRED_WINDOWS: &[&str] = &[
    "config",
    "external-root",
    "source-revision",
    "source-checkout",
    "version",
    "task-name",
    "agent-bin",
    "endpoint",
    "health-workspace",
    "broker-binary",
    "client-binary",
    "broker-sha256",
    "client-sha256",
];

/// Parses `--name value` pairs for the platform's cutover. Node `parseMacOSCutoverArgs` and
/// `parseWindowsCutoverArgs`. Source-package and tree-digest flags are gone: the binaries
/// and their digests are the bundle.
pub fn parse_cutover_args(argv: &[String], platform: Platform) -> RkResult<CutoverRequest> {
    // `--migrate-roots` is a switch, not a `--name value` pair: the explicit opt-in to the root migration.
    let mut pairs: Vec<String> = argv.to_vec();
    let migrate_roots = take_switch(&mut pairs, "--migrate-roots");
    let split_control = take_switch(&mut pairs, "--split-control-root");
    let managed_move = take_switch(&mut pairs, "--migrate-managed-roots");
    if migrate_roots {
        return Err(RkError::new(
            "--migrate-roots is retired: it renamed a whole root, which would carry RightKit's gate data (snapshots, trusted-gates, pins, ...) out of .rightkit-managed. Use --migrate-managed-roots, which renames only the entries the broker and the installer own",
        ));
    }
    let argv = pairs.as_slice();
    let required = if platform == Platform::Windows { REQUIRED_WINDOWS } else { REQUIRED_MAC };
    let mut optional = vec![
        "control-root",
        "runtime-root",
        "config-next",
        "timeout-ms",
        "drain-timeout-ms",
        "cutover-grace-ms",
        "preflight-timeout-ms",
        "legacy-external-root",
        "legacy-control-root",
        "legacy-label",
        "legacy-plist",
        "legacy-task-name",
        "legacy-runtime-root",
        "watchdog-binary",
        "watchdog-sha256",
    ];
    if platform != Platform::Windows {
        optional.extend(["broker-binary", "broker-bundle"]);
    }
    let mut values = std::collections::BTreeMap::<String, String>::new();
    let mut index = 0;
    while index < argv.len() {
        let flag = &argv[index];
        let Some(name) = flag.strip_prefix("--") else {
            return Err(RkError::new("cutover arguments must be --name value pairs"));
        };
        let value = argv.get(index + 1).ok_or_else(|| RkError::new("cutover arguments must be --name value pairs"))?;
        if !(required.contains(&name) || optional.contains(&name)) || values.contains_key(name) {
            return Err(RkError::new(format!("unknown or duplicate cutover argument: {flag}")));
        }
        values.insert(name.to_owned(), value.clone());
        index += 2;
    }
    for name in required {
        if !values.contains_key(*name) {
            return Err(RkError::new(format!("--{name} is required")));
        }
    }
    let get = |name: &str| values.get(name).cloned();
    if platform != Platform::Windows && values.contains_key("broker-binary") == values.contains_key("broker-bundle") {
        return Err(RkError::new("exactly one of --broker-binary (bare, labs) or --broker-bundle (signed RustRight Broker.app) is required"));
    }
    let broker_bundle = match get("broker-bundle") {
        Some(path) => Some(absolute(Some(path), "broker-bundle")?),
        None => None,
    };
    let broker_binary = match &broker_bundle {
        Some(bundle) => bundle.join(crate::runtime::BUNDLE_EXECUTABLE_REL),
        None => absolute(get("broker-binary"), "broker-binary")?,
    };
    let timeout_ms = parse_u64(get("timeout-ms"), 180_000, "--timeout-ms")?;
    if timeout_ms < 100 {
        return Err(RkError::new("--timeout-ms must be an integer of at least 100"));
    }
    let drain_timeout_ms = parse_u64(get("drain-timeout-ms"), 0, "--drain-timeout-ms")?;
    let cutover_grace_ms = parse_u64(get("cutover-grace-ms"), DEFAULT_CUTOVER_GRACE_MS, "--cutover-grace-ms")?;
    let preflight_timeout_ms = parse_u64(get("preflight-timeout-ms"), crate::preflight::DEFAULT_PREFLIGHT_TIMEOUT_MS, "--preflight-timeout-ms")?;
    if preflight_timeout_ms < 100 {
        return Err(RkError::new("--preflight-timeout-ms must be an integer of at least 100"));
    }
    let version = get("version").unwrap_or_default();
    if !is_safe_identifier(&version) {
        return Err(RkError::new("--version must be an immutable safe identifier"));
    }
    let source_revision = get("source-revision").unwrap_or_default();
    crate::approval::validate_commit(&source_revision).map_err(|_| RkError::new("--source-revision must be a Git object digest"))?;
    for name in ["broker-sha256", "client-sha256"] {
        if !crate::fsutil::is_hex_digest(&get(name).unwrap_or_default(), 64, 64) {
            return Err(RkError::new(format!("--{name} must be a 64-character SHA-256 digest")));
        }
    }
    if values.contains_key("watchdog-binary") != values.contains_key("watchdog-sha256") {
        return Err(RkError::new("--watchdog-binary and --watchdog-sha256 are given together or not at all"));
    }
    if get("watchdog-sha256").is_some_and(|digest| !crate::fsutil::is_hex_digest(&digest, 64, 64)) {
        return Err(RkError::new("--watchdog-sha256 must be a 64-character SHA-256 digest"));
    }
    let watchdog_binary = match get("watchdog-binary") {
        Some(path) => Some(absolute(Some(path), "watchdog-binary")?),
        None => None,
    };
    let uid = if platform == Platform::Windows {
        None
    } else {
        let uid = get("uid").unwrap_or_default().parse::<u32>().map_err(|_| RkError::new("--uid must be a non-negative integer"))?;
        Some(uid)
    };
    let label = if platform == Platform::Windows {
        None
    } else {
        let label = get("label").unwrap_or_default();
        if !valid_label(&label) {
            return Err(RkError::new("--label is invalid"));
        }
        Some(label)
    };
    let task_name = if platform == Platform::Windows {
        let name = get("task-name").unwrap_or_default();
        if !valid_label(&name) {
            return Err(RkError::new("--task-name is invalid"));
        }
        Some(name)
    } else {
        None
    };
    let provenance = SourceProvenance::unverified(&source_revision);
    let source_checkout = absolute(get("source-checkout"), "source-checkout")?;
    let data_root = absolute(get("external-root"), "external-root")?;
    let control_root = match get("control-root") {
        Some(path) => absolute(Some(path), "control-root")?,
        None => data_root.clone(),
    };
    let plist = if platform == Platform::Windows { None } else { Some(absolute(get("plist"), "plist")?) };
    let home = rustright_config::managed_roots::process_home(platform);
    // The standard roots of this host: where the control and data roots are today, and where `--migrate-roots` moves them.
    let on_roots = |data: String, control: String| data_root == Path::new(&data) && control_root == Path::new(&control);
    let on_legacy_roots = on_roots(rustright_config::identity::legacy::data_root(platform), rustright_config::identity::legacy::control_root(platform, &home));
    let on_renamed_roots = on_roots(rustright_config::identity::renamed::data_root(platform), rustright_config::identity::renamed::control_root(platform, &home));
    // The runtime root is its own final path whatever the control root is, but only on the host's own roots: a lab or
    // scratch cutover defaults it to its control root, so it can never write into the real runtime root.
    let local_app_data = rustright_config::identity::process_local_app_data();
    // The internal-drive layout (rustright#54): the data root stays on `D:` (`.rightkit-managed`, or `.rustright` after the managed-roots migration), the control
    // root is the Windows default (`RustRight\build-control`, or `RightKit\build-control` before that migration).
    let split_controls = [
        rustright_config::identity::windows_default_control_root(platform, &home, local_app_data.as_deref()),
        rustright_config::identity::legacy::windows_default_control_root(platform, &home, local_app_data.as_deref()),
    ];
    let on_split_roots = platform.is_windows()
        && split_controls
            .iter()
            .any(|control| on_roots(rustright_config::identity::legacy::data_root(platform), control.clone()) || on_roots(rustright_config::identity::renamed::data_root(platform), control.clone()));
    let runtime_root = match get("runtime-root") {
        Some(path) => absolute(Some(path), "runtime-root")?,
        // A Windows host not yet migrated keeps its runtime where it is until the migration moves it.
        None if platform.is_windows() && (on_legacy_roots || on_renamed_roots) => PathBuf::from(rustright_config::identity::legacy::WINDOWS_RUNTIME_ROOT),
        None if on_legacy_roots || on_renamed_roots || on_split_roots => {
            rustright_config::identity::default_runtime_root(platform, &home, local_app_data.as_deref()).map_or_else(|| control_root.clone(), PathBuf::from)
        }
        None => control_root.clone(),
    };
    // Roots migrate only on the explicit `--migrate-managed-roots` flag (never by detection). It renames only what the broker and the installer own;
    // RightKit's gate data and other apps' leftovers stay in the old data root, which becomes the gate root. The new roots are the ones passed; on a lab
    // root a --legacy-* flag must name what moves.
    let explicit = values.keys().any(|name| name.starts_with("legacy-"));
    if explicit && !split_control && !managed_move {
        return Err(RkError::new("--legacy-* flags only apply together with --migrate-managed-roots or --split-control-root"));
    }
    if managed_move && split_control {
        return Err(RkError::new("--migrate-managed-roots and --split-control-root are separate migrations; run one cutover for each (the data roots first)"));
    }
    let legacy = if managed_move {
        if platform != Platform::Windows && home.is_empty() {
            return Err(RkError::new("--migrate-managed-roots needs HOME to find the old roots"));
        }
        if !on_renamed_roots && !on_split_roots && !explicit {
            return Err(RkError::new(
                "--migrate-managed-roots moves the old roots to --external-root and --control-root: pass the RustRight roots (/Volumes/D/.rustright, or D:\\.rustright), or name the old ones with --legacy-external-root and --legacy-control-root",
            ));
        }
        // The service keeps its name and its endpoint: only the roots change. The old roots are the defaults of the pre-migration layout.
        let mut names = layout::default_legacy_names(platform, &home, plist.as_deref());
        layout::apply_legacy_overrides(&mut names, &values);
        if platform.is_windows() {
            if !values.contains_key("legacy-control-root") {
                // One root (control state in the data root) unless the new control root is its own directory: then the host is on the internal-drive layout.
                names.control_root = if control_root == data_root {
                    names.data_root.clone()
                } else {
                    PathBuf::from(rustright_config::identity::legacy::windows_default_control_root(platform, &home, local_app_data.as_deref()))
                };
            }
            names.endpoint = rustright_config::identity::WINDOWS_PIPE.to_owned();
        }
        names.label = label.clone();
        names.plist = plist.clone();
        names.task_name = task_name.clone();
        Some(names)
    } else if split_control {
        if platform != Platform::Windows {
            return Err(RkError::new("--split-control-root is a Windows migration"));
        }
        if control_root == data_root {
            return Err(RkError::new("--split-control-root needs --control-root to name the new internal-drive root, not the data root"));
        }
        // The control state is in the data root today, and the service keeps its name and its pipe: only the roots change.
        let mut names = layout::default_legacy_names(platform, &home, plist.as_deref());
        layout::apply_legacy_overrides(&mut names, &values);
        names.data_root = data_root.clone();
        names.control_root = data_root.clone();
        names.task_name = task_name.clone();
        names.endpoint = rustright_config::identity::WINDOWS_PIPE.to_owned();
        Some(names)
    } else if platform != Platform::Windows && home.is_empty() {
        None
    } else {
        // No root moves: the old names are the roots in use. Only the service (label, plist or task name) is renamed.
        let mut names = layout::default_legacy_names(platform, &home, plist.as_deref());
        layout::apply_legacy_overrides(&mut names, &values);
        names.data_root = data_root.clone();
        names.control_root = control_root.clone();
        if !platform.is_windows() {
            names.endpoint = control_root.join("broker.sock").to_string_lossy().into_owned();
        }
        Some(names)
    };
    let config_next = match get("config-next") {
        Some(path) => Some(ConfigNext::from_file(&absolute(Some(path), "config-next")?)?),
        None => None,
    };
    Ok(CutoverRequest {
        platform,
        config_path: absolute(get("config"), "config")?,
        data_root,
        control_root,
        runtime_root,
        endpoint: get("endpoint").unwrap_or_default(),
        version,
        source_revision,
        broker_binary,
        broker_bundle,
        broker_sha256: get("broker-sha256").unwrap_or_default().to_ascii_lowercase(),
        client_binary: absolute(get("client-binary"), "client-binary")?,
        client_sha256: get("client-sha256").unwrap_or_default().to_ascii_lowercase(),
        watchdog_binary,
        watchdog_sha256: get("watchdog-sha256").map(|digest| digest.to_ascii_lowercase()),
        health_workspace: absolute(get("health-workspace"), "health-workspace")?,
        agent_bin: absolute(get("agent-bin"), "agent-bin")?,
        plist,
        plist_contents: None,
        split_control,
        managed_move,
        label,
        uid,
        task_name,
        timeout_ms,
        drain_timeout_ms,
        cutover_grace_ms,
        preflight_timeout_ms,
        prior_snapshot: None,
        source_checkout,
        provenance,
        config_next,
        legacy,
        allow_unsigned: false,
    })
}

/// Removes the bare switch `name` from `pairs` and reports whether it was there.
fn take_switch(pairs: &mut Vec<String>, name: &str) -> bool {
    match pairs.iter().position(|argument| argument == name) {
        Some(index) => {
            pairs.remove(index);
            true
        }
        None => false,
    }
}

fn parse_u64(value: Option<String>, default: u64, name: &str) -> RkResult<u64> {
    match value {
        None => Ok(default),
        Some(text) => text.parse::<u64>().map_err(|_| RkError::new(format!("{name} must be a non-negative integer"))),
    }
}

fn absolute(value: Option<String>, name: &str) -> RkResult<PathBuf> {
    let text = value.unwrap_or_default();
    let path = PathBuf::from(&text);
    if !path.is_absolute() {
        return Err(RkError::new(format!("--{name} must be an absolute path")));
    }
    Ok(path)
}

fn valid_label(value: &str) -> bool {
    value.bytes().next().is_some_and(|byte| byte.is_ascii_alphanumeric()) && value.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'.' | b'-'))
}
