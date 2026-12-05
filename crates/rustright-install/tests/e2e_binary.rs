//! The shipped `rustright-install` binary: `expected-identity`, the one canonical source the Mac staging script reads the signing team,
//! identifiers and designated requirements from before it signs and verifies a broker bundle; and the three helpers that replaced the Node scripts under
//! `tools/install` (`post-cutover`, `gate-output`, `trusted-gate`), whose exit statuses the scripts read. The real binary; nothing is installed.

use std::process::Command;

const INSTALLER: &str = env!("CARGO_BIN_EXE_rustright-install");

#[test]
fn the_shipped_installer_prints_the_signing_identity_the_staging_script_verifies_against() {
    let output = Command::new(INSTALLER).arg("expected-identity").output().expect("run rustright-install");
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert!(output.status.success(), "{}", String::from_utf8_lossy(&output.stderr));
    let field = |name: &str| stdout.lines().find_map(|line| line.strip_prefix(&format!("{name}="))).map(str::to_owned);
    assert_eq!(field("team").as_deref(), Some("6KLGD3LLKF"), "{stdout}");
    for name in ["broker.identifier", "broker.requirement", "bundle.identifier", "bundle.requirement"] {
        assert!(field(name).is_some_and(|value| !value.is_empty()), "{name} is printed: {stdout}");
    }
    assert!(field("broker.requirement").is_some_and(|requirement| requirement.contains("6KLGD3LLKF")), "the broker requirement names the team: {stdout}");
}

#[test]
fn post_cutover_without_a_sub_command_prints_its_usage_and_exits_2_as_the_script_did() {
    let output = Command::new(INSTALLER).arg("post-cutover").output().expect("run rustright-install");
    assert_eq!(output.status.code(), Some(2), "{}", String::from_utf8_lossy(&output.stderr));
    assert!(String::from_utf8_lossy(&output.stdout).starts_with("usage: post-cutover before --client"), "{}", String::from_utf8_lossy(&output.stdout));
}

#[test]
fn gate_output_refuses_with_status_2_and_a_reason_on_stderr() {
    let output = Command::new(INSTALLER).args(["gate-output", "--repo", "somewhere"]).output().expect("run rustright-install");
    assert_eq!(output.status.code(), Some(2));
    assert!(String::from_utf8_lossy(&output.stderr).starts_with("refused: usage: "), "{}", String::from_utf8_lossy(&output.stderr));
    assert!(output.stdout.is_empty());
}

#[test]
fn trusted_gate_without_a_version_fails_with_status_1_and_its_prefix() {
    let output = Command::new(INSTALLER).arg("trusted-gate").output().expect("run rustright-install");
    assert_eq!(output.status.code(), Some(1));
    assert_eq!(String::from_utf8_lossy(&output.stderr), "trusted-gate: --version <x.y.z> of a published @rightkit/release is required\n");
}
