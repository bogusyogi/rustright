//! RustRight broker. Two halves meet at [`Dispatch`]:
//! - `job_service`: the job service (admission, execution, receipts, maintenance).
//! - `server`: the broker server (endpoint,
//!   framing, lifecycle, heartbeat, data-root gating, signals).
// The receipt is one large `json!` literal; its expansion needs more than the default 128.
#![recursion_limit = "256"]

use job_service::{job_service_deps_from_config, JobService};
use rustright_config::{load_broker_config, BrokerConfig};
use rustright_core::{RkError, RkResult};
use rustright_process::SingletonGuard;
use rustright_protocol::RuntimeIdentity;
use serde_json::Value;
use server::BrokerOptions;
use std::future::Future;
use std::sync::{Arc, Mutex};

pub mod host_priority;
pub mod job_service;
#[cfg(unix)]
pub mod recovery_locks;
pub mod recovery_probe;
pub mod recovery_proof;
#[cfg(unix)]
pub mod recovery_publish;
pub mod server;

/// Sends one response event to the connected client. Returns `false` once the
/// client is detached (disconnected or over its pending-output cap); callers
/// must then stop streaming to it but must never fail the job because of it.
pub type Emitter = Arc<dyn Fn(Value) -> bool + Send + Sync>;

/// Resolves to `true` when the client connection closes.
pub type Disconnect = tokio::sync::watch::Receiver<bool>;

/// Locks a std mutex, recovering from poisoning: a panicked holder cannot make
/// the guarded state permanently unusable.
pub(crate) fn lock<T>(mutex: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// A new root job: `SUBMIT` or `MANAGED_AGENT` that is not a nested compiler call (which runs
/// inside its parent's admission). The job service's cutover-drain classification and the
/// data-root gate's admission pause both use it.
pub(crate) fn is_root_admission(request: &Value) -> bool {
    let job = match request.get("type").and_then(Value::as_str) {
        Some("SUBMIT") => request.get("job"),
        Some("MANAGED_AGENT") => Some(request),
        _ => None,
    };
    job.is_some_and(|job| job.get("execution").and_then(|e| e.get("mode")).and_then(Value::as_str) != Some("NESTED"))
}

/// One request per connection. Implementations emit `HANDSHAKE` first and end
/// with a terminal event (`RESULT`, `STATUS`, `LIST`, ...), as the job service does. Errors are reported as events, never panics.
/// Work the broker holds right now, for `health.json` (issue #61).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct LoadCounts {
    /// Live root jobs: queued, running or resident (what a drain waits for, with `admitting`).
    pub in_flight: usize,
    /// The subset of `in_flight` still waiting in the scheduler queue.
    pub queued: usize,
    /// Requests between arrival and registration in the job table.
    pub admitting: usize,
}

pub trait Dispatch: Send + Sync + 'static {
    fn dispatch(&self, request: Value, emit: Emitter, disconnect: Disconnect) -> impl Future<Output = ()> + Send;

    /// Record a termination signal (`BROKER_TERMINATION_SIGNAL`) before shutdown.
    fn record_termination_signal(&self, signal: &str, detail: Value) -> impl Future<Output = ()> + Send;

    /// Stop admitting work, then drain/stop owned processes.
    fn shutdown(&self) -> impl Future<Output = ()> + Send;

    /// The data root is readable again after an outage; restart what lived on it.
    fn data_root_restored(&self) {}

    /// The front gate refused `request` because admission is paused. A snapshot request gets the durable REAPED, spawned:false completion and REJECTED
    /// receipt every other admission refusal gets (GB-21), so its owner never reads UNKNOWN for a call that never reached the job service.
    fn record_paused_refusal(&self, _request: &Value) {}

    /// Current load, or `None` when the dispatcher does not track it.
    fn load(&self) -> Option<LoadCounts> {
        None
    }

    /// The quiet lease in force, as `health.json` reports it (`{id, state, owner, remainingMs, queuedBehind}`), or
    /// `None` when none is or the dispatcher has no leases.
    fn quiet_lease(&self) -> Option<Value> {
        None
    }

    /// What `HANDSHAKE.capabilities` advertises, or `None` for the static `BROKER_CAPABILITIES` (GB-51, GB-62).
    fn capabilities(&self) -> Option<Vec<String>> {
        None
    }

    /// The required periodic tasks' liveness (`{task, periodMs, lastSuccessMs, degraded, ...}` rows) and the names of the degraded ones, or
    /// `None` when the dispatcher has none (GB-72).
    fn task_health(&self) -> Option<(Vec<Value>, Vec<String>)> {
        None
    }

    /// Why new work is refused although the broker answers (one sentence naming the job and the cause), or `None` when admission is open
    /// or the dispatcher has no such state. `health.json` and the health probe carry it, so a watcher sees a closed broker without
    /// listing jobs (rustright#241: the Mac's health said READY for 40 minutes while every job was refused).
    fn admission_block(&self) -> Option<String> {
        None
    }
}

/// The broker the process serves: the job service, and the thin-broker singleton held for the broker's lifetime and released after the service has shut down.
struct ServedBroker {
    service: JobService,
    singleton: Mutex<Option<SingletonGuard>>,
}

impl ServedBroker {
    fn release_singleton_logged(&self) {
        if let Err(error) = self.release_singleton_checked() {
            eprintln!("rustright-broker: singleton release failed: {error}");
        }
    }

    fn release_singleton_checked(&self) -> RkResult<()> {
        let taken = lock(&self.singleton).take();
        match taken {
            Some(mut guard) => guard.release().map(|_| ()).map_err(|error| RkError::new(format!("singleton release failed: {error}"))),
            None => Ok(()),
        }
    }
}

impl Dispatch for ServedBroker {
    fn dispatch(&self, request: Value, emit: Emitter, disconnect: Disconnect) -> impl Future<Output = ()> + Send {
        Dispatch::dispatch(&self.service, request, emit, disconnect)
    }

    fn record_termination_signal(&self, signal: &str, detail: Value) -> impl Future<Output = ()> + Send {
        Dispatch::record_termination_signal(&self.service, signal, detail)
    }

    fn load(&self) -> Option<LoadCounts> {
        Dispatch::load(&self.service)
    }

    fn quiet_lease(&self) -> Option<Value> {
        Dispatch::quiet_lease(&self.service)
    }

    // E2E L6-07: both were left at the trait's `None` here, so the running broker's health file never carried the GB-72 periodic-task rows and its HANDSHAKE
    // never advertised the service's own capabilities (GB-51/62 adapter and external-command ids), whatever the service computed.
    fn capabilities(&self) -> Option<Vec<String>> {
        Dispatch::capabilities(&self.service)
    }

    fn task_health(&self) -> Option<(Vec<Value>, Vec<String>)> {
        Dispatch::task_health(&self.service)
    }

    fn admission_block(&self) -> Option<String> {
        Dispatch::admission_block(&self.service)
    }

    async fn shutdown(&self) {
        Dispatch::shutdown(&self.service).await;
        self.release_singleton_logged();
    }

    fn data_root_restored(&self) {
        Dispatch::data_root_restored(&self.service);
    }

    fn record_paused_refusal(&self, request: &Value) {
        Dispatch::record_paused_refusal(&self.service, request);
    }
}

/// Serves the broker the way the `rustright-broker` binary does, once its arguments are read: loads the config and the runtime identity, builds the job
/// service (after the data-root probe, taking the thin-broker singleton), runs the endpoint until `stop_signal` resolves, shuts the service down and then
/// releases the singleton. The binary calls this with `termination_signal`; the real-broker test host calls it too, so a test broker runs the shipped
/// startup and not a copy of it.
///
/// `identity` of `None` reads the runtime manifest beside the executable (the source identity without one), as the binary does. `Some` serves that identity
/// instead (a broker of another runtime build) and needs `options.config_path`.
pub async fn serve<S, Fut>(options: BrokerOptions<'_>, identity: Option<RuntimeIdentity>, stop_signal: S) -> RkResult<()>
where
    S: FnOnce() -> Fut,
    Fut: Future<Output = &'static str>,
{
    // The factory runs on the data-root monitor's thread, which has no runtime context, so the runtime handle is captured here rather than looked up there.
    let handle = tokio::runtime::Handle::current();
    let factory = move |config: &BrokerConfig, runtime: &RuntimeIdentity| -> RkResult<ServedBroker> {
        let (deps, singleton) = job_service_deps_from_config(config, runtime)?;
        let created = tokio::task::block_in_place(|| handle.block_on(JobService::create(deps)));
        match created {
            Ok(service) => Ok(ServedBroker { service, singleton: Mutex::new(Some(singleton)) }),
            Err(error) => {
                let mut singleton = singleton;
                let _ = singleton.release();
                Err(error)
            }
        }
    };
    match identity {
        None => server::run_broker(options, factory, stop_signal).await,
        Some(runtime) => {
            let path = options.config_path.ok_or_else(|| RkError::new("a broker serving another runtime identity needs an explicit config path"))?;
            let config = load_broker_config(path)?;
            server::run_loaded(config, path.display().to_string(), runtime, factory, stop_signal).await
        }
    }
}
