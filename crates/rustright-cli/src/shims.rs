//! Shim registry and managed-agent request construction.
//!
//! Argv policy (execution checks, rustup validation, argv redirect rules) belongs to
//! `rustright-policy`, not here. The broker is the enforcement point for argv policy. A nested
//! `rustc`/`rustdoc` request carries its delegated environment subset
//! (`captureDelegatedCompilerEnvironment`, `rustright_policy`).

use rustright_config::paths::{self, Platform};
use rustright_core::{RkError, RkResult};
use rustright_protocol::{BuildPriority, BuildRequest, Execution, Frontend, ManagedAgentRequest, Profile, RuntimeIdentity, BUILD_CONTROL_PROTOCOL};
use serde_json::Map;
use std::collections::BTreeMap;

/// The shims `rustright` installs. Also the `argv[0]` names that select managed-shim mode.
pub const INSTALLED_MANAGED_SHIMS: [&str; 4] = ["cargo", "rustc", "rustdoc", "rustup"];

/// Environment keys captured into `observedEnvironment` (`MANAGED_RUST_ENVIRONMENT_KEYS`).
/// Matched case-insensitively; the broker validates them.
pub const MANAGED_RUST_ENVIRONMENT_KEYS: [&str; 19] = [
    "CARGO_HOME",
    "CARGO_TARGET_DIR",
    "CARGO_BUILD_TARGET",
    "CARGO_BUILD_TARGET_DIR",
    "CARGO_BUILD_BUILD_DIR",
    "CARGO_BUILD_RUSTC",
    "CARGO_BUILD_RUSTDOC",
    "CARGO_BUILD_RUSTC_WRAPPER",
    "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER",
    "CARGO_BUILD_RUSTFLAGS",
    "CARGO_ENCODED_RUSTFLAGS",
    "CARGO_INSTALL_ROOT",
    "RUSTUP_HOME",
    "RUSTC",
    "RUSTDOC",
    "RUSTFLAGS",
    "RUSTDOCFLAGS",
    "RUSTC_WRAPPER",
    "RUSTC_WORKSPACE_WRAPPER",
];

pub const ENV_BUILD_PRIORITY: &str = "RUSTRIGHT_BUILD_PRIORITY";
pub const ENV_PARENT_REQUEST_ID: &str = "RUSTRIGHT_PARENT_REQUEST_ID";
/// Comma-separated exclusive classes a submitter declares, for example `mac-heavy-model`: the broker runs
/// at most one root holding a class at a time and queues the rest behind it.
pub const ENV_EXCLUSIVE: &str = "RUSTRIGHT_EXCLUSIVE";
/// The broker cancels the job if this client's connection closes before the job ends. On by default; `0` opts out (a job meant to be re-joined by id).
pub const ENV_CANCEL_ON_DISCONNECT: &str = "RUSTRIGHT_CANCEL_ON_DISCONNECT";
/// The id of a quiet lease (`rustright quiet acquire`) this job runs under: while the lease is held, the broker
/// starts only the roots that name it and queues the rest. A root naming a lease that is gone runs as an ordinary one.
pub const ENV_QUIET_LEASE: &str = "RUSTRIGHT_QUIET_LEASE";
/// Gate invocation identifier carried for receipt correlation.
pub const ENV_GATE_RUN: &str = "RUSTRIGHT_GATE_RUN";
pub const ENV_GATE_COMMIT: &str = "RUSTRIGHT_GATE_COMMIT";
pub const ENV_CLASS_A: &str = "RUSTRIGHT_CLASS_A";
/// The gate's snapshot lock file name, forwarded to the broker in the request environment so it resolves
/// the same lock the gate holds (`gate_admission::gate_lock_file_override`).
pub const ENV_GATE_LOCK_FILE: &str = "RUSTRIGHT_GATE_LOCK_FILE";
/// Set to `1` to require a warm target: the broker refuses a root compile before spawn when its target generation is cold.
pub const ENV_REQUIRE_WARM: &str = "RUSTRIGHT_REQUIRE_WARM";
/// Request-id contract (`docs/contracts/request-id.md`, ADR-0002): a file path. At submit the client writes the
/// broker request id there as `rustright.request-ref.v1`. Unset or empty: nothing is written.
pub const ENV_REQUEST_ID_FILE: &str = "RUSTRIGHT_REQUEST_ID_FILE";
/// For `rustright run`: the caller's environment variables to forward to the adapter, comma-separated.
pub const ENV_ADAPTER_ENV: &str = "RUSTRIGHT_ADAPTER_ENV";
/// Names of caller variables to forward to a `cargo test`, comma-separated; the host must allow them
/// (`buildRules.forwardTestEnv`).
pub const ENV_FORWARD_ENV: &str = "RUSTRIGHT_FORWARD_ENV";

/// A gate request's attestation nonce, chosen by the caller: 64 to 128 lowercase hex characters (GB-101). Unset, the client makes a fresh one, as
/// every gate request has had since the reset. A contract-test run derives one per broker call from its run id and the gate under test, so a verifier
/// can tell that a signed receipt was made for that run. A malformed value refuses the request. The retired `RUSTRIGHT_ATTEST_NONCE` is still ignored.
pub const ENV_RECEIPT_NONCE: &str = "RUSTRIGHT_RECEIPT_NONCE";

/// The value of the variable `name`. The legacy `RIGHTKIT_*` spellings are no longer read (task L-1): the gate sends only the current names.
pub fn env_var<'a>(environment: &'a BTreeMap<String, String>, name: &str) -> Option<&'a String> {
    environment.get(name)
}

/// A fresh attestation nonce: 64 lowercase hex characters from the OS RNG (two version-4 UUIDs).
fn fresh_nonce() -> String {
    format!("{}{}", uuid::Uuid::new_v4().simple(), uuid::Uuid::new_v4().simple())
}

/// For `rustright run`: the forwarded environment named by `RUSTRIGHT_ADAPTER_ENV`. A named variable that is
/// unset is refused rather than silently dropped.
pub fn adapter_environment(environment: &BTreeMap<String, String>) -> RkResult<BTreeMap<String, String>> {
    let mut forwarded = BTreeMap::new();
    for key in env_var(environment, ENV_ADAPTER_ENV).map(String::as_str).unwrap_or("").split(',').map(str::trim).filter(|key| !key.is_empty()) {
        // Broker-controlled names never ride an adapter request: the broker
        // refuses them too (`check_environment`).
        if rustright_policy::adapter::is_reserved_env_key(key) {
            return Err(RkError::new(format!("{ENV_ADAPTER_ENV} names {key}, which is broker-controlled and cannot be forwarded to an adapter")));
        }
        let value = environment.get(key).ok_or_else(|| RkError::new(format!("{ENV_ADAPTER_ENV} names {key}, which is not set")))?;
        forwarded.insert(key.to_owned(), value.clone());
    }
    Ok(forwarded)
}
pub const ENV_PARENT_CAPABILITY_TOKEN: &str = "RUSTRIGHT_PARENT_CAPABILITY_TOKEN";

/// Maximum job/request id length in UTF-16 code units (`jobId`).
const MAX_JOB_ID_UTF16: usize = 200;

/// Frontend a registered shim name maps to (`SHIM_ALIASES`). `None` if unregistered.
pub fn shim_frontend(shim: &str) -> Option<Frontend> {
    Some(match shim {
        "cargo" | "rustc" | "rustdoc" | "rustup" => Frontend::Cargo,
        "pnpm" | "npm" => Frontend::NodePnpm,
        "node-gyp" => Frontend::NodeGyp,
        "swift" | "swiftc" => Frontend::Swiftpm,
        "cmake" => Frontend::Cmake,
        "make" => Frontend::Make,
        "cc" | "c++" | "clang" | "gcc" => Frontend::RawCompiler,
        "adapter" => Frontend::Adapter,
        _ => return None,
    })
}

/// Shim name a `rustright build <frontend> -- ...` invocation uses (`FRONTEND_SHIMS`).
pub fn frontend_shim(frontend: &str) -> Option<&'static str> {
    Some(match frontend {
        "cargo" => "cargo",
        "swiftpm" => "swift",
        "node-pnpm" => "pnpm",
        "node-gyp" => "node-gyp",
        "cmake" => "cmake",
        "make" => "make",
        "raw-compiler" => "cc",
        _ => return None,
    })
}

/// Last path component, splitting on both separators so Windows `argv[0]` values work.
pub fn basename(value: &str) -> &str {
    value.rsplit(['/', '\\']).next().unwrap_or(value)
}

/// `shimName`: basename, without a `.cmd`/`.exe`/`.ps1` suffix, lowercased, must be registered.
pub fn shim_name(argv0: &str) -> RkResult<String> {
    let lower = basename(argv0).to_lowercase();
    let name = [".cmd", ".exe", ".ps1"].iter().find_map(|suffix| lower.strip_suffix(suffix)).unwrap_or(&lower).to_string();
    if shim_frontend(&name).is_none() {
        let shown = if name.is_empty() { "<empty>" } else { name.as_str() };
        return Err(RkError::new(format!("unregistered managed-agent shim: {shown}")));
    }
    Ok(name)
}

/// `jobId`: a non-empty string of at most 200 UTF-16 code units, else a usage error.
pub fn job_id(value: &str) -> RkResult<String> {
    if value.trim().is_empty() {
        return Err(RkError::new("non-empty request id is required"));
    }
    // E2E L5-02: a 300 character id was refused with "non-empty request id is required", naming a rule it did not break.
    if value.encode_utf16().count() > MAX_JOB_ID_UTF16 {
        return Err(RkError::new(format!("request id is longer than {MAX_JOB_ID_UTF16} UTF-16 code units")));
    }
    Ok(value.to_string())
}

/// `buildPriority`: `RUSTRIGHT_BUILD_PRIORITY` must be one of the three exact names when set.
pub fn build_priority(environment: &BTreeMap<String, String>) -> RkResult<Option<BuildPriority>> {
    match env_var(environment, ENV_BUILD_PRIORITY).map(String::as_str) {
        None => Ok(None),
        Some("INSTALLER") => Ok(Some(BuildPriority::Installer)),
        Some("INTERACTIVE") => Ok(Some(BuildPriority::Interactive)),
        Some("BATCH") => Ok(Some(BuildPriority::Batch)),
        Some(_) => Err(RkError::new("RUSTRIGHT_BUILD_PRIORITY must be INSTALLER, INTERACTIVE, or BATCH")),
    }
}

/// `captureManagedRustEnvironment`: copies the controlled keys (case-insensitive match).
pub fn capture_managed_rust_environment(environment: &BTreeMap<String, String>) -> BTreeMap<String, String> {
    environment
        .iter()
        .filter(|(key, _)| {
            let upper = key.to_uppercase();
            MANAGED_RUST_ENVIRONMENT_KEYS.contains(&upper.as_str())
        })
        .map(|(key, value)| (key.clone(), value.clone()))
        .collect()
}

fn resolve_path(workspace: &str, value: &str) -> String {
    let platform = Platform::host();
    if paths::is_absolute(platform, value) {
        paths::normalize(platform, value)
    } else {
        paths::join(platform, workspace, &[value])
    }
}

fn dirname(path: &str) -> String {
    let separator = Platform::host().separator();
    match path.rfind(separator) {
        Some(0) => separator.to_string(),
        Some(index) => path[..index].to_string(),
        None => ".".to_string(),
    }
}

/// `normalizedInvocation`: selects the workspace from `--manifest-path` (Cargo)
/// or `--dir`/`-C`/`--prefix` (pnpm/npm) and removes those flags from argv.
pub fn normalized_invocation(frontend: Frontend, argv: &[String], workspace: &str) -> RkResult<(Vec<String>, String)> {
    match frontend {
        Frontend::Cargo => {
            let separator = argv.iter().position(|value| value == "--");
            let index = argv.iter().enumerate().position(|(candidate, value)| separator.is_none_or(|sep| candidate < sep) && (value == "--manifest-path" || value.starts_with("--manifest-path=")));
            if let Some(index) = index {
                let manifest = if argv[index] == "--manifest-path" { argv.get(index + 1).cloned() } else { Some(argv[index]["--manifest-path=".len()..].to_string()) };
                if let Some(manifest) = manifest.filter(|value| !value.is_empty()) {
                    let selected = resolve_path(workspace, &manifest);
                    let mut values = argv.to_vec();
                    if argv[index] == "--manifest-path" {
                        values[index + 1] = selected.clone();
                    } else {
                        values[index] = format!("--manifest-path={selected}");
                    }
                    return Ok((values, dirname(&selected)));
                }
            }
            Ok((argv.to_vec(), workspace.to_string()))
        }
        Frontend::NodePnpm => {
            let mut values = argv.to_vec();
            let mut index = 0;
            while index < values.len() {
                let value = values[index].clone();
                if ["--dir", "-C", "--prefix"].contains(&value.as_str()) {
                    let next = values.get(index + 1).filter(|candidate| !candidate.is_empty()).cloned().ok_or_else(|| RkError::new(format!("{value} requires a workspace path")))?;
                    let selected = resolve_path(workspace, &next);
                    values.drain(index..index + 2);
                    return Ok((values, selected));
                }
                let inline = value.strip_prefix("--dir=").or_else(|| value.strip_prefix("--prefix="));
                if let Some(path) = inline.filter(|candidate| !candidate.is_empty()) {
                    let selected = resolve_path(workspace, path);
                    values.remove(index);
                    return Ok((values, selected));
                }
                index += 1;
            }
            Ok((values, workspace.to_string()))
        }
        _ => Ok((argv.to_vec(), workspace.to_string())),
    }
}

/// Inputs to [`create_managed_agent_request`]. `workspace` must be absolute.
#[derive(Debug, Clone, Copy)]
pub struct ManagedRequestInput<'a> {
    pub argv0: &'a str,
    pub argv: &'a [String],
    pub workspace: &'a str,
    pub environment: &'a BTreeMap<String, String>,
    pub runtime: &'a RuntimeIdentity,
}

/// `createManagedAgentRequest`: the `MANAGED_AGENT` message a shim submits.
/// The message carries no `entrypoint`; [`create_client_request`] adds one.
/// Parses `RUSTRIGHT_EXCLUSIVE`: names separated by commas, each 1 to 64 of `a-z 0-9 - _ .`, deduplicated and
/// sorted. A malformed name is refused rather than dropped: a silently ignored class would let two heavy
/// runs overlap, which is the failure the declaration exists to prevent.
pub fn exclusive_classes(raw: Option<&str>) -> RkResult<Vec<String>> {
    let mut classes = Vec::new();
    for name in raw.unwrap_or("").split(',').map(str::trim).filter(|name| !name.is_empty()) {
        let valid = name.len() <= 64 && name.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'-' | b'_' | b'.'));
        if !valid {
            return Err(RkError::new(format!("{ENV_EXCLUSIVE}: invalid class name {name:?} (use 1 to 64 of a-z, 0-9, '-', '_', '.')")));
        }
        if !classes.iter().any(|known| known == name) {
            classes.push(name.to_owned());
        }
    }
    classes.sort();
    Ok(classes)
}

/// Read-only requests keep their ordinary probe path when reset markers are inherited.
/// Reuse the broker's production classifiers; ambiguous Cargo argv still needs reset admission.
pub(crate) fn reset_observation(shim: &str, argv: &[String]) -> bool {
    (shim == "cargo" && rustright_policy::build_rules::observation_only_cargo(argv)) || rustright_policy::command_policy::uncarried_snapshot_probe(shim, argv)
}

pub fn create_managed_agent_request(input: &ManagedRequestInput<'_>) -> RkResult<ManagedAgentRequest> {
    let shim = shim_name(input.argv0)?;
    let frontend = shim_frontend(&shim).ok_or_else(|| RkError::new(format!("unregistered managed-agent shim: {shim}")))?;
    let submitted_workspace = paths::normalize(Platform::host(), input.workspace);
    let (argv, workspace) = normalized_invocation(frontend, input.argv, &submitted_workspace)?;
    let parent_id = env_var(input.environment, ENV_PARENT_REQUEST_ID);
    // A nested rustc/rustdoc (sccache's `rustc -vV`, a build script's compiler) carries only the delegated environment subset and no observed
    // environment: the broker re-checks the subset with `normalize_delegated_compiler_environment` and ignores the observed one.
    let nested_compiler = parent_id.is_some() && (shim == "rustc" || shim == "rustdoc");
    let observed_environment = if nested_compiler { BTreeMap::new() } else { capture_managed_rust_environment(input.environment) };
    let mut delegated_environment = if nested_compiler {
        let pairs: Vec<(String, String)> = input.environment.iter().map(|(key, value)| (key.clone(), value.clone())).collect();
        rustright_policy::capture_delegated_compiler_environment(&pairs)?.into_iter().collect()
    } else {
        BTreeMap::new()
    };
    // Forward the gate lock file name in the request environment (the broker reads it there first).
    if parent_id.is_none() {
        if let Some(lock_file) = env_var(input.environment, ENV_GATE_LOCK_FILE).filter(|value| !value.is_empty()) {
            delegated_environment.insert(ENV_GATE_LOCK_FILE.to_owned(), lock_file.clone());
        }
    }
    let exclusive = exclusive_classes(env_var(input.environment, ENV_EXCLUSIVE).map(String::as_str))?;
    let priority = build_priority(input.environment)?;
    let reset_requested = parent_id.is_none() && !reset_observation(&shim, &argv);
    let gate_commit = if reset_requested { env_var(input.environment, ENV_GATE_COMMIT).cloned() } else { None };
    let class_a = if reset_requested { env_var(input.environment, ENV_CLASS_A).cloned() } else { None };
    if gate_commit.is_some() != class_a.is_some() {
        let code = if class_a.is_none() { "RK_CLASS_A_INVALID" } else { "RK_GATE_REQUEST" };
        return Err(RkError::coded(rustright_core::ErrorCode::new(code), "gate requests require both RUSTRIGHT_GATE_COMMIT and RUSTRIGHT_CLASS_A"));
    }
    let gate_request = gate_commit.is_some();
    if let Some(commit) = &gate_commit {
        if !matches!(commit.len(), 40 | 64) || !commit.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)) {
            return Err(RkError::coded(rustright_core::ErrorCode::new("RK_GATE_REQUEST"), "gate request requires a full commit id"));
        }
        if !std::path::Path::new(class_a.as_deref().unwrap_or_default()).is_absolute() {
            return Err(RkError::coded(rustright_core::ErrorCode::new("RK_CLASS_A_INVALID"), "gate request requires an absolute Class A verdict path"));
        }
    }
    // Signing remains available for CI without a caller nonce or carrier protocol; a caller that wants its receipts tied to a run names the nonce.
    let attestation = match gate_request.then(|| env_var(input.environment, ENV_RECEIPT_NONCE).cloned().unwrap_or_else(fresh_nonce)) {
        None => None,
        Some(nonce) => {
            let attestation = rustright_protocol::attestation::Attestation { nonce, input_manifest: None, outputs: Vec::new() };
            attestation.check_shape().map_err(|message| RkError::coded(rustright_core::ErrorCode::new("RK_ATTESTATION_INVALID"), format!("{ENV_RECEIPT_NONCE}: {message}")))?;
            Some(attestation)
        }
    };
    let execution = match parent_id {
        None => None,
        Some(parent) => Some(Execution { mode: Some("NESTED".to_string()), parent_id: Some(job_id(parent)?), capability_token: env_var(input.environment, ENV_PARENT_CAPABILITY_TOKEN).cloned() }),
    };
    let test_environment = if shim == "cargo" && parent_id.is_none() { declared_test_environment(&workspace, &argv, input.environment)? } else { BTreeMap::new() };
    // Names only, never values: what the caller's environment held that the broker was not sent. The client's own control variables are not the caller's
    // build environment, so they are left out.
    let dropped_environment = if parent_id.is_none() {
        let mut names: Vec<String> = input
            .environment
            .keys()
            .filter(|name| {
                let upper = name.to_uppercase();
                !observed_environment.contains_key(*name)
                    && !delegated_environment.contains_key(*name)
                    && !test_environment.contains_key(*name)
                    && !upper.starts_with("RUSTRIGHT_")
                    && !upper.starts_with("RIGHTKIT_")
            })
            .cloned()
            .collect();
        names.sort();
        names
    } else {
        Vec::new()
    };
    Ok(ManagedAgentRequest {
        protocol: BUILD_CONTROL_PROTOCOL.to_string(),
        runtime: input.runtime.clone(),
        shim,
        observed_environment,
        request: BuildRequest { frontend, argv, workspace, environment: delegated_environment, profile: Some(Profile::ManagedAgent), configuration: Some(Map::new()), managed_tool_root: None },
        priority,
        execution,
        evidence_class: None,
        id: None,
        exclusive,
        // On unless the caller says `0`: a `rustright` that is killed or hung up on must not leave its build holding the repository's
        // slot (docs/using-the-broker.md "A run dies with its clients"; audit GB-52). The broker's disconnect grace still lets a client
        // that is merely reconnecting come back.
        cancel_on_disconnect: env_var(input.environment, ENV_CANCEL_ON_DISCONNECT).is_none_or(|value| value != "0"),
        adapter: None,
        attestation,
        credential_stdin: None,
        entrypoint: None,
        test_environment,
        quiet_lease: if parent_id.is_none() { quiet_lease(input.environment)? } else { None },
        gate_commit,
        class_a,
        dropped_environment,
        require_warm: parent_id.is_none() && env_var(input.environment, ENV_REQUIRE_WARM).is_some_and(|v| v.trim() == "1"),
        run: if parent_id.is_none() { env_var(input.environment, ENV_GATE_RUN).map(|v| v.trim()).filter(|v| !v.is_empty()).map(str::to_owned) } else { None },
    })
}

/// Parses `RUSTRIGHT_QUIET_LEASE`: a lease id is 1 to 200 of `a-z A-Z 0-9 - _ .`. An empty value names no lease; a
/// malformed one is refused rather than dropped, since a root that silently lost its lease would queue behind the very
/// window its caller opened.
pub fn quiet_lease(environment: &BTreeMap<String, String>) -> RkResult<Option<String>> {
    let Some(value) = env_var(environment, ENV_QUIET_LEASE).map(|value| value.trim()).filter(|value| !value.is_empty()) else { return Ok(None) };
    let valid = value.len() <= 200 && value.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.'));
    if !valid {
        return Err(RkError::new(format!("{ENV_QUIET_LEASE}: invalid lease id {value:?} (use 1 to 200 of a-z, A-Z, 0-9, '-', '_', '.')")));
    }
    Ok(Some(value.to_owned()))
}

/// The caller's values for the names declared in the nearest test-environment declaration between `workspace`
/// and its repository root, plus the names in `RUSTRIGHT_FORWARD_ENV`, for a runtime Cargo command only. Unset
/// names are left out.
fn declared_test_environment(workspace: &str, argv: &[String], environment: &BTreeMap<String, String>) -> RkResult<BTreeMap<String, String>> {
    use rustright_policy::test_env::{find_declaration, is_runtime_command};
    if !is_runtime_command(argv) {
        return Ok(BTreeMap::new());
    }
    let start = std::path::Path::new(workspace);
    let repository = start.ancestors().find(|dir| dir.join(".git").exists());
    let mut names = find_declaration(start, repository).map_err(|e| RkError::new(format!("test environment: {e}")))?.map(|declaration| declaration.names).unwrap_or_default();
    // Extra names the caller asks to forward; the broker admits them only for `cargo test` and only when the
    // host's `buildRules.forwardTestEnv` lists them, and refuses the request otherwise.
    if let Some(list) = env_var(environment, ENV_FORWARD_ENV) {
        names.extend(list.split(',').map(str::trim).filter(|name| !name.is_empty()).map(str::to_owned));
    }
    Ok(names.iter().filter_map(|name| environment.get(name).map(|value| (name.clone(), value.clone()))).collect())
}

/// Builds the client request: parses `rustright <shim> ...` or `rustright build <frontend> -- ...`.
pub fn create_client_request(argv: &[String], workspace: &str, environment: &BTreeMap<String, String>, runtime: &RuntimeIdentity) -> RkResult<ManagedAgentRequest> {
    // `rustright run -- <command> [args]` (issue #40): the generic external-command path. It is submitted exactly as
    // `rustright cargo <command> [args]` is, so the broker's external-command policy decides whether `<command>` is
    // registered (`RK_UNKNOWN_COMMAND` otherwise). The client only shapes the request.
    // `rustright run --cwd DIR -- <command> [args]` is the same with the command's working directory set to DIR
    // (relative to the caller's directory; it must exist). The broker runs the command in the submitted workspace.
    let run_generic = argv.first().map(String::as_str) == Some("run") && matches!(argv.get(1).map(String::as_str), Some("--") | Some("--cwd"));
    if run_generic {
        let (selected, rest) = if argv[1] == "--cwd" {
            match (argv.get(2), argv.get(3).map(String::as_str)) {
                (Some(dir), Some("--")) if !dir.is_empty() => {
                    let resolved = resolve_path(workspace, dir);
                    if !std::path::Path::new(&resolved).is_dir() {
                        return Err(RkError::new(format!("run --cwd: not a directory: {resolved}")));
                    }
                    (resolved, &argv[4..])
                }
                _ => return Err(RkError::new("usage: rustright run [--cwd DIR] -- <command> [args...]")),
            }
        } else {
            (workspace.to_owned(), &argv[2..])
        };
        match rest.first() {
            Some(command) if !command.is_empty() && !command.starts_with('-') => {}
            _ => return Err(RkError::new("usage: rustright run -- <command> [args...]")),
        }
        let mut message = create_managed_agent_request(&ManagedRequestInput { argv0: "cargo", argv: rest, workspace: &selected, environment, runtime })?;
        message.entrypoint = Some("rustright".to_string());
        return Ok(message);
    }
    // `rustright run <adapter> -- <args>`: a broker-registered adapter (`docs/contracts/attested-runs.md`).
    if argv.first().map(String::as_str) == Some("run") {
        let (adapter, rest) = match (argv.get(1), argv.get(2).map(String::as_str)) {
            (Some(adapter), Some("--")) if !adapter.is_empty() && !adapter.starts_with('-') => (adapter.clone(), argv[3..].to_vec()),
            _ => return Err(RkError::new("usage: rustright run <adapter> -- <args>")),
        };
        let mut message = create_managed_agent_request(&ManagedRequestInput { argv0: "adapter", argv: &rest, workspace, environment, runtime })?;
        message.adapter = Some(adapter);
        message.request.environment = adapter_environment(environment)?;
        message.observed_environment = BTreeMap::new();
        message.entrypoint = Some("rustright".to_string());
        return Ok(message);
    }
    let (shim, tool_args): (String, Vec<String>) = if argv.first().map(String::as_str) == Some("build") {
        let frontend = argv.get(1).map(String::as_str).unwrap_or("");
        let shim = match (frontend_shim(frontend), argv.get(2).map(String::as_str)) {
            (Some(shim), Some("--")) => shim,
            _ => return Err(RkError::new("usage: rustright build <registered-frontend> -- <args>")),
        };
        (shim.to_string(), argv[3..].to_vec())
    } else {
        match argv.first().map(String::as_str) {
            None | Some("") | Some("--") => return Err(RkError::new("usage: rustright <registered-shim> [args]")),
            Some(first) => (shim_name(first)?, argv[1..].to_vec()),
        }
    };
    let mut message = create_managed_agent_request(&ManagedRequestInput { argv0: &shim, argv: &tool_args, workspace, environment, runtime })?;
    message.entrypoint = Some("rustright".to_string());
    Ok(message)
}
