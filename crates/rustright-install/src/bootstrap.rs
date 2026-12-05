//! Bootstrap: config generation, tool discovery and staging, and the pure helpers
//! behind them. Port of `bootstrap-macos-cli.mjs` and `bootstrap-windows-cli.mjs`.
//!
//! Bootstrap never activates anything. It writes the config (preserving the operator-tuned
//! values `carry_operator_config` names from an existing one, refusing what it cannot carry
//! and refusing to drop tools) and returns the plan for the service definition and cutover. A merge is judged by the same
//! gate the cutover uses for `--config-next` ([`crate::config_keys::judge_config_change`]): a key the change does not name
//! refuses before anything is written, and the complete semantic diff, the prior config's digest and the migration
//! identifiers are returned for the cutover's receipt and rollback journal. A failed write restores the prior config's exact
//! bytes and reads them back. Node's native resource
//! addon and source-tree digests have no Rust counterpart and are dropped.

use crate::config_keys::{judge_config_change, restore_prior_config, ReleaseMigration};
use crate::fsutil::{create_symlink, sha256_hex, write_atomic};
use crate::launchd::{plist_env_path, render_plist, LABEL};
use crate::runner::CommandRunner;
use crate::runtime::LIVE_DIR;
use crate::task::{ensure_task_registered, render_launcher_vbs, render_task_definition, task_definition_bytes, DEFAULT_TASK_NAME, LAUNCHER_FILE, TASK_XML_FILE, WSCRIPT_PATH};
use rustright_config::config::{carry_operator_config, ChangeContext, ConfigDiffEntry};
use rustright_config::host_sizing::{derive_host_sizing, host_bounds, SizingInput};
use rustright_config::{assert_no_tool_loss, validate_broker_config, BuildBudget, Platform};
use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use std::fs;
use std::io::Read;
use std::path::{Path, PathBuf};

/// Marker every agent shim an install writes carries (the client's `INSTALL_MARKER`).
pub const SHIM_MARKER: &str = rustright_cli::install::INSTALL_MARKER;
/// The marker shims written before the rename carry; still recognised as ours (legacy RightKit spelling: removed by task L-1).
pub const LEGACY_SHIM_MARKER: &str = rustright_cli::install::LEGACY_INSTALL_MARKER;
/// Windows shim directory ownership file. Node `.rightkit-managed-agent-shims.json`.
pub const SHIM_MANIFEST: &str = ".rightkit-managed-agent-shims.json";
/// Default Windows drain wait for bootstrap. Node `drainTimeoutMs` default.
pub const WINDOWS_DRAIN_DEFAULT_MS: u64 = 900_000;

/// Cargo extensions and sccache are copied into the managed root. Node `STANDALONE_MANAGED_TOOLS`.
pub const STANDALONE_TOOLS: &[&str] = &["sccache", "cargo-about", "cargo-outdated", "cargo-audit", "cargo-deny", "cargo-machete", "cargo-upgrade", "cargo-set-version", "cargo-nextest"];

/// Tool ids the broker may pin. Node `KNOWN_TOOLS` (macOS list; Windows omits swift).
pub const KNOWN_TOOLS: &[&str] = &["cargo", "rustc", "rustdoc", "rustup", "sccache", "pnpm", "npm", "swift", "swiftc", "cmake", "make", "clang", "gcc"];

/// A discovered tool: id, real path, its root directory and digest.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DiscoveredTool {
    pub id: String,
    pub path: PathBuf,
    pub sha256: String,
}

/// Parsed bootstrap arguments. Node `parseArgs`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BootstrapArgs {
    pub force: bool,
    pub drain_timeout_ms: u64,
    pub timeout_ms: u64,
    pub control_root: Option<PathBuf>,
    pub external_root: Option<PathBuf>,
    pub cargo_build_jobs: Option<u64>,
}

/// Parses bootstrap flags. Unknown flags are errors, as in Node.
pub fn parse_bootstrap_args(argv: &[String], platform: Platform) -> RkResult<BootstrapArgs> {
    let mut args = BootstrapArgs {
        force: false,
        drain_timeout_ms: if platform == Platform::Windows { WINDOWS_DRAIN_DEFAULT_MS } else { 0 },
        timeout_ms: 120_000,
        control_root: None,
        external_root: None,
        cargo_build_jobs: None,
    };
    let mut index = 0;
    while index < argv.len() {
        let flag = argv[index].as_str();
        let value = || argv.get(index + 1).map(String::as_str).ok_or_else(|| RkError::new(format!("{flag} requires a value")));
        match flag {
            "--force" => {
                args.force = true;
                index += 1;
                continue;
            }
            "--external-root" => args.external_root = Some(PathBuf::from(value()?)),
            "--control-root" => args.control_root = Some(PathBuf::from(value()?)),
            "--drain-timeout-ms" => {
                args.drain_timeout_ms = value()?.parse().map_err(|_| RkError::new("--drain-timeout-ms must be a non-negative integer"))?;
            }
            "--timeout-ms" => {
                let ms: u64 = value()?.parse().map_err(|_| RkError::new("--timeout-ms must be an integer of at least 100"))?;
                if ms < 100 {
                    return Err(RkError::new("--timeout-ms must be an integer of at least 100"));
                }
                args.timeout_ms = ms;
            }
            "--cargo-build-jobs" => {
                let jobs: u64 = value()?.parse().map_err(|_| RkError::new("--cargo-build-jobs must be an integer from 1 to 256"))?;
                if !(1..=256).contains(&jobs) {
                    return Err(RkError::new("--cargo-build-jobs must be an integer from 1 to 256"));
                }
                args.cargo_build_jobs = Some(jobs);
            }
            other => return Err(RkError::new(format!("unknown bootstrap argument: {other}"))),
        }
        index += 2;
    }
    Ok(args)
}

/// Shim table for the discovered tool ids. Node `shimTable`. Windows omits swift and swiftc.
pub fn shim_table(ids: &[&str], platform: Platform) -> Value {
    let mut table = serde_json::Map::new();
    let base: &[&str] = if platform == Platform::Windows {
        &["cargo", "rustc", "rustdoc", "rustup", "pnpm", "npm", "cmake", "make"]
    } else {
        &["cargo", "rustc", "rustdoc", "rustup", "pnpm", "npm", "swift", "swiftc", "cmake", "make"]
    };
    for id in base {
        if ids.contains(id) {
            table.insert((*id).to_owned(), json!(id));
        }
    }
    if ids.contains(&"clang") {
        table.insert("cc".into(), json!("clang"));
        table.insert("c++".into(), json!("clang"));
        table.insert("clang".into(), json!("clang"));
    }
    if ids.contains(&"gcc") {
        table.insert("gcc".into(), json!("gcc"));
    }
    Value::Object(table)
}

/// Whether an sccache version supports client-side compilation: 0.17 or newer. Node `supportsSccacheVersion`.
pub fn supports_client_side_sccache(version: Option<&str>) -> bool {
    let Some(version) = version else {
        return false;
    };
    let parts: Vec<u64> = version.split('.').filter_map(|part| part.parse().ok()).collect();
    matches!(parts.as_slice(), [major, minor, _] if *major > 0 || *minor >= 17)
}

/// Parses `sccache --version` output into `major.minor.patch`. Node `sccacheVersion`.
pub fn parse_sccache_version(text: &str) -> Option<String> {
    let rest = text.split("sccache").nth(1)?;
    let token: String = rest.trim_start().chars().take_while(|c| c.is_ascii_digit() || *c == '.').collect();
    let parts: Vec<&str> = token.split('.').collect();
    (parts.len() >= 3 && parts[..3].iter().all(|p| !p.is_empty())).then(|| format!("{}.{}.{}", parts[0], parts[1], parts[2]))
}

/// Parses `rustc -vV` into `stable-<release>-<host>`. Node `rustcVersionTriple`.
pub fn parse_rustc_version(text: &str) -> Option<String> {
    let field = |key: &str| text.lines().find_map(|line| line.strip_prefix(key).map(|v| v.trim().to_owned()));
    let release = field("release:")?;
    let host = field("host:")?;
    Some(format!("stable-{release}-{host}"))
}

/// Parses the `VolumeUUID` from `diskutil info -plist` output. Node `resolveVolumeId`.
pub fn parse_volume_uuid(plist: &str) -> Option<String> {
    let marker = "<key>VolumeUUID</key>";
    let rest = plist.split(marker).nth(1)?;
    let start = rest.find("<string>")? + "<string>".len();
    let end = rest[start..].find("</string>")?;
    Some(rest[start..start + end].to_owned())
}

/// Whether `whoami /groups` output shows a High integrity level. Node `assertElevatedWindows`.
pub fn is_high_integrity(groups: &str) -> bool {
    groups.contains("S-1-16-12288") || groups.contains("S-1-16-16384")
}

/// Whether a candidate executable is a RightKit shim. Checks the shim's own marker, and in the
/// directory the Windows ownership file. Node `whichUnmanaged` / `whereUnmanaged`.
pub fn is_rightkit_shim(candidate: &Path, platform: Platform) -> bool {
    if platform == Platform::Windows {
        if let Some(dir) = candidate.parent() {
            if dir.join(SHIM_MANIFEST).exists() {
                return true;
            }
        }
    }
    let mut prefix = String::new();
    if let Ok(file) = fs::File::open(candidate) {
        let _ = file.take(1024).read_to_string(&mut prefix);
    }
    prefix.contains(SHIM_MARKER) || prefix.contains(LEGACY_SHIM_MARKER)
}

/// The first candidate that is not a RightKit shim, resolved to its real path. Node `whichUnmanaged`.
pub fn first_unmanaged(candidates: &[PathBuf], platform: Platform) -> RkResult<Option<PathBuf>> {
    for candidate in candidates {
        if is_rightkit_shim(candidate, platform) {
            continue;
        }
        return fs::canonicalize(candidate).map(Some).map_err(|error| RkError::new(error.to_string()));
    }
    Ok(None)
}

/// Copies standalone tools into `<root>/build-control/global/tools/<id>/<sha>/` (`rightkit-build-control` on a root that has not migrated), the
/// digest-named location. Other tools keep their bundle-relative paths. Node `stageManagedTools`.
pub fn stage_managed_tools(tools: &[DiscoveredTool], root: &Path, platform: Platform) -> RkResult<Vec<(DiscoveredTool, PathBuf)>> {
    let mut staged = Vec::new();
    for tool in tools {
        if !STANDALONE_TOOLS.contains(&tool.id.as_str()) {
            staged.push((tool.clone(), tool.path.clone()));
            continue;
        }
        let directory = rustright_core::layout::build_dir(root).join("global").join("tools").join(&tool.id).join(&tool.sha256);
        fs::create_dir_all(&directory).map_err(|error| RkError::new(error.to_string()))?;
        let name = if platform == Platform::Windows { format!("{}.exe", tool.id) } else { tool.id.clone() };
        let target = directory.join(name);
        // Exclusive create, as Node's COPYFILE_EXCL: an existing file is only accepted when its digest matches.
        match copy_exclusive(&tool.path, &target) {
            Ok(()) => {}
            Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists => {
                let existing = crate::fsutil::sha256_file(&target).map_err(|e| RkError::new(e.to_string()))?;
                if existing != tool.sha256 {
                    return Err(RkError::new(format!("managed tool copy conflicts with its digest: {}", target.display())));
                }
            }
            Err(error) => return Err(RkError::new(error.to_string())),
        }
        staged.push((tool.clone(), target));
    }
    Ok(staged)
}

fn copy_exclusive(from: &Path, to: &Path) -> std::io::Result<()> {
    let mut source = fs::File::open(from)?;
    let mut target = fs::OpenOptions::new().write(true).create_new(true).open(to)?;
    std::io::copy(&mut source, &mut target)?;
    rustright_core::fs::durable_sync(&target)
}

/// macOS Rust 1.98 rust-objcopy needs `libLLVM.dylib` beside its target tools. Creates the
/// missing companion links and returns the paths it verified. Node `ensureMacOSRustToolLoaderLinks`.
pub fn ensure_macos_loader_links(cargo: &Path, triples: &[&str]) -> RkResult<Vec<PathBuf>> {
    let Some(toolchain) = cargo.parent().and_then(Path::parent) else {
        return Ok(Vec::new());
    };
    let library = toolchain.join("lib").join("libLLVM.dylib");
    if library.symlink_metadata().is_err() {
        return Ok(Vec::new());
    }
    let mut repaired = Vec::new();
    for triple in triples {
        let objcopy = toolchain.join("lib").join("rustlib").join(triple).join("bin").join("rust-objcopy");
        if objcopy.symlink_metadata().is_err() {
            continue;
        }
        let target = toolchain.join("lib").join("rustlib").join(triple).join("lib").join("libLLVM.dylib");
        fs::create_dir_all(target.parent().unwrap_or(toolchain)).map_err(|error| RkError::new(error.to_string()))?;
        match create_symlink(Path::new("../../../libLLVM.dylib"), &target) {
            Ok(()) => {}
            Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists => {
                let same = fs::canonicalize(&target).ok() == fs::canonicalize(&library).ok();
                if !same {
                    return Err(RkError::new(format!("rust-objcopy loader companion is not owned by this toolchain: {}", target.display())));
                }
            }
            Err(error) => return Err(RkError::new(error.to_string())),
        }
        repaired.push(target);
    }
    Ok(repaired)
}

/// Inputs for [`build_config`]. Discovery and version probes are done by the caller.
#[derive(Debug, Clone)]
pub struct ConfigInput<'a> {
    pub platform: Platform,
    pub external_root: &'a Path,
    /// RightKit's gate root (`broker.gateRoot`): the root that holds `snapshots`. `None` writes no key, which makes the gate share the data root.
    pub gate_root: Option<&'a Path>,
    pub control_root: &'a Path,
    pub tools: &'a [(DiscoveredTool, PathBuf)],
    pub toolchain: Option<String>,
    pub sccache_version: Option<String>,
    pub cpus: u64,
    pub total_memory_bytes: u64,
    pub managed_volume_bytes: u64,
    pub cargo_build_jobs: Option<u64>,
    pub target_triple: &'a str,
}

/// The identity of the volume holding `root`, or the `unknown` placeholder when the host cannot
/// report one (the broker's startup check treats the placeholder as nothing to compare, issue #64).
fn discovered_volume_id(root: &Path, platform: Platform) -> String {
    let system = rustright_config::volume_discovery::SystemVolumes;
    rustright_config::discover_managed_volume(&root.to_string_lossy(), platform, &system)
        .ok()
        .and_then(|volume| volume.volume_id)
        .filter(|id| !id.trim().is_empty())
        .unwrap_or_else(|| "unknown".to_owned())
}

/// Builds a broker config from discovered tools and host facts. Node `buildConfig`. The output
/// is shaped for the broker's schema; the caller validates it.
pub fn build_config(input: &ConfigInput<'_>) -> RkResult<Value> {
    let sizing = derive_host_sizing(&SizingInput {
        cpus: input.cpus,
        total_memory_bytes: input.total_memory_bytes,
        managed_volume_bytes: Some(input.managed_volume_bytes),
        cargo_build_jobs: input.cargo_build_jobs,
        memory_per_job_bytes: rustright_config::host_sizing::MEASURED_BUILD_MEMORY_PER_JOB_BYTES,
    })?;
    let ids: Vec<&str> = input.tools.iter().map(|(tool, _)| tool.id.as_str()).collect();
    let tools_json: Vec<Value> = input
        .tools
        .iter()
        .map(|(tool, path)| {
            json!({
                "id": tool.id,
                "path": path.to_string_lossy(),
                "root": path.parent().map(|p| p.to_string_lossy().into_owned()).unwrap_or_default(),
                "sha256": tool.sha256,
            })
        })
        .collect();
    let sccache_ok = supports_client_side_sccache(input.sccache_version.as_deref());
    let mut defaults = json!({
        "toolchain": input.toolchain.clone().unwrap_or_else(|| format!("stable-{}", input.target_triple)),
        "targetTriple": input.target_triple,
        "targetTriples": [input.target_triple],
        "buildProfile": "development",
        "cacheMode": if sccache_ok { "managed" } else { "disabled" },
        "cargoBuildJobs": sizing.cargo_build_jobs,
    });
    if ids.contains(&"rustc") {
        defaults["rustcToolId"] = json!("rustc");
    }
    if ids.contains(&"rustdoc") {
        defaults["rustdocToolId"] = json!("rustdoc");
    }
    if sccache_ok {
        defaults["sccacheToolId"] = json!("sccache");
    }
    let mut bounds = json!({
        "heartbeatIntervalMs": 5_000, "processGraceMs": 5_000, "jobDeadlineMs": 0,
        "outputBufferBytes": 8 * 1024 * 1024, "outputHeadBytes": 16_384, "outputTailBytes": 16_384,
        "controlConcurrency": 4, "analysisConcurrency": 10, "buildConcurrency": 3, "workspaceWriteConcurrency": 4,
        "workspaceDiscoveryTtlMs": 600_000, "workspaceDiscoveryTimeoutMs": rustright_config::WORKSPACE_DISCOVERY_TIMEOUT_MS,
    });
    for (key, value) in host_bounds(&sizing) {
        bounds[key] = json!(value);
    }
    let mut broker = json!({
        "externalRoot": {
            "path": input.external_root.to_string_lossy(),
            "volumeId": discovered_volume_id(input.external_root, input.platform), "mounted": true, "writable": true, "internal": false,
        },
        "capacityBytes": sizing.capacity_bytes,
        "stateFile": input.control_root.join("state").join("broker.json").to_string_lossy(),
        "activationFencePath": input.control_root.join("state").join("runtime-activation.json").to_string_lossy(),
        // Where the broker writes receipts (`rustright_state::receipts_dir`); the config names it so the two never disagree (audit F07).
        "receiptsDir": rustright_state::receipts_dir(input.external_root).to_string_lossy(),
    });
    let mut config = json!({
        "schemaVersion": 2,
        "broker": {},
        "tools": tools_json,
        "shims": shim_table(&ids, input.platform),
        "externalCommands": [],
        "defaults": defaults,
        "sccache": {
            "mode": if sccache_ok { "managed" } else { "disabled" },
            "clientSide": sccache_ok,
            "lifecycleOwner": if sccache_ok { json!("broker") } else { Value::Null },
            "requireOwnershipProof": sccache_ok,
            "gatewayPort": 4227, "healthLeaseMs": 10_000, "recoveryTimeoutMs": 10_000, "statsIntervalMs": 60_000,
        },
        "outputPolicy": { "mode": "enforce", "allowedSourceDirs": [], "scanRoot": "repository" },
        "bounds": bounds,
        // The one place build storage is sized: the target cap and the compiler-cache ceiling both come from it, so
        // neither is written on its own. Held to what this volume can carry.
        "buildBudget": serde_json::to_value(BuildBudget::for_volume(input.managed_volume_bytes)).map_err(|error| RkError::new(error.to_string()))?,
    });
    if let Some(expected) = input.sccache_version.as_ref().filter(|_| sccache_ok) {
        config["sccache"]["expectedVersion"] = json!(expected);
    }
    if let Some(gate_root) = input.gate_root {
        broker["gateRoot"] = json!(gate_root.to_string_lossy());
    }
    if input.platform == Platform::Windows {
        config["windowsPipe"] = json!(rustright_config::identity::WINDOWS_PIPE);
    } else {
        broker["controlRoot"] = json!(input.control_root.to_string_lossy());
        config["unixSocket"] = json!(input.control_root.join("broker.sock").to_string_lossy());
        config["windowsPipe"] = json!(rustright_config::identity::WINDOWS_PIPE);
    }
    config["broker"] = broker;
    Ok(config)
}

/// Re-applies operator-tuned values from `previous` onto a regenerated config, refusing if any
/// tool would be dropped. Returns the names of preserved settings. Node bootstrap's preserve step.
///
/// BR3: every operator-set key survives. The previous config first goes through the key migration (the removed and renamed
/// keys the release names), so only a named change drops a key; a carried value that does not validate beside the
/// regenerated config is refused with its key path, never reset to the generated one.
pub fn merge_operator_config(next: &mut Value, previous: &Value) -> RkResult<Vec<String>> {
    assert_no_tool_loss(next, previous)?;
    let migrated = migrate_previous(previous)?;
    carry_operator_config(next, &migrated)
}

/// The previous config with the release's removed and renamed keys applied. A previous that is not an object (or not
/// serialisable) passes through unchanged and carries nothing.
fn migrate_previous(previous: &Value) -> RkResult<Value> {
    if !previous.is_object() {
        return Ok(previous.clone());
    }
    let text = serde_json::to_vec(previous).map_err(|error| RkError::new(format!("live config cannot be re-read: {error}")))?;
    crate::config_keys::migrated_value(&text)
}

/// What the config write will do.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ConfigAction {
    /// No live config exists: the generated one is written.
    Create,
    /// The live config already equals the generated one: nothing is written.
    Unchanged,
    /// A live config differs and `--force` was given: its operator-tuned values were carried over.
    Merge { preserved: Vec<String> },
}

/// Decides the config write, with the complete semantic diff. A live config that differs from the generated one may be
/// hand-edited, so it is refused unless `force`. With `force`, the values `carry_operator_config` lists are carried over
/// (BR3): `buildBudget`, `broker.tempRoot`, `bounds`, the compiler-cache cap (larger or smaller), the placement paths and
/// socket names, the stated `defaults` toolchain, target triples, build profile and cache mode, operator shim targets, and
/// every section bootstrap does not generate (`externalCommands`, `indexRefreshRetry`, `coalesceIdenticalRequests`,
/// `adapters`, `buildRules`, `retention`, `scheduler`, `consume`, `admission`, `limits`). What the live config holds under
/// a key bootstrap generates from the host (tools, new shims, tool ids, job count, host-derived bounds) is replaced by the
/// generated one, and each such change is in the diff with its reason. A carried value that does not validate beside the
/// regenerated config refuses with its key path. Any tool the live config names but the generated one drops is refused.
///
/// The merged config is then judged against the live one in the bootstrap context ([`judge_config_change`]): a changed or
/// removed operator key that no release migration in `migrations` (or the config crate's lists) names refuses here, before
/// anything is written. The same gate runs for `--config-next` in the cutover. Node bootstrap's preserve step.
pub fn plan_config_checked(next: &mut Value, existing: Option<&Value>, force: bool, migrations: &[ReleaseMigration<'_>]) -> RkResult<ConfigPlan> {
    validate_broker_config(next).map_err(|error| RkError::new(format!("generated config is not accepted by the broker: {}", error.message)))?;
    let Some(previous) = existing else {
        return Ok(ConfigPlan { action: ConfigAction::Create, diff: Vec::new(), migration_ids: Vec::new() });
    };
    if previous == next {
        return Ok(ConfigPlan { action: ConfigAction::Unchanged, diff: Vec::new(), migration_ids: Vec::new() });
    }
    if !force {
        return Err(RkError::new("live config differs from the generated config and may be hand-edited; re-run with --force to merge it, keeping its operator tuning"));
    }
    let preserved = merge_operator_config(next, previous)?;
    validate_broker_config(next).map_err(|error| RkError::new(format!("merged config is not accepted by the broker: {}", error.message)))?;
    let judgement = judge_config_change(previous, next, migrations, ChangeContext::Bootstrap).map_err(RkError::from)?;
    Ok(ConfigPlan { action: ConfigAction::Merge { preserved }, diff: judgement.diff, migration_ids: judgement.migration_ids })
}

/// [`plan_config_checked`] with no release migration named beyond the config crate's own lists, returning only the action.
pub fn plan_config(next: &mut Value, existing: Option<&Value>, force: bool) -> RkResult<ConfigAction> {
    plan_config_checked(next, existing, force, &[]).map(|plan| plan.action)
}

/// A decided config write: the action, the complete semantic diff against the live config (empty for a first write) and the
/// identifiers of the migrations that authorized changes.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConfigPlan {
    pub action: ConfigAction,
    pub diff: Vec<ConfigDiffEntry>,
    pub migration_ids: Vec<String>,
}

/// The live config's exact bytes if one exists, so a rollback restores them byte for byte.
pub fn read_existing_config_bytes(path: &Path) -> RkResult<Option<Vec<u8>>> {
    match fs::read(path) {
        Ok(bytes) => Ok(Some(bytes)),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(RkError::new(format!("cannot read live config {}: {error}", path.display()))),
    }
}

fn parse_existing_config(bytes: &[u8], path: &Path) -> RkResult<Value> {
    let text = std::str::from_utf8(bytes).map_err(|_| RkError::new(format!("live config {} is not valid JSON: it is not UTF-8", path.display())))?;
    serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("live config {} is not valid JSON: {error}", path.display())))
}

/// Reads the live config if one exists. A file that is not valid JSON is an error, never absent.
pub fn read_existing_config(path: &Path) -> RkResult<Option<Value>> {
    read_existing_config_bytes(path)?.map(|bytes| parse_existing_config(&bytes, path)).transpose()
}

/// The LaunchAgent PATH when bootstrap writes a plist with no operator value to keep.
pub const DEFAULT_SERVICE_PATH: &str = "/usr/bin:/bin:/usr/sbin:/sbin";

/// Service-definition inputs. Only the platform's own fields are read.
#[derive(Debug, Clone, Copy)]
pub struct ServiceDefinition<'a> {
    /// macOS: where the LaunchAgent plist is written, e.g. `~/Library/LaunchAgents/<label>.plist`.
    pub plist: Option<&'a Path>,
    pub label: &'a str,
    /// macOS: the user whose GUI domain must exist before anything is written.
    pub uid: Option<u32>,
    /// Windows: the scheduled task name.
    pub task_name: &'a str,
    pub author: &'a str,
    pub user_id: &'a str,
    /// The runtime root holding the fixed `runtime` and the rollback journal. `None` keeps them in the control root.
    pub runtime_root: Option<&'a Path>,
}

impl Default for ServiceDefinition<'_> {
    fn default() -> Self {
        Self { plist: None, label: LABEL, uid: None, task_name: DEFAULT_TASK_NAME, author: rustright_config::identity::PRODUCT_NAME, user_id: "", runtime_root: None }
    }
}

/// The result of bootstrap: the steps and what was (or would be) written.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BootstrapPlan {
    pub config_path: PathBuf,
    pub config: ConfigAction,
    /// The complete semantic diff of the config write against the live config, each change with the reason it is allowed
    /// (empty for a first write or an unchanged config). The cutover serializes it into its receipt and rollback journal.
    pub config_diff: Vec<ConfigDiffEntry>,
    /// Identifiers of the migrations that authorized changes in `config_diff`.
    pub config_migration_ids: Vec<String>,
    /// The sha256 of the live config's exact bytes before this bootstrap, `None` when there was none.
    pub prior_config_sha256: Option<String>,
    /// Every file that is written, or would be written, config first.
    pub writes: Vec<PathBuf>,
    /// Human-readable steps for the PLAN output.
    pub steps: Vec<String>,
    pub applied: bool,
}

/// Plans, and with `apply` performs, bootstrap: the generated config, then the service
/// definition. Nothing is started; cutover does that. Dry-run writes nothing. Every system
/// effect goes through `runner`, and only Windows task registration runs one, only on `apply`.
pub fn run_bootstrap(config_input: &ConfigInput<'_>, service: &ServiceDefinition<'_>, force: bool, apply: bool, runner: &dyn CommandRunner) -> RkResult<BootstrapPlan> {
    let control = config_input.control_root;
    let runtime_root = service.runtime_root.unwrap_or(control);
    let platform = config_input.platform;
    let config_path = control.join("config.json");
    let mut next = build_config(config_input)?;
    // The exact bytes are kept: a failed write restores them, and the journal snapshot below holds the same bytes.
    let existing_bytes = read_existing_config_bytes(&config_path)?;
    let existing = existing_bytes.as_deref().map(|bytes| parse_existing_config(bytes, &config_path)).transpose()?;
    let ConfigPlan { action, diff: config_diff, migration_ids: config_migration_ids } = plan_config_checked(&mut next, existing.as_ref(), force, &[])?;
    let config_text = config_path.to_string_lossy().into_owned();
    // Inside the signed bundle when the selected runtime holds one (macOS); a first bootstrap has no
    // runtime yet and names the bare path, which the first cutover rewrites.
    let broker = crate::runtime::broker_executable(&runtime_root.join(LIVE_DIR), platform).to_string_lossy().into_owned();
    let mut steps = Vec::new();
    let mut writes = Vec::new();
    let mut pending: Vec<(PathBuf, Vec<u8>)> = Vec::new();
    let mut task_xml = None;

    if platform == Platform::Windows {
        let launcher = control.join(LAUNCHER_FILE);
        let xml_path = control.join(TASK_XML_FILE);
        let launcher_text = launcher.to_string_lossy().into_owned();
        let vbs = render_launcher_vbs(&broker, &config_text).into_bytes();
        let xml = task_definition_bytes(&render_task_definition(&broker, &config_text, service.author, service.user_id, Some(&launcher_text), WSCRIPT_PATH));
        pending.push((launcher.clone(), vbs));
        pending.push((xml_path.clone(), xml));
        writes.push(launcher);
        writes.push(xml_path.clone());
        task_xml = Some(xml_path);
    } else {
        let uid = service.uid.ok_or_else(|| RkError::new("--uid is required on macOS"))?;
        let domain = format!("gui/{uid}");
        if runner.run("launchctl", &["print", &domain])?.status != 0 {
            return Err(RkError::new(format!("no GUI login session for uid {uid} (launchctl {domain} unavailable); log in at the Mac before bootstrap, nothing was written")));
        }
        let plist = service.plist.ok_or_else(|| RkError::new("--plist is required on macOS"))?;
        let existing_plist = fs::read_to_string(plist).ok();
        // An operator's PATH is kept; the plist is regenerated around it.
        let path_env = existing_plist.as_deref().and_then(plist_env_path).unwrap_or_else(|| DEFAULT_SERVICE_PATH.to_owned());
        let contents = render_plist(service.label, &broker, &config_text, &path_env);
        match existing_plist {
            Some(current) if current == contents => {}
            Some(_) if !force => {
                return Err(RkError::new(format!("LaunchAgent plist {} differs from the generated one; re-run with --force to regenerate it", plist.display())));
            }
            _ => {
                pending.push((plist.to_path_buf(), contents.into_bytes()));
                writes.push(plist.to_path_buf());
            }
        }
    }
    if action != ConfigAction::Unchanged {
        writes.insert(0, config_path.clone());
        let mut bytes = serde_json::to_vec_pretty(&next).map_err(|error| RkError::new(error.to_string()))?;
        bytes.push(b'\n');
        pending.insert(0, (config_path.clone(), bytes));
    }
    let mut plan_steps = vec![match &action {
        ConfigAction::Create => format!("write generated config {}", config_path.display()),
        ConfigAction::Unchanged => format!("config {} already matches the generated config", config_path.display()),
        ConfigAction::Merge { preserved } => format!("merge into live config {} keeping operator tuning: {}", config_path.display(), preserved.join(", ")),
    }];
    for path in writes.iter().skip(usize::from(action != ConfigAction::Unchanged)) {
        plan_steps.push(format!("write service definition {}", path.display()));
    }
    if platform == Platform::Windows {
        plan_steps.push(format!("register scheduled task {} (existing task is re-enabled, not re-created)", service.task_name));
    }
    for entry in &config_diff {
        let show = |value: &Option<Value>| value.as_ref().map_or_else(|| "absent".to_owned(), Value::to_string);
        plan_steps.push(format!("config change {}: {} -> {} ({})", entry.key_path, show(&entry.old), show(&entry.new), entry.reason));
    }
    steps.extend(plan_steps);
    if apply {
        fs::create_dir_all(control).map_err(|error| RkError::new(error.to_string()))?;
        // A prior runtime is selected: journal its config and service definition before the first
        // rewrite, so a failed first cutover restores what actually ran (Node plist or task files).
        if config_path.is_file() {
            let definitions: Vec<PathBuf> = pending.iter().map(|(path, _)| path.clone()).filter(|path| path != &config_path).collect();
            crate::selection::snapshot_selection_split(runtime_root, Some(control), &config_path, None, &definitions, platform)?;
        }
        let mut config_written = false;
        let mut failure: Option<RkError> = None;
        for (path, bytes) in &pending {
            if let Err(error) = write_atomic(path, bytes, if path == &config_path { 0o600 } else { 0o644 }, platform) {
                failure = Some(error);
                break;
            }
            if path == &config_path {
                config_written = true;
                // Read back what is installed: the file must be exactly the bytes that were judged.
                if !matches!(fs::read(&config_path), Ok(read) if read == *bytes) {
                    failure = Some(RkError::new(format!("config {} did not read back the bytes that were written", config_path.display())));
                    break;
                }
            }
        }
        if failure.is_none() {
            if let Some(xml) = &task_xml {
                failure = ensure_task_registered(runner, service.task_name, Some(xml)).err();
            }
        }
        if let Some(error) = failure {
            if !config_written {
                return Err(error);
            }
            // A later write failed after the config changed: put the prior bytes back (or remove a config this run created).
            return Err(RkError::new(match restore_prior_config(&config_path, existing_bytes.as_deref(), platform) {
                Ok(outcome) => format!("{}; the config was restored to its prior state (sha256 read back: {})", error.message, outcome.readback_sha256.as_deref().unwrap_or("absent")),
                Err(restore) => format!("{}; restoring the prior config also failed: {}", error.message, restore.message),
            }));
        }
    }
    let prior_config_sha256 = existing_bytes.as_deref().map(sha256_hex);
    Ok(BootstrapPlan { config_path, config: action, config_diff, config_migration_ids, prior_config_sha256, writes, steps, applied: apply })
}

/// Parses the discovered-tools file bootstrap takes in place of discovery: a JSON array of
/// `{"id", "path", "sha256"}`, with absolute paths and 64-character digests.
pub fn parse_tools_json(text: &str) -> RkResult<Vec<DiscoveredTool>> {
    let items: Vec<Value> = serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("tools file is not a JSON array: {error}")))?;
    items
        .iter()
        .map(|item| {
            let id = item.get("id").and_then(Value::as_str).unwrap_or_default();
            let path = item.get("path").and_then(Value::as_str).unwrap_or_default();
            let sha256 = item.get("sha256").and_then(Value::as_str).unwrap_or_default().to_ascii_lowercase();
            if !KNOWN_TOOLS.contains(&id) {
                return Err(RkError::new(format!("tools file names an unknown tool id: {id:?}")));
            }
            if !Path::new(path).is_absolute() {
                return Err(RkError::new(format!("tool {id} path must be absolute")));
            }
            if !crate::fsutil::is_hex_digest(&sha256, 64, 64) {
                return Err(RkError::new(format!("tool {id} sha256 must be a 64-character digest")));
            }
            Ok(DiscoveredTool { id: id.to_owned(), path: PathBuf::from(path), sha256 })
        })
        .collect()
}
