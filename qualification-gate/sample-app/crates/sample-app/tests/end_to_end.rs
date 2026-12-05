//! Runs the built program and reads what it prints.

use std::process::Command;

#[test]
fn the_program_prints_the_report() {
    let output = Command::new(env!("CARGO_BIN_EXE_sample-app"))
        .output()
        .expect("the program starts");
    assert!(output.status.success());
    assert_eq!(
        String::from_utf8_lossy(&output.stdout).trim(),
        "hello from the build script: 100"
    );
}
