//! Broker entry: config and runtime identity, managed
//! roots, the lifecycle log, endpoint preparation, `LISTENING`, the heartbeat,
//! termination signals and ordered shutdown.
//!
//! The endpoint is bound and announced before the
//! data-root probe runs, so `STATUS` answers while the data root is denied.

use super::endpoint::EndpointHandle;
use super::gate::DataRootGate;
use super::health::{write_health, HEALTH_FILE};
use super::identity::load_runtime_identity;
use super::listener::{bind, spawn_accept_loop};
use crate::Dispatch;
use rustright_config::{load_broker_config, resolve_managed_roots, BrokerConfig, Platform, RootOptions};
use rustright_core::{Clock, RkError, RkResult, SystemClock};
use rustright_process::secure_process_default_dacl;
use rustright_protocol::RuntimeIdentity;
use rustright_service::data_root::{DataRootConfig, DeadlineProbe};
use rustright_service::watchdog::{start_heartbeat, Heartbeat, HEARTBEAT_INTERVAL};
use rustright_service::{EventSink, ThinLogger};
use serde_json::{json, Value};
use std::future::Future;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;
use tokio::task::JoinHandle;

/// Environment fallback for the config path (`RUSTRIGHT_BUILD_BROKER_CONFIG`).
pub const CONFIG_ENV: &str = "RUSTRIGHT_BUILD_BROKER_CONFIG";
/// Runtime manifest name, looked up next to the executable.
pub const RUNTIME_MANIFEST_FILE: &str = "runtime-manifest.json";
const LIFECYCLE_FILE: &str = "lifecycle.ndjson";
/// How often `health.json` is rewritten.
const HEALTH_INTERVAL: Duration = Duration::from_secs(5);

/// Process inputs for [`run_broker`].
#[derive(Debug, Default, Clone, Copy)]
pub struct BrokerOptions<'a> {
    /// Config path. `None` falls back to [`CONFIG_ENV`].
    pub config_path: Option<&'a Path>,
}

/// Writes lifecycle events to `lifecycle.ndjson` and, when `echo` is set, to
/// stdout as one JSON line.
pub struct LifecycleSink {
    logger: Arc<ThinLogger>,
    echo: bool,
}

impl LifecycleSink {
    pub fn new(logger: Arc<ThinLogger>, echo: bool) -> Self {
        Self { logger, echo }
    }
}

impl EventSink for LifecycleSink {
    fn emit(&self, event: Value) -> RkResult<()> {
        self.logger.append(event.clone())?;
        if self.echo {
            let _ = writeln!(std::io::stdout(), "{event}");
        }
        Ok(())
    }
}

/// The job service as the socket serves it: always behind the data-root gate, on every platform.
type Served<D> = DataRootGate<D>;

/// Loads the config and runtime identity, then runs the broker until
/// `stop_signal` resolves with `"SIGTERM"` or `"SIGINT"`.
///
/// `create` builds the job service from the loaded config and identity. It runs
/// on a non-runtime thread (after the data-root probe on POSIX), so it may
/// `block_on` a handle to do async setup.
pub async fn run_broker<D, C, S, Fut>(options: BrokerOptions<'_>, create: C, stop_signal: S) -> RkResult<()>
where
    D: Dispatch,
    C: Fn(&BrokerConfig, &RuntimeIdentity) -> RkResult<D> + Send + Sync + 'static,
    S: FnOnce() -> Fut,
    Fut: Future<Output = &'static str>,
{
    let config_path = match options.config_path {
        Some(path) => path.to_path_buf(),
        None => std::env::var_os(CONFIG_ENV).map(PathBuf::from).ok_or_else(|| RkError::new("explicit broker JSON config path is required"))?,
    };
    let config = load_broker_config(&config_path)?;
    let runtime = load_runtime_identity(&runtime_manifest_path()?)?;
    if let Err(refusal) = compile_limits(&config.bounds, &config.defaults) {
        // Never READY: the reason goes to health.json (best effort) for the installer's probe, and the broker exits.
        let roots = resolve_managed_roots(&roots_options(&config));
        let diagnostic = json!({ "code": "RK_CONFIG_COMPILE_LIMITS", "field": refusal.field, "message": refusal.message });
        let health = super::health::snapshot("UNAVAILABLE", Some(diagnostic), true, &serde_json::to_value(&runtime).unwrap_or(Value::Null), None, None, std::process::id(), SystemClock.now_ms());
        let _ = write_health(&Path::new(&roots.control_root).join(HEALTH_FILE), &health);
        return Err(RkError::new(format!("RK_CONFIG_COMPILE_LIMITS: {}: {}", refusal.field, refusal.message)));
    }
    run_loaded(config, config_path.display().to_string(), runtime, create, stop_signal).await
}

/// Why a host config cannot run a managed broker: the field and the reason.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct LimitsRefusal {
    pub field: &'static str,
    pub message: String,
}

/// Every compile is sized from the compile budget. A warm check or clippy runs in the cheap pool (interface item 15), asks the scheduler for no
/// units and runs at the pool's share of that budget. A broker without a positive `bounds.compileBudgetUnits`, or with `defaults.cargoBuildJobs`
/// below 2, would leave a compile unsized; it does not start.
pub(crate) fn compile_limits(bounds: &rustright_config::config::Bounds, defaults: &rustright_config::config::Defaults) -> Result<(), LimitsRefusal> {
    match bounds.compile_budget_units {
        None => return Err(LimitsRefusal { field: "bounds.compileBudgetUnits", message: "is missing; a managed broker sizes every compile from it".to_owned() }),
        Some(0) => return Err(LimitsRefusal { field: "bounds.compileBudgetUnits", message: "is 0; a managed broker sizes every compile from it".to_owned() }),
        Some(_) => {}
    }
    match defaults.cargo_build_jobs {
        Some(jobs) if jobs < 2 => Err(LimitsRefusal { field: "defaults.cargoBuildJobs", message: format!("is {jobs}; a flexible root runs with at least 2 jobs") }),
        _ => Ok(()),
    }
}

/// Runs an already-loaded broker. See [`run_broker`]. `config_path` is recorded
/// in termination metadata.
pub async fn run_loaded<D, C, S, Fut>(config: BrokerConfig, config_path: String, runtime: RuntimeIdentity, create: C, stop_signal: S) -> RkResult<()>
where
    D: Dispatch,
    C: Fn(&BrokerConfig, &RuntimeIdentity) -> RkResult<D> + Send + Sync + 'static,
    S: FnOnce() -> Fut,
    Fut: Future<Output = &'static str>,
{
    // Secures the process default DACL before listening. A no-op off Windows. Must run before the named pipe is created.
    secure_process_default_dacl().map_err(|error| RkError::new(error.to_string()))?;
    let endpoint = endpoint_of(&config)?;
    // E2E L6-02: live roots held by another broker are refused before anything is announced, logged or written (health.json is the first broker's).
    crate::job_service::refuse_if_roots_are_held(&config)?;
    crate::job_service::refuse_legacy_handover(&config)?;
    let roots = resolve_managed_roots(&roots_options(&config));
    let logger = Arc::new(ThinLogger::open(Path::new(&roots.logs).join(LIFECYCLE_FILE), Arc::new(SystemClock))?);
    // The broker normalized its own priority before any config was read; a failure it recorded then is logged now that
    // there is a log. It never stops the broker.
    if let Some(event) = crate::host_priority::recorded().and_then(crate::host_priority::PriorityState::failure_event) {
        let _ = logger.append(event);
    }
    // E2E L6-01: the endpoint is claimed before anything else is built. A live broker's socket is never unlinked: this broker exits, naming it.
    #[allow(clippy::let_unit_value)] // the claim is a guard held for the broker's life on Unix, and () on Windows
    let claim = claim_endpoint(&endpoint, &roots.control_root)?;
    let served = build_served(&config, &runtime, &logger, create).await?;

    let pid = std::process::id();
    let accept = match start_endpoint(&endpoint, &served).await {
        Ok(accept) => accept,
        Err(error) => {
            abandon(&served, &logger, &endpoint).await;
            return Err(error);
        }
    };
    // On Windows the claim is a unit value (no socket file to hold), which `drop` flags; on Unix it is the guard that releases the socket claim here.
    #[allow(dropping_copy_types)]
    drop(claim);
    let heartbeat = match announce(&logger, &endpoint, pid) {
        Ok(heartbeat) => heartbeat,
        Err(error) => {
            accept.abort();
            abandon(&served, &logger, &endpoint).await;
            return Err(error);
        }
    };
    served.check_in_background();
    let health_path = Path::new(&roots.control_root).join(HEALTH_FILE);
    let health = spawn_health_writer(Arc::clone(&served), health_path.clone());
    let endpoint_handle = EndpointHandle::new(accept, health);

    // Termination signals & authorised SHUTDOWN use the same cancellation path.
    let signal = tokio::select! {
        signal = stop_signal() => signal,
        () = served.stop_requested() => "SIGTERM",
    };
    let metadata = json!({
        "pid": pid,
        "ppid": parent_pid(),
        "platform": platform_name(),
        "configPath": config_path,
        "endpoint": endpoint,
        "runtime": runtime,
    });
    served.record_termination_signal(signal, metadata).await;
    heartbeat.stop();
    endpoint_handle.stop();
    served.shutdown().await;
    // Last word for any reader: this broker has stopped.
    let _ = write_health(&health_path, &served.health_snapshot(true, SystemClock.now_ms()));
    logger.close();
    remove_endpoint(&endpoint);
    Ok(())
}

/// Rewrites `health.json` now and then every [`HEALTH_INTERVAL`]. A failed write is skipped: the
/// snapshot's `writtenAtMs` going stale is how a reader notices.
fn spawn_health_writer<D: Dispatch>(served: Arc<Served<D>>, path: PathBuf) -> JoinHandle<()> {
    tokio::spawn(async move {
        let mut tick = tokio::time::interval(HEALTH_INTERVAL);
        tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        loop {
            tick.tick().await;
            let body = served.health_snapshot(false, SystemClock.now_ms());
            let target = path.clone();
            let _ = tokio::task::spawn_blocking(move || write_health(&target, &body)).await;
        }
    })
}

/// Stops after a failed start: shut the service down, close the log, and remove the socket.
async fn abandon<Svc: Dispatch>(served: &Arc<Svc>, logger: &ThinLogger, endpoint: &str) {
    served.shutdown().await;
    logger.close();
    remove_endpoint(endpoint);
}

/// Binds, secures and starts accepting on `endpoint`. The post-listen
/// announcements are made by the caller.
async fn start_endpoint<Svc: Dispatch>(endpoint: &str, served: &Arc<Svc>) -> RkResult<JoinHandle<()>> {
    let bound = bind(endpoint)?;
    secure_endpoint(endpoint)?;
    Ok(spawn_accept_loop(bound, Arc::clone(served)))
}

/// Writes `LISTENING` to the lifecycle log and stdout, then starts the heartbeat.
fn announce(logger: &Arc<ThinLogger>, endpoint: &str, pid: u32) -> RkResult<Heartbeat> {
    let listening = json!({"type": "LISTENING", "endpoint": endpoint, "pid": pid});
    logger.append(listening.clone())?;
    let heartbeat_sink = Arc::new(LifecycleSink::new(Arc::clone(logger), false));
    let heartbeat = start_heartbeat(heartbeat_sink, HEARTBEAT_INTERVAL, Arc::new(SystemClock), pid);
    let _ = writeln!(std::io::stdout(), "{listening}");
    Ok(heartbeat)
}

/// Builds the gate. Nothing is created here: the factory runs after the first
/// successful data-root probe, which happens after `LISTENING` is announced.
/// Must be called inside the tokio runtime (the gate captures its handle).
async fn build_served<D, C>(config: &BrokerConfig, runtime: &RuntimeIdentity, logger: &Arc<ThinLogger>, create: C) -> RkResult<Arc<Served<D>>>
where
    D: Dispatch,
    C: Fn(&BrokerConfig, &RuntimeIdentity) -> RkResult<D> + Send + Sync + 'static,
{
    let factory_config = config.clone();
    let factory_runtime = runtime.clone();
    let gate = DataRootGate::new(
        DataRootConfig::new(config.broker.external_root.path.clone()),
        runtime.clone(),
        Arc::new(DeadlineProbe::round_trip()),
        Arc::new(LifecycleSink::new(Arc::clone(logger), true)),
        move || create(&factory_config, &factory_runtime),
    );
    // Same control root the job service uses, so a pause survives a broker restart.
    let control_root = config.broker.control_root.clone().unwrap_or_else(|| config.broker.external_root.path.clone());
    gate.persist_pause_in(&super::pause_store::path_in(Path::new(&control_root)));
    Ok(gate)
}

/// Resolves when SIGTERM or SIGINT arrives. Returns the signal name.
pub async fn termination_signal() -> &'static str {
    #[cfg(unix)]
    {
        use tokio::signal::unix::{signal, SignalKind};
        match (signal(SignalKind::terminate()), signal(SignalKind::interrupt())) {
            (Ok(mut terminate), Ok(mut interrupt)) => tokio::select! {
                _ = terminate.recv() => "SIGTERM",
                _ = interrupt.recv() => "SIGINT",
            },
            _ => std::future::pending().await,
        }
    }
    #[cfg(windows)]
    {
        match tokio::signal::ctrl_c().await {
            Ok(()) => "SIGINT",
            Err(_) => std::future::pending().await,
        }
    }
}

fn runtime_manifest_path() -> RkResult<PathBuf> {
    let executable = std::env::current_exe().map_err(|error| RkError::new(format!("cannot locate broker executable: {error}")))?;
    runtime_directory_of(&executable).map(|directory| directory.join(RUNTIME_MANIFEST_FILE)).ok_or_else(|| RkError::new("broker executable has no parent directory"))
}

/// The runtime directory that holds `runtime-manifest.json` for a broker executable: its own
/// directory, or the directory containing the app bundle when it runs as
/// `<runtime>/<Name>.app/Contents/MacOS/<executable>`.
pub fn runtime_directory_of(executable: &Path) -> Option<PathBuf> {
    let directory = executable.parent()?;
    let bundle = (|| {
        let contents = directory.parent()?;
        let app = contents.parent()?;
        let in_bundle = directory.file_name()? == "MacOS" && contents.file_name()? == "Contents" && app.extension().is_some_and(|extension| extension == "app");
        in_bundle.then(|| app.parent().map(Path::to_path_buf)).flatten()
    })();
    Some(bundle.unwrap_or_else(|| directory.to_path_buf()))
}

fn endpoint_of(config: &BrokerConfig) -> RkResult<String> {
    let endpoint = if cfg!(windows) { config.windows_pipe.clone() } else { config.unix_socket.clone() };
    endpoint.filter(|value| !value.is_empty()).ok_or_else(|| RkError::new("platform socket/pipe endpoint is required"))
}

fn roots_options(config: &BrokerConfig) -> RootOptions {
    let mut options = RootOptions::from_process(Platform::host());
    options.data_root = Some(config.broker.external_root.path.clone());
    // The broker's control root is what its config declares, else its external root, never the
    // platform default: a config with no `broker.controlRoot` keeps its logs, health and endpoint claim where it always had them.
    options.control_root = Some(config.broker.control_root.clone().unwrap_or_else(|| config.broker.external_root.path.clone()));
    options.gate_root = Some(config.broker.gate_root().to_owned());
    options
}

/// Platform names for the termination metadata.
fn platform_name() -> &'static str {
    match std::env::consts::OS {
        "macos" => "darwin",
        "windows" => "win32",
        other => other,
    }
}

/// The parent's pid, or `0` when it cannot be read.
fn parent_pid() -> u32 {
    rustright_process::parent_pid().unwrap_or(0)
}

/// Holds the endpoint's claim from before the service is built until the socket is bound (nothing on Windows: a pipe name cannot be taken twice).
#[cfg(unix)]
type EndpointClaim = rustright_service::socket::EndpointClaim;
#[cfg(windows)]
type EndpointClaim = ();

#[cfg(unix)]
fn claim_endpoint(endpoint: &str, control_root: &str) -> RkResult<EndpointClaim> {
    rustright_service::socket::claim_unix_socket_endpoint(Path::new(endpoint), Path::new(control_root), rustright_service::socket::current_uid())
}

#[cfg(windows)]
fn claim_endpoint(_endpoint: &str, _control_root: &str) -> RkResult<EndpointClaim> {
    Ok(())
}

#[cfg(unix)]
fn secure_endpoint(endpoint: &str) -> RkResult<()> {
    use rustright_service::socket::{current_uid, secure_unix_socket_endpoint};
    secure_unix_socket_endpoint(Path::new(endpoint), current_uid())
}

#[cfg(windows)]
fn secure_endpoint(_endpoint: &str) -> RkResult<()> {
    Ok(())
}

/// Removes a stale socket after shutdown. Errors are ignored.
#[cfg(unix)]
pub(super) fn remove_endpoint(endpoint: &str) {
    use rustright_service::socket::{current_uid, remove_stale_unix_socket};
    let _ = remove_stale_unix_socket(Path::new(endpoint), current_uid());
}

#[cfg(windows)]
pub(super) fn remove_endpoint(_endpoint: &str) {}
