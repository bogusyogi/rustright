//! The job-facing half of the thin cache: `prepare` (environment and
//! admission for a compile job), `finish` (reuse measurement), client-side
//! counter windows, `snapshot` (stats RPC with storage identity checks) and the
//! numeric stats delta. Timestamps are Unix milliseconds, not ISO strings.

use crate::gateway::ProbeError;
use crate::telemetry::{classify_cache_reuse, CacheReuse, ReuseStatus};
use crate::thin_cache::{path_string, CacheError, HealthProof, ThinCache};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::BTreeMap;

const SERVICE_OK: &str = "SERVICE_OK";
const DEGRADED: &str = "DEGRADED";
const DISABLED: &str = "DISABLED";
const PROFILES: [&str; 3] = ["release", "release-iterate", "development"];

/// Where the job's compile layout lives. `root` is optional and only feeds
/// `SCCACHE_BASEDIRS` when basedirs are enabled.
#[derive(Debug, Clone, Default)]
pub struct Layout {
    pub target: String,
    pub temp: String,
    pub root: Option<String>,
}

/// Inputs to [`ThinCache::prepare`]. Defaults: four Cargo jobs and
/// the `release` profile.
#[derive(Debug, Clone)]
pub struct PrepareRequest {
    pub layout: Layout,
    pub cargo_build_jobs: u32,
    pub repository_root: Option<String>,
    pub workspace_root: Option<String>,
    pub job_id: Option<String>,
    pub profile: String,
    /// The directory the job compiles from when that is neither the repository nor the workspace root (a gate job's
    /// `<gateRoot>/snapshots/<key>`). Joins `SCCACHE_BASEDIRS` so the path stays out of sccache's key.
    pub snapshot_root: Option<String>,
}

impl PrepareRequest {
    pub fn new(layout: Layout) -> Self {
        Self { layout, cargo_build_jobs: 4, repository_root: None, workspace_root: None, job_id: None, profile: "release".into(), snapshot_root: None }
    }
}

/// Who measured a counter window, and under which epoch. Field names are camelCase in JSON.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Attribution {
    pub scope: String,
    pub epoch: String,
    pub server_identity: Option<u32>,
    pub mode: String,
    pub sampled_at_ms: u64,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub exact: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub job_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub window_started_at_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub window_ended_at_ms: Option<u64>,
}

/// Admitted compile environment. `environment` is what the job receives.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Prepared {
    pub mode: String,
    pub status: String,
    pub environment: BTreeMap<String, String>,
    pub before: Option<Value>,
    pub window_id: Option<String>,
    pub attribution: Attribution,
    pub health: HealthProof,
    pub job_id: Option<String>,
    pub strict_no_fallback: bool,
}

/// Outcome of [`ThinCache::finish`]. `reuse` is set only when counters were
/// measured; an unmeasured job never yields a hit rate.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CacheFinish {
    pub mode: String,
    pub status: ReuseStatus,
    pub health_status: String,
    pub reason: Option<String>,
    pub reuse: Option<CacheReuse>,
    pub delta: Option<Value>,
    pub health: Option<HealthProof>,
    pub attribution: Option<Attribution>,
    pub strict_no_fallback: bool,
    /// Present only when the job's own window was not exact (`reuse`/`delta` then stay unmeasured): the host-wide counter
    /// delta over the job's window, `{ "shared": true, "concurrentClients": n, "delta": {...}, "reason", "windowStartedAtMs",
    /// "windowEndedAtMs" }`. The numbers include every cache client active in the window, so they never stand for this job alone.
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub shared_delta: Option<Value>,
}

/// Result of one stats query.
#[derive(Debug, Clone, PartialEq)]
pub struct Snapshot {
    pub status: String,
    pub stats: Option<Value>,
    pub storage: Option<Value>,
    pub reason: Option<String>,
    pub attribution: Attribution,
}

/// A client-side counter window open for one job.
#[derive(Debug, Clone)]
pub struct ClientWindow {
    pub id: String,
    pub job_id: Option<String>,
    pub exact: bool,
    pub reason: Option<String>,
    pub before: Option<Value>,
    pub started_at_ms: u64,
    /// The most cache clients (this one included) open at once at any time in this window.
    pub peak_clients: u32,
}

impl ThinCache {
    /// Admit one compile job and build its environment.
    /// Errors are strict: a refused admission never falls back to uncached
    /// compilation.
    pub fn prepare(&mut self, request: PrepareRequest) -> Result<Prepared, CacheError> {
        if request.layout.target.is_empty() || request.layout.temp.is_empty() {
            return Err(CacheError::InvalidOption("workspace generation layout is required".into()));
        }
        if !PROFILES.contains(&request.profile.as_str()) {
            return Err(CacheError::InvalidOption("profile must be release, release-iterate or development".into()));
        }
        if request.cargo_build_jobs < 1 {
            return Err(CacheError::InvalidOption("cargoBuildJobs must be a positive integer".into()));
        }
        let mut base: BTreeMap<String, String> = BTreeMap::new();
        base.insert("CARGO_HOME".into(), path_string(&self.config.cargo_home));
        base.insert("CARGO_BUILD_JOBS".into(), request.cargo_build_jobs.to_string());
        if request.profile == "release" {
            // Shipping builds stay fully cacheable. Iteration and development
            // builds follow the manifest's incremental policy.
            base.insert("CARGO_INCREMENTAL".into(), "0".into());
        }
        for key in ["TMPDIR", "TMP", "TEMP"] {
            base.insert(key.into(), request.layout.temp.clone());
        }
        if !self.config.enabled {
            return Err(CacheError::Unavailable(Box::new(crate::thin_cache::BlockedView {
                status: "BLOCKED".into(),
                health_status: DISABLED.into(),
                reason: "sccache-disabled".into(),
                strict_no_fallback: true,
                health: None,
            })));
        }
        let health = self.admit()?;

        let mut environment = base;
        environment.insert("RUSTC_WRAPPER".into(), self.config.tool.clone());
        environment.extend(self.client_environment());
        if self.config.basedirs_enabled {
            let roots = self.trusted_roots(&request);
            environment.insert("SCCACHE_BASEDIRS".into(), roots.join(self.path_list_separator()));
        }

        let now = self.now();
        self.emit(json!({
            "type": "CACHE_ADMISSION",
            "id": request.job_id,
            "status": SERVICE_OK,
            "health": health,
            "admittedAtMs": now,
            "strictNoFallback": true,
        }));
        if let Some(job) = &request.job_id {
            self.active_jobs.push(job.clone());
        }
        let attribution = self.attribution();
        let last_before = self.last_stats.as_ref().map(|s| s.stats.clone());

        if !self.config.client_side_supported {
            return Ok(Prepared {
                mode: "sccache".into(),
                status: SERVICE_OK.into(),
                environment,
                before: last_before,
                window_id: None,
                attribution,
                health,
                job_id: request.job_id,
                strict_no_fallback: true,
            });
        }

        self.window_seq += 1;
        let window_id = format!("window-{}", self.window_seq);
        let exclusive_candidate = self.client_windows.is_empty() && self.last_stats.is_some();
        let mut window =
            ClientWindow { id: window_id.clone(), job_id: request.job_id.clone(), exact: exclusive_candidate, reason: None, before: last_before.clone(), started_at_ms: now, peak_clients: 1 };
        if !self.client_windows.is_empty() {
            window.exact = false;
            window.reason = Some("concurrent-cache-clients".into());
            for active in self.client_windows.values_mut() {
                active.exact = false;
                active.reason = Some("concurrent-cache-clients".into());
            }
        } else if !window.exact {
            window.reason = Some("cache-counter-baseline-unavailable".into());
        }
        self.client_windows.insert(window_id.clone(), window);
        let open = u32::try_from(self.client_windows.len()).unwrap_or(u32::MAX);
        for active in self.client_windows.values_mut() {
            active.peak_clients = active.peak_clients.max(open);
        }
        Ok(Prepared {
            mode: "sccache".into(),
            status: SERVICE_OK.into(),
            environment,
            before: last_before,
            window_id: Some(window_id),
            attribution,
            health,
            job_id: request.job_id,
            strict_no_fallback: true,
        })
    }

    /// Finish a job and measure its cache reuse. Removes the
    /// job from the active set. Never cancels anything.
    pub fn finish(&mut self, prepared: &Prepared) -> CacheFinish {
        if let Some(job) = &prepared.job_id {
            if let Some(index) = self.active_jobs.iter().position(|j| j == job) {
                self.active_jobs.remove(index);
            }
        }
        if self.config.client_side_supported {
            return self.finish_client_window(prepared);
        }
        let sample = self.snapshot(None);
        if sample.status != SERVICE_OK {
            return CacheFinish {
                mode: "sccache".into(),
                status: ReuseStatus::NotMeasured,
                health_status: DEGRADED.into(),
                reason: sample.reason.clone(),
                reuse: Some(classify_cache_reuse(None)),
                delta: None,
                health: Some(prepared.health.clone()),
                attribution: Some(sample.attribution.clone()),
                strict_no_fallback: true,
                shared_delta: None,
            };
        }
        let stats = sample.stats.clone().unwrap_or(json!({}));
        let measured = stats_delta(prepared.before.as_ref(), &stats).unwrap_or(json!({}));
        let merged = merge_window(&sample.attribution, prepared.attribution.sampled_at_ms, sample.attribution.sampled_at_ms);
        if contains_negative(&measured, "") {
            return CacheFinish {
                mode: "sccache".into(),
                status: ReuseStatus::NotMeasured,
                health_status: DEGRADED.into(),
                reason: Some("sccache-counter-reset".into()),
                reuse: Some(classify_cache_reuse(None)),
                delta: None,
                health: Some(prepared.health.clone()),
                attribution: Some(merged),
                strict_no_fallback: true,
                shared_delta: None,
            };
        }
        let reuse = classify_cache_reuse(Some(&measured));
        CacheFinish {
            mode: "sccache".into(),
            status: reuse.status,
            health_status: SERVICE_OK.into(),
            reason: None,
            reuse: Some(reuse),
            delta: Some(measured),
            health: Some(prepared.health.clone()),
            attribution: Some(merged),
            strict_no_fallback: true,
            shared_delta: None,
        }
    }

    fn finish_client_window(&mut self, prepared: &Prepared) -> CacheFinish {
        let Some(window_id) = prepared.window_id.clone() else {
            return not_measured_missing_window(prepared);
        };
        let Some(window) = self.client_windows.get(&window_id).cloned() else {
            return not_measured_missing_window(prepared);
        };
        // A window that is not exact is still sampled when it has a baseline: the host-wide delta is recorded as `shared_delta`.
        let should_sample = window.exact || self.client_windows.len() == 1 || window.before.is_some();
        let sample = if should_sample { Some(self.snapshot(Some(self.config.timeout_ms.min(1_000)))) } else { None };
        self.client_windows.remove(&window_id);
        let ended = sample.as_ref().map(|s| s.attribution.sampled_at_ms).unwrap_or_else(|| self.now());
        let base = sample.as_ref().map(|s| s.attribution.clone()).unwrap_or_else(|| prepared.attribution.clone());
        let attribution = Attribution {
            scope: if window.exact { "broker-exclusive-client-window".into() } else { "client-side-counters-unattributable".into() },
            exact: Some(window.exact),
            job_id: window.job_id.clone(),
            window_started_at_ms: Some(window.started_at_ms),
            window_ended_at_ms: Some(ended),
            ..base
        };
        let degraded_sample = sample.as_ref().is_some_and(|s| s.status == DEGRADED);
        if !window.exact {
            let reason = window.reason.clone().unwrap_or_else(|| "client-side-counters-unattributable".into());
            let shared_delta = sample.as_ref().filter(|s| s.status == SERVICE_OK).and_then(|s| shared_delta_record(&window, s.stats.as_ref(), ended, &reason));
            return CacheFinish {
                mode: "sccache".into(),
                status: ReuseStatus::NotMeasured,
                health_status: if degraded_sample { DEGRADED.into() } else { SERVICE_OK.into() },
                reason: Some(reason),
                reuse: Some(classify_cache_reuse(None)),
                delta: None,
                health: Some(prepared.health.clone()),
                attribution: Some(attribution),
                strict_no_fallback: true,
                shared_delta,
            };
        }
        let sample = match sample {
            Some(s) if s.status == SERVICE_OK => s,
            other => {
                let reason = other.and_then(|s| s.reason).unwrap_or_else(|| "sccache-stats-unavailable".into());
                return CacheFinish {
                    mode: "sccache".into(),
                    status: ReuseStatus::NotMeasured,
                    health_status: DEGRADED.into(),
                    reason: Some(reason),
                    reuse: Some(classify_cache_reuse(None)),
                    delta: None,
                    health: Some(prepared.health.clone()),
                    attribution: Some(attribution),
                    strict_no_fallback: true,
                    shared_delta: None,
                };
            }
        };
        let stats = sample.stats.clone().unwrap_or(json!({}));
        let measured = stats_delta(window.before.as_ref(), &stats).unwrap_or(json!({}));
        if contains_negative(&measured, "") {
            return CacheFinish {
                mode: "sccache".into(),
                status: ReuseStatus::NotMeasured,
                health_status: DEGRADED.into(),
                reason: Some("sccache-counter-reset".into()),
                reuse: Some(classify_cache_reuse(None)),
                delta: None,
                health: Some(prepared.health.clone()),
                attribution: Some(attribution),
                strict_no_fallback: true,
                shared_delta: None,
            };
        }
        let reuse = classify_cache_reuse(Some(&measured));
        CacheFinish {
            mode: "sccache".into(),
            status: reuse.status,
            health_status: SERVICE_OK.into(),
            reason: None,
            reuse: Some(reuse),
            delta: Some(measured),
            health: Some(prepared.health.clone()),
            attribution: Some(attribution),
            strict_no_fallback: true,
            shared_delta: None,
        }
    }

    /// Query the gateway's stats and verify storage identity.
    /// Failure is a typed telemetry state, not a health decision.
    pub fn snapshot(&mut self, timeout_ms: Option<u64>) -> Snapshot {
        let timeout = timeout_ms.unwrap_or(self.config.timeout_ms);
        if !self.config.enabled {
            return Snapshot { status: DISABLED.into(), stats: None, storage: None, reason: None, attribution: self.attribution() };
        }
        if !self.child_alive() {
            return Snapshot { status: DEGRADED.into(), stats: None, storage: None, reason: Some("sccache-gateway-not-owned".into()), attribution: self.attribution() };
        }
        self.last_stats_attempted_at = self.now();
        match self.sample_stats(timeout) {
            Ok(sample) => Snapshot { status: SERVICE_OK.into(), stats: Some(sample.stats), storage: Some(sample.storage), reason: None, attribution: self.attribution() },
            Err(error) => Snapshot { status: DEGRADED.into(), stats: None, storage: None, reason: Some(cache_failure_reason(&error)), attribution: self.attribution() },
        }
    }

    /// One stats RPC plus storage identity checks. Updates the last good sample.
    pub(crate) fn sample_stats(&mut self, timeout_ms: u64) -> Result<crate::thin_cache::StatsSample, ProbeError> {
        let timeout = timeout_ms.min(self.config.timeout_ms).max(1);
        let mut env = self.config.inherited_env.clone();
        env.extend(self.client_environment());
        let tool = self.config.tool.clone();
        let raw = self.deps.probe.stats(&tool, &env, timeout)?;
        if !self.child_alive() {
            return Err(ProbeError::new(Some("RK_SCCACHE_GATEWAY_EXITED"), "sccache gateway exited during stats collection"));
        }
        let parsed: Value = serde_json::from_str(&raw).map_err(|e| ProbeError::new(None, e.to_string()))?;
        let expected = comparable_path(&path_string(&self.config.compiler_cache), self.is_windows());
        let cache_location = parsed.get("cache_location").and_then(Value::as_str).map(str::to_string);
        let location = comparable_path(local_disk_path(cache_location.as_deref()).unwrap_or(""), self.is_windows());
        if location.is_empty() || location != expected {
            return Err(ProbeError::new(Some("RK_SCCACHE_STORAGE_MISMATCH"), format!("sccache storage path mismatch: {}", cache_location.unwrap_or_else(|| "missing".into()))));
        }
        let max_size = parsed.get("max_cache_size").and_then(Value::as_u64);
        if max_size != Some(self.config.max_size_bytes) {
            return Err(ProbeError::new(Some("RK_SCCACHE_STORAGE_MISMATCH"), format!("sccache storage size mismatch: {}", display_or_missing(parsed.get("max_cache_size")))));
        }
        let version = parsed.get("version").and_then(Value::as_str).map(str::to_string);
        if version.as_deref() != Some(self.config.expected_version.as_str()) {
            return Err(ProbeError::new(Some("RK_SCCACHE_STORAGE_MISMATCH"), format!("sccache storage version mismatch: {}", version.unwrap_or_else(|| "missing".into()))));
        }
        let storage = json!({
            "location": parsed.get("cache_location").cloned().unwrap_or(Value::Null),
            "cacheSizeBytes": parsed.get("cache_size").cloned().unwrap_or(Value::Null),
            "maxSizeBytes": max_size,
            "version": version,
            "configuredRwMode": "READ_WRITE",
        });
        let stats = numbers(&parsed.get("stats").cloned().unwrap_or(json!({}))).unwrap_or(json!({}));
        let sample = crate::thin_cache::StatsSample { stats, storage, sampled_at_ms: self.now() };
        self.last_stats = Some(sample.clone());
        Ok(sample)
    }

    pub(crate) fn attribution(&self) -> Attribution {
        Attribution {
            scope: if self.config.client_side_supported { "client-side-counters-unattributable".into() } else { "shared-cumulative-root-window".into() },
            epoch: self.epoch.clone(),
            server_identity: self.child.as_ref().map(|c| c.gateway_pid()),
            mode: if self.config.client_side_supported { "client-side" } else { "server" }.into(),
            sampled_at_ms: self.now(),
            exact: None,
            job_id: None,
            window_started_at_ms: None,
            window_ended_at_ms: None,
        }
    }

    fn trusted_roots(&self, request: &PrepareRequest) -> Vec<String> {
        compute_trusted_roots(request, self.config.basedirs.as_deref(), self.is_windows())
    }

    fn path_list_separator(&self) -> &'static str {
        if self.is_windows() {
            ";"
        } else {
            ":"
        }
    }
}

/// The `SCCACHE_BASEDIRS` entries for one job: repository root, workspace root, layout root, the job's snapshot directory, then the
/// configured `sccache.basedirs`; empty entries and (on Windows, case-insensitive) duplicates dropped, order kept.
pub(crate) fn compute_trusted_roots(request: &PrepareRequest, configured: Option<&[String]>, windows: bool) -> Vec<String> {
    let mut candidates: Vec<String> = Vec::new();
    candidates.extend(request.repository_root.clone());
    candidates.extend(request.workspace_root.clone());
    candidates.extend(request.layout.root.clone());
    candidates.extend(request.snapshot_root.clone());
    candidates.extend(configured.map(<[String]>::to_vec).unwrap_or_default());
    let mut seen = std::collections::BTreeSet::new();
    candidates.into_iter().map(|v| if windows { plain_windows_path(&v) } else { v }).filter(|v| !v.is_empty()).filter(|v| seen.insert(if windows { v.to_lowercase() } else { v.clone() })).collect()
}

/// A canonicalised Windows path carries a `\\?\` prefix that never appears in the paths rustc is given; drop it (`\\?\UNC\h\s` becomes `\\h\s`).
fn plain_windows_path(value: &str) -> String {
    if let Some(rest) = value.strip_prefix(r"\\?\UNC\") {
        format!(r"\\{rest}")
    } else if let Some(rest) = value.strip_prefix(r"\\?\") {
        rest.to_owned()
    } else {
        value.to_owned()
    }
}

/// The record of a host-wide counter delta for a window that was not exact. `None` when it cannot mean anything: no baseline, a
/// counter reset (negative leaf), or a window cut by a gateway recovery.
pub(crate) fn shared_delta_record(window: &ClientWindow, after: Option<&Value>, ended_at_ms: u64, reason: &str) -> Option<Value> {
    if reason.contains("recovery") {
        return None;
    }
    let before = window.before.as_ref()?;
    let delta = stats_delta(Some(before), after?)?;
    if contains_negative(&delta, "") {
        return None;
    }
    Some(json!({
        "shared": true,
        "concurrentClients": window.peak_clients.saturating_sub(1),
        "peakClients": window.peak_clients,
        "reason": reason,
        "delta": delta,
        "windowStartedAtMs": window.started_at_ms,
        "windowEndedAtMs": ended_at_ms,
    }))
}

fn not_measured_missing_window(prepared: &Prepared) -> CacheFinish {
    CacheFinish {
        mode: "sccache".into(),
        status: ReuseStatus::NotMeasured,
        health_status: DEGRADED.into(),
        reason: Some("cache-attribution-window-missing".into()),
        reuse: Some(classify_cache_reuse(None)),
        delta: None,
        health: Some(prepared.health.clone()),
        attribution: Some(prepared.attribution.clone()),
        strict_no_fallback: true,
        shared_delta: None,
    }
}

fn merge_window(base: &Attribution, started: u64, ended: u64) -> Attribution {
    Attribution { window_started_at_ms: Some(started), window_ended_at_ms: Some(ended), ..base.clone() }
}

/// A stable, typed reason for failed stats queries.
pub(crate) fn cache_failure_reason(error: &ProbeError) -> String {
    if error.code.as_deref() == Some("ERR_CHILD_PROCESS_STDIO_MAXBUFFER") {
        return "sccache-stats-too-large".into();
    }
    let cause = error.cause();
    let detail = if error.message != cause { collapse(&error.message, 1_024) } else { String::new() };
    if detail.is_empty() {
        format!("sccache-stats-unavailable:{cause}")
    } else {
        format!("sccache-stats-unavailable:{cause}:{detail}")
    }
}

fn collapse(value: &str, limit: usize) -> String {
    let joined = value.split_whitespace().collect::<Vec<_>>().join(" ");
    joined.chars().take(limit).collect()
}

fn display_or_missing(value: Option<&Value>) -> String {
    match value {
        None | Some(Value::Null) => "missing".into(),
        Some(Value::String(s)) => s.clone(),
        Some(other) => other.to_string(),
    }
}

/// Extract `X` from `Local disk: "X"`.
fn local_disk_path(value: Option<&str>) -> Option<&str> {
    let rest = value?.strip_prefix("Local disk:")?.trim_start();
    let inner = rest.strip_prefix('"')?.strip_suffix('"')?;
    if inner.is_empty() || inner.contains('"') {
        return None;
    }
    Some(inner)
}

/// Normalise a path for identity comparison.
fn comparable_path(value: &str, windows: bool) -> String {
    let mut out = String::new();
    let mut last_sep = false;
    for ch in value.chars() {
        if ch == '/' || ch == '\\' {
            if !last_sep {
                out.push('/');
            }
            last_sep = true;
        } else {
            out.push(ch);
            last_sep = false;
        }
    }
    let trimmed = out.trim_end_matches('/').to_string();
    if windows {
        trimmed.to_lowercase()
    } else {
        trimmed
    }
}

/// Keep only numeric leaves. Arrays and strings are dropped.
pub(crate) fn numbers(value: &Value) -> Option<Value> {
    match value {
        Value::Number(_) => Some(value.clone()),
        Value::Object(map) => Some(Value::Object(map.iter().filter_map(|(k, v)| numbers(v).map(|s| (k.clone(), s))).collect())),
        _ => None,
    }
}

/// Numeric delta `after - before` through nested objects.
/// Returns `None` for non-numeric, non-object input. Empty nested objects are
/// omitted.
pub fn stats_delta(before: Option<&Value>, after: &Value) -> Option<Value> {
    match after {
        Value::Number(a) => {
            // A non-number prior counts as zero.
            let prior = before.filter(|b| b.is_number());
            let integer_prior = match prior {
                None => Some(0),
                Some(p) => p.as_i64(),
            };
            match (a.as_i64(), integer_prior) {
                (Some(ai), Some(bi)) => Some(json!(ai - bi)),
                _ => {
                    let af = a.as_f64()?;
                    let bf = prior.and_then(Value::as_f64).unwrap_or(0.0);
                    Some(json!(af - bf))
                }
            }
        }
        Value::Object(map) => {
            let mut output = serde_json::Map::new();
            for (key, value) in map {
                if let Some(selected) = stats_delta(before.and_then(|b| b.get(key)), value) {
                    let keep = match &selected {
                        Value::Object(inner) => !inner.is_empty(),
                        _ => true,
                    };
                    if keep {
                        output.insert(key.clone(), selected);
                    }
                }
            }
            Some(Value::Object(output))
        }
        _ => None,
    }
}

/// True if any numeric leaf is negative, except fields named `nanos`.
pub(crate) fn contains_negative(value: &Value, key: &str) -> bool {
    match value {
        Value::Number(n) => key != "nanos" && n.as_f64().is_some_and(|x| x < 0.0),
        Value::Object(map) => map.iter().any(|(k, v)| contains_negative(v, k)),
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn request() -> PrepareRequest {
        let mut request = PrepareRequest::new(Layout { target: "t".into(), temp: "tmp".into(), root: Some(r"D:\gate\ws\root".into()) });
        request.repository_root = Some(r"D:\repo".into());
        request.workspace_root = Some(r"D:\repo".into());
        request
    }

    fn window(before: Option<Value>, peak_clients: u32) -> ClientWindow {
        ClientWindow { id: "window-1".into(), job_id: Some("job".into()), exact: false, reason: Some("concurrent-cache-clients".into()), before, started_at_ms: 10, peak_clients }
    }

    #[test]
    fn trusted_roots_include_the_snapshot_directory_and_dedupe() {
        let mut request = request();
        request.snapshot_root = Some(r"\\?\D:\gate\snapshots\0123456789abcdef".into());
        let configured = vec![r"d:\REPO".to_string(), r"E:\extra".to_string()];
        let roots = compute_trusted_roots(&request, Some(&configured), true);
        assert_eq!(roots, [r"D:\repo", r"D:\gate\ws\root", r"D:\gate\snapshots\0123456789abcdef", r"E:\extra"]);
    }

    #[test]
    fn trusted_roots_without_a_snapshot_keep_the_previous_set() {
        let roots = compute_trusted_roots(&request(), None, true);
        assert_eq!(roots, [r"D:\repo", r"D:\gate\ws\root"]);
        let mut unix = PrepareRequest::new(Layout { target: "t".into(), temp: "tmp".into(), root: None });
        unix.snapshot_root = Some("/gate/snapshots/k".into());
        assert_eq!(compute_trusted_roots(&unix, None, false), ["/gate/snapshots/k"]);
    }

    #[test]
    fn plain_windows_path_strips_only_the_verbatim_prefix() {
        assert_eq!(plain_windows_path(r"\\?\D:\a"), r"D:\a");
        assert_eq!(plain_windows_path(r"\\?\UNC\host\share\a"), r"\\host\share\a");
        assert_eq!(plain_windows_path(r"D:\a"), r"D:\a");
    }

    #[test]
    fn shared_delta_records_host_wide_numbers_with_the_client_count() {
        let before = json!({ "requests_executed": 10, "cache_hits": { "counts": { "Rust": 1 } } });
        let after = json!({ "requests_executed": 25, "cache_hits": { "counts": { "Rust": 4 } } });
        let record = shared_delta_record(&window(Some(before), 3), Some(&after), 99, "concurrent-cache-clients").expect("record");
        assert_eq!(record["shared"], json!(true));
        assert_eq!(record["concurrentClients"], json!(2));
        assert_eq!(record["delta"]["requests_executed"], json!(15));
        assert_eq!(record["delta"]["cache_hits"]["counts"]["Rust"], json!(3));
        assert_eq!(record["windowEndedAtMs"], json!(99));
    }

    #[test]
    fn shared_delta_is_dropped_without_a_baseline_after_a_reset_or_a_recovery() {
        let after = json!({ "requests_executed": 5 });
        assert!(shared_delta_record(&window(None, 2), Some(&after), 1, "concurrent-cache-clients").is_none());
        let before = json!({ "requests_executed": 50 });
        assert!(shared_delta_record(&window(Some(before.clone()), 2), Some(&after), 1, "concurrent-cache-clients").is_none());
        assert!(shared_delta_record(&window(Some(json!({ "requests_executed": 1 })), 2), Some(&after), 1, "sccache-gateway-recovery").is_none());
        assert!(shared_delta_record(&window(Some(before), 2), None, 1, "concurrent-cache-clients").is_none());
    }
}
