//! `health.json`: a versioned snapshot of the broker's own state, written atomically
//! (temp file plus rename) so a reader never sees a torn file. The Cockpit reader and the
//! CLI facade are out of scope here; [`read_health`] is the contract they share.

use serde_json::{json, Value};
use std::fs::{self, File};
use std::io::{self, Write};
use std::path::Path;

/// File name inside the control root.
pub const HEALTH_FILE: &str = "health.json";
/// Bumped on any incompatible change to the snapshot shape.
pub const HEALTH_SCHEMA_VERSION: u64 = 1;

/// Why a snapshot could not be used.
#[derive(Debug, PartialEq, Eq)]
pub enum HealthReadError {
    Missing,
    Invalid(String),
    UnsupportedVersion(u64),
}

/// Builds the snapshot body. `state` is `READY`, `UNAVAILABLE` or `STOPPED`. `quiet_lease` is the lease in force
/// (`{id, state, owner, remainingMs, queuedBehind}`), written as `quietLease`, `null` when none is. `priority` is the
/// broker's own process priority outcome (`{cpu, io, memory, normalized, errors}`, see `host_priority`), `null` when
/// the process never normalized it.
#[allow(clippy::too_many_arguments)]
pub(crate) fn snapshot(state: &str, diagnostic: Option<Value>, admission_paused: bool, runtime: &Value, load: Option<crate::LoadCounts>, quiet_lease: Option<Value>, pid: u32, now_ms: u64) -> Value {
    let priority = crate::host_priority::recorded().map_or(Value::Null, crate::host_priority::PriorityState::health_json);
    snapshot_with_priority(state, diagnostic, admission_paused, runtime, load, quiet_lease, priority, pid, now_ms)
}

#[allow(clippy::too_many_arguments)]
fn snapshot_with_priority(
    state: &str,
    diagnostic: Option<Value>,
    admission_paused: bool,
    runtime: &Value,
    load: Option<crate::LoadCounts>,
    quiet_lease: Option<Value>,
    priority: Value,
    pid: u32,
    now_ms: u64,
) -> Value {
    json!({
        "schemaVersion": HEALTH_SCHEMA_VERSION,
        "writtenAtMs": now_ms,
        "pid": pid,
        "state": state,
        "diagnostic": diagnostic,
        "admissionPaused": admission_paused,
        "runtime": runtime,
        "inFlight": load.map(|l| l.in_flight),
        "queued": load.map(|l| l.queued),
        "admitting": load.map(|l| l.admitting),
        "quietLease": quiet_lease,
        "priority": priority,
    })
}

/// Writes `value` to `path` through a sibling temp file and a rename.
pub(crate) fn write_health(path: &Path, value: &Value) -> io::Result<()> {
    if let Some(parent) = path.parent().filter(|parent| !parent.as_os_str().is_empty()) {
        fs::create_dir_all(parent)?;
    }
    let temporary = path.with_extension(format!("tmp-{}", std::process::id()));
    let mut file = File::create(&temporary)?;
    file.write_all(value.to_string().as_bytes())?;
    file.sync_all()?;
    drop(file);
    fs::rename(&temporary, path).inspect_err(|_| {
        let _ = fs::remove_file(&temporary);
    })
}

/// Reads and validates a snapshot: present, JSON object, supported schema version.
pub fn read_health(path: &Path) -> Result<Value, HealthReadError> {
    let text = match fs::read_to_string(path) {
        Ok(text) => text,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Err(HealthReadError::Missing),
        Err(error) => return Err(HealthReadError::Invalid(error.to_string())),
    };
    let value: Value = serde_json::from_str(&text).map_err(|error| HealthReadError::Invalid(error.to_string()))?;
    if !value.is_object() {
        return Err(HealthReadError::Invalid("snapshot is not a JSON object".to_owned()));
    }
    match value.get("schemaVersion").and_then(Value::as_u64) {
        Some(HEALTH_SCHEMA_VERSION) => Ok(value),
        Some(other) => Err(HealthReadError::UnsupportedVersion(other)),
        None => Err(HealthReadError::Invalid("snapshot has no numeric schemaVersion".to_owned())),
    }
}

/// A health body with `admission` added: `{open: true}`, or `{open: false, reason}` and `health: DEGRADED` while new work is refused.
pub(crate) fn with_admission(mut body: Value, block: Option<String>) -> Value {
    match block {
        Some(reason) => {
            body["health"] = Value::String("DEGRADED".to_owned());
            body["admission"] = serde_json::json!({ "open": false, "reason": reason });
        }
        None => body["admission"] = serde_json::json!({ "open": true }),
    }
    body
}

#[cfg(test)]
mod admission_tests {
    use super::*;

    #[test]
    fn a_broker_that_answers_and_refuses_work_is_degraded_with_the_reason_and_state_is_untouched() {
        let closed = with_admission(serde_json::json!({ "state": "READY", "health": "OK" }), Some("job 3b1f1364: reap pending: process-session-enumeration-unavailable".to_owned()));
        assert_eq!(closed["state"], "READY");
        assert_eq!(closed["health"], "DEGRADED");
        assert_eq!(closed["admission"], serde_json::json!({ "open": false, "reason": "job 3b1f1364: reap pending: process-session-enumeration-unavailable" }));
        let open = with_admission(serde_json::json!({ "state": "READY", "health": "OK" }), None);
        assert_eq!((open["health"].as_str(), &open["admission"]), (Some("OK"), &serde_json::json!({ "open": true })));
    }
}
