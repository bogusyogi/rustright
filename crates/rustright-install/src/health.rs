//! Candidate health: the HANDSHAKE evaluator, the handshake retry loop, the data-readiness
//! wait, functional failure details and probe endpoints. Ports of `waitForBrokerDataReady`,
//! `functionalFailureDetail`, `healthProbeEndpoint` in `runtime.mjs`, and of the handshake
//! event handling shared by `runtime-cutover-macos.mjs` and `runtime-cutover-windows.mjs`.
//!
//! The functional probe (spawn the candidate on an isolated endpoint, run `cargo --version`
//! through it) lives in `probe.rs`. Activation takes a `health` closure, which the CLI wires to it.

use crate::transport::BrokerTransport;
use rustright_config::Platform;
use rustright_core::{Clock, RkError, RkResult};
use rustright_protocol::{RuntimeIdentity, INSTALLED_BROKER_PROTOCOL};
use serde_json::{json, Value};
use std::path::PathBuf;
use std::time::Duration;

/// The probe id the broker echoes in its activation-fence status. Node `runtime-health-probe`.
pub const RUNTIME_PROBE_ID: &str = "runtime-health-probe";
/// Status state while the activation fence is pending. Node `ACTIVATION_PENDING`.
pub const ACTIVATION_PENDING: &str = "ACTIVATION_PENDING";

/// Clock and sleep, injected so retry loops are testable without real time.
pub struct Timing<'a> {
    pub clock: &'a dyn Clock,
    pub sleep_ms: &'a dyn Fn(u64),
}

/// Reads one handshake event sequence. Returns the candidate's identity once a matching
/// `HANDSHAKE` has arrived (and, when `require_pending`, the fence reported `ACTIVATION_PENDING`),
/// `Ok(None)` while more events are needed, and an error for any refusal.
pub fn evaluate_handshake(events: &[Value], expected: &RuntimeIdentity, require_pending: bool, label: &str) -> RkResult<Option<RuntimeIdentity>> {
    let mut identity = None;
    let mut pending = false;
    for event in events {
        match event.get("type").and_then(Value::as_str) {
            Some("HANDSHAKE") => {
                let observed = event.get("runtime").and_then(|runtime| serde_json::from_value::<RuntimeIdentity>(runtime.clone()).ok());
                match observed {
                    Some(observed) if observed.ensure_matches(expected).is_ok() && observed.schema == expected.schema => {
                        identity = Some(observed);
                    }
                    _ => return Err(RkError::new(format!("{label} HANDSHAKE identity mismatch"))),
                }
            }
            Some("STATUS") if event.get("code").and_then(Value::as_str) == Some("EXTERNAL_ROOT_UNREADABLE") => {
                let path = event.get("path").and_then(Value::as_str).unwrap_or("");
                let errno = event.get("errno").map(Value::to_string).unwrap_or_default();
                return Err(RkError::new(format!("EXTERNAL_ROOT_UNREADABLE: {path} ({errno})")));
            }
            Some("STATUS") if event.get("id").and_then(Value::as_str) == Some(RUNTIME_PROBE_ID) && event.get("state").and_then(Value::as_str) == Some(ACTIVATION_PENDING) => {
                pending = true;
            }
            Some("RESULT") if require_pending => {
                let detail = ["code", "status"].iter().find_map(|key| event.get(*key).filter(|value| !value.is_null()).map(value_text)).unwrap_or_else(|| "rejected".to_owned());
                return Err(RkError::new(format!("{label} did not prove activation fence: {detail}")));
            }
            _ => {}
        }
    }
    Ok(identity.filter(|_| !require_pending || pending))
}

fn value_text(value: &Value) -> String {
    value.as_str().map_or_else(|| value.to_string(), str::to_owned)
}

/// Performs the candidate handshake, retrying until `timeout_ms` from now. A digest or
/// identity refusal is retried too, and the final error carries the last refusal, as Node does.
/// `timed out` and `EXTERNAL_ROOT_UNREADABLE` are not retried. Node `handshake`.
pub fn handshake(transport: &dyn BrokerTransport, endpoint: &str, manifest: &RuntimeIdentity, timeout_ms: u64, require_pending: bool, label: &str, timing: &Timing<'_>) -> RkResult<RuntimeIdentity> {
    let deadline = timing.clock.now_ms().saturating_add(timeout_ms);
    let request = json!({ "type": "STATUS", "protocol": INSTALLED_BROKER_PROTOCOL, "runtime": manifest.for_installed_broker(), "id": RUNTIME_PROBE_ID });
    let mut last = String::from("unknown error");
    while timing.clock.now_ms() <= deadline {
        let left = deadline.saturating_sub(timing.clock.now_ms()).max(1);
        let complete = |events: &[Value]| evaluate_handshake(events, manifest, require_pending, label).map_or(true, |found| found.is_some());
        let outcome = transport.exchange(endpoint, &request, Duration::from_millis(left), &complete).and_then(|events| evaluate_handshake(&events, manifest, require_pending, label));
        match outcome {
            Ok(Some(identity)) => return Ok(identity),
            Ok(None) => last = format!("{label} is initializing"),
            Err(error) => {
                let message = error.message.clone();
                if message.contains("timed out") || message.contains("EXTERNAL_ROOT_UNREADABLE") || message.contains("digest mismatch") {
                    return Err(error);
                }
                last = message;
            }
        }
        let remaining = deadline.saturating_sub(timing.clock.now_ms());
        (timing.sleep_ms)(25.min(remaining.max(1)));
    }
    Err(RkError::new(format!("{label} HANDSHAKE unavailable within {timeout_ms}ms: {last}")))
}

/// Waits until the broker reports `READY`. `RK_DATA_ROOT_INITIALIZING` is polled until the
/// deadline; any other non-ready answer fails at once. Node `waitForBrokerDataReady`.
pub fn wait_for_broker_data_ready(timeout_ms: u64, timing: &Timing<'_>, query: &dyn Fn(u64) -> RkResult<Value>) -> RkResult<Value> {
    let deadline = timing.clock.now_ms().saturating_add(timeout_ms);
    loop {
        let now = timing.clock.now_ms();
        if now >= deadline {
            return Err(RkError::new("broker data readiness timed out"));
        }
        let status = query(deadline - now)?;
        if status.get("type").and_then(Value::as_str) == Some("STATUS") && status.get("state").and_then(Value::as_str) == Some("READY") {
            return Ok(status);
        }
        let code = status.get("code").and_then(Value::as_str);
        if code != Some("RK_DATA_ROOT_INITIALIZING") {
            let detail = code.or_else(|| status.get("state").and_then(Value::as_str)).or_else(|| status.get("error").and_then(Value::as_str)).unwrap_or("unknown");
            // The code alone hides the cause (the Dell split of 2026-11-03 failed RK_DATA_ROOT_INITIALIZATION_FAILED and the rollback removed the
            // broker's own log): the status reply carries the path and the error the broker hit, so they go into the message too.
            let path = status.get("path").and_then(Value::as_str).map(|path| format!(" at {path}")).unwrap_or_default();
            let error = status.get("error").and_then(Value::as_str).filter(|error| Some(*error) != Some(detail)).map(|error| format!(": {error}")).unwrap_or_default();
            return Err(RkError::new(format!("broker data readiness failed: {detail}{path}{error}")));
        }
        let remaining = deadline.saturating_sub(timing.clock.now_ms());
        (timing.sleep_ms)(25.min(remaining));
    }
}

/// The most specific failure text of a functional-probe event. Node `functionalFailureDetail`.
pub fn functional_failure_detail(event: &Value) -> String {
    let receipt = event.get("receipt");
    let pick = |value: Option<&Value>| value.filter(|value| !value.is_null()).map(value_text);
    pick(event.get("error"))
        .or_else(|| pick(receipt.and_then(|receipt| receipt.get("error"))))
        .or_else(|| pick(receipt.and_then(|receipt| receipt.get("reason"))))
        .or_else(|| pick(event.get("status")))
        .unwrap_or_else(|| "unknown".to_owned())
}

/// Endpoint for an isolated health probe, unique per probe id. Windows uses a named pipe;
/// POSIX uses a socket in the temporary directory. Node `healthProbeEndpoint`.
pub fn health_probe_endpoint(platform: Platform, id: &str) -> RkResult<String> {
    if id.is_empty() {
        return Err(RkError::new("health probe id is required"));
    }
    if platform == Platform::Windows {
        return Ok(format!(r"\\.\pipe\rustright-health-{id}"));
    }
    let path: PathBuf = std::env::temp_dir().join(format!("rk-{id}.health.sock"));
    Ok(path.to_string_lossy().into_owned())
}
