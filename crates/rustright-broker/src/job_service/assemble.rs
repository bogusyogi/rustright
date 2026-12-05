//! Assembly of the job service from a validated config: control root, singleton,
//! thin state, tool verification, events log, sccache cache, and the
//! unavailable queue. The service itself is built by [`JobService::create`].
//!
//! Choices made here:
//! - The cache's `emit` writes through a second append-mode handle on the same
//!   `events.ndjson`, because the service's logger is owned by value. Each
//!   line is written with one `write_all` under `O_APPEND`.
//! - `JobService::create` registers every configured tool into the registry it
//!   is given, so this module verifies the tools it needs with a separate
//!   startup registry and hands the service an empty one.
//! - `ThinCache::start` runs here, before `JobService::create` recovers active
//!   workspaces. `JobService` never starts
//!   the cache itself, so this module must. Not yet verified against a live sccache.

use super::gateway::{reconcile_recorded_gateway, ContainedGatewayLauncher};
use super::native_host::ProcessNativeHost;
use super::service::{JobServiceDeps, UnavailableQueue};
use rustright_cache::{CacheConfig, CacheDeps, StdGatewayProbe, ThinCache, ThreadSleeper, ToolVerifier};
use rustright_config::{resolve_managed_roots, BrokerConfig, Platform, RootOptions, VolumeSystem};
use rustright_core::{Clock, ErrorCode, RkError, RkResult, SystemClock};
use rustright_policy::{ImmutableToolRegistry, ToolInput};
use rustright_process::{acquire_thin_broker_singleton, SingletonError, SingletonGuard};
use rustright_protocol::RuntimeIdentity;
use rustright_service::data_root::{verify_volume_identity, VolumeCheck};
use rustright_service::logger::Rotation;
use rustright_service::ThinLogger;
use rustright_state::native::NativeOpenSslCache;
use rustright_state::ThinState;
use std::collections::BTreeMap;
use std::path::PathBuf;
use std::sync::Arc;

/// Identity record of the broker-owned sccache gateway, reaped at the next start.
const GATEWAY_RECORD: &str = "sccache-gateway.json";

/// Event log file name.
const EVENTS_FILE: &str = "events.ndjson";

/// Builds the job service inputs from `config` and takes the thin-broker singleton.
///
/// The returned guard must stay alive for the broker lifetime and be released on
/// shutdown. On failure the singleton is released before returning.
pub fn job_service_deps_from_config(config: &BrokerConfig, runtime: &RuntimeIdentity) -> RkResult<(JobServiceDeps, SingletonGuard)> {
    // Before the singleton file, or anything else, is written on the data root.
    let root = &config.broker.external_root;
    let volume = check_configured_volume(&root.path, &root.volume_id, Platform::host(), &rustright_config::volume_discovery::SystemVolumes)?;

    let state_root = singleton_state_root(config);
    let mut singleton = acquire_thin_broker_singleton(&state_root, std::process::id(), &SystemClock).map_err(singleton_error)?;
    match refuse_legacy_handover(config).and_then(|()| assemble(config, runtime, &volume)) {
        Ok(deps) => Ok((deps, singleton)),
        Err(error) => {
            let _ = singleton.release();
            Err(error)
        }
    }
}

/// Where the thin-broker singleton lives for `config` (the configured control root, else the external root).
pub fn singleton_state_root(config: &BrokerConfig) -> PathBuf {
    let external_root = config.broker.external_root.path.clone();
    let mut options = RootOptions::from_process(Platform::host());
    options.data_root = Some(external_root.clone());
    options.control_root = Some(config.broker.control_root.clone().unwrap_or(external_root));
    rustright_core::layout::build_dir(std::path::Path::new(&resolve_managed_roots(&options).control_root)).join("state")
}

/// E2E L6-02: refuses a start while another live broker holds `config`'s roots. Read-only: it takes nothing and writes nothing on the data root.
pub fn refuse_if_roots_are_held(config: &BrokerConfig) -> RkResult<()> {
    match rustright_process::thin_broker_singleton_holder(&singleton_state_root(config), std::process::id()) {
        None => Ok(()),
        Some(owner) => {
            Err(RkError::coded(ErrorCode::new("RK_BROKER_ALREADY_RUNNING"), format!("RK_BROKER_ALREADY_RUNNING: broker pid {} already holds these managed roots; this one does not start", owner.pid)))
        }
    }
}

/// Migration guard only: a legacy broker may have released its singleton while still owning work.
/// Never start beside it, or interpret unreadable ownership as absence. Dead owners are reconciled
/// through the ordinary persisted process/journal recovery; no jobs or gateways are adopted.
pub fn refuse_legacy_handover(config: &BrokerConfig) -> RkResult<()> {
    let control_root = std::path::Path::new(config.broker.control_root.as_deref().unwrap_or(&config.broker.external_root.path));
    let path = rustright_service::cutover::cutover_drain_fence_path(control_root).with_file_name("handover.json");
    let refusal = |reason: String| {
        RkError::coded(ErrorCode::new("RK_LEGACY_BROKER_UNRESOLVED"), format!("{}: {reason}; stop the old broker & prove its owned processes are gone before restarting", path.display()))
    };
    let bytes = match std::fs::read(&path) {
        Ok(bytes) => bytes,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(refusal(error.to_string())),
    };
    let record: serde_json::Value = serde_json::from_slice(&bytes).map_err(|error| refusal(error.to_string()))?;
    if record["schema"] != "rustright.broker-handover.v1" {
        return Err(refusal("unknown legacy record schema".into()));
    }
    let owner = serde_json::from_value::<rustright_core::ProcessIdentity>(record["owner"].clone()).map_err(|error| refusal(format!("legacy owner identity is unreadable: {error}")))?;
    match rustright_process::identity_state(&owner) {
        rustright_process::IdentityState::Gone | rustright_process::IdentityState::Reused => Ok(()),
        rustright_process::IdentityState::Same => Err(refusal(format!("legacy broker pid {} is still live", owner.pid))),
        rustright_process::IdentityState::Unverifiable => Err(refusal(format!("legacy broker pid {} cannot be identified", owner.pid))),
    }
}

/// Size at which `events.ndjson` rotates, and how many rotated files survive (issue #63).
const EVENTS_ROTATE_BYTES: u64 = 32 * 1024 * 1024;
const EVENTS_ROTATE_KEEP: u32 = 5;

/// What the startup volume check found, kept to say so in the events log once it is open.
struct VolumeReport {
    check: VolumeCheck,
    discovered: Option<String>,
}

impl VolumeReport {
    fn result(&self) -> &'static str {
        match self.check {
            VolumeCheck::Verified => "verified",
            VolumeCheck::ConfiguredUnset => "configuredUnset",
            VolumeCheck::NotDiscoverable => "notDiscoverable",
        }
    }
}

/// Checks `externalRoot.volumeId` against the volume now holding the data root (issues #64, #159).
/// Runs before anything is written on the data root: before the singleton, the state, the events log
/// and the cache gateway. A known mismatch (an identity was discovered and differs) is an error naming
/// the expected and the mounted identity and how to adopt the new drive. The data-root gate reports it
/// as the initialization failure, keeps the control plane answering `status`, refuses builds, captures
/// and cache/GC writes, and retries the check on its next healthy probe, so reconnecting the configured
/// drive recovers without a restart. The broker never falls back to another disk. A placeholder
/// configured id (`ConfiguredUnset`) or a host that cannot report an identity (`NotDiscoverable`)
/// proceeds, and the report says which case applied.
fn check_configured_volume(path: &str, configured: &str, platform: Platform, system: &dyn VolumeSystem) -> RkResult<VolumeReport> {
    let discovered = rustright_config::discover_managed_volume(path, platform, system).ok().and_then(|volume| volume.volume_id);
    match verify_volume_identity(configured, discovered.as_deref()) {
        Ok(check) => Ok(VolumeReport { check, discovered }),
        Err(error) => Err(RkError::coded(
            ErrorCode::ExternalRootUnreadable,
            format!(
                "EXTERNAL_ROOT_VOLUME_MISMATCH: {} at {path}. Builds, captures and cache writes are refused and nothing is written there. Reconnect the configured drive, or to adopt this one set externalRoot.volumeId to {} in the broker config and restart.",
                error.message,
                discovered.as_deref().unwrap_or("the mounted volume id"),
            ),
        )),
    }
}

/// The broker's temporary root for this host: `broker.tempRoot`, else the platform default.
/// `None` keeps the state layer's `<data root parent>/tmp`.
pub(super) fn configured_temp_root(config: &BrokerConfig) -> Option<PathBuf> {
    config.broker.effective_temp_root(&RootOptions::from_process(Platform::host())).map(PathBuf::from)
}

fn assemble(config: &BrokerConfig, runtime: &RuntimeIdentity, volume: &VolumeReport) -> RkResult<JobServiceDeps> {
    let clock: Arc<dyn Clock> = Arc::new(SystemClock);
    let external_root = PathBuf::from(&config.broker.external_root.path);
    let control_override = config.broker.control_root.as_deref().map(PathBuf::from);
    // The temp root is per-job scratch and the gateway socket: internal disk by default, never the data root.
    let temp_root = configured_temp_root(config);
    let state = ThinState::open_with_temp(&external_root, control_override, temp_root, clock.clone())?;
    let paths = state.paths();
    // The native OpenSSL cache root, Windows only.
    // That cache is durable data, so it stays on the data root whatever the temp root is.
    let native_root = paths.base.parent().unwrap_or(&paths.base).join("n");

    // `<controlRoot>/[logs | build-control/logs]/events.ndjson` (`rightkit-build-control` on a host that has not migrated).
    // `ThinState::paths().logs` resolves to that directory for both shapes.
    let events_path = paths.logs.join(EVENTS_FILE);
    let logger = ThinLogger::open(&events_path, clock.clone())?.with_rotation(Rotation { max_bytes: EVENTS_ROTATE_BYTES, keep: EVENTS_ROTATE_KEEP });

    let _ = logger.append(serde_json::json!({
        "type": "EXTERNAL_ROOT_VOLUME_CHECK",
        "path": config.broker.external_root.path,
        "configuredVolumeId": config.broker.external_root.volume_id,
        "discoveredVolumeId": volume.discovered,
        "result": volume.result(),
    }));

    let unavailable = UnavailableQueue::default();
    let cache = assemble_cache(config, &paths, clock.clone(), unavailable.clone())?;

    let native_openssl = native_openssl_cache(native_root, clock.clone())?;
    let mut deps = JobServiceDeps::new(config.clone(), state, cache, unavailable, logger, clock);
    deps.runtime = runtime.clone();
    deps.tools = ImmutableToolRegistry::new();
    deps.native_openssl = native_openssl;
    Ok(deps)
}

/// Start this broker's cache after reconciling any recorded gateway.
fn assemble_cache(config: &BrokerConfig, paths: &rustright_state::Paths, clock: Arc<dyn Clock>, unavailable: UnavailableQueue) -> RkResult<ThinCache> {
    let external_root = PathBuf::from(&config.broker.external_root.path);
    let events_path = paths.logs.join(EVENTS_FILE);
    let mut startup = startup_registry(config)?;
    let sccache_tool_id = config.defaults.sccache_tool_id.clone();
    let sccache_path = match sccache_tool_id.as_deref() {
        Some(id) => Some(startup.verify(id)?.tool.path),
        None => None,
    };
    let enabled = config.sccache.mode != "disabled" && sccache_path.is_some();
    let verifier: Box<dyn ToolVerifier> = match sccache_tool_id {
        Some(id) => Box::new(RegistryToolVerifier::new(config, &id)?),
        None => Box::new(NoSccacheTool),
    };

    let global = paths.base.join("global");
    let mut cache_config = CacheConfig::new(global.join("cargo-home"), global.join("compiler-cache"));
    cache_config.temporary = Some(paths.temporary.clone());
    cache_config.logs = Some(paths.logs.clone());
    cache_config.tool = sccache_path.clone().unwrap_or_default();
    cache_config.expected_version = config.sccache.expected_version.clone().unwrap_or_default();
    cache_config.enabled = enabled;
    cache_config.client_side_supported = config.sccache.client_side;
    cache_config.max_size_bytes = config.sccache.max_size_bytes;
    cache_config.basedirs = config.sccache.basedirs.clone();
    cache_config.basedirs_enabled = config.sccache.basedirs_enabled;
    cache_config.log = config.sccache.log.clone();
    cache_config.platform = node_platform().to_owned();
    cache_config.gateway_port = config.sccache.gateway_port;
    cache_config.health_lease_ms = config.sccache.health_lease_ms;
    cache_config.recovery_timeout_ms = config.sccache.recovery_timeout_ms;
    cache_config.stats_interval_ms = config.sccache.stats_interval_ms;
    cache_config.data_root = Some(external_root);
    cache_config.inherited_env = std::env::vars().collect::<BTreeMap<_, _>>();

    // A hard-killed broker may have left its gateway running; it holds the endpoint the next one needs.
    // Its record is removed only once the process is proven gone; anything unproven is logged and refuses a gateway over its endpoint (GB-38).
    let gateway_record = global.join(GATEWAY_RECORD);
    let recorded_gateway = reconcile_recorded_gateway(&gateway_record);
    if let (Some(event), Ok(logger)) = (recorded_gateway.event(), ThinLogger::open(&events_path, clock.clone())) {
        let _ = logger.append(event);
    }

    // Opened per event: the service logger rotates the file, and a long-lived second handle would keep
    // writing to the rotated-away generation.
    let cache_events_path = events_path.clone();
    let cache_clock = clock.clone();
    let mut cache = ThinCache::new(
        cache_config,
        CacheDeps {
            launcher: Box::new(ContainedGatewayLauncher::blocked_by(gateway_record, &recorded_gateway)),
            probe: Box::new(StdGatewayProbe),
            verifier,
            sleeper: Box::new(ThreadSleeper),
            clock: clock.clone(),
            new_epoch: Box::new(|| uuid::Uuid::new_v4().to_string()),
            emit: Box::new(move |event| {
                if let Ok(logger) = ThinLogger::open(&cache_events_path, cache_clock.clone()) {
                    let _ = logger.append(event);
                }
            }),
            on_unavailable: unavailable.sink(),
        },
    )
    .map_err(|error| RkError::new(error.to_string()))?;
    cache.start().map_err(|error| RkError::new(error.to_string()))?;

    Ok(cache)
}

/// The OpenSSL cache, built on Windows only.
fn native_openssl_cache(root: PathBuf, clock: Arc<dyn Clock>) -> RkResult<Option<Arc<NativeOpenSslCache>>> {
    if !cfg!(windows) {
        return Ok(None);
    }
    let environment: BTreeMap<String, String> = std::env::vars().collect();
    let cache = NativeOpenSslCache::new(root, Arc::new(ProcessNativeHost), clock, environment)?;
    Ok(Some(Arc::new(cache)))
}

/// Registers every configured tool and verifies the ones the broker runs:
/// `shims.cargo`, the rustc and rustdoc defaults, and the optional sccache tool.
fn startup_registry(config: &BrokerConfig) -> RkResult<ImmutableToolRegistry> {
    let mut registry = ImmutableToolRegistry::new();
    for tool in &config.tools {
        registry.register(&tool_input(&tool.id, &tool.path, &tool.root, &tool.sha256))?;
    }
    let cargo = required(config.shims.get("cargo"), "shims.cargo")?;
    let rustc = config.defaults.rustc_tool_id.clone().or_else(|| config.shims.get("rustc").cloned());
    let rustc = required(rustc.as_ref(), "defaults.rustcToolId or shims.rustc")?;
    let rustdoc = config.defaults.rustdoc_tool_id.clone().or_else(|| config.shims.get("rustdoc").cloned());
    let rustdoc = required(rustdoc.as_ref(), "defaults.rustdocToolId or shims.rustdoc")?;
    for id in [cargo, rustc, rustdoc] {
        registry.verify(id)?;
    }
    Ok(registry)
}

fn required<'a>(value: Option<&'a String>, label: &str) -> RkResult<&'a str> {
    value.map(String::as_str).filter(|value| !value.is_empty()).ok_or_else(|| RkError::new(format!("registered tool is required: {label}")))
}

/// Registry input for one configured tool. Takes the fields, since the config's
/// tool type is not re-exported from `rustright-config`.
fn tool_input(id: &str, path: &str, root: &str, sha256: &str) -> ToolInput {
    ToolInput { id: Some(id.to_owned()), path: path.to_owned(), root: Some(root.to_owned()), sha256: sha256.to_owned(), mutable: false, version: None }
}

/// Re-verifies the sccache executable against its registry digest on every
/// call.
struct RegistryToolVerifier {
    registry: ImmutableToolRegistry,
    tool_id: String,
}

impl RegistryToolVerifier {
    fn new(config: &BrokerConfig, tool_id: &str) -> RkResult<Self> {
        let tool = config.tools.iter().find(|tool| tool.id == tool_id).ok_or_else(|| RkError::new(format!("registered tool is required: {tool_id}")))?;
        let mut registry = ImmutableToolRegistry::new();
        registry.register(&tool_input(&tool.id, &tool.path, &tool.root, &tool.sha256))?;
        Ok(Self { registry, tool_id: tool_id.to_owned() })
    }
}

impl ToolVerifier for RegistryToolVerifier {
    fn verify(&mut self) -> Result<String, RkError> {
        Ok(self.registry.verify(&self.tool_id)?.tool.path)
    }
}

/// Verifier used when no sccache tool is configured. The cache is then disabled.
struct NoSccacheTool;

impl ToolVerifier for NoSccacheTool {
    fn verify(&mut self) -> Result<String, RkError> {
        Err(RkError::new("sccache tool is not configured"))
    }
}

/// The platform names the cache compares against `win32`.
fn node_platform() -> &'static str {
    match std::env::consts::OS {
        "macos" => "darwin",
        "windows" => "win32",
        other => other,
    }
}

fn singleton_error(error: SingletonError) -> RkError {
    match error.code() {
        Some(code) => RkError::coded(ErrorCode::new(code), error.to_string()),
        None => RkError::new(error.to_string()),
    }
}
