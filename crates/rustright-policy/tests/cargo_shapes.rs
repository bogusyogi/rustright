//! Every row of `docs/contracts/cargo-shapes.fixtures.json` is judged by the production parser, so the RightKit command-shape table and this
//! broker cannot drift: what the table lists as accepted reaches this parser, and what it lists as refused is refused here with the typed code.

use rustright_policy::build_rules::{test_run_refusal, RK_TESTS_RUN_OUTSIDE_BROKER};
use rustright_policy::cargo_argv::{compile_only_test_argv, every_failure_cargo_argv, release_profile_argv};
use rustright_policy::command_policy::{carried_refusal, grant_command};
use rustright_policy::{normalize_build_request, BuildRequestInput, Profile, ThinCommandPolicy};
use serde_json::Value;

fn strings(value: &Value) -> Vec<String> {
    value.as_array().expect("array").iter().map(|v| v.as_str().expect("string").to_owned()).collect()
}

fn workspace() -> String {
    if cfg!(windows) {
        "C:\\work\\app".into()
    } else {
        "/work/app".into()
    }
}

/// The broker's per-request rewrites of a normalised argv, in the order the job service applies them, without the per-host pins (`--target`, `--target-dir`).
fn spawned(argv: &[String]) -> Vec<String> {
    compile_only_test_argv(&release_profile_argv(&every_failure_cargo_argv(argv)))
}

#[test]
fn every_cargo_shape_row_is_judged_by_the_production_parser() {
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/cargo-shapes.fixtures.json")).unwrap();
    assert_eq!(fixtures["schema"], "rustright.cargo-shapes.fixtures.v1");
    let policy = ThinCommandPolicy::new(&[]).unwrap();
    let rows = fixtures["rows"].as_array().unwrap();
    assert!(rows.len() >= 30, "the corpus must keep covering the audit's shapes");
    for row in rows {
        let name = row["name"].as_str().unwrap();
        let argv = strings(&row["argv"]);
        let refused = row.get("refused").and_then(Value::as_str);
        let normalized =
            normalize_build_request(BuildRequestInput { frontend: "cargo".into(), argv: argv.clone(), workspace: workspace(), profile: Some(Profile::ManagedAgent), ..Default::default() });
        let normalized = match (refused, normalized) {
            (Some(code), Err(error)) => {
                assert_eq!(error.node_code, Some(code), "{name}");
                continue;
            }
            (_, Err(error)) => panic!("{name}: normalisation refused: {error}"),
            (_, Ok(normalized)) => normalized,
        };
        let classified = policy.classify("cargo", &normalized.argv);
        if let Some(code) = refused {
            // Refused by the classification, or by the admission rule for a test run that has no compile-only form.
            let got = match &classified {
                Err(error) => error.node_code.map(str::to_owned),
                Ok(_) => test_run_refusal(&normalized.argv).map(|_| RK_TESTS_RUN_OUTSIDE_BROKER.to_owned()),
            };
            assert_eq!(got.as_deref(), Some(code), "{name}");
            continue;
        }
        assert_eq!(normalized.argv, strings(&row["normalizedArgv"]), "{name}: normalizedArgv");
        let expected_spawn = row.get("spawnedArgv").map_or_else(|| strings(&row["normalizedArgv"]), strings);
        assert_eq!(spawned(&normalized.argv), expected_spawn, "{name}: spawnedArgv");
        let classified = classified.unwrap_or_else(|e| panic!("{name}: classification refused: {e}"));
        assert_eq!(classified.command.as_deref(), row["command"].as_str(), "{name}: command");
        assert_eq!(classified.compile, row["compile"].as_bool().unwrap(), "{name}: compile");
        assert_eq!(grant_command(&normalized.argv).is_ok(), row["grant"].as_bool().unwrap(), "{name}: grant");
        assert_eq!(carried_refusal(&normalized.argv).is_some(), row["carriedRefusal"].as_bool().unwrap(), "{name}: carriedRefusal");
        assert!(test_run_refusal(&normalized.argv).is_none(), "{name}: an accepted row is not a refused test run");
        // The raw (alias) spelling reaches the same decisions: a gate that sends `t` and one that sends `test` cannot differ.
        assert_eq!(grant_command(&argv).is_ok(), grant_command(&normalized.argv).is_ok(), "{name}: raw vs normalized grant");
    }
}

/// An alias must not survive into the spawned argv, where a committed `.cargo/config.toml` `[alias]` could redefine it after classification judged it.
#[test]
fn a_standard_alias_never_reaches_the_spawn_argv() {
    for (alias, canonical) in [("b", "build"), ("c", "check"), ("d", "doc"), ("r", "run"), ("t", "test")] {
        let normalized = normalize_build_request(BuildRequestInput {
            frontend: "cargo".into(),
            argv: vec![alias.into(), "--locked".into()],
            workspace: workspace(),
            profile: Some(Profile::ManagedAgent),
            ..Default::default()
        })
        .unwrap();
        assert_eq!(normalized.argv, vec![canonical.to_string(), "--locked".to_string()], "alias {alias}");
    }
    // Other frontends are not cargo: their argv is not rewritten.
    let node = normalize_build_request(BuildRequestInput { frontend: "node-pnpm".into(), argv: vec!["t".into()], workspace: workspace(), profile: Some(Profile::ManagedAgent), ..Default::default() })
        .unwrap();
    assert_eq!(node.argv, vec!["t".to_string()]);
}
