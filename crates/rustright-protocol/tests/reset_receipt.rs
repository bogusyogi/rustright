//! The reset keeps signed receipt bindings without legacy evidence wrappers.

use p256::ecdsa::{signature::Signer, Signature, SigningKey};
use rustright_protocol::attestation::{sha256_hex, signed_bytes, verify_receipt, Expected, TrustPins, PROVENANCE_SCHEMA};
use serde_json::{json, Value};

fn receipt() -> (Value, TrustPins, Expected) {
    let key = SigningKey::from_bytes((&[7u8; 32]).into()).unwrap();
    let public = key.verifying_key().to_sec1_point(false);
    let pins = TrustPins { public_key: hex::encode(public.as_bytes()), key_id: sha256_hex(public.as_bytes()), host: "reset-fixture".into(), broker_digest: "a".repeat(64) };
    let expected = Expected { nonce: "b".repeat(64), request_digest: "c".repeat(64), job_id: "reset-job".into() };
    let mut receipt = json!({
        "id": expected.job_id,
        "gate": {"commit": "d".repeat(40), "tree": "e".repeat(40), "snapshot": "/managed/snapshots/repo", "classA": "/managed/verdict.json", "snapshotUnchanged": true},
        "testExecutables": [{"path": "/managed/target/test", "sha256": "f".repeat(64)}],
        "testExecutablesReason": null,
        "outputDir": "/managed/target",
        "timingsMs": {"cargo": 12},
        "diagnosticsPath": "/managed/jobs/reset-job.log",
        "terminalAt": "2026-11-09T00:00:00Z",
        "status": "SUCCEEDED", "exit": 0, "exitCode": 0, "signal": null,
        "reap": {"reaped": true}, "postChecks": null
    });
    let mut payload = json!({
        "keyId": pins.key_id, "host": pins.host, "broker": {"brokerDigest": pins.broker_digest},
        "jobId": expected.job_id, "nonce": expected.nonce, "requestDigest": expected.request_digest,
        "result": {}, "br19Evidence": {}
    });
    for name in ["gate", "testExecutables", "testExecutablesReason", "outputDir", "timingsMs", "diagnosticsPath", "terminalAt"] {
        payload[name] = receipt[name].clone();
    }
    for name in ["status", "exit", "exitCode", "signal", "reap", "postChecks"] {
        payload["result"][name] = receipt[name].clone();
    }
    let signature: Signature = key.sign(&signed_bytes(&payload));
    receipt["provenance"] = json!({"schema": PROVENANCE_SCHEMA, "payload": payload, "signature": {"alg": "ES256", "keyId": pins.key_id, "value": hex::encode(signature.to_bytes())}});
    (receipt, pins, expected)
}

#[test]
fn reset_receipt_verifies_without_retired_evidence_wrappers() {
    let (receipt, pins, expected) = receipt();
    let payload = verify_receipt(&receipt, &pins, &expected).expect("the actual ES256 signature and retained bindings verify");
    assert_eq!(payload["gate"], receipt["gate"]);
    for retired in ["snapshotEvidence", "stageEvidence", "resultEvidence", "failureClass", "nestedChildren"] {
        assert!(payload.get(retired).is_none());
    }
}

#[test]
fn reset_receipt_refuses_unsigned_changes_to_every_retained_field() {
    let (receipt, pins, expected) = receipt();
    for name in ["gate", "testExecutables", "testExecutablesReason", "outputDir", "timingsMs", "diagnosticsPath", "terminalAt", "status", "exit", "exitCode", "signal", "reap", "postChecks"] {
        let mut changed = receipt.clone();
        changed[name] = json!("changed without the broker signature");
        let error = verify_receipt(&changed, &pins, &expected).expect_err(name);
        assert_eq!(error.code, "evidence", "{name}");
    }
}

#[test]
fn reset_receipt_refuses_removed_gate_binding() {
    let (mut receipt, pins, expected) = receipt();
    receipt.as_object_mut().unwrap().remove("gate");
    assert_eq!(verify_receipt(&receipt, &pins, &expected).unwrap_err().code, "evidence");
}
