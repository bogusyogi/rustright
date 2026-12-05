//! `rustright quiet`: a client-held quiet lease on the broker, for timing-sensitive work (browser fixtures, the hang
//! watchdog, the daemon, TLS and job-queue tests) that fails when another chat's build shares the host.
//!
//! - `rustright quiet acquire --ttl-ms <ms> --reason "<text>" [--wait-drain-ms <ms>] [--holder-pid <pid>] [--json]`:
//!   raises the broker's quiet gate, waits for the foreign work already running to finish, and prints the lease id
//!   once it is granted. While it is held the broker queues every other root (it refuses nobody) and starts only the
//!   roots that run under the lease: `RUSTRIGHT_QUIET_LEASE=<id> rustright cargo test`. It blocks until granted or until
//!   `--wait-drain-ms` runs out, then exits non-zero with nothing held. The lease ends at its TTL (at most 30 minutes),
//!   when its holder is gone, or when a cutover takes the drain fence.
//! - `rustright quiet release <lease-id>`: ends the lease; idempotent.
//! - `rustright quiet status`: the lease in force, the load around it and the recent ends, as JSON.
//!
//! The holder is the process whose life keeps the lease: by default the parent of this command, so a gate script that
//! runs `quiet acquire` holds it for as long as the script lives. Inside a broker job (`RUSTRIGHT_PARENT_REQUEST_ID`
//! set) it is that job. `--holder-pid <pid>` names a longer-lived process; `--holder-pid 0` names none, and only the
//! TTL ends the lease.

use crate::cli::{endpoint, load_runtime, EXIT_FAILURE};
use crate::client;
use crate::shims::{env_var, ENV_PARENT_REQUEST_ID};
use rustright_core::{RkError, RkResult};
use rustright_protocol::{BrokerRequest, EnvelopeRequest, JobIdRequest, QuietAcquireRequest, BUILD_CONTROL_PROTOCOL};
use serde_json::Value;
use std::collections::BTreeMap;
use std::io::Write;

const USAGE: &str =
    "usage: rustright quiet acquire --ttl-ms <ms> --reason \"<text>\" [--wait-drain-ms <ms>] [--holder-pid <pid>] [--json]\n       rustright quiet release <lease-id>\n       rustright quiet status";

/// What the command line asks for.
#[derive(Debug, PartialEq)]
enum Command {
    Acquire { ttl_ms: u64, reason: String, wait_drain_ms: u64, holder_pid: Option<u32>, json: bool },
    Release { id: String },
    Status,
}

fn number(value: Option<&String>, flag: &str) -> RkResult<u64> {
    value.and_then(|text| text.trim().parse::<u64>().ok()).ok_or_else(|| RkError::new(format!("{flag} takes a non-negative whole number")))
}

fn parse(args: &[String]) -> RkResult<Command> {
    let usage = || RkError::new(USAGE);
    match args.first().map(String::as_str) {
        Some("status") if args.len() == 1 => Ok(Command::Status),
        Some("release") => match args.get(1..) {
            Some([id]) if !id.is_empty() && !id.starts_with("--") => Ok(Command::Release { id: id.clone() }),
            _ => Err(usage()),
        },
        Some("acquire") => {
            let (mut ttl_ms, mut reason, mut wait_drain_ms, mut holder_pid, mut json) = (None, None, 0u64, None, false);
            let mut rest = args[1..].iter();
            while let Some(flag) = rest.next() {
                match flag.as_str() {
                    "--ttl-ms" => ttl_ms = Some(number(rest.next(), "--ttl-ms")?),
                    "--wait-drain-ms" => wait_drain_ms = number(rest.next(), "--wait-drain-ms")?,
                    "--reason" => reason = rest.next().cloned(),
                    "--holder-pid" => holder_pid = Some(u32::try_from(number(rest.next(), "--holder-pid")?).map_err(|_| RkError::new("--holder-pid is not a process id"))?),
                    "--json" => json = true,
                    _ => return Err(usage()),
                }
            }
            let ttl_ms = ttl_ms.ok_or_else(|| RkError::new("quiet acquire needs --ttl-ms <ms>"))?;
            let reason = reason.filter(|text| !text.trim().is_empty()).ok_or_else(|| RkError::new("quiet acquire needs --reason \"<text>\""))?;
            Ok(Command::Acquire { ttl_ms, reason, wait_drain_ms, holder_pid, json })
        }
        _ => Err(usage()),
    }
}

/// Who holds the lease: `(holder pid, owner job)`. An explicit `--holder-pid` wins (`0` names none); else the broker
/// job this command runs inside; else this command's parent process.
fn holder(environment: &BTreeMap<String, String>, explicit: Option<u32>, parent: Option<u32>) -> (Option<u32>, Option<String>) {
    match explicit {
        Some(0) => (None, None),
        Some(pid) => (Some(pid), None),
        None => match env_var(environment, ENV_PARENT_REQUEST_ID).map(|job| job.trim()).filter(|job| !job.is_empty()) {
            Some(job) => (None, Some(job.to_owned())),
            None => (parent.filter(|pid| *pid != 0), None),
        },
    }
}

/// What `quiet acquire` prints and exits with for the broker's answer: the lease id on success (the whole event with
/// `--json`), else the typed code and why, with nothing held.
fn acquire_outcome(event: &Value, json: bool) -> (Option<String>, Option<String>, i32) {
    if event.get("granted").and_then(Value::as_bool) == Some(true) {
        let text = if json { event.to_string() } else { event.get("id").and_then(Value::as_str).unwrap_or_default().to_owned() };
        return (Some(text), None, 0);
    }
    let code = event.get("code").and_then(Value::as_str).unwrap_or("LEASE_REFUSED");
    let error = event.get("error").and_then(Value::as_str).unwrap_or("the broker did not grant a quiet lease");
    (json.then(|| event.to_string()), Some(format!("{code}: {error}")), EXIT_FAILURE)
}

/// Entry point for `rustright quiet ...`; `args` excludes `quiet`.
pub fn run(args: &[String], environment: &BTreeMap<String, String>, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let command = match parse(args) {
        Ok(command) => command,
        Err(error) => {
            let _ = writeln!(err, "{}", error.message);
            return 2;
        }
    };
    let result = (|| -> RkResult<(Option<String>, Option<String>, i32)> {
        let runtime = load_runtime()?;
        let endpoint = endpoint(environment)?;
        match command {
            Command::Acquire { ttl_ms, reason, wait_drain_ms, holder_pid, json } => {
                let (holder_pid, owner_job) = holder(environment, holder_pid, rustright_process::parent_pid());
                let request = QuietAcquireRequest { protocol: BUILD_CONTROL_PROTOCOL.to_owned(), runtime: runtime.clone(), ttl_ms, reason, wait_drain_ms, holder_pid, owner_job };
                let done = client::send(&endpoint, &BrokerRequest::QuietAcquire(request), &runtime, &["QUIET_LEASE"], client::Flavor::Job, &mut |_| {})?;
                Ok(acquire_outcome(&done.event, json))
            }
            Command::Release { id } => {
                let request = JobIdRequest { protocol: BUILD_CONTROL_PROTOCOL.to_owned(), runtime: runtime.clone(), id };
                let done = client::send(&endpoint, &BrokerRequest::QuietRelease(request), &runtime, &["QUIET_RELEASED"], client::Flavor::Job, &mut |_| {})?;
                Ok((Some(done.event.to_string()), None, 0))
            }
            Command::Status => {
                let request = EnvelopeRequest { protocol: BUILD_CONTROL_PROTOCOL.to_owned(), runtime: runtime.clone() };
                let done = client::send(&endpoint, &BrokerRequest::QuietStatus(request), &runtime, &["QUIET_STATUS"], client::Flavor::Job, &mut |_| {})?;
                Ok((Some(done.event.to_string()), None, 0))
            }
        }
    })();
    match result {
        Ok((stdout, stderr, code)) => {
            if let Some(text) = stdout {
                let _ = writeln!(out, "{text}");
            }
            if let Some(text) = stderr {
                let _ = writeln!(err, "{text}");
            }
            code
        }
        Err(error) => {
            let _ = writeln!(err, "{}", client::error_code_text(&error));
            EXIT_FAILURE
        }
    }
}
