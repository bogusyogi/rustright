//! GB-03: every row of `docs/contracts/adapter-argv.fixtures.json` is judged by the production adapter parser, so the RightKit
//! pnpm planner and the registered grammar cannot drift.

use rustright_policy::adapter::{check_argv, check_environment, check_spec, snapshot_argv_check, AdapterSpec, SnapshotArgvRoots};
use serde_json::Value;

/// The row's strings with `{scratch}` filled in. A scratch path's `/` separators become `\` on Windows, where the canonical scratch
/// root is a verbatim (`\?\`) path that takes no `/`.
fn strings(value: &Value, scratch: &str) -> Vec<String> {
    value
        .as_array()
        .expect("array")
        .iter()
        .map(|v| {
            let text = v.as_str().expect("string");
            match text.contains("{scratch}") {
                true if cfg!(windows) => text.replace("{scratch}", scratch).replace('/', "\\"),
                true => text.replace("{scratch}", scratch),
                false => text.to_owned(),
            }
        })
        .collect()
}

#[test]
fn every_pnpm_adapter_row_is_judged_by_the_production_parser() {
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/adapter-argv.fixtures.json")).unwrap();
    assert_eq!(fixtures["schema"], "rustright.adapter-argv.fixtures.v1");
    let scratch_guard = tempfile::tempdir().unwrap();
    let scratch = std::fs::canonicalize(scratch_guard.path()).unwrap();
    std::fs::create_dir_all(scratch.join("rk-local-publish-a").join("work")).unwrap();
    std::fs::create_dir_all(scratch.join("other").join("work")).unwrap();
    let scratch_text = scratch.to_string_lossy().into_owned();
    let trees = tempfile::tempdir().unwrap();
    let base = std::fs::canonicalize(trees.path()).unwrap();
    let (snapshot, output) = (base.join("snapshot"), base.join("output"));
    for dir in [snapshot.join("hub"), output.join("target")] {
        std::fs::create_dir_all(dir).unwrap();
    }
    let registration = fixtures["adapter"].to_string().replace("{scratch}", &scratch_text.replace('\\', "\\\\"));
    let mut spec: AdapterSpec = serde_json::from_str(&registration).unwrap_or_else(|e| panic!("the registration does not parse: {e}"));
    // The vector's pinned script path is a placeholder; the shape checks only need it to be absolute.
    if cfg!(windows) {
        spec.script.as_mut().unwrap().path = r"C:\tools\pnpm.mjs".into();
    }
    check_spec("pnpm", &spec).unwrap_or_else(|e| panic!("the registration is invalid: {e}"));
    for row in fixtures["envRows"].as_array().unwrap() {
        let name = row["name"].as_str().unwrap();
        // The vector's absolute paths are written for Unix; on Windows the same path is rooted on a drive.
        let host_path = |value: &str| if cfg!(windows) && value.starts_with('/') { format!("C:{}", value.replace('/', "\\")) } else { value.to_owned() };
        let environment: std::collections::BTreeMap<String, String> = row["env"].as_object().unwrap().iter().map(|(k, v)| (k.clone(), host_path(v.as_str().unwrap()))).collect();
        let outcome = check_environment(&spec, &environment);
        assert_eq!(outcome.is_ok(), row["result"] == "ok", "{name}: {outcome:?}");
        if let (Err(message), Some(mentions)) = (&outcome, row.get("mentions")) {
            for word in mentions.as_array().unwrap() {
                assert!(message.contains(word.as_str().unwrap()), "{name}: {message}");
            }
        }
    }
    let roots = SnapshotArgvRoots { snapshot: &snapshot, output_dir: Some(&output), cwd: Some(&snapshot) };
    for row in fixtures["rows"].as_array().unwrap() {
        let name = row["name"].as_str().unwrap();
        let argv = strings(&row["argv"], &scratch_text);
        let expect_ok = row["result"] == "ok";
        let outcome = check_argv(&spec, &argv);
        assert_eq!(outcome.is_ok(), expect_ok, "{name}: {argv:?}: {outcome:?}");
        // A snapshot-bound call is judged by the same grammar plus the snapshot rules; where a row does not say, it agrees with `result`.
        let snapshot_expected = row.get("snapshot").map_or(expect_ok, |v| v == "ok");
        let snapshot_outcome = snapshot_argv_check(&spec, &argv, &roots);
        assert_eq!(snapshot_outcome.is_ok(), snapshot_expected, "{name} (snapshot-bound): {argv:?}: {snapshot_outcome:?}");
    }
}
