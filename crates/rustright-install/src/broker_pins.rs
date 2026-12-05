//! The gate's record of the broker it trusts on this host: `<managed data root>/pins/broker-<platform>.json`, schema `rightkit.broker-pins/1`.
//!
//! This is a reimplementation of `enrollBrokerPins` and `readEnrolledPins` in the installed `@rightkit/release` package (`broker-pins.mjs`, 0.6.44 and
//! earlier back to 0.6.14 read the same), so that rotating the pin after a cutover needs neither Node nor that package. The record it writes is
//! the same bytes the gate's own function writes for the same input: the keys in the order `schema, platform, host, keyId, publicKey, brokerDigest,
//! enrolledAt`, then `rotatedFrom {keyId, brokerDigest}` when a record is replaced, two-space indented, one trailing newline. The order is written by hand
//! (the workspace's `serde_json` sorts object keys). The checks are the gate's: the key must be an uncompressed SEC1 P-256 point in lowercase hex whose
//! sha256 is the key id, the digest a lowercase sha256, and an existing record must be a regular file in a real directory that group and others cannot write.

use crate::fsutil::sha256_hex;
use crate::tooling::{head, js_text};
use rustright_core::iso8601_utc_millis;
use serde_json::Value;
use std::fs;
use std::path::{Path, PathBuf};

pub const PINS_SCHEMA: &str = "rightkit.broker-pins/1";
const PINS_DIR: &str = "pins";
const PLATFORMS: &[&str] = &["darwin", "win32", "linux"];

/// What a pin record names about the broker.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Pins {
    pub host: String,
    pub key_id: String,
    pub public_key: String,
    pub broker_digest: String,
}

/// One enrollment: the values come from the caller (the install readback), never from the broker or the environment.
pub struct EnrollRequest<'a> {
    pub data_root: &'a Path,
    pub platform: &'a str,
    pub host: Option<&'a str>,
    pub key_id: Option<&'a str>,
    pub public_key: Option<&'a str>,
    pub broker_digest: Option<&'a str>,
    /// Replace a record that exists (the gate's `rotate: true`); without it an existing record is refused.
    pub rotate: bool,
    pub now_ms: u64,
}

/// A record written.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Enrolled {
    pub file: PathBuf,
    /// The text that was written.
    pub text: String,
    /// Whether a record was there to replace (and is named in `rotatedFrom`).
    pub rotated: bool,
}

/// The pin record of one platform: `<data root>/pins/broker-<platform>.json`.
pub fn pins_file(data_root: &Path, platform: &str) -> Result<PathBuf, String> {
    if !data_root.is_absolute() {
        return Err("the managed data root must be an absolute path".to_owned());
    }
    if !PLATFORMS.contains(&platform) {
        return Err(format!("{platform} is not a broker host ({} only)", PLATFORMS.join(", ")));
    }
    Ok(data_root.join(PINS_DIR).join(format!("broker-{platform}.json")))
}

fn lowercase_hex(text: &str) -> bool {
    !text.is_empty() && text.len() % 2 == 0 && text.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f'))
}

fn invalid<T>(label: &str, why: &str) -> Result<T, String> {
    Err(format!("{label}: {why}"))
}

/// The four values, or the first thing wrong with them. The checks and their order are the gate's `validatePins`.
pub fn validate_pins(host: Option<&str>, key_id: Option<&str>, public_key: Option<&str>, broker_digest: Option<&str>, label: &str) -> Result<Pins, String> {
    let Some(host) = host.filter(|host| !host.trim().is_empty()) else {
        return invalid(label, "host is missing");
    };
    let Some(public_key) = public_key.filter(|key| lowercase_hex(key) && key.len() == 130 && key.starts_with("04")) else {
        return invalid(label, "publicKey is not an uncompressed SEC1 P-256 point in lowercase hex");
    };
    let hashes_to_key_id = |id: &str| hex::decode(public_key).is_ok_and(|bytes| sha256_hex(&bytes) == id);
    let Some(key_id) = key_id.filter(|id| hashes_to_key_id(id)) else {
        return invalid(label, "keyId is not the sha256 of the public key");
    };
    let Some(broker_digest) = broker_digest.filter(|digest| digest.len() == 64 && lowercase_hex(digest)) else {
        return invalid(label, "brokerDigest is not a sha256 in lowercase hex");
    };
    Ok(Pins { host: host.to_owned(), key_id: key_id.to_owned(), public_key: public_key.to_owned(), broker_digest: broker_digest.to_owned() })
}

fn text_of<'a>(record: &'a Value, name: &str) -> Option<&'a str> {
    record.get(name).and_then(Value::as_str)
}

/// The enrolled record of `platform`, or `None` when there is none. A link, a non-file, another platform's record, one group or others can write, or a
/// malformed one is an error, never `None`.
pub fn read_enrolled(data_root: &Path, platform: &str) -> Result<Option<Pins>, String> {
    let file = pins_file(data_root, platform)?;
    let meta = match fs::symlink_metadata(&file) {
        Ok(meta) => meta,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(format!("cannot read {}: {error}", file.display())),
    };
    if meta.file_type().is_symlink() || !meta.is_file() {
        return Err(format!("{} is not a regular file", file.display()));
    }
    let dir = file.parent().unwrap_or(data_root);
    let dir_meta = fs::symlink_metadata(dir).map_err(|error| format!("cannot read {}: {error}", dir.display()))?;
    if dir_meta.file_type().is_symlink() || !dir_meta.is_dir() {
        return Err(format!("{} is not a real directory", dir.display()));
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        if meta.mode() & 0o022 != 0 || dir_meta.mode() & 0o022 != 0 {
            return Err(format!("{} or its directory is writable by group or others", file.display()));
        }
    }
    let text = fs::read_to_string(&file).map_err(|error| format!("cannot read {}: {error}", file.display()))?;
    let record: Value = serde_json::from_str(&text).map_err(|error| format!("{} is not JSON ({error})", file.display()))?;
    if text_of(&record, "schema") != Some(PINS_SCHEMA) {
        return Err(format!("{} is not a {PINS_SCHEMA} record", file.display()));
    }
    if text_of(&record, "platform") != Some(platform) {
        return Err(format!("{} is the record of {}, not {platform}", file.display(), js_text(record.get("platform"))));
    }
    let label = file.display().to_string();
    validate_pins(text_of(&record, "host"), text_of(&record, "keyId"), text_of(&record, "publicKey"), text_of(&record, "brokerDigest"), &label).map(Some)
}

fn json_string(text: &str) -> String {
    serde_json::to_string(text).unwrap_or_else(|_| "\"\"".to_owned())
}

/// The record text, as `JSON.stringify(record, null, 2)` plus a newline would print the gate's record object.
fn record_text(platform: &str, pins: &Pins, enrolled_at: &str, rotated_from: Option<&Pins>) -> String {
    let mut text = String::from("{\n");
    text.push_str(&format!("  \"schema\": {},\n", json_string(PINS_SCHEMA)));
    text.push_str(&format!("  \"platform\": {},\n", json_string(platform)));
    text.push_str(&format!("  \"host\": {},\n", json_string(&pins.host)));
    text.push_str(&format!("  \"keyId\": {},\n", json_string(&pins.key_id)));
    text.push_str(&format!("  \"publicKey\": {},\n", json_string(&pins.public_key)));
    text.push_str(&format!("  \"brokerDigest\": {},\n", json_string(&pins.broker_digest)));
    match rotated_from {
        Some(prior) => {
            text.push_str(&format!("  \"enrolledAt\": {},\n", json_string(enrolled_at)));
            text.push_str("  \"rotatedFrom\": {\n");
            text.push_str(&format!("    \"keyId\": {},\n", json_string(&prior.key_id)));
            text.push_str(&format!("    \"brokerDigest\": {}\n", json_string(&prior.broker_digest)));
            text.push_str("  }\n");
        }
        None => text.push_str(&format!("  \"enrolledAt\": {}\n", json_string(enrolled_at))),
    }
    text.push_str("}\n");
    text
}

fn create_private_dir(dir: &Path) -> Result<(), String> {
    let mut builder = fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        builder.mode(0o700);
    }
    builder.create(dir).map_err(|error| format!("cannot create {}: {error}", dir.display()))
}

/// The explicit enroll operation (`enrollBrokerPins`). An existing record is replaced only with `rotate`; one that cannot be read is replaced then too
/// (and has no `rotatedFrom`), as the gate does.
pub fn enroll_broker_pins(request: &EnrollRequest<'_>) -> Result<Enrolled, String> {
    let pins = validate_pins(request.host, request.key_id, request.public_key, request.broker_digest, "the enrollment")?;
    let file = pins_file(request.data_root, request.platform)?;
    let dir = file.parent().unwrap_or(request.data_root);
    create_private_dir(dir)?;
    let dir_meta = fs::symlink_metadata(dir).map_err(|error| format!("cannot read {}: {error}", dir.display()))?;
    if dir_meta.file_type().is_symlink() || !dir_meta.is_dir() {
        return Err(format!("{} is not a real directory", dir.display()));
    }
    let existing = match read_enrolled(request.data_root, request.platform) {
        Ok(existing) => existing,
        Err(_) if request.rotate => None,
        Err(error) => return Err(error),
    };
    if let (Some(existing), false) = (&existing, request.rotate) {
        return Err(format!("{} already enrolls key {}; replacing it is a rotation (pass rotate: true)", file.display(), head(&existing.key_id, 12)));
    }
    let text = record_text(request.platform, &pins, &iso8601_utc_millis(request.now_ms), existing.as_ref());
    rustright_core::fs::atomic_write_private(&file, text.as_bytes()).map_err(|error| format!("cannot write {}: {error}", file.display()))?;
    Ok(Enrolled { file, text, rotated: existing.is_some() })
}

#[cfg(test)]
mod tests {
    use super::*;

    /// A well-formed key pair of values: the key is `04` and 64 bytes, the id its sha256.
    fn key(fill: &str) -> (String, String) {
        let public = format!("04{}", fill.repeat(64));
        let id = sha256_hex(&hex::decode(&public).expect("hex"));
        (id, public)
    }

    fn request<'a>(root: &'a Path, id: &'a str, public: &'a str, digest: &'a str, rotate: bool) -> EnrollRequest<'a> {
        EnrollRequest { data_root: root, platform: "darwin", host: Some("studio"), key_id: Some(id), public_key: Some(public), broker_digest: Some(digest), rotate, now_ms: 1_762_000_000_123 }
    }

    #[test]
    fn a_first_enrollment_writes_the_record_in_the_gates_key_order() {
        let root = tempfile::tempdir().expect("tempdir");
        let (id, public) = key("ab");
        let digest = "c".repeat(64);
        let enrolled = enroll_broker_pins(&request(root.path(), &id, &public, &digest, true)).expect("enroll");
        assert!(!enrolled.rotated);
        let expected = format!(
            "{{\n  \"schema\": \"rightkit.broker-pins/1\",\n  \"platform\": \"darwin\",\n  \"host\": \"studio\",\n  \"keyId\": \"{id}\",\n  \"publicKey\": \"{public}\",\n  \"brokerDigest\": \"{digest}\",\n  \"enrolledAt\": \"2025-11-01T12:26:40.123Z\"\n}}\n"
        );
        assert_eq!(fs::read_to_string(&enrolled.file).expect("read"), expected);
        assert_eq!(enrolled.file, root.path().join("pins").join("broker-darwin.json"));
        assert_eq!(read_enrolled(root.path(), "darwin").expect("readable").expect("enrolled").broker_digest, digest);
    }

    #[test]
    fn a_rotation_names_the_record_it_replaced_after_the_enrollment_time() {
        let root = tempfile::tempdir().expect("tempdir");
        let (id, public) = key("ab");
        let first = "1".repeat(64);
        let second = "2".repeat(64);
        enroll_broker_pins(&request(root.path(), &id, &public, &first, false)).expect("first enrollment");
        let rotated = enroll_broker_pins(&request(root.path(), &id, &public, &second, true)).expect("rotation");
        assert!(rotated.rotated);
        let expected_tail = format!("  \"enrolledAt\": \"2025-11-01T12:26:40.123Z\",\n  \"rotatedFrom\": {{\n    \"keyId\": \"{id}\",\n    \"brokerDigest\": \"{first}\"\n  }}\n}}\n");
        assert!(rotated.text.ends_with(&expected_tail), "{}", rotated.text);
        assert!(rotated.text.contains(&format!("\"brokerDigest\": \"{second}\"")));
    }

    #[test]
    fn a_second_enrollment_without_rotate_is_refused_and_leaves_the_record() {
        let root = tempfile::tempdir().expect("tempdir");
        let (id, public) = key("ab");
        let first = "1".repeat(64);
        let enrolled = enroll_broker_pins(&request(root.path(), &id, &public, &first, false)).expect("first enrollment");
        let error = enroll_broker_pins(&request(root.path(), &id, &public, &"2".repeat(64), false)).expect_err("a replacement needs rotate");
        assert!(error.contains("replacing it is a rotation"), "{error}");
        assert_eq!(fs::read_to_string(&enrolled.file).expect("read"), enrolled.text);
    }

    #[test]
    fn a_record_that_cannot_be_read_is_replaced_on_rotation_without_a_rotated_from() {
        let root = tempfile::tempdir().expect("tempdir");
        let (id, public) = key("ab");
        let pins = root.path().join("pins");
        fs::create_dir_all(&pins).expect("pins dir");
        fs::write(pins.join("broker-darwin.json"), "not json").expect("write");
        let digest = "3".repeat(64);
        let error = enroll_broker_pins(&request(root.path(), &id, &public, &digest, false)).expect_err("unreadable without rotate");
        assert!(error.contains("is not JSON") || error.contains("writable by group or others"), "{error}");
        let rotated = enroll_broker_pins(&request(root.path(), &id, &public, &digest, true)).expect("rotation replaces it");
        assert!(!rotated.rotated && !rotated.text.contains("rotatedFrom"), "{}", rotated.text);
    }

    #[test]
    fn each_value_is_checked_the_way_the_gate_checks_it() {
        fn check(host: Option<&str>, key_id: Option<&str>, public_key: Option<&str>, broker_digest: Option<&str>) -> Result<Pins, String> {
            validate_pins(host, key_id, public_key, broker_digest, "the enrollment")
        }
        let (id, public) = key("ab");
        let digest = "d".repeat(64);
        let (id, public, digest) = (id.as_str(), public.as_str(), digest.as_str());
        assert!(check(Some("studio"), Some(id), Some(public), Some(digest)).is_ok());
        assert_eq!(check(None, Some(id), Some(public), Some(digest)).expect_err("host"), "the enrollment: host is missing");
        assert_eq!(check(Some("  "), Some(id), Some(public), Some(digest)).expect_err("blank host"), "the enrollment: host is missing");
        let uppercase = public.to_uppercase();
        assert!(check(Some("studio"), Some(id), Some(uppercase.as_str()), Some(digest)).expect_err("uppercase key").contains("publicKey"));
        let compressed = format!("02{}", "ab".repeat(64));
        assert!(check(Some("studio"), Some(id), Some(compressed.as_str()), Some(digest)).expect_err("compressed key").contains("publicKey"));
        let wrong_id = "0".repeat(64);
        assert!(check(Some("studio"), Some(wrong_id.as_str()), Some(public), Some(digest)).expect_err("key id").contains("keyId is not the sha256"));
        assert!(check(Some("studio"), Some(id), Some(public), Some("abc")).expect_err("digest").contains("brokerDigest"));
        assert!(check(Some("studio"), Some(id), Some(public), None).expect_err("no digest").contains("brokerDigest"));
    }

    #[test]
    fn a_relative_data_root_and_an_unknown_platform_are_refused() {
        assert_eq!(pins_file(Path::new("relative"), "darwin").expect_err("relative"), "the managed data root must be an absolute path");
        let root = tempfile::tempdir().expect("tempdir");
        assert!(pins_file(root.path(), "freebsd").expect_err("platform").contains("is not a broker host"));
    }

    #[cfg(unix)]
    #[test]
    fn a_record_group_or_others_can_write_is_refused() {
        use std::os::unix::fs::PermissionsExt;
        let root = tempfile::tempdir().expect("tempdir");
        let (id, public) = key("ab");
        let enrolled = enroll_broker_pins(&request(root.path(), &id, &public, &"4".repeat(64), false)).expect("enroll");
        fs::set_permissions(&enrolled.file, fs::Permissions::from_mode(0o666)).expect("loosen");
        let error = read_enrolled(root.path(), "darwin").expect_err("writable by others");
        assert!(error.contains("writable by group or others"), "{error}");
    }
}
