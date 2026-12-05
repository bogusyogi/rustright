//! `rustright prune --dry-run [--json]`: ask the broker for the retention plan and print it (issue #94).
//!
//! Pruning itself is not a command: the broker applies retention on every maintenance tick. This only shows
//! what it would remove now, and how much that would reclaim. Nothing is deleted.

use crate::cli::{endpoint, load_runtime, root_options, EXIT_FAILURE};
use crate::client;
use rustright_config::managed_roots::resolve_managed_roots;
use rustright_core::RkResult;
use rustright_state::{retention_report, RetentionReport};
use serde_json::Value;
use std::collections::BTreeMap;
use std::io::Write;

const USAGE: &str = "rustright: usage: rustright prune --dry-run [--json] [--idle-days N]";
/// A current target unused this long counts as stale (the broker's stale-idle rule).
pub const DEFAULT_IDLE_DAYS: u64 = 14;

/// Parsed `prune` arguments.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Args {
    pub json: bool,
    pub idle_days: u64,
}

/// Parses the arguments after `prune`; `None` is a usage error. `--dry-run` is required.
pub fn parse_args(args: &[String]) -> Option<Args> {
    let (mut dry_run, mut json, mut idle_days) = (false, false, None);
    let mut iter = args.iter();
    while let Some(arg) = iter.next() {
        match arg.as_str() {
            "--dry-run" if !dry_run => dry_run = true,
            "--json" if !json => json = true,
            "--idle-days" if idle_days.is_none() => idle_days = Some(iter.next()?.parse::<u64>().ok()?),
            _ => return None,
        }
    }
    dry_run.then_some(Args { json, idle_days: idle_days.unwrap_or(DEFAULT_IDLE_DAYS) })
}

fn mib(bytes: u64) -> String {
    format!("{:.1} MiB", bytes as f64 / (1024.0 * 1024.0))
}

/// JSON form of the workspace retention report.
pub fn retention_json(report: &RetentionReport, idle_days: u64) -> Value {
    serde_json::json!({
        "idleDays": idle_days,
        "totalBytes": report.total_bytes,
        "complete": report.complete(),
        "rootMissing": report.root_missing,
        "protected": report.protected.iter().map(|p| serde_json::json!({
            "workspace": p.workspace_key, "generation": p.generation, "path": p.path.display().to_string(), "bytes": p.bytes,
            "protectedUnits": p.protected_units, "declined": p.declined,
        })).collect::<Vec<_>>(),
        "candidates": report.candidates.iter().map(|c| serde_json::json!({
            "workspace": c.workspace_key, "root": c.canonical_root, "generation": c.generation,
            "path": c.path.display().to_string(), "bytes": c.bytes, "lastUsedAt": c.last_used_at(),
            "reason": c.reason, "detail": c.detail,
        })).collect::<Vec<_>>(),
        "unreadable": report.unreadable.iter().map(|(p, e)| serde_json::json!({ "path": p.display().to_string(), "error": e })).collect::<Vec<_>>(),
    })
}

/// Sorted table (largest first) of what automatic retention would delete, plus the total.
pub fn render_retention(report: &RetentionReport, idle_days: u64) -> String {
    let mut lines = vec![format!("workspace retention (targets idle > {idle_days} day(s)); automatic deletion would remove:")];
    if report.candidates.is_empty() {
        lines.push("  nothing".into());
    }
    for c in &report.candidates {
        let used = c.last_used_at().unwrap_or_else(|| "unknown".into());
        lines.push(format!("  {:>11}  {:<24}  {:<16}  {}  ({})", mib(c.bytes), used, c.reason, c.path.display(), c.detail));
    }
    for protected in &report.protected {
        let why = protected.declined.map_or_else(|| format!("{} protected unit(s)", protected.protected_units), |declined| format!("nothing proven stale: {declined}"));
        lines.push(format!("  {:>11}  protected (not reclaimable)  {}  ({why})", mib(protected.bytes), protected.path.display()));
    }
    for (path, error) in &report.unreadable {
        lines.push(format!("  unreadable {}: {error}", path.display()));
    }
    if report.root_missing {
        lines.push("  workspace root does not exist (no workspace was ever made here)".into());
    }
    if !report.complete() {
        lines.push("  INCOMPLETE: some paths could not be read, so the candidates are a lower bound".into());
    }
    lines.push(format!("workspace total: {} across {} director(ies)", mib(report.total_bytes), report.candidates.len()));
    lines.join(
        "
",
    )
}

fn gib(bytes: u64) -> String {
    format!("{:.1} GiB", bytes as f64 / (1024.0 * 1024.0 * 1024.0))
}

/// Bytes the plan would reclaim: every toolchain entry whose action is `remove`.
pub fn total_reclaim(plan: &Value) -> u64 {
    plan.pointer("/toolchains/toolchains").and_then(Value::as_array).map(|entries| entries.iter().filter(|e| e["action"] == "remove").filter_map(|e| e["bytes"].as_u64()).sum()).unwrap_or(0)
}

/// Human report of a `PRUNE_PLAN` plan.
pub fn render_text(plan: &Value) -> String {
    let mut lines = vec!["rustright prune --dry-run (nothing is deleted)".to_owned()];
    if let Some(toolchains) = plan.get("toolchains") {
        let flag = |key: &str| if toolchains[key].as_bool().unwrap_or(false) { "yes" } else { "no" };
        lines.push(format!("toolchains (pruning on: {}, every pin read: {}):", flag("pruneEnabled"), flag("pinsComplete")));
        let entries = toolchains["toolchains"].as_array().cloned().unwrap_or_default();
        if entries.is_empty() {
            lines.push("  none registered".into());
        }
        for entry in &entries {
            let action = entry["action"].as_str().unwrap_or("?");
            let path = entry["path"].as_str().unwrap_or("?");
            let detail = match action {
                "keep" => format!("pinned by {}", entry["pinnedBy"].as_array().map(|p| p.iter().filter_map(Value::as_str).collect::<Vec<_>>().join(", ")).unwrap_or_default()),
                "remove" => format!("{} (toolchain-unpinned)", gib(entry["bytes"].as_u64().unwrap_or(0))),
                _ => format!("{} unpinned, not removed here (store not RustRight-owned, pins unknown, or pruning off)", gib(entry["bytes"].as_u64().unwrap_or(0))),
            };
            lines.push(format!("  {action:<6} {path}  {detail}"));
        }
        if let Some(error) = toolchains.get("error") {
            lines.push(format!("  error: {error}"));
        }
    }
    let removable = plan.pointer("/toolchains/toolchains").and_then(Value::as_array).map_or(0, |e| e.iter().filter(|e| e["action"] == "remove").count());
    lines.push(format!("would reclaim: {} across {removable} item(s)", gib(total_reclaim(plan))));
    lines.join("\n")
}

/// Runs the command against `fetch`, which returns the broker's `plan`. Split out so the output is testable.
pub fn run_with(args: &[String], fetch: &dyn Fn() -> RkResult<Value>, retention: &dyn Fn(u64, Option<&str>) -> RetentionReport, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let Some(parsed) = parse_args(args) else {
        let _ = writeln!(err, "{USAGE}");
        return EXIT_FAILURE;
    };
    // The workspace report reads only disk state, so it prints even when the broker cannot be asked.
    let (plan, status) = match fetch() {
        Ok(plan) => (plan, 0),
        Err(error) => {
            let _ = writeln!(err, "rustright: {}", error.message);
            (serde_json::json!({ "toolchains": { "toolchains": [], "error": error.message } }), EXIT_FAILURE)
        }
    };
    // E2E L8-01: the workspaces are read from the data root the broker serves (it names it in the plan), not from the root this client
    // would guess from its own environment: a guess that misses reported "nothing to remove" for a root it never read.
    let workspaces = retention(parsed.idle_days, plan.get("dataRoot").and_then(Value::as_str));
    let text = if parsed.json {
        serde_json::json!({ "dryRun": true, "reclaimBytes": total_reclaim(&plan), "plan": plan, "workspaces": retention_json(&workspaces, parsed.idle_days) }).to_string()
    } else {
        format!(
            "{}
{}",
            render_text(&plan),
            render_retention(&workspaces, parsed.idle_days)
        )
    };
    let _ = writeln!(out, "{text}");
    status
}

/// Entry point for `rustright prune ...`; `args` excludes `prune`.
pub fn run(args: &[String], environment: &BTreeMap<String, String>, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let fetch = || -> RkResult<Value> {
        let runtime = load_runtime()?;
        let endpoint = endpoint(environment)?;
        let done = client::prune_plan(&endpoint, &runtime, &mut |_| {})?;
        Ok(done.event.get("plan").cloned().unwrap_or(Value::Null))
    };
    let retention = |idle_days: u64, broker_data_root: Option<&str>| {
        let roots = resolve_managed_roots(&root_options(environment));
        let ws = rustright_core::layout::build_dir(std::path::Path::new(broker_data_root.unwrap_or(&roots.data_root))).join("ws");
        let now = rustright_core::system_now_ms();
        retention_report(&ws, now, idle_days.saturating_mul(86_400_000))
    };
    run_with(args, &fetch, &retention, out, err)
}
