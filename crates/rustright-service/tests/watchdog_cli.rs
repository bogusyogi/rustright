//! The installed `rustright-watchdog` binary (registered by the installer on both hosts) refuses an incomplete command line with its usage and
//! exit 2, so a definition the installer writes wrong fails loudly instead of probing nothing.

use std::process::Command;

#[test]
fn the_watchdog_refuses_a_missing_endpoint_with_its_usage() {
    let output = Command::new(env!("CARGO_BIN_EXE_rustright-watchdog")).output().expect("the watchdog binary runs");
    assert_eq!(output.status.code(), Some(2), "stderr: {}", String::from_utf8_lossy(&output.stderr));
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(stderr.contains("--endpoint") && stderr.contains("usage: rustright-watchdog"), "stderr: {stderr}");
}
