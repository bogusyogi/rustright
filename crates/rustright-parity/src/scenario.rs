//! The scenario registry and runner.
//!
//! A scenario implements [`Scenario`]. The runner gives each scenario its own
//! [`Lab`], catches panics, copies the lab's logs into the output directory,
//! removes the lab, and records a report entry. Scenarios register in
//! [`registry`].

use crate::apps::{checkout_app, AppSpec};
use crate::broker::{BrokerKind, BrokerUnderTest};
use crate::client::JobRun;
use crate::lab::{write_atomic, Host, Lab};
use crate::lab_config::{derive_config, read_live_config, write_lab_config, DeriveOptions};
use crate::report::{Report, ScenarioReport};
use rustright_core::{Clock, RkError, RkResult, SystemClock};
use rustright_protocol::RuntimeIdentity;
use std::any::Any;
use std::collections::BTreeMap;
use std::fs;
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::path::{Path, PathBuf};
use std::time::Instant;

/// One parity scenario.
pub trait Scenario {
    /// Stable identifier, used by `--scenarios` and in the report.
    fn id(&self) -> &'static str;
    /// Runs the scenario. Never panic on an expected failure. Return a failing [`ScenarioResult`].
    fn run(&self, ctx: &mut Ctx) -> ScenarioResult;
}

/// What a scenario reports.
#[derive(Debug, Clone, PartialEq)]
pub struct ScenarioResult {
    pub pass: bool,
    pub detail: String,
    pub app: Option<String>,
    pub broker: Option<String>,
    /// Files written under [`Ctx::evidence_dir`]. The runner adds the lab logs copy.
    pub evidence: Vec<PathBuf>,
    pub runtime_identity: Option<RuntimeIdentity>,
    /// The scenario did not run. `pass` is false and the report does not count it as a failure.
    pub skipped: bool,
}

impl ScenarioResult {
    pub fn new(pass: bool, detail: impl Into<String>) -> Self {
        Self { pass, detail: detail.into(), app: None, broker: None, evidence: Vec::new(), runtime_identity: None, skipped: false }
    }

    /// A scenario that did not run, with the reason. Never a pass.
    pub fn skipped(reason: impl Into<String>) -> Self {
        let mut result = Self::new(false, format!("skipped: {}", reason.into()));
        result.skipped = true;
        result
    }

    pub fn pass(detail: impl Into<String>) -> Self {
        Self::new(true, detail)
    }

    pub fn fail(detail: impl Into<String>) -> Self {
        Self::new(false, detail)
    }

    pub fn app(mut self, name: impl Into<String>) -> Self {
        self.app = Some(name.into());
        self
    }

    pub fn broker(mut self, label: impl Into<String>) -> Self {
        self.broker = Some(label.into());
        self
    }

    pub fn evidence(mut self, path: impl Into<PathBuf>) -> Self {
        self.evidence.push(path.into());
        self
    }

    pub fn runtime(mut self, identity: RuntimeIdentity) -> Self {
        self.runtime_identity = Some(identity);
        self
    }
}

/// What a scenario may use. The runner fills in the lab and the scenario id.
pub struct Ctx {
    pub host: Host,
    pub apps: Vec<AppSpec>,
    /// The live `config.json` to derive lab configs from.
    pub live_config: PathBuf,
    /// The `rustright-broker` binary. `None` means the one beside this executable.
    pub rust_broker: Option<PathBuf>,
    /// The output directory. Absolute.
    pub out_dir: PathBuf,
    /// The `rustright` commit under test, if known.
    pub commit: Option<String>,
    lab: Option<Lab>,
    scenario_id: String,
}

impl Ctx {
    pub fn new(host: Host, apps: Vec<AppSpec>, live_config: PathBuf, out_dir: PathBuf) -> Self {
        Self { host, apps, live_config, rust_broker: None, out_dir, commit: None, lab: None, scenario_id: String::new() }
    }

    /// The current scenario's lab. Fails outside a running scenario.
    pub fn lab(&self) -> RkResult<&Lab> {
        self.lab.as_ref().ok_or_else(|| RkError::new("no lab: scenarios run inside the runner"))
    }

    /// The live config, parsed.
    pub fn live_config(&self) -> RkResult<serde_json::Value> {
        read_live_config(&self.live_config)
    }

    /// The app named `name` from the apps file.
    pub fn app(&self, name: &str) -> RkResult<&AppSpec> {
        self.apps.iter().find(|app| app.name == name).ok_or_else(|| RkError::new(format!("app {name} is not in the apps file")))
    }

    /// The `rustright-broker` kind to run: `--rust-broker`, else the sibling binary.
    pub fn rust_broker(&self) -> RkResult<BrokerKind> {
        match &self.rust_broker {
            Some(binary) => Ok(BrokerKind::Rust { binary: binary.clone() }),
            None => BrokerKind::rust_sibling(),
        }
    }

    /// The current scenario's evidence directory, `<out>/<scenario-id>`.
    pub fn evidence_dir(&self) -> PathBuf {
        self.out_dir.join(&self.scenario_id)
    }

    /// `<out>/<scenario-id>/<name>`, for a file the scenario writes.
    pub fn evidence_path(&self, name: &str) -> PathBuf {
        self.evidence_dir().join(name)
    }

    fn begin(&mut self, id: &str) -> RkResult<()> {
        self.scenario_id = id.to_string();
        fs::create_dir_all(self.evidence_dir()).map_err(|error| RkError::new(format!("cannot create evidence directory: {error}")))
    }
}

/// Every registered scenario, in run order.
pub fn registry() -> Vec<Box<dyn Scenario>> {
    let mut all: Vec<Box<dyn Scenario>> = vec![Box::new(Smoke)];
    all.extend(crate::scenarios::all());
    all
}

/// The scenarios named by `spec`: `all`, or a comma-separated list of ids.
pub fn select(spec: &str) -> RkResult<Vec<Box<dyn Scenario>>> {
    if spec.trim() == "all" {
        return Ok(registry());
    }
    let wanted: Vec<&str> = spec.split(',').map(str::trim).filter(|id| !id.is_empty()).collect();
    if wanted.is_empty() {
        return Err(RkError::new("no scenarios selected"));
    }
    let mut chosen: Vec<Box<dyn Scenario>> = Vec::new();
    for id in wanted {
        let scenario = registry().into_iter().find(|scenario| scenario.id() == id).ok_or_else(|| RkError::new(format!("unknown scenario: {id}")))?;
        if !chosen.iter().any(|existing| existing.id() == id) {
            chosen.push(scenario);
        }
    }
    Ok(chosen)
}

/// Runs `scenarios` in order and returns the report. Each scenario gets its own lab.
///
/// A scenario that panics, fails to get a lab, or leaves a lab that cannot be
/// removed is recorded in the report with the reason. The run continues.
pub fn run_scenarios(ctx: &mut Ctx, scenarios: &[Box<dyn Scenario>]) -> RkResult<Report> {
    let started = SystemClock.now_ms();
    let mut entries = Vec::new();
    for scenario in scenarios {
        let id = scenario.id();
        let began = Instant::now();
        let started_ms = SystemClock.now_ms();
        ctx.begin(id)?;
        let mut notes = Vec::new();
        let outcome = match create_lab(&ctx.host, id) {
            Err(error) => ScenarioResult::fail(format!("no lab: {}", error.message)),
            Ok(lab) => {
                ctx.lab = Some(lab);
                let result = catch_unwind(AssertUnwindSafe(|| scenario.run(&mut *ctx))).unwrap_or_else(|payload| ScenarioResult::fail(format!("panicked: {}", panic_text(payload))));
                if let Some(lab) = ctx.lab.take() {
                    if let Err(error) = copy_tree(lab.logs_dir(), &ctx.evidence_dir().join("logs")) {
                        notes.push(format!("logs not copied: {}", error.message));
                    }
                    if let Err(error) = lab.cleanup() {
                        notes.push(format!("lab not removed: {}", error.message));
                    }
                }
                result
            }
        };
        let mut evidence: Vec<String> = outcome.evidence.iter().map(|path| display(path)).collect();
        let logs = ctx.evidence_dir().join("logs");
        if logs.is_dir() {
            evidence.push(display(&logs));
        }
        let mut detail = outcome.detail;
        for note in notes {
            detail.push_str("; ");
            detail.push_str(&note);
        }
        entries.push(ScenarioReport {
            id: id.to_string(),
            app: outcome.app,
            broker: outcome.broker,
            pass: outcome.pass,
            skipped: outcome.skipped,
            detail,
            evidence,
            started_at_ms: started_ms,
            duration_ms: u64::try_from(began.elapsed().as_millis()).unwrap_or(u64::MAX),
            runtime_identity: outcome.runtime_identity,
        });
    }
    let host = match ctx.host.platform {
        rustright_config::paths::Platform::Darwin => "mac",
        rustright_config::paths::Platform::Windows => "windows",
        rustright_config::paths::Platform::Other => "other",
    };
    Ok(Report::new(host, ctx.commit.clone(), started, SystemClock.now_ms(), entries))
}

fn create_lab(host: &Host, scenario_id: &str) -> RkResult<Lab> {
    let run_id = crate::lab::unique_run_id(scenario_id);
    Lab::create(host.clone(), &run_id)
}

fn display(path: &Path) -> String {
    path.to_string_lossy().into_owned()
}

fn panic_text(payload: Box<dyn Any + Send>) -> String {
    if let Some(text) = payload.downcast_ref::<&str>() {
        return (*text).to_string();
    }
    if let Some(text) = payload.downcast_ref::<String>() {
        return text.clone();
    }
    "unknown panic".to_string()
}

fn copy_tree(from: &Path, to: &Path) -> RkResult<()> {
    fs::create_dir_all(to).map_err(|error| RkError::new(format!("cannot create {}: {error}", to.display())))?;
    let entries = fs::read_dir(from).map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
    for entry in entries {
        let entry = entry.map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
        let source = entry.path();
        let target = to.join(entry.file_name());
        let file_type = entry.file_type().map_err(|error| RkError::new(format!("cannot inspect {}: {error}", source.display())))?;
        if file_type.is_dir() {
            copy_tree(&source, &target)?;
        } else if file_type.is_file() {
            fs::copy(&source, &target).map_err(|error| RkError::new(format!("cannot copy {}: {error}", source.display())))?;
        }
    }
    Ok(())
}

/// The smoke scenario: a Rust broker in a lab builds `rustright` with `cargo check`, and the job exits 0.
struct Smoke;

impl Scenario for Smoke {
    fn id(&self) -> &'static str {
        "smoke"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        match smoke(ctx) {
            Ok(result) => result,
            Err(error) => ScenarioResult::fail(format!("error: {}", error.message)),
        }
    }
}

fn smoke(ctx: &Ctx) -> RkResult<ScenarioResult> {
    let app = ctx.app("rustright")?.clone();
    let lab = ctx.lab()?;
    let options = DeriveOptions::default(); // live cache policy: the live config requires sccache
    let config = derive_config(&ctx.live_config()?, lab, &options)?;
    let config_path = write_lab_config(lab, &config)?;

    let broker = BrokerUnderTest::start(ctx.rust_broker()?, lab, &config_path)?;
    let identity = broker.runtime_identity().clone();
    let run = check_app(&broker, lab, &app);
    let stopped = broker.stop();
    let (job, workspace) = run?;
    stopped?;

    write_atomic(&ctx.evidence_path("job-stdout.txt"), job.stdout.as_bytes())?;
    write_atomic(&ctx.evidence_path("job-stderr.txt"), job.stderr.as_bytes())?;
    let result_text = serde_json::to_string_pretty(&job.result).unwrap_or_default();
    write_atomic(&ctx.evidence_path("job-result.json"), result_text.as_bytes())?;

    let detail = format!("cargo check exited {} in {}", job.exit_code, workspace.display());
    Ok(ScenarioResult::new(job.exit_code == 0, detail).app(app.name).broker("rust").runtime(identity).evidence(ctx.evidence_path("job-result.json")))
}

fn check_app(broker: &BrokerUnderTest, lab: &Lab, app: &AppSpec) -> RkResult<(JobRun, PathBuf)> {
    let checkout = checkout_app(app, lab)?;
    let workspace = app.workspace_in(&checkout);
    let job = broker.client().submit_managed(&["check"], &workspace, &BTreeMap::new())?;
    Ok((job, workspace))
}
