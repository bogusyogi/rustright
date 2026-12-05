//! `rustright-parity`: runs the parity scenarios and writes `parity-report.json`.
//!
//! ```text
//! rustright-parity list
//! rustright-parity discover [--root <dir>] [--overrides <file>] [--json]
//! rustright-parity run (--apps <file> | --discover [--root <dir>] [--overrides <file>])
//!     --scenarios <ids|all> --out <dir> [--only <name,...>]
//!     [--live-config <path>] [--rust-broker <path>]
//! ```
//!
//! Exit status: 0 when every scenario passed, 1 when any failed, 2 on a usage or setup error.

use rustright_parity::discover::{default_root, discover, load_overrides, render_text, Overrides};
use rustright_parity::report::write_report;
use rustright_parity::{default_live_config, live_head, load_apps, registry, run_scenarios, select, Ctx, Host};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::process::ExitCode;

const USAGE: &str = "usage:
  rustright-parity list
  rustright-parity discover [--root <dir>] [--overrides <file>] [--json]
  rustright-parity run (--apps <file> | --discover [--root <dir>] [--overrides <file>]) \
--scenarios <ids|all> --out <dir> [--only <name,...>] \
[--live-config <path>] [--rust-broker <path>]";

/// Default overrides file, relative to the working directory.
const DEFAULT_OVERRIDES: &str = "parity/overrides.json";

/// Flags that take a value, per subcommand.
const RUN_VALUE_FLAGS: [&str; 8] = ["apps", "scenarios", "out", "live-config", "rust-broker", "root", "overrides", "only"];
const RUN_BOOL_FLAGS: [&str; 1] = ["discover"];
const DISCOVER_VALUE_FLAGS: [&str; 2] = ["root", "overrides"];
const DISCOVER_BOOL_FLAGS: [&str; 1] = ["json"];

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match dispatch(&args) {
        Ok(code) => code,
        Err(message) => {
            eprintln!("rustright-parity: {message}");
            eprintln!("{USAGE}");
            ExitCode::from(2)
        }
    }
}

fn dispatch(args: &[String]) -> Result<ExitCode, String> {
    match args.first().map(String::as_str) {
        Some("list") => {
            for scenario in registry() {
                println!("{}", scenario.id());
            }
            Ok(ExitCode::SUCCESS)
        }
        Some("discover") => discover_command(&parse_flags(&args[1..], &DISCOVER_VALUE_FLAGS, &DISCOVER_BOOL_FLAGS)?),
        Some("run") => run(&parse_flags(&args[1..], &RUN_VALUE_FLAGS, &RUN_BOOL_FLAGS)?),
        _ => Err("expected a subcommand: run, discover or list".to_string()),
    }
}

/// Parses `--name value` and bare `--name` boolean flags. Unknown flags, repeats
/// and missing values are errors. Boolean flags are stored as `"true"`.
fn parse_flags(args: &[String], value_flags: &[&str], bool_flags: &[&str]) -> Result<BTreeMap<String, String>, String> {
    let mut flags = BTreeMap::new();
    let mut iter = args.iter();
    while let Some(flag) = iter.next() {
        let name = flag.strip_prefix("--").ok_or_else(|| format!("unknown argument: {flag}"))?;
        let value = if bool_flags.contains(&name) {
            "true".to_string()
        } else if value_flags.contains(&name) {
            iter.next().ok_or_else(|| format!("{flag} needs a value"))?.clone()
        } else {
            return Err(format!("unknown argument: {flag}"));
        };
        if flags.insert(name.to_string(), value).is_some() {
            return Err(format!("{flag} given twice"));
        }
    }
    Ok(flags)
}

/// The overrides file: `--overrides`, else `parity/overrides.json` when it exists.
fn overrides_from(flags: &BTreeMap<String, String>) -> Result<Overrides, String> {
    let path = match flags.get("overrides") {
        Some(path) => PathBuf::from(path),
        None => {
            let default = Path::new(DEFAULT_OVERRIDES);
            if !default.is_file() {
                return Err(format!("no overrides file: pass --overrides <file> or run from the rustright checkout ({DEFAULT_OVERRIDES})"));
            }
            default.to_path_buf()
        }
    };
    load_overrides(&path).map_err(|error| error.message)
}

fn root_from(flags: &BTreeMap<String, String>) -> PathBuf {
    flags.get("root").map(PathBuf::from).unwrap_or_else(default_root)
}

fn discover_command(flags: &BTreeMap<String, String>) -> Result<ExitCode, String> {
    let overrides = overrides_from(flags)?;
    let discovery = discover(&root_from(flags), &overrides).map_err(|error| error.message)?;
    if flags.contains_key("json") {
        let text = serde_json::to_string_pretty(&discovery).map_err(|error| format!("cannot encode inventory: {error}"))?;
        println!("{text}");
    } else {
        print!("{}", render_text(&discovery));
    }
    Ok(ExitCode::SUCCESS)
}

fn run(flags: &BTreeMap<String, String>) -> Result<ExitCode, String> {
    let required = |name: &str| flags.get(name).cloned().ok_or_else(|| format!("--{name} is required"));
    let discovering = flags.contains_key("discover");
    if discovering == flags.contains_key("apps") {
        return Err("run needs exactly one of --apps <file> or --discover".to_string());
    }
    if !discovering && (flags.contains_key("root") || flags.contains_key("overrides")) {
        return Err("--root and --overrides apply only with --discover".to_string());
    }
    let scenarios_spec = required("scenarios")?;
    let out_dir = PathBuf::from(required("out")?);
    let only: Vec<String> = flags.get("only").map(|list| list.split(',').map(str::trim).filter(|name| !name.is_empty()).map(str::to_string).collect()).unwrap_or_default();

    let host = Host::current().map_err(|error| error.message)?;
    let mut apps = if discovering {
        let discovery = discover(&root_from(flags), &overrides_from(flags)?).map_err(|error| error.message)?;
        eprintln!("discovered {} apps ({} excluded, {} skipped) under {}", discovery.apps.len(), discovery.excluded.len(), discovery.skipped.len(), discovery.root.display());
        discovery.apps
    } else {
        load_apps(&PathBuf::from(required("apps")?)).map_err(|error| error.message)?
    };
    apps = rustright_parity::apps::select_apps(apps, &only).map_err(|error| error.message)?;
    // One commit per app for the whole run, so every scenario builds the same tree.
    rustright_parity::pin_heads(&mut apps).map_err(|error| error.message)?;
    let scenarios = select(&scenarios_spec).map_err(|error| error.message)?;
    let live_config = match flags.get("live-config") {
        Some(path) => PathBuf::from(path),
        None => default_live_config().map_err(|error| error.message)?,
    };
    std::fs::create_dir_all(&out_dir).map_err(|error| format!("cannot create {}: {error}", out_dir.display()))?;
    let out_dir = std::fs::canonicalize(&out_dir).map_err(|error| format!("cannot resolve output directory: {error}"))?;

    let commit = apps.iter().find(|app| app.name == "rustright").and_then(|app| live_head(&app.repo).ok());
    let mut ctx = Ctx::new(host, apps, live_config, out_dir.clone());
    ctx.rust_broker = flags.get("rust-broker").map(PathBuf::from);
    ctx.commit = commit;

    let report = run_scenarios(&mut ctx, &scenarios).map_err(|error| error.message)?;
    let path = write_report(&out_dir, &report).map_err(|error| error.message)?;
    for scenario in &report.scenarios {
        let verdict = if scenario.skipped {
            "SKIP"
        } else if scenario.pass {
            "PASS"
        } else {
            "FAIL"
        };
        println!("{verdict} {} ({} ms): {}", scenario.id, scenario.duration_ms, scenario.detail);
    }
    println!("report: {}", path.display());
    Ok(if report.pass { ExitCode::SUCCESS } else { ExitCode::from(1) })
}
