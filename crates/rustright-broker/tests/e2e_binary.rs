//! The shipped `rustright-broker` binary, run the way the installer runs it before a cutover: its data-root preflight (`--probe-data-root`) on
//! a fresh directory and on a path that is a file. The real binary on the real file system; nothing is served and no state is touched.

use serde_json::Value;
use std::path::Path;
use std::process::Command;

const BROKER: &str = env!("CARGO_BIN_EXE_rustright-broker");

/// Runs the broker's preflight on `root` and returns whether it succeeded and the one JSON line it wrote.
fn probe(root: &Path, result: &Path) -> (bool, Value) {
    let status = Command::new(BROKER).arg("--probe-data-root").arg(root).arg("--probe-result").arg(result).status().expect("run rustright-broker");
    let text = std::fs::read_to_string(result).expect("the probe writes its result file");
    (status.success(), serde_json::from_str(text.trim()).expect("one JSON line"))
}

#[test]
fn the_shipped_broker_proves_a_usable_data_root_and_refuses_a_path_that_is_a_file() {
    let dir = tempfile::tempdir().expect("temp dir");
    let root = dir.path().join("data");
    std::fs::create_dir(&root).expect("data root");
    let (ok, line) = probe(&root, &dir.path().join("probe.json"));
    assert!(ok, "{line}");
    assert_eq!((line["type"].as_str(), line["ok"].as_bool()), (Some("DATA_ROOT_PROBE"), Some(true)), "{line}");

    let file = dir.path().join("not-a-directory");
    std::fs::write(&file, b"x").expect("a file");
    let (ok, line) = probe(&file, &dir.path().join("refused.json"));
    assert!(!ok, "a file is not a data root: {line}");
    assert_eq!((line["type"].as_str(), line["ok"].as_bool()), (Some("DATA_ROOT_PROBE"), Some(false)), "{line}");
}
