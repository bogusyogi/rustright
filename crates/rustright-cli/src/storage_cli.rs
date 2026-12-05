//! The `rustright storage` subcommand, including the `STORAGE_GC` request to the broker.
//!
//! Entry point: `rustright storage <report|doctor|prune|run|xcode-args> ...`. Any error
//! prints one `STORAGE_FAILED` JSON line on stderr and exits 125.
//!
//! Behaviour:
//! - The default managed root is resolved in workstation mode only. A missing `/Volumes/D`
//!   is a refusal, never a temp fallback. A CI host must set `RUSTRIGHT_MANAGED_ROOT`.
//! - An explicit `--managed-root` skips the default root lookup entirely.
//! - Unix liveness is `kill(pid, 0)` (EPERM counts as alive) and the uid is `getuid()`. Windows
//!   asks the OS for the process at the owner PID and compares its creation time with the time
//!   the owner record was written (see `rustright_state::storage::owner_pid_alive`): a PID that
//!   started after the record belongs to a different process, so the owner is dead.
//! - `report` and `doctor` also print `hostRoots`: the managed root and where it came from, the roots this client requests
//!   (resolved once from `env` through `managed_roots`) and the roots the broker's host config declares (`externalRoot`,
//!   `controlRoot`, `stateFile`, `receiptsDir`, registered tools), compared as `rustright doctor` compares them. `storage`
//!   does not probe the broker (`brokerProbed: false`). Under `doctor`, a finding (a root conflict, an unusable host config, a
//!   missing registered tool, conflicting canonical/legacy managed-root variables) makes the exit status 1.
//! - `--trash-kind unowned` is an addition for directories under managed storage that no record
//!   owns (see `rustright_state::storage::unowned`).
//! - JSON object key order: `serde_json` maps are sorted in this build. Typed structs keep
//!   their declared field order.

use crate::cli::{endpoint, load_runtime};
use crate::client::{self, Flavor};
use crate::doctor::{roots_json, roots_report, RootFinding, ROOT_CONFLICT};
use rustright_config::managed_roots::{resolve_managed_roots, RootOptions};
use rustright_config::paths::Platform;
use rustright_config::storage_root::{managed_root_env_conflict, managed_storage_root_with_source, StorageMode, StorageRootQuery};
use rustright_core::{Clock, RkError, RkResult, SystemClock};
use rustright_protocol::{BrokerRequest, RuntimeIdentity, StorageGcRequest, BUILD_CONTROL_PROTOCOL};
use rustright_state::storage::ownership::{ownership_storage_findings_default, OwnershipFinding};
use rustright_state::storage::report::{storage_report, AppDir, StorageReport};
use rustright_state::storage::run::{is_legacy_qa_temp_root, prune_legacy_qa_temp, start_storage_run, trash_run, LegacyQaReport, RunTrashRequest, StartRun};
use rustright_state::storage::trash::{move_to_volume_trash, volume_root, TrashOptions, TrashReceipt};
use rustright_state::storage::unowned::{trash_unowned, UnownedTrashRequest};
use rustright_state::storage::xcode::{
    connected_device_versions, discover_device_versions, prune_device_support, record_device_use, run_devicectl_list, xcode_managed_args, DevicePolicy, DeviceSupportPrune,
};
use rustright_state::storage::{inside, no_symlink_path, prune_managed, resolve, Ctx, Kind, OwnerProbe, Policy, RemoveRow, RetainRow, RetentionPlan, SkipRow, RUN_MIN_AGE_MS};
use serde::Serialize;
use serde_json::{json, Value};
use std::collections::{BTreeMap, HashSet};
use std::fs;
use std::io::{self, Write};
use std::path::{Path, PathBuf};

/// The `usage` string, verbatim. Thrown for an unknown or missing command.
const USAGE: &str = "rustright storage report|doctor|prune --dry-run|--apply [--managed-root DIR] [--app NAME=DIR] [--external DIR] [--trash PATH --trash-kind run|unowned --min-age-hours 24] [--broker auto|skip] [--device-support DIR --devices-json FILE] | run --app NAME -- COMMAND [ARGS] | xcode-args --run-root DIR";

/// Flags that take one value.
const VALUE_FLAGS: &[&str] = &["--managed-root", "--app", "--external", "--trash", "--trash-kind", "--min-age-hours", "--device-support", "--devices-json", "--run-root", "--workspace", "--broker"];

/// A Trash mover: `(path, apply) -> receipt`.
pub type MoveFn<'a> = dyn Fn(&Path, bool) -> RkResult<TrashReceipt> + 'a;
/// A broker GC call: `dry_run -> receipt`.
pub type GcFn<'a> = dyn Fn(bool) -> RkResult<Value> + 'a;

/// The `storage` subcommand.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum StorageCommand {
    Report,
    Doctor,
    Prune,
    Run,
    XcodeArgs,
}

/// Parsed `storage` arguments.
#[derive(Debug, Clone)]
pub struct StorageOptions {
    pub command: StorageCommand,
    pub apps: Vec<AppDir>,
    pub external: Vec<PathBuf>,
    pub trash: Vec<PathBuf>,
    pub apply: bool,
    /// `--managed-root`. `None` means the workstation default, resolved at run time.
    pub managed_root: Option<PathBuf>,
    pub workspace: Option<PathBuf>,
    pub device_support: Option<PathBuf>,
    pub devices_json: Option<PathBuf>,
    pub run_root: Option<PathBuf>,
    /// `auto` or `skip`, as typed.
    pub broker: Option<String>,
    /// Only `run` and `unowned` are accepted; validated by [`parse_storage_args`].
    pub trash_kind: Option<String>,
    /// Already multiplied by 3,600,000.
    pub min_age_ms: Option<f64>,
    /// `run --app NAME`.
    pub app: Option<String>,
    /// Argv after `--`, for `run`.
    pub child: Vec<String>,
}

impl StorageOptions {
    fn new(command: StorageCommand) -> Self {
        Self {
            command,
            apps: Vec::new(),
            external: Vec::new(),
            trash: Vec::new(),
            apply: false,
            managed_root: None,
            workspace: None,
            device_support: None,
            devices_json: None,
            run_root: None,
            broker: None,
            trash_kind: None,
            min_age_ms: None,
            app: None,
            child: Vec::new(),
        }
    }
}

/// Injected environment for [`storage_main`].
pub struct StorageIo<'a> {
    /// Process environment: child env for `run`, `RUSTRIGHT_RUN_ROOT`, and the managed-root lookup.
    pub env: &'a BTreeMap<String, String>,
    pub clock: &'a dyn Clock,
    pub stdout: &'a mut dyn Write,
    pub stderr: &'a mut dyn Write,
    /// The broker GC call: `dry_run -> receipt`. `None` sends `STORAGE_GC` to the broker.
    pub broker_gc: Option<&'a GcFn<'a>>,
    /// The Trash mover: `(path, apply) -> receipt`. `None` uses the same-volume Trash.
    pub move_fn: Option<&'a MoveFn<'a>>,
}

/// Parses `storage` arguments.
pub fn parse_storage_args(argv: &[String], environment: &BTreeMap<String, String>) -> RkResult<StorageOptions> {
    let command = match argv.first().map(String::as_str) {
        Some("report") => StorageCommand::Report,
        Some("doctor") => StorageCommand::Doctor,
        Some("prune") => StorageCommand::Prune,
        Some("run") => StorageCommand::Run,
        Some("xcode-args") => StorageCommand::XcodeArgs,
        _ => return Err(RkError::new(USAGE)),
    };
    let mut options = StorageOptions::new(command);
    let mut seen_mode = false;
    let mut seen: HashSet<&str> = HashSet::new();
    let mut index = 1;
    while index < argv.len() {
        let flag = argv[index].as_str();
        if flag == "--" {
            options.child = argv[index + 1..].to_vec();
            break;
        }
        if flag == "--apply" || flag == "--dry-run" {
            if seen_mode {
                return Err(RkError::new("select exactly one prune mode"));
            }
            seen_mode = true;
            options.apply = flag == "--apply";
            index += 1;
            continue;
        }
        let value = argv.get(index + 1).map(String::as_str).filter(|value| !value.is_empty() && !value.starts_with("--")).filter(|_| VALUE_FLAGS.contains(&flag));
        let Some(value) = value else {
            return Err(RkError::new(format!("invalid storage option: {flag}")));
        };
        index += 2;
        match flag {
            "--external" => options.external.push(resolve(Path::new(value))?),
            "--trash" => options.trash.push(resolve(Path::new(value))?),
            "--app" if command == StorageCommand::Run => options.app = Some(value.to_string()),
            "--app" => {
                let split = value.find('=').filter(|split| *split >= 1);
                let Some(split) = split else {
                    return Err(RkError::new("--app requires NAME=DIR"));
                };
                options.apps.push(AppDir { app: value[..split].to_string(), path: resolve(Path::new(&value[split + 1..]))? });
            }
            _ => {
                if !seen.insert(flag) {
                    return Err(RkError::new(format!("duplicate option: {flag}")));
                }
                match flag {
                    "--managed-root" => options.managed_root = Some(resolve(Path::new(value))?),
                    "--device-support" => options.device_support = Some(resolve(Path::new(value))?),
                    "--devices-json" => options.devices_json = Some(resolve(Path::new(value))?),
                    "--run-root" => options.run_root = Some(resolve(Path::new(value))?),
                    "--workspace" => options.workspace = Some(resolve(Path::new(value))?),
                    "--broker" => options.broker = Some(value.to_string()),
                    "--trash-kind" => options.trash_kind = Some(value.to_string()),
                    "--min-age-hours" => options.min_age_ms = Some(js_number(value) * 3_600_000.0),
                    _ => {}
                }
            }
        }
    }

    if command == StorageCommand::Prune && !seen_mode {
        return Err(RkError::new("prune requires --dry-run or --apply"));
    }
    if command != StorageCommand::Prune && (seen_mode || !options.trash.is_empty() || options.device_support.is_some() || options.trash_kind.is_some() || options.min_age_ms.is_some()) {
        return Err(RkError::new("prune options require prune command"));
    }
    if let Some(kind) = &options.trash_kind {
        if !matches!(kind.as_str(), "run" | "unowned") || options.trash.is_empty() {
            return Err(RkError::new("--trash-kind requires run|unowned & --trash PATH"));
        }
    }
    if let Some(ms) = options.min_age_ms {
        if !ms.is_finite() || ms < 0.0 {
            return Err(RkError::new("--min-age-hours requires a nonnegative number"));
        }
    }
    if command == StorageCommand::Run && (options.app.is_none() || options.child.is_empty()) {
        return Err(RkError::new("run requires --app NAME -- COMMAND"));
    }
    if command == StorageCommand::XcodeArgs && options.run_root.is_none() {
        if let Some(value) = crate::shims::env_var(environment, "RUSTRIGHT_RUN_ROOT").filter(|value| !value.is_empty()) {
            options.run_root = Some(resolve(Path::new(value))?);
        }
    }
    if let Some(broker) = &options.broker {
        if broker != "auto" && broker != "skip" {
            return Err(RkError::new("--broker requires auto|skip"));
        }
    }
    if command == StorageCommand::XcodeArgs && options.run_root.is_none() {
        return Err(RkError::new("xcode-args requires --run-root or RUSTRIGHT_RUN_ROOT"));
    }
    Ok(options)
}

/// Parses the numbers `--min-age-hours` can carry: decimal, `Infinity`,
/// and unsigned `0x`/`0o`/`0b` integers. Anything else is NaN.
fn js_number(text: &str) -> f64 {
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return 0.0;
    }
    for (prefix, radix) in [("0x", 16), ("0X", 16), ("0o", 8), ("0O", 8), ("0b", 2), ("0B", 2)] {
        if let Some(digits) = trimmed.strip_prefix(prefix) {
            return u64::from_str_radix(digits, radix).map(|n| n as f64).unwrap_or(f64::NAN);
        }
    }
    let (sign, body) = match trimmed.strip_prefix('-') {
        Some(rest) => (-1.0, rest),
        None => (1.0, trimmed.strip_prefix('+').unwrap_or(trimmed)),
    };
    if body == "Infinity" {
        return sign * f64::INFINITY;
    }
    if body.bytes().all(|b| b.is_ascii_digit() || matches!(b, b'.' | b'e' | b'E' | b'+' | b'-')) {
        return body.parse::<f64>().map(|n| sign * n).unwrap_or(f64::NAN);
    }
    f64::NAN
}

/// Runs `storage`. Returns the process exit status. Errors are returned, not printed.
pub fn storage_main(argv: &[String], io: &mut StorageIo<'_>) -> RkResult<i32> {
    let options = parse_storage_args(argv, io.env)?;
    run_parsed(options, io)
}

/// Runs the `storage` subcommand for the CLI and returns the exit status. On error it writes
/// `STORAGE_FAILED` JSON to stderr and returns 125.
pub fn run_storage(args: &[String], environment: &BTreeMap<String, String>) -> i32 {
    let clock = SystemClock;
    let mut stdout = io::stdout();
    let mut stderr = io::stderr();
    let mut io = StorageIo { env: environment, clock: &clock, stdout: &mut stdout, stderr: &mut stderr, broker_gc: None, move_fn: None };
    match storage_main(args, &mut io) {
        Ok(code) => code,
        Err(error) => {
            let message = serde_json::to_string(&error.message).unwrap_or_else(|_| "\"\"".to_string());
            let _ = write_text(io.stderr, &format!("{{\"type\":\"STORAGE_FAILED\",\"error\":{message}}}\n"));
            125
        }
    }
}

/// Hooks used by prune, shared so the functions stay under the argument limit.
struct Hooks<'a> {
    move_fn: &'a MoveFn<'a>,
    gc: &'a GcFn<'a>,
}

/// The default broker GC: loads the runtime identity, then sends `STORAGE_GC` to the broker endpoint.
fn default_broker_gc(environment: &BTreeMap<String, String>, dry_run: bool) -> RkResult<Value> {
    let runtime = load_runtime()?;
    let url = endpoint(environment)?;
    send_storage_gc(&url, &runtime, dry_run)
}

fn run_parsed(options: StorageOptions, io: &mut StorageIo<'_>) -> RkResult<i32> {
    let (managed, managed_source) = match options.managed_root.clone() {
        Some(root) => (root, "flag"),
        None => default_managed_root(io.env)?,
    };
    // The managed root may itself be an operator alias onto another volume (the E-volume move); only that path.
    if fs::symlink_metadata(&managed).is_ok_and(|meta| meta.file_type().is_symlink()) {
        if let Ok(real) = fs::canonicalize(&managed) {
            rustright_state::storage::trust_managed_root_alias(managed.clone(), real);
        }
    }
    no_symlink_path(&managed)?;
    let mut options = options;
    if let Some(workspace) = options.workspace.clone() {
        options.apps.extend(app_list(&workspace)?);
    }

    let alive: &dyn Fn(u64) -> bool = &pid_alive;
    let probe: &dyn Fn(u64) -> OwnerProbe = &host_owner_probe;
    let temp_dir = fs::canonicalize(std::env::temp_dir()).unwrap_or_else(|_| std::env::temp_dir());
    let ctx = Ctx { now: io.clock.now_ms() as f64, alive, uid: current_uid(), temp_dir, owner_probe: owner_probe_for_host(probe) };

    // Copy the injected hooks and env out of `io` so `io` stays free for output.
    let env = io.env;
    let injected_gc = io.broker_gc;
    let injected_move = io.move_fn;
    let default_move = |path: &Path, apply: bool| {
        let options = TrashOptions { volume: None, apply, uid: ctx.uid, locate: &volume_root };
        move_to_volume_trash(&ctx, path, &options, ctx.now)
    };
    let default_gc = |dry_run: bool| default_broker_gc(env, dry_run);
    let hooks = Hooks {
        move_fn: match injected_move {
            Some(move_fn) => move_fn,
            None => &default_move,
        },
        gc: match injected_gc {
            Some(gc) => gc,
            None => &default_gc,
        },
    };

    match options.command {
        StorageCommand::Report | StorageCommand::Doctor => report(&options, &managed, managed_source, io),
        StorageCommand::XcodeArgs => xcode_args(&ctx, &options, &managed, io),
        StorageCommand::Run => run_child(&ctx, &options, &managed, io),
        StorageCommand::Prune => prune(&ctx, &options, &managed, &hooks, io),
    }
}

/// The default managed storage root, workstation mode. Never falls back to temp. Also returns where the root came from.
fn default_managed_root(environment: &BTreeMap<String, String>) -> RkResult<(PathBuf, &'static str)> {
    let system_temp = std::env::temp_dir().to_string_lossy().into_owned();
    let exists = |path: &str| Path::new(path).exists();
    let (root, source) =
        managed_storage_root_with_source(&StorageRootQuery { env: environment, platform: Platform::host(), mode: StorageMode::Workstation, exists: &exists, system_temp: &system_temp })?;
    Ok((resolve(Path::new(&root))?, source.as_str()))
}

/// The `hostRoots` object of `report` and `doctor`, and whether it holds a finding. The roots this client requests are
/// resolved once from `environment` (never from the process); the declaration is the broker's host config at the requested
/// control root. Neither says which broker is answering: `brokerProbed` is false and `rustright doctor` does the probe.
fn host_roots(environment: &BTreeMap<String, String>, managed: &Path, managed_source: &str) -> (Value, bool) {
    let platform = Platform::host();
    let home_key = if platform.is_windows() { "USERPROFILE" } else { "HOME" };
    let mut options = RootOptions::new(platform, environment.get(home_key).cloned().unwrap_or_default(), environment.clone());
    options.layout = rustright_config::detect_layout(&options, &|path| Path::new(path).is_dir());
    let mut facts = roots_report(platform, &resolve_managed_roots(&options), None, None);
    if let Some(message) = managed_root_env_conflict(environment) {
        facts.findings.push(RootFinding { code: ROOT_CONFLICT, message });
    }
    let found = !facts.findings.is_empty();
    let value = json!({ "managedRoot": { "path": managed.to_string_lossy(), "source": managed_source }, "brokerProbed": false, "roots": roots_json(&facts) });
    (value, found)
}

/// The app list: direct, non-symlink children whose name ends in `right`, case-insensitively.
fn app_list(workspace: &Path) -> RkResult<Vec<AppDir>> {
    let mut rows = Vec::new();
    for entry in read_dir(workspace)? {
        let name = entry.file_name().to_string_lossy().into_owned();
        let is_dir = entry.file_type().map_err(|e| io_error(&entry.path(), e))?.is_dir();
        if is_dir && name.to_ascii_lowercase().ends_with("right") {
            rows.push(AppDir { app: name.clone(), path: workspace.join(&name) });
        }
    }
    Ok(rows)
}

/// Reads a directory with ENOENT mapped to an empty list.
/// Entries come back sorted by name.
fn read_dir(path: &Path) -> RkResult<Vec<fs::DirEntry>> {
    let mut entries = match fs::read_dir(path) {
        Ok(entries) => entries.collect::<io::Result<Vec<_>>>().map_err(|e| io_error(path, e))?,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(e) => return Err(io_error(path, e)),
    };
    entries.sort_by_key(fs::DirEntry::file_name);
    Ok(entries)
}

fn io_error(path: &Path, error: io::Error) -> RkError {
    RkError::new(format!("{}: {error}", path.display()))
}

#[derive(Serialize)]
struct ReportOutput<'a> {
    #[serde(flatten)]
    report: &'a StorageReport,
    #[serde(skip_serializing_if = "Option::is_none")]
    findings: Option<Vec<OwnershipFinding>>,
    #[serde(rename = "hostRoots")]
    host_roots: Value,
}

/// The `report` and `doctor` branches.
fn report(options: &StorageOptions, managed: &Path, managed_source: &str, io: &mut StorageIo<'_>) -> RkResult<i32> {
    let report = storage_report(managed, &options.apps, &options.external)?;
    let findings = if options.command == StorageCommand::Doctor {
        let mut rows = Vec::new();
        for app in &options.apps {
            rows.extend(ownership_storage_findings_default(&app.path, managed)?);
        }
        Some(rows)
    } else {
        None
    };
    let (host_roots, roots_found) = host_roots(io.env, managed, managed_source);
    // `report` informs; `doctor` refuses to pass over a root or tool finding.
    let failed = !report.errors.is_empty() || findings.as_ref().is_some_and(|rows| !rows.is_empty()) || (options.command == StorageCommand::Doctor && roots_found);
    write_json(io.stdout, &ReportOutput { report: &report, findings, host_roots })?;
    Ok(exit_code(failed))
}

/// The `xcode-args` branch: DerivedData paths inside a live run, then device-use stamps.
fn xcode_args(ctx: &Ctx, options: &StorageOptions, managed: &Path, io: &mut StorageIo<'_>) -> RkResult<i32> {
    let run_root = options.run_root.as_deref().ok_or_else(|| RkError::new("xcode-args requires --run-root or RUSTRIGHT_RUN_ROOT"))?;
    let args = xcode_managed_args(ctx, managed, run_root)?;
    let versions = device_versions(options.devices_json.as_deref())?;
    record_device_use(ctx, managed, &versions)?;
    write_json(io.stdout, &args)?;
    Ok(0)
}

/// The `run` branch. Holds the run lease until the child exits; signals are forwarded.
fn run_child(ctx: &Ctx, options: &StorageOptions, managed: &Path, io: &mut StorageIo<'_>) -> RkResult<i32> {
    let app = options.app.as_deref().ok_or_else(|| RkError::new("run requires --app NAME -- COMMAND"))?;
    let run = start_storage_run(ctx, &StartRun { managed_root: managed, app, run_id: None, retention: Policy::default() })?;
    write_text(io.stderr, &format!("{}\n", to_json_line(&RunEvent { kind: "STORAGE_RUN_STARTED", root: &run.root })?))?;
    let outcome = spawn_and_wait(&options.child, io.env, &run.env);
    // A finish error replaces the child's outcome and skips the FINISHED line.
    run.finish(ctx)?;
    write_text(io.stderr, &format!("{}\n", to_json_line(&RunEvent { kind: "STORAGE_RUN_FINISHED", root: &run.root })?))?;
    outcome
}

#[derive(Serialize)]
struct RunEvent<'a> {
    #[serde(rename = "type")]
    kind: &'static str,
    root: &'a Path,
}

#[derive(Serialize)]
struct PruneResult {
    mode: &'static str,
    managed: Vec<Value>,
    trash: Vec<Value>,
    #[serde(rename = "legacyQa")]
    legacy_qa: LegacyQaReport,
    #[serde(rename = "deviceSupport", skip_serializing_if = "Option::is_none")]
    device_support: Option<DeviceSupportPrune>,
    broker: Value,
}

/// The prune branch: validate every one-off Trash target, prune legacy QA roots and managed
/// runs/artifacts, then the explicit Trash moves, device support, and the broker GC.
fn prune(ctx: &Ctx, options: &StorageOptions, managed: &Path, hooks: &Hooks<'_>, io: &mut StorageIo<'_>) -> RkResult<i32> {
    let apply = options.apply;
    let min_age_ms = options.min_age_ms.unwrap_or(RUN_MIN_AGE_MS);
    let run_kind = options.trash_kind.as_deref() == Some("run");
    let unowned_kind = options.trash_kind.as_deref() == Some("unowned");
    let move_fn = hooks.move_fn;
    // The broker's data root, where its workspace states live once its data left the storage root (the managed-roots migration): an unowned directory
    // that a workspace state names there is still referenced.
    let broker_data_root: Option<PathBuf> = {
        let platform = Platform::host();
        let home_key = if platform.is_windows() { "USERPROFILE" } else { "HOME" };
        let mut roots = RootOptions::new(platform, io.env.get(home_key).cloned().unwrap_or_default(), io.env.clone());
        roots.layout = rustright_config::detect_layout(&roots, &|path| Path::new(path).is_dir());
        Some(PathBuf::from(resolve_managed_roots(&roots).data_root))
    };
    let data_root = broker_data_root.as_deref();

    // Validation pass: nothing is moved until every explicit Trash target is accepted.
    for path in &options.trash {
        if is_legacy_qa_temp_root(path, managed) {
            no_symlink_path(path)?;
            continue;
        }
        if unowned_kind {
            trash_unowned(ctx, &UnownedTrashRequest { path, managed_root: managed, data_root, apply: false, min_age_ms }, move_fn)?;
            continue;
        }
        reject_managed_trash(path, managed)?;
        if run_kind {
            trash_run(ctx, &RunTrashRequest { path, managed_root: managed, apply: false, min_age_ms }, move_fn)?;
            continue;
        }
        require_named_one_off(path)?;
        no_symlink_path(path)?;
    }

    let legacy_qa = prune_legacy_qa_temp(ctx, managed, apply, min_age_ms, move_fn)?;

    let mut attention = false;
    let mut managed_rows = Vec::new();
    for kind in [Kind::Runs, Kind::Artifacts] {
        for entry in read_dir(&managed.join(kind.dir()))? {
            let name = entry.file_name().to_string_lossy().into_owned();
            let is_dir = entry.file_type().map_err(|e| io_error(&entry.path(), e))?.is_dir();
            if !is_dir || name.starts_with('.') {
                continue;
            }
            let outcome = prune_managed(ctx, managed, &name, kind, &Policy::default(), apply)?;
            attention |= needs_attention(&outcome.plan);
            let row = if apply { to_value(&AppliedView { plan: PlanView::from(&outcome.plan), applied: &outcome.applied })? } else { to_value(&PlanView::from(&outcome.plan))? };
            managed_rows.push(row);
        }
    }

    let mut trash_rows = Vec::new();
    for path in &options.trash {
        if is_legacy_qa_temp_root(path, managed) {
            continue;
        }
        if unowned_kind {
            let receipt = trash_unowned(ctx, &UnownedTrashRequest { path, managed_root: managed, data_root, apply, min_age_ms }, move_fn)?;
            trash_rows.push(to_value(&receipt)?);
            continue;
        }
        reject_managed_trash(path, managed)?;
        if run_kind {
            let receipt = trash_run(ctx, &RunTrashRequest { path, managed_root: managed, apply, min_age_ms }, move_fn)?;
            trash_rows.push(to_value(&receipt)?);
            continue;
        }
        require_named_one_off(path)?;
        trash_rows.push(to_value(&move_fn(path, apply)?)?);
    }

    let device_support = match &options.device_support {
        Some(directory) => {
            let versions = device_versions(options.devices_json.as_deref())?;
            Some(prune_device_support(ctx, managed, directory, &versions, apply, move_fn, &DevicePolicy::default())?)
        }
        None => None,
    };

    let broker = if options.broker.as_deref() == Some("skip") {
        json!({ "skipped": true })
    } else {
        match (hooks.gc)(!apply) {
            Ok(mut receipt) => {
                if let (Some(error), Some(map)) = (receipt_error(&receipt), receipt.as_object_mut()) {
                    map.insert("error".to_string(), error);
                }
                receipt
            }
            Err(error) => json!({ "error": error.message }),
        }
    };

    let failed = truthy(broker.get("error")) || attention;
    let result = PruneResult { mode: if apply { "apply" } else { "dry-run" }, managed: managed_rows, trash: trash_rows, legacy_qa, device_support, broker };
    write_json(io.stdout, &result)?;
    Ok(exit_code(failed))
}

/// Storage containment: a managed path cannot be a one-off Trash target, nor contain one.
fn reject_managed_trash(path: &Path, managed: &Path) -> RkResult<()> {
    if inside(path, managed) || inside(managed, path) {
        return Err(RkError::new("managed storage cannot be selected for one-off Trash"));
    }
    Ok(())
}

/// The one-off Trash rule: the basename names an archive, trash, or research folder, or the
/// path ends in an installer extension.
fn require_named_one_off(path: &Path) -> RkResult<()> {
    let base = path.file_name().map(|name| name.to_string_lossy().to_ascii_lowercase()).unwrap_or_default();
    let named = ["archive", "trash", "research"].iter().any(|word| base.contains(word));
    let full = path.to_string_lossy().to_ascii_lowercase();
    let installer = [".dmg", ".pkg", ".msi", ".exe"].iter().any(|ext| full.ends_with(ext));
    if named || installer {
        Ok(())
    } else {
        Err(RkError::new("one-off Trash requires explicitly named archive/trash/research/installer"))
    }
}

/// The retention plan on the wire: camelCase keys. `rustright-state`'s `RetentionPlan` is
/// snake_case, so the CLI converts here. Optional fields are omitted when absent.
#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct PlanView<'a> {
    kind: Kind,
    app: &'a str,
    root: &'a Path,
    remove: &'a [RemoveRow],
    retain: &'a [RetainRow],
    skipped: &'a [SkipRow],
    remaining_bytes: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    publication_state: Option<&'static str>,
    over_cap_bytes: u64,
}

impl<'a> From<&'a RetentionPlan> for PlanView<'a> {
    fn from(plan: &'a RetentionPlan) -> Self {
        Self {
            kind: plan.kind,
            app: &plan.app,
            root: &plan.root,
            remove: &plan.remove,
            retain: &plan.retain,
            skipped: &plan.skipped,
            remaining_bytes: plan.remaining_bytes,
            publication_state: plan.publication_state,
            over_cap_bytes: plan.over_cap_bytes,
        }
    }
}

/// The plan plus `applied`, on the wire.
#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct AppliedView<'a> {
    #[serde(flatten)]
    plan: PlanView<'a>,
    applied: &'a [PathBuf],
}

/// The exit rule for a managed plan: over the byte cap, or unknown publication with retained rows.
fn needs_attention(plan: &RetentionPlan) -> bool {
    plan.over_cap_bytes > 0 || (plan.publication_state == Some("unknown") && !plan.retain.is_empty())
}

/// Device versions for xcode and device-support pruning: a `--devices-json` snapshot, or a live
/// `devicectl` query.
fn device_versions(devices_json: Option<&Path>) -> RkResult<Vec<String>> {
    match devices_json {
        Some(path) => {
            let text = fs::read_to_string(path).map_err(|e| io_error(path, e))?;
            let snapshot: Value = serde_json::from_str(&text).map_err(|e| RkError::new(e.to_string()))?;
            connected_device_versions(&snapshot)
        }
        None => discover_device_versions(&run_devicectl_list),
    }
}

/// Checks a `STORAGE_GC` response receipt. Later checks override earlier ones.
fn receipt_error(receipt: &Value) -> Option<Value> {
    let result = receipt.get("result");
    let field = |name: &str| result.and_then(|result| result.get(name));
    let mut error: Option<Value> = None;
    if truthy(field("gc").and_then(|gc| gc.get("unenforceable"))) {
        error = Some(json!("broker cache budget remains unenforceable"));
    }
    if field("cache").and_then(|cache| cache.get("overByBytes")).and_then(Value::as_f64).is_some_and(|n| n > 0.0) {
        error = Some(json!("compiler cache remains over native LRU budget"));
    }
    let result_error = field("error");
    let busy = field("status").and_then(Value::as_str) == Some("BUSY");
    let status_error = receipt.get("status").and_then(Value::as_str) == Some("ERROR");
    let missing_result = !truthy(receipt.get("result"));
    if truthy(result_error) || truthy(field("deferred")) || busy || status_error || missing_result {
        error = Some(match result_error {
            Some(value) if !value.is_null() => value.clone(),
            _ => json!("broker GC deferred"),
        });
    }
    error
}

/// Truthiness of an optional JSON value.
fn truthy(value: Option<&Value>) -> bool {
    match value {
        None | Some(Value::Null) => false,
        Some(Value::Bool(flag)) => *flag,
        Some(Value::Number(number)) => number.as_f64().is_some_and(|n| n != 0.0 && !n.is_nan()),
        Some(Value::String(text)) => !text.is_empty(),
        Some(_) => true,
    }
}

fn exit_code(failed: bool) -> i32 {
    i32::from(failed)
}

fn to_value<T: Serialize>(value: &T) -> RkResult<Value> {
    serde_json::to_value(value).map_err(|e| RkError::new(e.to_string()))
}

fn to_json_line<T: Serialize>(value: &T) -> RkResult<String> {
    serde_json::to_string(value).map_err(|e| RkError::new(e.to_string()))
}

fn write_json<T: Serialize + ?Sized>(out: &mut dyn Write, value: &T) -> RkResult<()> {
    let text = serde_json::to_string_pretty(value).map_err(|e| RkError::new(e.to_string()))?;
    write_text(out, &format!("{text}\n"))
}

fn write_text(out: &mut dyn Write, text: &str) -> RkResult<()> {
    out.write_all(text.as_bytes()).and_then(|()| out.flush()).map_err(|e| RkError::new(e.to_string()))
}

/// The `STORAGE_GC` request. The request is runtime-bound and needs no build
/// admission. Only an explicit apply sets `lead`.
pub fn storage_gc_request(runtime: &RuntimeIdentity, dry_run: bool) -> BrokerRequest {
    BrokerRequest::StorageGc(StorageGcRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: runtime.clone(), dry_run: Some(dry_run), lead: (!dry_run).then_some(true) })
}

/// Sends `STORAGE_GC` and returns the terminal `STORAGE_GC` event as the receipt.
pub fn send_storage_gc(endpoint: &str, runtime: &RuntimeIdentity, dry_run: bool) -> RkResult<Value> {
    let request = storage_gc_request(runtime, dry_run);
    let done = client::send(endpoint, &request, runtime, &["STORAGE_GC"], Flavor::Job, &mut |_| {})?;
    Ok(done.event)
}

/// The current uid. `None` on Windows, where uid checks are skipped.
#[cfg(unix)]
fn current_uid() -> Option<u32> {
    // SAFETY: getuid(2) has no preconditions and cannot fail.
    Some(unsafe { libc::getuid() })
}

#[cfg(not(unix))]
fn current_uid() -> Option<u32> {
    None
}

/// Process liveness: `kill(pid, 0)` succeeds, or fails with EPERM (the process
/// exists under another user). Pids below 1 are never alive.
#[cfg(unix)]
pub fn pid_alive(pid: u64) -> bool {
    let Ok(raw) = libc::pid_t::try_from(pid) else {
        return false;
    };
    if raw < 1 {
        return false;
    }
    // SAFETY: signal 0 performs the existence and permission check only. Nothing is sent.
    if unsafe { libc::kill(raw, 0) } == 0 {
        return true;
    }
    std::io::Error::last_os_error().raw_os_error() == Some(libc::EPERM)
}

/// Windows liveness: the OS has a process at this PID. Whether it is the same process an owner
/// record named is decided by the creation-time comparison in [`host_owner_probe`]'s caller.
#[cfg(not(unix))]
pub fn pid_alive(pid: u64) -> bool {
    pid >= 1 && !matches!(host_owner_probe(pid), OwnerProbe::Absent)
}

/// The OS answer at an owner PID: absent, or present with its creation time when readable.
pub fn host_owner_probe(pid: u64) -> OwnerProbe {
    match rustright_process::probe_pid(pid) {
        rustright_process::PidProbe::Absent => OwnerProbe::Absent,
        rustright_process::PidProbe::Present { start_ms } => OwnerProbe::Present { start_ms },
    }
}

/// Windows recycles PIDs, so its owner checks compare creation times. Unix keeps the bare
/// `kill(pid, 0)` rule.
fn owner_probe_for_host(probe: &dyn Fn(u64) -> OwnerProbe) -> Option<&dyn Fn(u64) -> OwnerProbe> {
    cfg!(windows).then_some(probe)
}

#[cfg(unix)]
static RUN_CHILD: std::sync::atomic::AtomicI32 = std::sync::atomic::AtomicI32::new(0);

/// Forwards SIGINT and SIGTERM to the managed child without ending the CLI. Only an atomic load and `kill(2)` run here, which are
/// async-signal-safe.
#[cfg(unix)]
extern "C" fn forward_signal(signal: libc::c_int) {
    let pid = RUN_CHILD.load(std::sync::atomic::Ordering::SeqCst);
    if pid > 0 {
        // SAFETY: kill(2) is async-signal-safe. `pid` is a child this process spawned.
        unsafe {
            libc::kill(pid, signal);
        }
    }
}

#[cfg(unix)]
fn install_forwarders() {
    for signal in [libc::SIGINT, libc::SIGTERM] {
        // SAFETY: the installed handler is async-signal-safe (see `forward_signal`).
        unsafe {
            libc::signal(signal, forward_signal as *const () as libc::sighandler_t);
        }
    }
}

#[cfg(unix)]
fn restore_forwarders() {
    for signal in [libc::SIGINT, libc::SIGTERM] {
        // SAFETY: restoring the default disposition is always valid.
        unsafe {
            libc::signal(signal, libc::SIG_DFL);
        }
    }
}

/// Runs the child with inherited stdio and `environment` plus `extra`. Returns its status, or
/// 128 when it was killed by a signal.
#[cfg(unix)]
fn spawn_and_wait(argv: &[String], environment: &BTreeMap<String, String>, extra: &BTreeMap<String, String>) -> RkResult<i32> {
    use std::os::unix::process::ExitStatusExt;
    use std::process::Command;
    use std::sync::atomic::Ordering;

    let (program, args) = argv.split_first().ok_or_else(|| RkError::new("run requires --app NAME -- COMMAND"))?;
    install_forwarders();
    let mut command = Command::new(program);
    command.args(args).envs(environment).envs(extra);
    rustright_core::spawn::windowless(&mut command);
    let spawned = command.spawn();
    let mut child = match spawned {
        Ok(child) => child,
        Err(error) => {
            restore_forwarders();
            // The wording uses the errno name, e.g. `spawn foo ENOENT`.
            let code = match error.kind() {
                std::io::ErrorKind::NotFound => "ENOENT".to_string(),
                std::io::ErrorKind::PermissionDenied => "EACCES".to_string(),
                _ => error.to_string(),
            };
            return Err(RkError::new(format!("spawn {program} {code}")));
        }
    };
    RUN_CHILD.store(child.id() as i32, Ordering::SeqCst);
    let status = child.wait();
    RUN_CHILD.store(0, Ordering::SeqCst);
    restore_forwarders();
    let status = status.map_err(|error| RkError::new(error.to_string()))?;
    Ok(match status.code() {
        Some(code) => code,
        None if status.signal().is_some() => 128,
        None => 1,
    })
}

#[cfg(not(unix))]
fn spawn_and_wait(argv: &[String], _environment: &BTreeMap<String, String>, _extra: &BTreeMap<String, String>) -> RkResult<i32> {
    let _ = argv;
    Err(RkError::new("storage run is not supported on this host"))
}
