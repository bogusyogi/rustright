//! Cargo freshness and cold-start classification.
//!
//! Two sources: the JSON message stream (`--message-format json`) and, when no
//! stream exists, a fingerprint-directory census. The census is bounded by a
//! caller-supplied entry cap and fails closed when the cap is exceeded
//! (architecture §14 item 4).

use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::time::UNIX_EPOCH;

use rustright_core::Clock;
use serde_json::Value;

const NOT_FRESH_CAP: usize = 50;
const BUFFER_CAP: usize = 1024 * 1024;

/// Compiler-artifact counts shared by the stream and census sources.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Freshness {
    pub compiler_artifacts: u64,
    pub fresh: u64,
    pub not_fresh: u64,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StreamSummary {
    pub freshness: Freshness,
    pub build_script_executed_events: u64,
    pub not_fresh_packages: Vec<String>,
    pub not_fresh_packages_truncated: u64,
    pub parse_errors: u64,
}

/// Either the counters or the reason no JSON was seen.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum StreamOutcome {
    Available(StreamSummary),
    Unavailable { reason: &'static str },
}

/// Incremental parser for `cargo --message-format=json` stdout.
/// `build-script-executed` is emitted even when output is replayed from a fresh fingerprint.
#[derive(Debug, Default)]
pub struct CargoFreshnessTracker {
    buffer: Vec<u8>,
    artifacts: u64,
    fresh: u64,
    not_fresh: u64,
    build_script_events: u64,
    not_fresh_ids: Vec<String>,
    not_fresh_overflow: u64,
    saw_json: bool,
    parse_errors: u64,
}

impl CargoFreshnessTracker {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn feed(&mut self, chunk: &[u8]) {
        self.buffer.extend_from_slice(chunk);
        while let Some(newline) = self.buffer.iter().position(|b| *b == b'\n') {
            let line: Vec<u8> = self.buffer.drain(..=newline).collect();
            let text = String::from_utf8_lossy(&line[..line.len() - 1]).trim().to_string();
            self.line(&text);
        }
        // Bound memory against a pathological unterminated line.
        if self.buffer.len() > BUFFER_CAP {
            self.buffer.clear();
        }
    }

    fn line(&mut self, line: &str) {
        if !line.starts_with('{') {
            return;
        }
        let Ok(message) = serde_json::from_str::<Value>(line) else {
            self.parse_errors += 1;
            return;
        };
        let Some(reason) = message.get("reason").and_then(Value::as_str) else {
            return;
        };
        self.saw_json = true;
        if reason == "compiler-artifact" {
            self.artifacts += 1;
            if message.get("fresh").and_then(Value::as_bool) == Some(true) {
                self.fresh += 1;
            } else {
                self.not_fresh += 1;
                if self.not_fresh_ids.len() < NOT_FRESH_CAP {
                    let id = match message.get("package_id") {
                        Some(Value::Null) | None => message.get("target").and_then(|t| t.get("name")).map(value_text).unwrap_or_else(|| "unknown".into()),
                        Some(value) => value_text(value),
                    };
                    self.not_fresh_ids.push(id);
                } else {
                    self.not_fresh_overflow += 1;
                }
            }
        } else if reason == "build-script-executed" {
            self.build_script_events += 1;
        }
    }

    /// Flushes the trailing unterminated line first.
    pub fn summary(mut self) -> StreamOutcome {
        let rest = String::from_utf8_lossy(&std::mem::take(&mut self.buffer)).trim().to_string();
        self.line(&rest);
        if !self.saw_json {
            return StreamOutcome::Unavailable { reason: "no-cargo-json-messages" };
        }
        StreamOutcome::Available(StreamSummary {
            freshness: Freshness { compiler_artifacts: self.artifacts, fresh: self.fresh, not_fresh: self.not_fresh },
            build_script_executed_events: self.build_script_events,
            not_fresh_packages: self.not_fresh_ids,
            not_fresh_packages_truncated: self.not_fresh_overflow,
            parse_errors: self.parse_errors,
        })
    }
}

/// Display text for the scalar JSON values Cargo emits.
fn value_text(value: &Value) -> String {
    match value {
        Value::String(text) => text.clone(),
        other => other.to_string(),
    }
}

/// `--message-format json*` in any spelling, before `--`.
pub fn wants_cargo_json(argv: &[String]) -> bool {
    for (index, item) in argv.iter().enumerate() {
        if item == "--" {
            break;
        }
        let value: Option<&str> = if item == "--message-format" { argv.get(index + 1).map(String::as_str) } else { item.strip_prefix("--message-format=") };
        if value.is_some_and(|v| v.split(',').any(|segment| segment.starts_with("json"))) {
            return true;
        }
    }
    false
}

/// Target probe taken before spawn. `existed_at_start == None` means the probe failed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TargetProbe {
    pub path: Option<String>,
    pub generation: Option<u64>,
    pub existed_at_start: Option<bool>,
    pub entries_at_start: Option<u64>,
    pub probe_error: Option<String>,
    pub leaf: Option<String>,
    pub leaf_reason: Option<String>,
    pub orphan_leaf: Option<bool>,
    pub rotation_reason: Option<String>,
    pub rotated_from: Option<u64>,
}

/// Layout facts the probe records.
#[derive(Debug, Clone, Default)]
pub struct TargetLayout {
    pub target: Option<String>,
    pub generation: Option<u64>,
    pub leaf: Option<String>,
    pub leaf_reason: Option<String>,
    pub orphan_leaf: Option<bool>,
    pub rotation_reason: Option<String>,
    pub rotated_from: Option<u64>,
}

/// Error code mapping for the probe; unknown failures keep the generic name.
fn error_code(error: &io::Error) -> String {
    match error.kind() {
        io::ErrorKind::NotFound => "ENOENT".into(),
        io::ErrorKind::PermissionDenied => "EACCES".into(),
        _ => "probe-failed".into(),
    }
}

/// Shallow, never recursive.
pub fn probe_target_at_start(layout: &TargetLayout) -> TargetProbe {
    let base = |existed: Option<bool>, entries: Option<u64>, error: Option<String>| TargetProbe {
        path: layout.target.clone(),
        generation: layout.generation,
        existed_at_start: existed,
        entries_at_start: entries,
        probe_error: error,
        leaf: layout.leaf.clone(),
        leaf_reason: layout.leaf_reason.clone(),
        orphan_leaf: layout.orphan_leaf,
        rotation_reason: layout.rotation_reason.clone(),
        rotated_from: layout.rotated_from,
    };
    let Some(path) = layout.target.as_deref() else {
        return base(Some(false), None, Some("no-target-path".into()));
    };
    match fs::read_dir(path) {
        Ok(entries) => base(Some(true), Some(entries.count() as u64), None),
        Err(error) if matches!(error.kind(), io::ErrorKind::NotFound) || error.raw_os_error() == Some(20) => base(Some(false), Some(0), None),
        Err(error) => base(None, None, Some(error_code(&error))),
    }
}

/// The Cargo profile directory name for `argv`.
pub fn cargo_profile_directory(argv: &[String]) -> String {
    let mut profile: Option<String> = None;
    let mut release = false;
    let mut index = 0;
    while index < argv.len() && argv[index] != "--" {
        let item = argv[index].as_str();
        if item == "--release" || item == "-r" {
            release = true;
        } else if item == "--profile" {
            profile = argv.get(index + 1).cloned();
        } else if let Some(value) = item.strip_prefix("--profile=") {
            profile = Some(value.to_string());
        }
        index += 1;
    }
    match profile.as_deref() {
        Some("dev") | Some("test") => "debug".into(),
        Some("bench") => "release".into(),
        Some(other) => other.to_string(),
        None => if release { "release" } else { "debug" }.into(),
    }
}

/// The census could not read a fingerprint directory or unit that exists: unavailable, never an empty census and never a first build (GB-68).
pub const CENSUS_READ_FAILED: &str = "fingerprint-census-read-failed";

/// Threads the fingerprint census walks units on.
const CENSUS_THREADS: usize = 8;

/// Census start record. `capped` means the baseline already exceeded the entry cap.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CensusStart {
    pub since_ms: u64,
    pub profile: String,
    pub directories: Vec<PathBuf>,
    pub units_at_start: u64,
    pub capped: bool,
    /// A fingerprint directory that exists could not be read at the start (permission, not a directory, an I/O error). An absent one is simply empty
    /// (a profile or triple never built here); an unreadable one says nothing, so the census is unavailable, never a first build (GB-68, GB-18).
    pub read_error: Option<String>,
}

/// Whether `error` says the directory is not there (an empty profile), as opposed to being there and unreadable.
fn is_absent(error: &io::Error) -> bool {
    error.kind() == io::ErrorKind::NotFound
}

/// Start a fingerprint census. Returns `None` when there is no target path.
pub fn fingerprint_census_start(target: Option<&Path>, argv: &[String], target_triple: Option<&str>, clock: &dyn Clock, max_entries: u64) -> Option<CensusStart> {
    let target = target?;
    let profile = cargo_profile_directory(argv);
    let mut directories: Vec<PathBuf> = Vec::new();
    // The job's target, then every other `--target` the argv names (a check or clippy over several targets, GATE-CONTRACT NN42).
    let named = argv.iter().take_while(|value| *value != "--").collect::<Vec<_>>();
    let argv_triples = named.windows(2).filter(|pair| pair[0] == "--target").map(|pair| pair[1].as_str()).chain(named.iter().filter_map(|value| value.strip_prefix("--target=")));
    for triple in target_triple.into_iter().chain(argv_triples) {
        let directory = target.join(triple).join(&profile).join(".fingerprint");
        if !directories.contains(&directory) {
            directories.push(directory);
        }
    }
    let plain = target.join(&profile).join(".fingerprint");
    if !directories.contains(&plain) {
        directories.push(plain);
    }
    let mut units_at_start: u64 = 0;
    let mut capped = false;
    let mut read_error = None;
    for directory in &directories {
        match fs::read_dir(directory) {
            Ok(entries) => units_at_start += entries.count() as u64,
            Err(error) if is_absent(&error) => {}
            Err(error) => {
                read_error.get_or_insert_with(|| format!("{}: {error}", directory.display()));
            }
        }
        if units_at_start > max_entries {
            capped = true;
            break;
        }
    }
    Some(CensusStart { since_ms: clock.now_ms(), profile, directories, units_at_start, capped, read_error })
}

/// Outcome of the fingerprint census.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CensusOutcome {
    Available { profile: String, counts: Freshness, units_at_start: u64 },
    Unavailable { reason: &'static str, profile: Option<String> },
}

/// Counts rebuilt and untouched fingerprint units. `max_entries` bounds the total of
/// unit directories and files visited, so a huge target directory cannot stall a
/// build. Exceeding it yields `Unavailable` rather than a partial count.
pub fn fingerprint_census(start: Option<&CensusStart>, max_entries: u64, cancel: Option<&AtomicBool>) -> CensusOutcome {
    let cancelled = || cancel.is_some_and(|flag| flag.load(Ordering::SeqCst));
    let Some(start) = start else {
        return CensusOutcome::Unavailable { reason: "fingerprint-census-not-started", profile: None };
    };
    if start.capped {
        return CensusOutcome::Unavailable { reason: "fingerprint-census-entry-cap-exceeded", profile: Some(start.profile.clone()) };
    }
    if start.read_error.is_some() {
        return CensusOutcome::Unavailable { reason: CENSUS_READ_FAILED, profile: Some(start.profile.clone()) };
    }
    // The units of every fingerprint directory, then each unit's files, walked on several threads (#107): on a
    // busy disk a 9,400-unit target (~30,000 files) walked one file at a time ran past the evidence deadline. Each
    // unit is judged exactly as before (rebuilt when any file in it is at or after the census start), and
    // `visited` counts the same unit and file entries, so the counts and the entry cap match a sequential walk.
    let since = start.since_ms as f64;
    let mut units: Vec<std::path::PathBuf> = Vec::new();
    for directory in &start.directories {
        let entries = match fs::read_dir(directory) {
            Ok(entries) => entries,
            Err(error) if is_absent(&error) => continue,
            // GB-68: a directory that is there and cannot be read is not an empty one.
            Err(_) => return CensusOutcome::Unavailable { reason: CENSUS_READ_FAILED, profile: Some(start.profile.clone()) },
        };
        for unit in entries.flatten() {
            // GB-20: the walk is cooperative; a cancelled census stops here, not when the OS is done with the tree.
            if cancelled() {
                return CensusOutcome::Unavailable { reason: "fingerprint-census-cancelled", profile: Some(start.profile.clone()) };
            }
            units.push(unit.path());
            if units.len() as u64 > max_entries {
                return CensusOutcome::Unavailable { reason: "fingerprint-census-entry-cap-exceeded", profile: Some(start.profile.clone()) };
            }
        }
    }
    let visited = AtomicU64::new(units.len() as u64);
    let over = AtomicBool::new(false);
    let stopped = AtomicBool::new(false);
    let next = AtomicUsize::new(0);
    let rebuilt = AtomicU64::new(0);
    let unreadable = AtomicBool::new(false);
    std::thread::scope(|scope| {
        for _ in 0..CENSUS_THREADS.min(units.len()).max(1) {
            scope.spawn(|| loop {
                if over.load(Ordering::Relaxed) {
                    break;
                }
                if cancelled() {
                    stopped.store(true, Ordering::Relaxed);
                    break;
                }
                let Some(unit) = units.get(next.fetch_add(1, Ordering::Relaxed)) else { break };
                let mut newest = 0.0_f64;
                match fs::read_dir(unit) {
                    Ok(files) => {
                        for file in files.flatten() {
                            if visited.fetch_add(1, Ordering::Relaxed) + 1 > max_entries {
                                over.store(true, Ordering::Relaxed);
                                return;
                            }
                            if let Some(modified) = file.metadata().ok().and_then(|m| m.modified().ok()).and_then(|t| t.duration_since(UNIX_EPOCH).ok()) {
                                newest = newest.max(modified.as_secs_f64() * 1000.0);
                            }
                        }
                    }
                    // A unit that vanished meanwhile, or is a plain file, holds no files; any other failure means its freshness was never read (GB-68).
                    Err(error) if is_absent(&error) || error.kind() == io::ErrorKind::NotADirectory => {}
                    Err(_) => {
                        unreadable.store(true, Ordering::Relaxed);
                        break;
                    }
                }
                if newest >= since {
                    rebuilt.fetch_add(1, Ordering::Relaxed);
                }
            });
        }
    });
    if stopped.load(Ordering::Relaxed) || cancelled() {
        return CensusOutcome::Unavailable { reason: "fingerprint-census-cancelled", profile: Some(start.profile.clone()) };
    }
    if over.load(Ordering::Relaxed) {
        return CensusOutcome::Unavailable { reason: "fingerprint-census-entry-cap-exceeded", profile: Some(start.profile.clone()) };
    }
    if unreadable.load(Ordering::Relaxed) {
        return CensusOutcome::Unavailable { reason: CENSUS_READ_FAILED, profile: Some(start.profile.clone()) };
    }
    let rebuilt = rebuilt.into_inner();
    let untouched = units.len() as u64 - rebuilt;
    if rebuilt + untouched == 0 {
        return CensusOutcome::Unavailable { reason: "no-fingerprint-units-found", profile: Some(start.profile.clone()) };
    }
    CensusOutcome::Available {
        profile: start.profile.clone(),
        counts: Freshness { compiler_artifacts: rebuilt + untouched, fresh: untouched, not_fresh: rebuilt },
        units_at_start: start.units_at_start,
    }
}

/// Result of cold-start classification.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ColdStart {
    Cold,
    Warm,
    Unknown,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ColdStartVerdict {
    pub cold_start: ColdStart,
    pub reason: &'static str,
}

/// Target probe plus freshness evidence (`None` = unavailable).
pub fn classify_cold_start(target: Option<&TargetProbe>, freshness: Option<&Freshness>) -> ColdStartVerdict {
    let verdict = |cold_start, reason| ColdStartVerdict { cold_start, reason };
    let Some(target) = target else {
        return verdict(ColdStart::Unknown, "target-probe-failed");
    };
    match target.existed_at_start {
        None => return verdict(ColdStart::Unknown, "target-probe-failed"),
        Some(false) => return verdict(ColdStart::Cold, "target-missing-at-start"),
        Some(true) if !target.entries_at_start.is_some_and(|n| n > 0) => return verdict(ColdStart::Cold, "target-empty-at-start"),
        Some(true) => {}
    }
    let Some(freshness) = freshness else {
        return verdict(ColdStart::Unknown, "target-nonempty-freshness-unavailable");
    };
    if freshness.compiler_artifacts == 0 {
        return verdict(ColdStart::Unknown, "no-compiler-artifacts-reported");
    }
    if freshness.fresh == 0 {
        return verdict(ColdStart::Cold, "target-nonempty-but-no-fresh-artifacts");
    }
    verdict(ColdStart::Warm, "target-nonempty-with-fresh-artifacts")
}

/// The target console line for the start phase.
pub fn target_console_line_start(target: &TargetProbe) -> String {
    let state = match target.existed_at_start {
        None => "unknown",
        Some(true) if target.entries_at_start.is_some_and(|n| n > 0) => "warm-candidate",
        Some(_) => "cold",
    };
    let entries = target.entries_at_start.map_or("?".to_string(), |n| n.to_string());
    let generation = target.generation.map_or("?".to_string(), |g| g.to_string());
    format!("[rustright] target {state} at start ({entries} entries, generation {generation})\n")
}

/// The target console line for the end phase.
pub fn target_console_line_end(freshness: Option<&Freshness>, cold: &ColdStartVerdict) -> String {
    let word = match cold.cold_start {
        ColdStart::Cold => "cold",
        ColdStart::Warm => "warm",
        ColdStart::Unknown => "unknown",
    };
    let counts = match freshness {
        Some(f) => format!("{}/{}", f.not_fresh, f.compiler_artifacts),
        None => "unknown (no cargo json stream)".into(),
    };
    format!("[rustright] target {word} ({}); not-fresh {counts}\n", cold.reason)
}
