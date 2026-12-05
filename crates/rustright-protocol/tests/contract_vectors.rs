//! Every row of the shared protocol vectors in `docs/contracts/` is judged by the production function that owns its shape, so the RightKit
//! gate and this crate cannot drift: `receipt-vectors.v1.json` (`verify_receipt`, `verify_receipt_strict`), `attribution-detail-vectors.v1.json`
//! (`verify_attribution_detail`) and `control-status-vectors.v1.json` (`diagnose_control_reply`).

use rustright_protocol::attestation::{verify_attribution_detail, verify_receipt, verify_receipt_strict, Expected, TrustPins};
use rustright_protocol::{diagnose_control_reply, ControlDiagnosis};
use serde_json::Value;

fn text(value: &Value, field: &str) -> String {
    value[field].as_str().unwrap_or_else(|| panic!("{field} is a string")).to_owned()
}

fn cases(fixtures: &Value) -> &Vec<Value> {
    fixtures["cases"].as_array().expect("cases")
}

/// The refusal code of a verifier, or `ok`.
fn outcome<E>(result: Result<Value, E>, code: impl Fn(&E) -> &'static str) -> String {
    result.map_or_else(|error| code(&error).to_owned(), |_| "ok".to_owned())
}

#[test]
fn every_signed_receipt_row_is_judged_by_the_production_verifiers() {
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/receipt-vectors.v1.json")).unwrap();
    assert_eq!(fixtures["schema"], "rustright.receipt-vectors.v1");
    let pins = TrustPins {
        public_key: text(&fixtures["pins"], "publicKey"),
        key_id: text(&fixtures["pins"], "keyId"),
        host: text(&fixtures["pins"], "host"),
        broker_digest: text(&fixtures["pins"], "brokerDigest"),
    };
    let expected = Expected { nonce: text(&fixtures["expected"], "nonce"), request_digest: text(&fixtures["expected"], "requestDigest"), job_id: text(&fixtures["expected"], "jobId") };
    assert!(cases(&fixtures).len() >= 40, "the corpus must keep covering every tamper, drop and addition");
    for case in cases(&fixtures) {
        let name = case["name"].as_str().unwrap();
        let lenient = outcome(verify_receipt(&case["receipt"], &pins, &expected), |e| e.code);
        assert_eq!(lenient, case["lenient"].as_str().unwrap(), "{name}: verify_receipt");
        let strict = outcome(verify_receipt_strict(&case["receipt"], &pins, &expected), |e| e.code);
        assert_eq!(strict, case["strict"].as_str().unwrap(), "{name}: verify_receipt_strict");
    }
}

#[test]
fn every_attribution_detail_row_is_judged_by_the_production_verifier() {
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/attribution-detail-vectors.v1.json")).unwrap();
    assert_eq!(fixtures["schema"], "rustright.attribution-detail-vectors.v1");
    assert!(cases(&fixtures).len() >= 10, "the corpus must keep covering the single-edit refusals");
    for case in cases(&fixtures) {
        let name = case["name"].as_str().unwrap();
        let got = match verify_attribution_detail(&case["receipt"], case["detail"].as_str().unwrap().as_bytes()) {
            Ok(found) => format!("ok:{}:{}", found.rows.len(), found.failed_units),
            Err(error) => error.code.to_owned(),
        };
        assert_eq!(got, case["expect"].as_str().unwrap(), "{name}");
    }
}

#[test]
fn every_control_status_row_reaches_the_diagnosis_the_vectors_name() {
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/control-status-vectors.v1.json")).unwrap();
    assert_eq!(fixtures["schema"], "rustright.control-status-vectors.v1");
    let expected_id = fixtures["expectedId"].as_str().unwrap();
    assert!(cases(&fixtures).len() >= 20, "the corpus must keep covering every STATUS and RESULT shape");
    for case in cases(&fixtures) {
        let name = case["name"].as_str().unwrap();
        let diagnosis = diagnose_control_reply(&case["event"], Some(expected_id));
        let kind = case["kind"].as_str().unwrap();
        match (kind, &diagnosis) {
            ("live", ControlDiagnosis::Live { state, .. }) => assert_eq!(Some(state.as_str()), case["state"].as_str(), "{name}"),
            ("terminal", ControlDiagnosis::Terminal { state, receipt, .. }) => {
                assert_eq!(Some(state.as_str()), case["state"].as_str(), "{name}");
                assert_eq!(receipt, &case["event"]["receipt"], "{name}: the receipt is the reply's own");
            }
            ("unavailable", ControlDiagnosis::Unavailable { .. }) | ("malformed", ControlDiagnosis::Malformed(_)) => {}
            ("refused", ControlDiagnosis::Refused { code, refusal, .. }) => {
                assert_eq!(code.as_deref(), case["code"].as_str(), "{name}: code");
                assert_eq!(Some(refusal.as_str()), case["refusal"].as_str(), "{name}: refusal");
            }
            _ => panic!("{name}: expected {kind}, got {diagnosis:?}"),
        }
    }
}
