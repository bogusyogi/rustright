//! Every row of `docs/contracts/cargo-targets.fixtures.json` is judged by the production code, so the RightKit gate's one-command-per-stage
//! shape (GATE-CONTRACT NN42) and the broker accept and refuse exactly the same multi-target invocations.

use rustright_policy::cross_target::requested_targets;
use rustright_policy::normalize_cargo_target_argv;
use serde_json::Value;

fn strings(value: &Value) -> Vec<String> {
    value.as_array().expect("an array").iter().map(|item| item.as_str().expect("a string").to_owned()).collect()
}

fn fixtures() -> Value {
    serde_json::from_str(include_str!("../../../docs/contracts/cargo-targets.fixtures.json")).expect("the fixtures parse")
}

#[test]
fn requested_targets_match_every_fixture_row() {
    let fixtures = fixtures();
    let rows = fixtures["requested"].as_array().expect("requested rows");
    assert!(rows.iter().any(|row| row.get("refused").is_some()) && rows.iter().any(|row| row.get("targets").is_some()), "positive and negative rows");
    for row in rows {
        let name = row["name"].as_str().unwrap();
        let result = requested_targets(row["shim"].as_str().unwrap(), &strings(&row["argv"]));
        match (row.get("targets"), row.get("refused")) {
            (Some(targets), None) => assert_eq!(result.unwrap_or_else(|error| panic!("{name}: refused: {error}")), strings(targets), "{name}"),
            (None, Some(code)) => {
                let error = result.err().unwrap_or_else(|| panic!("{name}: accepted, expected {code}"));
                assert_eq!(error.node_code, code.as_str(), "{name}: {error}");
            }
            _ => panic!("{name}: a row names targets or refused"),
        }
    }
}

#[test]
fn pinned_argv_matches_every_fixture_row() {
    let fixtures = fixtures();
    let rows = fixtures["pinned"].as_array().expect("pinned rows");
    assert!(rows.iter().any(|row| row.get("refusedContains").is_some()) && rows.iter().any(|row| row.get("spawnedArgv").is_some()), "positive and negative rows");
    for row in rows {
        let name = row["name"].as_str().unwrap();
        let result = normalize_cargo_target_argv(&strings(&row["argv"]), &strings(&row["admitted"]), row["targetDir"].as_str());
        match (row.get("spawnedArgv"), row.get("refusedContains")) {
            (Some(spawned), None) => assert_eq!(result.unwrap_or_else(|error| panic!("{name}: refused: {error}")), strings(spawned), "{name}"),
            (None, Some(text)) => {
                let error = result.err().unwrap_or_else(|| panic!("{name}: accepted, expected a refusal"));
                assert!(error.to_string().contains(text.as_str().unwrap()), "{name}: {error}");
            }
            _ => panic!("{name}: a row names spawnedArgv or refusedContains"),
        }
    }
}
