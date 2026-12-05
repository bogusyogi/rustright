//! The built `rustright` client answers `--version` without a broker: the installer's pre-stop self-test runs the staged client exactly
//! this way. This test also makes Cargo link the client's binaries for the gate compile, whose receipt then vouches for `rustright`
//! (the RightKit gate records a package's bins only from its passed integration-test scan).

use std::process::Command;

#[test]
fn the_client_answers_version_without_a_broker() {
    let output = Command::new(env!("CARGO_BIN_EXE_rustright")).arg("--version").env_remove("RUSTRIGHT_MANAGED_AGENT_SHIM").env_remove("RIGHTKIT_MANAGED_AGENT_SHIM").output().expect("the client runs");
    assert!(output.status.success(), "exit {:?}, stderr {}", output.status.code(), String::from_utf8_lossy(&output.stderr));
    assert_eq!(String::from_utf8_lossy(&output.stdout).trim(), format!("rustright {}", env!("CARGO_PKG_VERSION")));
}

#[test]
fn reset_validation_failure_emits_exactly_one_result_for_either_partial_marker() {
    for marker in ["RUSTRIGHT_GATE_COMMIT", "RUSTRIGHT_CLASS_A"] {
        let output = Command::new(env!("CARGO_BIN_EXE_rustright")).args(["cargo", "build"]).env_clear().env(marker, "partial").output().expect("client starts");
        assert_eq!(output.status.code(), Some(125));
        let stderr = String::from_utf8_lossy(&output.stderr);
        let lines: Vec<_> = stderr.lines().filter_map(|line| line.strip_prefix("rustright-result ")).collect();
        assert_eq!(lines.len(), 1, "{stderr}");
        let reply: serde_json::Value = serde_json::from_str(lines[0]).expect("result JSON");
        assert_eq!(reply["exit"], 125);
        assert_eq!(reply["signal"], serde_json::Value::Null);
        assert_eq!(reply["requestId"], serde_json::Value::Null);
        assert_eq!(reply["outputDir"], serde_json::Value::Null);
        assert_eq!(reply["receipt"], serde_json::Value::Null);
        assert_eq!(reply["receiptPersisted"], false);
        assert_eq!(reply["code"], if marker == "RUSTRIGHT_GATE_COMMIT" { "RK_CLASS_A_INVALID" } else { "RK_GATE_REQUEST" });
        assert!(reply["message"].is_string());
    }
}

#[test]
fn ordinary_validation_failure_does_not_emit_reset_protocol() {
    let output = Command::new(env!("CARGO_BIN_EXE_rustright")).args(["not-a-build-command"]).env_clear().output().expect("client starts");
    assert!(!output.status.success());
    assert!(!String::from_utf8_lossy(&output.stderr).contains("rustright-result "));
}

#[test]
fn root_submission_validation_failure_without_markers_emits_one_result() {
    // The malformed adapter request fails before discovering or contacting any broker.
    let output = Command::new(env!("CARGO_BIN_EXE_rustright")).arg("run").env_clear().output().expect("client starts");
    assert_eq!(output.status.code(), Some(125));
    let stderr = String::from_utf8_lossy(&output.stderr);
    let lines: Vec<_> = stderr.lines().filter_map(|line| line.strip_prefix("rustright-result ")).collect();
    assert_eq!(lines.len(), 1, "{stderr}");
    let reply: serde_json::Value = serde_json::from_str(lines[0]).expect("result JSON");
    assert_eq!(reply["exit"], 125);
    assert_eq!(reply["requestId"], serde_json::Value::Null);
    assert_eq!(reply["receiptPersisted"], false);
    assert!(reply["code"].is_string());
}

#[test]
fn inherited_reset_markers_preserve_no_job_version_and_capability_probes() {
    for marker in ["RUSTRIGHT_GATE_COMMIT", "RUSTRIGHT_CLASS_A"] {
        for command in ["--version", "trampoline-capability"] {
            let output = Command::new(env!("CARGO_BIN_EXE_rustright")).arg(command).env_clear().env(marker, "partial").output().expect("client starts");
            assert!(output.status.success(), "{command}: {}", String::from_utf8_lossy(&output.stderr));
            assert!(!String::from_utf8_lossy(&output.stdout).trim().is_empty());
            assert!(!String::from_utf8_lossy(&output.stderr).contains("rustright-result "));
        }
    }
}
