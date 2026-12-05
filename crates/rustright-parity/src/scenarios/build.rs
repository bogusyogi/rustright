//! P1 build parity, P2 warm no-op, P3 concurrent same-app builds. See docs/parity-suite.md.
//!
//! Each scenario runs once per app in the apps file. Every broker run gets its own
//! fresh lab and a clean checkout of the app at its live `HEAD`. Receipts, Cargo
//! output, events and artifact manifests go under `<out>/<scenario>/<app>/...`.
//!
//! The runner records one result per scenario id, so the per-app outcomes are
//! folded into the scenario detail and written to `<out>/<scenario>/summary.json`.

use crate::apps::{checkout_app, live_head, AppSpec};
use crate::broker::{BrokerKind, BrokerUnderTest};
use crate::client::{Client, JobRun};
use crate::lab::{write_atomic, Lab};
use crate::lab_config::{derive_config, write_lab_config, DeriveOptions};
use crate::manifest::{artifact_manifest, write_manifest};
use crate::scenario::{Ctx, Scenario, ScenarioResult};
use rustright_core::{RkError, RkResult};
use rustright_protocol::RuntimeIdentity;
use serde_json::Value;
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::thread::{self, ScopedJoinHandle};
use std::time::Duration;

/// Longest a single managed build may take before its client gives up.
const BUILD_DEADLINE: Duration = Duration::from_secs(30 * 60);

pub fn scenarios() -> Vec<Box<dyn Scenario>> {
    vec![Box::new(BuildParity), Box::new(WarmNoOp), Box::new(ConcurrentBuilds), Box::new(GitSourceAsDeclared)]
}

/// P4 (GB-114): a job's declared git source is fetched as declared, whatever the broker user's personal git configuration says.
/// The broker runs with a fixture profile whose `.gitconfig` rewrites the fixture repository to an address that does not exist (the same
/// kind of rule as a personal `url.*.insteadOf`); a locked `cargo fetch` of the git dependency must still fetch from the declared address.
struct GitSourceAsDeclared;

impl Scenario for GitSourceAsDeclared {
    fn id(&self) -> &'static str {
        "P4"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        match git_source_fetched_as_declared(ctx) {
            Ok((pass, detail)) => ScenarioResult::new(pass, detail).broker("rust").evidence(ctx.evidence_dir()),
            Err(error) => ScenarioResult::fail(format!("error: {}", error.message)),
        }
    }
}

fn git_source_fetched_as_declared(ctx: &Ctx) -> RkResult<(bool, String)> {
    let evidence = ctx.evidence_dir();
    fs::create_dir_all(&evidence).map_err(|error| RkError::new(format!("evidence {}: {error}", evidence.display())))?;
    let kind = BrokerKind::rust_sibling()?;
    let run_id = crate::lab::unique_run_id("p4-git-seal");
    let lab = Lab::create(ctx.host.clone(), &run_id)?;
    let outcome = (|| -> RkResult<(bool, String)> {
        let root = lab.run_dir().join("p4");
        let fixture = root.join("fixture-repo");
        let profile = root.join("profile");
        // A compile is admitted only from a primary checkout directly under the lab's source root.
        let workspace = lab.src_dir().join("p4-workspace");
        for dir in [&fixture.join("src"), &profile, &workspace.join("src")] {
            fs::create_dir_all(dir).map_err(|error| RkError::new(format!("{}: {error}", dir.display())))?;
        }
        // The git dependency: one crate, committed and tagged.
        write_atomic(&fixture.join("Cargo.toml"), b"[package]\nname = \"p4-fixture\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")?;
        write_atomic(&fixture.join("src").join("lib.rs"), b"pub fn fixture() -> u32 { 4 }\n")?;
        let declared = file_url(&fixture);
        let unreachable = file_url(&root.join("unreachable"));
        local_git(&fixture, &["init", "-q"], &profile)?;
        local_git(&fixture, &["add", "-A"], &profile)?;
        local_git(&fixture, &["-c", "user.name=p4", "-c", "user.email=p4@invalid", "commit", "-q", "-m", "fixture"], &profile)?;
        local_git(&fixture, &["tag", "v1"], &profile)?;
        // The personal rule, in the broker's profile only: the declared address is rewritten to one that does not exist.
        // The prefix is the declared address exactly (Cargo.toml names it with no trailing slash), so the rule matches the fetch URL.
        let rule = format!("[url \"{unreachable}\"]\n\tinsteadOf = {declared}\n");
        write_atomic(&profile.join(".gitconfig"), rule.as_bytes())?;
        // Negative proof: the rule is live for anything that reads this profile, so a pass cannot come from a missing rule.
        let key = format!("url.{unreachable}.insteadof");
        let live = local_git(&root, &["config", "--global", "--get", &key], &profile)?;
        if live.trim() != declared {
            return Ok((false, format!("the fixture rule is not live in the profile: {key} = {:?}", live.trim())));
        }
        let manifest = format!("[package]\nname = \"p4-workspace\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\np4-fixture = {{ git = \"{declared}\", tag = \"v1\" }}\n");
        write_atomic(&workspace.join("Cargo.toml"), manifest.as_bytes())?;
        write_atomic(&workspace.join("src").join("lib.rs"), b"pub fn uses() -> u32 { p4_fixture::fixture() }\n")?;
        // The lockfile is committed with the tag's exact commit, so `cargo fetch --locked` must fetch the git source and writes nothing: a job
        // that changes the snapshot's tree (a `cargo update` writing Cargo.lock) is refused by the broker's post-check.
        let fixture_commit = local_git(&fixture, &["rev-parse", "HEAD"], &profile)?;
        let lock = format!(
            "# This file is automatically @generated by Cargo.\n# It is not intended for manual editing.\nversion = 4\n\n[[package]]\nname = \"p4-fixture\"\nversion = \"0.1.0\"\nsource = \"git+{declared}?tag=v1#{}\"\n\n[[package]]\nname = \"p4-workspace\"\nversion = \"0.1.0\"\ndependencies = [\n \"p4-fixture\",\n]\n",
            fixture_commit.trim()
        );
        write_atomic(&workspace.join("Cargo.lock"), lock.as_bytes())?;
        // The fixture snapshot is a `git archive` with the host's git, and a host `core.autocrlf=true` would write CRLF that the broker's
        // sealed git reads as another tree: no file here is text to git.
        write_atomic(&workspace.join(".gitattributes"), b"* -text\n")?;
        // A submit is bound to a gate snapshot of a committed tree (gate_fixture::bind), so the workspace is a repository of its own.
        local_git(&workspace, &["init", "-q"], &profile)?;
        local_git(&workspace, &["add", "-A"], &profile)?;
        local_git(&workspace, &["-c", "user.name=p4", "-c", "user.email=p4@invalid", "commit", "-q", "-m", "workspace"], &profile)?;

        let options = DeriveOptions::default();
        let config = derive_config(&ctx.live_config()?, &lab, &options)?;
        let config_path = write_lab_config(&lab, &config)?;
        // macOS: the broker passes its own HOME to every job. Windows: a job inherits HOMEDRIVE/HOMEPATH, which Git for Windows reads
        // before USERPROFILE when HOME is unset; USERPROFILE itself stays real, since the broker's sccache gateway needs it (it exits otherwise).
        let profile_env: Vec<(&str, PathBuf)> = if cfg!(windows) {
            let text = profile.to_string_lossy().into_owned();
            let (drive, rest) = text.split_at(2);
            vec![("HOMEDRIVE", PathBuf::from(drive)), ("HOMEPATH", PathBuf::from(rest))]
        } else {
            vec![("HOME", profile.clone())]
        };
        let env: Vec<(&str, &Path)> = profile_env.iter().map(|(name, value)| (*name, value.as_path())).collect();
        let broker = BrokerUnderTest::start_with_env(kind, &lab, &config_path, &env)?;
        let job = broker.client().with_deadline(BUILD_DEADLINE).submit_managed(&["fetch", "--locked"], &workspace, &BTreeMap::new());
        let stopped = broker.stop();
        let job = job?;
        stopped?;
        write_json(&evidence.join("result.json"), &job.result)?;
        // Evidence for a snapshot post-check refusal: the snapshot the receipt names, and the committed tree's listing, kept before the lab goes.
        if let Some(error) = job.result.pointer("/receipt/error").and_then(Value::as_str) {
            if let Some(start) = error.find("the snapshot at ") {
                let rest = &error[start + "the snapshot at ".len()..];
                if let Some(end) = rest.find(" is tree ") {
                    let snapshot = PathBuf::from(rest[..end].trim_start_matches(r"\\?\"));
                    let _ = copy_dir(&snapshot, &evidence.join("snapshot"));
                }
            }
            let listing = local_git(&workspace, &["ls-tree", "-r", "-l", "HEAD"], &profile).unwrap_or_default();
            let _ = fs::write(evidence.join("committed-tree.txt"), listing);
        }
        fs::write(evidence.join("stderr.log"), &job.stderr).map_err(|error| RkError::new(format!("stderr evidence: {error}")))?;
        let sealed = job
            .result
            .pointer("/receipt/transformations")
            .and_then(Value::as_array)
            .is_some_and(|items| items.iter().any(|item| item.get("kind").and_then(Value::as_str) == Some("git-config-sealed")));
        // The rewritten address does not exist, so a fetch the rule rewrote cannot succeed: exit 0 proves the declared address was fetched.
        // (Cargo runs in the gate snapshot, not in `workspace`, so the lockfile it writes is not read here.)
        let rewritten = job.stderr.contains(&unreachable);
        let pass = job.exit_code == 0 && sealed && !rewritten;
        Ok((pass, format!("exit {}; receipt git-config-sealed {sealed}; rewritten address in output {rewritten}", job.exit_code)))
    })();
    let logs = copy_dir(lab.logs_dir(), &evidence.join("logs"));
    let removed = lab.cleanup();
    let value = outcome?;
    logs?;
    removed?;
    Ok(value)
}

/// A local path as a `file://` URL, forward slashes, as cargo and git both read it.
fn file_url(path: &Path) -> String {
    let text = path.to_string_lossy().replace('\\', "/");
    if text.starts_with('/') {
        format!("file://{text}")
    } else {
        format!("file:///{text}")
    }
}

/// git on the scenario's own fixture, reading the fixture profile and no system configuration.
fn local_git(dir: &Path, args: &[&str], profile: &Path) -> RkResult<String> {
    let mut command = std::process::Command::new("git");
    command.arg("-C").arg(dir).args(args).env("HOME", profile).env("USERPROFILE", profile).env("XDG_CONFIG_HOME", profile).env("GIT_CONFIG_NOSYSTEM", "1").env_remove("GIT_CONFIG_GLOBAL");
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| RkError::new(format!("cannot run git: {error}")))?;
    if !output.status.success() {
        return Err(RkError::new(format!("git {} failed: {}", args.join(" "), String::from_utf8_lossy(&output.stderr).trim())));
    }
    Ok(String::from_utf8_lossy(&output.stdout).into_owned())
}

/// P1: the app built through the Rust broker in a fresh lab.
struct BuildParity;

impl Scenario for BuildParity {
    fn id(&self) -> &'static str {
        "P1"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        run_per_app(ctx, p1_app, None)
    }
}

/// P2: a second build of an unchanged app on the same broker is warm.
struct WarmNoOp;

impl Scenario for WarmNoOp {
    fn id(&self) -> &'static str {
        "P2"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        run_per_app(ctx, p2_app, None)
    }
}

/// P3: builds of the same app submitted at once to the Rust broker (interface item 20): a different command line for the workspace
/// queues behind the first, and a second copy of the first is refused.
struct ConcurrentBuilds;

impl Scenario for ConcurrentBuilds {
    fn id(&self) -> &'static str {
        "P3"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        run_per_app(ctx, p3_app, Some("rust"))
    }
}

/// One app's outcome inside a scenario.
struct AppOutcome {
    app: String,
    pass: bool,
    detail: String,
    identity: Option<RuntimeIdentity>,
}

impl AppOutcome {
    fn failed(app: &str, detail: impl Into<String>) -> Self {
        Self { app: app.to_string(), pass: false, detail: detail.into(), identity: None }
    }
}

/// What one managed build left behind, read before its lab is removed.
struct Capture {
    job: JobRun,
    receipt: Value,
    target: PathBuf,
    artifacts: BTreeMap<String, String>,
    /// Checkout commit the build ran from.
    commit: String,
    identity: RuntimeIdentity,
    /// Cargo diagnostics, normalised and sorted. See [`diagnostics`].
    diagnostics: Vec<String>,
}

type AppCheck = fn(&Ctx, &AppSpec) -> RkResult<AppOutcome>;

/// Runs `check` for every app and folds the outcomes into one scenario result.
fn run_per_app(ctx: &Ctx, check: AppCheck, broker: Option<&str>) -> ScenarioResult {
    if ctx.apps.is_empty() {
        return ScenarioResult::fail("the apps file lists no apps");
    }
    let outcomes: Vec<AppOutcome> = ctx.apps.iter().map(|app| check(ctx, app).unwrap_or_else(|error| AppOutcome::failed(&app.name, format!("error: {}", error.message)))).collect();
    let pass = outcomes.iter().all(|outcome| outcome.pass);
    let detail = outcomes
        .iter()
        .map(|outcome| {
            let verdict = if outcome.pass { "pass" } else { "FAIL" };
            format!("{}: {verdict}: {}", outcome.app, outcome.detail)
        })
        .collect::<Vec<_>>()
        .join(" | ");

    let summary = ctx.evidence_dir().join("summary.json");
    let rows: Vec<Value> = outcomes.iter().map(|outcome| serde_json::json!({ "app": outcome.app, "pass": outcome.pass, "detail": outcome.detail })).collect();
    let mut result = match write_json(&summary, &Value::Array(rows)) {
        Ok(()) => ScenarioResult::new(pass, detail).evidence(&summary),
        Err(error) => ScenarioResult::new(false, format!("{detail}; summary not written: {}", error.message)),
    };
    if let [only] = ctx.apps.as_slice() {
        result = result.app(only.name.clone());
    }
    if let Some(label) = broker {
        result = result.broker(label);
    }
    if let Some(identity) = outcomes.iter().find_map(|outcome| outcome.identity.clone()) {
        result = result.runtime(identity);
    }
    for app in &ctx.apps {
        result = result.evidence(ctx.evidence_dir().join(&app.name));
    }
    result
}

/// P1 for one app: a fresh Rust-broker lab, then the exit code and artifact list.
fn p1_app(ctx: &Ctx, app: &AppSpec) -> RkResult<AppOutcome> {
    let dir = ctx.evidence_dir().join(&app.name);
    let rust = build_fresh(ctx, "P1", app, ctx.rust_broker()?, "rust", &dir.join("rust"))?;
    let (pass, detail) = judge_rust_build(&rust);
    Ok(AppOutcome { app: app.name.clone(), pass, detail, identity: Some(rust.identity.clone()) })
}

/// P2 for one app: on the Rust broker, a cold build then a warm build in the same lab.
fn p2_app(ctx: &Ctx, app: &AppSpec) -> RkResult<AppOutcome> {
    let dir = ctx.evidence_dir().join(&app.name);
    let (pass, detail, identity) = warm_on_broker(ctx, app, ctx.rust_broker()?, "rust", &dir.join("rust"))?;
    Ok(AppOutcome { app: app.name.clone(), pass, detail: format!("rust [{detail}]"), identity: Some(identity) })
}

/// P3 for one app: two concurrent builds on the Rust broker, one lab.
fn p3_app(ctx: &Ctx, app: &AppSpec) -> RkResult<AppOutcome> {
    let dir = ctx.evidence_dir().join(&app.name);
    let (first, second, generations) = in_fresh_lab(ctx, ctx.rust_broker()?, &fresh_run_id("P3", "rust", app), &dir, |broker, lab| {
        let checkout = checkout_app(app, lab)?;
        let workspace = app.workspace_in(&checkout);
        let client = broker.client().with_deadline(BUILD_DEADLINE);
        let (first, b, copy) = submit_together(&client, app, &workspace)?;
        // Whichever of the two identical requests came second is refused; the other builds.
        let (a, refused) = if is_in_progress_refusal(&first) { (copy, first) } else { (first, copy) };
        if !is_in_progress_refusal(&refused) {
            let mut result = refused.result.to_string();
            result.truncate(600);
            return Err(RkError::new(format!("an identical second build was not refused RK_APP_BUILD_IN_PROGRESS; result: {result}")));
        }
        let a = capture(a, broker, lab, &checkout)?;
        let b = capture(b, broker, lab, &checkout)?;
        save_capture(&dir.join("job-a"), &a)?;
        save_capture(&dir.join("job-b"), &b)?;
        // Counted here: the lab is removed once this closure returns.
        let generations = generation_dirs(&a.target);
        Ok((a, b, generations))
    })?;
    let (pass, detail) = judge_concurrent(&first, &second, generations);
    Ok(AppOutcome { app: app.name.clone(), pass, detail, identity: Some(first.identity.clone()) })
}

/// One cold build on `kind` in a fresh lab, with its evidence saved to `evidence`.
fn build_fresh(ctx: &Ctx, scenario: &str, app: &AppSpec, kind: BrokerKind, label: &str, evidence: &Path) -> RkResult<Capture> {
    in_fresh_lab(ctx, kind, &fresh_run_id(scenario, label, app), evidence, |broker, lab| {
        let checkout = checkout_app(app, lab)?;
        let workspace = app.workspace_in(&checkout);
        let job = submit(broker, app, &workspace)?;
        let capture = capture(job, broker, lab, &checkout)?;
        save_capture(evidence, &capture)?;
        Ok(capture)
    })
}

/// P2 on one broker. Returns `(pass, detail, identity)`.
fn warm_on_broker(ctx: &Ctx, app: &AppSpec, kind: BrokerKind, label: &str, evidence: &Path) -> RkResult<(bool, String, RuntimeIdentity)> {
    let (first, second) = in_fresh_lab(ctx, kind, &fresh_run_id("P2", label, app), evidence, |broker, lab| {
        let checkout = checkout_app(app, lab)?;
        let workspace = app.workspace_in(&checkout);
        let first = capture(submit(broker, app, &workspace)?, broker, lab, &checkout)?;
        save_capture(&evidence.join("first"), &first)?;
        let second = capture(submit(broker, app, &workspace)?, broker, lab, &checkout)?;
        save_capture(&evidence.join("second"), &second)?;
        Ok((first, second))
    })?;
    let (pass, detail) = judge_warm(&first, &second);
    Ok((pass, detail, first.identity))
}

/// Runs `body` on a fresh broker of `kind` in a fresh lab. The broker is stopped,
/// the lab logs are copied to `evidence/logs`, and the lab is removed, even when
/// `body` fails.
fn in_fresh_lab<T>(ctx: &Ctx, kind: BrokerKind, run_id: &str, evidence: &Path, body: impl FnOnce(&BrokerUnderTest, &Lab) -> RkResult<T>) -> RkResult<T> {
    let lab = Lab::create(ctx.host.clone(), run_id)?;
    let outcome = run_broker(ctx, kind, &lab, body);
    let logs = copy_dir(lab.logs_dir(), &evidence.join("logs"));
    let removed = lab.cleanup();
    let value = outcome?;
    logs?;
    removed?;
    Ok(value)
}

fn run_broker<T>(ctx: &Ctx, kind: BrokerKind, lab: &Lab, body: impl FnOnce(&BrokerUnderTest, &Lab) -> RkResult<T>) -> RkResult<T> {
    // Keep the live cache policy. The live config requires sccache, so a disabled
    // lab refuses every compile (RK_SCCACHE_UNAVAILABLE). The derived config gives
    // the lab its own gateway port.
    let options = DeriveOptions::default();
    let config = derive_config(&ctx.live_config()?, lab, &options)?;
    let config_path = write_lab_config(lab, &config)?;
    let broker = BrokerUnderTest::start(kind, lab, &config_path)?;
    let value = body(&broker, lab);
    let stopped = broker.stop();
    let value = value?;
    stopped?;
    Ok(value)
}

fn submit(broker: &BrokerUnderTest, app: &AppSpec, workspace: &Path) -> RkResult<JobRun> {
    let args: Vec<&str> = app.args.iter().map(String::as_str).collect();
    broker.client().with_deadline(BUILD_DEADLINE).submit_managed(&args, workspace, &BTreeMap::new())
}

/// Two submits at once on one client. Each thread has its own connection.
/// The app's build, the same build with `--message-format=human` (Cargo's default, so the same work under a different command line),
/// and a copy of the first, all at once.
fn submit_together(client: &Client, app: &AppSpec, workspace: &Path) -> RkResult<(JobRun, JobRun, JobRun)> {
    let args: Vec<&str> = app.args.iter().map(String::as_str).collect();
    let mut other = args.clone();
    other.push("--message-format=human");
    let env = BTreeMap::new();
    thread::scope(|scope| {
        let first: ScopedJoinHandle<'_, RkResult<JobRun>> = scope.spawn(|| client.submit_managed(&args, workspace, &env));
        let second: ScopedJoinHandle<'_, RkResult<JobRun>> = scope.spawn(|| client.submit_managed(&other, workspace, &env));
        let copy: ScopedJoinHandle<'_, RkResult<JobRun>> = scope.spawn(|| client.submit_managed(&args, workspace, &env));
        Ok((join_job(first)?, join_job(second)?, join_job(copy)?))
    })
}

/// A submit the broker refused because the same command was already in the pipeline for the workspace (interface item 20).
fn is_in_progress_refusal(job: &JobRun) -> bool {
    job.result.get("code").and_then(Value::as_str) == Some("RK_APP_BUILD_IN_PROGRESS")
}

fn join_job(handle: ScopedJoinHandle<'_, RkResult<JobRun>>) -> RkResult<JobRun> {
    handle.join().map_err(|_| RkError::new("build thread panicked"))?
}

/// Reads what a finished build left behind. Must run before the lab is removed.
fn capture(job: JobRun, broker: &BrokerUnderTest, lab: &Lab, checkout: &Path) -> RkResult<Capture> {
    let receipt = job.result.get("receipt").filter(|value| value.is_object()).cloned().ok_or_else(|| {
        let mut result = job.result.to_string();
        result.truncate(600);
        RkError::new(format!("job {:?} returned no receipt; result: {result}", job.id))
    })?;
    let target = target_of(&receipt)?;
    let artifacts = if target.is_dir() { artifact_manifest(&target)? } else { BTreeMap::new() };
    let diagnostics = diagnostics(&job.stderr, checkout, lab.run_dir());
    let commit = live_head(checkout)?;
    let identity = broker.runtime_identity().clone();
    Ok(Capture { job, receipt, target, artifacts, commit, identity, diagnostics })
}

fn target_of(receipt: &Value) -> RkResult<PathBuf> {
    receipt.get("outputDir").and_then(Value::as_str).map(PathBuf::from).ok_or_else(|| {
        RkError::new(format!(
            "receipt has no target path (state {}, exitCode {}, reason {}, outputDir {}, error {})",
            receipt.get("state").unwrap_or(&Value::Null),
            receipt.get("exitCode").unwrap_or(&Value::Null),
            receipt.get("reason").unwrap_or(&Value::Null),
            receipt.get("outputDir").unwrap_or(&Value::Null),
            receipt.get("error").unwrap_or(&Value::Null),
        ))
    })
}

fn save_capture(dir: &Path, capture: &Capture) -> RkResult<()> {
    fs::create_dir_all(dir).map_err(|error| RkError::new(format!("cannot create {}: {error}", dir.display())))?;
    write_atomic(&dir.join("stdout.txt"), capture.job.stdout.as_bytes())?;
    write_atomic(&dir.join("stderr.txt"), capture.job.stderr.as_bytes())?;
    write_json(&dir.join("result.json"), &capture.job.result)?;
    write_json(&dir.join("receipt.json"), &capture.receipt)?;
    write_json(&dir.join("events.json"), &Value::Array(capture.job.events.clone()))?;
    write_manifest(&dir.join("artifacts.json"), &capture.artifacts)
}

fn write_json(path: &Path, value: &Value) -> RkResult<()> {
    let mut text = serde_json::to_string_pretty(value).map_err(|error| RkError::new(format!("cannot encode {}: {error}", path.display())))?;
    text.push('\n');
    write_atomic(path, text.as_bytes())
}

fn copy_dir(from: &Path, to: &Path) -> RkResult<()> {
    fs::create_dir_all(to).map_err(|error| RkError::new(format!("cannot create {}: {error}", to.display())))?;
    let entries = fs::read_dir(from).map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
    for entry in entries {
        let entry = entry.map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
        let source = entry.path();
        let target = to.join(entry.file_name());
        if source.is_dir() {
            copy_dir(&source, &target)?;
        } else if source.is_file() {
            fs::copy(&source, &target).map_err(|error| RkError::new(format!("cannot copy {}: {error}", source.display())))?;
        }
    }
    Ok(())
}

/// A lab run id that is unique per call and safe as a path component.
fn fresh_run_id(scenario: &str, label: &str, app: &AppSpec) -> String {
    let app = app.name.replace('.', "-");
    crate::lab::unique_run_id(&format!("{scenario}-{label}-{app}"))
}

/// Cargo diagnostics, as recorded for a build.
///
/// Drops broker-labelled lines (`[rustright]`, `rustright:`, and the legacy `[rightkit]` and `rightkit:`), blank lines and
/// nothing else. Replaces the checkout and the lab run directory, which differ
/// between labs, with `<checkout>` and `<lab>`. Strips the duration from
/// `Finished` lines. Sorts, because parallel crates print in any order.
fn diagnostics(stderr: &str, checkout: &Path, run_dir: &Path) -> Vec<String> {
    let checkout = checkout.to_string_lossy();
    let run_dir = run_dir.to_string_lossy();
    let mut lines: Vec<String> = stderr.lines().filter(|line| !is_broker_line(line) && !line.trim().is_empty()).map(|line| normalise_line(line, &checkout, &run_dir)).collect();
    lines.sort();
    lines
}

fn is_broker_line(line: &str) -> bool {
    // legacy RightKit spelling: removed by task L-1
    line.starts_with("[rightkit]") || line.starts_with("rightkit:") || line.starts_with("[rustright]") || line.starts_with("rustright:")
}

fn normalise_line(line: &str, checkout: &str, run_dir: &str) -> String {
    let mut text = line.replace(checkout, "<checkout>").replace(run_dir, "<lab>");
    if text.trim_start().starts_with("Finished") {
        if let Some(at) = text.find(" in ") {
            text.truncate(at);
            text.push_str(" in <time>");
        }
    }
    text
}

/// A Cargo line that means a crate was compiled or checked again.
fn is_recompile(line: &str) -> bool {
    let line = line.trim_start();
    line.starts_with("Compiling ") || line.starts_with("Checking ")
}

/// P1 verdict with the Rust broker alone: the build must exit 0. The artifact list is recorded.
fn judge_rust_build(rust: &Capture) -> (bool, String) {
    let artifacts: Vec<&str> = rust.artifacts.keys().map(String::as_str).collect();
    let listing = if artifacts.is_empty() { "no final artifacts (a check build produces none)".to_string() } else { format!("{} artifacts {artifacts:?}", artifacts.len()) };
    let detail = format!("rust-only: exit {}; commit {}; {listing}", rust.job.exit_code, rust.commit);
    (rust.job.exit_code == 0, detail)
}

/// P2 verdict: the first build is cold, the second is warm, both exit 0, and the
/// second recompiles nothing.
fn judge_warm(first: &Capture, second: &Capture) -> (bool, String) {
    let mut problems = Vec::new();
    for (label, capture) in [("first", first), ("second", second)] {
        if capture.job.exit_code != 0 {
            problems.push(format!("{label} build exited {}", capture.job.exit_code));
        }
    }
    let first_compiles = first.diagnostics.iter().filter(|line| is_recompile(line)).count();
    if first_compiles == 0 {
        problems.push("fresh lab's first build compiled no units".into());
    }
    if first.target != second.target || first.receipt["generation"] != second.receipt["generation"] {
        problems.push("repeat changed target or generation".into());
    }
    if first.artifacts != second.artifacts {
        problems.push("unchanged repeat changed final artifact bytes".into());
    }
    if first.receipt["gate"]["snapshotUnchanged"] != true || second.receipt["gate"]["snapshotUnchanged"] != true {
        problems.push("build lost post-job snapshot proof".into());
    }
    let recompiled = second.diagnostics.iter().filter(|line| is_recompile(line)).count();
    if recompiled > 0 {
        problems.push(format!("second build recompiled {recompiled} crates"));
    }
    let summary = format!("first build compiled {first_compiles} units; repeat recompiled {recompiled}; same target/artifact bytes; exit {}/{}", first.job.exit_code, second.job.exit_code);
    if problems.is_empty() {
        (true, summary)
    } else {
        (false, format!("{}; {summary}", problems.join("; ")))
    }
}

/// P3 verdict. The builds overlap, the later one starts only after the earlier one
/// finishes, it reports a queue time, both share one generation, and that generation
/// is the only one in the lab. Times come from the receipts, so the verdict does not
/// depend on the order the client saw events.
fn judge_concurrent(a: &Capture, b: &Capture, generations: Option<usize>) -> (bool, String) {
    let mut problems = Vec::new();
    for (label, capture) in [("a", a), ("b", b)] {
        if capture.job.exit_code != 0 {
            problems.push(format!("build {label} exited {}", capture.job.exit_code));
        }
    }
    let (early, late) = if receipt_ms(&a.receipt, "terminalAt") <= receipt_ms(&b.receipt, "terminalAt") { (a, b) } else { (b, a) };
    let early_end = receipt_ms(&early.receipt, "terminalAt");
    let late_submitted = receipt_ms(&late.receipt, "submittedAt");
    let late_run = late.receipt.get("runMs").and_then(Value::as_u64);
    let late_start = match (receipt_ms(&late.receipt, "terminalAt"), late_run) {
        (Some(end), Some(run)) => end.checked_sub(run),
        _ => None,
    };
    let queue = late.receipt.get("queueMs").and_then(Value::as_u64);

    match (early_end, late_submitted) {
        (Some(end), Some(submitted)) if submitted < end => {}
        _ => problems.push("the second build was submitted after the first finished, so no queueing was exercised".into()),
    }
    match (late_start, early_end) {
        (Some(start), Some(end)) if start >= end => {}
        (Some(start), Some(end)) => problems.push(format!("the second build started at {start} before the first finished at {end}: workspace exclusion broke")),
        _ => problems.push("the receipts carry no start or terminal times".into()),
    }
    if queue.unwrap_or(0) == 0 {
        problems.push("the second build reports no queue time".into());
    }

    let generation_a = a.receipt.get("generation").filter(|value| !value.is_null());
    let generation_b = b.receipt.get("generation").filter(|value| !value.is_null());
    if generation_a.is_none() || generation_a != generation_b {
        problems.push(format!("builds do not share one generation: {generation_a:?} vs {generation_b:?}"));
    }
    if a.target != b.target {
        problems.push("builds wrote to different targets".into());
    }
    if generations != Some(1) {
        problems.push(format!("expected one generation directory in the lab, found {generations:?}"));
    }

    let summary = format!(
        "first finished at {}; second queued {} ms and started at {}; one generation (dirs {generations:?}); exit {}/{}",
        early_end.map_or("?".to_string(), |ms| ms.to_string()),
        queue.map_or("?".to_string(), |ms| ms.to_string()),
        late_start.map_or("?".to_string(), |ms| ms.to_string()),
        a.job.exit_code,
        b.job.exit_code,
    );
    if problems.is_empty() {
        (true, summary)
    } else {
        (false, format!("{}; {summary}", problems.join("; ")))
    }
}

/// Epoch milliseconds of a receipt's ISO timestamp field.
fn receipt_ms(receipt: &Value, field: &str) -> Option<u64> {
    receipt.get(field).and_then(Value::as_str).and_then(iso_ms)
}

/// The number of directories under `<directory>/g`, for a target at `<directory>/g/<gen>/<leaf>`.
fn generation_dirs(target: &Path) -> Option<usize> {
    let generations = target.parent()?.parent()?;
    let entries = fs::read_dir(generations).ok()?;
    Some(entries.filter_map(Result::ok).filter(|entry| entry.path().is_dir()).count())
}

/// Parses `YYYY-MM-DDTHH:MM:SS.mmmZ` (the broker's format) to epoch milliseconds.
fn iso_ms(text: &str) -> Option<u64> {
    if text.len() != 24 || !text.ends_with('Z') || text.as_bytes()[19] != b'.' {
        return None;
    }
    let number = |range: std::ops::Range<usize>| -> Option<i64> { text.get(range)?.parse().ok() };
    let year = number(0..4)?;
    let month = number(5..7)?;
    let day = number(8..10)?;
    let hour = number(11..13)?;
    let minute = number(14..16)?;
    let second = number(17..19)?;
    let millis = number(20..23)?;
    if !(1..=12).contains(&month) || !(1..=31).contains(&day) || hour > 23 || minute > 59 || second > 60 {
        return None;
    }
    let seconds = days_from_civil(year, month, day) * 86_400 + hour * 3_600 + minute * 60 + second;
    u64::try_from(seconds * 1_000 + millis).ok()
}

/// Days since 1970-01-01 of a proleptic Gregorian date (Howard Hinnant's algorithm).
fn days_from_civil(year: i64, month: i64, day: i64) -> i64 {
    let year = if month <= 2 { year - 1 } else { year };
    let era = year.div_euclid(400);
    let year_of_era = year - era * 400;
    let month_index = (month + 9) % 12;
    let day_of_year = (153 * month_index + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    era * 146_097 + day_of_era - 719_468
}
