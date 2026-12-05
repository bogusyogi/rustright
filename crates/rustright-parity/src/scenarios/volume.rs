//! V1 (data volume missing) and V2 (disk full). See docs/parity-suite.md, "Scenarios".
//!
//! Both scenarios put the lab data volume on a disposable disk image, so detaching
//! or filling it never touches a real disk. The image lives in the runner's lab run
//! directory, and `volume_image::DiskImage` removes it when the scenario ends.

#[path = "volume_image.rs"]
mod volume_image;

use self::volume_image::DiskImage;
use crate::apps::{checkout_app, AppSpec};
use crate::broker::{BrokerKind, BrokerUnderTest};
use crate::client::{Client, JobRun};
use crate::lab::{write_atomic, Lab};
use crate::lab_config::{derive_config, write_lab_config, DeriveOptions};
use crate::scenario::{Ctx, Scenario, ScenarioResult};
use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::thread;
use std::time::{Duration, Instant};

/// The V1 image. Sparse, so it costs only what the builds write.
const V1_IMAGE_MB: u64 = 8 * 1024;
/// The V2 image: small enough that a build can fill it.
const V2_IMAGE_MB: u64 = 300;
/// How long a root state change may take to show.
const RECOVERY_WAIT: Duration = Duration::from_secs(120);
const POLL: Duration = Duration::from_millis(500);
/// Longest a cold `cargo check` may take in the lab.
const BUILD_DEADLINE: Duration = Duration::from_secs(20 * 60);
/// The V2 floor sits this far below the free space measured just before the mid-build run.
const FLOOR_MARGIN: u64 = 40 << 20;
/// The V2 filler stops this far below the floor, so the sampler sees the crossing with space to spare.
const FILL_OVERSHOOT: u64 = 8 << 20;
const FILLER_NAME: &str = "rr-lab-filler.bin";
/// The request id the gate answers STATUS for. Same as the broker client's probe.
const PROBE_ID: &str = "runtime-health-probe";
const DATA_ROOT_UNREADABLE: &str = "EXTERNAL_ROOT_UNREADABLE";
/// Exit status of a refused request.
const REFUSED_EXIT: i64 = 125;

/// Every scenario group in this file: V1 and V2.
pub fn scenarios() -> Vec<Box<dyn Scenario>> {
    vec![Box::new(DataVolumeMissing), Box::new(DiskFull)]
}

/// V1: the data volume disappears while the broker is idle.
struct DataVolumeMissing;

impl Scenario for DataVolumeMissing {
    fn id(&self) -> &'static str {
        "V1"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        match data_volume_missing(ctx) {
            Ok(result) => result,
            Err(error) => ScenarioResult::fail(format!("error: {}", error.message)),
        }
    }
}

/// V2: below the floor admission still admits and logs `STORAGE_LOW`, and a build that crosses the floor mid-build is not cancelled.
struct DiskFull;

impl Scenario for DiskFull {
    fn id(&self) -> &'static str {
        "V2"
    }

    fn run(&self, ctx: &mut Ctx) -> ScenarioResult {
        match disk_full(ctx) {
            Ok(result) => result,
            Err(error) => ScenarioResult::fail(format!("error: {}", error.message)),
        }
    }
}

fn data_volume_missing(ctx: &Ctx) -> RkResult<ScenarioResult> {
    let app = ctx.app("rustright")?.clone();
    let mut image = DiskImage::create(ctx.lab()?.run_dir(), "rr-lab-v1", V1_IMAGE_MB, &ctx.host)?;
    let kinds = [("rust", ctx.rust_broker())];
    let mut parts = Vec::new();
    let mut evidence = Vec::new();
    let mut pass = true;
    for (label, kind) in kinds {
        let outcome = kind.and_then(|kind| data_volume_missing_on(ctx, &mut image, &kind, &app, label));
        match outcome {
            Ok(detail) => parts.push(format!("{label}: {detail}")),
            Err(error) => {
                pass = false;
                parts.push(format!("{label}: FAIL {}", error.message));
            }
        }
        let refusal = ctx.evidence_path(&format!("{label}-refusal.json"));
        if refusal.is_file() {
            evidence.push(refusal);
        }
    }
    if let Err(error) = image.destroy() {
        pass = false;
        parts.push(format!("image not removed: {}", error.message));
    }
    let mut result = ScenarioResult::new(pass, parts.join("; ")).app("rustright").broker("rust");
    for path in evidence {
        result = result.evidence(path);
    }
    Ok(result)
}

/// One broker kind through the V1 sequence. The image is left attached and the lab removed.
fn data_volume_missing_on(ctx: &Ctx, image: &mut DiskImage, kind: &BrokerKind, app: &AppSpec, label: &str) -> RkResult<String> {
    image.attach()?;
    let lab = image.create_lab(&run_id(&format!("v1-{label}")))?;
    let config_path = write_config(ctx, &lab, None, label, image.total_bytes()?)?;
    let broker = BrokerUnderTest::start(kind.clone(), &lab, &config_path)?;
    let client = broker.client().with_deadline(BUILD_DEADLINE);
    let workspace = checkout_workspace(app, &lab)?;
    let outcome = v1_steps(ctx, image, &lab, &client, &workspace, label);
    retire(ctx, image, &lab, label, broker, outcome)
}

/// The V1 sequence. The checkout is made once, while mounted, so no later write reaches the bare mountpoint.
fn v1_steps(ctx: &Ctx, image: &mut DiskImage, lab: &Lab, client: &Client, workspace: &Path, label: &str) -> RkResult<String> {
    // A small build passes on the mounted volume.
    let first = submit_check(client, workspace)?;
    ensure(first.exit_code == 0, format!("the first build exited {}", first.exit_code))?;

    // Detach while idle. The gate must report the root unreadable.
    image.detach()?;
    let reported = poll(RECOVERY_WAIT, || client.status(PROBE_ID).ok().filter(|status| status["code"].as_str() == Some(DATA_ROOT_UNREADABLE)));
    ensure(reported.is_some(), format!("no {DATA_ROOT_UNREADABLE} from STATUS within the recovery wait"))?;

    // A build submitted now is refused before any job starts.
    let refused = submit_check(client, workspace)?;
    ensure(refused.exit_code == REFUSED_EXIT, format!("the refused build exited {}", refused.exit_code))?;
    ensure(refused.result["code"].as_str() == Some(DATA_ROOT_UNREADABLE), format!("the refusal carried code {}", refused.result["code"]))?;
    ensure(refused.id.is_empty(), format!("the refused build was given job id {}", refused.id))?;
    ensure(!refused.events.iter().any(is_start_event), "a job started although the root was unreadable")?;
    write_atomic(&ctx.evidence_path(&format!("{label}-refusal.json")), &json_text(&refused.events)?)?;

    // The lifecycle log records the loss.
    let lifecycle = lifecycle_path(lab);
    ensure(lifecycle_has(&lifecycle, "DATA_ROOT_UNAVAILABLE"), "lifecycle.ndjson has no DATA_ROOT_UNAVAILABLE")?;

    // Reattach at the same mountpoint. The gate must report the restore, and the next build must pass.
    let reattached = Instant::now();
    image.attach()?;
    let restored = poll(RECOVERY_WAIT, || lifecycle_has(&lifecycle, "DATA_ROOT_RESTORED").then_some(()));
    ensure(restored.is_some(), "no DATA_ROOT_RESTORED within the recovery wait")?;
    let restore_ms = reattached.elapsed().as_millis();
    // The sccache processes right after the data root returned, for the restore evidence.
    let processes = std::process::Command::new("pgrep").args(["-fl", "sccache"]).output();
    let listing = match processes {
        Ok(output) => format!("pgrep exit {:?}\n{}", output.status.code(), String::from_utf8_lossy(&output.stdout)),
        Err(error) => format!("pgrep could not run: {error}\n"),
    };
    write_atomic(&ctx.evidence_path(&format!("{label}-pgrep-after-restore.txt")), listing.as_bytes())?;

    let after = submit_check(client, workspace)?;
    ensure(after.exit_code == 0, format!("the build after restore exited {}: {}", after.exit_code, after.result))?;
    Ok(format!("refused {DATA_ROOT_UNREADABLE} with no job started; DATA_ROOT_RESTORED after {restore_ms} ms; build after restore exited 0"))
}

fn disk_full(ctx: &Ctx) -> RkResult<ScenarioResult> {
    let app = ctx.app("rustright")?.clone();
    let kind = ctx.rust_broker()?;
    let mut image = DiskImage::create(ctx.lab()?.run_dir(), "rr-lab-v2", V2_IMAGE_MB, &ctx.host)?;
    let outcome = disk_full_steps(ctx, &mut image, &kind, &app);
    let destroyed = image.destroy();
    let detail = outcome.and_then(|detail| destroyed.map(|()| detail))?;
    let mut result = ScenarioResult::pass(detail).app("rustright").broker("rust");
    for name in ["v2-admission-result.json", "v2-midbuild-result.json"] {
        let path = ctx.evidence_path(name);
        if path.is_file() {
            result = result.evidence(path);
        }
    }
    Ok(result)
}

fn disk_full_steps(ctx: &Ctx, image: &mut DiskImage, kind: &BrokerKind, app: &AppSpec) -> RkResult<String> {
    let admission = admission_admitted(ctx, image, kind, app)?;
    let midbuild = midbuild_continues(ctx, image, kind, app)?;
    Ok(format!("{admission}; {midbuild}"))
}

/// Admission: the floor is the whole volume, so free space is always below it. The build is admitted all the same (low storage prunes,
/// it never refuses), `STORAGE_LOW` is logged for the admission, and the receipt carries the same record as `storage`.
fn admission_admitted(ctx: &Ctx, image: &mut DiskImage, kind: &BrokerKind, app: &AppSpec) -> RkResult<String> {
    let total = image.total_bytes()?;
    let label = "v2-admission";
    let lab = image.create_lab(&run_id(label))?;
    let config_path = write_config(ctx, &lab, Some(total), label, total)?;
    let broker = BrokerUnderTest::start(kind.clone(), &lab, &config_path)?;
    let client = broker.client().with_deadline(BUILD_DEADLINE);
    let events = events_path(&lab);
    let outcome = checkout_workspace(app, &lab).and_then(|workspace| submit_check(&client, &workspace)).and_then(|run| {
        // The job's own outcome (the lab image is small, so it may well fail for lack of space) is not asserted: only that storage did not refuse it.
        let code = run.result["code"].as_str().or(run.result["receipt"]["reason"].as_str());
        ensure(code != Some("RK_STORAGE_FLOOR"), format!("admission was refused for storage, result {}", run.result))?;
        ensure(run.events.iter().any(is_start_event), "the job never started although admission was not refused")?;
        let storage = &run.result["receipt"]["storage"];
        ensure(storage.is_object(), format!("the receipt has no storage object, result {}", run.result))?;
        let (free, floor) = (storage["freeBeforeBytes"].as_u64(), storage["floorBytes"].as_u64());
        ensure(free.zip(floor).is_some_and(|(free, floor)| free < floor), format!("the storage record does not show free space under the floor: {storage}"))?;
        ensure(storage_low_logged(&events, "admission"), "events.ndjson has no STORAGE_LOW with stage admission")?;
        write_atomic(&ctx.evidence_path("v2-admission-result.json"), &json_text(&run.result)?)?;
        Ok(format!("admission under the floor admitted (exit {}), STORAGE_LOW logged, receipt storage recorded", run.exit_code))
    });
    retire(ctx, image, &lab, label, broker, outcome)
}

/// Mid-build: admission passes, the filler crosses the floor once the job reports, and the sampler starts a pass without cancelling.
fn midbuild_continues(ctx: &Ctx, image: &mut DiskImage, kind: &BrokerKind, app: &AppSpec) -> RkResult<String> {
    let label = "v2-midbuild";
    let before = image.available_bytes()?;
    let floor = before.checked_sub(FLOOR_MARGIN).ok_or_else(|| RkError::new("the volume has less free space than the floor margin"))?;
    let target = floor.saturating_sub(FILL_OVERSHOOT);
    let lab = image.create_lab(&run_id(label))?;
    let config_path = write_config(ctx, &lab, Some(floor), label, image.total_bytes()?)?;
    let broker = BrokerUnderTest::start(kind.clone(), &lab, &config_path)?;
    let client = broker.client().with_deadline(BUILD_DEADLINE);
    let plan = FillPlan { before, floor, target };
    let outcome = midbuild_steps(ctx, image, &lab, &client, app, &plan);
    retire(ctx, image, &lab, label, broker, outcome)
}

/// The V2 mid-build numbers: free space before the run, the floor, and the level the filler stops at.
struct FillPlan {
    before: u64,
    floor: u64,
    target: u64,
}

fn midbuild_steps(ctx: &Ctx, image: &DiskImage, lab: &Lab, client: &Client, app: &AppSpec, plan: &FillPlan) -> RkResult<String> {
    let FillPlan { before, floor, target } = *plan;
    let env: BTreeMap<String, String> = BTreeMap::new();
    let mut filled: Option<(u64, u64, u64)> = None;
    let mut fill_error: Option<String> = None;
    let run: JobRun = {
        let checkout = checkout_app(app, lab)?;
        let workspace = app.workspace_in(&checkout);
        client.submit_managed_with(&["check"], &workspace, &env, &mut |event: &Value| {
            // The first job event means the build is running. Fill once, then let the sampler notice.
            if filled.is_some() || fill_error.is_some() || event["type"].as_str() != Some("JOB_EVENT") {
                return;
            }
            match fill_and_measure(image, target) {
                Ok(measured) => filled = Some(measured),
                Err(error) => fill_error = Some(error.message),
            }
        })?
    };
    if let Some(error) = fill_error {
        return Err(RkError::new(format!("the filler failed: {error}")));
    }
    let (filled_from, filled_to, written) = filled.ok_or_else(|| RkError::new("the build reported no job event, so the volume was never filled"))?;
    ensure(filled_to < floor, format!("free space {filled_to} is still above the floor {floor} after filling"))?;
    // The job ends by its own outcome: the floor no longer cancels it.
    ensure(run.result["status"].as_str() != Some("CANCELLED"), format!("the build was cancelled, result {}", run.result))?;
    ensure(run.result["receipt"]["reason"].as_str() != Some("storage-floor"), "the build was cancelled for the storage floor")?;
    ensure(run.result["receipt"]["cancelReason"].as_str() != Some("STORAGE_FLOOR"), "the receipt names the STORAGE_FLOOR cancel reason")?;
    // The pass the sampler starts logs when it ends, which may be after the job did.
    let events = events_path(lab);
    let logged = poll(RECOVERY_WAIT, || storage_low_logged(&events, "running").then_some(()));
    ensure(logged.is_some(), "no STORAGE_LOW with stage running within the recovery wait")?;
    write_atomic(&ctx.evidence_path("v2-midbuild-result.json"), &json_text(&run.result)?)?;
    Ok(format!("build not cancelled (status {}), STORAGE_LOW running logged (free {before} -> {filled_from} -> {filled_to} bytes, filler {written} bytes)", run.result["status"]))
}

/// Writes the filler until the free space is at or below `target`. Returns (free before, free after, bytes written).
fn fill_and_measure(image: &DiskImage, target: u64) -> RkResult<(u64, u64, u64)> {
    let before = image.available_bytes()?;
    let written = image.fill_until_available_at_most(FILLER_NAME, target)?;
    let after = image.available_bytes()?;
    Ok((before, after, written))
}

/// The lab config for one run on an image of `capacity` bytes. `floor` sets
/// `bounds.freeFloorBytes` after the caps are fitted, so V2's deliberate floor is kept.
fn write_config(ctx: &Ctx, lab: &Lab, floor: Option<u64>, label: &str, capacity: u64) -> RkResult<PathBuf> {
    let options = DeriveOptions::default();
    let mut config = derive_config(&ctx.live_config()?, lab, &options)?;
    check_writes_stay_in_lab(&config, lab)?;
    check_gateway_socket_fits(lab)?;
    fit_to_capacity(&mut config, capacity)?;
    if let Some(floor) = floor {
        set_floor(&mut config, floor)?;
    }
    write_atomic(&ctx.evidence_path(&format!("{label}-config.json")), &json_text(&config)?)?;
    let port = config.pointer("/sccache/gatewayPort").and_then(Value::as_u64).map_or("none".to_string(), |port| port.to_string());
    write_atomic(&ctx.evidence_path(&format!("{label}-gateway-port.txt")), format!("{port}\n").as_bytes())?;
    write_lab_config(lab, &config)
}

/// Scales the live size settings to fit an image of `capacity` bytes. The live caps are
/// sized for the real disk, and the broker refuses a config whose cache cap or sccache
/// size exceeds `broker.capacityBytes`. Each value is lowered to its share of the image
/// and never raised. Shares: target cache cap 40%, sccache max 30%, free floor and GC floor 10%.
fn fit_to_capacity(config: &mut Value, capacity: u64) -> RkResult<()> {
    let share = |percent: u64| capacity / 100 * percent;
    let broker = config.get_mut("broker").and_then(Value::as_object_mut).ok_or_else(|| RkError::new("the lab config has no broker object"))?;
    broker.insert("capacityBytes".to_string(), json!(capacity));
    let bounds = config.get_mut("bounds").and_then(Value::as_object_mut).ok_or_else(|| RkError::new("the lab config has no bounds object"))?;
    lower_to(bounds, "targetCacheCapBytes", share(40));
    lower_to(bounds, "freeFloorBytes", share(10));
    lower_to(bounds, "gcFreeFloorBytes", share(10));
    let sccache = config.get_mut("sccache").and_then(Value::as_object_mut).ok_or_else(|| RkError::new("the lab config has no sccache object"))?;
    lower_to(sccache, "maxSizeBytes", share(30));
    Ok(())
}

/// Sets `object[key]` to `limit` when the key is present and larger than `limit`.
fn lower_to(object: &mut serde_json::Map<String, Value>, key: &str, limit: u64) {
    if let Some(current) = object.get(key).and_then(Value::as_u64) {
        if current > limit {
            object.insert(key.to_string(), json!(limit));
        }
    }
}

fn set_floor(config: &mut Value, floor: u64) -> RkResult<()> {
    let bounds = config.get_mut("bounds").and_then(Value::as_object_mut).ok_or_else(|| RkError::new("the lab config has no bounds object"))?;
    bounds.insert("freeFloorBytes".to_string(), json!(floor));
    Ok(())
}

/// The sccache gateway socket sits under the lab temp root. macOS limits a Unix socket path
/// to 104 bytes (`sun_path`), so refuse a lab whose socket path would not bind.
fn check_gateway_socket_fits(lab: &Lab) -> RkResult<()> {
    const LIMIT: usize = 100;
    let socket = crate::lab_config::lab_temp_root(lab).join("sccache-gateway.sock");
    let length = socket.as_os_str().len();
    ensure(length < LIMIT, format!("the sccache gateway socket path is {length} bytes, not under {LIMIT}: {}", socket.display()))
}

/// Every path the broker writes to sits under the lab data root or control root.
/// Tool and shim paths are read-only and come from the live config, so they are not checked here.
fn check_writes_stay_in_lab(config: &Value, lab: &Lab) -> RkResult<()> {
    const WRITABLE: [&str; 6] = ["/broker/externalRoot/path", "/broker/controlRoot", "/broker/stateFile", "/broker/activationFencePath", "/broker/receiptsDir", "/unixSocket"];
    for pointer in WRITABLE {
        let value = config.pointer(pointer).and_then(Value::as_str).ok_or_else(|| RkError::new(format!("the lab config has no {pointer}")))?;
        let path = Path::new(value);
        let inside = path.starts_with(lab.data_root()) || path.starts_with(lab.control_root());
        ensure(inside, format!("{pointer} is {value}, outside the lab roots"))?;
    }
    Ok(())
}

/// Clones the app into the lab, once, and returns its Cargo workspace. Call while the volume is mounted.
fn checkout_workspace(app: &AppSpec, lab: &Lab) -> RkResult<PathBuf> {
    let checkout = checkout_app(app, lab)?;
    Ok(app.workspace_in(&checkout))
}

/// Submits `cargo check` in `workspace`, with a bounded deadline.
fn submit_check(client: &Client, workspace: &Path) -> RkResult<JobRun> {
    let env: BTreeMap<String, String> = BTreeMap::new();
    client.submit_managed(&["check"], workspace, &env)
}

/// Whether an event shows that a job started (or is running).
fn is_start_event(event: &Value) -> bool {
    matches!(event["type"].as_str(), Some("SUBMITTED" | "JOB_EVENT" | "RUNNING")) || event["state"].as_str() == Some("RUNNING")
}

/// Stops the broker, copies its logs into the evidence directory, and removes the lab.
/// Runs on success and failure, so a failed run keeps its logs. The first error wins.
fn retire<T>(ctx: &Ctx, image: &mut DiskImage, lab: &Lab, label: &str, broker: BrokerUnderTest, outcome: RkResult<T>) -> RkResult<T> {
    let stopped = broker.stop().map(|_| ());
    let logs = copy_dir(lab.logs_dir(), &ctx.evidence_dir().join(format!("{label}-logs")));
    // The broker's own control-root logs (lifecycle.ndjson, events.ndjson, sccache.stderr.log) are
    // copied before the lab is removed. They are the evidence for a restore that goes wrong.
    let control_logs = copy_dir(&lab.control_root().join("logs"), &ctx.evidence_dir().join(format!("{label}-control-logs")));
    let removed = image.cleanup_lab(lab.run_id());
    let value = outcome?;
    stopped?;
    logs?;
    control_logs?;
    removed?;
    Ok(value)
}

fn lifecycle_path(lab: &Lab) -> PathBuf {
    lab.control_root().join("logs").join("lifecycle.ndjson")
}

/// Whether the NDJSON log at `path` has an event whose `type` is `kind`. A missing file is no event.
fn lifecycle_has(path: &Path, kind: &str) -> bool {
    fs::read_to_string(path).map(|text| text.lines().any(|line| serde_json::from_str::<Value>(line).is_ok_and(|event| event["type"].as_str() == Some(kind)))).unwrap_or(false)
}

fn events_path(lab: &Lab) -> PathBuf {
    lab.control_root().join("logs").join("events.ndjson")
}

/// Whether the broker's event log at `path` has a `STORAGE_LOW` event of the given `stage`. A missing file is no event.
fn storage_low_logged(path: &Path, stage: &str) -> bool {
    fs::read_to_string(path)
        .map(|text| text.lines().any(|line| serde_json::from_str::<Value>(line).is_ok_and(|event| event["type"].as_str() == Some("STORAGE_LOW") && event["stage"].as_str() == Some(stage))))
        .unwrap_or(false)
}

/// Calls `probe` until it returns `Some` or `bound` passes. Always tries at least once.
fn poll<T>(bound: Duration, mut probe: impl FnMut() -> Option<T>) -> Option<T> {
    let deadline = Instant::now() + bound;
    loop {
        if let Some(found) = probe() {
            return Some(found);
        }
        if Instant::now() >= deadline {
            return None;
        }
        thread::sleep(POLL);
    }
}

fn ensure(condition: bool, message: impl Into<String>) -> RkResult<()> {
    if condition {
        Ok(())
    } else {
        Err(RkError::new(message))
    }
}

/// A run id unique to this call, safe as a lab run directory name.
fn run_id(prefix: &str) -> String {
    crate::lab::unique_run_id(prefix)
}

fn json_text<T: serde::Serialize>(value: &T) -> RkResult<Vec<u8>> {
    serde_json::to_vec_pretty(value).map_err(|error| RkError::new(format!("cannot encode evidence: {error}")))
}

/// Copies a directory tree of regular files. A missing source is an error.
fn copy_dir(from: &Path, to: &Path) -> RkResult<()> {
    fs::create_dir_all(to).map_err(|error| RkError::new(format!("cannot create {}: {error}", to.display())))?;
    let entries = fs::read_dir(from).map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
    for entry in entries {
        let entry = entry.map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
        let source = entry.path();
        let target = to.join(entry.file_name());
        let file_type = entry.file_type().map_err(|error| RkError::new(format!("cannot inspect {}: {error}", source.display())))?;
        if file_type.is_dir() {
            copy_dir(&source, &target)?;
        } else if file_type.is_file() {
            fs::copy(&source, &target).map_err(|error| RkError::new(format!("cannot copy {}: {error}", source.display())))?;
        }
    }
    Ok(())
}
