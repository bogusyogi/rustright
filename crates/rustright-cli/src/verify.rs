//! `rustright verify-receipt` and `rustright request-digest`: the shared verifier for attested receipts
//! (`docs/contracts/attested-runs.md`). Both are offline: they read files and flags, never the broker, and
//! never take a key or host from the receipt.

use rustright_core::{RkError, RkResult};
use rustright_protocol::attestation::{canonical_json, request_digest, verify_receipt, Expected, TrustPins};
use serde_json::{json, Value};
use std::io::Read;

const VERIFY_USAGE: &str = "usage: rustright verify-receipt --receipt <file|-> --public-key <hex> --key-id <hex> --host <name> \
--broker-digest <hex> --nonce <hex> --request-digest <hex> --job-id <id>";
const DIGEST_USAGE: &str = "usage: rustright request-digest --core <file|->";

fn flags(args: &[String], names: &[&str], usage: &str) -> RkResult<std::collections::BTreeMap<String, String>> {
    let mut values = std::collections::BTreeMap::new();
    let mut index = 0;
    while index < args.len() {
        let name = args[index].strip_prefix("--").filter(|n| names.contains(n)).ok_or_else(|| RkError::new(usage))?;
        let value = args.get(index + 1).ok_or_else(|| RkError::new(usage))?;
        if values.insert(name.to_owned(), value.clone()).is_some() {
            return Err(RkError::new(usage));
        }
        index += 2;
    }
    if names.iter().any(|name| !values.contains_key(*name)) {
        return Err(RkError::new(usage));
    }
    Ok(values)
}

fn read_json(path: &str) -> RkResult<Value> {
    let text = if path == "-" {
        let mut text = String::new();
        std::io::stdin().read_to_string(&mut text).map_err(|e| RkError::new(format!("stdin: {e}")))?;
        text
    } else {
        std::fs::read_to_string(path).map_err(|e| RkError::new(format!("{path}: {e}")))?
    };
    serde_json::from_str(&text).map_err(|e| RkError::new(format!("{path}: not JSON: {e}")))
}

/// Verifies one receipt. Accepts either a bare receipt or a `STATUS` reply holding it under `receipt`.
/// Prints one JSON line: `{"ok":true,"payload":{...}}` (exit 0) or `{"ok":false,"code":..,"message":..}` (exit 1).
pub fn verify_receipt_command(args: &[String]) -> RkResult<(i32, String)> {
    let names = ["receipt", "public-key", "key-id", "host", "broker-digest", "nonce", "request-digest", "job-id"];
    let values = flags(args, &names, VERIFY_USAGE)?;
    let document = read_json(&values["receipt"])?;
    let receipt = document.get("receipt").filter(|r| r.is_object()).unwrap_or(&document);
    let pins = TrustPins { public_key: values["public-key"].clone(), key_id: values["key-id"].clone(), host: values["host"].clone(), broker_digest: values["broker-digest"].clone() };
    let expected = Expected { nonce: values["nonce"].clone(), request_digest: values["request-digest"].clone(), job_id: values["job-id"].clone() };
    Ok(match verify_receipt(receipt, &pins, &expected) {
        Ok(payload) => (0, json!({ "ok": true, "payload": payload }).to_string()),
        Err(error) => (1, json!({ "ok": false, "code": error.code, "message": error.message }).to_string()),
    })
}

/// Prints the digest of a request core the caller built from what it sent:
/// `{"requestDigest":"<hex>","canonical":"<the exact bytes digested>"}`.
pub fn request_digest_command(args: &[String]) -> RkResult<(i32, String)> {
    let values = flags(args, &["core"], DIGEST_USAGE)?;
    let core = read_json(&values["core"])?;
    let expected_keys = ["adapter", "env", "inputManifest", "nonce", "observedEnv", "outputs", "requestedArgv", "shim", "workspace"];
    let extra = ["commit", "snapshot", "declaredInputs", "ownership"];
    let keys_ok = core.as_object().is_some_and(|object| {
        expected_keys.iter().all(|key| object.contains_key(*key))
            && (object.len() == expected_keys.len() || (object.len() == expected_keys.len() + extra.len() && extra.iter().all(|key| object.contains_key(*key))))
    });
    if !keys_ok {
        return Err(RkError::new(format!("the request core must have exactly the keys {}", expected_keys.join(", "))));
    }
    Ok((0, json!({ "requestDigest": request_digest(&core), "canonical": canonical_json(&core) }).to_string()))
}
