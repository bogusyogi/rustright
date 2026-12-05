//! The exit status of a finished job, as the client reports it (issue #40: "exit code held").
//!
//! The broker puts `exitCode` on every terminal `RESULT`, and the client returns it unchanged, so a command run
//! through `rustright run -- <command>` fails the shell the same way the command failed. This module hardens
//! the two cases the plain `exitCode`-or-0 rule got wrong:
//!
//! - a terminal `RESULT` that names a non-success `status` but carries no usable `exitCode` is never read as
//!   success: it reports 125, the broker's own "the job did not run to a command exit" status;
//! - an `exitCode` outside the 32-bit range (a truncating cast could turn it into 0) also reports 125.
//!
//! Anything that is not a `RESULT` (a `STATUS` or `list` reply) keeps the old rule: its `exitCode`, else 0.

use serde_json::Value;

/// The status a terminal event without a trustworthy exit code reports.
pub const UNKNOWN_FAILURE: i32 = 125;

/// Terminal statuses that count as success.
const SUCCESS_STATUSES: [&str; 2] = ["SUCCEEDED", "RESIDENT"];

/// The process exit status for a terminal (or STATUS) event.
pub fn terminal_exit_code(event: &Value) -> i32 {
    if let Some(code) = event.get("exitCode").and_then(Value::as_i64) {
        return i32::try_from(code).unwrap_or(UNKNOWN_FAILURE);
    }
    // An `exitCode` that is present but not an integer is as untrustworthy as one that is missing.
    let present = event.get("exitCode").is_some_and(|value| !value.is_null());
    let is_result = event.get("type").and_then(Value::as_str) == Some("RESULT");
    let failed_status = event.get("status").and_then(Value::as_str).is_some_and(|status| !SUCCESS_STATUSES.contains(&status));
    if present || (is_result && failed_status) {
        UNKNOWN_FAILURE
    } else {
        0
    }
}
