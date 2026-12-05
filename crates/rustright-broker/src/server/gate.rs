//! Socket-facing data-root gate.
//!
//! The gate is itself a [`Dispatch`]. While the external data root is denied or
//! still initializing, it answers `STATUS`, `LIST` and every other request with
//! the diagnostic and never starts the job service. Once the probe succeeds the
//! factory runs once and requests are forwarded.

use super::framing::rejected;
use super::identity::identity_from_value;
use crate::{is_root_admission, Disconnect, Dispatch, Emitter};
use rustright_core::RkResult;
use rustright_protocol::{check_protocol, RuntimeIdentity};
use rustright_service::data_root::{DataRootConfig, DataRootMonitor, DataService, Diagnostic, RootProbe};
use rustright_service::EventSink;
use serde_json::{json, Map, Value};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Duration;
use tokio::runtime::Handle;

/// Diagnostic code used when the gate is open but the service is absent.
const CODE_STOPPING: &str = "RK_BROKER_STOPPING";

/// A request that finds the root closed re-probes it unless a probe finished this recently, so a
/// recovered root serves the request instead of waiting for the next periodic probe.
const RECHECK_MAX_AGE: Duration = Duration::from_secs(2);

/// How long the gate waits for a `SHUTDOWN` client to read its reply and close before it starts the shutdown anyway.
const STOP_REPLY_GRACE: Duration = Duration::from_secs(2);

/// A started service plus the runtime handle needed to shut it down from the
/// gate's synchronous `DataService::shutdown`.
pub(crate) struct Hosted<D: Dispatch> {
    inner: Arc<D>,
    runtime: Handle,
}

impl<D: Dispatch> DataService for Hosted<D> {
    fn shutdown(&self) {
        // Called from the monitor's probe or initializer thread, never from a
        // runtime worker, so blocking on the handle is allowed.
        self.runtime.block_on(self.inner.shutdown());
    }

    fn data_root_restored(&self) {
        self.inner.data_root_restored();
    }
}

impl<D: Dispatch> Hosted<D> {
    fn load(&self) -> Option<crate::LoadCounts> {
        self.inner.load()
    }

    fn quiet_lease(&self) -> Option<Value> {
        self.inner.quiet_lease()
    }

    fn task_health(&self) -> Option<(Vec<Value>, Vec<String>)> {
        self.inner.task_health()
    }

    fn admission_block(&self) -> Option<String> {
        self.inner.admission_block()
    }

    fn capabilities(&self) -> Option<Vec<String>> {
        self.inner.capabilities()
    }
}

/// The gate. Hold it as `Arc<DataRootGate<D>>`; it serves as the connection `Dispatch`.
pub struct DataRootGate<D: Dispatch> {
    path: String,
    runtime: RuntimeIdentity,
    runtime_json: Value,
    monitor: Arc<DataRootMonitor<Hosted<D>>>,
    lifecycle: Arc<dyn EventSink>,
    /// While set, root admissions are refused; running jobs and read-only requests are untouched.
    admission_paused: AtomicBool,
    /// Why admission was paused, when the operator said, and the process holding the pause (rustright#132).
    pause_reason: Mutex<super::pause_store::Pause>,
    /// Where the pause is persisted; unset means in-memory only.
    pause_file: OnceLock<PathBuf>,
    /// Signalled by an authorised `SHUTDOWN` request; the broker's stop wait wakes on it like on a termination signal.
    stop: tokio::sync::Notify,
}

/// Admin command: stop admitting new root jobs.
const PAUSE_ADMISSION: &str = "PAUSE_ADMISSION";
/// Admin command: admit root jobs again.
const RESUME_ADMISSION: &str = "RESUME_ADMISSION";
/// Operator command: stop the broker the way a termination signal does.
const SHUTDOWN: &str = "SHUTDOWN";
const CODE_ADMISSION_PAUSED: &str = "RK_ADMISSION_PAUSED";

impl<D: Dispatch> DataRootGate<D> {
    /// Builds the gate and starts its periodic probe. Must be called inside a
    /// tokio runtime. `factory` runs once, on a non-runtime thread, after the
    /// first successful probe, so it may block on async work via a handle.
    ///
    /// `lifecycle` receives `DATA_ROOT_*` and `BROKER_TERMINATION_SIGNAL` events
    /// when no service is attached.
    pub fn new(config: DataRootConfig, runtime: RuntimeIdentity, probe: Arc<dyn RootProbe>, lifecycle: Arc<dyn EventSink>, factory: impl Fn() -> RkResult<D> + Send + Sync + 'static) -> Arc<Self> {
        let handle = Handle::current();
        let path = config.path.display().to_string();
        let monitor = Arc::new(DataRootMonitor::new(config, probe, Arc::clone(&lifecycle), move || factory().map(|inner| Hosted { inner: Arc::new(inner), runtime: handle.clone() })));
        monitor.start_periodic();
        let runtime_json = serde_json::to_value(&runtime).unwrap_or(Value::Null);
        Arc::new(Self {
            path,
            runtime,
            runtime_json,
            monitor,
            lifecycle,
            admission_paused: AtomicBool::new(false),
            pause_reason: Mutex::new(Default::default()),
            pause_file: OnceLock::new(),
            stop: tokio::sync::Notify::new(),
        })
    }

    /// One probe pass, run on the caller's thread. Use `spawn_blocking` from async code.
    pub fn check(&self) {
        self.monitor.check();
    }

    /// Runs one probe pass on a blocking thread, detached.
    pub fn check_in_background(self: &Arc<Self>) {
        let monitor = Arc::clone(&self.monitor);
        drop(tokio::task::spawn_blocking(move || monitor.check()));
    }

    /// The current diagnostic, or `None` while the gate is open.
    pub fn diagnostic(&self) -> Option<Diagnostic> {
        self.monitor.diagnostic()
    }

    /// Blocks until a probe and any started initializer have finished.
    pub fn ready(&self) {
        self.monitor.ready();
    }

    /// Persists the pause at `path` and restores a pause left by a previous broker run.
    pub fn persist_pause_in(&self, path: &Path) {
        if self.pause_file.set(path.to_path_buf()).is_err() {
            return;
        }
        if let Some(pause) = super::pause_store::load(path) {
            *self.pause_reason.lock().unwrap_or_else(|e| e.into_inner()) = pause;
            self.admission_paused.store(true, Ordering::SeqCst);
        }
    }

    /// Resolves once an authorised `SHUTDOWN` request has been answered. A request that lands before anyone waits is kept.
    pub(crate) async fn stop_requested(&self) {
        self.stop.notified().await;
    }

    /// Answers `SHUTDOWN`: the same envelope check as the pause commands (exact runtime digest, on the broker's own endpoint), then the
    /// reply, then the stop wake. The shutdown itself is the broker's one `shutdown()` path, never run here.
    async fn stop_request(&self, request: Value, emit: Emitter, mut disconnect: Disconnect) {
        let _ = (*emit)(self.handshake());
        if let Err(message) = self.check_envelope(&request) {
            let _ = (*emit)(rejected(&message));
            return;
        }
        if !matches!(serde_json::from_value::<rustright_protocol::BrokerRequest>(request), Ok(rustright_protocol::BrokerRequest::Shutdown(_))) {
            let _ = (*emit)(rejected("invalid SHUTDOWN request"));
            return;
        }
        let _ = self.lifecycle.emit(json!({ "type": "BROKER_STOP_REQUESTED" }));
        let _ = (*emit)(json!({ "type": "SHUTTING_DOWN" }));
        // The reply is queued for the connection's writer; give the client a moment to read it before the broker winds down.
        let _ = tokio::time::timeout(STOP_REPLY_GRACE, disconnect.wait_for(|gone| *gone)).await;
        self.stop.notify_one();
    }

    /// The reason given with the current pause, if any.
    pub fn pause_reason(&self) -> Option<String> {
        self.pause_reason.lock().unwrap_or_else(|e| e.into_inner()).reason.clone()
    }

    /// Whether new root admissions are currently refused. A pause whose holder process is gone (its pid absent or
    /// reused) lifts here: a wrapper that paused admission and died must not leave the host refusing every build
    /// across restarts (rustright#132). A pause with no holder stays until `resume-admission`.
    pub fn admission_paused(&self) -> bool {
        if !self.admission_paused.load(Ordering::SeqCst) {
            return false;
        }
        // Under the lock, so a new pause that lands meanwhile (another holder) is never wiped by this lift.
        let mut pause = self.pause_reason.lock().unwrap_or_else(|e| e.into_inner());
        let holder = pause.holder;
        let gone = holder.is_some_and(|holder| matches!(rustright_process::identity_state(&holder), rustright_process::IdentityState::Gone | rustright_process::IdentityState::Reused));
        if !gone || !self.admission_paused.load(Ordering::SeqCst) {
            return self.admission_paused.load(Ordering::SeqCst);
        }
        self.admission_paused.store(false, Ordering::SeqCst);
        *pause = Default::default();
        if let Some(path) = self.pause_file.get() {
            let _ = super::pause_store::clear(path);
        }
        drop(pause);
        let _ = self.lifecycle.emit(json!({ "type": "ADMISSION_PAUSE_HOLDER_GONE", "holderPid": holder.map(|h| h.pid) }));
        false
    }

    /// The `health.json` body for the gate's current state.
    pub(crate) fn health_snapshot(&self, stopped: bool, now_ms: u64) -> Value {
        let diagnostic = self.monitor.diagnostic().map(|d| serde_json::to_value(d).unwrap_or(Value::Null));
        let state = if stopped {
            "STOPPED"
        } else if self.monitor.service().is_some() {
            "READY"
        } else {
            "UNAVAILABLE"
        };
        let load = self.monitor.service().and_then(|hosted| hosted.load());
        let quiet_lease = self.monitor.service().and_then(|hosted| hosted.quiet_lease());
        let mut body = super::health::snapshot(state, diagnostic, self.admission_paused(), &self.runtime_json, load, quiet_lease, std::process::id(), now_ms);
        // GB-72: the required periodic tasks, and typed degraded health naming each that missed two periods. `state` keeps its three values.
        if let Some((rows, degraded)) = self.monitor.service().and_then(|hosted| hosted.task_health()) {
            body["tasks"] = Value::Array(rows);
            body["health"] = Value::String(if degraded.is_empty() { "OK" } else { "DEGRADED" }.to_owned());
            body["degradedTasks"] = serde_json::json!(degraded);
        }
        // `state` keeps its three values (the installer and the client wait on READY). Whether the broker takes work is said beside it: a broker
        // that answers and refuses every job is DEGRADED with the reason, never a plain READY (rustright#241).
        match self.monitor.service() {
            Some(hosted) => super::health::with_admission(body, hosted.admission_block()),
            None => body,
        }
    }

    /// The first line of every response: the runtime identity and what this broker supports.
    pub(super) fn handshake(&self) -> Value {
        let capabilities = self.monitor.service().and_then(|hosted| hosted.capabilities()).unwrap_or_else(|| rustright_protocol::BROKER_CAPABILITIES.iter().map(|c| (*c).to_owned()).collect());
        json!({"type": "HANDSHAKE", "runtime": self.runtime_json, "capabilities": capabilities})
    }

    fn detail(&self) -> Value {
        match self.monitor.diagnostic() {
            Some(diagnostic) => serde_json::to_value(diagnostic).unwrap_or(Value::Null),
            None => json!({"code": CODE_STOPPING, "path": self.path}),
        }
    }

    /// Protocol and runtime-digest checks. The gate reports the message.
    fn check_envelope(&self, request: &Value) -> Result<(), String> {
        let protocol = request.get("protocol").and_then(Value::as_str).unwrap_or("");
        check_protocol(protocol).map_err(|error| error.message)?;
        let runtime = identity_from_value(request.get("runtime").unwrap_or(&Value::Null)).map_err(|error| error.message)?;
        // GB-75: the same policy as the service (`rustright_protocol::is_by_id_request`): a request addressed by job id keeps protocol and
        // identity-shape validation and is not held to the exact runtime digest; new work, pause and privileged control are.
        if rustright_protocol::is_by_id_request(request.get("type").and_then(Value::as_str)) {
            return Ok(());
        }
        self.runtime.ensure_matches(&runtime).map_err(|error| error.message)
    }

    fn gated_response(&self, request: &Value, detail: &Value) -> Value {
        match request.get("type").and_then(Value::as_str) {
            Some("STATUS") => {
                let mut base = Map::new();
                base.insert("type".to_owned(), json!("STATUS"));
                if let Some(id) = request.get("id") {
                    base.insert("id".to_owned(), id.clone());
                }
                base.insert("state".to_owned(), json!("UNAVAILABLE"));
                base.insert("runtime".to_owned(), self.runtime_json.clone());
                base.insert("diagnostic".to_owned(), detail.clone());
                merged(base, detail)
            }
            Some("LIST") => {
                let mut base = Map::new();
                base.insert("type".to_owned(), json!("LIST"));
                base.insert("inFlight".to_owned(), json!([]));
                base.insert("recent".to_owned(), json!([]));
                base.insert("unavailable".to_owned(), json!(true));
                base.insert("diagnostic".to_owned(), detail.clone());
                merged(base, detail)
            }
            _ => {
                let mut base = Map::new();
                base.insert("type".to_owned(), json!("RESULT"));
                base.insert("status".to_owned(), json!("REJECTED"));
                base.insert("exitCode".to_owned(), json!(125));
                base.insert("error".to_owned(), json!(refusal_text(detail)));
                base.insert("diagnostic".to_owned(), detail.clone());
                merged(base, detail)
            }
        }
    }
}

/// `${code}: ${path} (${errno})`. A missing errno prints `undefined`.
fn refusal_text(detail: &Value) -> String {
    let text = |key: &str| match detail.get(key) {
        Some(Value::String(value)) => value.clone(),
        Some(other) => other.to_string(),
        None => "undefined".to_owned(),
    };
    format!("{}: {} ({})", text("code"), text("path"), text("errno"))
}

/// Adds every field of `detail` to `base`, overriding on conflict, as JS object spread does.
fn merged(mut base: Map<String, Value>, detail: &Value) -> Value {
    if let Some(fields) = detail.as_object() {
        for (key, value) in fields {
            base.insert(key.clone(), value.clone());
        }
    }
    Value::Object(base)
}

impl<D: Dispatch> Dispatch for DataRootGate<D> {
    async fn dispatch(&self, request: Value, emit: Emitter, disconnect: Disconnect) {
        if self.monitor.service().is_none() && self.monitor.is_unreadable() {
            // The periodic probe may not have noticed a recovery yet. A genuinely unreadable root
            // fails this probe too and the request is refused below, so this never fails open.
            let monitor = Arc::clone(&self.monitor);
            let _ = tokio::task::spawn_blocking(move || monitor.recheck(RECHECK_MAX_AGE)).await;
        }
        if request.get("type").and_then(Value::as_str) == Some(SHUTDOWN) {
            self.stop_request(request, emit, disconnect).await;
            return;
        }
        let command = match request.get("type").and_then(Value::as_str) {
            Some(PAUSE_ADMISSION) => Some(true),
            Some(RESUME_ADMISSION) => Some(false),
            _ => None,
        };
        if let Some(pause) = command {
            // Answered here whether or not the service is up: pausing touches no job.
            let _ = (*emit)(self.handshake());
            if let Err(message) = self.check_envelope(&request) {
                let _ = (*emit)(rejected(&message));
                return;
            }
            // The canonical typed codec (GB-54): a malformed `reason` or `holder` is refused instead of being dropped, and unknown optional fields are ignored.
            let (reason, holder) = match serde_json::from_value::<rustright_protocol::BrokerRequest>(request.clone()) {
                Ok(rustright_protocol::BrokerRequest::PauseAdmission(typed)) if pause => (typed.reason, typed.holder),
                Ok(rustright_protocol::BrokerRequest::ResumeAdmission(_)) if !pause => (None, None),
                _ => {
                    let _ = (*emit)(rejected(if pause { "invalid PAUSE_ADMISSION request" } else { "invalid RESUME_ADMISSION request" }));
                    return;
                }
            };
            let record = super::pause_store::Pause { reason: reason.clone(), holder };
            // Flag, file and record change under the pause lock, so a holder-gone lift never interleaves with them.
            let mut current = self.pause_reason.lock().unwrap_or_else(|e| e.into_inner());
            let persisted = self.pause_file.get().map(|path| match pause {
                true => super::pause_store::save(path, &record),
                false => super::pause_store::clear(path),
            });
            self.admission_paused.store(pause, Ordering::SeqCst);
            *current = record;
            drop(current);
            // rustright#223: an untraced pause refused 42 gate calls; every pause and resume is now on the lifecycle log.
            let _ = self.lifecycle.emit(json!({ "type": if pause { "ADMISSION_PAUSED" } else { "ADMISSION_RESUMED" }, "reason": reason, "holderPid": holder.map(|h| h.pid) }));
            let mut reply = json!({"type": "ADMISSION", "paused": pause});
            if let Some(reason) = reason {
                reply["reason"] = json!(reason);
            }
            if let Some(holder) = holder {
                // The pause lifts when this process exits; without one it lasts until resume-admission.
                reply["holder"] = json!(holder);
            }
            if let Some(Err(error)) = persisted {
                // The pause still holds for this run; the operator learns it will not survive a restart.
                reply["persistError"] = json!(error.to_string());
            }
            let _ = (*emit)(reply);
            return;
        }
        if let Some(hosted) = self.monitor.service() {
            if self.admission_paused() && is_root_admission(&request) {
                hosted.inner.record_paused_refusal(&request);
                let _ = (*emit)(self.handshake());
                let _ = (*emit)(json!({
                    "type": "RESULT",
                    "exitCode": 125,
                    "status": "REJECTED",
                    "error": "admission is paused; resume with 'rustright resume-admission'",
                    "code": CODE_ADMISSION_PAUSED,
                }));
                return;
            }
            // STATUS and LIST report the pause, so it is visible wherever admission is inspected.
            let inner = Arc::clone(&emit);
            let paused = self.admission_paused();
            let reason = self.pause_reason();
            let tagged: Emitter = Arc::new(move |mut event: Value| {
                if paused && matches!(event.get("type").and_then(Value::as_str), Some("STATUS" | "LIST")) {
                    event["admissionPaused"] = json!(true);
                    if let Some(reason) = &reason {
                        event["admissionPausedReason"] = json!(reason);
                    }
                }
                (*inner)(event)
            });
            hosted.inner.dispatch(request, tagged, disconnect).await;
            return;
        }
        let send = |event: Value| {
            let _ = (*emit)(event);
        };
        // GB-75: HANDSHAKE is the first line of every response, a rejection of the envelope included.
        send(self.handshake());
        if let Err(message) = self.check_envelope(&request) {
            send(rejected(&message));
            return;
        }
        let detail = self.detail();
        send(self.gated_response(&request, &detail));
    }

    async fn record_termination_signal(&self, signal: &str, detail: Value) {
        if let Some(hosted) = self.monitor.service() {
            hosted.inner.record_termination_signal(signal, detail).await;
            return;
        }
        let base = Map::from_iter([("type".to_owned(), json!("BROKER_TERMINATION_SIGNAL")), ("signal".to_owned(), json!(signal))]);
        let _ = self.lifecycle.emit(merged(base, &detail));
    }

    async fn shutdown(&self) {
        let monitor = Arc::clone(&self.monitor);
        let _ = tokio::task::spawn_blocking(move || monitor.shutdown()).await;
    }
}
