//! The reset's small request seam; broker parity verifies the resulting execution.

use rustright_cli::shims::{create_managed_agent_request, ManagedRequestInput, ENV_CLASS_A, ENV_GATE_COMMIT, ENV_RECEIPT_NONCE};
use rustright_core::RkResult;
use rustright_protocol::{ManagedAgentRequest, SOURCE_RUNTIME_IDENTITY};
use std::collections::BTreeMap;

fn request(environment: &BTreeMap<String, String>) -> RkResult<ManagedAgentRequest> {
    let workspace = tempfile::tempdir().expect("workspace");
    let argv = vec!["build".to_owned(), "--release".to_owned()];
    create_managed_agent_request(&ManagedRequestInput { argv0: "cargo", argv: &argv, workspace: workspace.path().to_str().expect("workspace path"), environment, runtime: &SOURCE_RUNTIME_IDENTITY })
}

#[test]
fn reset_request_needs_no_legacy_carrier_or_caller_nonce() {
    let verdict = tempfile::tempdir().expect("verdict directory").path().join("class-a.json");
    let environment = BTreeMap::from([
        (ENV_GATE_COMMIT.to_owned(), "a".repeat(40)),
        (ENV_CLASS_A.to_owned(), verdict.to_string_lossy().into_owned()),
        ("RUSTRIGHT_SNAPSHOT_REQUEST".to_owned(), "retired-invalid-carrier".to_owned()),
        ("RUSTRIGHT_SNAPSHOT_GRANT".to_owned(), "retired-invalid-grant".to_owned()),
        ("RUSTRIGHT_ATTEST_NONCE".to_owned(), "retired-invalid-nonce".to_owned()),
    ]);
    let value = request(&environment).expect("new seam ignores legacy carriers");
    assert_eq!(value.gate_commit.as_deref(), Some("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"));
    assert_eq!(value.class_a.as_deref(), verdict.to_str());
    let wire = serde_json::to_value(&value).expect("wire request");
    for retired in ["snapshot", "ownership", "grant", "commit", "declaredInputs", "callingGate"] {
        assert!(wire.get(retired).is_none(), "retired field {retired} must not be sent");
    }
    assert!(value.attestation.is_some(), "CI receipt signing remains internally requested");
}

#[test]
fn a_gate_request_takes_the_callers_receipt_nonce_and_refuses_a_malformed_one() {
    let verdict = tempfile::tempdir().expect("verdict directory").path().join("class-a.json");
    let gate = |nonce: Option<&str>| {
        let mut environment = BTreeMap::from([(ENV_GATE_COMMIT.to_owned(), "a".repeat(40)), (ENV_CLASS_A.to_owned(), verdict.to_string_lossy().into_owned())]);
        if let Some(nonce) = nonce {
            environment.insert(ENV_RECEIPT_NONCE.to_owned(), nonce.to_owned());
        }
        request(&environment)
    };
    let named = "c".repeat(64);
    assert_eq!(gate(Some(&named)).expect("named").attestation.map(|attestation| attestation.nonce), Some(named));
    let fresh = gate(None).expect("fresh").attestation.expect("signed").nonce;
    assert!(fresh.len() == 64 && fresh.bytes().all(|byte| byte.is_ascii_hexdigit()), "{fresh}");
    for malformed in [String::new(), "abc".to_owned(), "C".repeat(64), "c".repeat(129)] {
        assert_eq!(gate(Some(&malformed)).unwrap_err().code.map(|code| code.as_str()), Some("RK_ATTESTATION_INVALID"), "{malformed:?}");
    }
    // Outside a gate request the variable changes nothing: such a request carries no attestation.
    let plain = request(&BTreeMap::from([(ENV_RECEIPT_NONCE.to_owned(), "not hex".to_owned())])).expect("not a gate request");
    assert!(plain.attestation.is_none());
}

#[test]
fn partial_reset_request_cannot_fall_back_to_legacy_admission() {
    for (environment, code) in [
        (BTreeMap::from([(ENV_GATE_COMMIT.to_owned(), "a".repeat(40))]), "RK_CLASS_A_INVALID"),
        (BTreeMap::from([(ENV_CLASS_A.to_owned(), "class-a.json".to_owned())]), "RK_GATE_REQUEST"),
        (BTreeMap::from([(ENV_GATE_COMMIT.to_owned(), "a".repeat(40)), (ENV_CLASS_A.to_owned(), "relative.json".to_owned())]), "RK_CLASS_A_INVALID"),
    ] {
        assert_eq!(request(&environment).unwrap_err().code.map(|code| code.as_str()), Some(code));
    }
}

#[test]
fn inherited_partial_reset_markers_do_not_change_cargo_observation_requests() {
    let workspace = tempfile::tempdir().expect("workspace");
    for marker in [ENV_GATE_COMMIT, ENV_CLASS_A] {
        let environment = BTreeMap::from([(marker.to_owned(), "partial".to_owned())]);
        for argv in [vec!["--version".to_owned()], vec!["-V".to_owned()], vec!["metadata".to_owned(), "--no-deps".to_owned()]] {
            let value = create_managed_agent_request(&ManagedRequestInput {
                argv0: "cargo",
                argv: &argv,
                workspace: workspace.path().to_str().expect("workspace path"),
                environment: &environment,
                runtime: &SOURCE_RUNTIME_IDENTITY,
            })
            .expect("read-only observation ignores inherited reset markers");
            assert!(value.gate_commit.is_none() && value.class_a.is_none());
            assert_eq!(value.request.argv, argv);
        }
    }
}
