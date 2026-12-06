//! Runs the built program and reads what it prints.
//!
//! What it must print is worked out when the test runs: the greeting file as it is now, or the
//! macro's text when the `loud` feature is on. A program left as it was built before either
//! changed fails here.

use std::process::Command;

#[test]
fn the_program_prints_the_report() {
    let output = Command::new(env!("CARGO_BIN_EXE_sample-app"))
        .output()
        .expect("the program starts");
    assert!(output.status.success());
    let greeting = if cfg!(feature = "loud") {
        "HELLO FROM THE MACRO".to_string()
    } else {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../sample-built/greeting.txt");
        std::fs::read_to_string(path).expect("greeting.txt is in sample-built")
    };
    assert_eq!(
        String::from_utf8_lossy(&output.stdout).trim(),
        format!("{}: 100", greeting.trim())
    );
}
