//! The publication claim: a small signed statement about a job with nothing private to the host in it (GB-104).

use p256::ecdsa::{signature::Signer, Signature, SigningKey};
use rustright_protocol::attestation::{
    canonical_json, publication_payload, publication_signed_bytes, sha256_hex, signed_bytes, verify_publication_claim, verify_receipt, Expected, TrustPins, PROVENANCE_SCHEMA, PUBLICATION_SCHEMA,
};
use serde_json::{json, Value};

fn key(seed: u8) -> SigningKey {
    SigningKey::from_bytes((&[seed; 32]).into()).unwrap()
}

fn pins(key: &SigningKey) -> TrustPins {
    let public = key.verifying_key().to_sec1_point(false);
    TrustPins { public_key: hex::encode(public.as_bytes()), key_id: sha256_hex(public.as_bytes()), host: "claim-host".into(), broker_digest: "a".repeat(64) }
}

fn sign(key: &SigningKey, bytes: &[u8]) -> Value {
    let signature: Signature = key.sign(bytes);
    json!({"alg": "ES256", "keyId": pins(key).key_id, "value": hex::encode(signature.to_bytes())})
}

/// The full signed payload of a gate job, with the host-private things a real one holds: paths, arguments, environment names.
fn full_payload(key: &SigningKey) -> Value {
    let pins = pins(key);
    json!({
        "keyId": pins.key_id, "host": pins.host, "broker": {"brokerDigest": pins.broker_digest, "clientDigest": "c".repeat(64), "version": "rustright-test"},
        "jobId": "claim-job", "nonce": "b".repeat(64), "requestDigest": "c".repeat(64),
        "gate": {"commit": "d".repeat(40), "tree": "e".repeat(40), "snapshot": "/Users/someone/managed/snapshots/repo", "classA": "/Users/someone/managed/verdict.json", "snapshotUnchanged": true},
        "request": {"requestedArgv": ["clippy", "-p", "secret-crate"], "workspace": "/Users/someone/work", "effectiveArgv": ["clippy", "--target-dir", "/Users/someone/target"]},
        "br19Evidence": {"stage": {"name": "clippy", "source": "command"}, "environment": {"digest": "f".repeat(64), "forwarded": [], "dropped": ["SOME_API_TOKEN", "HOME"]}},
        "result": {"status": "SUCCEEDED", "exit": 0, "exitCode": 0, "signal": null, "reap": {"reaped": true}, "postChecks": null},
        "outputDir": "/Users/someone/target", "diagnosticsPath": "/Users/someone/logs/claim-job.log", "testExecutables": null, "testExecutablesReason": "not a test build",
        "timingsMs": {"cargo": 12}, "terminalAt": "2026-11-17T00:00:00Z"
    })
}

/// A receipt carrying the claim the broker would sign for `payload`.
fn receipt_with_claim(key: &SigningKey, payload: &Value) -> Value {
    let claim = publication_payload(payload);
    let signature = sign(key, &publication_signed_bytes(&claim));
    json!({"id": "claim-job", "publication": {"schema": PUBLICATION_SCHEMA, "payload": claim, "signature": signature}})
}

#[test]
fn the_claim_says_who_what_and_how_it_ended_and_holds_nothing_private_to_the_host() {
    let key = key(7);
    let payload = full_payload(&key);
    let claim = verify_publication_claim(&receipt_with_claim(&key, &payload), &pins(&key)).expect("verified");
    let mut keys: Vec<&str> = claim.as_object().unwrap().keys().map(String::as_str).collect();
    keys.sort_unstable();
    assert_eq!(keys, ["broker", "command", "gate", "host", "jobId", "keyId", "nonce", "payloadSha256", "result", "schema"]);
    assert_eq!(claim["gate"], json!({"commit": "d".repeat(40), "tree": "e".repeat(40)}));
    assert_eq!(claim["result"], json!({"status": "SUCCEEDED", "exitCode": 0}));
    assert_eq!(claim["broker"], json!({"brokerDigest": "a".repeat(64), "version": "rustright-test"}));
    assert_eq!((claim["command"].as_str(), claim["jobId"].as_str(), claim["nonce"].as_str()), (Some("clippy"), Some("claim-job"), Some("b".repeat(64).as_str())));
    assert_eq!(claim["payloadSha256"], sha256_hex(canonical_json(&payload).as_bytes()));
    let text = claim.to_string();
    for private in ["/Users/", "secret-crate", "SOME_API_TOKEN", "target-dir", "dropped", "workspace"] {
        assert!(!text.contains(private), "the claim holds {private}");
    }
    // A job that was not a gate job has no gate; the claim says so.
    let mut plain = payload.clone();
    plain.as_object_mut().unwrap().remove("gate");
    assert_eq!(publication_payload(&plain)["gate"], Value::Null);
}

#[test]
fn a_claim_is_not_an_envelope_and_an_envelope_is_not_a_claim() {
    let key = key(7);
    let pins = pins(&key);
    let payload = full_payload(&key);
    let claim = publication_payload(&payload);
    // The claim payload under the claim's own signature, presented as a full envelope: the domain line differs, so the signature does not verify.
    let as_envelope = json!({"id": "claim-job", "provenance": {"schema": PROVENANCE_SCHEMA, "payload": claim, "signature": sign(&key, &publication_signed_bytes(&claim))}});
    let expected = Expected { nonce: "b".repeat(64), request_digest: "c".repeat(64), job_id: "claim-job".into() };
    assert_eq!(verify_receipt(&as_envelope, &pins, &expected).unwrap_err().code, "signature");
    // The claim payload signed the way a full envelope is signed, presented as a claim.
    let as_claim = json!({"id": "claim-job", "publication": {"schema": PUBLICATION_SCHEMA, "payload": claim, "signature": sign(&key, &signed_bytes(&claim))}});
    assert_eq!(verify_publication_claim(&as_claim, &pins).unwrap_err().code, "signature");
}

#[test]
fn a_claim_from_another_key_host_or_broker_build_or_a_changed_one_is_refused() {
    let key = key(7);
    let pins = pins(&key);
    let receipt = receipt_with_claim(&key, &full_payload(&key));
    assert_eq!(verify_publication_claim(&receipt_with_claim(&self::key(9), &full_payload(&key)), &pins).unwrap_err().code, "key");
    let mut other_host = pins.clone();
    other_host.host = "elsewhere".into();
    assert_eq!(verify_publication_claim(&receipt, &other_host).unwrap_err().code, "host");
    let mut other_broker = pins.clone();
    other_broker.broker_digest = "b".repeat(64);
    assert_eq!(verify_publication_claim(&receipt, &other_broker).unwrap_err().code, "runtime");
    let mut changed = receipt.clone();
    changed["publication"]["payload"]["result"]["status"] = json!("FAILED");
    assert_eq!(verify_publication_claim(&changed, &pins).unwrap_err().code, "signature");
    assert_eq!(verify_publication_claim(&json!({"id": "claim-job"}), &pins).unwrap_err().code, "legacy");
    let mut other_schema = receipt.clone();
    other_schema["publication"]["schema"] = json!("something-else");
    assert_eq!(verify_publication_claim(&other_schema, &pins).unwrap_err().code, "schema");
}
