//! The policy-side rows of `docs/contracts/freshness-evidence-vectors.v1.json`: the profile directory a command selects, the `--message-format` reading,
//! the fingerprint directories the census reads, and its counts and unavailable states. The log and cause rows (`causes`, `caps`, `logs`) are read by
//! the broker's `cargo_evidence`, not by this crate.

use rustright_policy::cargo_freshness::{cargo_profile_directory, fingerprint_census, fingerprint_census_start, wants_cargo_json, CensusOutcome};
use serde_json::Value;
use std::path::Path;

struct FixedClock(u64);

impl rustright_core::Clock for FixedClock {
    fn now_ms(&self) -> u64 {
        self.0
    }
}

fn vectors() -> Value {
    let vectors: Value = serde_json::from_str(include_str!("../../../docs/contracts/freshness-evidence-vectors.v1.json")).unwrap();
    assert_eq!(vectors["schema"], "rustright.freshness-evidence-vectors.v1");
    vectors
}

fn argv(value: &Value) -> Vec<String> {
    value.as_array().unwrap().iter().map(|item| item.as_str().unwrap().to_owned()).collect()
}

fn lay_out(root: &Path, files: &Value) {
    for file in files.as_array().unwrap() {
        let path = root.join(file.as_str().unwrap());
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, b"x").unwrap();
    }
}

#[test]
fn every_command_row_is_classified_by_the_production_reader() {
    let vectors = vectors();
    let directories = vectors["profileDirectory"].as_array().unwrap();
    let json = vectors["wantsJson"].as_array().unwrap();
    assert!(directories.len() >= 10 && json.len() >= 5, "the corpus must keep covering the profile spellings and the message formats");
    for case in directories {
        assert_eq!(cargo_profile_directory(&argv(&case["argv"])), case["directory"].as_str().unwrap(), "{}", case["argv"]);
    }
    for case in json {
        assert_eq!(wants_cargo_json(&argv(&case["argv"])), case["expect"].as_bool().unwrap(), "{}", case["argv"]);
    }
}

/// The census reads the selected profile's directories only, and an absent one is empty, never an error.
#[test]
fn every_scope_row_reads_the_selected_profile_and_triple_only() {
    let vectors = vectors();
    for case in vectors["scope"].as_array().unwrap() {
        let name = case["name"].as_str().unwrap();
        let dir = tempfile::tempdir().unwrap();
        lay_out(dir.path(), &case["files"]);
        let start = fingerprint_census_start(Some(dir.path()), &argv(&case["argv"]), case["triple"].as_str(), &FixedClock(0), 1_000).unwrap();
        let directories: Vec<String> = start.directories.iter().map(|d| d.strip_prefix(dir.path()).unwrap().to_string_lossy().replace('\\', "/")).collect();
        assert_eq!(directories, argv(&case["directories"]), "{name}");
        assert_eq!(start.units_at_start, case["unitsAtStart"].as_u64().unwrap(), "{name}");
        assert!(start.read_error.is_none() && !start.capped, "{name}");
    }
}

/// Counts, caps and unavailable states: an unreadable directory, an empty profile and a cap overflow are unavailable, never a census of zero.
#[test]
fn every_census_row_counts_and_never_reads_an_unreadable_directory_as_empty() {
    let vectors = vectors();
    for case in vectors["census"].as_array().unwrap() {
        let name = case["name"].as_str().unwrap();
        let dir = tempfile::tempdir().unwrap();
        lay_out(dir.path(), &case["files"]);
        // "future": every unit was written before the start; "past": at or after it.
        let since = if case["since"] == "future" { u64::MAX / 4 } else { 0 };
        let cap = case.get("cap").and_then(Value::as_u64).unwrap_or(1_000_000);
        let start = fingerprint_census_start(Some(dir.path()), &argv(&case["argv"]), None, &FixedClock(since), cap).unwrap();
        let outcome = fingerprint_census(Some(&start), cap, None);
        let expect = &case["expect"];
        match (&outcome, expect["outcome"].as_str().unwrap()) {
            (CensusOutcome::Available { counts, .. }, "available") => {
                assert_eq!((counts.fresh, counts.not_fresh), (expect["fresh"].as_u64().unwrap(), expect["notFresh"].as_u64().unwrap()), "{name}");
            }
            (CensusOutcome::Unavailable { reason, .. }, "unavailable") => assert_eq!(*reason, expect["reason"].as_str().unwrap(), "{name}"),
            (other, wanted) => panic!("{name}: expected {wanted}, got {other:?}"),
        }
    }
}
