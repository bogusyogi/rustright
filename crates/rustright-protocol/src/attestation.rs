//! Attested requests: the request-side shapes, canonical JSON, and the request-core digest.
//! Contract: `docs/contracts/attested-runs.md`.

use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::BTreeMap;

/// Schema of the signed provenance envelope.
pub const PROVENANCE_SCHEMA: &str = "rustright.provenance.v1";
/// Domain separation prefix of the signed bytes (followed by one `\n`).
pub const PROVENANCE_DOMAIN: &str = "rustright-provenance-v1";

/// What a caller attaches to a root request to get a signed, nonce-bound receipt.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Attestation {
    /// 64 to 128 lowercase hex characters, fresh per request.
    pub nonce: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_manifest: Option<InputManifest>,
    /// Approved writable output roots (absolute).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub outputs: Vec<String>,
}

/// The exact copied input tree the job may read.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct InputManifest {
    pub root: String,
    pub entries: Vec<ManifestEntry>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ManifestEntry {
    /// Relative to the root, `/`-separated.
    pub path: String,
    /// `file`, `symlink`, or `directory`.
    pub kind: String,
    /// SHA-256 of file bytes, symlink target text, or empty bytes (directory), lowercase hex.
    pub sha256: String,
    /// Permission bits (`st_mode & 0o7777`; 0 on Windows).
    pub mode: u32,
    pub size: u64,
}

impl Attestation {
    /// Shape checks that need no file system: nonce form, manifest path form, output form.
    pub fn check_shape(&self) -> Result<(), String> {
        let nonce_ok = (64..=128).contains(&self.nonce.len()) && self.nonce.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
        if !nonce_ok {
            return Err("nonce must be 64 to 128 lowercase hex characters".into());
        }
        if let Some(manifest) = &self.input_manifest {
            if manifest.root.is_empty() || manifest.root.contains('\0') {
                return Err("inputManifest.root is required".into());
            }
            for entry in &manifest.entries {
                if entry.kind != "file" && entry.kind != "symlink" && entry.kind != "directory" {
                    return Err(format!("inputManifest entry {:?}: kind must be file, symlink, or directory", entry.path));
                }
                let digest_ok = entry.sha256.len() == 64 && entry.sha256.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
                if !digest_ok {
                    return Err(format!("inputManifest entry {:?}: sha256 must be 64 lowercase hex characters", entry.path));
                }
                if entry.kind == "directory" && (entry.size != 0 || entry.sha256 != sha256_hex(b"")) {
                    return Err(format!("inputManifest entry {:?}: directory size must be zero and sha256 must hash empty bytes", entry.path));
                }
            }
        }
        if self.outputs.iter().any(|o| o.is_empty() || o.contains('\0')) {
            return Err("outputs must be non-empty paths".into());
        }
        if self.input_manifest.is_none() && !self.outputs.is_empty() {
            return Err("outputs require an inputManifest".into());
        }
        Ok(())
    }
}

/// Canonical JSON: keys sorted by byte order, no whitespace, minimal string escapes.
pub fn canonical_json(value: &Value) -> String {
    let mut out = String::new();
    write_canonical(value, &mut out);
    out
}

fn write_canonical(value: &Value, out: &mut String) {
    match value {
        Value::Null => out.push_str("null"),
        Value::Bool(b) => out.push_str(if *b { "true" } else { "false" }),
        Value::Number(n) => out.push_str(&n.to_string()),
        Value::String(s) => write_string(s, out),
        Value::Array(items) => {
            out.push('[');
            for (index, item) in items.iter().enumerate() {
                if index > 0 {
                    out.push(',');
                }
                write_canonical(item, out);
            }
            out.push(']');
        }
        Value::Object(map) => {
            let mut keys: Vec<&String> = map.keys().collect();
            keys.sort_by(|a, b| a.as_bytes().cmp(b.as_bytes()));
            out.push('{');
            for (index, key) in keys.into_iter().enumerate() {
                if index > 0 {
                    out.push(',');
                }
                write_string(key, out);
                out.push(':');
                write_canonical(&map[key], out);
            }
            out.push('}');
        }
    }
}

fn write_string(text: &str, out: &mut String) {
    out.push('"');
    for ch in text.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
}

pub use rustright_core::sha256_hex;

/// Schema of the publication claim: the small signed statement about a job that holds nothing private to the host (BROKER-CONTRACT GB-104).
pub const PUBLICATION_SCHEMA: &str = "rustright.publication-claim.v1";
/// Domain separation prefix of a publication claim's signed bytes (followed by one `\n`). It differs from [`PROVENANCE_DOMAIN`], so a claim can
/// never be passed off as a full envelope, nor an envelope as a claim.
pub const PUBLICATION_DOMAIN: &str = "rustright-publication-claim-v1";

/// The publication claim of a job, built from its signed provenance `payload`: who signed (key id, host, broker build), which job and nonce, the
/// gate's commit and tree, the result's status and exit code, the command word (the Cargo subcommand, the adapter id or the shim; no argument), and
/// the SHA-256 of the canonical full payload, which ties the two together. It holds no path, no argument and no environment name, so it can be handed
/// to a public verifier; the full payload, which holds all three, stays on the host.
pub fn publication_payload(payload: &Value) -> Value {
    let at = |pointer: &str| payload.pointer(pointer).cloned().unwrap_or(Value::Null);
    let gate = if payload.get("gate").is_some_and(Value::is_object) { json!({ "commit": at("/gate/commit"), "tree": at("/gate/tree") }) } else { Value::Null };
    json!({
        "schema": PUBLICATION_SCHEMA,
        "keyId": at("/keyId"),
        "host": at("/host"),
        "broker": { "brokerDigest": at("/broker/brokerDigest"), "version": at("/broker/version") },
        "jobId": at("/jobId"),
        "nonce": at("/nonce"),
        "gate": gate,
        "result": { "status": at("/result/status"), "exitCode": at("/result/exitCode") },
        "command": at("/br19Evidence/stage/name"),
        "payloadSha256": sha256_hex(canonical_json(payload).as_bytes()),
    })
}

/// The bytes a publication claim's signature covers: the domain line, then the canonical JSON of the claim payload.
pub fn publication_signed_bytes(claim: &Value) -> Vec<u8> {
    let mut bytes = format!("{PUBLICATION_DOMAIN}\n").into_bytes();
    bytes.extend_from_slice(canonical_json(claim).as_bytes());
    bytes
}

/// Verifies a receipt's publication claim (`receipt.publication`) against pins the caller holds: the schema, the pinned key, the signature over
/// [`publication_signed_bytes`], the host and the broker build. Returns the claim payload. The caller compares the job id, the nonce and whatever
/// else it expects; nothing here needs the full envelope.
pub fn verify_publication_claim(receipt: &Value, pins: &TrustPins) -> Result<Value, VerifyError> {
    use p256::ecdsa::signature::Verifier;
    let envelope = receipt.get("publication").ok_or_else(|| refuse("legacy", "the receipt has no publication claim"))?;
    let claim = envelope.get("payload").filter(|claim| claim.is_object()).ok_or_else(|| refuse("malformed", "the claim payload is missing"))?;
    if envelope.get("schema").and_then(Value::as_str) != Some(PUBLICATION_SCHEMA) || claim.get("schema").and_then(Value::as_str) != Some(PUBLICATION_SCHEMA) {
        return Err(refuse("schema", "unknown publication claim schema"));
    }
    let signature = envelope.get("signature").ok_or_else(|| refuse("malformed", "signature is missing"))?;
    if signature.get("alg").and_then(Value::as_str) != Some("ES256") {
        return Err(refuse("alg", "signature algorithm must be ES256"));
    }
    let key_bytes = hex::decode(&pins.public_key).map_err(|_| refuse("pin", "pinned public key is not hex"))?;
    if sha256_hex(&key_bytes) != pins.key_id {
        return Err(refuse("pin", "pinned key id does not match the pinned public key"));
    }
    if signature.get("keyId").and_then(Value::as_str) != Some(pins.key_id.as_str()) || claim.get("keyId").and_then(Value::as_str) != Some(pins.key_id.as_str()) {
        return Err(refuse("key", "the claim was not signed by the pinned key"));
    }
    let key = p256::ecdsa::VerifyingKey::from_sec1_bytes(&key_bytes).map_err(|_| refuse("pin", "pinned public key is not a P-256 point"))?;
    let value = signature.get("value").and_then(Value::as_str).ok_or_else(|| refuse("malformed", "signature value is missing"))?;
    let raw = hex::decode(value).map_err(|_| refuse("signature", "signature is not hex"))?;
    let parsed = p256::ecdsa::Signature::from_slice(&raw).map_err(|_| refuse("signature", "signature is not 64 bytes r||s"))?;
    key.verify(&publication_signed_bytes(claim), &parsed).map_err(|_| refuse("signature", "signature does not verify"))?;
    if claim.get("host").and_then(Value::as_str) != Some(pins.host.as_str()) {
        return Err(refuse("host", "signed for another host"));
    }
    if claim.pointer("/broker/brokerDigest").and_then(Value::as_str) != Some(pins.broker_digest.as_str()) {
        return Err(refuse("runtime", "signed by another broker runtime"));
    }
    Ok(claim.clone())
}

/// The request core a caller can recompute from what it sent (contract section 4).
///
/// - `environment` is the request's own environment object: for `rustright run`, exactly the variables
///   named by `RUSTRIGHT_ADAPTER_ENV`; for Cargo, always empty.
/// - `observed_environment` is what the client captured from the caller's environment for Cargo
///   (the managed Rust keys such as `RUSTFLAGS`, `CARGO_TARGET_DIR`); empty for adapters. A caller that
///   runs the client with none of those keys set gets an empty object.
#[allow(clippy::too_many_arguments)]
pub fn request_core(
    shim: &str,
    adapter: Option<&str>,
    requested_argv: &[String],
    workspace: &str,
    environment: &BTreeMap<String, String>,
    observed_environment: &BTreeMap<String, String>,
    attestation: &Attestation,
) -> Value {
    json!({
        "adapter": adapter,
        "env": environment,
        "inputManifest": attestation.input_manifest,
        "nonce": attestation.nonce,
        "observedEnv": observed_environment,
        "outputs": attestation.outputs,
        "requestedArgv": requested_argv,
        "shim": shim,
        "workspace": workspace,
    })
}

/// What a verifier pins from its own enrollment of a host, never from a receipt.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TrustPins {
    /// SEC1 uncompressed public key, hex.
    pub public_key: String,
    pub key_id: String,
    pub host: String,
    /// `brokerDigest` of the installed runtime the caller enrolled.
    pub broker_digest: String,
}

/// What this one invocation sent and was told.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Expected {
    pub nonce: String,
    pub request_digest: String,
    pub job_id: String,
}

/// Why a receipt failed verification. `code` is stable.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VerifyError {
    pub code: &'static str,
    pub message: String,
}

fn refuse(code: &'static str, message: impl Into<String>) -> VerifyError {
    VerifyError { code, message: message.into() }
}

/// Verifies a receipt's provenance envelope against pins the caller holds and values this invocation
/// sent. Returns the signed payload on success. Every check fails closed; a receipt without an envelope
/// is `legacy`, never attested.
pub fn verify_receipt(receipt: &Value, pins: &TrustPins, expected: &Expected) -> Result<Value, VerifyError> {
    use p256::ecdsa::signature::Verifier;
    let envelope = receipt.get("provenance").ok_or_else(|| refuse("legacy", "the receipt has no provenance envelope"))?;
    if envelope.get("schema").and_then(Value::as_str) != Some(PROVENANCE_SCHEMA) {
        return Err(refuse("schema", "unknown provenance schema"));
    }
    let payload = envelope.get("payload").filter(|p| p.is_object()).ok_or_else(|| refuse("malformed", "payload is missing"))?;
    let signature = envelope.get("signature").ok_or_else(|| refuse("malformed", "signature is missing"))?;
    if signature.get("alg").and_then(Value::as_str) != Some("ES256") {
        return Err(refuse("alg", "signature algorithm must be ES256"));
    }
    let key_bytes = hex::decode(&pins.public_key).map_err(|_| refuse("pin", "pinned public key is not hex"))?;
    if sha256_hex(&key_bytes) != pins.key_id {
        return Err(refuse("pin", "pinned key id does not match the pinned public key"));
    }
    let signed_with = signature.get("keyId").and_then(Value::as_str);
    let named_in_payload = payload.get("keyId").and_then(Value::as_str);
    if signed_with != Some(pins.key_id.as_str()) || named_in_payload != Some(pins.key_id.as_str()) {
        return Err(refuse("key", "the receipt was not signed by the pinned key"));
    }
    let key = p256::ecdsa::VerifyingKey::from_sec1_bytes(&key_bytes).map_err(|_| refuse("pin", "pinned public key is not a P-256 point"))?;
    let value = signature.get("value").and_then(Value::as_str).ok_or_else(|| refuse("malformed", "signature value is missing"))?;
    let raw = hex::decode(value).map_err(|_| refuse("signature", "signature is not hex"))?;
    let parsed = p256::ecdsa::Signature::from_slice(&raw).map_err(|_| refuse("signature", "signature is not 64 bytes r||s"))?;
    key.verify(&signed_bytes(payload), &parsed).map_err(|_| refuse("signature", "signature does not verify"))?;
    let field = |pointer: &str| payload.pointer(pointer).and_then(Value::as_str);
    if field("/host") != Some(pins.host.as_str()) {
        return Err(refuse("host", "signed for another host"));
    }
    if field("/broker/brokerDigest") != Some(pins.broker_digest.as_str()) {
        return Err(refuse("runtime", "signed by another broker runtime"));
    }
    if field("/jobId") != Some(expected.job_id.as_str()) || receipt.get("id").and_then(Value::as_str) != Some(expected.job_id.as_str()) {
        return Err(refuse("job", "the receipt is for another job"));
    }
    if field("/nonce") != Some(expected.nonce.as_str()) {
        return Err(refuse("nonce", "the nonce is not the one this invocation sent"));
    }
    if field("/requestDigest") != Some(expected.request_digest.as_str()) {
        return Err(refuse("request", "the request digest is not the one this invocation computed"));
    }
    if payload.get("gate").is_some() || receipt.get("gate").is_some() {
        verify_gate_receipt_fields(receipt, payload)?;
        return Ok(payload.clone());
    }
    // Historical receipts remain verifiable during migration. These readers do
    // not admit requests or restore the retired carrier/evidence protocol.
    if let Some(evidence) = payload.get("snapshotEvidence") {
        for name in ["requestId", "brokerVersion", "executor", "commit", "snapshot", "declaredInputDigests", "ownership", "outputDir"] {
            if evidence.get(name).is_none() || receipt.get(name) != evidence.get(name) {
                return Err(refuse("evidence", format!("receipt {name} differs from signed snapshot evidence")));
            }
        }
        // A snapshot-bound adapter root also signs the nested children admitted under it (rustright#190). Optional (a cargo root has none), but never one-sided:
        // a receipt list the signature does not cover, or a signed one the receipt dropped or changed, is refused like any other changed evidence.
        if receipt.get("nestedChildren") != evidence.get("nestedChildren") {
            return Err(refuse("evidence", "receipt nestedChildren differs from signed snapshot evidence"));
        }
    }
    // A field the receipt carries and the signature does not (or the reverse) is refused like a changed one.
    // E6 (item-4 map, 2026-10-29): evidence that no signature covers is never accepted. A receipt without any of
    // these fields verifies as before.
    covered(receipt, payload, "stageEvidence", &STAGE_EVIDENCE_FIELDS, "stage evidence")?;
    covered(receipt, payload, "resultEvidence", &RESULT_EVIDENCE_FIELDS, "result evidence")?;
    // GB-11: the BR19 metadata (profile, stage, resources, environment) is signed the same way.
    covered(receipt, payload, "br19Evidence", &BR19_EVIDENCE_FIELDS, "BR19 evidence")?;
    // `failureClass` is signed in `payload.result`, beside the status it explains: a released gate accepts extra members there but refuses an unknown
    // field inside `br19Evidence` or `resultEvidence`. The receipt's copy and the signed one must agree; a receipt with neither verifies as before.
    let signed_class = payload.pointer("/result/failureClass");
    if receipt.get("failureClass") != signed_class && !(receipt.get("failureClass").is_none() && signed_class.is_none()) {
        return Err(refuse("evidence", "receipt failureClass differs from the signed result"));
    }
    // `postChecks` is signed beside it the same way. A signed `null` (a receipt written before any check) and no receipt copy are the same thing.
    let present = |value: Option<&Value>| value.filter(|value| !value.is_null()).cloned();
    if present(receipt.get("postChecks")) != present(payload.pointer("/result/postChecks")) {
        return Err(refuse("evidence", "receipt postChecks differs from the signed result"));
    }
    // Verdict reuse is retired: a receipt or a signed payload that still carries its fields is refused, never accepted.
    for name in RETIRED_RESULT_FIELDS {
        let signed = payload.pointer("/resultEvidence").and_then(|evidence| evidence.get(name));
        if receipt.get(name).is_some() || signed.is_some() {
            return Err(refuse("evidence", format!("receipt {name} is a retired verdict-reuse field")));
        }
    }
    Ok(payload.clone())
}

/// Bind the reset receipt's retained fields directly to its signed payload.
/// Optional fields use JSON null for absence, matching the broker's producer.
fn verify_gate_receipt_fields(receipt: &Value, payload: &Value) -> Result<(), VerifyError> {
    if !payload.get("gate").is_some_and(Value::is_object) || receipt.get("gate") != payload.get("gate") {
        return Err(refuse("evidence", "receipt gate binding differs from the signed payload"));
    }
    for name in ["testExecutables", "testExecutablesReason", "outputDir", "timingsMs", "diagnosticsPath", "terminalAt"] {
        if receipt[name] != payload[name] {
            return Err(refuse("evidence", format!("receipt {name} differs from the signed payload")));
        }
    }
    for name in ["status", "exit", "exitCode", "signal", "reap", "postChecks"] {
        if receipt[name] != payload["result"][name] {
            return Err(refuse("evidence", format!("receipt {name} differs from the signed result")));
        }
    }
    covered(receipt, payload, "br19Evidence", &BR19_EVIDENCE_FIELDS, "BR19 evidence")
}

/// The stage evidence a gate reads from a broker receipt (BROKER-CONTRACT §3, §5): the freshness census with
/// Cargo's invalidation reasons, the attribution summary, and the toolchain identity. Each field is compact and
/// names a `detail` of `{path, sha256}` for the full JSON the broker wrote beside the job log. A signed receipt
/// carries the fields again in the payload's `stageEvidence`. A compile-only `cargo test` adds `testExecutables` (each test binary's path and sha256)
/// or `testExecutablesReason` (#224), so the gate runs only a binary the broker built.
pub const STAGE_EVIDENCE_FIELDS: [&str; 5] = ["freshness", "attribution", "toolchain", "testExecutables", "testExecutablesReason"];

/// The result fields the contract names in a broker receipt (BROKER-CONTRACT section 3, gate contract section 1):
/// the process's `exit` and `signal`, the `timingsMs` and the `diagnosticsPath`. A signed receipt carries them again
/// in the payload's `resultEvidence`.
pub const RESULT_EVIDENCE_FIELDS: [&str; 4] = ["exit", "signal", "timingsMs", "diagnosticsPath"];

/// Schema of the full stage-evidence file a compact receipt names in `freshness.detail` and `attribution.detail`.
pub const STAGE_EVIDENCE_SCHEMA: &str = "rustright.stage-evidence/1";

/// What [`verify_attribution_detail`] returns: the full per package and target rows, and how many of them carry an error.
#[derive(Debug, Clone, PartialEq)]
pub struct AttributionDetail {
    pub rows: Vec<Value>,
    pub failed_units: usize,
}

/// GB-50: the full attribution a Clippy (or check) route needs, read from the signed detail descriptor, never from the compact counts. `receipt` is
/// a receipt `verify_receipt` accepted (so its compact `attribution`, `toolchain` and the descriptor's sha256 are signed) and `bytes` the evidence file the
/// descriptor names. Checks, in order: the descriptor is present and `bytes` hash to its sha256; the file's schema is [`STAGE_EVIDENCE_SCHEMA`], its `id` is
/// this receipt's request and its `toolchain` the receipt's; its attribution is available, not truncated, and its compact twin in the receipt agrees with
/// it (`truncated`, and `units`, `packages`, `errors`, `warnings`, `otherMessages`, `freshUnits` recomputed from the rows); every row names a package,
/// target and kind with numeric `errors` and `warnings`. Counts alone never pass: a compact `units: 2` with no matching detail is refused.
pub fn verify_attribution_detail(receipt: &Value, bytes: &[u8]) -> Result<AttributionDetail, VerifyError> {
    let compact = receipt.get("attribution").filter(|a| a.is_object()).ok_or_else(|| refuse("evidence", "the receipt carries no attribution"))?;
    let descriptor = compact.get("detail").filter(|d| d.get("sha256").and_then(Value::as_str).is_some() && d.get("path").and_then(Value::as_str).is_some());
    verify_detail(descriptor.ok_or_else(|| refuse("detail", "the attribution names no evidence file"))?, bytes)?;
    let document: Value = serde_json::from_slice(bytes).map_err(|_| refuse("malformed", "the evidence file is not JSON"))?;
    if document.get("schema").and_then(Value::as_str) != Some(STAGE_EVIDENCE_SCHEMA) {
        return Err(refuse("schema", "unknown stage evidence schema"));
    }
    if document.get("id") != receipt.get("id") || document.get("id").and_then(Value::as_str).is_none() {
        return Err(refuse("job", "the evidence file is for another request"));
    }
    if document.get("toolchain").and_then(Value::as_str).is_none() || document.get("toolchain") != receipt.get("toolchain") {
        return Err(refuse("evidence", "the evidence file names another toolchain than the receipt"));
    }
    let attribution = document.get("attribution").filter(|a| a.get("available") == Some(&Value::Bool(true))).ok_or_else(|| refuse("evidence", "the evidence file holds no available attribution"))?;
    // `truncated` counts the units the producer had to drop (0: complete). Anything else, or a compact twin that disagrees, is not complete.
    let dropped = attribution.get("truncated").and_then(Value::as_u64).ok_or_else(|| refuse("evidence", "the evidence file does not say whether the attribution is complete"))?;
    if dropped != 0 || compact.get("truncated").and_then(Value::as_u64) != Some(0) {
        return Err(refuse("truncated", "the attribution is truncated or its completeness is not stated"));
    }
    let rows = attribution.get("units").and_then(Value::as_array).ok_or_else(|| refuse("evidence", "the evidence file holds no unit rows"))?;
    let (mut packages, mut errors, mut warnings, mut other, mut fresh, mut failed) = (std::collections::BTreeSet::new(), 0u64, 0u64, 0u64, 0u64, 0usize);
    for row in rows {
        let text = |name: &str| row.get(name).and_then(Value::as_str).filter(|v| !v.is_empty());
        let count = |name: &str| row.get(name).and_then(Value::as_u64);
        let (Some(package), Some(_), Some(_), Some(e), Some(w)) = (text("package"), text("target"), text("kind"), count("errors"), count("warnings")) else {
            return Err(refuse("evidence", "a unit row lacks its package, target, kind, errors or warnings"));
        };
        packages.insert(package);
        (errors, warnings) = (errors + e, warnings + w);
        other += count("otherMessages").unwrap_or(0);
        fresh += u64::from(row.get("fresh").and_then(Value::as_bool) == Some(true));
        failed += usize::from(e > 0);
    }
    let derived = [("units", rows.len() as u64), ("packages", packages.len() as u64), ("errors", errors), ("warnings", warnings), ("otherMessages", other), ("freshUnits", fresh)];
    if let Some((name, _)) = derived.iter().find(|(name, value)| compact.get(*name).and_then(Value::as_u64) != Some(*value)) {
        return Err(refuse("evidence", format!("the receipt's compact attribution {name} disagrees with the evidence file's rows")));
    }
    Ok(AttributionDetail { rows: rows.clone(), failed_units: failed })
}

/// GB-11 (BROKER-CONTRACT BR19): the receipt's `profile`, `stage`, `resources` and `environment`. A signed receipt carries them again in the
/// payload's `br19Evidence`, so the signature covers them like the stage and result evidence.
pub const BR19_EVIDENCE_FIELDS: [&str; 4] = ["profile", "stage", "resources", "environment"];

/// The classes a terminal receipt's `failureClass` takes when the job did not succeed (`null` on success): `admission` (refused before any process),
/// `compile` (cargo or rustc exited non-zero in a compiling root), `test` (a test run's failure), `tool` (any other non-zero exit), `cancelled`,
/// `timeout` (a deadline, a stall, a lock-wait or a test run cap) and `broker` (the broker's own failure).
pub const FAILURE_CLASSES: [&str; 7] = ["admission", "compile", "test", "tool", "cancelled", "timeout", "broker"];

/// The `resources` keys BR19 names beside the measured ones (`peakRssBytes`, `samples`, `sampledEveryMs`).
pub const BR19_RESOURCE_FIELDS: [&str; 3] = ["grantedJobs", "memoryReservation", "priority"];

/// BR19: a value is either present or `{"state":"UNKNOWN","reason":<non-empty string>}`; absence and an invented zero are not UNKNOWN.
fn is_unknown(value: &Value) -> bool {
    value
        .as_object()
        .is_some_and(|object| object.len() == 2 && object.get("state").and_then(Value::as_str) == Some("UNKNOWN") && object.get("reason").and_then(Value::as_str).is_some_and(|r| !r.is_empty()))
}

/// GB-11: the shape a consumer requires of the signed BR19 evidence (`verify_receipt_strict` applies it). `profile` is a non-empty string; `stage` is
/// `{name, source}` with non-empty strings; `resources` holds `grantedJobs` (a number or UNKNOWN), `memoryReservation` (bytes or UNKNOWN) and `priority`
/// (a string); `environment` is `{digest, forwarded, dropped}` with a 64-hex digest and arrays of names. The signed payload's `br19Evidence` must
/// have exactly [`BR19_EVIDENCE_FIELDS`] and equal the receipt's copies.
pub fn verify_br19_evidence(receipt: &Value, payload: &Value) -> Result<(), VerifyError> {
    let evidence = payload.get("br19Evidence").and_then(Value::as_object).ok_or_else(|| refuse("evidence", "the signed payload carries no BR19 evidence"))?;
    if let Some(extra) = evidence.keys().find(|name| !BR19_EVIDENCE_FIELDS.contains(&name.as_str())) {
        return Err(refuse("evidence", format!("signed BR19 evidence carries an unknown field {extra}")));
    }
    for name in BR19_EVIDENCE_FIELDS {
        let signed = evidence.get(name).ok_or_else(|| refuse("evidence", format!("signed BR19 evidence lacks {name}")))?;
        if receipt.get(name) != Some(signed) {
            return Err(refuse("evidence", format!("receipt {name} differs from signed BR19 evidence")));
        }
    }
    let bad = |what: &str| refuse("evidence", format!("signed BR19 evidence {what}"));
    if !evidence["profile"].as_str().is_some_and(|p| !p.is_empty()) {
        return Err(bad("profile is not a non-empty string"));
    }
    let stage = &evidence["stage"];
    if !(stage["name"].as_str().is_some_and(|n| !n.is_empty()) && stage["source"].as_str().is_some_and(|n| !n.is_empty())) {
        return Err(bad("stage needs a name and a source"));
    }
    let resources = &evidence["resources"];
    for name in BR19_RESOURCE_FIELDS {
        let value = resources.get(name).ok_or_else(|| bad(&format!("resources lacks {name}")))?;
        let typed = if name == "priority" { value.as_str().is_some_and(|p| !p.is_empty()) } else { value.is_u64() };
        if !typed && !is_unknown(value) {
            return Err(bad(&format!("resources.{name} is neither a value nor UNKNOWN with a reason")));
        }
    }
    let environment = &evidence["environment"];
    let digest_ok = environment["digest"].as_str().is_some_and(|d| d.len() == 64 && d.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)));
    let names_ok = |key: &str| environment[key].as_array().is_some_and(|names| names.iter().all(|n| n.as_str().is_some_and(|n| !n.is_empty())));
    if !(digest_ok && names_ok("forwarded") && names_ok("dropped")) {
        return Err(bad("environment needs a 64-hex digest and forwarded and dropped name lists"));
    }
    Ok(())
}

/// The shape a consumer requires of the signed failure class: `payload.result.failureClass`, when present, is `null` (the job succeeded) or one of
/// [`FAILURE_CLASSES`], and equals the receipt's copy. A receipt from a broker that signs none has none to check.
pub fn verify_failure_class(receipt: &Value, payload: &Value) -> Result<(), VerifyError> {
    let Some(class) = payload.pointer("/result/failureClass") else { return Ok(()) };
    if receipt.get("failureClass") != Some(class) {
        return Err(refuse("evidence", "receipt failureClass differs from the signed result"));
    }
    if !(class.is_null() || class.as_str().is_some_and(|class| FAILURE_CLASSES.contains(&class))) {
        return Err(refuse("evidence", "the signed result's failureClass is neither null nor a failure class"));
    }
    Ok(())
}

/// The post-run checks a receipt's `postChecks.failed` may name.
pub const POST_CHECKS: [&str; 3] = ["freshness", "projection", "toolchainIdentity"];
/// The members of a signed `postChecks`, exactly.
pub const POST_CHECKS_FIELDS: [&str; 6] = ["schema", "ran", "failed", "inputClosure", "inputBoundary", "verified"];
/// What `postChecks.inputClosure` may be: the snapshot re-digest's status, or `not-applicable` for a job with no snapshot.
pub const POST_CHECK_CLOSURE: [&str; 4] = ["verified", "inputs-mutated", "unverified", "not-applicable"];
/// What `postChecks.inputBoundary` may be: the attested post-exit walk's status, or `not-applicable` for a receipt that is not attested.
pub const POST_CHECK_BOUNDARY: [&str; 5] = ["intact", "violated", "unverified", "unrequested", "not-applicable"];

/// `postChecks.verified`: every check ran, none failed, the input closure is `verified` or not applicable, and the input boundary is `intact`,
/// `unrequested` or not applicable. The broker signs this value; [`verify_post_checks`] recomputes it.
pub fn post_checks_verified(ran: bool, none_failed: bool, closure: &str, boundary: &str) -> bool {
    ran && none_failed && matches!(closure, "verified" | "not-applicable") && matches!(boundary, "intact" | "unrequested" | "not-applicable")
}

/// The signed `result.postChecks` (`rustright.post-checks.v1`, BROKER-CONTRACT GB-11): every post-run check behind the job's outcome and one verdict
/// over them, so a consumer can tell a `compile` whose checks all ran and passed (`verified` true) from one they did not cover; a receipt from a
/// broker before 958a91f0 carries none. It must equal the receipt's copy, hold exactly [`POST_CHECKS_FIELDS`] with known values, sign the
/// `verified` that [`post_checks_verified`] gives for them, and a signed `compile` must have run the checks with none failed (a failed check is
/// `broker`). A receipt that signs none, or `null` (written before any check: admission, cancel, timeout), has none to check.
pub fn verify_post_checks(receipt: &Value, payload: &Value) -> Result<(), VerifyError> {
    let Some(checks) = payload.pointer("/result/postChecks").filter(|checks| !checks.is_null()) else { return Ok(()) };
    // `verify_receipt` checks the copy too (coverage); this stands on its own when called alone.
    if receipt.get("postChecks") != Some(checks) {
        return Err(refuse("evidence", "receipt postChecks differs from the signed result"));
    }
    let malformed = || refuse("evidence", "the signed result's postChecks is malformed");
    let object = checks.as_object().ok_or_else(malformed)?;
    if object.len() != POST_CHECKS_FIELDS.len() || POST_CHECKS_FIELDS.iter().any(|name| !object.contains_key(*name)) {
        return Err(malformed());
    }
    if checks.get("schema").and_then(Value::as_str) != Some("rustright.post-checks.v1") {
        return Err(malformed());
    }
    let ran = checks.get("ran").and_then(Value::as_bool).ok_or_else(malformed)?;
    let failed = checks.get("failed").and_then(Value::as_array).ok_or_else(malformed)?;
    if failed.iter().any(|name| !name.as_str().is_some_and(|name| POST_CHECKS.contains(&name))) {
        return Err(malformed());
    }
    let closure = checks.get("inputClosure").and_then(Value::as_str).filter(|value| POST_CHECK_CLOSURE.contains(value)).ok_or_else(malformed)?;
    let boundary = checks.get("inputBoundary").and_then(Value::as_str).filter(|value| POST_CHECK_BOUNDARY.contains(value)).ok_or_else(malformed)?;
    // The signed payload's own `inputBoundary` and this verdict name the same walk.
    if payload.pointer("/inputBoundary/status").and_then(Value::as_str).is_some_and(|signed| signed != boundary) {
        return Err(refuse("evidence", "postChecks.inputBoundary differs from the signed inputBoundary"));
    }
    let verified = checks.get("verified").and_then(Value::as_bool).ok_or_else(malformed)?;
    if verified != post_checks_verified(ran, failed.is_empty(), closure, boundary) {
        return Err(refuse("evidence", "the signed postChecks.verified does not follow from its checks"));
    }
    if payload.pointer("/result/failureClass").and_then(Value::as_str) == Some("compile") && !(ran && failed.is_empty()) {
        return Err(refuse("evidence", "a signed compile failure whose post-run checks did not all run and pass"));
    }
    Ok(())
}

/// The timing phases the receipt's `timingsMs` carries, and so the signed `resultEvidence.timingsMs` (BROKER-CONTRACT section 3).
pub const RESULT_TIMING_FIELDS: [&str; 6] = ["admission", "queue", "bind", "cargo", "afterExitBind", "diagnostics"];

/// GB-10: what a consumer of a compile receipt requires of its signed result evidence, over and above [`verify_receipt`] (which accepts a
/// payload with no `resultEvidence` for receipts that predate it). The signed payload must carry a `resultEvidence` object whose keys are
/// exactly [`RESULT_EVIDENCE_FIELDS`] (a null value is a value; an absent key and an extra key, a retired verdict field included, are not),
/// whose `timingsMs` holds exactly [`RESULT_TIMING_FIELDS`], and the receipt must carry every field with the signed value. It reads the
/// signed object, never only the receipt, so a mismatched unsigned copy or a one-sided drop fails here. `payload` is what `verify_receipt` returned.
pub fn verify_result_evidence(receipt: &Value, payload: &Value) -> Result<(), VerifyError> {
    let evidence = payload.get("resultEvidence").and_then(Value::as_object).ok_or_else(|| refuse("evidence", "the signed payload carries no result evidence"))?;
    if let Some(extra) = evidence.keys().find(|name| !RESULT_EVIDENCE_FIELDS.contains(&name.as_str())) {
        return Err(refuse("evidence", format!("signed result evidence carries an unknown field {extra}")));
    }
    for name in RESULT_EVIDENCE_FIELDS {
        let signed = evidence.get(name).ok_or_else(|| refuse("evidence", format!("signed result evidence lacks {name}")))?;
        if receipt.get(name) != Some(signed) {
            return Err(refuse("evidence", format!("receipt {name} differs from signed result evidence")));
        }
    }
    let timings = evidence["timingsMs"].as_object().ok_or_else(|| refuse("evidence", "signed result evidence timingsMs is not an object"))?;
    if timings.len() != RESULT_TIMING_FIELDS.len() || RESULT_TIMING_FIELDS.iter().any(|name| !timings.get(*name).is_some_and(|v| v.is_null() || v.is_u64())) {
        return Err(refuse("evidence", "signed result evidence timingsMs must hold exactly the contract phases as numbers or null"));
    }
    Ok(())
}

/// Offline verification of historical compile receipts with legacy evidence.
/// Current gate receipts use [`verify_receipt`]; CI owns their admission policy.
pub fn verify_receipt_strict(receipt: &Value, pins: &TrustPins, expected: &Expected) -> Result<Value, VerifyError> {
    let payload = verify_receipt(receipt, pins, expected)?;
    verify_result_evidence(receipt, &payload)?;
    verify_br19_evidence(receipt, &payload)?;
    verify_failure_class(receipt, &payload)?;
    verify_post_checks(receipt, &payload)?;
    Ok(payload)
}

/// The verdict-reuse fields retired with the broker's Class A check: the Class A `verdict` (with its `reusedFrom`)
/// and the `refreshed` live scans. The gate owns both now, so a receipt that carries either is refused.
pub const RETIRED_RESULT_FIELDS: [&str; 2] = ["verdict", "refreshed"];

/// Checks a full evidence file against the `detail` a signed stage field carries: its SHA-256 must be the signed
/// `sha256`. The receipt signs the digest, so a changed file fails here even though the receipt still verifies.
pub fn verify_detail(detail: &Value, bytes: &[u8]) -> Result<(), VerifyError> {
    let signed = detail.get("sha256").and_then(Value::as_str).ok_or_else(|| refuse("malformed", "detail sha256 is missing"))?;
    if sha256_hex(bytes) == signed {
        Ok(())
    } else {
        Err(refuse("detail", "the evidence file is not the one the receipt signed"))
    }
}

/// Receipt fields that the payload's `key` object must repeat verbatim: one the receipt carries and the payload lacks
/// (or the reverse) is as bad as a changed one. A payload without `key` covers none of them.
fn covered(receipt: &Value, payload: &Value, key: &str, fields: &[&str], what: &str) -> Result<(), VerifyError> {
    match payload.get(key) {
        Some(evidence) => {
            for name in fields {
                if receipt.get(*name) != evidence.get(*name) {
                    return Err(refuse("evidence", format!("receipt {name} differs from signed {what}")));
                }
            }
        }
        None => {
            if let Some(name) = fields.iter().find(|name| receipt.get(**name).is_some()) {
                return Err(refuse("evidence", format!("receipt {name} is not covered by signed {what}")));
            }
        }
    }
    Ok(())
}

/// SHA-256 of the canonical request core.
pub fn request_digest(core: &Value) -> String {
    sha256_hex(canonical_json(core).as_bytes())
}

/// The exact bytes the broker signs for a payload.
pub fn signed_bytes(payload: &Value) -> Vec<u8> {
    let mut bytes = format!("{PROVENANCE_DOMAIN}\n").into_bytes();
    bytes.extend_from_slice(canonical_json(payload).as_bytes());
    bytes
}
