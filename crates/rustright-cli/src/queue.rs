//! `rustright queue`: the owner's view of the broker queue and its reorder (#103).
//!
//! - `rustright queue [--json]`: queued and running jobs, queue order first.
//! - `rustright queue promote <job-id|owner/name> --approved-by <note> [--for <duration>]`: moves a queued job, or
//!   every job of a repository (now and until the promotion ends), to the top of the queue. A promotion only reorders
//!   the queue; it never stops a running job.
//! - `rustright queue clear <job-id|owner/name>`: removes a promotion.

use crate::cli::{endpoint, load_runtime, EXIT_FAILURE};
use crate::client;
use rustright_core::{RkError, RkResult};
use rustright_protocol::{BrokerRequest, PromoteRequest, BUILD_CONTROL_PROTOCOL};
use serde_json::Value;
use std::collections::BTreeMap;
use std::io::Write;

const USAGE: &str = "usage: rustright queue [--json]\n       rustright queue promote <job-id|owner/name> --approved-by <note> [--for <30m|2h|1d>]\n       rustright queue clear <job-id|owner/name>";

/// What the command line asks for.
#[derive(Debug, PartialEq)]
enum Command {
    List { json: bool },
    Promote { target: String, approved_by: String, for_ms: Option<u64> },
    Clear { target: String },
}

/// `30m`, `2h`, `1d`, `90s` or plain milliseconds.
fn parse_duration_ms(text: &str) -> Option<u64> {
    let (number, unit) = text.trim().split_at(text.trim().find(|c: char| !c.is_ascii_digit()).unwrap_or(text.trim().len()));
    let value: u64 = number.parse().ok()?;
    let scale = match unit {
        "" | "ms" => 1,
        "s" => 1_000,
        "m" => 60_000,
        "h" => 3_600_000,
        "d" => 86_400_000,
        _ => return None,
    };
    value.checked_mul(scale).filter(|ms| *ms > 0)
}

fn parse(args: &[String]) -> RkResult<Command> {
    let usage = || RkError::new(USAGE);
    match args.first().map(String::as_str) {
        None => Ok(Command::List { json: false }),
        Some("--json") if args.len() == 1 => Ok(Command::List { json: true }),
        Some("list") => Ok(Command::List { json: args.get(1).map(String::as_str) == Some("--json") }),
        Some("clear") => match args.get(1..) {
            Some([target]) => Ok(Command::Clear { target: target.clone() }),
            _ => Err(usage()),
        },
        Some("promote") => {
            let target = args.get(1).filter(|t| !t.starts_with("--")).cloned().ok_or_else(usage)?;
            let (mut approved_by, mut for_ms) = (None, None);
            let mut rest = args[2..].iter();
            while let Some(flag) = rest.next() {
                match flag.as_str() {
                    "--approved-by" => approved_by = rest.next().cloned(),
                    "--for" => for_ms = Some(rest.next().and_then(|v| parse_duration_ms(v)).ok_or_else(|| RkError::new("--for takes a duration such as 30m, 2h or 1d"))?),
                    _ => return Err(usage()),
                }
            }
            let approved_by = approved_by.filter(|note| !note.trim().is_empty()).ok_or_else(|| RkError::new("queue promote needs the owner's approval: --approved-by \"<who, why>\""))?;
            Ok(Command::Promote { target, approved_by, for_ms })
        }
        _ => Err(usage()),
    }
}

/// One line per job: queued ones in queue order, then the running ones.
fn render(list: &Value) -> String {
    let jobs = list.get("inFlight").and_then(Value::as_array).cloned().unwrap_or_default();
    let field = |job: &Value, key: &str| job.get(key).and_then(Value::as_str).unwrap_or("").to_owned();
    let mut queued: Vec<&Value> = jobs.iter().filter(|j| field(j, "state") == "QUEUED").collect();
    queued.sort_by_key(|j| j.get("position").and_then(Value::as_u64).unwrap_or(u64::MAX));
    let running: Vec<&Value> = jobs.iter().filter(|j| field(j, "state") != "QUEUED").collect();
    let mut out = Vec::new();
    out.push(format!("queued ({})", queued.len()));
    for job in &queued {
        let position = job.get("position").and_then(Value::as_u64).map_or("-".to_owned(), |p| p.to_string());
        out.push(format!("  {position:>3}  {:<8} {}  {}  [{}]", field(job, "priority"), field(job, "id"), field(job, "command"), field(job, "workspace")));
    }
    out.push(format!("running ({})", running.len()));
    for job in &running {
        out.push(format!("       {:<8} {}  {}  [{}]", field(job, "priority"), field(job, "id"), field(job, "command"), field(job, "workspace")));
    }
    out.join("\n")
}

/// Entry point for `rustright queue ...`; `args` excludes `queue`.
pub fn run(args: &[String], environment: &BTreeMap<String, String>, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let command = match parse(args) {
        Ok(command) => command,
        Err(error) => {
            let _ = writeln!(err, "{}", error.message);
            return 2;
        }
    };
    let result = (|| -> RkResult<String> {
        let runtime = load_runtime()?;
        let endpoint = endpoint(environment)?;
        match command {
            Command::List { json } => {
                let done = client::list_jobs(&endpoint, &runtime, &mut |_| {})?;
                Ok(if json { done.event.to_string() } else { render(&done.event) })
            }
            Command::Promote { target, approved_by, for_ms } => {
                let now = rustright_core::system_now_ms();
                let request =
                    PromoteRequest { protocol: BUILD_CONTROL_PROTOCOL.to_owned(), runtime: runtime.clone(), target, approved_by, until_ms: for_ms.map(|ms| now.saturating_add(ms)), clear: false };
                let done = client::send(&endpoint, &BrokerRequest::Promote(request), &runtime, &["PROMOTED"], client::Flavor::Job, &mut |_| {})?;
                Ok(done.event.to_string())
            }
            Command::Clear { target } => {
                let request = PromoteRequest { protocol: BUILD_CONTROL_PROTOCOL.to_owned(), runtime: runtime.clone(), target, approved_by: String::new(), until_ms: None, clear: true };
                let done = client::send(&endpoint, &BrokerRequest::Promote(request), &runtime, &["PROMOTED"], client::Flavor::Job, &mut |_| {})?;
                Ok(done.event.to_string())
            }
        }
    })();
    match result {
        Ok(text) => {
            let _ = writeln!(out, "{text}");
            0
        }
        Err(error) => {
            let _ = writeln!(err, "{}", client::error_code_text(&error));
            EXIT_FAILURE
        }
    }
}
