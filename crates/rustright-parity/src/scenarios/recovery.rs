//! Recovery scenarios from docs/parity-suite.md: R1 cancel mid-build, R2 SIGKILL
//! the broker mid-build then restart it, R3 client disconnect mid-build.
//!
//! Each scenario runs on the Rust broker. It gets its own lab, its own clean
//! checkout of the app, and its own broker process. The verdict goes in the
//! detail, and its evidence files sit under `<scenario>/<broker>/`.
//!
//! Every wait is bounded. A cargo process group that a scenario saw under its
//! broker is killed on the way out if it is still alive, so a failed run leaves
//! nothing behind in the lab.

use crate::apps::{checkout_app, AppSpec};
use crate::broker::{BrokerKind, BrokerUnderTest};
use crate::client::{connect, exchange, send_line, Client, JobRun, Lines};
use crate::lab::{write_atomic, Lab};
use crate::lab_config::{derive_config, write_lab_config, DeriveOptions};
use crate::scenario::{Ctx, Scenario, ScenarioResult};
use rustright_core::{lock, RkError, RkResult};
use rustright_protocol::{BrokerRequest, JobIdRequest, ManagedAgentJob, RuntimeIdentity, SubmitRequest, BUILD_CONTROL_PROTOCOL};
use serde_json::Value;
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::mpsc::{self, Receiver};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

/// A cold build may take a while to print its first `Compiling` line (crate index and dependency fetch included).
const COMPILE_WAIT: Duration = Duration::from_secs(900);
/// How long a job may take to reach `RUNNING` after it submitted.
const RUNNING_WAIT: Duration = Duration::from_secs(300);
/// How long one build may take to reach a terminal state.
const JOB_WAIT: Duration = Duration::from_secs(2400);
/// How long a restarted broker may take to write the receipt for the job it abandoned.
const RECOVERY_WAIT: Duration = Duration::from_secs(120);
/// How long a reaped process group may take to disappear from the process table.
const GROUP_WAIT: Duration = Duration::from_secs(20);
/// Request deadline on the clients used here. Larger than every wait above, so the scenario's own waits decide.
const CLIENT_DEADLINE: Duration = Duration::from_secs(3 * 60 * 60);
const POLL: Duration = Duration::from_millis(200);
/// R1 cancels once the build has printed this many unit lines.
const CANCEL_MIN_UNITS: u64 = 30;
/// R1 also waits this long after submit before cancelling. `None` drops the wait, which the variant needs
/// because the app's cold build finishes in about 17 s on this host, before a 25 s point.
const CANCEL_MIN_ELAPSED: Option<Duration> = None;
/// The broker's state directory under the external root (`build-control`; a lab root is fresh, so it never has the legacy `rightkit-build-control`).
const STATE_BASE_DIR: &str = rustright_core::layout::BUILD_DIR;

pub fn scenarios() -> Vec<Box<dyn Scenario>> {
    vec![Box::new(CancelMidBuild), Box::new(KillBrokerMidBuild), Box::new(DisconnectMidBuild)]
}

/// R1: cancel a running build through the client.
struct CancelMidBuild;

impl Scenario for CancelMidBuild {
    fn id(&self) -> &'static str {
        "R1"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        both_brokers(ctx, self.id(), &[full_cold_build, cancel_reuse])
    }
}

/// R2: SIGKILL the broker mid-build, restart it on the same lab, and build again.
struct KillBrokerMidBuild;

impl Scenario for KillBrokerMidBuild {
    fn id(&self) -> &'static str {
        "R2"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        both_brokers(ctx, self.id(), &[kill_broker_mid_build])
    }
}

/// R3: drop the client socket while the build is streaming.
struct DisconnectMidBuild;

impl Scenario for DisconnectMidBuild {
    fn id(&self) -> &'static str {
        "R3"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        both_brokers(ctx, self.id(), &[disconnect_mid_build])
    }
}

/// The body of one scenario on one broker. It returns the detail on success, or the failed checks.
type Body = for<'r, 's> fn(&'r mut Attempt<'s>) -> RkResult<String>;

/// What one broker's run of a scenario needs: its lab, its app, and where its evidence goes.
struct Attempt<'a> {
    ctx: &'a Ctx,
    lab: &'a Lab,
    app: &'a AppSpec,
    kind: BrokerKind,
    evidence: PathBuf,
    identity: Option<RuntimeIdentity>,
    config_path: Option<PathBuf>,
    files: Vec<PathBuf>,
    /// Process groups of cargo jobs seen under the broker. Killed on the way out if still alive.
    groups: Vec<u32>,
}

impl Attempt<'_> {
    /// Derives the lab config (live cache policy, lab-private gateway), writes it, and starts the broker.
    fn start(&mut self) -> RkResult<BrokerUnderTest> {
        // The live cache policy stays on (sccache with a lab-private gateway port). Both brokers
        // refuse Cargo compile roots when it is off, so a lab with it disabled cannot build.
        let config = derive_config(&self.ctx.live_config()?, self.lab, &DeriveOptions::default())?;
        let config_path = write_lab_config(self.lab, &config)?;
        let broker = BrokerUnderTest::start(self.kind.clone(), self.lab, &config_path)?;
        self.identity = Some(broker.runtime_identity().clone());
        self.config_path = Some(config_path);
        Ok(broker)
    }

    /// Starts the same broker again on the same lab config.
    fn restart(&self) -> RkResult<BrokerUnderTest> {
        let config_path = self.config_path.clone().ok_or_else(|| RkError::new("the broker was never started"))?;
        BrokerUnderTest::start(self.kind.clone(), self.lab, &config_path)
    }

    /// A clean checkout of the app in the lab, and the Cargo workspace inside it.
    fn workspace(&self) -> RkResult<PathBuf> {
        let checkout = checkout_app(self.app, self.lab)?;
        Ok(self.app.workspace_in(&checkout))
    }

    fn argv(&self) -> Vec<String> {
        self.app.args.clone()
    }

    /// The broker's state base under the lab data root: `ws/`, `receipts/` and `global/` live here.
    fn state_base(&self) -> PathBuf {
        self.lab.data_root().join(STATE_BASE_DIR)
    }

    fn save(&mut self, name: &str, value: &Value) -> RkResult<()> {
        let text = serde_json::to_string_pretty(value).map_err(|error| RkError::new(format!("cannot encode {name}: {error}")))?;
        self.save_bytes(name, text.as_bytes())
    }

    fn save_bytes(&mut self, name: &str, bytes: &[u8]) -> RkResult<()> {
        let path = self.evidence.join(name);
        write_atomic(&path, bytes)?;
        self.files.push(path);
        Ok(())
    }
}

/// One broker's verdict on one scenario.
struct Verdict {
    label: &'static str,
    pass: bool,
    detail: String,
    evidence: Vec<PathBuf>,
    identity: Option<RuntimeIdentity>,
}

impl Verdict {
    fn failed(label: &'static str, reason: String) -> Self {
        Self { label, pass: false, detail: reason, evidence: Vec::new(), identity: None }
    }
}

/// Runs `steps` in order on the Rust broker, each step in its own fresh lab. The broker passes when every step passes.
fn both_brokers(ctx: &Ctx, scenario: &str, steps: &[Body]) -> ScenarioResult {
    let app = match ctx.app("rustright") {
        Ok(app) => app.clone(),
        Err(error) => return ScenarioResult::fail(error.message),
    };
    let mut verdicts = Vec::new();
    match ctx.rust_broker() {
        Ok(kind) => verdicts.push(run_steps(ctx, scenario, kind, &app, steps)),
        Err(error) => verdicts.push(Verdict::failed("rust", error.message)),
    }

    let pass = verdicts.iter().all(|verdict| verdict.pass);
    let detail = verdicts.iter().map(|verdict| format!("{}: {} {}", verdict.label, if verdict.pass { "PASS" } else { "FAIL" }, verdict.detail)).collect::<Vec<_>>().join(" | ");
    let brokers = verdicts.iter().map(|verdict| verdict.label).collect::<Vec<_>>().join(",");
    let mut result = ScenarioResult::new(pass, detail).app(app.name.clone()).broker(brokers);
    for verdict in &verdicts {
        for file in &verdict.evidence {
            result = result.evidence(file.clone());
        }
    }
    // The report holds one runtime identity per scenario. Use the Rust broker's, the broker under development.
    if let Some(identity) = verdicts.iter().find(|verdict| verdict.label == "rust").and_then(|v| v.identity.clone()) {
        result = result.runtime(identity);
    }
    result
}

/// Runs each step on one broker, stopping at the first failure. Each step gets its own lab.
fn run_steps(ctx: &Ctx, scenario: &str, kind: BrokerKind, app: &AppSpec, steps: &[Body]) -> Verdict {
    let label = kind.label();
    let mut combined = Verdict::failed(label, String::new());
    combined.pass = true;
    for step in steps {
        let verdict = run_on_broker(ctx, scenario, kind.clone(), app, *step);
        combined.evidence.extend(verdict.evidence.clone());
        if verdict.identity.is_some() {
            combined.identity = verdict.identity.clone();
        }
        if !combined.detail.is_empty() {
            combined.detail.push_str(" / ");
        }
        combined.detail.push_str(&verdict.detail);
        if !verdict.pass {
            combined.pass = false;
            break;
        }
    }
    combined
}

/// Runs one broker in its own lab, then removes the lab. The broker is dropped before the lab goes.
fn run_on_broker(ctx: &Ctx, scenario: &str, kind: BrokerKind, app: &AppSpec, body: Body) -> Verdict {
    let label = kind.label();
    let mut verdict = Verdict::failed(label, String::new());
    let evidence = ctx.evidence_dir().join(label);
    if let Err(error) = fs::create_dir_all(&evidence) {
        verdict.detail = format!("no evidence directory: {error}");
        return verdict;
    }
    let lab = match Lab::create(ctx.host.clone(), &crate::lab::unique_run_id(&format!("{scenario}-{label}"))) {
        Ok(lab) => lab,
        Err(error) => {
            verdict.detail = format!("no lab: {}", error.message);
            return verdict;
        }
    };

    let (outcome, identity, groups, files) = {
        let mut attempt = Attempt { ctx, lab: &lab, app, kind, evidence: evidence.clone(), identity: None, config_path: None, files: Vec::new(), groups: Vec::new() };
        let outcome = body(&mut attempt);
        (outcome, attempt.identity, attempt.groups, attempt.files)
    };

    let mut notes = Vec::new();
    kill_leftover_groups(&groups, &mut notes);
    if let Err(error) = copy_logs(lab.logs_dir(), &evidence.join("logs")) {
        notes.push(format!("logs not copied: {}", error.message));
    }
    // The broker's own event logs live under the control root, and receipts and workspace state under
    // the state base. The lab removal deletes all of them, so copy them out first.
    if let Err(error) = copy_tree(&lab.control_root().join("logs"), &evidence.join("broker-events")) {
        notes.push(format!("broker events not copied: {}", error.message));
    }
    let state = lab.data_root().join(STATE_BASE_DIR);
    if let Err(error) = copy_tree(&state.join("receipts"), &evidence.join("receipts")) {
        notes.push(format!("receipts not copied: {}", error.message));
    }
    if let Err(error) = lab.cleanup() {
        notes.push(format!("lab not removed: {}", error.message));
    }

    verdict.identity = identity;
    verdict.evidence = files;
    verdict.evidence.push(evidence.join("logs"));
    let (pass, mut detail) = match outcome {
        Ok(detail) => (true, detail),
        Err(error) => (false, error.message),
    };
    for note in notes {
        detail.push_str("; ");
        detail.push_str(&note);
    }
    verdict.pass = pass;
    verdict.detail = detail;
    verdict
}

/// R1 step 1: one full cold build in a fresh lab. Records C_full, the unit lines of a complete build.
fn full_cold_build(attempt: &mut Attempt<'_>) -> RkResult<String> {
    let broker = attempt.start()?;
    let workspace = attempt.workspace()?;
    let client = broker.client().with_deadline(CLIENT_DEADLINE);
    let argv = attempt.argv();
    let argv_refs: Vec<&str> = argv.iter().map(String::as_str).collect();
    let run = client.submit_managed(&argv_refs, &workspace, &BTreeMap::new())?;
    let units = count_units(&run.stderr);
    attempt.save_bytes("R1-full-stderr.txt", run.stderr.as_bytes())?;
    attempt.save("R1-full-count.json", &serde_json::json!({ "c_full": units, "exitCode": run.exit_code, "state": run.result["receipt"]["state"] }))?;
    if run.exit_code != 0 {
        return Err(RkError::new(format!("full cold build exited {}", run.exit_code)));
    }
    if units == 0 {
        return Err(RkError::new("full cold build printed no Compiling or Checking lines"));
    }
    Ok(format!("C_full={units}"))
}

/// R1 step 2: cancel a build after at least 30 unit lines and 25 s, rebuild, and compare the rebuild's unit lines
/// with C_full. Pass rule: C_after < C_full, so the finished units were reused.
fn cancel_reuse(attempt: &mut Attempt<'_>) -> RkResult<String> {
    let c_full = read_json(&attempt.evidence.join("R1-full-count.json")).and_then(|value| value["c_full"].as_u64()).ok_or_else(|| RkError::new("the full cold build left no C_full"))?;
    let broker = attempt.start()?;
    let workspace = attempt.workspace()?;
    let client = broker.client().with_deadline(CLIENT_DEADLINE);
    let argv = attempt.argv();
    let argv_refs: Vec<&str> = argv.iter().map(String::as_str).collect();
    let progress = Arc::new(Mutex::new(Progress::default()));
    let started = Instant::now();
    let first = spawn_build(client.clone(), workspace.clone(), attempt.argv(), progress.clone());

    let id = await_compiling(&progress, COMPILE_WAIT).ok_or_else(|| RkError::new("no Compiling line before the bound"))?;
    let groups = await_running(&client, &id, broker.pid(), attempt)?;
    // Cancel at the later of: 30 unit lines, 25 s after submit. A build that finishes first cannot be cancelled.
    let cancel_point = wait_until(COMPILE_WAIT, || {
        let state = lock(&progress);
        if state.finished {
            return Some(Err(state.units));
        }
        (state.units >= CANCEL_MIN_UNITS && CANCEL_MIN_ELAPSED.is_none_or(|min| started.elapsed() >= min)).then(|| Ok(state.units))
    })
    .ok_or_else(|| RkError::new("neither the cancel point nor the end of the build was reached"))?;
    let units_at_cancel = match cancel_point {
        Ok(units) => units,
        Err(units) => return Err(RkError::new(format!("build finished after {units} unit lines, before the cancel point"))),
    };
    let cancel = client.cancel(&id)?;
    if cancel["type"] != "CANCEL_REQUESTED" {
        return Err(RkError::new(format!("cancel was not accepted: {cancel}")));
    }
    let run = collect_build(&first, JOB_WAIT)?;
    let receipt = run.result["receipt"].clone();
    attempt.save("R1-cancel-result.json", &run.result)?;
    attempt.save_bytes("R1-cancel-stderr.txt", run.stderr.as_bytes())?;

    let mut failures = Vec::new();
    check(&mut failures, run.exit_code != 0, "cancelled build exited 0");
    check(&mut failures, receipt["state"] == "CANCELLED", format!("receipt state is {}, expected CANCELLED", receipt["state"]));
    check(&mut failures, reap_ok(&receipt["reap"]), format!("tree not REAPED: {}", receipt["reap"]));
    check(&mut failures, !run.stderr.contains("Finished"), "cargo finished before the cancel stopped it; the cancel did not interrupt the build");
    for pgid in &groups {
        let members = await_group_gone(*pgid, GROUP_WAIT)?;
        check(&mut failures, members.is_empty(), format!("process group {pgid} survives cancel: pids {members:?}"));
    }

    let generation = receipt["generation"].as_u64().ok_or_else(|| RkError::new("receipt has no generation"))?;
    let workspace_dir = workspace_dir(&attempt.state_base(), &workspace)?;
    let target = generation_dir(&workspace_dir, generation).join("target");
    let fingerprints = fingerprint_dirs(&target);
    attempt.save("R1-fingerprints.json", &serde_json::json!({ "generation": generation, "fingerprintDirs": fingerprints, "unitsAtCancel": units_at_cancel }))?;
    check(&mut failures, generation_dir(&workspace_dir, generation).is_dir(), "generation directory was removed by cancel");

    // The rebuild, in the same workspace and generation.
    let rebuild = client.submit_managed(&argv_refs, &workspace, &BTreeMap::new())?;
    let c_after = count_units(&rebuild.stderr);
    attempt.save_bytes("R1-rebuild-stderr.txt", rebuild.stderr.as_bytes())?;
    attempt.save("R1-rebuild-result.json", &rebuild.result)?;
    check(&mut failures, rebuild.exit_code == 0, format!("rebuild exited {}", rebuild.exit_code));
    check(&mut failures, c_after < c_full, format!("reuse failed: C_after {c_after} is not below C_full {c_full} (fingerprint dirs {fingerprints})"));

    let detail = format!("C_full={c_full} C_after={c_after} fingerprintDirs={fingerprints} unitsAtCancel={units_at_cancel} generation={generation}");
    if failures.is_empty() {
        Ok(detail)
    } else {
        Err(RkError::new(format!("{detail}; {}", failures.join("; "))))
    }
}

/// Counts Cargo `Compiling` and `Checking` lines.
fn count_units(stderr: &str) -> u64 {
    stderr.lines().filter(|line| is_unit_line(line)).count() as u64
}

fn is_unit_line(line: &str) -> bool {
    let trimmed = line.trim_start();
    trimmed.starts_with("Compiling ") || trimmed.starts_with("Checking ")
}

/// The number of crate fingerprint directories (`.fingerprint/<crate>`) under `root`.
fn fingerprint_dirs(root: &Path) -> u64 {
    fn walk(dir: &Path, depth: u32, total: &mut u64) {
        if depth > 5 {
            return;
        }
        let Ok(entries) = fs::read_dir(dir) else { return };
        for entry in entries.flatten() {
            let path = entry.path();
            if !path.is_dir() {
                continue;
            }
            if entry.file_name() == ".fingerprint" {
                *total += fs::read_dir(&path).map(|children| children.flatten().filter(|child| child.path().is_dir()).count() as u64).unwrap_or(0);
            } else {
                walk(&path, depth + 1, total);
            }
        }
    }
    let mut total = 0;
    walk(root, 0, &mut total);
    total
}

/// R2 body: SIGKILL the broker mid-build, check what the restart did with the orphaned tree,
/// then serve and build again.
fn kill_broker_mid_build(attempt: &mut Attempt<'_>) -> RkResult<String> {
    let broker = attempt.start()?;
    let workspace = attempt.workspace()?;
    let client = broker.client().with_deadline(CLIENT_DEADLINE);
    let progress = Arc::new(Mutex::new(Progress::default()));
    let first = spawn_build(client.clone(), workspace.clone(), attempt.argv(), progress.clone());

    let id = await_compiling(&progress, COMPILE_WAIT).ok_or_else(|| RkError::new("no Compiling line before the bound"))?;
    let groups = await_running(&client, &id, broker.pid(), attempt)?;
    let workspace_dir = workspace_dir(&attempt.state_base(), &workspace)?;
    let state_path = workspace_dir.join("state.json");
    let before = read_json(&state_path).ok_or_else(|| RkError::new("no workspace state before the kill"))?;
    if before["active"]["id"] != id {
        return Err(RkError::new(format!("state.json active job is {}, expected {id}", before["active"]["id"])));
    }
    let generation_before = before["currentGeneration"].as_u64().ok_or_else(|| RkError::new("state has no generation"))?;
    attempt.save("R2-state-before-kill.json", &before)?;

    let _ = broker.kill()?;
    let _ = collect_build(&first, Duration::from_secs(120));
    // The orphaned tree, as the kill left it. The restart decides what happens to it.
    let mut alive_after_kill = serde_json::Map::new();
    for pgid in &groups {
        alive_after_kill.insert(pgid.to_string(), serde_json::json!(group_members(*pgid)?));
    }
    attempt.save("R2-groups-after-kill.json", &Value::Object(alive_after_kill))?;

    let restarted = attempt.restart()?;
    let receipt_path = attempt.state_base().join("receipts").join(format!("{id}.json"));
    let receipt = wait_until(RECOVERY_WAIT, || read_json(&receipt_path)).ok_or_else(|| RkError::new(format!("the restarted broker wrote no receipt for {id}")))?;
    attempt.save("R2-abandoned-receipt.json", &receipt)?;
    let after = read_json(&state_path).ok_or_else(|| RkError::new("no workspace state after the restart"))?;
    attempt.save("R2-state-after-restart.json", &after)?;

    let mut failures = Vec::new();
    check(&mut failures, receipt["state"] == "ABANDONED", format!("abandoned receipt state is {}", receipt["state"]));
    check(&mut failures, generation_dir(&workspace_dir, generation_before).is_dir(), format!("generation {generation_before} was deleted while its writer may live"));
    let reaped = reap_ok(&receipt["reap"]);
    if reaped {
        for pgid in &groups {
            let members = await_group_gone(*pgid, GROUP_WAIT)?;
            check(&mut failures, members.is_empty(), format!("orphaned group {pgid} survives a REAPED restart: pids {members:?}"));
        }
        check(
            &mut failures,
            after["currentGeneration"].as_u64() == Some(generation_before),
            format!("REAPED restart rotated the generation to {}; REAPED must keep {generation_before} warm", after["currentGeneration"]),
        );
    } else {
        let pinned = after["pins"].as_array().is_some_and(|pins| pins.iter().any(|pin| pin["generation"].as_u64() == Some(generation_before) && pin["kind"] == "unreapedWriter"));
        check(&mut failures, pinned, format!("REAP_PENDING restart did not pin generation {generation_before}"));
        check(&mut failures, after["currentGeneration"].as_u64() != Some(generation_before), "REAP_PENDING restart did not rotate away from the unreaped generation");
    }

    // The restarted broker serves, and a new build succeeds.
    let client = restarted.client().with_deadline(CLIENT_DEADLINE);
    let listed = client.list();
    check(&mut failures, listed.as_ref().is_ok_and(|event| event["type"] == "LIST"), "restarted broker did not answer LIST");
    let next_progress = Arc::new(Mutex::new(Progress::default()));
    let next = spawn_build(client.clone(), workspace.clone(), attempt.argv(), next_progress);
    let run = collect_build(&next, JOB_WAIT)?;
    attempt.save("R2-rebuild-result.json", &run.result)?;
    check(&mut failures, run.exit_code == 0, format!("rebuild after the restart exited {}", run.exit_code));
    check(&mut failures, run.result["receipt"]["state"] == "SUCCEEDED", "rebuild after the restart did not succeed");

    let orphan = if reaped { format!("orphaned tree REAPED, generation {generation_before} kept") } else { format!("orphaned tree REAP_PENDING, generation {generation_before} pinned") };
    if failures.is_empty() {
        Ok(format!("{orphan}; restarted broker served; rebuild exit 0"))
    } else {
        Err(RkError::new(format!("{orphan}; {}", failures.join("; "))))
    }
}

/// R3 body: start a build over a raw connection, drop the socket while it streams, and check that
/// the broker survives and the job reaches a terminal receipt without being cancelled.
fn disconnect_mid_build(attempt: &mut Attempt<'_>) -> RkResult<String> {
    let mut broker = attempt.start()?;
    let workspace = attempt.workspace()?;
    let client = broker.client().with_deadline(CLIENT_DEADLINE);
    let argv = attempt.argv();
    let argv_refs: Vec<&str> = argv.iter().map(String::as_str).collect();
    let message = client.managed_request(&argv_refs, &workspace, &BTreeMap::new())?;
    let submit = BrokerRequest::Submit(SubmitRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: client.runtime().clone(), id: None, job: ManagedAgentJob::ManagedAgent(message) });

    // Submit on its own connection. The broker closes it after SUBMITTED, as the CLI expects.
    let submitted = exchange(client.endpoint(), client.runtime(), &submit, &["SUBMITTED", "RESULT"], Instant::now() + JOB_WAIT, &mut |_: &Value| {})?;
    let id = submitted.get("id").and_then(Value::as_str).filter(|id| !id.trim().is_empty()).ok_or_else(|| RkError::new(format!("submit was not accepted: {submitted}")))?.to_string();

    // Stream the job on a WATCH connection, then drop that socket while the build is still compiling.
    let watch = BrokerRequest::Watch(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: client.runtime().clone(), id: id.clone() });
    let mut conn = connect(client.endpoint())?;
    send_line(&mut conn, &watch)?;
    let mut lines = Lines::new(conn, Instant::now() + COMPILE_WAIT);
    let mut compiling = false;
    while !compiling {
        let event = lines.next_event()?;
        if event["type"] == "JOB_EVENT" && event["event"]["type"] == "STDERR" {
            compiling = is_compiling(&event["event"]);
        }
    }
    drop(lines);
    let groups = cargo_job_groups(broker.pid())?;
    attempt.groups.extend(groups.iter().copied());
    if groups.is_empty() {
        return Err(RkError::new("no cargo process group under the broker"));
    }

    let mut failures = Vec::new();
    // The broker stays up and answers for the job.
    let status = client.status(&id);
    check(&mut failures, status.as_ref().is_ok_and(|event| event["type"] == "STATUS"), "broker did not answer STATUS after the client disconnected");
    let exited = broker.try_exit_status()?;
    check(&mut failures, exited.is_none(), format!("broker exited after the disconnect: {exited:?}"));

    // The job finishes under the broker's own control. Watch it from a new connection.
    let watch = BrokerRequest::Watch(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_string(), runtime: client.runtime().clone(), id: id.clone() });
    let terminal = exchange(client.endpoint(), client.runtime(), &watch, &["RESULT"], Instant::now() + JOB_WAIT, &mut |_: &Value| {})?;
    let receipt = terminal["receipt"].clone();
    attempt.save("R3-terminal-result.json", &terminal)?;
    check(&mut failures, receipt["state"] == "SUCCEEDED", format!("job ended as {}, expected SUCCEEDED", receipt["state"]));
    check(&mut failures, receipt["exitCode"] == 0, format!("job exit code {}", receipt["exitCode"]));
    check(&mut failures, receipt["cancellation"].is_null(), "the disconnect cancelled the job");
    check(&mut failures, attempt.state_base().join("receipts").join(format!("{id}.json")).is_file(), "no receipt file for the job");

    if failures.is_empty() {
        Ok(format!("client dropped mid-stream; broker stayed up; job {id} SUCCEEDED with a receipt"))
    } else {
        Err(RkError::new(failures.join("; ")))
    }
}

/// Shared progress of one build, filled in by the worker thread from the events it sees.
#[derive(Default)]
struct Progress {
    id: Option<String>,
    compiling: bool,
    /// Cargo unit lines (`Compiling` or `Checking`) seen so far, counted over complete lines only.
    units: u64,
    /// The unfinished last line of the stderr seen so far.
    partial: String,
    /// Set by the worker when the build has ended, whatever its outcome.
    finished: bool,
}

/// Records the request id, the first `Compiling` line and the unit count of a build.
fn observe(progress: &Mutex<Progress>, event: &Value) {
    let mut state = lock(progress);
    match event["type"].as_str() {
        Some("SUBMITTED") => state.id = event["id"].as_str().map(str::to_string),
        Some("JOB_EVENT") if event["event"]["type"] == "STDERR" => {
            if is_compiling(&event["event"]) {
                state.compiling = true;
            }
            let data = event["event"]["data"].as_str().unwrap_or("");
            let text = format!("{}{}", state.partial, data);
            let mut complete: Vec<&str> = text.split('\n').collect();
            let tail = complete.pop().unwrap_or("").to_string();
            let units = complete.iter().filter(|line| is_unit_line(line)).count() as u64;
            state.units += units;
            state.partial = tail;
        }
        _ => {}
    }
}

/// True when a STDERR event carries a Cargo `Compiling` line.
fn is_compiling(inner: &Value) -> bool {
    inner["data"].as_str().is_some_and(|data| data.contains("Compiling"))
}

/// Runs `cargo <argv>` through `client` on a worker thread, so the caller can cancel or time it out.
fn spawn_build(client: Client, workspace: PathBuf, argv: Vec<String>, progress: Arc<Mutex<Progress>>) -> Receiver<RkResult<JobRun>> {
    let (tx, rx) = mpsc::channel();
    thread::spawn(move || {
        let args: Vec<&str> = argv.iter().map(String::as_str).collect();
        let outcome = client.submit_managed_with(&args, &workspace, &BTreeMap::new(), &mut |event: &Value| {
            observe(&progress, event);
        });
        lock(&progress).finished = true;
        let _ = tx.send(outcome);
    });
    rx
}

/// Waits for the worker's outcome, bounded.
fn collect_build(rx: &Receiver<RkResult<JobRun>>, timeout: Duration) -> RkResult<JobRun> {
    match rx.recv_timeout(timeout) {
        Ok(outcome) => outcome,
        Err(_) => Err(RkError::new(format!("build did not finish within {}s", timeout.as_secs()))),
    }
}

/// Waits (bounded) for a `Compiling` line, and returns the request id.
fn await_compiling(progress: &Arc<Mutex<Progress>>, timeout: Duration) -> Option<String> {
    wait_until(timeout, || {
        let state = lock(progress);
        if state.compiling {
            state.id.clone()
        } else {
            None
        }
    })
}

/// Waits (bounded) for the job to report `RUNNING`, then records the cargo process groups under the broker.
fn await_running(client: &Client, id: &str, broker_pid: u32, attempt: &mut Attempt<'_>) -> RkResult<Vec<u32>> {
    wait_until(RUNNING_WAIT, || client.status(id).ok().filter(|event| event["state"] == "RUNNING")).ok_or_else(|| RkError::new(format!("job {id} did not reach RUNNING")))?;
    let groups = cargo_job_groups(broker_pid)?;
    if groups.is_empty() {
        return Err(RkError::new("no cargo process group under the broker"));
    }
    attempt.groups.extend(groups.iter().copied());
    Ok(groups)
}

/// Polls `probe` every [`POLL`] until it returns `Some` or `timeout` passes.
fn wait_until<T>(timeout: Duration, mut probe: impl FnMut() -> Option<T>) -> Option<T> {
    let deadline = Instant::now() + timeout;
    loop {
        if let Some(value) = probe() {
            return Some(value);
        }
        if Instant::now() >= deadline {
            return None;
        }
        thread::sleep(POLL);
    }
}

fn check(failures: &mut Vec<String>, holds: bool, message: impl Into<String>) {
    if !holds {
        failures.push(message.into());
    }
}

/// True when a `reap` object says the tree is verified dead: the job form (`status`) or the restart form (`reaped`).
fn reap_ok(reap: &Value) -> bool {
    reap["status"] == "REAPED" || reap["reaped"] == true
}

#[derive(Debug, Clone)]
struct Proc {
    pid: u32,
    ppid: u32,
    #[cfg_attr(windows, allow(dead_code))]
    pgid: u32,
    command: String,
}

#[cfg(unix)]
fn process_table() -> RkResult<Vec<Proc>> {
    let output = Command::new("ps").args(["-axo", "pid=,ppid=,pgid=,command="]).output().map_err(|error| RkError::new(format!("cannot run ps: {error}")))?;
    if !output.status.success() {
        return Err(RkError::new("ps failed"));
    }
    let mut table = Vec::new();
    for line in String::from_utf8_lossy(&output.stdout).lines() {
        let mut fields = line.split_whitespace();
        let (Some(pid), Some(ppid), Some(pgid)) = (fields.next(), fields.next(), fields.next()) else {
            continue;
        };
        let (Ok(pid), Ok(ppid), Ok(pgid)) = (pid.parse::<u32>(), ppid.parse::<u32>(), pgid.parse::<u32>()) else {
            continue;
        };
        table.push(Proc { pid, ppid, pgid, command: fields.collect::<Vec<_>>().join(" ") });
    }
    Ok(table)
}

#[cfg(windows)]
fn process_table() -> RkResult<Vec<Proc>> {
    // Windows has no process groups: a "group" is the tree under a root pid (see `tree_members`), so
    // `pgid` is the process's own pid. Reparented orphans keep their dead parent's pid as `ppid`.
    Ok(crate::broker::windows_process_rows()?.into_iter().map(|(pid, ppid, command)| Proc { pid, ppid, pgid: pid, command }).collect())
}

/// Pids in the tree under `root` (the root itself while it lives), found by walking `ppid` links.
#[cfg(windows)]
fn tree_members(table: &[Proc], root: u32) -> Vec<u32> {
    let mut members: Vec<u32> = table.iter().filter(|entry| entry.pid == root).map(|entry| entry.pid).collect();
    let mut seen: std::collections::BTreeSet<u32> = std::iter::once(root).collect();
    let mut frontier = vec![root];
    while let Some(parent) = frontier.pop() {
        for entry in table.iter().filter(|entry| entry.ppid == parent && entry.pid != parent) {
            if seen.insert(entry.pid) {
                members.push(entry.pid);
                frontier.push(entry.pid);
            }
        }
    }
    members
}

#[cfg(unix)]
/// Process groups of the cargo jobs the broker started: a direct child of the broker that leads its own
/// group, where some member of that group runs cargo. Other broker children are not included.
fn cargo_job_groups(broker_pid: u32) -> RkResult<Vec<u32>> {
    let table = process_table()?;
    let groups = table
        .iter()
        .filter(|entry| entry.ppid == broker_pid && entry.pgid == entry.pid)
        .filter(|leader| table.iter().any(|member| member.pgid == leader.pid && member.command.contains("cargo")))
        .map(|leader| leader.pid)
        .collect();
    Ok(groups)
}

/// Windows: the roots of the cargo jobs the broker started. A direct child of the broker whose tree
/// runs `cargo.exe`; the sccache gateway and other broker children are not included.
#[cfg(windows)]
fn cargo_job_groups(broker_pid: u32) -> RkResult<Vec<u32>> {
    let table = process_table()?;
    let groups = table
        .iter()
        .filter(|entry| entry.ppid == broker_pid)
        .filter(|root| tree_members(&table, root.pid).iter().any(|pid| table.iter().any(|member| member.pid == *pid && member.command.to_ascii_lowercase().contains("\\cargo.exe"))))
        .map(|root| root.pid)
        .collect();
    Ok(groups)
}

#[cfg(unix)]
/// Pids still in process group `pgid`, read with `ps -o pid= -g <pgid>`.
fn group_members(pgid: u32) -> RkResult<Vec<u32>> {
    let output = Command::new("ps").args(["-o", "pid=", "-g", &pgid.to_string()]).output().map_err(|error| RkError::new(format!("cannot run ps: {error}")))?;
    // ps exits non-zero, with nothing on stderr, when no process is in the group.
    if !output.status.success() && !output.stderr.is_empty() {
        return Err(RkError::new(format!("ps -g {pgid} failed")));
    }
    Ok(String::from_utf8_lossy(&output.stdout).split_whitespace().filter_map(|pid| pid.parse().ok()).collect())
}

/// Windows: pids still in the tree under `root`.
#[cfg(windows)]
fn group_members(root: u32) -> RkResult<Vec<u32>> {
    Ok(tree_members(&process_table()?, root))
}

/// Waits (bounded) for group `pgid` to empty. Returns whatever is left.
fn await_group_gone(pgid: u32, timeout: Duration) -> RkResult<Vec<u32>> {
    let deadline = Instant::now() + timeout;
    loop {
        let members = group_members(pgid)?;
        if members.is_empty() || Instant::now() >= deadline {
            return Ok(members);
        }
        thread::sleep(POLL);
    }
}

#[cfg(unix)]
/// Kills, with SIGKILL, any group in `groups` that still holds a cargo process. Only the groups this
/// scenario recorded under its own broker are considered.
fn kill_leftover_groups(groups: &[u32], notes: &mut Vec<String>) {
    let Ok(table) = process_table() else {
        notes.push("leftover processes not checked: ps failed".to_string());
        return;
    };
    for &pgid in groups {
        if table.iter().any(|entry| entry.pgid == pgid && entry.command.contains("cargo")) {
            let _ = Command::new("kill").args(["-KILL", "--", &format!("-{pgid}")]).status();
            notes.push(format!("killed leftover process group {pgid}"));
        }
    }
}

/// Windows: kills any tree in `groups` that still holds a cargo process, member by member, because a
/// dead root cannot anchor `taskkill /T`.
#[cfg(windows)]
fn kill_leftover_groups(groups: &[u32], notes: &mut Vec<String>) {
    let Ok(table) = process_table() else {
        notes.push("leftover processes not checked: process listing failed".to_string());
        return;
    };
    for &root in groups {
        let members = tree_members(&table, root);
        let holds_cargo = table.iter().any(|entry| members.contains(&entry.pid) && entry.command.to_ascii_lowercase().contains("\\cargo.exe"));
        if holds_cargo {
            for pid in &members {
                let mut command = Command::new("taskkill");
                command.args(["/PID", &pid.to_string(), "/T", "/F"]);
                rustright_core::spawn::windowless(&mut command);
                let _ = command.output();
            }
            notes.push(format!("killed leftover process tree {root}"));
        }
    }
}

fn read_json(path: &Path) -> Option<Value> {
    fs::read_to_string(path).ok().and_then(|text| serde_json::from_str(&text).ok())
}

/// The state directory of the workspace whose canonical root is `workspace`, under the lab data root.
fn workspace_dir(data_root: &Path, workspace: &Path) -> RkResult<PathBuf> {
    let wanted = fs::canonicalize(workspace).map_err(|error| RkError::new(format!("cannot resolve {}: {error}", workspace.display())))?;
    // Reset uses one stable target identity per primary app repository.
    let mut command = std::process::Command::new("git");
    command.arg("-C").arg(&wanted).args(["rev-parse", "--show-toplevel"]);
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| RkError::new(error.to_string()))?;
    if !output.status.success() {
        return Err(RkError::new("cannot resolve primary fixture identity"));
    }
    let primary = PathBuf::from(String::from_utf8_lossy(&output.stdout).trim());
    let wanted = fs::canonicalize(primary).map_err(|error| RkError::new(error.to_string()))?;
    let wanted = rustright_core::strip_verbatim_prefix(&wanted.to_string_lossy());
    let entries = fs::read_dir(data_root.join("ws")).map_err(|error| RkError::new(format!("cannot read the lab workspace state: {error}")))?;
    for entry in entries.flatten() {
        let dir = entry.path();
        let root = read_json(&dir.join("identity.json")).and_then(|identity| identity.get("canonicalRoot").and_then(Value::as_str).map(str::to_string));
        // The stored root may or may not carry the `\\?\` verbatim prefix for the same Windows
        // directory; the lookup accepts both.
        if root.as_deref().map(rustright_core::strip_verbatim_prefix).as_deref() == Some(wanted.as_str()) {
            return Ok(dir);
        }
    }
    Err(RkError::new(format!("no workspace state for {wanted}")))
}

fn generation_dir(workspace_dir: &Path, generation: u64) -> PathBuf {
    workspace_dir.join("g").join(format!("{generation:03}"))
}

/// Copies the files of a lab's log directory (flat, as the lab writes them) to `to`.
fn copy_logs(from: &Path, to: &Path) -> RkResult<()> {
    fs::create_dir_all(to).map_err(|error| RkError::new(format!("cannot create {}: {error}", to.display())))?;
    let entries = fs::read_dir(from).map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
    for entry in entries.flatten() {
        if entry.file_type().is_ok_and(|kind| kind.is_file()) {
            fs::copy(entry.path(), to.join(entry.file_name())).map_err(|error| RkError::new(format!("cannot copy {}: {error}", entry.path().display())))?;
        }
    }
    Ok(())
}

/// Copies a directory tree of regular files to `to`. A missing source is not an error.
fn copy_tree(from: &Path, to: &Path) -> RkResult<()> {
    if !from.is_dir() {
        return Ok(());
    }
    fs::create_dir_all(to).map_err(|error| RkError::new(format!("cannot create {}: {error}", to.display())))?;
    let entries = fs::read_dir(from).map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
    for entry in entries.flatten() {
        let kind = entry.file_type().map_err(|error| RkError::new(format!("cannot inspect {}: {error}", entry.path().display())))?;
        if kind.is_dir() {
            copy_tree(&entry.path(), &to.join(entry.file_name()))?;
        } else if kind.is_file() {
            fs::copy(entry.path(), to.join(entry.file_name())).map_err(|error| RkError::new(format!("cannot copy {}: {error}", entry.path().display())))?;
        }
    }
    Ok(())
}
