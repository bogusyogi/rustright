//! `rustright-install`: approval, staging, bootstrap, cutover, migration and uninstall. Every
//! subcommand prints a PLAN and changes nothing unless `--apply` is given.
//!
//! Subcommands:
//! - `approve --control-root P --staged RUNTIME_DIR --approved-by N --approved-at T [--commit C] [--apply]`
//! - `bundle --broker-binary P --version V --out DIR [--apply]` writes an unsigned `RustRight Broker.app`
//!   skeleton (Info.plist, `Contents/MacOS/rustright-broker`) for the RightKit signing agent to sign.
//! - `stage --control-root P --source-checkout P --commit C --version V (--broker-bundle APP | --broker-binary P --allow-unsigned) --broker-sha256 H --client-binary P --client-sha256 H [--watchdog-binary P --watchdog-sha256 H] [--apply]`
//!   `--watchdog-binary` and `--watchdog-sha256` come together or not at all; without them the runtime ships no watchdog (`cutover` takes the same pair).
//!   On macOS the broker is the signed bundle: codesign Identifier=dev.rightkit.rustright-broker, a TeamIdentifier, and
//!   `codesign --verify --deep --strict` clean. `--broker-sha256` pins the executable inside it. A bare `--broker-binary`
//!   is verified (`codesign` identity, `--verify --strict`, designated requirement) unless `--allow-unsigned` (tests/labs); `cutover` applies the same gate. The candidate is staged into `<runtime-root>/runtime.next` (`--runtime-root`,
//!   default the host's final RustRight path, apart from the control root); the cutover swaps it into the one fixed
//!   `<runtime-root>/runtime` (no new id, no new folder: Adrian, 2026-10-17).
//! - `bootstrap --platform darwin|win32 --control-root P --external-root P --tools FILE --target-triple T --cpus N --memory-bytes N --volume-bytes N [--plist P --uid N --label L | --task-name N] [--force] [--apply]`
//! - `cutover --platform darwin|win32 --config P --external-root P --source-checkout P --agent-bin P ... [--apply]`
//!   [--runtime-root P] [--migrate-roots]. By default the control and data roots do not move: only
//!   the runtime moves, from under the control root into the runtime root. `--migrate-roots` is the explicit opt-in that
//!   renames them in place in the stop window and leaves a forwarding alias (a directory junction on Windows, a symlink
//!   on macOS) at each old root path (issue #91), never done by detection. On Windows it needs an elevated shell
//!   (rustright#9).
//!   The config keys this build removed or renamed (`REMOVED_KEYS`, `RENAMED_KEYS`) are applied to the config in the stop
//!   window (BR3): the dry run lists each one with its old value, the receipt and the progress log record them, and the
//!   original config bytes go in the rollback journal.
//!   `--legacy-external-root`, `--legacy-control-root`, `--legacy-label`, `--legacy-plist`, `--legacy-task-name` name the
//!   old ones for a lab root and need `--migrate-roots` (or `--split-control-root`).
//!   `--split-control-root` (Windows, rustright#54): the installed part of the broker moves to the internal drive. `--control-root` and
//!   `--runtime-root` name the new roots; the control entries and the live runtime are COPIED (each verified) in the stop window, the config and the
//!   scheduled task are rewritten to them, and only after the new broker passes the install readback are the old copies renamed `*.migrated-<stamp>`.
//!   A second run on a migrated host changes nothing. `--legacy-runtime-root` names the old runtime root (default `D:\.rustright`). See `split.rs`.
//!   `--config-next FILE` (absolute, optional): the candidate config for a trusted-gate pin that changed shape. It is validated
//!   with this build's validator in place of the live config, which only has to parse as JSON; after the old broker stops
//!   the original config bytes are saved in the rollback journal and `config.json` is replaced atomically. Every failure
//!   restores the original before the prior runtime restarts, and a cutover that dies before COMMITTED is undone by the
//!   next cutover first. Without it nothing changes.
//!   A cutover always completes (issue #102): against a running broker that advertises `journal-v1` it waits up to
//!   `--cutover-grace-ms` (default 1800000) for the running jobs, then proceeds and the broker stops what is left with
//!   cancelReason `DRAIN`; only a failed health check of the new broker rolls back. A broker without `journal-v1` (the first
//!   cutover into this version) keeps the legacy drain, bounded by `--drain-timeout-ms`, and a timeout refuses the cutover.
//! - `expected-identity` prints the one canonical expected code-signing identity (`key=value` per line) that
//!   `tools/install/mac-local-stage.sh` matches against, so it carries no copy of its own.
//! - `clear-unreaped --runtime-root P [--reap] [--apply]` is the one way out of a `CANDIDATE_UNREAPED` refusal: a cutover whose post-swap probe (at
//!   the fixed path: a candidate is never launched from `runtime.next`, GB-36) could not prove its candidate stopped fenced the runtime it may still run
//!   from (`runtime.next.unreaped.json` beside the runtime directories) and every later cutover refuses until it is cleared. The dry run prints the
//!   fenced candidate and whether its reap is proven; `--apply` takes the per-runtime reservation and removes the fence only for a complete owned-tree
//!   proof read from the fence's own copy of the candidate's ownership record, and only if that same fence (generation and token included) is still
//!   there when it is removed: a newer fence is never deleted. A tree this installer parked at `runtime.unreaped` is released with a proven reap.
//! - `restart --platform darwin|win32 --control-root P [--endpoint E] [--drain-timeout-ms N] [--task-name N | --plist P --label L --uid N] [--apply]`
//!   waits for the drain, then stops and starts the broker without changing the runtime.
//! - `migrate --old-root P --control-root P --data-root P --home P [--apply]`
//! - `uninstall --platform darwin|win32 --control-root P --data-root P --home P ... [--remove-data] [--apply]`
//! - `post-cutover before --client P [--managed-root P] [--allow-owners]` and `post-cutover after --platform darwin|win32 --data-root P --control-root P [--apply]` list what a cutover
//!   must not run under (jobs, build owners, gate build-ownership records) and rotate the gate's broker pin to the installed broker; exits 3, 4 and 5 are answers (see `post_cutover.rs`).
//! - `gate-output --repo P --bins NAME,NAME,... [--copy-to DIR]` proves the gate's compile output for HEAD against the gate's receipt and copies the binaries (see `gate_output.rs`).
//! - `trusted-gate --version X.Y.Z --config P --out P [--from-run RUN] [--managed-root P] [--adapter-script ID=FILE ...]` installs a published `@rightkit/release` as a candidate gate and writes the
//!   candidate config that pins it. RightKit runs it (see `trusted_gate.rs`).
//! - `trusted-gate promote --sealed SHA256 --receipt P [--managed-root P]` makes that candidate the trusted gate, only with this host's real-app
//!   acceptance verdict backed by this host's broker-signed jobs (BROKER-CONTRACT GB-98/GB-103, Step 1B). `trusted-gate demote --sealed SHA256 [--managed-root P]` reverses it.
//! - `trusted-gate verify-receipt --sealed SHA256 --receipt P [--managed-root P]` runs every check `promote` makes of that receipt, all of them, lists every
//!   problem by section (broker, gate, receipt, signedJobs, published) and writes or moves nothing; status 0 when `promote` would accept it, 1 when not (GB-107).
//! - `installed-broker` prints the broker installed and running on this host as JSON, established as `promote` establishes it (no argument).
//!   These three replace `tools/install/post-cutover.mjs`, `gate-output.mjs` and `trusted-gate.mjs` and need no Node.

use rustright_config::BrokerConfig;
use rustright_config::{validate_broker_config, Platform};
use rustright_core::Clock;
use rustright_core::{RkError, RkResult, SystemClock};
use rustright_install::approval::{write_approval, ApprovalRecord};
use rustright_install::bootstrap::{parse_tools_json, run_bootstrap, stage_managed_tools, ConfigInput, ServiceDefinition};
use rustright_install::config_keys::{migrated_value, KeyChange};
use rustright_install::cutover::{
    broker_drain_status, broker_open_requests, candidate_ownership_record_gone, check_config_next, check_cutover_inputs, config_plan, drain_budget_ms, drain_status, entry_name,
    load_manifest_identity, marker_tree_proof, parse_cutover_args, probe_drain, read_unreaped_candidate, require_windows_pipe, run_cutover, run_migrating_cutover, shim_plan, unreaped_marker_path,
    CutoverDeps, CutoverRequest,
};
use rustright_install::entries::{live_entry_of, plist_for, EntryPair};
use rustright_install::health::Timing;
use rustright_install::launchd::{LaunchdService, LaunchdTarget, LABEL};
use rustright_install::layout;
use rustright_install::migrate::{migrate_control_plane, MigrationInput};
use rustright_install::probe::{run_functional_probe_outcome, ProbeInput, SystemProbeHost};
use rustright_install::provenance::{read_provenance, require_on_origin_main, require_provenance, verify_candidate_receipt};
use rustright_install::restart::{parse_restart_args, restart_after_drain, restart_drain};
use rustright_install::runner::SystemRunner;
use rustright_install::runtime::{
    clear_marker, expected_identity_report, read_manifest, require_install_identity, stage_verified, verify_bundle, ClearOutcome, IdentityGate, RuntimeDeadline, RuntimeOutcome, RuntimePhase,
    RuntimeReservation, StageInput, DEFAULT_STAGE_PHASE_MS, DEFAULT_STAGE_TOTAL_MS,
};
use rustright_install::task::{resolve_existing_path, StopTiming, TaskService, DEFAULT_TASK_NAME};
use rustright_install::transport::{listener_open, BrokerTransport, SocketTransport};
use rustright_install::uninstall::{apply_uninstall, plan_uninstall, UninstallInput, UninstallPlan};
use rustright_install::watchdog::{finish_cutover, LaunchdWatchdog, TaskWatchdog, WatchdogControl};
use rustright_protocol::BrokerRequest;
use rustright_service::cutover::{begin_cutover_drain_bounded, end_cutover_drain, prove_broker_requests_drained_in, prove_development_runs_drained, prove_thin_requests_drained};
use serde_json::Value;
use std::collections::BTreeMap;
use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::time::Duration;

/// Parsed `--flag value` pairs and bare switches.
struct Flags {
    values: BTreeMap<String, String>,
    switches: Vec<String>,
}

/// Flags that take no value.
const SWITCHES: &[&str] = &["apply", "remove-data", "force", "allow-unsigned", "migrate-roots", "migrate-managed-roots", "split-control-root"];

fn parse_flags(argv: &[String]) -> Result<Flags, String> {
    let mut values = BTreeMap::new();
    let mut switches = Vec::new();
    let mut index = 0;
    while index < argv.len() {
        let flag = argv[index].strip_prefix("--").ok_or_else(|| format!("unexpected argument: {}", argv[index]))?;
        if SWITCHES.contains(&flag) {
            switches.push(flag.to_owned());
        } else {
            let value = argv.get(index + 1).ok_or_else(|| format!("--{flag} requires a value"))?;
            values.insert(flag.to_owned(), value.clone());
            index += 1;
        }
        index += 1;
    }
    Ok(Flags { values, switches })
}

impl Flags {
    fn get(&self, name: &str) -> Result<String, String> {
        self.values.get(name).cloned().ok_or_else(|| format!("--{name} is required"))
    }
    fn opt(&self, name: &str) -> Option<String> {
        self.values.get(name).cloned()
    }
    fn path(&self, name: &str) -> Result<PathBuf, String> {
        self.get(name).map(PathBuf::from)
    }
    fn u64(&self, name: &str) -> Result<u64, String> {
        self.get(name)?.parse::<u64>().map_err(|_| format!("--{name} must be a non-negative integer"))
    }
    fn switch(&self, name: &str) -> bool {
        self.switches.iter().any(|s| s == name)
    }
    fn apply(&self) -> bool {
        self.switch("apply")
    }
}

fn platform_of(flags: &Flags) -> Result<Platform, String> {
    match flags.get("platform")?.as_str() {
        "darwin" => Ok(Platform::Darwin),
        "win32" => Ok(Platform::Windows),
        other => Err(format!("--platform must be darwin or win32, not {other}")),
    }
}

fn platform_name(platform: Platform) -> &'static str {
    if platform == Platform::Windows {
        "win32"
    } else {
        "darwin"
    }
}

fn err(error: RkError) -> String {
    error.message
}

fn read_json(path: &Path) -> RkResult<Value> {
    let text = fs::read_to_string(path).map_err(|error| RkError::new(format!("cannot read {}: {error}", path.display())))?;
    serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("{} is not valid JSON: {error}", path.display())))
}

fn sleeper(ms: u64) {
    std::thread::sleep(Duration::from_millis(ms));
}

/// The Windows user identity the scheduled task runs as: `DOMAIN\user`.
fn windows_user_id() -> String {
    format!("{}\\{}", std::env::var("USERDOMAIN").unwrap_or_default(), std::env::var("USERNAME").unwrap_or_default())
}

/// Read-only: proves the broker, thin requests and client runs are drained. Node `prove*Drained`.
fn prove_drained(control_root: &Path, runtime_root: &Path, data_root: &Path, endpoint: &Path, transport: &dyn BrokerTransport, clock: &dyn Clock) -> RkResult<()> {
    let drain = |endpoint: &Path, wire: &BrokerRequest| drain_status(transport, endpoint, wire);
    prove_broker_requests_drained_in(control_root, runtime_root, endpoint, load_manifest_identity, &drain)?;
    prove_thin_requests_drained(data_root, clock)?;
    prove_development_runs_drained(control_root)?;
    Ok(())
}

/// The runtime root of a command that names only the control root: the explicit `--runtime-root`, else, on the host's
/// own control root (the current RightKit location, or the RustRight one after an opted-in migration), the final
/// RustRight path; a scratch control root holds its own runtime, so a lab can never touch the real runtime root.
fn runtime_root_for(platform: Platform, control_root: &Path, explicit: Option<PathBuf>) -> PathBuf {
    if let Some(path) = explicit {
        return path;
    }
    let home = rustright_config::managed_roots::process_home(platform);
    let local_app_data = rustright_config::identity::process_local_app_data();
    let pre_migration =
        control_root == Path::new(&rustright_config::identity::legacy::control_root(platform, &home)) || control_root == Path::new(&rustright_config::identity::renamed::control_root(platform, &home));
    let on_windows_split_control = platform.is_windows()
        && (control_root == Path::new(&rustright_config::identity::windows_default_control_root(platform, &home, local_app_data.as_deref()))
            || control_root == Path::new(&rustright_config::identity::legacy::windows_default_control_root(platform, &home, local_app_data.as_deref())));
    if platform.is_windows() && pre_migration {
        // A Windows host not yet migrated to the internal-drive layout keeps its runtime where it is, so a command that names only the control root never points at a root the migration has not made.
        return PathBuf::from(rustright_config::identity::legacy::WINDOWS_RUNTIME_ROOT);
    }
    let standard = pre_migration || on_windows_split_control;
    if standard {
        if let Some(root) = rustright_config::identity::default_runtime_root(platform, &home, local_app_data.as_deref()) {
            return PathBuf::from(root);
        }
    }
    control_root.to_path_buf()
}

fn default_endpoint(platform: Platform, control_root: &Path) -> PathBuf {
    if platform == Platform::Windows {
        PathBuf::from(rustright_config::identity::WINDOWS_PIPE)
    } else {
        control_root.join("broker.sock")
    }
}

fn cmd_approve(flags: &Flags) -> Result<String, String> {
    let root = flags.path("control-root")?;
    let staged = flags.path("staged")?;
    let manifest = read_manifest(&staged).map_err(err)?;
    verify_bundle(&staged, &manifest).map_err(err)?;
    if !manifest.source_tree_clean {
        return Err("approve refused: the staged runtime was built from a checkout with uncommitted or untracked changes".into());
    }
    if let Some(commit) = flags.opt("commit") {
        if commit != manifest.source_revision {
            return Err(format!("approve refused: --commit {commit} is not the staged runtime's commit {}", manifest.source_revision));
        }
    }
    let record = ApprovalRecord {
        commit: manifest.source_revision.clone(),
        approved_by: flags.get("approved-by")?,
        approved_at: flags.get("approved-at")?,
        broker_sha256: manifest.broker_binary.sha256.clone(),
        client_sha256: manifest.client_binary.sha256.clone(),
        watchdog_sha256: manifest.watchdog_binary.as_ref().map(|descriptor| descriptor.sha256.clone()),
    };
    let target = root.join("approval.json");
    if !flags.apply() {
        return Ok(format!(
            "PLAN (dry run): write approval {} for commit {} by {} (broker {}, client {}, watchdog {}); nothing written",
            target.display(),
            record.commit,
            record.approved_by,
            record.broker_sha256,
            record.client_sha256,
            record.watchdog_sha256.as_deref().unwrap_or("none")
        ));
    }
    write_approval(&root, &record, Platform::host()).map_err(err)?;
    Ok(format!("approval written for commit {}", record.commit))
}

fn cmd_stage(flags: &Flags) -> Result<String, String> {
    // The candidate waits in the runtime root, apart from the control root (which holds the approval).
    let control = flags.path("control-root")?;
    let root = runtime_root_for(Platform::host(), &control, flags.opt("runtime-root").map(PathBuf::from));
    let checkout = flags.path("source-checkout")?;
    let commit = flags.get("commit")?;
    let version = flags.get("version")?;
    let bundle = flags.opt("broker-bundle").map(PathBuf::from);
    let allow_unsigned = flags.switch("allow-unsigned");
    let broker_binary = match (&bundle, flags.opt("broker-binary")) {
        (Some(bundle), None) => bundle.join(rustright_install::runtime::BUNDLE_EXECUTABLE_REL),
        (None, Some(binary)) => PathBuf::from(binary),
        _ => return Err("stage requires exactly one of --broker-binary (bare, labs) or --broker-bundle (signed RustRight Broker.app)".into()),
    };
    let client_binary = flags.path("client-binary")?;
    let broker_sha256 = flags.get("broker-sha256")?;
    let client_sha256 = flags.get("client-sha256")?;
    let watchdog_binary = flags.opt("watchdog-binary").map(PathBuf::from);
    let watchdog_sha256 = flags.opt("watchdog-sha256");
    if watchdog_binary.is_some() != watchdog_sha256.is_some() {
        return Err("--watchdog-binary and --watchdog-sha256 are given together or not at all".into());
    }
    // RA-11: the one install identity gate, bare or bundle: a bundle is verified as the enrolled bundle (never skippable), a bare broker (identity, strict
    // signature, designated requirement) unless --allow-unsigned. Refused here, before anything is read or written.
    require_install_identity(&SystemRunner, Platform::host(), bundle.as_deref(), &broker_binary, allow_unsigned).map_err(err)?;
    // Provenance comes from the checkout itself, through git, never from the flags alone.
    // GB-73: the native entry enforces origin/main ancestry itself (the wrappers' check is a preflight, not the enforcement). A candidate build receipt, verified
    // against its recorded digest, the commit's own tree, the artifacts being installed and origin/main, stands in for the clean primary-checkout rule; with no
    // receipt the clean-HEAD rule stands.
    let provenance = match flags.opt("candidate-receipt") {
        Some(path) => {
            let expected = flags.get("candidate-receipt-sha256")?;
            let bytes = std::fs::read(&path).map_err(|error| format!("cannot read --candidate-receipt {path}: {error}"))?;
            verify_candidate_receipt(&SystemRunner, &checkout, &bytes, &expected, &commit, &broker_sha256, &client_sha256, watchdog_sha256.as_deref()).map_err(err)?
        }
        None => {
            let provenance = read_provenance(&SystemRunner, &checkout).map_err(err)?;
            require_provenance(&provenance, &commit).map_err(err)?;
            require_on_origin_main(&SystemRunner, &checkout, &commit).map_err(err)?;
            provenance
        }
    };
    let input = StageInput {
        runtime_root: &root,
        version: &version,
        source_revision: &commit,
        broker_binary: &broker_binary,
        broker_sha256: &broker_sha256,
        client_binary: &client_binary,
        client_sha256: &client_sha256,
        watchdog_binary: watchdog_binary.as_deref(),
        watchdog_sha256: watchdog_sha256.as_deref(),
        source_tree_clean: provenance.clean,
        platform: Platform::host(),
        broker_bundle: bundle.as_deref(),
        // The cutover stages again and records the entry it will start the candidate under; a standalone stage records none.
        live_entry: None,
    };
    if !flags.apply() {
        return Ok(format!("PLAN (dry run): stage the candidate into {}/runtime.next for commit {} (checkout {} is clean; nothing written)", root.display(), commit, checkout.display()));
    }
    // One per-runtime reservation covers the stage: a concurrent stage, probe, clear or cutover never overwrites a tree in use. The identity gate runs again
    // on the staged bytes inside it. Nothing is executed from `runtime.next`.
    let clock = SystemClock;
    let deadline = RuntimeDeadline::new(clock.now_ms(), DEFAULT_STAGE_TOTAL_MS, DEFAULT_STAGE_PHASE_MS);
    let reservation = RuntimeReservation::acquire(&root, Platform::host(), &clock, deadline, RuntimePhase::Stage).map_err(err)?;
    let outcome = stage_verified(&reservation, &clock, &input, &IdentityGate { runner: &SystemRunner, allow_unsigned }).map_err(err);
    let released = reservation.release().map_err(err);
    let RuntimeOutcome::Staged { candidate, generation } = outcome? else { return Err("staging ended in an unexpected state".to_owned()) };
    released?;
    let manifest = read_manifest(&candidate.path).map_err(err)?;
    Ok(format!(
        "staged {} (version {}, content digest {}, reservation generation {generation}) for commit {}",
        candidate.path.display(),
        manifest.version,
        manifest.content_digest,
        manifest.source_revision
    ))
}

fn cmd_bundle(flags: &Flags) -> Result<String, String> {
    let broker = flags.path("broker-binary")?;
    let version = flags.get("version")?;
    let out = flags.path("out")?;
    if !flags.apply() {
        return Ok(format!("PLAN (dry run): write unsigned broker bundle skeleton {} around {}; sign it with the RightKit signing agent; nothing written", out.display(), broker.display()));
    }
    if out.symlink_metadata().is_ok() {
        return Err(format!("bundle refused: {} already exists", out.display()));
    }
    rustright_install::runtime::write_bundle_skeleton(&out, &broker, &version).map_err(err)?;
    Ok(format!("wrote unsigned bundle {}; sign the whole .app as {} before staging", out.display(), rustright_install::runtime::BROKER_BUNDLE_ID))
}

fn cmd_bootstrap(flags: &Flags) -> Result<String, String> {
    let platform = platform_of(flags)?;
    let control_root = flags.path("control-root")?;
    let external_root = flags.path("external-root")?;
    // `--gate-root` (optional): RightKit's root that holds `snapshots` (written as `broker.gateRoot`). Without it the config names none and the gate shares the data root.
    let gate_root = flags.opt("gate-root").map(PathBuf::from);
    let tools_text = fs::read_to_string(flags.path("tools")?).map_err(|error| error.to_string())?;
    let tools = parse_tools_json(&tools_text).map_err(err)?;
    let apply = flags.apply();
    // A dry run keeps the discovered paths; apply copies the standalone tools into the managed root.
    let staged_tools = if apply { stage_managed_tools(&tools, &external_root, platform).map_err(err)? } else { tools.iter().map(|tool| (tool.clone(), tool.path.clone())).collect() };
    let target_triple = flags.get("target-triple")?;
    let jobs = match flags.opt("cargo-build-jobs") {
        Some(text) => Some(text.parse::<u64>().map_err(|_| "--cargo-build-jobs must be an integer".to_owned())?),
        None => None,
    };
    let input = ConfigInput {
        platform,
        external_root: &external_root,
        gate_root: gate_root.as_deref(),
        control_root: &control_root,
        tools: &staged_tools,
        toolchain: flags.opt("toolchain"),
        sccache_version: flags.opt("sccache-version"),
        cpus: flags.u64("cpus")?,
        total_memory_bytes: flags.u64("memory-bytes")?,
        managed_volume_bytes: flags.u64("volume-bytes")?,
        cargo_build_jobs: jobs,
        target_triple: &target_triple,
    };
    let plist = flags.opt("plist").map(PathBuf::from);
    let uid = match flags.opt("uid") {
        Some(text) => Some(text.parse::<u32>().map_err(|_| "--uid must be a non-negative integer".to_owned())?),
        None => None,
    };
    let label = flags.opt("label").unwrap_or_else(|| LABEL.to_owned());
    let task_name = flags.opt("task-name").unwrap_or_else(|| DEFAULT_TASK_NAME.to_owned());
    let user_id = flags.opt("user-id").unwrap_or_else(windows_user_id);
    let runtime_root = runtime_root_for(platform, &control_root, flags.opt("runtime-root").map(PathBuf::from));
    let service = ServiceDefinition {
        plist: plist.as_deref(),
        label: &label,
        uid,
        task_name: &task_name,
        author: rustright_config::identity::PRODUCT_NAME,
        user_id: &user_id,
        runtime_root: Some(&runtime_root),
    };
    let plan = run_bootstrap(&input, &service, flags.switch("force"), apply, &SystemRunner).map_err(err)?;
    let heading = if apply { "bootstrap applied" } else { "PLAN (dry run)" };
    Ok(format!("{heading}: {:?}\n{}", plan.config, plan.steps.join("\n")))
}

/// Describes explicit cancellation without mutating the installed broker during a dry run.
fn cutover_drain_text(before: &CutoverRequest, transport: &dyn BrokerTransport, _clock: &dyn Clock) -> String {
    match probe_drain(transport, Path::new(&before.endpoint), &before.control_root, &before.runtime_root) {
        Err(error) => format!("UNKNOWN: {}", error.message),
        Ok(probe) if !probe.present => "no listener; --apply still requires clear thin requests, settled journal & owned-process proofs before activation".to_owned(),
        Ok(probe) => format!(
            "cancel/restart: {} open, {} running, {} resident, {} admitting, {} uncertain admissions. --apply pauses admission, explicitly cancels queued/running/resident jobs, then requires durable terminal receipts & complete process-tree stop proofs within {} ms (--cutover-grace-ms). Missing proof refuses service stop. Canceled work requires explicit resubmission; rollback restores service without replaying jobs",
            probe.open, probe.running, probe.resident, probe.admitting, probe.uncertain_admissions.len(), before.cutover_grace_ms
        ),
    }
}

/// The entry the live runtime runs under, for a command that names either entry (`--label`, `--task-name`): the one the live manifest names, else the first.
fn live_entry_name(platform: Platform, runtime_root: &Path, named: &str) -> String {
    EntryPair::new(platform, named).live(live_entry_of(runtime_root).as_deref()).to_owned()
}

/// The watchdog of the broker entry `entry` (its launchd label or task name): the one that restarts that entry.
fn make_watchdog(platform: Platform, request: &CutoverRequest, entry: &str, plist: Option<&Path>) -> Result<Box<dyn WatchdogControl>, String> {
    if platform == Platform::Windows {
        Ok(Box::new(TaskWatchdog::new(entry, &request.runtime_root, &request.control_root, &request.endpoint, rustright_config::identity::PRODUCT_NAME, &windows_user_id())))
    } else {
        Ok(Box::new(LaunchdWatchdog::new(entry, request.uid, plist.unwrap_or(Path::new("")), &request.runtime_root, &request.control_root, &request.endpoint).map_err(err)?))
    }
}

fn cmd_cutover(flags: &Flags, rest: &[String]) -> Result<String, String> {
    let platform = platform_of(flags)?;
    let mut pairs = argv_pairs(rest);
    if flags.switch("migrate-roots") {
        pairs.push("--migrate-roots".to_owned());
    }
    if flags.switch("migrate-managed-roots") {
        pairs.push("--migrate-managed-roots".to_owned());
    }
    if flags.switch("split-control-root") {
        pairs.push("--split-control-root".to_owned());
    }
    let mut request: CutoverRequest = parse_cutover_args(&pairs, platform).map_err(err)?;
    let clock = SystemClock;
    let transport = SocketTransport;
    let runner = SystemRunner;
    request.allow_unsigned = flags.switch("allow-unsigned");
    // Locate the service already installed on hosts that previously alternated entries. Every later cutover keeps this one entry.
    let named = if platform == Platform::Windows { request.task_name.clone() } else { request.label.clone() };
    if let Some(name) = named {
        let live = live_entry_name(platform, &request.runtime_root, &name);
        if platform == Platform::Windows {
            request.task_name = Some(live);
        } else {
            request.plist = request.plist.as_deref().map(|plist| plist_for(plist, &live));
            request.label = Some(live);
        }
    }
    // RA-11: the one install identity gate, bare or bundle, before anything is read or touched; the cutover repeats it on the bytes it stages.
    require_install_identity(&runner, platform, request.broker_bundle.as_deref(), &request.broker_binary, request.allow_unsigned).map_err(err)?;
    request.provenance = match flags.opt("candidate-receipt") {
        Some(path) => {
            // The cutover's artifacts are the approved ones (the approval record binds the commit and both digests).
            let expected = flags.get("candidate-receipt-sha256")?;
            let bytes = std::fs::read(&path).map_err(|error| format!("cannot read --candidate-receipt {path}: {error}"))?;
            // The approval record is in the control root the host has today: before the split migration that is the data root, not the new control root.
            let approval_root = request.legacy.as_ref().filter(|_| request.split_control || request.managed_move).map_or_else(|| request.control_root.clone(), |legacy| legacy.control_root.clone());
            let approval = rustright_install::approval::read_approval(&approval_root).map_err(err)?.ok_or("--candidate-receipt needs the approval record that binds the candidate's digests")?;
            verify_candidate_receipt(
                &runner,
                &request.source_checkout,
                &bytes,
                &expected,
                &request.source_revision,
                &approval.broker_sha256,
                &approval.client_sha256,
                approval.watchdog_sha256.as_deref(),
            )
            .map_err(err)?
        }
        None => {
            let provenance = read_provenance(&runner, &request.source_checkout).map_err(err)?;
            // Before any effect: a clean, approved commit that never reached origin/main is refused here, not only by a wrapper.
            require_on_origin_main(&runner, &request.source_checkout, &request.source_revision).map_err(err)?;
            provenance
        }
    };
    // A host still under the pre-rename names (issue #91) is read, gated and drained as it stands: the old
    // config, plist, socket and roots. The new names are what the cutover moves it to.
    let mut plan = layout::detect(&request).map_err(err)?;
    let config_path = plan.as_ref().map(|plan| plan.legacy_config_path(&request)).unwrap_or_else(|| request.config_path.clone());
    // The live config only has to parse as JSON: with `--config-next` the CANDIDATE is what the new broker reads, so it is
    // the config validated and gated. Without it the live config is validated, after its removed keys are migrated.
    read_json(&config_path).map_err(err)?;
    let config: BrokerConfig = match &request.config_next {
        Some(_) if plan.is_some() => return Err("--config-next is not supported together with the pre-rename layout migration; run the migration first".to_owned()),
        Some(_) => check_config_next(&request).map_err(err)?.ok_or("--config-next was not read")?,
        // The config the new broker reads: the live one with the removed and renamed keys migrated (BR3).
        None => validate_broker_config(&migrated_value(&std::fs::read(&config_path).map_err(|error| format!("cannot read {}: {error}", config_path.display()))?).map_err(err)?).map_err(err)?,
    };
    if plan.is_some() {
        // The old broker listens where its own config says.
        let live_endpoint = if platform == Platform::Windows { config.windows_pipe.clone() } else { config.unix_socket.clone() };
        if let (Some(legacy), Some(endpoint)) = (request.legacy.as_mut(), live_endpoint) {
            legacy.endpoint = endpoint;
        }
        plan = layout::detect(&request).map_err(err)?;
    }
    let before: CutoverRequest = match &plan {
        Some(plan) => plan.legacy_request(&request).map_err(err)?,
        None => {
            if let Some(plist) = request.plist.clone() {
                request.plist_contents = Some(fs::read_to_string(&plist).map_err(|error| format!("cannot read plist {}: {error}", plist.display()))?);
            }
            request.clone()
        }
    };
    // The pipe is checked on the request being installed: `before` is the old layout on a migrating cutover.
    // Elevation is needed only to make a junction RedirectionGuard trusts (rustright#9): a migration's root aliases,
    // checked by `require_alias_trust`. The task is the user's own (LeastPrivilege) and the cutover keeps the
    // `runtime-current` junction, so an ordinary cutover runs unelevated.
    let gates = require_windows_pipe(&request).and_then(|()| check_cutover_inputs(&before, &config));
    let gate_text = match &gates {
        Ok(record) => format!("approved by {} at {} (broker and client digests match)", record.approved_by, record.approved_at),
        Err(error) => format!("REFUSED: {}", error.message),
    };
    if !flags.apply() {
        let drain_text = cutover_drain_text(&before, &transport, &clock);
        let shim_text = match shim_plan(&before) {
            Ok(set) => format!("clear: {}", set.describe()),
            Err(error) => format!("REFUSED: {}", error.message),
        };
        let definition_text = if platform == Platform::Windows {
            format!("{} and {}", request.control_root.join(rustright_install::task::LAUNCHER_FILE).display(), request.control_root.join(rustright_install::task::TASK_XML_FILE).display())
        } else {
            request.plist.as_ref().map(|p| p.display().to_string()).unwrap_or_default()
        };
        let config_next_line = request
            .config_next
            .as_ref()
            .map(|next| {
                format!(
                    "  config-next {} (sha256 {}) validated; the live config {} only had to parse as JSON. --apply saves the original config bytes in the rollback journal, then replaces it with the candidate after the stop; a failure restores the original before the prior runtime restarts, and a cutover that dies before COMMITTED is undone by the next cutover first\n",
                    next.path.display(),
                    next.sha256(),
                    config_path.display()
                )
            })
            .unwrap_or_default();
        let plist_line = before.plist.as_ref().map(|p| format!("  plist {} identity checked (Label, ProgramArguments)\n", p.display())).unwrap_or_default();
        // BR3: each removed or renamed config key the stop window applies, with its old value.
        let keys_line = match config_plan(&before) {
            Ok(plan) if plan.changes.is_empty() => "  config keys: none of the removed or renamed keys is set; the config is kept as it is\n".to_owned(),
            Ok(plan) => {
                let lines: Vec<String> = plan.changes.iter().map(|change| format!("    {}", change.describe())).collect();
                format!("  config keys applied after the stop (old values in the receipt and the progress log; the original bytes go in the rollback journal):\n{}\n", lines.join("\n"))
            }
            Err(error) => format!("  config keys: REFUSED: {}; --apply would refuse before anything is stopped\n", error.message),
        };
        // On Windows the forwarding junctions must be made by an elevated process (RedirectionGuard, rustright#9).
        let elevation_line = match &plan {
            Some(plan) if plan.has_moves() && platform == Platform::Windows => match layout::windows_elevated(&runner) {
                Ok(true) => "  elevation: this process is elevated, so the old-root junctions it makes are trusted\n".to_owned(),
                Ok(false) => "  elevation: NOT ELEVATED. --apply refuses to migrate roots from here; rerun from an elevated shell\n".to_owned(),
                Err(error) => format!("  elevation: UNKNOWN ({})\n", error.message),
            },
            _ => String::new(),
        };
        // The migration rewrites the config after the stop; it is rewritten and validated here too, so a rewrite
        // the new broker would refuse (a malformed endpoint, a moved root) is seen before --apply stops anything.
        let rewrite_line = |plan: &layout::MigrationPlan| -> String {
            let checked = std::fs::read(&before.config_path)
                .map_err(|error| format!("cannot read {}: {error}", before.config_path.display()))
                .and_then(|bytes| migrated_value(&bytes).map_err(|error| error.message))
                .and_then(|value| validate_broker_config(&plan.rewrite_config(&value, &request)).map_err(|error| format!("the rewritten config is invalid: {}", error.message)));
            match checked {
                Ok(config) => format!("             config rewrite: valid (broker.externalRoot.path {}, endpoint {})\n", config.broker.external_root.path, request.endpoint),
                Err(message) => format!("             config rewrite: REFUSED: {message}; --apply would stop the broker and roll back\n"),
            }
        };
        let migration_line = plan
            .as_ref()
            .map(|plan| {
                format!(
                    "{elevation_line}  MIGRATION (the pre-rename layout is still in place), after the drain and the stop, in the same window:\n             {}\n{}",
                    plan.describe(&request),
                    rewrite_line(plan)
                )
            })
            .unwrap_or_default();
        let signature_step = if platform == Platform::Windows {
            "no bundle signature check on this platform".to_owned()
        } else {
            "read back the expected signing identity before anything is touched (a bundle: Identifier dev.rightkit.rustright-broker, enrolled team, codesign --verify --deep --strict and the canonical designated requirement; a bare binary: the same for the bare identifier, unless --allow-unsigned). The candidate is NEVER launched from its staging path (GB-36, fixed path only: a launch from a new path once raised a TCC prompt, issue #47)".to_owned()
        };
        let live = request.runtime_root.join("runtime");
        let service_steps = if platform == Platform::Windows {
            "stop: schtasks /End and /Change /DISABLE; wait for the pipe to release\n  start: schtasks /Change /ENABLE then /Run".to_owned()
        } else {
            "stop: launchctl disable, then bootout; confirm the socket is closed\n  start: launchctl enable, then kickstart -k".to_owned()
        };
        return Ok(format!(
            "PLAN (dry run): cutover {} endpoint {} version {} commit {}\n\
             source checkout {}: HEAD {} {}\n\
             approval gate: {gate_text}\n\
             candidate: config {} validated; health workspace {}\n{config_next_line}{plist_line}{migration_line}{keys_line}\
             drain: {drain_text}\n\
             agent shims: {shim_text}\n\
             steps if --apply:\n\
             0. {signature_step}; then stage and verify the candidate (sha256 pins, bundle layout, content digest) into {}/runtime.next (the runtime root)\n\
             1. set the cutover fence under {}; durably pause admission so new work receives an explicit retryable refusal\n\
             2. explicitly cancel every queued, running & resident request with OPERATOR_CANCEL; within --cutover-grace-ms ({} ms by default), require zero open/running/resident/admitting/uncertain requests, complete recovery, durable terminal receipts & complete process-tree stop proofs; thin requests must also be clear. Any missing proof refuses before service stop. Canceled work requires explicit resubmission; nothing is transferred or replayed\n\
             3. snapshot, before any rewrite: the prior runtime, the config bytes it runs with, the prior service definition ({definition_text}) and the prior agent shims under {}\n\
             4. {service_steps}\n\
             5. swap in place under the runtime root: rename runtime to runtime.previous (only for the length of the cutover, as the swap's rollback target), then runtime.next to runtime ({}); the FIRST cutover moves the runtime a host still has under the control root ({}/runtime, or the runtime-current target) to runtime.previous here, by rename on the same volume, and at commit drops a legacy runtime-current link unless it selects the live runtime (kept for older clients, #114); a sharing violation on Windows is retried for a bounded time\n\
             6. probe the candidate at the fixed path, after the swap and before the restart (the first and only launch of the candidate): the staged client's --version self-test, then the candidate broker on a private config, socket and data root under {}/.rh/p-<id>; wait for LISTENING and READY; submit cargo --version (exit 0 and a version line required); stop it and prove its whole process tree gone; remove the probe directory. A failed probe rolls back out of the fixed path (step 11); a candidate whose tree is not proven gone is parked at runtime.unreaped, fenced and never deleted\n\
             7. write the Rust service definition naming the fixed path (macOS: plist; Windows: launcher and task XML) and the Rust agent shims (marker-owned files only), before the restart; unchanged bytes when already on the fixed layout\n\
             8. restart the service from the fixed path and wait for a new PID and a matching HANDSHAKE\n\
             9. probe again; prove the live PID executes the broker at the fixed path with the candidate config\n\
             10. commit the activation fence; discard the rollback journal; remove runtime.previous (and any runtime.failed an earlier failed cutover left): no backup of the old runtime is kept, and a removal failure is reported in the receipt but never fails the committed cutover\n\
             11. (the receipt records version and digests; the path never changed)\n\
             12. reopen admission after the running service is proved, then release the cutover fence\n\
             Only a failure after step 4, before the commit (in practice the health checks of the new broker), swaps back (runtime to runtime.failed, runtime.previous to runtime), restores the snapshot (config, service definition, shims) and restarts the prior runtime at the same path. When a migration ran, the failure also reverses every rename, removes the new service definition and starts the old service again.\n\
             Watchdog (rustright-watchdog, one pass every 60 s): a registered watchdog is paused before step 1 and registered again after the commit from the runtime's rustright-watchdog (not registered, with a note, when the runtime has none; the install readback records whether it is); after a failed cutover it is resumed as it was.\n\
             No service was touched (dry run).",
            platform_name(platform),
            request.endpoint,
            request.version,
            request.source_revision,
            request.source_checkout.display(),
            request.provenance.commit,
            if request.provenance.clean { "clean" } else { "DIRTY" },
            config_path.display(),
            request.health_workspace.display(),
            request.runtime_root.display(),
            before.control_root.display(),
            rustright_install::cutover::DEFAULT_CUTOVER_GRACE_MS,
            before.agent_bin.display(),
            live.display(),
            before.control_root.display(),
            request.control_root.display(),
        ));
    }
    // Candidate gates run before cancellation. The cutover refuses service stop unless cancellation & ownership proofs complete.
    gates.map_err(err)?;
    // The probe reads the config as it stands when it runs: after a migration, the rewritten one. It runs only from the fixed path, after the swap (GB-36),
    // and gets at most what is left of the cutover's absolute deadline (`bound_ms`).
    let health = |dir: &Path, bound_ms: u64| {
        let live_config = read_json(&request.config_path)?;
        // The typed outcome: a candidate that survives its stop reaches the activation as an unreaped failure and is never swapped back over.
        run_functional_probe_outcome(
            &ProbeInput { platform, runtime_dir: dir, live_config: &live_config, control_root: &request.control_root, health_workspace: &request.health_workspace, timeout_ms: bound_ms },
            &SystemProbeHost,
            &transport,
            &Timing { clock: &clock, sleep_ms: &sleeper },
        )
        .into_health()
    };
    let drain_open = || broker_open_requests(&transport, Path::new(&request.endpoint), &request.control_root, &request.runtime_root);
    let legacy_drain_open = || broker_open_requests(&transport, Path::new(&before.endpoint), &before.control_root, &before.runtime_root);
    let deps_clock: &dyn Clock = &clock;
    // A registered watchdog stops for the length of the cutover, so it cannot restart the broker being replaced. It is registered again below.
    let watchdog: Box<dyn WatchdogControl> = make_watchdog(platform, &request, entry_name(&request).unwrap_or_default(), request.plist.as_deref())?;
    if let Err(error) = watchdog.pause(&runner) {
        eprintln!("rustright-install: the watchdog {} was not paused: {}", watchdog.name(), error.message);
    }
    let result = if platform == Platform::Windows {
        let service = TaskService {
            task_name: request.task_name.clone().unwrap_or_default(),
            endpoint: request.endpoint.clone(),
            root: request.control_root.clone(),
            runtime_root: request.runtime_root.clone(),
            config_path: request.config_path.clone(),
            runner: &runner,
            transport: &transport,
            timing: Timing { clock: deps_clock, sleep_ms: &sleeper },
            drain_open: &drain_open,
            reachable: &|endpoint: &str| listener_open(endpoint),
            resolve: &resolve_existing_path,
            author: rustright_config::identity::PRODUCT_NAME.to_owned(),
            user_id: windows_user_id(),
            poll_ms: 250,
            stop: StopTiming::default(),
        };
        let deps = CutoverDeps { service: &service, broker: &transport, clock: deps_clock, sleep_ms: &sleeper, health: &health, config, runner: Some(&runner) };
        match &plan {
            Some(_) => {
                // The old scheduled task, addressed by its own name, endpoint and root.
                let legacy_service = TaskService {
                    task_name: before.task_name.clone().unwrap_or_default(),
                    endpoint: before.endpoint.clone(),
                    root: before.control_root.clone(),
                    runtime_root: before.runtime_root.clone(),
                    config_path: before.config_path.clone(),
                    runner: &runner,
                    transport: &transport,
                    timing: Timing { clock: deps_clock, sleep_ms: &sleeper },
                    drain_open: &legacy_drain_open,
                    reachable: &|endpoint: &str| listener_open(endpoint),
                    resolve: &resolve_existing_path,
                    author: rustright_config::identity::PRODUCT_NAME.to_owned(),
                    user_id: windows_user_id(),
                    poll_ms: 250,
                    stop: StopTiming::default(),
                };
                run_migrating_cutover(&request, &deps, &legacy_service)
            }
            None => run_cutover(&request, &deps),
        }
    } else {
        let target = LaunchdTarget::new(request.label.as_deref().unwrap_or_default(), request.uid, request.plist.as_deref().unwrap_or(Path::new(""))).map_err(err)?;
        let service = LaunchdService {
            target,
            endpoint: request.endpoint.clone(),
            config_path: request.config_path.clone(),
            control_root: request.control_root.clone(),
            runtime_root: request.runtime_root.clone(),
            runner: &runner,
            transport: &transport,
            timing: Timing { clock: deps_clock, sleep_ms: &sleeper },
            drain_open: &drain_open,
            poll_ms: 200,
        };
        let deps = CutoverDeps { service: &service, broker: &transport, clock: deps_clock, sleep_ms: &sleeper, health: &health, config, runner: Some(&runner) };
        match &plan {
            Some(_) => {
                // The old LaunchAgent, addressed by its own label, plist, socket and root.
                let legacy_target = LaunchdTarget::new(before.label.as_deref().unwrap_or_default(), before.uid, before.plist.as_deref().unwrap_or(Path::new(""))).map_err(err)?;
                let legacy_service = LaunchdService {
                    target: legacy_target,
                    endpoint: before.endpoint.clone(),
                    config_path: before.config_path.clone(),
                    control_root: before.control_root.clone(),
                    runtime_root: before.runtime_root.clone(),
                    runner: &runner,
                    transport: &transport,
                    timing: Timing { clock: deps_clock, sleep_ms: &sleeper },
                    drain_open: &legacy_drain_open,
                    poll_ms: 200,
                };
                run_migrating_cutover(&request, &deps, &legacy_service)
            }
            None => run_cutover(&request, &deps),
        }
    };
    // The same service's watchdog resumes or is refreshed from the committed runtime.
    let watchdog_note = finish_cutover(watchdog.as_ref(), &runner, &request.control_root, result.is_ok(), clock.now_ms()).map(|note| format!("; watchdog: {note}")).unwrap_or_default();
    match result {
        Ok(receipt) => {
            let migrated = receipt.migration.as_ref().map(|migration| {
                let moved: Vec<String> = migration.moved.iter().map(|(from, to)| format!("{} -> {}", from.display(), to.display())).collect();
                let aliases: Vec<String> = migration.aliases.iter().map(|(old, new)| format!("{} -> {}", old.display(), new.display())).collect();
                let alias_text = if aliases.is_empty() { String::new() } else { format!("; forwarding aliases {}", aliases.join(", ")) };
                let notes = if migration.notes.is_empty() { String::new() } else { format!("; NOTES: {}", migration.notes.join("; ")) };
                let split = migration.split.as_ref().map(|split| {
                    let copied: Vec<String> =
                        split.copied.iter().map(|entry| format!("{} -> {} ({} files, {} bytes, verified)", entry.from.display(), entry.to.display(), entry.files, entry.bytes)).collect();
                    let retired: Vec<String> = split.retired.iter().map(|(old, new)| format!("{} -> {}", old.display(), new.display())).collect();
                    let file = split.receipt_file.as_ref().map(|path| format!("; receipt {}", path.display())).unwrap_or_default();
                    format!("; split migration copied {}; {} config rewrites; old copies retired (not deleted): {}{file}", copied.join(", "), split.rewrites.len(), retired.join(", "))
                });
                format!("; migrated {}{alias_text}{}{notes}", moved.join(", "), split.unwrap_or_default())
            });
            let removal = if receipt.activation.removal_notes.is_empty() {
                "runtime.previous removed after commit".to_owned()
            } else {
                format!("old runtime copies NOT fully removed after commit, NOTES: {}", receipt.activation.removal_notes.join("; "))
            };
            let keys = if receipt.config_keys.is_empty() {
                "; no removed or renamed config key was set".to_owned()
            } else {
                let changes: Vec<String> = receipt.config_keys.iter().map(KeyChange::describe).collect();
                format!("; config keys applied: {}", changes.join("; "))
            };
            let history = match &receipt.readback {
                Some(path) => format!("; install readback {}", path.display()),
                None => String::new(),
            };
            Ok(format!(
                "cutover committed: {} version {} digest {} pid {} fence {}; displaced {:?}: {removal}; drain: {}{}{keys}{history}{watchdog_note}",
                receipt.activation.runtime.dir.display(),
                receipt.activation.runtime.manifest.version,
                receipt.activation.runtime.manifest.content_digest,
                receipt.activation.pid,
                receipt.activation.fence_state,
                receipt.activation.displaced,
                receipt.drain_path.describe(&request),
                migrated.unwrap_or_default()
            ))
        }
        Err(error) => Err(format!(
            "cutover failed: {} (broker restored: {}){watchdog_note}",
            error.message,
            match error.broker_restored {
                Some(true) => "yes",
                Some(false) => "NO",
                None => "not stopped",
            }
        )),
    }
}

/// Drain-safe restart: wait for in-flight work, then stop and start the broker. The runtime is unchanged.
/// The launchd user of a darwin `restart` or `uninstall`: `--uid`, else the account running the installer. The
/// broker is a per-user LaunchAgent (`gui/<uid>`); without a uid the target fell to the `system` domain, and
/// `launchctl disable system/dev.rustright.broker` fails with "Operation not permitted" (Mac release of 5a79039).
fn launchd_uid(requested: Option<u32>) -> Option<u32> {
    #[cfg(unix)]
    {
        requested.or_else(|| Some(rustright_service::socket::current_uid()))
    }
    #[cfg(not(unix))]
    {
        requested
    }
}

fn cmd_restart(flags: &Flags, rest: &[String]) -> Result<String, String> {
    let platform = platform_of(flags)?;
    let request = parse_restart_args(&argv_pairs(rest)).map_err(err)?;
    let endpoint = request.endpoint.clone().map(PathBuf::from).unwrap_or_else(|| default_endpoint(platform, &request.control_root));
    let endpoint_text = endpoint.to_string_lossy().into_owned();
    let config_path = request.config_path.clone().unwrap_or_else(|| request.control_root.join("config.json"));
    let clock = SystemClock;
    let transport = SocketTransport;
    let runner = SystemRunner;
    let runtime_root = runtime_root_for(platform, &request.control_root, request.runtime_root.clone());
    // Interface item 22: `--label` and `--task-name` name either of the host's two entries; the broker runs under the one the live manifest names.
    let live_task = live_entry_name(platform, &runtime_root, request.task_name.as_deref().unwrap_or(DEFAULT_TASK_NAME));
    let live_label = live_entry_name(platform, &runtime_root, request.label.as_deref().unwrap_or(LABEL));
    // Only work the broker is still doing holds a restart; a finished job with an unproven process tree, or a record with no live job, is left to
    // startup recovery, which is what settles it (restart::restart_drain, rustright#241).
    let drain_state = || broker_drain_status(&transport, &endpoint, &request.control_root, &runtime_root).and_then(|status| restart_drain(&status));
    let drain_open = || drain_state().map(|drain| drain.blocking);
    let left_text = |left: &[String]| if left.is_empty() { String::new() } else { format!("; left to startup recovery: {}", left.join("; ")) };
    if !flags.apply() {
        let drain_text = match drain_state() {
            Ok(drain) if drain.blocking == 0 => format!("clear: no broker request is queued, running or being admitted{}", left_text(&drain.left_to_recovery)),
            Ok(drain) => format!("NOT CLEAR: {} broker request(s) queued, running or being admitted{}", drain.blocking, left_text(&drain.left_to_recovery)),
            Err(error) => format!("UNKNOWN: {}", error.message),
        };
        return Ok(format!(
            "PLAN (dry run): restart the {} broker at {endpoint_text} without changing the runtime\n\
             drain: {drain_text}\n\
             steps if --apply: refuse new admissions (cutover fence), wait up to {} ms (--drain-timeout-ms) for the drain, stop the service, start it again, release the fence.\n\
             Nothing was touched (dry run).",
            platform_name(platform),
            request.drain_timeout_ms
        ));
    }
    let timing = Timing { clock: &clock, sleep_ms: &sleeper };
    // What the restart leaves to startup recovery, read before the broker goes down so the result can name it.
    let left = drain_state().map(|drain| drain.left_to_recovery).unwrap_or_default();
    // The fence keeps new jobs out while the drain is awaited and the service is down.
    let fence = begin_cutover_drain_bounded(&request.control_root, &clock, drain_budget_ms(request.drain_timeout_ms)).map_err(err)?;
    let result: RkResult<()> = if platform == Platform::Windows {
        let service = TaskService {
            task_name: live_task,
            endpoint: endpoint_text.clone(),
            root: request.control_root.clone(),
            runtime_root: runtime_root.clone(),
            config_path,
            runner: &runner,
            transport: &transport,
            timing: Timing { clock: &clock, sleep_ms: &sleeper },
            drain_open: &drain_open,
            reachable: &|endpoint: &str| listener_open(endpoint),
            resolve: &resolve_existing_path,
            author: rustright_config::identity::PRODUCT_NAME.to_owned(),
            user_id: windows_user_id(),
            poll_ms: 250,
            stop: StopTiming::default(),
        };
        restart_after_drain(&service, &drain_open, &timing, request.drain_timeout_ms)
    } else {
        let plist = request.plist.clone().ok_or_else(|| "--plist is required on darwin".to_owned());
        match plist {
            Err(message) => Err(RkError::new(message)),
            Ok(plist) => LaunchdTarget::new(&live_label, launchd_uid(request.uid), &plist_for(&plist, &live_label)).and_then(|target| {
                let service = LaunchdService {
                    target,
                    endpoint: endpoint_text.clone(),
                    config_path,
                    control_root: request.control_root.clone(),
                    runtime_root: runtime_root.clone(),
                    runner: &runner,
                    transport: &transport,
                    timing: Timing { clock: &clock, sleep_ms: &sleeper },
                    drain_open: &drain_open,
                    poll_ms: 200,
                };
                restart_after_drain(&service, &drain_open, &timing, request.drain_timeout_ms)
            }),
        }
    };
    let released = end_cutover_drain(&fence);
    result.map_err(err)?;
    released.map_err(err)?;
    Ok(format!("broker restarted at {endpoint_text} (nothing was queued, running or being admitted; runtime unchanged{})", left_text(&left)))
}

/// `clear-unreaped`: the explicit operator step that clears the fence an unconfirmed candidate stop left. It takes the per-runtime reservation and clears only
/// for a complete owned-tree proof read from the fence's own copy of the candidate's ownership record, and only if that same fence is still there when it
/// is removed (`runtime::clear_marker`): a newer fence is never deleted. An unproven reap leaves the fence and the tree and fails, naming what is missing.
fn clear_unreaped_text(runtime_root: &Path, apply: bool, reap: bool) -> Result<String, String> {
    let Some(candidate) = read_unreaped_candidate(runtime_root).map_err(err)? else {
        return Ok(format!("no candidate is fenced under {}; nothing to clear", runtime_root.display()));
    };
    let proven = candidate_ownership_record_gone(&candidate).map_err(err)?;
    let fenced = format!(
        "fenced candidate: tree {}, probe directory {}, endpoint {}, detail: {}\nreap: {}",
        candidate.staged_dir.display(),
        candidate.probe_root.as_ref().map(|root| root.display().to_string()).unwrap_or_else(|| "unknown".to_owned()),
        candidate.endpoint.as_deref().unwrap_or("unknown"),
        candidate.detail,
        if proven {
            "PROVEN (every process in the candidate's recorded tree is gone or reused, and its process group is empty)"
        } else {
            "NOT PROVEN passively (a recorded process or descendant may still run; --reap terminates the recorded tree and verifies every member)"
        }
    );
    if !apply {
        return Ok(format!("PLAN (dry run): {fenced}\nsteps if --apply: take the runtime reservation, {}remove {} only when the owned tree is proven gone and the fence is still the one read; the staged and live runtime trees are never touched.", if reap { "reap the recorded tree, then " } else { "" }, unreaped_marker_path(runtime_root).display()));
    }
    // `--reap` terminates the recorded tree (identity verified before any signal) and clears only for a complete proof of every member.
    let clock = SystemClock;
    let deadline = RuntimeDeadline::new(clock.now_ms(), DEFAULT_STAGE_TOTAL_MS, DEFAULT_STAGE_PHASE_MS);
    let reservation = RuntimeReservation::acquire(runtime_root, Platform::host(), &clock, deadline, RuntimePhase::Clear).map_err(err)?;
    let outcome = clear_marker(&reservation, &clock, &|marker| marker_tree_proof(marker, reap));
    let released = reservation.release().map_err(err);
    let outcome = outcome.map_err(err)?;
    released?;
    match outcome {
        ClearOutcome::Cleared { generation } => {
            Ok(format!("cleared {} (fence generation {generation}); a later cutover may stage and swap again\n{fenced}", unreaped_marker_path(runtime_root).display()))
        }
        ClearOutcome::NothingToClear => Ok(format!("no candidate is fenced under {}; nothing to clear", runtime_root.display())),
        ClearOutcome::Retained { detail } => Err(format!("the fence was NOT cleared ({detail}): {fenced}")),
    }
}

fn cmd_clear_unreaped(flags: &Flags) -> Result<String, String> {
    clear_unreaped_text(&flags.path("runtime-root")?, flags.apply(), flags.switch("reap"))
}

/// `managed-roots-rollback --journal P [--apply]`: undoes a managed-roots migration from its journal. The broker must be stopped first; without `--apply`
/// it lists the steps and changes nothing.
fn cmd_managed_roots_rollback(flags: &Flags) -> Result<String, String> {
    let journal = flags.path("journal")?;
    let lines = rustright_install::managed_move::rollback_from_journal(&journal, flags.apply()).map_err(err)?;
    Ok(format!("managed-roots rollback of {}:\n  {}", journal.display(), lines.join("\n  ")))
}

fn cmd_migrate(flags: &Flags) -> Result<String, String> {
    let old_root = flags.path("old-root")?;
    let control_root = flags.path("control-root")?;
    let data_root = flags.path("data-root")?;
    let home = flags.path("home")?;
    let plan = migrate_control_plane(&MigrationInput { old_root: &old_root, control_root: &control_root, data_root: &data_root, home: &home, node_path: None, apply: flags.apply() }).map_err(err)?;
    Ok(format!("{} migration: {} entries, runtime {}\n{}", if plan.dry_run { "PLAN (dry run)" } else { "applied" }, plan.copies.len(), plan.runtime_current, plan.plist))
}

/// Where the LaunchAgent plist lives when `--plist` is not given: `<home>/Library/LaunchAgents/<label>.plist`, the place bootstrap writes it. E2E L6-05:
/// the default used to be `/dev/null`, so an uninstall without `--plist` planned `launchctl bootout <domain> /dev/null` and "remove definition: /dev/null"
/// (an apply as root would delete the device node). Windows has no plist; its plan names the launcher and task files instead and ignores this path.
fn default_plist(platform: Platform, home: &Path, label: &str) -> PathBuf {
    match platform {
        Platform::Windows => PathBuf::new(),
        _ => home.join("Library").join("LaunchAgents").join(format!("{label}.plist")),
    }
}

fn cmd_uninstall(flags: &Flags) -> Result<String, String> {
    let platform = platform_of(flags)?;
    let control_root = flags.path("control-root")?;
    let data_root = flags.path("data-root")?;
    let home = flags.path("home")?;
    let label = flags.opt("label").unwrap_or_else(|| LABEL.to_owned());
    let plist = flags.path("plist").unwrap_or_else(|_| default_plist(platform, &home, &label));
    let agent_bin = flags.path("agent-bin").unwrap_or_else(|_| control_root.join("agent-bin"));
    let uid = launchd_uid(flags.opt("uid").and_then(|v| v.parse::<u32>().ok()));
    let task_name = flags.opt("task-name").unwrap_or_else(|| DEFAULT_TASK_NAME.to_owned());
    let endpoint = flags.opt("endpoint").map(PathBuf::from).unwrap_or_else(|| default_endpoint(platform, &control_root));
    let remove_data = flags.switch("remove-data");
    let clock = SystemClock;
    let transport = SocketTransport;
    let runner = SystemRunner;
    let runtime_root = runtime_root_for(platform, &control_root, flags.opt("runtime-root").map(PathBuf::from));
    let input = |drained: bool| UninstallInput {
        platform,
        control_root: &control_root,
        data_root: &data_root,
        home: &home,
        label: &label,
        uid,
        plist: &plist,
        task_name: &task_name,
        agent_bin: &agent_bin,
        remove_data,
        drained,
    };
    if !flags.apply() {
        let drain = prove_drained(&control_root, &runtime_root, &data_root, &endpoint, &transport, &clock);
        let drain_text = match &drain {
            Ok(()) => "clear: no broker, thin or client-run request in flight".to_owned(),
            Err(error) => format!("NOT CLEAR: {}", error.message),
        };
        let plan = plan_uninstall(&input(drain.is_ok())).map_err(err)?;
        return Ok(format!("PLAN (dry run): drain {drain_text}\n{}", describe_plan(&plan)));
    }
    // A cutover fence refuses new admissions while uninstall proves the drain and removes the service.
    // Uninstall proves the drain once and waits for nothing: the fence's budget is the rollback margin alone.
    let fence = begin_cutover_drain_bounded(&control_root, &clock, drain_budget_ms(0)).map_err(err)?;
    let result: RkResult<UninstallPlan> = (|| {
        prove_drained(&control_root, &runtime_root, &data_root, &endpoint, &transport, &clock)?;
        let plan = plan_uninstall(&input(true))?;
        apply_uninstall(&plan, &runner)?;
        Ok(plan)
    })();
    let released = end_cutover_drain(&fence);
    let plan = result.map_err(err)?;
    released.map_err(err)?;
    Ok(format!("uninstalled:\n{}", describe_plan(&plan)))
}

fn describe_plan(plan: &UninstallPlan) -> String {
    let mut lines = Vec::new();
    for command in &plan.service_commands {
        lines.push(format!("  service: {}", command.join(" ")));
    }
    for path in &plan.definition_files {
        lines.push(format!("  remove definition: {}", path.display()));
    }
    for shim in &plan.owned_shims {
        lines.push(format!("  remove RustRight shim: {}", shim.display()));
    }
    for path in &plan.data_paths {
        lines.push(format!("  remove data: {}", path.display()));
    }
    if lines.is_empty() {
        lines.push("  nothing to remove".to_owned());
    }
    lines.join("\n")
}

fn run(argv: &[String]) -> Result<String, String> {
    let (command, rest) = argv.split_first().ok_or("usage: rustright-install <approve|stage|bundle|bootstrap|cutover|restart|clear-unreaped|expected-identity|migrate|uninstall> [flags] [--apply]")?;
    let flags = parse_flags(rest)?;
    match command.as_str() {
        "approve" => cmd_approve(&flags),
        "stage" => cmd_stage(&flags),
        "bundle" => cmd_bundle(&flags),
        "bootstrap" => cmd_bootstrap(&flags),
        "cutover" => cmd_cutover(&flags, rest),
        "restart" => cmd_restart(&flags, rest),
        "clear-unreaped" => cmd_clear_unreaped(&flags),
        "expected-identity" => Ok(expected_identity_report().trim_end().to_owned()),
        "migrate" => cmd_migrate(&flags),
        "managed-roots-rollback" => cmd_managed_roots_rollback(&flags),
        "uninstall" => cmd_uninstall(&flags),
        other => Err(format!("unknown subcommand: {other}")),
    }
}

/// Re-serialises `--name value` flags for the cutover parser, which takes the raw pairs.
fn argv_pairs(rest: &[String]) -> Vec<String> {
    let mut out = Vec::new();
    let mut index = 0;
    while index < rest.len() {
        if SWITCHES.contains(&rest[index].trim_start_matches("--")) {
            index += 1;
            continue;
        }
        if matches!(rest[index].as_str(), "--platform" | "--candidate-receipt" | "--candidate-receipt-sha256") {
            index += 2;
            continue;
        }
        out.push(rest[index].clone());
        if let Some(value) = rest.get(index + 1) {
            out.push(value.clone());
        }
        index += 2;
    }
    out
}

fn main() -> ExitCode {
    let argv: Vec<String> = std::env::args().skip(1).collect();
    // The three former Node scripts answer with their own streams and statuses (2, 3, 4 and 5 are answers, not failures), so they do not go through `run`.
    if let Some(exit) = rustright_install::tooling::dispatch(&argv) {
        let _ = std::io::stdout().write_all(exit.stdout.as_bytes());
        let _ = std::io::stderr().write_all(exit.stderr.as_bytes());
        return ExitCode::from(exit.code);
    }
    match run(&argv) {
        Ok(text) => {
            println!("{text}");
            ExitCode::SUCCESS
        }
        Err(message) => {
            eprintln!("rustright-install: {message}");
            ExitCode::FAILURE
        }
    }
}
