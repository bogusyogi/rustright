//! Drain-safe broker restart: wait for in-flight work to finish, then stop and start the managed
//! service without touching the runtime. Replaces a hand `taskkill` + `schtasks /Run`, which
//! bypasses the drain and loses queued jobs (Orthic-Labs/rustright#5).
//!
//! The probe is the one cutover uses ([`crate::cutover::broker_open_requests`]) and the stop and
//! start are the [`Service`] methods cutover calls, so both platforms share this orchestration.

use crate::health::Timing;
use crate::service::Service;
use rustright_core::{RkError, RkResult};
use serde_json::Value;
use std::path::PathBuf;

/// Delay between drain probes.
pub const DRAIN_POLL_MS: u64 = 500;
/// The start of the message of a restart the drain refused.
pub const REFUSED_PREFIX: &str = "restart refused:";
/// Default drain wait. Zero means a single probe: refuse at once if anything is in flight.
pub const DEFAULT_DRAIN_TIMEOUT_MS: u64 = 0;

/// A parsed `restart` command line.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RestartRequest {
    pub control_root: PathBuf,
    /// The runtime root, when named; `None` selects the host's default (see `main.rs`).
    pub runtime_root: Option<PathBuf>,
    /// `None` selects the platform default endpoint.
    pub endpoint: Option<String>,
    pub drain_timeout_ms: u64,
    pub task_name: Option<String>,
    pub label: Option<String>,
    pub plist: Option<PathBuf>,
    pub uid: Option<u32>,
    pub config_path: Option<PathBuf>,
}

const OPTIONAL: &[&str] = &["control-root", "runtime-root", "endpoint", "drain-timeout-ms", "task-name", "label", "plist", "uid", "config"];

/// Parses `--name value` pairs (switches and `--platform` already removed by the caller).
pub fn parse_restart_args(argv: &[String]) -> RkResult<RestartRequest> {
    let mut values = std::collections::BTreeMap::<String, String>::new();
    let mut index = 0;
    while index < argv.len() {
        let flag = &argv[index];
        let Some(name) = flag.strip_prefix("--") else {
            return Err(RkError::new("restart arguments must be --name value pairs"));
        };
        let value = argv.get(index + 1).ok_or_else(|| RkError::new("restart arguments must be --name value pairs"))?;
        if !OPTIONAL.contains(&name) || values.contains_key(name) {
            return Err(RkError::new(format!("unknown or duplicate restart argument: {flag}")));
        }
        values.insert(name.to_owned(), value.clone());
        index += 2;
    }
    let control_root = PathBuf::from(values.get("control-root").ok_or_else(|| RkError::new("--control-root is required"))?);
    if !control_root.is_absolute() {
        return Err(RkError::new("--control-root must be an absolute path"));
    }
    let drain_timeout_ms = match values.get("drain-timeout-ms") {
        None => DEFAULT_DRAIN_TIMEOUT_MS,
        Some(text) => text.parse::<u64>().map_err(|_| RkError::new("--drain-timeout-ms must be a non-negative integer"))?,
    };
    let uid = match values.get("uid") {
        None => None,
        Some(text) => Some(text.parse::<u32>().map_err(|_| RkError::new("--uid must be a non-negative integer"))?),
    };
    let runtime_root = match values.get("runtime-root") {
        None => None,
        Some(text) if PathBuf::from(text).is_absolute() => Some(PathBuf::from(text)),
        Some(_) => return Err(RkError::new("--runtime-root must be an absolute path")),
    };
    Ok(RestartRequest {
        control_root,
        runtime_root,
        endpoint: values.get("endpoint").cloned(),
        drain_timeout_ms,
        task_name: values.get("task-name").cloned(),
        label: values.get("label").cloned(),
        plist: values.get("plist").map(PathBuf::from),
        uid,
        config_path: values.get("config").map(PathBuf::from),
    })
}

/// Probes until no request is open, bounded by `timeout_ms`. The probe error is propagated.
pub fn wait_for_drain(open: &dyn Fn() -> RkResult<u64>, timing: &Timing<'_>, timeout_ms: u64) -> RkResult<()> {
    let deadline = timing.clock.now_ms().saturating_add(timeout_ms);
    loop {
        let in_flight = open()?;
        if in_flight == 0 {
            return Ok(());
        }
        let now = timing.clock.now_ms();
        if now >= deadline {
            return Err(RkError::new(format!(
                "{REFUSED_PREFIX} {in_flight} broker request(s) still in flight after {timeout_ms}ms; the broker was left running (raise --drain-timeout-ms or retry when idle)"
            )));
        }
        (timing.sleep_ms)(DRAIN_POLL_MS.min(deadline - now));
    }
}

/// Waits for the drain, then stops and starts the service. Nothing is stopped unless the drain is clear.
pub fn restart_after_drain(service: &dyn Service, open: &dyn Fn() -> RkResult<u64>, timing: &Timing<'_>, timeout_ms: u64) -> RkResult<()> {
    wait_for_drain(open, timing, timeout_ms)?;
    service.stop()?;
    service.start().map_err(|error| RkError::new(format!("broker stopped but did not start: {}", error.message)))
}

/// What a `DRAIN_STATUS` answer means for a restart of the same runtime: how many requests hold it, and which rows do not.
///
/// A restart is held only by work the running broker is still doing: a request that is queued, running or resident, or one being admitted.
/// A row that is finished, or exists only as a record on disk, does not hold it: a job that ended with its process tree unproven gone
/// (`REAP_PENDING`), or a journal record or writer pin with no live job behind it. Startup recovery is what reads those trees and records
/// again, so refusing the restart for them refused the one documented way out of them (rustright#241: the Mac, 2026-11-16,
/// "1 broker request(s) still in flight after 20000ms" for a job that had ended 40 minutes earlier).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RestartDrain {
    /// Requests that hold the restart.
    pub blocking: u64,
    /// One line per row left to startup recovery: `job <id>: <state>, <why>`.
    pub left_to_recovery: Vec<String>,
}

/// Job states that end a job. A row in one of them is in the drain list only because its process tree or its record is unsettled.
const TERMINAL_STATES: [&str; 6] = ["SUCCEEDED", "FAILED", "CANCELLED", "TIMED_OUT", "REJECTED", "INTERRUPTED"];

/// Reads a `DRAIN_STATUS` answer (see [`RestartDrain`]). A row whose state this build does not know holds the restart: unknown is never idle.
pub fn restart_drain(status: &Value) -> RkResult<RestartDrain> {
    let rows = status.get("inFlight").and_then(Value::as_array).ok_or_else(|| RkError::new("broker returned an invalid drain status (no inFlight list)"))?;
    let open = status.get("open").and_then(Value::as_u64).ok_or_else(|| RkError::new("broker returned an invalid drain status (no open count)"))?;
    let mut left_to_recovery = Vec::new();
    for row in rows {
        let state = row.get("state").and_then(Value::as_str).unwrap_or("");
        let id = row.get("id").and_then(Value::as_str).unwrap_or("?");
        if TERMINAL_STATES.contains(&state) {
            let why = match row.get("reapPending").and_then(Value::as_str) {
                Some(reason) => format!("reap pending: {reason}"),
                None if row.get("treeUnreaped") == Some(&Value::Bool(true)) => "its process tree is not proven gone".to_owned(),
                None => "its record is not settled".to_owned(),
            };
            left_to_recovery.push(format!("job {id}: {state}, {why}"));
        } else if state == "PENDING" {
            // A record on disk with no live job behind it (a live job's own row comes first and hides its record).
            let phase = row.get("phase").and_then(Value::as_str).unwrap_or("record");
            left_to_recovery.push(format!("job {id}: {phase} record with no live job"));
        }
    }
    // `open` counts every row and every request being admitted; the rows left to recovery are the only ones taken off it.
    Ok(RestartDrain { blocking: open.saturating_sub(left_to_recovery.len() as u64), left_to_recovery })
}

#[cfg(test)]
mod restart_drain_tests {
    use super::*;
    use serde_json::json;

    fn status(open: u64, rows: Value) -> Value {
        json!({ "type": "DRAIN_STATUS", "open": open, "inFlight": rows })
    }

    #[test]
    fn a_finished_job_with_a_pending_reap_does_not_hold_a_restart() {
        let drain = restart_drain(&status(1, json!([{ "id": "3b1f1364", "state": "FAILED", "treeUnreaped": true, "reapPending": "process-session-enumeration-unavailable" }]))).unwrap();
        assert_eq!(drain.blocking, 0);
        assert_eq!(drain.left_to_recovery, vec!["job 3b1f1364: FAILED, reap pending: process-session-enumeration-unavailable".to_owned()]);
    }

    #[test]
    fn an_older_broker_that_names_no_reason_is_read_the_same_way() {
        let drain = restart_drain(&status(1, json!([{ "id": "old", "state": "FAILED", "treeUnreaped": true }]))).unwrap();
        assert_eq!(drain.blocking, 0);
        assert_eq!(drain.left_to_recovery, vec!["job old: FAILED, its process tree is not proven gone".to_owned()]);
    }

    #[test]
    fn a_record_on_disk_with_no_live_job_does_not_hold_a_restart() {
        let drain = restart_drain(&status(1, json!([{ "id": "p", "state": "PENDING", "phase": "JOURNALED" }]))).unwrap();
        assert_eq!(drain.blocking, 0);
        assert_eq!(drain.left_to_recovery, vec!["job p: JOURNALED record with no live job".to_owned()]);
    }

    #[test]
    fn queued_running_resident_and_admitting_work_holds_a_restart() {
        for state in ["QUEUED", "RUNNING", "RESIDENT"] {
            let drain = restart_drain(&status(1, json!([{ "id": "live", "state": state }]))).unwrap();
            assert_eq!((drain.blocking, drain.left_to_recovery.len()), (1, 0), "{state}");
        }
        // Two requests being admitted have no row yet: `open` counts them and nothing takes them off.
        assert_eq!(restart_drain(&status(2, json!([]))).unwrap().blocking, 2);
        // Live work beside a finished job: only the live one holds.
        let mixed = restart_drain(&status(2, json!([{ "id": "a", "state": "RUNNING" }, { "id": "b", "state": "FAILED", "treeUnreaped": true }]))).unwrap();
        assert_eq!((mixed.blocking, mixed.left_to_recovery.len()), (1, 1));
    }

    #[test]
    fn a_state_this_build_does_not_know_holds_a_restart() {
        let drain = restart_drain(&status(1, json!([{ "id": "x", "state": "SOMETHING_NEW" }]))).unwrap();
        assert_eq!((drain.blocking, drain.left_to_recovery.len()), (1, 0));
        assert_eq!(restart_drain(&status(1, json!([{ "id": "y" }]))).unwrap().blocking, 1);
    }

    #[test]
    fn an_answer_without_its_fields_is_an_error_never_a_clear_drain() {
        assert!(restart_drain(&json!({ "open": 0 })).is_err());
        assert!(restart_drain(&json!({ "inFlight": [] })).is_err());
    }
}
