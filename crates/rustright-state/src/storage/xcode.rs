//! Xcode and device-support storage.
//!
//! Device discovery fails closed: an incomplete snapshot, or a connected device
//! without an OS version, refuses pruning rather than guessing.

use super::trash::TrashReceipt;
use super::{entries, err, inside, io_at, measure_tree, no_symlink_path, owner_alive, read_value, resolve, with_storage_lock, Ctx, DEVICE_KEEP, DEVICE_RECENT_MS};
use rustright_core::RkResult;
use serde::Serialize;
use serde_json::{json, Map, Value};
use std::cmp::Ordering;
use std::fs;
use std::io::Read;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

/// Version parse: `^(\d+\.\d+(?:\.\d+)?)(?:\s|$)`, returning the captured version.
pub fn version_of(text: &str) -> Option<&str> {
    let bytes = text.as_bytes();
    let len = bytes.len();
    let digits = |i: &mut usize| {
        let start = *i;
        while *i < len && bytes[*i].is_ascii_digit() {
            *i += 1;
        }
        *i > start
    };
    let mut i = 0;
    if !digits(&mut i) || i >= len || bytes[i] != b'.' {
        return None;
    }
    i += 1;
    if !digits(&mut i) {
        return None;
    }
    let two_part_end = i;
    // Try the optional third component first, as the regex does.
    if i < len && bytes[i] == b'.' {
        let mut k = i + 1;
        if digits(&mut k) && (k == len || bytes[k].is_ascii_whitespace()) {
            return Some(&text[..k]);
        }
    }
    if two_part_end == len || bytes[two_part_end].is_ascii_whitespace() {
        return Some(&text[..two_part_end]);
    }
    None
}

/// History validity: a plain object of `version -> nonnegative finite ms`.
fn valid_history(value: &Value) -> bool {
    let Some(object) = value.as_object() else { return false };
    object.iter().all(|(key, time)| version_of(key) == Some(key.as_str()) && time.as_f64().is_some_and(|t| t.is_finite() && t >= 0.0))
}

/// Descending version order.
fn version_compare_desc(a: &str, b: &str) -> Ordering {
    let parts = |s: &str| s.split('.').map(|p| p.parse::<u64>().unwrap_or(0)).collect::<Vec<_>>();
    let (aa, bb) = (parts(a), parts(b));
    for i in 0..aa.len().max(bb.len()) {
        let x = aa.get(i).copied().unwrap_or(0);
        let y = bb.get(i).copied().unwrap_or(0);
        if x != y {
            return y.cmp(&x);
        }
    }
    Ordering::Equal
}

fn non_null(value: Option<&Value>) -> Option<&Value> {
    value.filter(|v| !v.is_null())
}

/// Connected device versions, over a `devicectl list devices` snapshot.
pub fn connected_device_versions(snapshot: &Value) -> RkResult<Vec<String>> {
    let devices = snapshot.get("result").and_then(|r| r.get("devices")).and_then(Value::as_array).ok_or_else(|| err("device discovery incomplete; pruning refused"))?;
    let mut versions: Vec<String> = Vec::new();
    for device in devices {
        let props = non_null(device.get("properties")).cloned().unwrap_or_else(|| json!({}));
        let connection =
            non_null(props.get("connection")).or_else(|| non_null(props.get("connectionProperties"))).or_else(|| non_null(device.get("connectionProperties"))).cloned().unwrap_or_else(|| json!({}));
        let state = non_null(props.get("state")).cloned().unwrap_or_else(|| json!({}));
        let details = non_null(props.get("device")).or_else(|| non_null(props.get("deviceProperties"))).or_else(|| non_null(device.get("deviceProperties"))).cloned().unwrap_or_else(|| props.clone());
        let connected = connection.get("tunnelState").and_then(Value::as_str) == Some("connected")
            || connection.get("transportType").and_then(Value::as_str) == Some("wired")
            || state.get("state").and_then(Value::as_str) == Some("connected")
            || state.as_str() == Some("connected");
        if connected {
            let raw = non_null(details.get("osVersionNumber"))
                .or_else(|| non_null(details.get("osVersion")))
                .or_else(|| non_null(props.get("osVersionNumber")))
                .or_else(|| non_null(props.get("osVersion")))
                .and_then(Value::as_str);
            let version = raw.and_then(version_of).ok_or_else(|| err("connected device OS version unavailable; pruning refused"))?;
            if !versions.iter().any(|v| v == version) {
                versions.push(version.to_string());
            }
        }
    }
    Ok(versions)
}

/// Runs `xcrun devicectl list devices --json-output -` with a 30 second deadline.
///
/// The output is drained on its own thread while the child runs. A device inventory
/// larger than the pipe buffer otherwise blocks the child on write, and it never exits.
pub fn run_devicectl_list() -> RkResult<String> {
    let mut command = Command::new("xcrun");
    command.args(["devicectl", "list", "devices", "--json-output", "-"]);
    run_draining(command, Duration::from_secs(30))
}

/// Runs `command`, collecting stdout while it runs, and kills it at `timeout`.
fn run_draining(mut command: Command, timeout: Duration) -> RkResult<String> {
    let mut child = command.stdout(Stdio::piped()).stderr(Stdio::null()).spawn().map_err(|e| err(format!("xcrun devicectl failed: {e}")))?;
    let reader = child.stdout.take().map(|mut stdout| {
        std::thread::spawn(move || {
            let mut out = String::new();
            stdout.read_to_string(&mut out).map(|_| out)
        })
    });
    let deadline = Instant::now() + timeout;
    let status = loop {
        match child.try_wait().map_err(|e| err(format!("xcrun devicectl failed: {e}")))? {
            Some(status) => break status,
            None if Instant::now() >= deadline => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(err("xcrun devicectl timed out; pruning refused"));
            }
            None => std::thread::sleep(Duration::from_millis(50)),
        }
    };
    let out = match reader {
        Some(handle) => handle.join().map_err(|_| err("xcrun devicectl failed: output reader panicked"))?.map_err(|e| err(format!("xcrun devicectl failed: {e}")))?,
        None => String::new(),
    };
    if !status.success() {
        return Err(err(format!("xcrun devicectl exited with {status}")));
    }
    Ok(out)
}

/// Discovered device versions, with the command output supplied by `run`.
/// The CLI passes [`run_devicectl_list`].
pub fn discover_device_versions(run: &dyn Fn() -> RkResult<String>) -> RkResult<Vec<String>> {
    let stdout = run()?;
    let snapshot: Value = serde_json::from_str(&stdout).map_err(|e| err(format!("device discovery unreadable: {e}")))?;
    connected_device_versions(&snapshot)
}

/// Xcode managed arguments: DerivedData and an xcresult path inside a live managed run.
pub fn xcode_managed_args(ctx: &Ctx, managed_root: &Path, run_root: &Path) -> RkResult<Vec<String>> {
    let root = no_symlink_path(&resolve(run_root)?)?;
    if !inside(&root, &managed_root.join("runs")) {
        return Err(err("DerivedData requires a managed run root"));
    }
    let meta = read_value(&root.join(".rightkit-run.json"))?;
    if meta.get("schemaVersion").and_then(Value::as_f64) != Some(1.0) || !owner_alive(ctx, &meta) {
        return Err(err("DerivedData requires a live managed run"));
    }
    let derived = root.join("DerivedData");
    fs::create_dir_all(&derived).map_err(|e| io_at(&derived, e))?;
    let result = root.join("evidence").join(format!("xcode-{}.xcresult", ctx.now as u64));
    Ok(vec!["-derivedDataPath".to_string(), derived.display().to_string(), "-resultBundlePath".to_string(), result.display().to_string()])
}

#[derive(Debug, Clone, Serialize)]
pub struct DeviceRow {
    pub path: PathBuf,
    pub version: String,
    pub bytes: u64,
    pub reason: &'static str,
}

#[derive(Debug, Clone, Serialize)]
pub struct DeviceSupportPlan {
    pub remove: Vec<DeviceRow>,
    pub retain: Vec<DeviceRow>,
}

pub struct DevicePolicy {
    pub keep: usize,
    pub recent_ms: f64,
}

impl Default for DevicePolicy {
    fn default() -> Self {
        Self { keep: DEVICE_KEEP, recent_ms: DEVICE_RECENT_MS }
    }
}

/// Device-support plan. `recent` is a `version -> last used ms` object.
pub fn device_support_plan(ctx: &Ctx, directory: &Path, connected: &[String], recent: &Value, policy: &DevicePolicy) -> RkResult<DeviceSupportPlan> {
    if !valid_history(recent) {
        return Err(err("invalid device use history"));
    }
    no_symlink_path(directory)?;
    if connected.iter().any(|v| version_of(v).is_none()) {
        return Err(err("valid connected device discovery required"));
    }
    let mut folders: Vec<DeviceRow> = Vec::new();
    for entry in entries(directory)? {
        if !entry.file_type().map(|t| t.is_dir()).unwrap_or(false) {
            continue;
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        let Some(version) = version_of(&name) else { continue };
        let path = directory.join(&name);
        let bytes = measure_tree(&path, &mut None)?;
        folders.push(DeviceRow { path, version: version.to_string(), bytes, reason: "" });
    }
    let mut unique: Vec<String> = Vec::new();
    for row in &folders {
        if !unique.contains(&row.version) {
            unique.push(row.version.clone());
        }
    }
    unique.sort_by(|a, b| version_compare_desc(a, b));
    let newest: Vec<String> = unique.into_iter().take(policy.keep).collect();

    let mut remove = Vec::new();
    let mut retain = Vec::new();
    for row in folders {
        let reason = if connected.contains(&row.version) {
            Some("connected-device")
        } else if recent.get(&row.version).and_then(Value::as_f64).is_some_and(|t| ctx.now - t < policy.recent_ms) {
            Some("recent-device")
        } else if newest.contains(&row.version) {
            Some("newest-two")
        } else {
            None
        };
        match reason {
            Some(reason) => retain.push(DeviceRow { reason, ..row }),
            None => remove.push(DeviceRow { reason: "unused-device-version", ..row }),
        }
    }
    Ok(DeviceSupportPlan { remove, retain })
}

#[derive(Debug, Clone, Serialize)]
pub struct DeviceSupportPrune {
    pub remove: Vec<DeviceRow>,
    pub retain: Vec<DeviceRow>,
    pub moves: Vec<TrashReceipt>,
}

/// Device-support prune: reads and updates `<managed>/xcode/devices.json`
/// under the storage lock when applying.
pub fn prune_device_support(
    ctx: &Ctx,
    managed_root: &Path,
    directory: &Path,
    connected: &[String],
    apply: bool,
    move_fn: &dyn Fn(&Path, bool) -> RkResult<TrashReceipt>,
    policy: &DevicePolicy,
) -> RkResult<DeviceSupportPrune> {
    let state_root = managed_root.join("xcode");
    let execute = || -> RkResult<DeviceSupportPrune> {
        let history_path = state_root.join("devices.json");
        let mut recent = match fs::read_to_string(&history_path) {
            Ok(text) => serde_json::from_str::<Value>(&text).map_err(|_| err("device history unreadable; pruning refused"))?,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => json!({}),
            Err(_) => return Err(err("device history unreadable; pruning refused")),
        };
        if !valid_history(&recent) {
            return Err(err("invalid device use history; pruning refused"));
        }
        let object: &mut Map<String, Value> = recent.as_object_mut().expect("validated object");
        for version in connected {
            object.insert(version.clone(), json!(ctx.now as u64));
        }
        let plan = device_support_plan(ctx, directory, connected, &recent, policy)?;
        let mut moves = Vec::new();
        for row in &plan.remove {
            moves.push(move_fn(&row.path, apply)?);
        }
        if apply {
            rustright_core::fs::atomic_write_private(&history_path, recent.to_string().as_bytes()).map_err(|e| io_at(&history_path, e))?;
        }
        Ok(DeviceSupportPrune { remove: plan.remove, retain: plan.retain, moves })
    };
    if apply {
        with_storage_lock(ctx, &state_root, execute)
    } else {
        execute()
    }
}

/// Device-use record: stamps connected versions as used now.
pub fn record_device_use(ctx: &Ctx, managed_root: &Path, versions: &[String]) -> RkResult<Value> {
    if versions.iter().any(|v| version_of(v).is_none()) {
        return Err(err("valid device versions required"));
    }
    let state_root = managed_root.join("xcode");
    with_storage_lock(ctx, &state_root, || {
        let file = state_root.join("devices.json");
        let mut recent = match fs::read_to_string(&file) {
            Ok(text) => serde_json::from_str::<Value>(&text).map_err(|e| err(format!("invalid device use history: {e}")))?,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => json!({}),
            Err(e) => return Err(io_at(&file, e)),
        };
        if !valid_history(&recent) {
            return Err(err("invalid device use history"));
        }
        let object = recent.as_object_mut().expect("validated object");
        for version in versions {
            object.insert(version.clone(), json!(ctx.now as u64));
        }
        rustright_core::fs::atomic_write_private(&file, recent.to_string().as_bytes()).map_err(|e| io_at(&file, e))?;
        Ok(recent)
    })
}
