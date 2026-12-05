//! Reset regressions against BrokerUnderTest, real Cargo & a committed fixture.
//!
//! Adrian: "Then discuss this with fab & get back to the reset plan. Fix only what blocks it,
//! then finish the simpler gate/broker. I don't want another endless loop patching stuff
//! we're supposed to delete."

use crate::client::exchange;
use crate::lab::write_atomic;
use crate::{derive_config, write_lab_config, BrokerUnderTest, Client, Ctx, DeriveOptions, Scenario, ScenarioResult};
use rustright_core::{ProcessIdentity, RkError, RkResult};
use rustright_process::{identity_state, node_identity_token, process_identity, IdentityState};
use rustright_protocol::{BrokerRequest, JobIdRequest, ManagedAgentJob, SnapshotOwner, SnapshotStatusRequest, SubmitRequest, BUILD_CONTROL_PROTOCOL};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

const JOB_BOUND: Duration = Duration::from_secs(300);
const REAP_BOUND: Duration = Duration::from_secs(30);

#[derive(Clone, Copy)]
enum Case {
    ClassA,
    Warm,
    Restart,
    OwnerDeath,
}

struct Reset(Case);

pub fn scenarios() -> Vec<Box<dyn Scenario>> {
    vec![Box::new(Reset(Case::ClassA)), Box::new(Reset(Case::Warm)), Box::new(Reset(Case::Restart)), Box::new(Reset(Case::OwnerDeath))]
}

impl Scenario for Reset {
    fn id(&self) -> &'static str {
        match self.0 {
            Case::ClassA => "RESET-A",
            Case::Warm => "RESET-W",
            Case::Restart => "RESET-C",
            Case::OwnerDeath => "RESET-O",
        }
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        let outcome = (|| {
            let mut fixture = Fixture::new(ctx)?;
            match self.0 {
                Case::ClassA => class_a_refuses(&mut fixture),
                Case::Warm => warm_repeat(&mut fixture),
                Case::Restart => cancel_restart(&mut fixture, ctx),
                Case::OwnerDeath => owner_death(&mut fixture),
            }
        })();
        match outcome {
            Ok(detail) => ScenarioResult::pass(detail).broker("rust").evidence(ctx.evidence_dir()),
            Err(error) => ScenarioResult::fail(error.message).broker("rust").evidence(ctx.evidence_dir()),
        }
    }
}

struct Owner(Child);
impl Drop for Owner {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

struct Fixture {
    broker: Option<BrokerUnderTest>,
    owner: Owner,
    primary: PathBuf,
    snapshot: PathBuf,
    class_a: PathBuf,
    control: PathBuf,
    commit: String,
    tree: String,
    repo_key: String,
    evidence: PathBuf,
    receipts: PathBuf,
    config_path: PathBuf,
}

impl Drop for Fixture {
    fn drop(&mut self) {
        // Broker containment reaps fixture's real build script & its leaf on every error path.
        if let Some(broker) = self.broker.take() {
            let _ = broker.stop();
        }
    }
}

impl Fixture {
    fn new(ctx: &Ctx) -> RkResult<Self> {
        let lab = ctx.lab()?;
        fs::create_dir_all(lab.src_dir()).map_err(io)?;
        let primary = lab.src_dir().join("reset-fixture");
        let control = lab.logs_dir().join("reset-control");
        fs::create_dir_all(primary.join("src")).map_err(io)?;
        fs::create_dir_all(&control).map_err(io)?;
        let primary = fs::canonicalize(primary).map_err(io)?;
        let control = fs::canonicalize(control).map_err(io)?;
        fs::write(primary.join("Cargo.toml"), "[package]\nname = \"reset-contract-fixture\"\nversion = \"0.1.0\"\nedition = \"2021\"\n[workspace]\n[profile.release]\npanic = \"unwind\"\n")
            .map_err(io)?;
        fs::write(primary.join("Cargo.lock"), "version = 4\n\n[[package]]\nname = \"reset-contract-fixture\"\nversion = \"0.1.0\"\n").map_err(io)?;
        let library = format!(
            "pub fn answer() -> u32 {{ 42 }}\n#[test]\nfn receipt_fixture_test() {{ std::fs::write({:?}, b\"ran\").unwrap(); assert_eq!(answer(), 42); }}\n",
            control.join("tests-ran").to_string_lossy()
        );
        fs::write(primary.join("src/lib.rs"), library).map_err(io)?;
        let build_script = BUILD_SCRIPT.replace("__CONTROL__", &format!("{:?}", control.to_string_lossy()));
        fs::write(primary.join("build.rs"), build_script).map_err(io)?;
        git(&primary, &["init", "--initial-branch=main"])?;
        git(&primary, &["add", "--all"])?;
        git(&primary, &["-c", "user.name=Reset fixture", "-c", "user.email=reset-fixture@invalid", "-c", "core.hooksPath=", "commit", "--no-gpg-sign", "-m", "Reset parity fixture"])?;
        let commit = git(&primary, &["rev-parse", "HEAD"])?;
        let tree = git(&primary, &["rev-parse", "HEAD^{tree}"])?;
        let repo_key = hex::encode(Sha256::digest(primary.to_string_lossy().as_bytes()))[..16].to_owned();
        let snapshots = lab.data_root().join("snapshots");
        let snapshot = snapshots.join(&repo_key);
        fs::create_dir_all(&snapshot).map_err(io)?;
        // Export actual committed bytes; no copy of broker/gate implementation or alternate broker.
        let archive = git_command(&primary).args(["archive", "--format=tar", "HEAD"]).stdout(Stdio::piped()).spawn().map_err(io)?;
        let mut archive = archive;
        let tar = quiet_command("tar").args(["-xf", "-", "-C"]).arg(&snapshot).stdin(archive.stdout.take().ok_or_else(|| RkError::new("git archive had no stdout"))?).output().map_err(io)?;
        require(tar.status.success() && archive.wait().map_err(io)?.success(), "cannot export committed fixture snapshot")?;
        let snapshot = fs::canonicalize(snapshot).map_err(io)?;
        let state = snapshots.join(format!("{repo_key}.state.json"));
        save(&state, &json!({"schema":"rightkit.snapshot-state/1", "repo":primary, "repoKey":repo_key, "commit":commit, "tree":tree}))?;
        // Real independent gate owner; production identity helper defines lock birth format.
        let owner = Owner(quiet_command("node").args(["-e", "setInterval(() => {}, 1000)"]).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null()).spawn().map_err(io)?);
        let identity = node_identity_token(owner.0.id()).ok_or_else(|| RkError::new("cannot prove fixture gate owner's birth identity"))?;
        save(&snapshots.join(format!("{repo_key}.lock")), &json!({"pid":owner.0.id(), "identity":identity, "commit":commit, "token":uuid::Uuid::new_v4().to_string()}))?;
        let class_a = lab.logs_dir().join("reset-class-a.json");
        save(&class_a, &verdict(&commit, &tree, &repo_key, "."))?;
        let mut config = derive_config(&ctx.live_config()?, lab, &DeriveOptions::default())?;
        config["buildRules"]["primaryCheckoutRoots"] = json!([fs::canonicalize(lab.src_dir()).map_err(io)?]);
        config["buildRules"]["oneBuildPerRepository"] = json!(true);
        let config_path = write_lab_config(lab, &config)?;
        let receipts = PathBuf::from(config["broker"]["receiptsDir"].as_str().ok_or_else(|| RkError::new("lab receiptsDir is missing"))?);
        let broker = BrokerUnderTest::start(ctx.rust_broker()?, lab, &config_path)?;
        Ok(Self { broker: Some(broker), owner, primary, snapshot, class_a, control, commit, tree, repo_key, evidence: ctx.evidence_dir(), receipts, config_path })
    }

    fn client(&self) -> Client {
        self.broker.as_ref().expect("running broker").client().with_deadline(JOB_BOUND)
    }

    fn submit(&self, label: &str, argv: &[&str]) -> RkResult<(String, Value)> {
        let client = self.client();
        let id = uuid::Uuid::new_v4().to_string();
        let mut job = client.managed_request(argv, &self.snapshot, &BTreeMap::new())?;
        job.gate_commit = Some(self.commit.clone());
        job.class_a = Some(self.class_a.to_string_lossy().into_owned());
        match label {
            "absent-markers" => {
                job.gate_commit = None;
                job.class_a = None;
            }
            "missing-verdict" => job.class_a = None,
            "missing-commit" => job.gate_commit = None,
            "legacy-markers" => {
                let mut raw = serde_json::to_value(&job).map_err(|error| RkError::new(error.to_string()))?;
                raw["callingGate"] = json!("legacy-trusted-entry");
                raw["commit"] = json!({"sha":self.commit,"tree":self.tree});
                raw["snapshot"] = json!({"path":self.snapshot});
                raw["grant"] = json!({"id":"legacy-grant"});
                raw["gateCommit"] = Value::Null;
                raw["classA"] = Value::Null;
                job = serde_json::from_value(raw).map_err(|error| RkError::new(error.to_string()))?;
            }
            _ => {}
        }
        let request =
            BrokerRequest::Submit(SubmitRequest { protocol: BUILD_CONTROL_PROTOCOL.into(), runtime: client.runtime().clone(), id: Some(id.clone()), job: ManagedAgentJob::ManagedAgent(job) });
        let mut events = Vec::new();
        let response = exchange(client.endpoint(), client.runtime(), &request, &["SUBMITTED", "RESULT"], Instant::now() + JOB_BOUND, &mut |event| events.push(event.clone()))?;
        save(&self.evidence.join(format!("{label}-submission.json")), &json!({"requestId":id, "response":response, "events":events}))?;
        Ok((id, response))
    }

    fn watch(&self, label: &str, id: &str) -> RkResult<Value> {
        let client = self.client();
        let request = BrokerRequest::Watch(JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.into(), runtime: client.runtime().clone(), id: id.into() });
        let mut events = Vec::new();
        let result = exchange(client.endpoint(), client.runtime(), &request, &["RESULT"], Instant::now() + JOB_BOUND, &mut |event| events.push(event.clone()))?;
        save(&self.evidence.join(format!("{label}-result.json")), &json!({"result":result, "events":events}))?;
        Ok(result)
    }

    fn receipt(&self, label: &str, id: &str) -> RkResult<Value> {
        let path = self.receipts.join(format!("{id}.json"));
        let receipt =
            await_value(JOB_BOUND, || fs::read(&path).ok().and_then(|bytes| serde_json::from_slice::<Value>(&bytes).ok())).ok_or_else(|| RkError::new(format!("no terminal receipt for {id}")))?;
        save(&self.evidence.join(format!("{label}-receipt.json")), &receipt)?;
        Ok(receipt)
    }

    fn snapshot_status(&self, owner: &SnapshotOwner) -> RkResult<Value> {
        let client = self.client();
        let request = BrokerRequest::SnapshotStatus(SnapshotStatusRequest {
            protocol: BUILD_CONTROL_PROTOCOL.into(),
            runtime: client.runtime().clone(),
            snapshot: self.snapshot.to_string_lossy().into_owned(),
            owner: owner.clone(),
        });
        exchange(client.endpoint(), client.runtime(), &request, &["SNAPSHOT_STATUS"], Instant::now() + REAP_BOUND, &mut |_| {})
    }

    fn held_tree(&self) -> RkResult<Vec<ProcessIdentity>> {
        let path = self.control.join("held-pids.json");
        let pids: Vec<u32> = await_value(JOB_BOUND, || fs::read(&path).ok().and_then(|bytes| serde_json::from_slice(&bytes).ok()))
            .ok_or_else(|| RkError::new("real fixture build script never reached hold barrier"))?;
        let identities: Vec<_> = pids.into_iter().map(process_identity).collect();
        require(
            identities.len() == 2 && identities.iter().all(|identity| identity.start_time_ms.is_some() && identity_state(identity) == IdentityState::Same),
            "cannot prove held build-script/leaf identities",
        )?;
        save(&self.evidence.join("held-tree.json"), &json!(identities))?;
        Ok(identities)
    }
}

fn class_a_refuses(fixture: &mut Fixture) -> RkResult<String> {
    for label in [
        "absent-markers",
        "missing-verdict",
        "missing-commit",
        "legacy-markers",
        "red",
        "wrong-commit",
        "wrong-tree",
        "missing-schema",
        "wrong-schema",
        "wrong-repository",
        "wrong-workspace",
        "unnormalized-workspace",
        "empty-scans",
        "duplicate-scans",
        "missing-file",
        "invalid-json",
    ] {
        let mut proof = verdict(&fixture.commit, &fixture.tree, &fixture.repo_key, ".");
        match label {
            "red" => proof["scans"][0]["status"] = json!("fail"),
            "wrong-commit" => proof["commit"] = json!("0".repeat(fixture.commit.len())),
            "wrong-tree" => proof["tree"] = json!("0".repeat(fixture.tree.len())),
            "missing-schema" => {
                proof.as_object_mut().expect("verdict object").remove("schema");
            }
            "wrong-schema" => proof["schema"] = json!("rightkit.class-a-verdict/2"),
            "wrong-repository" => proof["repoKey"] = json!("0".repeat(16)),
            "wrong-workspace" => proof["workspace"] = json!("src"),
            "unnormalized-workspace" => proof["workspace"] = json!("./"),
            "empty-scans" => proof["scans"] = json!([]),
            "duplicate-scans" => proof["scans"] = json!([{"id":"reset-fixture","status":"pass"}, {"id":"reset-fixture","status":"pass"}]),
            "missing-file" | "invalid-json" | "absent-markers" | "missing-verdict" | "missing-commit" | "legacy-markers" => {}
            _ => unreachable!(),
        }
        save(&fixture.class_a, &proof)?;
        if label == "missing-file" {
            fs::remove_file(&fixture.class_a).map_err(io)?;
        } else if label == "invalid-json" {
            fs::write(&fixture.class_a, b"not-json").map_err(io)?;
        }
        let (id, result) = fixture.submit(label, &["build", "--lib"])?;
        let expected = if label == "missing-commit" { "RK_GATE_REQUEST" } else { "RK_CLASS_A_INVALID" };
        require(result["type"] == "RESULT" && result["status"] == "REJECTED" && result["code"] == expected, format!("{label} Class A was not refused: {result}"))?;
        let receipt = fixture.receipt(label, &id)?;
        require(receipt["processOwnership"].is_null(), format!("{label} refusal recorded a spawned process"))?;
    }
    require(!fixture.control.join("starts").exists(), "rejected Class A reached real build script")?;
    require(!fixture.primary.join("target").exists() && !fixture.snapshot.join("target").exists(), "rejected Class A created local target")?;
    Ok("absent, legacy-looking, red, malformed & wrongly bound Class A verdicts refused before real process spawn".into())
}

fn warm_repeat(fixture: &mut Fixture) -> RkResult<String> {
    let (first_id, admitted) = fixture.submit("first", &["build", "--lib"])?;
    require(admitted["type"] == "SUBMITTED", format!("valid request refused: {admitted}"))?;
    require(fixture.watch("first", &first_id)?["exitCode"] == 0, "first real fixture compile failed")?;
    let first = fixture.receipt("first", &first_id)?;
    let output = PathBuf::from(first["outputDir"].as_str().ok_or_else(|| RkError::new("successful reset receipt has no outputDir"))?);
    let artifact = find_rlib(&output).ok_or_else(|| RkError::new("real fixture rlib missing from pinned target"))?;
    let modified = fs::metadata(&artifact).map_err(io)?.modified().map_err(io)?;
    let digest = hex::encode(Sha256::digest(fs::read(&artifact).map_err(io)?));
    let (second_id, admitted) = fixture.submit("second", &["build", "--lib", "--message-format=json"])?;
    require(admitted["type"] == "SUBMITTED" && first_id != second_id, "distinct repeat was not admitted as its own request")?;
    require(fixture.watch("second", &second_id)?["exitCode"] == 0, "warm real fixture repeat failed")?;
    let second = fixture.receipt("second", &second_id)?;
    require(first["outputDir"] == second["outputDir"], "repeat selected a different target namespace")?;
    require(first["gate"]["snapshotUnchanged"] == true && second["gate"]["snapshotUnchanged"] == true, "snapshot identity did not survive both jobs")?;
    require(
        fs::metadata(&artifact).map_err(io)?.modified().map_err(io)? == modified && hex::encode(Sha256::digest(fs::read(&artifact).map_err(io)?)) == digest,
        "warm repeat rewrote fixture artifact",
    )?;
    require(fs::read_to_string(fixture.control.join("starts")).map_err(io)?.lines().count() == 1, "unchanged repeat reran fixture build script")?;
    require(git(&fixture.primary, &["status", "--porcelain"])?.is_empty(), "compile changed primary checkout")?;
    require(!fixture.primary.join("target").exists() && !fixture.snapshot.join("target").exists(), "compile created a local target")?;
    save(&fixture.evidence.join("warm-proof.json"), &json!({"first":first_id, "second":second_id, "outputDir":output, "artifact":artifact, "sha256":digest}))?;
    // Exercise both broker-added and already-present --no-run: receipt completeness cannot depend on an argv rewrite.
    for (label, argv) in [("tests-default", vec!["test", "--lib"]), ("tests-explicit-no-run", vec!["test", "--lib", "--no-run"])] {
        let (id, admitted) = fixture.submit(label, &argv)?;
        require(admitted["type"] == "SUBMITTED", format!("{label} request refused: {admitted}"))?;
        let result = fixture.watch(label, &id)?;
        require(result["exitCode"] == 0 && result["testState"] == "COMPILED_READY_FOR_TESTING" && result["testsExecuted"] == false, format!("{label} did not report compile-only success: {result}"))?;
        let receipt = fixture.receipt(label, &id)?;
        require(receipt["outputDir"] == first["outputDir"] && receipt["gate"]["snapshotUnchanged"] == true, format!("{label} lost warm target or snapshot binding"))?;
        let executables = receipt["testExecutables"].as_array().filter(|rows| !rows.is_empty()).ok_or_else(|| RkError::new(format!("{label} has no receipt-listed test executable")))?;
        let output_root = fs::canonicalize(&output).map_err(io)?;
        for executable in executables {
            let path = Path::new(executable["path"].as_str().ok_or_else(|| RkError::new("test executable has no path"))?);
            require(path.is_absolute() && fs::canonicalize(path).map_err(io)?.starts_with(&output_root), "test executable escaped pinned output")?;
            let bytes = fs::read(path).map_err(io)?;
            require(executable["bytes"].as_u64() == Some(bytes.len() as u64) && executable["sha256"] == hex::encode(Sha256::digest(&bytes)), "test executable bytes differ from receipt")?;
            require(
                executable["target"] == "reset_contract_fixture" && executable["kind"] == "lib" && executable["package_id"].as_str().is_some_and(|id| id.contains("reset-contract-fixture")),
                "receipt names another test target",
            )?;
        }
        require(!fixture.control.join("tests-ran").exists(), "broker executed tests instead of only compiling them")?;
    }
    require(git(&fixture.primary, &["status", "--porcelain"])?.is_empty(), "test compile changed primary checkout")?;
    require(!fixture.primary.join("target").exists() && !fixture.snapshot.join("target").exists(), "test compile created a local target")?;
    // A changed snapshot must fail post-job verification while preserving actual executed exit.
    let source = fixture.snapshot.join("src/lib.rs");
    let mut bytes = fs::read(&source).map_err(io)?;
    bytes.extend_from_slice(b"\n// Deliberate snapshot mutation for post-job refusal.\n");
    fs::write(&source, bytes).map_err(io)?;
    let (changed_id, admitted) = fixture.submit("changed-snapshot", &["build", "--lib"])?;
    require(admitted["type"] == "SUBMITTED", format!("post-job mutation fixture did not reach real compile: {admitted}"))?;
    let changed_result = fixture.watch("changed-snapshot", &changed_id)?;
    let changed = fixture.receipt("changed-snapshot", &changed_id)?;
    require(changed_result["exitCode"] == 125 && changed_result["status"] == "FAILED", "changed snapshot did not fail caller outcome")?;
    require(changed["exit"] == 0 && changed["exitCode"] == 0 && changed["gate"]["snapshotUnchanged"] == false, "post-job failure overwrote actual process exit or accepted changed snapshot")?;
    require(changed["postChecks"]["failed"].as_array().is_some_and(|rows| rows.iter().any(|row| row == "snapshot")), "changed snapshot has no failed post-job check")?;
    Ok("real requests reused warm target; implicit/explicit no-run compiles listed hashed executables; changed snapshot failed after successful process exit".into())
}

fn cancel_restart(fixture: &mut Fixture, ctx: &Ctx) -> RkResult<String> {
    fs::write(fixture.control.join("hold"), b"hold").map_err(io)?;
    let (running, admitted) = fixture.submit("running", &["build", "--lib"])?;
    require(admitted["type"] == "SUBMITTED", "running request was refused")?;
    let identities = fixture.held_tree()?;
    let (queued, admitted) = fixture.submit("queued", &["build", "--lib", "--message-format=json"])?;
    require(admitted["type"] == "SUBMITTED", "different queued request was refused")?;
    let queued_state = fixture.client().status(&queued)?;
    require(queued_state["state"] == "QUEUED", format!("second app command did not queue: {queued_state}"))?;
    let cancelled = fixture.client().cancel(&queued)?;
    save(&fixture.evidence.join("queued-cancel-request.json"), &cancelled)?;
    require(cancelled["type"] == "CANCEL_REQUESTED", format!("queued cancel was refused: {cancelled}"))?;
    require(fixture.receipt("queued-before-restart", &queued)?["state"] == "CANCELLED", "explicit queued cancel did not become terminal")?;
    fixture.broker.take().expect("running broker").stop()?;
    fixture.broker = Some(BrokerUnderTest::start(ctx.rust_broker()?, ctx.lab()?, &fixture.config_path)?);
    for (label, id) in [("running", &running), ("queued", &queued)] {
        let receipt = fixture.receipt(label, id)?;
        require(receipt["state"] == "CANCELLED", format!("restart did not retain terminal cancellation for {label}: {receipt}"))?;
        require(fixture.client().status(id)?["state"] == "CANCELLED", "restart revived canceled request")?;
    }
    tree_gone(&identities)?;
    require(fs::read_to_string(fixture.control.join("starts")).map_err(io)?.lines().count() == 1, "restart replayed canceled compile")?;
    let listed = fixture.client().list()?;
    save(&fixture.evidence.join("after-restart-list.json"), &listed)?;
    for id in [&running, &queued] {
        require(!contains_live_id(&listed, id), "restart lists canceled request as live")?;
    }
    Ok("explicit queued cancel & running shutdown stayed canceled after restart; real tree reaped & neither request replayed".into())
}

fn owner_death(fixture: &mut Fixture) -> RkResult<String> {
    fs::write(fixture.control.join("hold"), b"hold").map_err(io)?;
    let (id, admitted) = fixture.submit("owner-loss", &["build", "--lib"])?;
    require(admitted["type"] == "SUBMITTED", "owner-loss request was refused")?;
    let identities = fixture.held_tree()?;
    let owner: SnapshotOwner = serde_json::from_slice(&fs::read(fixture.snapshot.with_extension("lock")).map_err(io)?).map_err(|error| RkError::new(error.to_string()))?;
    let held = fixture.snapshot_status(&owner)?;
    save(&fixture.evidence.join("snapshot-status-held.json"), &held)?;
    require(held["state"] != "IDLE", "snapshot status allowed reclaim while its real holder and compile were live")?;
    fixture.owner.0.kill().map_err(io)?;
    fixture.owner.0.wait().map_err(io)?;
    let result = fixture.watch("owner-loss", &id)?;
    let receipt = fixture.receipt("owner-loss", &id)?;
    require(result["status"] == "CANCELLED" && receipt["state"] == "CANCELLED", "gate owner death did not cancel running request")?;
    require(receipt["reap"]["reaped"] == true, "owner-loss receipt lacks positive process-tree reap proof")?;
    tree_gone(&identities)?;
    let idle = await_value(REAP_BOUND, || fixture.snapshot_status(&owner).ok().filter(|reply| reply["state"] == "IDLE"))
        .ok_or_else(|| RkError::new("broker did not prove dead holder's snapshot idle after terminal receipt and process-tree shutdown"))?;
    require(idle["schema"] == "rustright.snapshot-status/1" && idle["snapshot"] == json!(fixture.snapshot) && idle["owner"] == json!(owner), "snapshot idle proof was not bound to its queried owner")?;
    save(&fixture.evidence.join("snapshot-status-idle.json"), &idle)?;
    let mut changed_owner = owner;
    changed_owner.token.push_str("-stale");
    let changed = fixture.snapshot_status(&changed_owner)?;
    save(&fixture.evidence.join("snapshot-status-mismatched-owner.json"), &changed)?;
    require(changed["state"] == "UNKNOWN", "snapshot status allowed a mismatched lock token")?;
    Ok("real gate owner exit canceled held compile; tree disappeared, exact dead owner became IDLE, wrong owner stayed UNKNOWN".into())
}

fn verdict(commit: &str, tree: &str, repo_key: &str, workspace: &str) -> Value {
    json!({"schema":"rightkit.class-a-verdict/1", "commit":commit, "tree":tree, "repoKey":repo_key, "workspace":workspace, "status":"pass", "scans":[{"id":"reset-fixture","status":"pass"}]})
}
fn io(error: std::io::Error) -> RkError {
    RkError::new(error.to_string())
}
fn require(holds: bool, message: impl Into<String>) -> RkResult<()> {
    if holds {
        Ok(())
    } else {
        Err(RkError::new(message))
    }
}
fn save(path: &Path, value: &Value) -> RkResult<()> {
    write_atomic(path, &serde_json::to_vec_pretty(value).map_err(|error| RkError::new(error.to_string()))?)
}

fn quiet_command(program: &str) -> Command {
    #[allow(unused_mut)]
    let mut command = Command::new(program);
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        command.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
    }
    command
}
fn git_command(primary: &Path) -> Command {
    let mut command = quiet_command("git");
    command.current_dir(primary).env_remove("GIT_DIR").env_remove("GIT_WORK_TREE").env_remove("GIT_INDEX_FILE").env_remove("GIT_CONFIG_COUNT").env_remove("GIT_OBJECT_DIRECTORY");
    command
}
fn git(primary: &Path, args: &[&str]) -> RkResult<String> {
    let output = git_command(primary).args(args).output().map_err(io)?;
    require(output.status.success(), format!("fixture git failed: {}", String::from_utf8_lossy(&output.stderr)))?;
    Ok(String::from_utf8_lossy(&output.stdout).trim().to_owned())
}
fn await_value<T>(bound: Duration, mut probe: impl FnMut() -> Option<T>) -> Option<T> {
    let deadline = Instant::now() + bound;
    loop {
        if let Some(value) = probe() {
            return Some(value);
        }
        if Instant::now() >= deadline {
            return None;
        }
        thread::sleep(Duration::from_millis(100));
    }
}
fn tree_gone(identities: &[ProcessIdentity]) -> RkResult<()> {
    require(
        await_value(REAP_BOUND, || identities.iter().all(|identity| matches!(identity_state(identity), IdentityState::Gone | IdentityState::Reused)).then_some(())).is_some(),
        "fixture process identity survived broker's terminal cancellation",
    )
}
fn contains_live_id(value: &Value, id: &str) -> bool {
    match value {
        Value::Object(object) => {
            (object.get("id").and_then(Value::as_str) == Some(id) && object.get("state").and_then(Value::as_str).is_some_and(|state| matches!(state, "QUEUED" | "RUNNING" | "DRAINING")))
                || object.values().any(|child| contains_live_id(child, id))
        }
        Value::Array(items) => items.iter().any(|child| contains_live_id(child, id)),
        _ => false,
    }
}
fn find_rlib(root: &Path) -> Option<PathBuf> {
    for entry in fs::read_dir(root).ok()?.flatten() {
        let path = entry.path();
        if entry.file_type().ok()?.is_dir() {
            if let Some(found) = find_rlib(&path) {
                return Some(found);
            }
        } else if path.file_name().and_then(|name| name.to_str()) == Some("libreset_contract_fixture.rlib") {
            return Some(path);
        }
    }
    None
}

// Real Cargo build script. Its child tests containment; barrier files live outside snapshot.
const BUILD_SCRIPT: &str = r#"
use std::{fs, io::Write, path::Path, process::Command, thread, time::{Duration, Instant}};
fn main() {
    let control = Path::new(__CONTROL__);
    if std::env::args().any(|arg| arg == "--reset-leaf") {
        loop { thread::sleep(Duration::from_millis(100)); }
    }
    println!("cargo:rerun-if-changed=build.rs");
    let mut starts = fs::OpenOptions::new().create(true).append(true).open(control.join("starts")).unwrap();
    writeln!(starts, "{}", std::process::id()).unwrap();
    if control.join("hold").exists() {
        let mut command = Command::new(std::env::current_exe().unwrap());
        command.arg("--reset-leaf");
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            command.creation_flags(0x0800_0000);
        }
        let mut leaf = command.spawn().unwrap();
        fs::write(control.join("held-pids.json"), format!("[{},{}]", std::process::id(), leaf.id())).unwrap();
        let deadline = Instant::now() + Duration::from_secs(240);
        while control.join("hold").exists() && Instant::now() < deadline { thread::sleep(Duration::from_millis(20)); }
        let _ = leaf.kill();
        let _ = leaf.wait();
    }
}
"#;
