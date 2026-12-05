//! The persisted admission pause: a small JSON file in the control root, so a pause survives a
//! broker restart. Written atomically on pause, removed on resume, read once at startup.

use super::health::write_health;
use rustright_core::ProcessIdentity;
use serde_json::{json, Value};
use std::io;
use std::path::{Path, PathBuf};

/// File name under `<control root>/state`.
pub const PAUSE_FILE: &str = "admission-paused.json";

/// Where the pause lives for a control root.
pub fn path_in(control_root: &Path) -> PathBuf {
    control_root.join("state").join(PAUSE_FILE)
}

/// A persisted pause: why, and the process that holds it (the pause lifts once that process is gone).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Pause {
    pub reason: Option<String>,
    pub holder: Option<ProcessIdentity>,
}

/// The persisted pause: `None` when absent (open), `Some` when paused.
/// An unreadable file fails closed only if it exists but is not valid JSON: a pause the operator
/// asked for is never silently dropped.
pub fn load(path: &Path) -> Option<Pause> {
    let text = match std::fs::read_to_string(path) {
        Ok(text) => text,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return None,
        Err(_) => return Some(Pause::default()),
    };
    let value = serde_json::from_str::<Value>(&text).ok();
    let reason = value.as_ref().and_then(|value| value.get("reason").and_then(Value::as_str).map(str::to_owned));
    let holder = value.and_then(|value| serde_json::from_value(value.get("holder")?.clone()).ok());
    Some(Pause { reason, holder })
}

/// Persists the pause atomically.
pub fn save(path: &Path, pause: &Pause) -> io::Result<()> {
    write_health(path, &json!({"paused": true, "reason": pause.reason, "holder": pause.holder}))
}

/// Removes the pause; an already-absent file is success.
pub fn clear(path: &Path) -> io::Result<()> {
    match std::fs::remove_file(path) {
        Err(error) if error.kind() != io::ErrorKind::NotFound => Err(error),
        _ => Ok(()),
    }
}
