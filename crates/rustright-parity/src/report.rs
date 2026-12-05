//! The `parity-report.json` the suite writes: the activation evidence for each run.
//!
//! Schema `rustright.parity.report.v1`. Fields are camelCase. A report passes
//! only if it has at least one scenario and every scenario passed.

use crate::lab::write_atomic;
use rustright_core::RkResult;
use rustright_protocol::RuntimeIdentity;
use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};

/// Schema string of a parity report.
pub const REPORT_SCHEMA: &str = "rustright.parity.report.v1";
/// File name the report is written under the output directory.
pub const REPORT_FILE: &str = "parity-report.json";

/// The whole run.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Report {
    pub schema: String,
    /// `mac` or `windows`, or `other`.
    pub host: String,
    /// The `rustright` checkout commit the run built, when it could be read.
    pub commit: Option<String>,
    pub started_at_ms: u64,
    pub finished_at_ms: u64,
    pub pass: bool,
    pub scenarios: Vec<ScenarioReport>,
}

impl Report {
    /// Builds a report. `pass` is true only when at least one scenario ran and every scenario that
    /// ran passed. A skipped scenario neither passes nor fails the report.
    pub fn new(host: impl Into<String>, commit: Option<String>, started_at_ms: u64, finished_at_ms: u64, scenarios: Vec<ScenarioReport>) -> Self {
        let pass = scenarios.iter().any(|scenario| !scenario.skipped) && scenarios.iter().all(|scenario| scenario.pass || scenario.skipped);
        Self { schema: REPORT_SCHEMA.to_string(), host: host.into(), commit, started_at_ms, finished_at_ms, pass, scenarios }
    }
}

/// One scenario's outcome.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ScenarioReport {
    pub id: String,
    /// The app the scenario built, if any.
    pub app: Option<String>,
    /// `rust`, if the scenario ran a broker.
    pub broker: Option<String>,
    pub pass: bool,
    /// The scenario did not run. Not a pass.
    #[serde(default)]
    pub skipped: bool,
    pub detail: String,
    /// Evidence files and directories, as absolute paths under the output directory.
    pub evidence: Vec<String>,
    pub started_at_ms: u64,
    pub duration_ms: u64,
    /// The broker's runtime identity, from its HANDSHAKE.
    pub runtime_identity: Option<RuntimeIdentity>,
}

/// Writes `report` to `<out_dir>/parity-report.json`, atomically. Returns the path.
pub fn write_report(out_dir: &Path, report: &Report) -> RkResult<PathBuf> {
    let mut text = serde_json::to_string_pretty(report).map_err(|error| rustright_core::RkError::new(format!("cannot encode report: {error}")))?;
    text.push('\n');
    let path = out_dir.join(REPORT_FILE);
    write_atomic(&path, text.as_bytes())?;
    Ok(path)
}
