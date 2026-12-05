//! The broker's attestation key and the signed provenance envelope (`docs/contracts/attested-runs.md`).
//!
//! Trusted local-key provenance: the key file is readable only by the user the broker runs as, which is
//! also the user jobs run as. It protects receipts against substitution, replay and tampering by anything
//! that cannot read that file; it is not a boundary against a hostile job.

use p256::ecdsa::signature::Signer;
use p256::ecdsa::{Signature, SigningKey};
use rustright_core::{RkError, RkResult};
use rustright_protocol::attestation::{publication_signed_bytes, sha256_hex, signed_bytes, PROVENANCE_SCHEMA, PUBLICATION_SCHEMA};
use serde_json::{json, Value};
use std::path::{Path, PathBuf};

/// `<control root>/attestation/key.json`.
pub fn key_path(control_root: &Path) -> PathBuf {
    control_root.join("attestation").join("key.json")
}

/// A loaded key.
pub struct AttestationKey {
    signing: SigningKey,
    pub key_id: String,
    pub public_key: String,
}

impl std::fmt::Debug for AttestationKey {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("AttestationKey").field("key_id", &self.key_id).finish_non_exhaustive()
    }
}

fn public_hex(signing: &SigningKey) -> String {
    hex::encode(signing.verifying_key().to_sec1_point(false).as_bytes())
}

impl AttestationKey {
    fn from_secret(secret: &[u8]) -> RkResult<Self> {
        let signing = SigningKey::from_slice(secret).map_err(|_| RkError::new("attestation key: the secret is not a P-256 scalar"))?;
        let public_key = public_hex(&signing);
        let key_id = sha256_hex(&hex::decode(&public_key).unwrap_or_default());
        Ok(Self { signing, key_id, public_key })
    }

    /// Reads the key. `Ok(None)` when there is none: attestation is then unavailable.
    pub fn load(control_root: &Path) -> RkResult<Option<Self>> {
        let path = key_path(control_root);
        let text = match std::fs::read_to_string(&path) {
            Ok(text) => text,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(error) => return Err(RkError::new(format!("attestation key {}: {error}", path.display()))),
        };
        let record: Value = serde_json::from_str(&text).map_err(|e| RkError::new(format!("attestation key {}: {e}", path.display())))?;
        let secret = record.get("secretKey").and_then(Value::as_str).ok_or_else(|| RkError::new("attestation key: secretKey is missing"))?;
        let key = Self::from_secret(&hex::decode(secret).map_err(|_| RkError::new("attestation key: secretKey is not hex"))?)?;
        if record.get("keyId").and_then(Value::as_str) != Some(key.key_id.as_str()) {
            return Err(RkError::new("attestation key: keyId does not match the key"));
        }
        Ok(Some(key))
    }

    /// Generates a key and writes it, refusing to overwrite one. Returns the enrollment record (no secret).
    pub fn generate(control_root: &Path, created_at: &str) -> RkResult<Value> {
        let path = key_path(control_root);
        if path.exists() {
            return Err(RkError::new(format!("{} already exists; move it aside to rotate", path.display())));
        }
        let mut secret = [0u8; 32];
        let key = loop {
            getrandom::getrandom(&mut secret).map_err(|e| RkError::new(format!("attestation key: no OS randomness: {e}")))?;
            if let Ok(key) = Self::from_secret(&secret) {
                break key;
            }
        };
        let record = json!({
            "keyId": key.key_id,
            "publicKey": key.public_key,
            "secretKey": hex::encode(secret),
            "createdAt": created_at,
        });
        let parent = path.parent().unwrap_or(control_root);
        std::fs::create_dir_all(parent).map_err(|e| RkError::new(format!("{}: {e}", parent.display())))?;
        write_private(&path, serde_json::to_string_pretty(&record).unwrap_or_default().as_bytes())?;
        Ok(json!({ "keyId": key.key_id, "publicKey": key.public_key, "path": path.to_string_lossy(), "createdAt": created_at }))
    }

    /// Signs a payload into the envelope a receipt carries.
    pub fn envelope(&self, payload: Value) -> Value {
        let signature: Signature = self.signing.sign(&signed_bytes(&payload));
        json!({
            "schema": PROVENANCE_SCHEMA,
            "payload": payload,
            "signature": { "alg": "ES256", "keyId": self.key_id, "value": hex::encode(signature.to_bytes()) },
        })
    }

    /// Signs a publication claim (`rustright_protocol::attestation::publication_payload`) into the object a receipt carries as `publication`,
    /// under the claim's own domain line.
    pub fn publication(&self, claim: Value) -> Value {
        let signature: Signature = self.signing.sign(&publication_signed_bytes(&claim));
        json!({
            "schema": PUBLICATION_SCHEMA,
            "payload": claim,
            "signature": { "alg": "ES256", "keyId": self.key_id, "value": hex::encode(signature.to_bytes()) },
        })
    }
}

/// Publishes the key file (GB-41): created owner-only in the creating call, durably, and never over an existing key (`rustright_core::fs`,
/// `publish_new_private`: Unix mode 0600 no-follow, Windows a DACL granting only the token's user applied by `CreateFileW`; no `icacls`, no
/// visible console, no window in which the secret sits in a file other accounts can read). A concurrent creator that loses the race gets
/// "already exists" and the winner's key stays whole; the result is checked from its own metadata.
fn write_private(path: &Path, bytes: &[u8]) -> RkResult<()> {
    rustright_core::fs::publish_new_private(path, bytes).map_err(|e| {
        if e.kind() == std::io::ErrorKind::AlreadyExists {
            RkError::new(format!("{} already exists; move it aside to rotate", path.display()))
        } else {
            RkError::new(format!("attestation key {}: {e}", path.display()))
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use rustright_protocol::attestation::{verify_publication_claim, TrustPins};

    #[test]
    fn a_publication_claim_is_signed_under_its_own_domain_with_the_host_key() {
        let key = AttestationKey::from_secret(&[7u8; 32]).expect("key");
        let pins = TrustPins { public_key: key.public_key.clone(), key_id: key.key_id.clone(), host: "h".to_owned(), broker_digest: "a".repeat(64) };
        let claim = json!({"schema": PUBLICATION_SCHEMA, "keyId": key.key_id, "host": "h", "broker": {"brokerDigest": "a".repeat(64), "version": "v"}, "jobId": "job"});
        let receipt = json!({"id": "job", "publication": key.publication(claim.clone())});
        assert_eq!(verify_publication_claim(&receipt, &pins).expect("verifies"), claim);
        // The same key's full-envelope signature over the same payload is not a claim signature.
        let mut swapped = receipt.clone();
        swapped["publication"]["signature"] = key.envelope(claim)["signature"].clone();
        assert_eq!(verify_publication_claim(&swapped, &pins).unwrap_err().code, "signature");
    }
}
