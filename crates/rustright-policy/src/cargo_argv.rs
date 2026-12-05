//! Cargo argv normalisation and the rustup run guard.

use crate::error::{PolicyError, PolicyResult};
use crate::paths::{basename, is_absolute};

/// Force the broker targets and, when given, the broker target directory. Every caller `--target` must be one of
/// `target_triples` (the job's admitted targets: one, or several for `cargo check`/`cargo clippy`) and is kept once, in
/// the order first named; with none named, every admitted target is appended. Caller `--target-dir` values are
/// replaced. Everything after `--` is passed through untouched.
pub fn normalize_cargo_target_argv(argv: &[String], target_triples: &[String], target_directory: Option<&str>) -> PolicyResult<Vec<String>> {
    if argv.iter().any(|value| value.is_empty()) {
        return Err(PolicyError::plain("Cargo argv must contain non-empty strings"));
    }
    if target_triples.is_empty() || target_triples.iter().any(|triple| triple.is_empty() || triple.contains('\0')) {
        return Err(PolicyError::plain("broker Cargo target is required"));
    }
    let admitted = |requested: &str| target_triples.iter().any(|triple| triple == requested);
    let broker_targets = target_triples.join(", ");
    if let Some(directory) = target_directory {
        if !is_absolute(directory) {
            return Err(PolicyError::plain("broker Cargo target directory must be absolute"));
        }
    }
    let mut values: Vec<String> = Vec::new();
    let mut suffix: Option<&[String]> = None;
    let mut seen_targets: Vec<String> = Vec::new();
    let mut seen_target_directory = false;
    let mut index = 0;
    while index < argv.len() {
        let value = argv[index].as_str();
        index += 1;
        if value == "--" {
            suffix = Some(&argv[index - 1..]);
            break;
        }
        if value == "--target" {
            let requested = argv.get(index).map(String::as_str).filter(|v| !v.is_empty()).ok_or_else(|| PolicyError::plain("--target requires a target triple"))?;
            index += 1;
            if !admitted(requested) {
                return Err(PolicyError::plain(format!("managed Cargo target must match broker target {broker_targets}")));
            }
            if !seen_targets.iter().any(|seen| seen == requested) {
                values.push("--target".into());
                values.push(requested.into());
                seen_targets.push(requested.into());
            }
            continue;
        }
        if let Some(requested) = value.strip_prefix("--target=") {
            if requested.is_empty() || !admitted(requested) {
                return Err(PolicyError::plain(format!("managed Cargo target must match broker target {broker_targets}")));
            }
            if !seen_targets.iter().any(|seen| seen == requested) {
                values.push(format!("--target={requested}"));
                seen_targets.push(requested.into());
            }
            continue;
        }
        if value == "--target-dir" {
            let requested = argv.get(index).map(String::as_str).filter(|v| !v.is_empty()).ok_or_else(|| PolicyError::plain("--target-dir requires a path"))?;
            index += 1;
            match target_directory {
                None => {
                    values.push("--target-dir".into());
                    values.push(requested.into());
                }
                Some(directory) if !seen_target_directory => {
                    values.push("--target-dir".into());
                    values.push(directory.into());
                    seen_target_directory = true;
                }
                Some(_) => {}
            }
            continue;
        }
        if let Some(requested) = value.strip_prefix("--target-dir=") {
            if requested.is_empty() {
                return Err(PolicyError::plain("--target-dir requires a path"));
            }
            match target_directory {
                None => values.push(value.into()),
                Some(directory) if !seen_target_directory => {
                    values.push(format!("--target-dir={directory}"));
                    seen_target_directory = true;
                }
                Some(_) => {}
            }
            continue;
        }
        values.push(value.into());
    }
    if seen_targets.is_empty() {
        for triple in target_triples {
            values.push("--target".into());
            values.push(triple.clone());
        }
    }
    if let Some(directory) = target_directory {
        if !seen_target_directory {
            values.push("--target-dir".into());
            values.push(directory.into());
        }
    }
    if let Some(rest) = suffix {
        values.extend(rest.iter().cloned());
    }
    Ok(values)
}

/// `rustup run` may not launch a compiler or Cargo.
pub fn validate_managed_rustup_invocation(shim: &str, argv: &[String]) -> PolicyResult<()> {
    if shim != "rustup" {
        return Ok(());
    }
    if let Some(run) = argv.iter().position(|value| value == "run") {
        let launches_build_tool = argv[run + 1..].iter().any(|value| {
            let name = basename(value).to_ascii_lowercase();
            ["cargo", "rustc", "rustdoc", "cargo.exe", "rustc.exe", "rustdoc.exe"].contains(&name.as_str())
        });
        if launches_build_tool {
            return Err(PolicyError::plain("managed rustup run cannot launch Cargo, rustc, or rustdoc"));
        }
    }
    Ok(())
}

/// Cargo's standard short aliases for its own subcommands (GB-01). Cargo lets a committed `.cargo/config.toml` `[alias]` redefine
/// them, so the broker never spawns one: it classifies the canonical command and spawns that.
pub const CARGO_ALIASES: [(&str, &str); 5] = [("b", "build"), ("c", "check"), ("d", "doc"), ("r", "run"), ("t", "test")];

/// The canonical Cargo subcommand for a standard alias; any other name is returned as it is.
pub fn canonical_cargo_command(name: &str) -> &str {
    CARGO_ALIASES.iter().find(|(alias, _)| *alias == name).map_or(name, |(_, canonical)| canonical)
}

/// `argv` with the standard alias at the subcommand position replaced by the canonical command (GB-01). Only the subcommand
/// token (the one `command_policy::command_index` reads, before any `--`) changes; every other argument, including a `t`
/// after the `--` boundary or as a flag value, is kept as sent.
pub fn expand_cargo_aliases(argv: &[String]) -> Vec<String> {
    let mut out = argv.to_vec();
    if let Some(index) = crate::command_policy::command_index(argv) {
        let canonical = canonical_cargo_command(&argv[index]);
        if canonical != argv[index] {
            out[index] = canonical.to_owned();
        }
    }
    out
}

/// Cargo subcommands (and their built-in aliases) that take `--keep-going` (BR29), checked against `cargo <cmd> --help`
/// on 1.98.0; `clippy` passes it to its `cargo check`. `test` and `bench` do not take it: `--no-fail-fast` is theirs.
const KEEP_GOING_SUBCOMMANDS: [&str; 7] = ["build", "b", "check", "c", "clippy", "doc", "d"];
/// Cargo's global options that take their value as the next word, so that word is not the subcommand.
const GLOBAL_VALUE_OPTIONS: [&str; 4] = ["--config", "-Z", "-C", "--color"];
/// The subcommands that also run tests, and take `--no-fail-fast` (BR29).
const NO_FAIL_FAST_SUBCOMMANDS: [&str; 3] = ["test", "t", "bench"];

/// BR29: `argv` with `--keep-going` added to `build`, `check`, `clippy` and `doc`, and `--no-fail-fast` to `test` and `bench`, each only
/// when the request lacks it, so one run reports every failure it can reach. Both go right after the subcommand, before any
/// `--`, where Cargo reads them. Any other command is returned unchanged.
pub fn every_failure_cargo_argv(argv: &[String]) -> Vec<String> {
    let flags: Vec<&str> = argv.iter().map(String::as_str).take_while(|arg| *arg != "--").collect();
    // The subcommand is the first word that is not a toolchain (`+...`), an option, or the value of a global option that
    // takes one as the next word (`--config term.quiet=false test`).
    let mut index = None;
    let mut position = 0;
    while position < flags.len() {
        let arg = flags[position];
        if GLOBAL_VALUE_OPTIONS.contains(&arg) {
            position += 2;
            continue;
        }
        if !arg.starts_with('+') && !arg.starts_with('-') {
            index = Some(position);
            break;
        }
        position += 1;
    }
    let Some(index) = index else {
        return argv.to_vec();
    };
    let subcommand = flags[index];
    let mut added = Vec::new();
    if KEEP_GOING_SUBCOMMANDS.contains(&subcommand) && !flags.contains(&"--keep-going") {
        added.push("--keep-going".to_owned());
    }
    if NO_FAIL_FAST_SUBCOMMANDS.contains(&subcommand) && !flags.contains(&"--no-fail-fast") {
        added.push("--no-fail-fast".to_owned());
    }
    let mut out = argv.to_vec();
    out.splice(index + 1..index + 1, added);
    out
}

/// Cargo's subcommands that build tests and would run them: the broker makes them compile only.
const TEST_SUBCOMMANDS: [&str; 3] = ["test", "t", "bench"];

/// `cargo test` and `cargo bench` are compile-only in the broker, whatever the caller sends (Adrian, 2026-11-02: "There is only one command and that is
/// cargo test and that is no run by default"; rustright#135, #145; BROKER-CONTRACT interface item 13). `--no-run` is added after the subcommand unless it is
/// already there; the test binaries are run outside the broker by the caller. `test --doc` has no compile-only form and is refused at admission instead
/// (`build_rules::test_run_refusal`). Anything else is returned unchanged.
pub fn compile_only_test_argv(argv: &[String]) -> Vec<String> {
    let flags: Vec<&str> = argv.iter().map(String::as_str).take_while(|arg| *arg != "--").collect();
    let mut index = None;
    let mut position = 0;
    while position < flags.len() {
        let arg = flags[position];
        if GLOBAL_VALUE_OPTIONS.contains(&arg) {
            position += 2;
            continue;
        }
        if !arg.starts_with('+') && !arg.starts_with('-') {
            index = Some(position);
            break;
        }
        position += 1;
    }
    let Some(index) = index else {
        return argv.to_vec();
    };
    if !TEST_SUBCOMMANDS.contains(&flags[index]) || flags.contains(&"--no-run") || flags.contains(&"--doc") {
        return argv.to_vec();
    }
    let mut out = argv.to_vec();
    out.insert(index + 1, "--no-run".to_owned());
    out
}

/// The Cargo subcommands that compile, with their aliases. Every one of them builds into the app's one output (`<target>/<triple>/release`).
const COMPILING_SUBCOMMANDS: [&str; 15] = ["build", "b", "check", "c", "clippy", "rustc", "rustdoc", "doc", "d", "test", "t", "bench", "run", "r", "fix"];

/// The profile every broker build uses (Adrian, 2026-11-03: "i want all dev completely gone. all debug too ... single build dir per app ... never
/// another, hard block"). With the target the broker already pins (`normalize_cargo_target_argv`), it makes `<target>/<triple>/release` the one output.
pub const RELEASE_PROFILE: &str = "release";

/// The refusal of a compiling request for a profile other than release, or for the deleted `test-mode` feature.
pub const RK_PROFILE_REFUSED: &str = "RK_PROFILE_REFUSED";

/// The feature no broker build may enable (the QA test seams Adrian had deleted, heardright a7a400da).
pub const REFUSED_FEATURE: &str = "test-mode";

/// The position of the Cargo subcommand in `flags` (the argv before `--`), skipping global options and their values.
fn subcommand_position(flags: &[&str]) -> Option<usize> {
    let mut position = 0;
    while position < flags.len() {
        let arg = flags[position];
        if GLOBAL_VALUE_OPTIONS.contains(&arg) {
            position += 2;
            continue;
        }
        if !arg.starts_with('+') && !arg.starts_with('-') {
            return Some(position);
        }
        position += 1;
    }
    None
}

/// The compiling subcommand's own arguments (after it, before `--`) and its position, or `None` when `argv` does not compile.
fn compiling_arguments(argv: &[String]) -> Option<(usize, Vec<&str>)> {
    let flags: Vec<&str> = argv.iter().map(String::as_str).take_while(|arg| *arg != "--").collect();
    let index = subcommand_position(&flags)?;
    COMPILING_SUBCOMMANDS.contains(&flags[index]).then(|| (index, flags[index + 1..].to_vec()))
}

/// Why a compiling Cargo request is refused for its profile or features, or `None`. Refused: `--debug`, any `--profile` but `release`, and the
/// `test-mode` feature (also as `<package>/test-mode`). `--release`/`-r` and no profile at all are fine: [`release_profile_argv`] makes them release.
pub fn release_only_refusal(argv: &[String]) -> Option<String> {
    let (_, own) = compiling_arguments(argv)?;
    let mut index = 0;
    while index < own.len() {
        let arg = own[index];
        index += 1;
        if arg == "--debug" {
            return Some("--debug builds a debug profile; every broker build is release".to_owned());
        }
        let profile = if arg == "--profile" {
            index += 1;
            own.get(index - 1).copied()
        } else {
            arg.strip_prefix("--profile=")
        };
        if let Some(profile) = profile {
            if profile != RELEASE_PROFILE {
                return Some(format!("--profile {profile}: every broker build is release, the app's one output"));
            }
            continue;
        }
        let features = if arg == "--features" || arg == "-F" {
            index += 1;
            own.get(index - 1).copied()
        } else {
            arg.strip_prefix("--features=").or_else(|| arg.strip_prefix("-F").filter(|rest| !rest.is_empty()))
        };
        if let Some(features) = features {
            if features.split([',', ' ']).any(|feature| feature == REFUSED_FEATURE || feature.ends_with(&format!("/{REFUSED_FEATURE}"))) {
                return Some(format!("the {REFUSED_FEATURE} feature is deleted and never built"));
            }
        }
    }
    None
}

/// A compiling Cargo request with `--profile release` added after the subcommand when it names no profile (`cargo check` and `cargo test` would
/// otherwise build the dev profile, a second output). `--release`, `-r` and `--profile release` are left as they are; anything else is unchanged.
pub fn release_profile_argv(argv: &[String]) -> Vec<String> {
    let Some((index, own)) = compiling_arguments(argv) else {
        return argv.to_vec();
    };
    if own.iter().any(|arg| *arg == "--release" || *arg == "-r" || *arg == "--profile" || arg.starts_with("--profile=")) {
        return argv.to_vec();
    }
    let mut out = argv.to_vec();
    out.splice(index + 1..index + 1, ["--profile".to_owned(), RELEASE_PROFILE.to_owned()]);
    out
}
