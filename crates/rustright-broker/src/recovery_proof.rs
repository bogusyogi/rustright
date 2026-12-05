//! Strict parsing of the reviewed RightKit process-only proof. This evidence
//! does not establish broker quiescence, grant expiry, or permission to sign.
use serde::Deserialize;
use sha2::{Digest, Sha256};

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct Proof {
    schema: String,
    owner_file: String,
    data_root: String,
    owner_sha256: String,
    owner_handle: String,
    snapshot: serde_json::Value,
    host: String,
    proofs: Vec<String>,
    proved_at: String,
    probe: ProbeIdentity,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct ProbeIdentity {
    package: String,
    version: String,
    module_sha256: String,
}

/// Independent expectations derived from the pinned owner, canonical paths and
/// reviewed closure; none may be supplied by the probe itself.
pub struct Expected<'a> {
    pub owner_file: &'a str,
    pub data_root: &'a str,
    pub owner_bytes: &'a [u8],
    pub package_version: &'a str,
    pub module_sha256: &'a str,
}

/// Returns the digest of the original stdout bytes, after binding all fields.
pub fn verify(stdout: &[u8], expected: &Expected<'_>) -> Result<String, String> {
    if !stdout.ends_with(b"\n") {
        return Err("process proof lacks trailing newline".into());
    }
    let proof: Proof = serde_json::from_slice(stdout).map_err(|e| format!("invalid process proof: {e}"))?;
    let owner_text = std::str::from_utf8(expected.owner_bytes).map_err(|_| "owner is not UTF-8")?;
    let owner: serde_json::Value = serde_json::from_str(owner_text).map_err(|e| format!("invalid owner: {e}"))?;
    let owner_hash = hex::encode(Sha256::digest(expected.owner_bytes));
    let valid_hash = |value: &str| value.len() == 64 && value.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b));
    if proof.schema != "rightkit.owner-process-proof/1"
        || proof.owner_file != expected.owner_file
        || proof.data_root != expected.data_root
        || proof.owner_sha256 != owner_hash
        || owner.get("schema").and_then(serde_json::Value::as_str) != Some("rightkit.build-ownership/1")
        || owner.get("handle").and_then(serde_json::Value::as_str) != Some(proof.owner_handle.as_str())
        || owner.get("host").and_then(serde_json::Value::as_str) != Some(proof.host.as_str())
        || owner.get("snapshot").unwrap_or(&serde_json::Value::Null) != &proof.snapshot
        || !(proof.snapshot.is_string() || proof.snapshot.is_null())
        || proof.probe.package != "@rightkit/release"
        || proof.probe.version != expected.package_version
        || proof.probe.module_sha256 != expected.module_sha256
        || !valid_hash(&proof.probe.module_sha256)
        || proof.proofs.len() < 2
        || proof.proved_at.len() != 24
        || !proof.proved_at.ends_with('Z')
    {
        return Err("process proof does not match pinned owner or closure".into());
    }
    Ok(hex::encode(Sha256::digest(stdout)))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    #[test]
    fn binds_exact_owner_and_rejects_unknown_fields() {
        let owner = br#"{"schema":"rightkit.build-ownership/1","handle":"h","host":"host","snapshot":"/snapshot"}"#;
        let module = "a".repeat(64);
        let expected = Expected { owner_file: "/root/owner.json", data_root: "/root", owner_bytes: owner, package_version: "1", module_sha256: &module };
        let mut proof = json!({"schema":"rightkit.owner-process-proof/1","ownerFile":"/root/owner.json","dataRoot":"/root","ownerSha256":hex::encode(Sha256::digest(owner)),"ownerHandle":"h","snapshot":"/snapshot","host":"host","proofs":["owner gone","broker work NOT judged: a process-only proof (rightkit#1511) says nothing about broker leases"],"provedAt":"2026-11-05T05:09:42.893Z","probe":{"package":"@rightkit/release","version":"1","moduleSha256":module}});
        let encode = |p: &serde_json::Value| format!("{p}\n").into_bytes();
        assert!(verify(&encode(&proof), &expected).is_ok());
        proof["unexpected"] = json!(true);
        assert!(verify(&encode(&proof), &expected).is_err());
        proof.as_object_mut().unwrap().remove("unexpected");
        proof["ownerHandle"] = json!("other");
        assert!(verify(&encode(&proof), &expected).is_err());
    }
}
