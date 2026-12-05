//! The sccache gateway lifecycle, with the
//! §13.1.2 correction: a failed probe against a live gateway is not proof of
//! death. Only a confirmed exit triggers recovery; an unresponsive live gateway
//! blocks new admissions and preserves active jobs and the current epoch.

use crate::gateway::{Endpoint, GatewayLauncher, GatewayProbe, GatewayProcess, ProbeError, Sleeper, ToolVerifier};
use rustright_core::{Clock, ErrorCode, RkError};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Arc;

pub const DEFAULT_GATEWAY_PORT: u16 = 4227;
pub const DEFAULT_HEALTH_LEASE_MS: u64 = 10_000;
pub const DEFAULT_RECOVERY_MS: u64 = 10_000;
pub const DEFAULT_STATS_INTERVAL_MS: u64 = 60_000;
pub const DEFAULT_MAX_SIZE_BYTES: u64 = 20 * 1024 * 1024 * 1024;
/// Pause between live-gateway probe retries (bounded by the recovery deadline).
pub const PROBE_RETRY_MS: u64 = 250;
/// Probe timeout used by the gateway-startup handshake.
const STARTUP_CONNECT_MS: u64 = 500;
const STARTUP_RETRY_MS: u64 = 25;
/// Recovery refused because the data volume did not come back within the recovery window.
pub const DATA_ROOT_MISSING: &str = "RK_SCCACHE_DATA_ROOT_MISSING";
/// Recovery refused because the cache directories could not be recreated or written.
pub const STORAGE_UNWRITABLE: &str = "RK_SCCACHE_STORAGE_UNWRITABLE";

/// The default thin-cache timeout: not platform-shortened.
pub fn default_thin_cache_timeout_ms() -> u64 {
    10_000
}

/// Errors from the cache boundary. `Unavailable` and `AdmissionBlocked` are the
/// strict no-fallback outcomes: a build must not proceed uncached.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum CacheError {
    #[error("{0}")]
    Config(String),
    #[error("{0}")]
    InvalidOption(String),
    /// Required sccache is unavailable (code `RK_SCCACHE_UNAVAILABLE`).
    #[error("required sccache unavailable: {}", .0.reason)]
    Unavailable(Box<BlockedView>),
    /// Live but unresponsive gateway: new admissions refused, nothing cancelled.
    #[error("required sccache admission blocked: {}", .0.reason)]
    AdmissionBlocked(Box<AdmissionBlocked>),
}

/// Typed view of a blocked cache.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BlockedView {
    pub status: String,
    pub health_status: String,
    pub reason: String,
    pub strict_no_fallback: bool,
    pub health: Option<HealthProof>,
}

/// The gateway is alive but could not be probed within the recovery deadline.
/// The current epoch and its active jobs are preserved.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AdmissionBlocked {
    pub status: String,
    pub health_status: String,
    pub reason: String,
    pub epoch: String,
    pub gateway_pid: Option<u32>,
    pub blocked_since_ms: u64,
    pub probe_failures: u32,
    /// Jobs still running against the unchanged epoch. They are not cancelled.
    pub preserved_jobs: Vec<String>,
    pub strict_no_fallback: bool,
}

impl CacheError {
    /// Stable wire code. `AdmissionBlocked` maps to the typed
    /// `ErrorCode::CacheAdmissionBlocked`.
    pub fn code(&self) -> &'static str {
        match self {
            Self::Config(_) => ErrorCode::ConfigInvalid.as_str(),
            Self::InvalidOption(_) => "RK_SCCACHE_INVALID_OPTION",
            Self::Unavailable(_) => "RK_SCCACHE_UNAVAILABLE",
            Self::AdmissionBlocked(_) => ErrorCode::CacheAdmissionBlocked.as_str(),
        }
    }
}

impl From<CacheError> for RkError {
    fn from(error: CacheError) -> Self {
        RkError::coded(ErrorCode::new(error.code()), error.to_string())
    }
}

/// Proof that a job was admitted against a healthy, broker-owned gateway.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HealthProof {
    pub epoch: String,
    pub gateway_pid: Option<u32>,
    pub owner_pid: Option<u32>,
    pub endpoint: String,
    pub sampled_at_ms: Option<u64>,
    pub age_ms: u64,
    pub lease_ms: u64,
    pub ownership: String,
    pub storage: Option<Value>,
}

/// Where the cache lives and how it is configured.
#[derive(Debug, Clone)]
pub struct CacheConfig {
    pub cargo_home: PathBuf,
    pub compiler_cache: PathBuf,
    pub temporary: Option<PathBuf>,
    pub logs: Option<PathBuf>,
    /// Pinned sccache executable. Required when `enabled`.
    pub tool: String,
    /// Exact `x.y.z` sccache version. Required when `enabled`.
    pub expected_version: String,
    pub enabled: bool,
    pub client_side_supported: bool,
    pub max_size_bytes: u64,
    pub timeout_ms: u64,
    pub basedirs: Option<Vec<String>>,
    pub basedirs_enabled: bool,
    /// `sccache.log`: the gateway's `SCCACHE_LOG`. `None` keeps the inherited value (default `warn`).
    pub log: Option<String>,
    /// Platform name in `process.platform` form; `"win32"` selects TCP and lowercase paths.
    pub platform: String,
    pub gateway_port: u16,
    pub health_lease_ms: u64,
    pub recovery_timeout_ms: u64,
    pub stats_interval_ms: u64,
    /// The managed data volume's root. When set, a recovery waits (bounded by `recovery_timeout_ms`) for it to be
    /// present, recreates the cache directories under it, and admission treats a missing cache directory as a
    /// lost volume. It is never created here. `None` skips all of that.
    pub data_root: Option<PathBuf>,
    /// Snapshot of the inherited environment.
    pub inherited_env: BTreeMap<String, String>,
}

impl CacheConfig {
    /// Config with defaults for everything except the required paths.
    pub fn new(cargo_home: impl Into<PathBuf>, compiler_cache: impl Into<PathBuf>) -> Self {
        Self {
            cargo_home: cargo_home.into(),
            compiler_cache: compiler_cache.into(),
            temporary: None,
            logs: None,
            tool: String::new(),
            expected_version: String::new(),
            enabled: true,
            client_side_supported: false,
            max_size_bytes: DEFAULT_MAX_SIZE_BYTES,
            timeout_ms: default_thin_cache_timeout_ms(),
            basedirs: None,
            basedirs_enabled: true,
            log: None,
            platform: node_platform().to_string(),
            gateway_port: DEFAULT_GATEWAY_PORT,
            health_lease_ms: DEFAULT_HEALTH_LEASE_MS,
            recovery_timeout_ms: DEFAULT_RECOVERY_MS,
            stats_interval_ms: DEFAULT_STATS_INTERVAL_MS,
            data_root: None,
            inherited_env: BTreeMap::new(),
        }
    }
}

/// Injected collaborators. Tests use fakes and a `ManualClock`.
pub struct CacheDeps {
    pub launcher: Box<dyn GatewayLauncher>,
    pub probe: Box<dyn GatewayProbe>,
    pub verifier: Box<dyn ToolVerifier>,
    pub sleeper: Box<dyn Sleeper>,
    pub clock: Arc<dyn Clock>,
    /// Produces a fresh epoch identifier each time a gateway is started.
    pub new_epoch: Box<dyn FnMut() -> String + Send>,
    /// Lifecycle/receipt events. Each carries `type` and `at` (Unix ms).
    pub emit: Box<dyn FnMut(Value) + Send>,
    /// Called on confirmed gateway death or recovery with affected jobs.
    pub on_unavailable: Box<dyn FnMut(UnavailableEvent) + Send>,
}

/// Why the gateway became unavailable, and which admitted jobs it affects.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UnavailableEvent {
    pub reason: String,
    pub epoch: String,
    pub gateway_pid: Option<u32>,
    pub owner_pid: Option<u32>,
    pub affected_jobs: Vec<String>,
}

/// Lifecycle state exposed to the broker. `AdmissionBlocked` is a state, never
/// a cancellation instruction.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum GatewayState {
    Stopped,
    Ready,
    AdmissionBlocked { reason: String, since_ms: u64, probe_failures: u32 },
}

/// Gateway-owned storage identity captured on every successful probe.
#[derive(Debug, Clone)]
pub(crate) struct Health {
    pub sampled_at_ms: u64,
    pub storage: Option<Value>,
}

/// One successful stats sample.
#[derive(Debug, Clone)]
pub(crate) struct StatsSample {
    pub stats: Value,
    pub storage: Value,
    pub sampled_at_ms: u64,
}

pub struct ThinCache {
    pub(crate) config: CacheConfig,
    pub(crate) deps: CacheDeps,
    pub(crate) endpoint: Endpoint,
    pub(crate) child: Option<Box<dyn GatewayProcess>>,
    pub(crate) epoch: String,
    pub(crate) health: Option<Health>,
    pub(crate) state: GatewayState,
    pub(crate) probe_failures: u32,
    pub(crate) last_stats: Option<StatsSample>,
    pub(crate) last_stats_attempted_at: u64,
    pub(crate) last_stats_logged_at: u64,
    pub(crate) stopping: bool,
    /// Admitted-but-unfinished job ids, in admission order.
    pub(crate) active_jobs: Vec<String>,
    pub(crate) client_windows: BTreeMap<String, crate::attribution::ClientWindow>,
    pub(crate) window_seq: u64,
    /// When the data volume last failed to come back; later recoveries inside one recovery window fail fast instead of waiting again.
    pub(crate) storage_failed_at: Option<u64>,
}

/// A cache folder's files: modified time, size and path.
pub type CacheListing = Vec<(std::time::SystemTime, u64, PathBuf)>;

impl ThinCache {
    /// Validate config and build the cache.
    pub fn new(config: CacheConfig, mut deps: CacheDeps) -> Result<Self, CacheError> {
        if config.cargo_home.as_os_str().is_empty() || config.compiler_cache.as_os_str().is_empty() {
            return Err(CacheError::Config("thin state cache paths are required".into()));
        }
        if config.enabled && config.tool.is_empty() {
            return Err(CacheError::Config("enabled cache requires sccachePath".into()));
        }
        if config.enabled && !is_exact_semver(&config.expected_version) {
            return Err(CacheError::Config("enabled cache requires exact expectedVersion".into()));
        }
        for (value, label) in [
            (config.max_size_bytes, "maxSizeBytes"),
            (config.timeout_ms, "timeoutMs"),
            (config.health_lease_ms, "healthLeaseMs"),
            (config.recovery_timeout_ms, "recoveryTimeoutMs"),
            (config.stats_interval_ms, "statsIntervalMs"),
        ] {
            if value < 1 {
                return Err(CacheError::InvalidOption(format!("{label} must be a positive integer")));
            }
        }
        if config.gateway_port == 0 {
            return Err(CacheError::InvalidOption("gatewayPort must be a positive integer".into()));
        }
        let endpoint = endpoint_for(&config);
        let epoch = (deps.new_epoch)();
        Ok(Self {
            config,
            deps,
            endpoint,
            child: None,
            epoch,
            health: None,
            state: GatewayState::Stopped,
            probe_failures: 0,
            last_stats: None,
            last_stats_attempted_at: 0,
            last_stats_logged_at: 0,
            stopping: false,
            active_jobs: Vec::new(),
            client_windows: BTreeMap::new(),
            window_seq: 0,
            storage_failed_at: None,
        })
    }

    pub(crate) fn now(&self) -> u64 {
        self.deps.clock.now_ms()
    }

    pub(crate) fn is_windows(&self) -> bool {
        self.config.platform == "win32"
    }

    pub(crate) fn emit(&mut self, mut event: Value) {
        if let Value::Object(map) = &mut event {
            map.insert("at".into(), json!(rustright_core::iso8601_utc_millis(self.now())));
        }
        (self.deps.emit)(event);
    }

    /// Where clients reach the gateway.
    pub fn endpoint(&self) -> &Endpoint {
        &self.endpoint
    }

    pub fn epoch(&self) -> &str {
        &self.epoch
    }

    pub fn state(&self) -> &GatewayState {
        &self.state
    }

    /// Jobs admitted and not yet finished. Reported on recovery, never cancelled
    /// by the cache.
    pub fn active_jobs(&self) -> &[String] {
        &self.active_jobs
    }

    pub(crate) fn child_alive(&mut self) -> bool {
        match self.child.as_mut() {
            Some(child) => child.is_alive(),
            None => false,
        }
    }

    /// Deregisters a job's admission without measuring anything. The release for a job that ends before
    /// (or without) a measured `finish`: cancelled while waiting, failed after admission, or panicked.
    /// Safe for a job that was never admitted.
    pub fn release_job(&mut self, job_id: &str) {
        if let Some(index) = self.active_jobs.iter().position(|j| j == job_id) {
            self.active_jobs.remove(index);
        }
        self.client_windows.retain(|_, window| window.job_id.as_deref() != Some(job_id));
    }

    /// Heartbeat period: `max(1000, floor(leaseMs / 2))`. The caller drives
    /// [`ThinCache::heartbeat`] on this period instead of an internal timer.
    pub fn heartbeat_interval_ms(&self) -> u64 {
        (self.config.health_lease_ms / 2).max(1_000)
    }

    /// Whether the cache is enabled at all (a disabled cache has no heartbeat to run).
    pub fn is_enabled(&self) -> bool {
        self.config.enabled
    }

    /// Start the owned gateway. Heartbeats are driven by the
    /// caller through [`ThinCache::heartbeat`] instead of an internal timer.
    pub fn start(&mut self) -> Result<(), CacheError> {
        if !self.config.enabled {
            return Ok(());
        }
        if self.child_alive() && self.health.is_some() {
            return Ok(());
        }
        self.recover("broker-start").map(drop)
    }

    /// Stop the owned gateway. Restart keeps disk caches, never a live gateway from another broker.
    /// The epoch stays so terminal telemetry still names the stopped generation.
    pub fn close(&mut self) {
        self.stopping = true;
        if let Some(mut child) = self.child.take() {
            child.terminate();
        }
        self.health = None;
        self.client_windows.clear();
        if let Endpoint::Pipe { path } = &self.endpoint {
            let _ = std::fs::remove_file(path);
        }
        let endpoint = self.endpoint.display();
        let epoch = self.epoch.clone();
        self.emit(json!({ "type": "CACHE_GATEWAY_STOPPED", "epoch": epoch, "endpoint": endpoint }));
    }

    /// Admission-time health check. A fresh lease on a live
    /// child is accepted without probing. Otherwise the probe runs, and a
    /// failed probe on a live gateway yields `AdmissionBlocked`.
    pub(crate) fn admit(&mut self) -> Result<HealthProof, CacheError> {
        let now = self.now();
        let age = self.health.as_ref().map(|h| now.saturating_sub(h.sampled_at_ms));
        let alive = self.child_alive();
        if let Some(age) = age {
            if alive && age <= self.config.health_lease_ms && self.storage_present() {
                return Ok(self.proof(age));
            }
        }
        match self.ensure_healthy() {
            Ok(()) => {
                let age = self.health.as_ref().map(|h| self.now().saturating_sub(h.sampled_at_ms)).unwrap_or(0);
                Ok(self.proof(age))
            }
            Err(CacheError::AdmissionBlocked(blocked)) => Err(CacheError::AdmissionBlocked(blocked)),
            Err(error) => {
                let message = match &error {
                    CacheError::Unavailable(view) => view.reason.clone(),
                    other => other.to_string(),
                };
                let health = self.health.as_ref().map(|h| {
                    let age = self.now().saturating_sub(h.sampled_at_ms);
                    self.proof(age)
                });
                Err(CacheError::Unavailable(Box::new(BlockedView { status: "BLOCKED".into(), health_status: "DEGRADED".into(), reason: message, strict_no_fallback: true, health })))
            }
        }
    }

    pub(crate) fn proof(&self, age_ms: u64) -> HealthProof {
        HealthProof {
            epoch: self.epoch.clone(),
            gateway_pid: self.child.as_ref().map(|c| c.gateway_pid()),
            owner_pid: self.child.as_ref().map(|c| c.owner_pid()),
            endpoint: self.endpoint.display(),
            sampled_at_ms: self.health.as_ref().map(|h| h.sampled_at_ms),
            age_ms,
            lease_ms: self.config.health_lease_ms,
            ownership: "broker".into(),
            storage: self.health.as_ref().and_then(|h| h.storage.clone()),
        }
    }

    /// Make the gateway admissible.
    ///
    /// * No live child (never started, or confirmed exited): recover.
    /// * Live child whose probe fails: retry until the recovery deadline. If the
    ///   child is confirmed dead during retries, recover. Otherwise block new
    ///   admissions and keep the gateway and epoch.
    pub(crate) fn ensure_healthy(&mut self) -> Result<(), CacheError> {
        if !self.child_alive() {
            return self.recover("gateway-not-running").map(drop);
        }
        // A live gateway whose cache directory is gone lost its volume: one restart, never a probe loop against it.
        if !self.storage_present() {
            return self.recover("cache-storage-missing").map(drop);
        }
        // Already blocked: one probe decides, so later admissions are refused
        // immediately instead of each waiting a full recovery deadline.
        let already_blocked = matches!(self.state, GatewayState::AdmissionBlocked { .. });
        let deadline = if already_blocked { self.now() } else { self.now() + self.config.recovery_timeout_ms };
        let probe_timeout = self.config.timeout_ms.min(self.config.recovery_timeout_ms);
        let last_cause: String = loop {
            match self.probe_once(probe_timeout) {
                Ok(storage) => {
                    self.mark_healthy(Some(storage));
                    self.clear_block();
                    return Ok(());
                }
                Err(error) => {
                    self.probe_failures += 1;
                    if !self.child_alive() {
                        let cause = error.cause();
                        return self.recover(&format!("health-probe:{cause}")).map(drop);
                    }
                    let now = self.now();
                    self.emit(json!({
                        "type": "CACHE_PROBE_FAILED",
                        "epoch": self.epoch,
                        "gatewayPid": self.child.as_ref().map(|c| c.gateway_pid()),
                        "cause": error.cause(),
                        "message": error.message,
                        "probeFailures": self.probe_failures,
                        "remainingMs": deadline.saturating_sub(now),
                    }));
                    if now >= deadline {
                        break error.cause();
                    }
                    let pause = PROBE_RETRY_MS.min(deadline - now);
                    self.deps.sleeper.sleep_ms(pause);
                }
            }
        };
        let reason = format!("health-probe:{last_cause}");
        let blocked_since = match &self.state {
            GatewayState::AdmissionBlocked { since_ms, .. } => *since_ms,
            _ => self.now(),
        };
        self.state = GatewayState::AdmissionBlocked { reason: reason.clone(), since_ms: blocked_since, probe_failures: self.probe_failures };
        let preserved = self.active_jobs.clone();
        let epoch = self.epoch.clone();
        let gateway_pid = self.child.as_ref().map(|c| c.gateway_pid());
        self.emit(json!({
            "type": "CACHE_HEALTH_BLOCKED",
            "reason": reason,
            "epoch": epoch,
            "gatewayPid": gateway_pid,
            "endpoint": self.endpoint.display(),
            "probeFailures": self.probe_failures,
            "blockedSinceMs": blocked_since,
            "preservedJobs": preserved,
            "action": "refuse-new-admissions; no cancellation",
        }));
        Err(CacheError::AdmissionBlocked(Box::new(AdmissionBlocked {
            status: "BLOCKED".into(),
            health_status: "DEGRADED".into(),
            reason,
            epoch,
            gateway_pid,
            blocked_since_ms: blocked_since,
            probe_failures: self.probe_failures,
            preserved_jobs: self.active_jobs.clone(),
            strict_no_fallback: true,
        })))
    }

    fn clear_block(&mut self) {
        let was_blocked = matches!(self.state, GatewayState::AdmissionBlocked { .. });
        self.state = if self.child.is_some() { GatewayState::Ready } else { GatewayState::Stopped };
        self.probe_failures = 0;
        if was_blocked {
            self.emit(json!({ "type": "CACHE_ADMISSION_RESTORED", "epoch": self.epoch }));
        }
    }

    /// One connect plus storage identity check. Uses the last good stats
    /// sample when present (lease refresh), otherwise a fresh stats RPC.
    fn probe_once(&mut self, timeout_ms: u64) -> Result<Value, ProbeError> {
        let endpoint = self.endpoint.clone();
        self.deps.probe.connect(&endpoint, timeout_ms.min(1_000))?;
        if let Some(sample) = self.last_stats.clone() {
            return Ok(sample.storage);
        }
        self.probe_storage(timeout_ms).map(|s| s.storage)
    }

    /// Connect, query stats, verify identity, reconnect.
    pub(crate) fn probe_storage(&mut self, timeout_ms: u64) -> Result<StatsSample, ProbeError> {
        if !self.child_alive() {
            return Err(ProbeError::new(Some("RK_SCCACHE_GATEWAY_EXITED"), "sccache gateway is not owned"));
        }
        let endpoint = self.endpoint.clone();
        self.deps.probe.connect(&endpoint, timeout_ms.min(1_000))?;
        let sample = self.sample_stats(timeout_ms)?;
        if !self.child_alive() {
            return Err(ProbeError::new(Some("RK_SCCACHE_GATEWAY_EXITED"), "sccache gateway exited after storage RPC"));
        }
        self.deps.probe.connect(&endpoint, timeout_ms.min(1_000))?;
        Ok(sample)
    }

    pub(crate) fn mark_healthy(&mut self, storage: Option<Value>) {
        let sampled_at_ms = self.now();
        self.health = Some(Health { sampled_at_ms, storage });
    }

    /// The data root came back after being unreadable. The gateway's socket and
    /// cache lived on it, so the old gateway cannot be trusted even if its process
    /// survived: it is restarted at once (Adrian, 2026-11-02, #41: when the drive
    /// reconnects, restart). A job admitted before the loss had its files cut with
    /// the volume, so waiting for it only kept every later job failing; `recover`
    /// reports it as affected. Returns whether a restart was performed.
    pub fn restart_after_data_root_loss(&mut self) -> Result<bool, CacheError> {
        if !self.config.enabled {
            return Ok(false);
        }
        self.recover("data-root-restored")?;
        Ok(true)
    }

    /// Recover the gateway. Called only when no live gateway
    /// exists: broker start, a confirmed exit, or a missing process. Reports the
    /// affected admitted jobs and the reason. It never runs while a live
    /// gateway is merely unresponsive.
    pub(crate) fn recover(&mut self, reason: &str) -> Result<(), CacheError> {
        for window in self.client_windows.values_mut() {
            window.exact = false;
            window.reason = Some("sccache-gateway-recovery".into());
        }
        let epoch = self.epoch.clone();
        let endpoint = self.endpoint.display();
        self.emit(json!({ "type": "CACHE_RECOVERY_STARTED", "reason": reason, "epoch": epoch, "endpoint": endpoint }));
        if reason != "broker-start" {
            let (gateway_pid, owner_pid) = self.pids();
            let event = UnavailableEvent { reason: format!("sccache-gateway-recovery:{reason}"), epoch: epoch.clone(), gateway_pid, owner_pid, affected_jobs: self.active_jobs.clone() };
            (self.deps.on_unavailable)(event);
        }
        if let Some(mut child) = self.child.take() {
            child.terminate();
        }
        self.health = None;
        self.last_stats = None;
        if let Endpoint::Pipe { path } = &self.endpoint {
            let _ = std::fs::remove_file(path);
        }
        let environment = self.gateway_environment();
        let error_log = environment.get("SCCACHE_ERROR_LOG").cloned().unwrap_or_default();

        // One recovery is one attempt (the cache is a single `&mut` state machine): wait for the volume, recreate
        // the directories, start the gateway once, and otherwise fail coded. The next admission decides about another.
        let started = match self.prepare_storage() {
            Ok(()) => {
                let deadline = self.now() + self.config.recovery_timeout_ms;
                self.spawn_and_wait_ready(deadline, &environment)
            }
            Err(error) => Err(RecoveryFailure::Probe(error)),
        };
        match started {
            Ok(()) => {
                self.state = GatewayState::Ready;
                self.probe_failures = 0;
                Ok(())
            }
            Err(error) => {
                if let Some(mut failed) = self.child.take() {
                    failed.terminate();
                }
                self.health = None;
                self.state = GatewayState::Stopped;
                let (code, message) = match &error {
                    RecoveryFailure::Tool { event, message } => {
                        self.emit(event.clone());
                        (None, message.clone())
                    }
                    RecoveryFailure::Probe(e) => (e.code.clone(), e.message.clone()),
                };
                let mut payload = json!({
                    "type": "CACHE_RECOVERY_FAILED",
                    "code": code,
                    "reason": message,
                    "endpoint": self.endpoint.display(),
                    "stderr": "",
                    "errorLog": error_log,
                });
                if let Value::Object(map) = &mut payload {
                    map.retain(|_, v| !v.is_null());
                }
                self.emit(payload);
                let cause = code.clone().unwrap_or_else(|| message.clone());
                let detail = match &code {
                    Some(c) if *c != message => format!(":{message}"),
                    _ => String::new(),
                };
                Err(CacheError::Unavailable(Box::new(BlockedView {
                    status: "BLOCKED".into(),
                    health_status: "DEGRADED".into(),
                    reason: format!("sccache-gateway-unavailable:{cause}{detail}"),
                    strict_no_fallback: true,
                    health: None,
                })))
            }
        }
    }

    /// False when the managed volume is configured and the compiler cache directory is not on it.
    fn storage_present(&self) -> bool {
        self.config.data_root.is_none() || self.config.compiler_cache.is_dir()
    }

    /// Waits a bounded time for the data volume, then recreates and write-checks the cache directories. A volume that
    /// already failed to return within the last recovery window is not waited for again.
    fn prepare_storage(&mut self) -> Result<(), ProbeError> {
        let Some(root) = self.config.data_root.clone() else { return Ok(()) };
        let recently_failed = self.storage_failed_at.is_some_and(|at| self.now().saturating_sub(at) < self.config.recovery_timeout_ms);
        let deadline = self.now() + if recently_failed { 0 } else { self.config.recovery_timeout_ms };
        while !root.is_dir() {
            let now = self.now();
            if now >= deadline {
                self.storage_failed_at = Some(now);
                return Err(ProbeError::new(Some(DATA_ROOT_MISSING), format!("the data root {} is not present", root.display())));
            }
            self.deps.sleeper.sleep_ms(PROBE_RETRY_MS.min(deadline - now));
        }
        let mut directories = vec![self.config.compiler_cache.clone(), self.config.cargo_home.clone()];
        directories.extend(self.config.temporary.clone());
        directories.extend(self.config.logs.clone());
        let ready = directories.iter().try_for_each(|directory| std::fs::create_dir_all(directory).map_err(|error| format!("{} cannot be created ({error})", directory.display()))).and_then(|()| {
            let probe = self.config.compiler_cache.join(".write-probe");
            let written = std::fs::write(&probe, b"ok").map_err(|error| format!("{} is not writable ({error})", self.config.compiler_cache.display()));
            let _ = std::fs::remove_file(&probe);
            written
        });
        match ready {
            Ok(()) => {
                self.storage_failed_at = None;
                Ok(())
            }
            Err(message) => {
                self.storage_failed_at = Some(self.now());
                Err(ProbeError::new(Some(STORAGE_UNWRITABLE), message))
            }
        }
    }

    fn pids(&self) -> (Option<u32>, Option<u32>) {
        match self.child.as_ref() {
            Some(c) => (Some(c.gateway_pid()), Some(c.owner_pid())),
            None => (None, None),
        }
    }

    /// Spawn a new gateway under a new epoch and wait for it to become ready.
    fn spawn_and_wait_ready(&mut self, deadline: u64, environment: &BTreeMap<String, String>) -> Result<(), RecoveryFailure> {
        let verified = self.deps.verifier.verify().map_err(|e| RecoveryFailure::Probe(ProbeError::new(None, e.message)))?;
        if verified != self.config.tool {
            return Err(RecoveryFailure::Tool {
                event: json!({ "type": "TOOL_CHANGED", "reason": "sccache registry verification returned a different executable" }),
                message: "sccache registry verification returned a different executable".into(),
            });
        }
        let remaining = deadline.saturating_sub(self.now()).max(1);
        let tool = self.config.tool.clone();
        let child = self.deps.launcher.spawn(&tool, environment, remaining).map_err(|e| {
            let (code, rest) = split_spawn_message(&e.message);
            RecoveryFailure::Probe(ProbeError::new(Some(code), rest))
        })?;
        self.child = Some(child);
        self.epoch = (self.deps.new_epoch)();

        let mut last: Option<ProbeError> = None;
        while self.now() < deadline {
            if !self.child_alive() {
                let code = "sccache-gateway-exited".to_string();
                return Err(RecoveryFailure::Probe(ProbeError::new(None, code)));
            }
            // The clock is read again after the liveness check, so the deadline may have passed in between (#195).
            let remaining = deadline.saturating_sub(self.now());
            if remaining == 0 {
                break;
            }
            let endpoint = self.endpoint.clone();
            let attempt = self.deps.probe.connect(&endpoint, STARTUP_CONNECT_MS.min(remaining.max(1))).and_then(|_| self.probe_storage(remaining.max(1)));
            match attempt {
                Ok(sample) => {
                    self.mark_healthy(Some(sample.storage.clone()));
                    let (gateway_pid, owner_pid) = self.pids();
                    let error_log = environment.get("SCCACHE_ERROR_LOG").cloned();
                    let epoch = self.epoch.clone();
                    let endpoint = self.endpoint.display();
                    self.emit(json!({
                        "type": "CACHE_GATEWAY_READY",
                        "epoch": epoch,
                        "gatewayPid": gateway_pid,
                        "ownerPid": owner_pid,
                        "endpoint": endpoint,
                        "storage": sample.storage,
                        "strictNoFallback": true,
                        "errorLog": error_log,
                    }));
                    return Ok(());
                }
                Err(error) => {
                    last = Some(error);
                    let remaining = deadline.saturating_sub(self.now());
                    self.deps.sleeper.sleep_ms(STARTUP_RETRY_MS.min(remaining.max(1)));
                }
            }
        }
        let cause = last.as_ref().map(|e| e.cause()).unwrap_or_else(|| "unknown".into());
        Err(RecoveryFailure::Probe(ProbeError::new(Some("ETIMEDOUT"), format!("sccache-gateway-recovery-timeout:{cause}"))))
    }

    /// Environment for a broker-spawned gateway.
    fn gateway_environment(&self) -> BTreeMap<String, String> {
        let mut env = self.config.inherited_env.clone();
        env.remove("SCCACHE_CLIENT_SIDE");
        let log = gateway_log_level(&env, self.config.log.as_deref());
        env.extend(self.base_environment());
        env.insert("SCCACHE_LOG".into(), log);
        env.insert("SCCACHE_START_SERVER".into(), "1".into());
        env.insert("SCCACHE_NO_DAEMON".into(), "1".into());
        env.insert("SCCACHE_IDLE_TIMEOUT".into(), "0".into());
        env
    }

    pub(crate) fn base_environment(&self) -> BTreeMap<String, String> {
        let logs = self.config.logs.clone().unwrap_or_else(|| sibling(&self.config.compiler_cache, "logs"));
        let mut env = BTreeMap::new();
        env.insert("SCCACHE_DIR".into(), path_string(&self.config.compiler_cache));
        env.insert("SCCACHE_CACHE_SIZE".into(), self.config.max_size_bytes.to_string());
        env.insert("SCCACHE_LOCAL_RW_MODE".into(), "READ_WRITE".into());
        env.insert("SCCACHE_ERROR_LOG".into(), path_string(&logs.join("sccache.stderr.log")));
        // sccache otherwise asks the OS for the user's config directory and panics ("Unable to get config directory") in a job whose
        // environment has no profile, as a build script's `rustc --version` through the wrapper does (Pulse, Dell, 2026-11-05). Both files
        // live beside the cache; an absent config file is read as no config.
        let config = sibling(&self.config.compiler_cache, "sccache-config");
        env.insert("SCCACHE_CONF".into(), path_string(&config.join("config.toml")));
        env.insert("SCCACHE_CACHED_CONF".into(), path_string(&config.join("cached-config.toml")));
        env.extend(self.endpoint.environment());
        env
    }

    pub(crate) fn client_environment(&self) -> BTreeMap<String, String> {
        let mut env = self.base_environment();
        env.insert("SCCACHE_START_SERVER".into(), "0".into());
        env.insert("SCCACHE_NO_DAEMON".into(), "1".into());
        env.insert("SCCACHE_IDLE_TIMEOUT".into(), "0".into());
        env.insert("SCCACHE_IGNORE_SERVER_IO_ERROR".into(), "0".into());
        if self.config.client_side_supported {
            env.insert("SCCACHE_CLIENT_SIDE".into(), "1".into());
        }
        env
    }

    /// Observe confirmed gateway death. Reports `sccache-gateway-exited` and the
    /// affected jobs. The dead child stays recorded so the next admission
    /// recovers it under the recovery policy.
    pub fn observe_gateway_exit(&mut self) -> bool {
        let Some(child) = self.child.as_mut() else { return false };
        if child.is_alive() {
            return false;
        }
        let (gateway_pid, owner_pid) = (Some(child.gateway_pid()), Some(child.owner_pid()));
        self.health = None;
        self.state = GatewayState::Stopped;
        let epoch = self.epoch.clone();
        (self.deps.on_unavailable)(UnavailableEvent { reason: "sccache-gateway-exited".into(), epoch: epoch.clone(), gateway_pid, owner_pid, affected_jobs: self.active_jobs.clone() });
        self.emit(json!({
            "type": "CACHE_GATEWAY_EXITED",
            "epoch": epoch,
            "gatewayPid": gateway_pid,
            "ownerPid": owner_pid,
            "errorLog": self.base_environment().get("SCCACHE_ERROR_LOG").cloned(),
        }));
        true
    }

    /// Periodic maintenance tick. Never fails the caller.
    pub fn heartbeat(&mut self) {
        if self.stopping || !self.config.enabled {
            return;
        }
        self.observe_gateway_exit();
        match self.ensure_healthy() {
            Ok(()) => {
                let now = self.now();
                if now.saturating_sub(self.last_stats_attempted_at) >= self.config.stats_interval_ms {
                    let snapshot = self.snapshot(None);
                    if snapshot.status != "SERVICE_OK" {
                        self.emit(json!({
                            "type": "CACHE_STATS_SNAPSHOT",
                            "status": snapshot.status,
                            "reason": snapshot.reason,
                            "storage": null,
                            "stats": null,
                        }));
                    }
                }
                if let Some(sample) = self.last_stats.clone() {
                    if sample.sampled_at_ms > self.last_stats_logged_at {
                        self.last_stats_logged_at = sample.sampled_at_ms;
                        self.emit(json!({
                            "type": "CACHE_STATS_SNAPSHOT",
                            "status": "SERVICE_OK",
                            "storage": sample.storage,
                            "stats": sample.stats,
                        }));
                    }
                }
            }
            // An admission block already emitted its own CACHE_HEALTH_BLOCKED
            // diagnostic inside `ensure_healthy`; only other failures are reported here.
            Err(CacheError::AdmissionBlocked(_)) => {}
            Err(error) => {
                let reason = match error {
                    CacheError::Unavailable(v) => v.reason,
                    other => other.to_string(),
                };
                self.emit(json!({ "type": "CACHE_HEALTH_BLOCKED", "reason": reason, "endpoint": self.endpoint.display() }));
            }
        }
    }

    /// Typed resource measurement of the owned gateway. Telemetry only.
    pub fn resource_usage(&self) -> Value {
        let measurement = match self.child.as_ref() {
            Some(child) => child.resource_usage(),
            None => json!({ "status": "UNAVAILABLE", "reason": "sccache-gateway-not-owned" }),
        };
        let mut merged = match measurement {
            Value::Object(map) => map,
            other => {
                let mut map = serde_json::Map::new();
                map.insert("measurement".into(), other);
                map
            }
        };
        merged.insert("epoch".into(), json!(self.epoch));
        merged.insert("scope".into(), json!("shared-cache-gateway"));
        Value::Object(merged)
    }

    /// Evicts oldest cache files until the cache is at or under 90% of its size cap.
    /// Files that cannot be removed (held open by the live gateway) are skipped. A dry run
    /// counts what would be freed.
    /// `files` is the listing [`ThinCache::list_cache_files`] made without the cache lock: the walk of a
    /// large cache takes far longer than any wait the lock may impose (Dell, 2026-12-02: 111,617 files,
    /// 28.5 s), so only the deletions run here.
    /// Returns `(files evicted, bytes freed, complete)`; the deletions stop at `deadline` (the cache
    /// lock is held meanwhile) and a stopped trim is not complete.
    fn trim_cache_files(&self, target_bytes: u64, dry_run: bool, deadline: std::time::Instant, mut files: CacheListing) -> (u64, u64, bool) {
        let total: u64 = files.iter().map(|(_, len, _)| *len).sum();
        if total <= target_bytes {
            return (0, 0, true);
        }
        files.sort_by_key(|(modified, _, _)| *modified);
        let mut freed = 0u64;
        let mut evicted = 0u64;
        for (_, len, path) in files {
            if total.saturating_sub(freed) <= target_bytes {
                break;
            }
            if std::time::Instant::now() >= deadline {
                return (evicted, freed, false);
            }
            if dry_run || std::fs::remove_file(&path).is_ok() {
                freed = freed.saturating_add(len);
                evicted += 1;
            }
        }
        (evicted, freed, true)
    }

    /// The cache folder to list when this pass would trim (over the cap, within 5% of it, or under
    /// budget pressure); `None` when no trim is due, so no walk is made.
    pub fn trim_wanted(&mut self, budget_pressure: bool) -> Option<PathBuf> {
        if !self.config.enabled {
            return None;
        }
        let snapshot = self.snapshot(Some(self.config.timeout_ms.min(1_000)));
        let cache_size = snapshot.storage.as_ref().and_then(|s| s.get("cacheSizeBytes")).and_then(Value::as_u64);
        let near_full = cache_size.is_some_and(|size| size >= self.config.max_size_bytes / 20 * 19);
        (budget_pressure || near_full).then(|| self.config.compiler_cache.clone())
    }

    /// Every file under the cache folder with its modified time and size. Takes no lock and reads
    /// only directory entries: call it on the blocking pool, outside the cache lock.
    pub fn list_cache_files(root: &Path) -> CacheListing {
        let mut files: CacheListing = Vec::new();
        let mut pending = vec![root.to_path_buf()];
        while let Some(dir) = pending.pop() {
            let Ok(entries) = std::fs::read_dir(&dir) else { continue };
            for entry in entries.flatten() {
                let Ok(meta) = entry.metadata() else { continue };
                if meta.is_dir() {
                    pending.push(entry.path());
                } else if meta.is_file() {
                    files.push((meta.modified().unwrap_or(std::time::SystemTime::UNIX_EPOCH), meta.len(), entry.path()));
                }
            }
        }
        files
    }

    /// Budget pressure is reported and enforced: sccache's native LRU evicts on write,
    /// and this pass trims the oldest files to 90% of the cap when the cache is over it,
    /// so a full cache (at cap) regains headroom instead of staying at 100%.
    /// `listing` is the cache's file listing when [`ThinCache::trim_wanted`] asked for one; without it
    /// a wanted trim is reported as not complete and removes nothing.
    pub fn gc(&mut self, dry_run: bool, budget_pressure: bool, deadline: std::time::Instant, listing: Option<CacheListing>) -> Result<Value, CacheError> {
        if !self.config.enabled {
            return Ok(json!({
                "dryRun": dry_run,
                "budgetPressure": budget_pressure,
                "status": "DISABLED",
                "cacheSizeBytes": null,
                "maxSizeBytes": self.config.max_size_bytes,
                "evicted": 0,
            }));
        }
        let timeout = self.config.timeout_ms.min(1_000);
        let snapshot = self.snapshot(Some(timeout));
        let cache_size = snapshot.storage.as_ref().and_then(|s| s.get("cacheSizeBytes")).and_then(Value::as_u64);
        let over = cache_size.map(|s| s.saturating_sub(self.config.max_size_bytes));
        let target = self.config.max_size_bytes / 10 * 9;
        let near_full = cache_size.is_some_and(|size| size >= self.config.max_size_bytes / 20 * 19);
        let (evicted, evicted_bytes, trim_complete) = if over.unwrap_or(0) > 0 || budget_pressure || near_full {
            match listing {
                Some(files) => self.trim_cache_files(target, dry_run, deadline, files),
                None => (0, 0, false),
            }
        } else {
            (0, 0, true)
        };
        if evicted > 0 {
            self.emit(json!({ "type": "CACHE_EVICTED", "evicted": evicted, "evictedBytes": evicted_bytes, "targetBytes": target, "dryRun": dry_run }));
        }
        Ok(json!({
            "dryRun": dry_run,
            "budgetPressure": budget_pressure,
            "status": snapshot.status,
            "cacheSizeBytes": cache_size,
            "maxSizeBytes": self.config.max_size_bytes,
            "overByBytes": over,
            "evicted": evicted,
            "evictedBytes": evicted_bytes,
            "trimComplete": trim_complete,
            "targetBytes": target,
            "enforcement": "broker-lru-trim-to-90pct-plus-sccache-native-lru",
            "reason": if over.unwrap_or(0) > 0 { Some("cache-over-cap") } else { None },
        }))
    }

    pub fn basedirs_active(&self) -> bool {
        self.config.basedirs_enabled
    }
}

/// Failure of one recovery attempt, split so tool-verification events keep
/// their TOOL_CHANGED shape.
enum RecoveryFailure {
    Tool { event: Value, message: String },
    Probe(ProbeError),
}

/// Split a launcher message of the form `CODE: detail` into its typed code and
/// detail, so recovery reasons read `sccache-gateway-unavailable:ENOENT:detail`.
fn split_spawn_message(message: &str) -> (&'static str, String) {
    for code in ["ENOENT", "EACCES", "ETIMEDOUT", "ECONNREFUSED"] {
        if let Some(rest) = message.strip_prefix(code).and_then(|r| r.strip_prefix(": ")) {
            return (code, rest.to_string());
        }
    }
    ("EIO", message.to_string())
}

pub(crate) fn sibling(path: &Path, name: &str) -> PathBuf {
    path.parent().unwrap_or_else(|| Path::new(".")).join(name)
}

/// The host's platform name in `process.platform` form. Rust says `windows` and `macos`
/// where this form says `win32` and `darwin`; [`CacheConfig::platform`] is compared against it.
pub fn node_platform() -> &'static str {
    match std::env::consts::OS {
        "macos" => "darwin",
        "windows" => "win32",
        other => other,
    }
}

pub(crate) fn path_string(path: &Path) -> String {
    path.display().to_string()
}

/// Where the gateway of `config` listens: loopback TCP on Windows, a Unix socket in the managed temporary root elsewhere.
pub fn endpoint_for(config: &CacheConfig) -> Endpoint {
    if config.platform == "win32" {
        return Endpoint::Tcp { port: config.gateway_port };
    }
    let temporary = config.temporary.clone().unwrap_or_else(|| sibling(&config.compiler_cache, "tmp"));
    Endpoint::Pipe { path: temporary.join("sccache-gateway.sock") }
}

fn is_exact_semver(value: &str) -> bool {
    let parts: Vec<&str> = value.split('.').collect();
    parts.len() == 3 && parts.iter().all(|p| !p.is_empty() && p.bytes().all(|b| b.is_ascii_digit()))
}

/// The gateway's `SCCACHE_LOG`: the configured `sccache.log`, else the inherited value, else `warn`.
pub(crate) fn gateway_log_level(inherited: &BTreeMap<String, String>, configured: Option<&str>) -> String {
    match configured {
        Some(level) if !level.is_empty() => level.to_owned(),
        _ => inherited.get("SCCACHE_LOG").cloned().unwrap_or_else(|| "warn".into()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn cache_config_defaults_basedirs_on_and_log_unset() {
        let config = CacheConfig::new("cargo-home", "compiler-cache");
        assert!(config.basedirs_enabled);
        assert_eq!(config.log, None);
    }

    #[test]
    fn gateway_log_level_prefers_the_config_then_the_inherited_value_then_warn() {
        let mut inherited = BTreeMap::new();
        assert_eq!(gateway_log_level(&inherited, None), "warn");
        inherited.insert("SCCACHE_LOG".to_string(), "info".to_string());
        assert_eq!(gateway_log_level(&inherited, None), "info");
        assert_eq!(gateway_log_level(&inherited, Some("sccache::compiler::rust=debug")), "sccache::compiler::rust=debug");
        assert_eq!(gateway_log_level(&inherited, Some("")), "info");
    }
}
