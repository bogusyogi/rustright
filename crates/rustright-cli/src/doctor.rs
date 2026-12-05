//! `rustright doctor`: a short, read-only health report that needs no working build (issue #38).
//!
//! It reports whether the broker answers and its READY phase, the runtime path and version, the entries in
//! `agent-bin`, and the data-root free space, as text or with `--json`. Nothing is written and no job is
//! submitted. The broker probe is the same `STATUS runtime-health-probe` the installer uses.
//!
//! It also scans the registered repositories (`buildRules.primaryCheckoutRoots` of the host config, plus any
//! `--scan-root DIR`) for stray build output: a `target`, a `.cache/cargo-target` or rust-analyzer's own
//! target inside a repository (`crate::stray`). `--no-scan` skips that scan.
//!
//! Exit status: 0 when the broker answered READY, 1 when it did not (the report is still printed), 125 for a
//! usage error. Stray output is reported but does not change the exit status: it is a finding, not an outage.
//! The dependency and profile reports the issue also names are separate commands (`crate::deps_report`).
//!
//! Roots (RA-18, GB-63, L0-04, L8-06): the roots this client *requests* (its environment and defaults, resolved once through
//! `managed_roots`) are reported apart from the roots the broker's own host config *declares* (`broker.externalRoot`,
//! `controlRoot`, `stateFile`, `receiptsDir`, the endpoint and the registered tools). A request that disagrees with the
//! declaration, a broker that answers while no host config is readable at the requested control root, an unreadable host
//! config and a registered tool that is not on disk are typed findings ([`RootFinding`]), and any finding makes the host not
//! healthy: a health answer for a broker is never read as a statement about storage the client merely asked for. The answering
//! broker's own roots are a fourth, separate statement: its `STATUS runtime-health-probe` reply carries `roots` (schema
//! `rustright.answering-roots.v1`: data root, control root, state file, receipts directory, endpoint), read from the configuration
//! that broker was started from. Doctor reports them as `answeringBroker.roots` (`rootsOnWire: true`), compares them with the
//! client's request, and measures free space on the data root the broker names. A broker that predates the field reports none
//! (`rootsOnWire: false`). The probe does not carry the path of the executable the broker runs, so none is reported.

use crate::client;
use crate::runtime;
use crate::stray::{self, StrayReport};
use rustright_config::host_sizing::{compiler_cache_host_clamp, gc_free_floor_for, target_cache_host_clamp};
use rustright_config::managed_roots::{resolve_managed_roots, ManagedRoots, RootOptions};
use rustright_config::paths::{normalize, Platform};
use rustright_config::BuildBudget;
use rustright_process::volume_space;
use serde_json::{json, Value};
use std::io::Write;
use std::path::Path;

/// The probe id the broker answers with its phase.
pub const PROBE_ID: &str = "runtime-health-probe";
const USAGE: &str = "rustright: usage: rustright doctor [--json] [--no-scan] [--scan-root DIR]...";
const GIB: f64 = 1024.0 * 1024.0 * 1024.0;

/// What the broker probe found.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BrokerFact {
    pub endpoint: Option<String>,
    pub reachable: bool,
    /// The probe's `state`: `READY`, `ACTIVATION_PENDING`, or whatever the broker said.
    pub phase: Option<String>,
    pub error: Option<String>,
    /// Whether the broker refuses new root jobs; `None` when it did not answer.
    pub admission_paused: Option<bool>,
    pub admission_reason: Option<String>,
    /// The broker's `HANDSHAKE.capabilities` (`journal-v1`, optional cross-target tooling);
    /// empty when it did not answer. Gate admission does not query capabilities.
    pub capabilities: Vec<String>,
}

/// Everything the report prints, gathered before rendering so rendering is pure.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Facts {
    pub client_version: String,
    pub broker: BrokerFact,
    pub runtime_path: String,
    pub runtime_binary_present: bool,
    pub runtime_version: Option<String>,
    pub runtime_error: Option<String>,
    pub agent_bin_path: String,
    pub agent_bin: Result<Vec<String>, String>,
    /// The root the free space was measured on: the answering broker's own data root when it reported one, else the root its host
    /// config declares when that was readable, else the client-requested root (see `data_root_source`).
    pub data_root: String,
    /// `answering-broker`, `broker-config` or `client-requested`.
    pub data_root_source: &'static str,
    /// The client and broker digests of the runtime manifest this probe authenticated with: what the client *expects* of the
    /// answering broker, not what it answered.
    pub runtime_client_digest: Option<String>,
    pub runtime_broker_digest: Option<String>,
    /// Requested versus declared roots, and the findings that follow from them (identity findings are appended here too).
    pub roots: RootsFact,
    /// The runtime identity the broker wrote in its HANDSHAKE; `None` when no broker answered (or its reply carried none).
    pub answering_handshake: Option<WireIdentity>,
    /// The `runtime` of the STATUS probe reply, when it carried one.
    pub answering_status: Option<WireIdentity>,
    /// The roots the answering broker reported in its STATUS probe reply; `None` when none answered or its reply carried none.
    pub answering_roots: Option<AnsweringRoots>,
    /// `(free_bytes, total_bytes)`.
    pub space: Result<(u64, u64), String>,
    /// Stray build output in the registered repositories (`roots` empty when nothing was scanned).
    pub stray: StrayReport,
    /// The effective storage caps and the build budget, or why the host config could not give them.
    pub caps: Result<CapsFact, String>,
}

/// One effective cap: what the broker enforces and where the number came from. `source` is `operator` (the
/// config sets it to something other than the host's or the default), `host` (the volume's clamp), `default`, or
/// `none` when nothing is configured and `bytes` is `None`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CapFact {
    pub key: &'static str,
    pub bytes: Option<u64>,
    pub source: &'static str,
}

/// The `buildBudget` block as configured, each part with its source.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BudgetFact {
    pub budget: BuildBudget,
    /// `operator`, `host` or `default`, in [`BuildBudget::parts`] order.
    pub sources: [&'static str; 6],
}

/// The storage half of the report. `budget` is `None` when the config has no `buildBudget` block.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CapsFact {
    pub caps: Vec<CapFact>,
    pub budget: Option<BudgetFact>,
}

/// What `doctor` was asked to do beyond the default report.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DoctorArgs {
    pub json: bool,
    pub no_scan: bool,
    /// Extra roots to scan for stray output, beside the host config's `buildRules.primaryCheckoutRoots`.
    pub scan_roots: Vec<String>,
}

/// The finding codes `doctor` raises about roots and tools. Typed so a caller never reads a prose line as a green result.
pub const ROOT_CONFLICT: &str = "RK_ROOT_CONFLICT";
pub const HOST_CONFIG_MISSING: &str = "RK_HOST_CONFIG_MISSING";
pub const HOST_CONFIG_INVALID: &str = "RK_HOST_CONFIG_INVALID";
pub const TOOL_MISSING: &str = "RK_TOOL_MISSING";
/// The answering broker's runtime identity is not the one this client expects, or its STATUS and HANDSHAKE disagree.
pub const RUNTIME_IDENTITY_MISMATCH: &str = "RK_RUNTIME_IDENTITY_MISMATCH";

/// What doctor says when the answering broker's STATUS probe carried no `roots`: its `HANDSHAKE.runtime` (and `STATUS.runtime`) are a runtime identity
/// (schema, version, client digest, broker digest) and `HANDSHAKE.capabilities`, and no root can then be attributed to the answering broker from
/// the wire; roots are the client's request and the host config's declaration only.
pub const WIRE_CARRIES_NO_ROOTS: &str =
    "the broker's HANDSHAKE and STATUS carry a runtime identity and capabilities, not roots (it predates the STATUS `roots` reply); roots shown are the client's request and the host config's declaration";

/// What doctor says when the answering broker reported its own roots.
pub const ANSWERING_ROOTS_NOTE: &str =
    "the answering broker's own roots, from its STATUS probe (read from the configuration it was started from); the roots the client requested are reported apart under roots.requestedByClient";

/// What doctor says about the broker's executable: the probe does not carry it.
pub const BINARY_PATH_NOT_ON_WIRE: &str = "the broker's STATUS probe does not carry the path of the executable it runs, so none is reported";

/// The schema of the `roots` object a broker's STATUS probe reply carries.
pub const ANSWERING_ROOTS_SCHEMA: &str = "rustright.answering-roots.v1";

/// The roots the answering broker reports in its STATUS probe reply: read from the configuration it was started from, never from the client's
/// environment or request. A value the broker does not hold is `None`: `control_root` is `None` when its configuration names none (the data root
/// then also holds the control files).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AnsweringRoots {
    pub data_root: String,
    pub control_root: Option<String>,
    pub state_file: Option<String>,
    pub receipts_dir: Option<String>,
    pub endpoint: Option<String>,
    pub runtime_version: Option<String>,
}

impl AnsweringRoots {
    /// The roots in a STATUS reply's `roots` value, or `None` when the key is absent, is not an object of [`ANSWERING_ROOTS_SCHEMA`], or names no data root.
    pub fn from_value(value: Option<&Value>) -> Option<Self> {
        let object = value?.as_object()?;
        if object.get("schema").and_then(Value::as_str) != Some(ANSWERING_ROOTS_SCHEMA) {
            return None;
        }
        let text = |key: &str| object.get(key).and_then(Value::as_str).map(str::to_owned);
        Some(Self {
            data_root: text("dataRoot")?,
            control_root: text("controlRoot"),
            state_file: text("stateFile"),
            receipts_dir: text("receiptsDir"),
            endpoint: text("endpoint"),
            runtime_version: text("runtimeVersion"),
        })
    }

    fn to_json(&self) -> Value {
        json!({
            "schema": ANSWERING_ROOTS_SCHEMA,
            "dataRoot": self.data_root,
            "controlRoot": self.control_root,
            "stateFile": self.state_file,
            "receiptsDir": self.receipts_dir,
            "endpoint": self.endpoint,
            "runtimeVersion": self.runtime_version,
        })
    }
}

/// What the client requested against what the answering broker reports: a data root, a control root or an endpoint that differ is a typed finding.
pub fn answering_findings(platform: Platform, requested: &RequestedRoots, answering: &AnsweringRoots) -> Vec<RootFinding> {
    let conflict = |what: &str, asked: &str, answered: &str| RootFinding { code: ROOT_CONFLICT, message: format!("the client requests {what} {asked}, but the answering broker reports {answered}") };
    let mut findings = Vec::new();
    if !same_path(platform, &requested.data_root, &answering.data_root) {
        findings.push(conflict("data root", &requested.data_root, &answering.data_root));
    }
    if let Some(control) = &answering.control_root {
        if !same_path(platform, &requested.control_root, control) {
            findings.push(conflict("control root", &requested.control_root, control));
        }
    }
    if let (Some(dialed), Some(answered)) = (requested.endpoint.as_deref(), answering.endpoint.as_deref()) {
        let dialed = dialed.strip_prefix("unix:").unwrap_or(dialed);
        if !same_path(platform, dialed, answered) {
            findings.push(conflict("endpoint", dialed, answered));
        }
    }
    findings
}

/// A runtime identity as the broker wrote it on the wire.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WireIdentity {
    pub schema: String,
    pub version: String,
    pub client_digest: String,
    pub broker_digest: String,
}

impl WireIdentity {
    /// The identity in a `runtime` object, or `None` when the key is absent or not an object with the three identity strings.
    pub fn from_value(value: Option<&Value>) -> Option<Self> {
        let object = value?.as_object()?;
        let text = |key: &str| object.get(key).and_then(Value::as_str).map(str::to_owned);
        Some(Self { schema: text("schema").unwrap_or_default(), version: text("version")?, client_digest: text("clientDigest")?, broker_digest: text("brokerDigest")? })
    }

    fn same_runtime(&self, other: &Self) -> bool {
        (&self.version, &self.client_digest, &self.broker_digest) == (&other.version, &other.client_digest, &other.broker_digest)
    }

    fn to_json(&self) -> Value {
        json!({ "schema": self.schema, "version": self.version, "clientDigest": self.client_digest, "brokerDigest": self.broker_digest })
    }
}

/// Compares the identity this client expects (its runtime manifest) with what the broker wrote in its HANDSHAKE and in the STATUS
/// probe reply. A broker that answered without an identity, a different identity, or two different identities is a typed finding:
/// the by-id STATUS path tolerates a journaled runtime change, so a bare "reachable" does not mean "the runtime this client holds".
pub fn identity_findings(expected: Option<&WireIdentity>, handshake: Option<&WireIdentity>, status: Option<&WireIdentity>) -> Vec<RootFinding> {
    let mut findings = Vec::new();
    let finding = |message: String| RootFinding { code: RUNTIME_IDENTITY_MISMATCH, message };
    let Some(handshake) = handshake else {
        findings.push(finding("the broker answered without a HANDSHAKE runtime identity".to_owned()));
        return findings;
    };
    if let Some(expected) = expected {
        if !expected.same_runtime(handshake) {
            findings.push(finding(format!(
                "the answering broker's HANDSHAKE runtime (version {}, client {}, broker {}) is not the runtime this client expects (version {}, client {}, broker {})",
                handshake.version, handshake.client_digest, handshake.broker_digest, expected.version, expected.client_digest, expected.broker_digest
            )));
        }
    }
    if let Some(status) = status {
        if !status.same_runtime(handshake) {
            findings.push(finding(format!("the broker's STATUS runtime (version {}) differs from its HANDSHAKE runtime (version {})", status.version, handshake.version)));
        }
    }
    findings
}

/// One reason the roots or tools cannot be called healthy.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RootFinding {
    pub code: &'static str,
    pub message: String,
}

/// What this client asks for, resolved once from its environment and defaults. Never evidence about the answering broker.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RequestedRoots {
    pub control_root: String,
    pub data_root: String,
    pub config_path: String,
    /// The endpoint the client would dial; `None` when discovery found none.
    pub endpoint: Option<String>,
}

/// One tool the host config registers, and whether its file is on disk.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DeclaredTool {
    pub id: String,
    pub path: String,
    pub present: bool,
}

/// The locations the broker's validated host config declares (`config.json`, read through `load_broker_config`).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DeclaredRoots {
    /// `broker.externalRoot.path`.
    pub data_root: String,
    /// `broker.controlRoot` when the config sets it; `None` means the control root is the data root.
    pub control_root: Option<String>,
    pub state_file: String,
    pub receipts_dir: String,
    pub state_file_present: bool,
    pub receipts_dir_present: bool,
    /// `unixSocket` on Unix, `windowsPipe` on Windows.
    pub endpoint: Option<String>,
    pub tools: Vec<DeclaredTool>,
}

/// The host config read at the requested control root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum DeclaredState {
    /// No file at the requested config path: nothing was declared there.
    Absent,
    /// The file exists and the broker's own validation refused it (the reason).
    Invalid(String),
    Present(DeclaredRoots),
}

/// Requested roots, declared roots and what follows from comparing them.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RootsFact {
    pub requested: RequestedRoots,
    pub declared: DeclaredState,
    pub findings: Vec<RootFinding>,
}

/// Whether two paths name the same place: equal once normalised (case-insensitively on Windows), or the same real
/// directory when both exist (an operator alias onto another volume).
fn same_path(platform: Platform, left: &str, right: &str) -> bool {
    let (left_norm, right_norm) = (normalize(platform, left), normalize(platform, right));
    let equal = if platform.is_windows() { left_norm.eq_ignore_ascii_case(&right_norm) } else { left_norm == right_norm };
    equal || matches!((std::fs::canonicalize(left), std::fs::canonicalize(right)), (Ok(a), Ok(b)) if a == b)
}

/// Reads the host config at `config_path` and returns what it declares, or why it declares nothing.
pub fn declared_roots(config_path: &str, platform: Platform) -> DeclaredState {
    if !Path::new(config_path).exists() {
        return DeclaredState::Absent;
    }
    match rustright_config::config::load_broker_config(Path::new(config_path)) {
        Err(error) => DeclaredState::Invalid(error.message),
        Ok(config) => {
            let endpoint = if platform.is_windows() { config.windows_pipe.clone() } else { config.unix_socket.clone() };
            // Where the broker writes receipts (the state's own path under the data root), not `broker.receiptsDir`, which nothing writes to (audit F07).
            let receipts_dir = rustright_state::receipts_dir(Path::new(&config.broker.external_root.path)).to_string_lossy().into_owned();
            DeclaredState::Present(DeclaredRoots {
                data_root: config.broker.external_root.path.clone(),
                control_root: config.broker.control_root.clone(),
                state_file_present: Path::new(&config.broker.state_file).exists(),
                receipts_dir_present: Path::new(&receipts_dir).exists(),
                state_file: config.broker.state_file.clone(),
                receipts_dir,
                endpoint,
                tools: config.tools.iter().map(|tool| DeclaredTool { id: tool.id.clone(), path: tool.path.clone(), present: Path::new(&tool.path).is_file() }).collect(),
            })
        }
    }
}

/// Compares the roots `requested` (already resolved once by the caller) with the host config at its `config_path`.
/// `endpoint` is the one the client would dial; `broker_answered` is `Some(true)` when a probe was answered, `Some(false)`
/// when it was not and `None` when no probe was made (the storage CLI).
pub fn roots_report(platform: Platform, requested: &ManagedRoots, endpoint: Option<&str>, broker_answered: Option<bool>) -> RootsFact {
    let asked =
        RequestedRoots { control_root: requested.control_root.clone(), data_root: requested.data_root.clone(), config_path: requested.config_path.clone(), endpoint: endpoint.map(str::to_owned) };
    let declared = declared_roots(&asked.config_path, platform);
    let mut findings = Vec::new();
    let conflict =
        |what: &str, asked: &str, declared: &str| RootFinding { code: ROOT_CONFLICT, message: format!("the client requests {what} {asked}, but the broker's host config declares {declared}") };
    match &declared {
        DeclaredState::Absent => {
            if broker_answered == Some(true) {
                findings.push(RootFinding {
                    code: HOST_CONFIG_MISSING,
                    message: format!("a broker answered, but no host config exists at the requested {}; the requested roots do not describe the answering broker", asked.config_path),
                });
            }
        }
        DeclaredState::Invalid(reason) => findings.push(RootFinding { code: HOST_CONFIG_INVALID, message: format!("host config {} is not usable: {reason}", asked.config_path) }),
        DeclaredState::Present(roots) => {
            if !same_path(platform, &asked.data_root, &roots.data_root) {
                findings.push(conflict("data root", &asked.data_root, &roots.data_root));
            }
            if let Some(control) = &roots.control_root {
                if !same_path(platform, &asked.control_root, control) {
                    findings.push(conflict("control root", &asked.control_root, control));
                }
            }
            if let (Some(dialed), Some(configured)) = (endpoint, &roots.endpoint) {
                let dialed = dialed.strip_prefix("unix:").unwrap_or(dialed);
                if !same_path(platform, dialed, configured) {
                    findings.push(conflict("endpoint", dialed, configured));
                }
            }
            for tool in roots.tools.iter().filter(|tool| !tool.present) {
                findings.push(RootFinding { code: TOOL_MISSING, message: format!("registered tool {} is not a file at {}", tool.id, tool.path) });
            }
        }
    }
    RootsFact { requested: asked, declared, findings }
}

/// The `"roots"` object of the JSON report, also used by `storage report|doctor`.
pub fn roots_json(roots: &RootsFact) -> Value {
    let (status, error, declared) = match &roots.declared {
        DeclaredState::Absent => ("absent", Value::Null, Value::Null),
        DeclaredState::Invalid(reason) => ("invalid", json!(reason), Value::Null),
        DeclaredState::Present(declared) => (
            "present",
            Value::Null,
            json!({
                "dataRoot": declared.data_root,
                "controlRoot": declared.control_root,
                "stateFile": { "path": declared.state_file, "present": declared.state_file_present },
                "receiptsDir": { "path": declared.receipts_dir, "present": declared.receipts_dir_present },
                "endpoint": declared.endpoint,
                "tools": declared.tools.iter().map(|tool| json!({ "id": tool.id, "path": tool.path, "present": tool.present })).collect::<Vec<_>>(),
            }),
        ),
    };
    json!({
        "requestedByClient": {
            "controlRoot": roots.requested.control_root,
            "dataRoot": roots.requested.data_root,
            "configPath": roots.requested.config_path,
            "endpoint": roots.requested.endpoint,
        },
        "hostConfig": { "status": status, "error": error },
        "declaredByHostConfig": declared,
        "findings": roots.findings.iter().map(|finding| json!({ "code": finding.code, "message": finding.message })).collect::<Vec<_>>(),
    })
}

/// The text lines for the roots: the request, the declaration, then one line per finding.
pub fn roots_lines(roots: &RootsFact) -> Vec<String> {
    let requested = &roots.requested;
    let mut lines = vec![format!("roots requested by client: control {}, data {}, config {}", requested.control_root, requested.data_root, requested.config_path)];
    lines.push(match &roots.declared {
        DeclaredState::Absent => "roots declared by host config: none (no config file at the requested path)".to_owned(),
        DeclaredState::Invalid(reason) => format!("roots declared by host config: unusable ({reason})"),
        DeclaredState::Present(declared) => format!(
            "roots declared by host config: data {}, control {}, state {} ({}), receipts {} ({}), endpoint {}, {} registered tools",
            declared.data_root,
            declared.control_root.as_deref().unwrap_or("same as data"),
            declared.state_file,
            if declared.state_file_present { "present" } else { "missing" },
            declared.receipts_dir,
            if declared.receipts_dir_present { "present" } else { "missing" },
            declared.endpoint.as_deref().unwrap_or("none"),
            declared.tools.len(),
        ),
    });
    lines.extend(roots.findings.iter().map(|finding| format!("root finding {}: {}", finding.code, finding.message)));
    lines
}

impl Facts {
    /// True when the broker answered READY with admission open and no root finding stands.
    pub fn healthy(&self) -> bool {
        broker_serving(&self.broker) && self.roots.findings.is_empty()
    }
}

/// Whether the broker can take work: reachable, READY, and not refusing new jobs. A paused admission is not healthy (GB-113): on the Dell,
/// 17 November, every job was refused for twenty minutes while doctor said healthy.
pub fn broker_serving(broker: &BrokerFact) -> bool {
    broker.reachable && broker.phase.as_deref() == Some("READY") && broker.admission_paused != Some(true)
}

/// The `state` of a probe reply, or `None` when the reply is not a STATUS.
pub fn probe_phase(event: &Value) -> Option<String> {
    if event.get("type").and_then(Value::as_str) != Some("STATUS") {
        return None;
    }
    event.get("state").and_then(Value::as_str).map(str::to_owned)
}

/// Whether a STATUS reply reports a paused admission (the key is present only while paused).
pub fn probe_admission(event: &Value) -> (bool, Option<String>) {
    let paused = event.get("admissionPaused").and_then(Value::as_bool) == Some(true);
    (paused, event.get("admissionPausedReason").and_then(Value::as_str).map(str::to_owned))
}

/// Names in `agent-bin`, sorted, without hidden bookkeeping files.
pub fn agent_bin_entries(directory: &Path) -> Result<Vec<String>, String> {
    let mut names: Vec<String> = std::fs::read_dir(directory)
        .map_err(|error| error.to_string())?
        .filter_map(|entry| entry.ok())
        .map(|entry| entry.file_name().to_string_lossy().into_owned())
        .filter(|name| !name.starts_with('.'))
        .collect();
    names.sort();
    Ok(names)
}

/// The registered repository roots from the host config (`buildRules.primaryCheckoutRoots`), or the reason
/// they could not be read. A missing config file is not an error: nothing is registered.
pub fn registered_roots(config_path: &str) -> Result<Vec<String>, String> {
    if !Path::new(config_path).exists() {
        return Ok(Vec::new());
    }
    rustright_config::config::load_broker_config(Path::new(config_path)).map(|config| config.build_rules.primary_checkout_roots).map_err(|error| error.message)
}

/// Scans the registered roots plus `extra`. An unreadable config is a reported error; the extra roots are
/// still scanned.
pub fn scan_registered(config_path: &str, extra: &[String]) -> StrayReport {
    let (mut roots, mut config_error) = (Vec::new(), None);
    match registered_roots(config_path) {
        Ok(registered) => roots = registered,
        Err(error) => config_error = Some(format!("host config unreadable, registered roots unknown: {error}")),
    }
    roots.extend(extra.iter().cloned());
    let mut report = stray::scan_roots(&roots, stray::SIZE_ENTRY_LIMIT);
    report.errors.extend(config_error);
    report
}

/// Where a configured size came from: `host` when it is the volume's own figure (and that differs from the default),
/// `default` when it is the default or was left out, otherwise `operator`. `host` is `None` when the volume is unknown.
fn sized_source(configured: Option<u64>, host: Option<u64>, default: u64) -> &'static str {
    match configured {
        None => "default",
        Some(value) if Some(value) == host && host != Some(default) => "host",
        Some(value) if value == default => "default",
        Some(_) => "operator",
    }
}

/// The storage caps the host config yields and the `buildBudget` block, each part with its source. The config is read
/// raw as well as validated, because a part the file left out and a part that happens to equal its default look the
/// same once parsed. `volume_bytes` is the managed volume's total, which the host's own clamps are computed from.
pub fn caps_report(config_path: &str, volume_bytes: Option<u64>) -> Result<CapsFact, String> {
    let bytes = std::fs::read(config_path).map_err(|error| format!("host config unreadable: {error}"))?;
    let text = String::from_utf8_lossy(&bytes);
    let raw: Value = serde_json::from_str(rustright_config::config::strip_bom(&text)).map_err(|error| format!("host config unreadable: {error}"))?;
    let config = rustright_config::validate_broker_config(&raw).map_err(|error| error.message)?;
    let written = |section: &str, key: &str| raw.get(section).and_then(|value| value.get(key)).filter(|value| !value.is_null()).and_then(Value::as_u64);
    let host_budget = volume_bytes.map(BuildBudget::for_volume);

    let budget = config.build_budget.map(|budget| {
        let block = raw.get("buildBudget");
        let (host_parts, default_parts) = (host_budget.map(|host| host.parts()), BuildBudget::default().parts());
        let mut sources = [""; 6];
        for (index, (name, bytes)) in budget.parts().into_iter().enumerate() {
            let configured = block.and_then(|block| block.get(name)).filter(|value| !value.is_null()).map(|_| bytes);
            sources[index] = sized_source(configured, host_parts.map(|parts| parts[index].1), default_parts[index].1);
        }
        BudgetFact { budget, sources }
    });
    let budget_source = |part: &str| budget.as_ref().and_then(|fact| fact.budget.parts().iter().position(|(name, _)| *name == part).map(|index| fact.sources[index]));

    // The target cap is the explicit bound, else the budget's `targets` (held to the capacity, which is the host's
    // doing), else nothing.
    let target_cap = config.bounds.target_cache_cap_bytes;
    let target_source = match (written("bounds", "targetCacheCapBytes"), budget_source("targets")) {
        (Some(explicit), _) => sized_source(Some(explicit), volume_bytes.map(target_cache_host_clamp), u64::MAX),
        (None, Some(_)) if target_cap != config.build_budget.map(|budget| budget.targets) => "host",
        (None, Some(source)) => source,
        (None, None) => "none",
    };
    // The compiler-cache ceiling: the explicit size, else an explicit retention ceiling, else the budget, else the default.
    let sccache_source = if let Some(explicit) = written("sccache", "maxSizeBytes") {
        sized_source(Some(explicit), volume_bytes.map(compiler_cache_host_clamp), u64::MAX)
    } else if written("retention", "sccacheCapBytes").is_some() {
        "operator"
    } else {
        budget_source("sccache").unwrap_or("default")
    };
    let floor = |key: &'static str, bytes: Option<u64>, source: &'static str| CapFact { key, bytes, source: if bytes.is_some() { source } else { "none" } };
    let gc_floor_source = sized_source(written("bounds", "gcFreeFloorBytes"), volume_bytes.map(gc_free_floor_for), u64::MAX);
    let caps = vec![
        CapFact { key: "bounds.targetCacheCapBytes", bytes: target_cap, source: target_source },
        CapFact { key: "sccache.maxSizeBytes", bytes: Some(config.sccache.max_size_bytes), source: sccache_source },
        floor("bounds.gcFreeFloorBytes", config.bounds.gc_free_floor_bytes, gc_floor_source),
        floor("bounds.freeFloorBytes", config.bounds.free_floor_bytes, "operator"),
    ];
    Ok(CapsFact { caps, budget })
}

/// Gathers the facts from this host with the default scan. Every failure becomes a field, never an early exit.
/// How long doctor waits for the broker's answer to its probe.
const PROBE_BOUND: std::time::Duration = std::time::Duration::from_secs(10);

pub fn collect(options: &RootOptions) -> Facts {
    collect_with(options, &DoctorArgs::default())
}

/// [`collect`] honouring `--no-scan` and `--scan-root`.
pub fn collect_with(options: &RootOptions, args: &DoctorArgs) -> Facts {
    // The client's requested roots, resolved once: everything below reads this value, never the environment again.
    let roots = resolve_managed_roots(options);
    let exists = |path: &str| Path::new(path).exists();
    let runtime_identity = runtime::default_manifest_path().and_then(|path| runtime::load_runtime_identity(&path));
    let (runtime_version, runtime_error) = match &runtime_identity {
        Ok(identity) => (Some(identity.version.clone()), None),
        Err(error) => (None, Some(error.message.clone())),
    };
    let (runtime_client_digest, runtime_broker_digest) = match &runtime_identity {
        Ok(identity) => (Some(identity.client_digest.clone()), Some(identity.broker_digest.clone())),
        Err(_) => (None, None),
    };
    let endpoint_result = client::broker_endpoint(options, &exists);
    let requested_endpoint = endpoint_result.as_ref().ok().cloned();
    let expected_identity = runtime_identity.as_ref().ok().map(|identity| WireIdentity {
        schema: identity.schema.clone(),
        version: identity.version.clone(),
        client_digest: identity.client_digest.clone(),
        broker_digest: identity.broker_digest.clone(),
    });
    let (mut answering_handshake, mut answering_status, mut answering_roots) = (None, None, None);
    let broker = match endpoint_result {
        Err(error) => {
            BrokerFact { endpoint: None, reachable: false, phase: None, error: Some(client::error_code_text(&error)), admission_paused: None, admission_reason: None, capabilities: Vec::new() }
        }
        Ok(endpoint) => match &runtime_identity {
            Err(_) => BrokerFact {
                endpoint: Some(endpoint),
                reachable: false,
                phase: None,
                error: Some("runtime manifest unreadable; broker not probed".to_owned()),
                admission_paused: None,
                admission_reason: None,
                capabilities: Vec::new(),
            },
            Ok(identity) => {
                let mut capabilities = Vec::new();
                // E2E L6-04: the probe of a stopped or wedged broker ends at a short bound with its reason instead of holding doctor forever.
                let probed = client::within_control_bound(PROBE_BOUND, "the doctor probe", || {
                    client::status_job(&endpoint, PROBE_ID, identity, &mut |event| {
                        if event.get("type").and_then(Value::as_str) == Some("HANDSHAKE") {
                            capabilities = client::handshake_capabilities(event);
                            answering_handshake = WireIdentity::from_value(event.get("runtime"));
                        }
                    })
                });
                match probed {
                    Ok(done) => {
                        let (paused, reason) = probe_admission(&done.event);
                        answering_status = WireIdentity::from_value(done.event.get("runtime"));
                        answering_roots = AnsweringRoots::from_value(done.event.get("roots"));
                        BrokerFact { endpoint: Some(endpoint), reachable: true, phase: probe_phase(&done.event), error: None, admission_paused: Some(paused), admission_reason: reason, capabilities }
                    }
                    Err(error) => BrokerFact {
                        endpoint: Some(endpoint),
                        reachable: false,
                        phase: None,
                        error: Some(client::error_code_text(&error)),
                        admission_paused: None,
                        admission_reason: None,
                        capabilities: Vec::new(),
                    },
                }
            }
        },
    };
    // Compare what was requested with what the broker's own host config declares; a conflict is a finding, not a fallback.
    let mut root_facts = roots_report(options.platform, &roots, requested_endpoint.as_deref(), Some(broker.reachable));
    if broker.reachable {
        root_facts.findings.extend(identity_findings(expected_identity.as_ref(), answering_handshake.as_ref(), answering_status.as_ref()));
        if let Some(answering) = &answering_roots {
            let found = answering_findings(options.platform, &root_facts.requested, answering);
            root_facts.findings.extend(found);
        }
    }
    // Free space is measured where the broker keeps its data when its config says so; the client's root is only a request.
    let (data_root, data_root_source) = match (&answering_roots, &root_facts.declared) {
        (Some(answering), _) => (answering.data_root.clone(), "answering-broker"),
        (None, DeclaredState::Present(declared)) => (declared.data_root.clone(), "broker-config"),
        _ => (roots.data_root.clone(), "client-requested"),
    };
    let stray = if args.no_scan { StrayReport::default() } else { scan_registered(&roots.config_path, &args.scan_roots) };
    let space = volume_space(Path::new(&data_root)).map(|space| (space.free_bytes, space.total_bytes)).map_err(|error| error.message);
    let caps = caps_report(&roots.config_path, space.as_ref().ok().map(|space| space.1));
    Facts {
        client_version: env!("CARGO_PKG_VERSION").to_owned(),
        broker,
        runtime_binary_present: Path::new(&roots.live_runtime).join(format!("rustright{}", std::env::consts::EXE_SUFFIX)).exists(),
        runtime_path: roots.live_runtime,
        runtime_version,
        runtime_error,
        runtime_client_digest,
        runtime_broker_digest,
        agent_bin: agent_bin_entries(Path::new(&roots.agent_bin)),
        agent_bin_path: roots.agent_bin,
        data_root,
        data_root_source,
        roots: root_facts,
        answering_handshake,
        answering_status,
        answering_roots,
        space,
        stray,
        caps,
    }
}

fn gib(bytes: u64) -> String {
    format!("{:.1} GiB", bytes as f64 / GIB)
}

/// Decimal gigabytes: the unit `buildBudget` is written in.
fn gb(bytes: u64) -> String {
    format!("{:.1} GB", bytes as f64 / 1e9)
}

/// The text report.
pub fn render_text(facts: &Facts) -> String {
    let mut lines = vec![format!("rustright doctor (client {})", facts.client_version)];
    let broker = &facts.broker;
    let endpoint = broker.endpoint.as_deref().unwrap_or("none");
    lines.push(match (broker.reachable, &broker.phase, &broker.error) {
        (true, Some(phase), _) => format!("broker: reachable, phase {phase} ({endpoint})"),
        (true, None, _) => format!("broker: reachable, no phase in reply ({endpoint})"),
        (false, _, error) => format!("broker: NOT reachable ({endpoint}): {}", error.as_deref().unwrap_or("unknown")),
    });
    if let Some(paused) = broker.admission_paused {
        lines.push(match (paused, &broker.admission_reason) {
            (true, Some(reason)) => format!("admission: PAUSED ({reason})"),
            (true, None) => "admission: PAUSED".to_owned(),
            (false, _) => "admission: open".to_owned(),
        });
    }
    let present = if facts.runtime_binary_present { "present" } else { "missing" };
    let version = match (&facts.runtime_version, &facts.runtime_error) {
        (Some(version), _) => format!("version {version}"),
        (None, Some(error)) => format!("version unknown ({error})"),
        (None, None) => "version unknown".to_owned(),
    };
    lines.push(format!("runtime: {} ({present}), {version}", facts.runtime_path));
    lines.push(match &facts.agent_bin {
        Ok(names) if names.is_empty() => format!("agent-bin: {} (empty)", facts.agent_bin_path),
        Ok(names) => format!("agent-bin: {} ({} entries: {})", facts.agent_bin_path, names.len(), names.join(", ")),
        Err(error) => format!("agent-bin: {} unreadable: {error}", facts.agent_bin_path),
    });
    lines.push(match &facts.space {
        Ok((free, total)) => format!("data root: {} ({}), {} free of {}", facts.data_root, facts.data_root_source, gib(*free), gib(*total)),
        Err(error) => format!("data root: {} ({}), free space unknown: {error}", facts.data_root, facts.data_root_source),
    });
    lines.extend(roots_lines(&facts.roots));
    let roots_clause = if facts.answering_roots.is_some() { "it reports its own roots below" } else { WIRE_CARRIES_NO_ROOTS };
    lines.push(match (&facts.answering_handshake, broker.reachable) {
        (Some(identity), _) => format!(
            "answering broker: runtime version {}, client digest {}, broker digest {} (HANDSHAKE); {roots_clause}",
            identity.version,
            identity.client_digest.get(..12).unwrap_or(&identity.client_digest),
            identity.broker_digest.get(..12).unwrap_or(&identity.broker_digest),
        ),
        (None, true) => format!("answering broker: no runtime identity in the reply; {roots_clause}"),
        (None, false) => "answering broker: none answered; no broker identity or roots are known".to_owned(),
    });
    if let Some(answering) = &facts.answering_roots {
        lines.push(format!(
            "roots reported by the answering broker: data {}, control {}, state {}, receipts {}, endpoint {}",
            answering.data_root,
            answering.control_root.as_deref().unwrap_or("same as data"),
            answering.state_file.as_deref().unwrap_or("none"),
            answering.receipts_dir.as_deref().unwrap_or("none"),
            answering.endpoint.as_deref().unwrap_or("none"),
        ));
    }
    if broker.reachable {
        lines.push(format!("answering broker binary: not reported ({BINARY_PATH_NOT_ON_WIRE})"));
    }
    lines.push(match &facts.caps {
        Ok(caps) => {
            let cap = |fact: &CapFact| match fact.bytes {
                Some(bytes) => format!("{} {} ({})", fact.key, gb(bytes), fact.source),
                None => format!("{} none", fact.key),
            };
            let mut line = format!("caps: {}", caps.caps.iter().map(cap).collect::<Vec<_>>().join(", "));
            if let Some(budget) = &caps.budget {
                line.push_str(&format!("; build budget {}", gb(budget.budget.total())));
            }
            line
        }
        Err(error) => format!("caps: unknown ({error})"),
    });
    lines.extend(stray::render_lines(&facts.stray));
    lines.push(format!("status: {}", if facts.healthy() { "healthy" } else { "NOT healthy" }));
    lines.join("\n")
}

/// The `--json` report: one object.
pub fn render_json(facts: &Facts) -> Value {
    json!({
        "healthy": facts.healthy(),
        "clientVersion": facts.client_version,
        "broker": {
            "endpoint": facts.broker.endpoint,
            "reachable": facts.broker.reachable,
            "phase": facts.broker.phase,
            "error": facts.broker.error,
            "admissionPaused": facts.broker.admission_paused,
            "admissionReason": facts.broker.admission_reason,
            "capabilities": facts.broker.capabilities,
        },
        "runtime": {
            "path": facts.runtime_path,
            "binaryPresent": facts.runtime_binary_present,
            "version": facts.runtime_version,
            "error": facts.runtime_error,
            "expectedClientDigest": facts.runtime_client_digest,
            "expectedBrokerDigest": facts.runtime_broker_digest,
        },
        "roots": roots_json(&facts.roots),
        "answeringBroker": {
            "answered": facts.broker.reachable,
            "handshakeRuntime": facts.answering_handshake.as_ref().map(WireIdentity::to_json),
            "statusRuntime": facts.answering_status.as_ref().map(WireIdentity::to_json),
            "rootsOnWire": facts.answering_roots.is_some(),
            "roots": facts.answering_roots.as_ref().map(AnsweringRoots::to_json),
            "rootsNote": if facts.answering_roots.is_some() { ANSWERING_ROOTS_NOTE } else { WIRE_CARRIES_NO_ROOTS },
            "binaryPath": Value::Null,
            "binaryPathNote": BINARY_PATH_NOT_ON_WIRE,
        },
        "agentBin": {
            "path": facts.agent_bin_path,
            "entries": facts.agent_bin.as_ref().ok(),
            "error": facts.agent_bin.as_ref().err(),
        },
        "dataRoot": {
            "path": facts.data_root,
            "source": facts.data_root_source,
            "freeBytes": facts.space.as_ref().ok().map(|space| space.0),
            "totalBytes": facts.space.as_ref().ok().map(|space| space.1),
            "error": facts.space.as_ref().err(),
        },
        "strayBuildOutput": stray::render_json(&facts.stray),
        "caps": facts.caps.as_ref().ok().map(|caps| caps.caps.iter().map(|cap| (cap.key.to_owned(), json!({ "bytes": cap.bytes, "source": cap.source }))).collect::<serde_json::Map<_, _>>()),
        "capsError": facts.caps.as_ref().err(),
        "buildBudget": facts.caps.as_ref().ok().and_then(|caps| caps.budget.as_ref()).map(budget_json),
    })
}

/// `{ "<part>": bytes, ..., "totalBytes": n, "source": { "<part>": "operator" | "host" | "default" } }`.
fn budget_json(fact: &BudgetFact) -> Value {
    let mut object = serde_json::Map::new();
    let mut sources = serde_json::Map::new();
    for (index, (name, bytes)) in fact.budget.parts().into_iter().enumerate() {
        object.insert(name.to_owned(), json!(bytes));
        sources.insert(name.to_owned(), json!(fact.sources[index]));
    }
    object.insert("totalBytes".to_owned(), json!(fact.budget.total()));
    object.insert("source".to_owned(), Value::Object(sources));
    Value::Object(object)
}

/// Parses the arguments after `doctor`; `None` is a usage error. `--no-scan` with `--scan-root` is a
/// contradiction and a usage error too.
pub fn parse_args(args: &[String]) -> Option<DoctorArgs> {
    let mut parsed = DoctorArgs::default();
    let mut iter = args.iter();
    while let Some(arg) = iter.next() {
        match arg.as_str() {
            "--json" if !parsed.json => parsed.json = true,
            "--no-scan" if !parsed.no_scan => parsed.no_scan = true,
            "--scan-root" => {
                let root = iter.next().filter(|root| !root.is_empty() && !root.starts_with("--"))?;
                parsed.scan_roots.push(root.clone());
            }
            _ => return None,
        }
    }
    (!(parsed.no_scan && !parsed.scan_roots.is_empty())).then_some(parsed)
}

/// Entry point for `rustright doctor ...`; `args` excludes `doctor`.
pub fn run(args: &[String], options: &RootOptions, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let Some(parsed) = parse_args(args) else {
        let _ = writeln!(err, "{USAGE}");
        return crate::cli::EXIT_FAILURE;
    };
    let facts = collect_with(options, &parsed);
    let _ = if parsed.json { writeln!(out, "{}", render_json(&facts)) } else { writeln!(out, "{}", render_text(&facts)) };
    i32::from(!facts.healthy())
}

#[cfg(test)]
mod serving_tests {
    use super::*;

    fn ready(paused: Option<bool>) -> BrokerFact {
        BrokerFact { endpoint: Some("broker.sock".into()), reachable: true, phase: Some("READY".into()), error: None, admission_paused: paused, admission_reason: None, capabilities: Vec::new() }
    }

    #[test]
    fn a_ready_broker_with_admission_paused_is_not_healthy() {
        assert!(broker_serving(&ready(Some(false))));
        // An older broker that does not report admission is judged by its phase, as before.
        assert!(broker_serving(&ready(None)));
        assert!(!broker_serving(&ready(Some(true))));
        assert!(!broker_serving(&BrokerFact { phase: Some("ACTIVATION_PENDING".into()), ..ready(Some(false)) }));
        assert!(!broker_serving(&BrokerFact { reachable: false, ..ready(Some(false)) }));
    }
}
