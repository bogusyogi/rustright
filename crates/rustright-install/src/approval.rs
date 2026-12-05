//! Activation approval (architecture section 12.9): runtime cutover refuses to activate
//! without an approval record for the exact commit. The record lives at
//! `<control root>/approval.json`:
//!
//! ```json
//! { "commit": "<40-64 lowercase hex>", "approvedBy": "<name>", "approvedAt": "<ISO-8601 UTC>" }
//! ```
//!
//! No Node counterpart exists: section 12.9 lists this gate as proposed. Writing the
//! record is an explicit operator action (`rustright-install approve`), never part of
//! activation itself.

use crate::fsutil::{is_hex_digest, write_atomic};
use rustright_config::Platform;
use rustright_core::{ErrorCode, RkError, RkResult};
use rustright_service::time::parse_iso8601_utc_millis;
use serde::{Deserialize, Serialize};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

/// File name of the approval record inside the control root.
pub const APPROVAL_FILE: &str = "approval.json";

/// Refusal code for an activation without a matching approval.
pub const ACTIVATION_NOT_APPROVED: ErrorCode = ErrorCode::new("RK_ACTIVATION_NOT_APPROVED");

/// One approval: who approved which exact commit and which exact binaries, and when.
/// Cutover refuses if the binaries it activates do not carry these digests.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ApprovalRecord {
    pub commit: String,
    pub approved_by: String,
    pub approved_at: String,
    pub broker_sha256: String,
    pub client_sha256: String,
    /// The approved watchdog digest. Absent: no watchdog was approved, so a cutover that ships one is refused.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub watchdog_sha256: Option<String>,
}

/// Path of the approval record under `control_root`.
pub fn approval_path(control_root: &Path) -> PathBuf {
    control_root.join(APPROVAL_FILE)
}

/// A commit is a full Git object id: 40 lowercase hex (SHA-1) or 64 (SHA-256).
pub fn validate_commit(commit: &str) -> RkResult<()> {
    if is_hex_digest(commit, 40, 64) && !commit.bytes().any(|byte| byte.is_ascii_uppercase()) {
        Ok(())
    } else {
        Err(RkError::new("commit must be a full lowercase Git object id (40 or 64 hex characters)"))
    }
}

/// Validates every field of a record before it is written or trusted.
pub fn validate_record(record: &ApprovalRecord) -> RkResult<()> {
    validate_commit(&record.commit)?;
    if record.approved_by.trim().is_empty() {
        return Err(RkError::new("approval record approvedBy must be a non-empty name"));
    }
    if parse_iso8601_utc_millis(&record.approved_at).is_none() {
        return Err(RkError::new("approval record approvedAt must be an ISO-8601 UTC timestamp"));
    }
    for (name, digest) in [("brokerSha256", &record.broker_sha256), ("clientSha256", &record.client_sha256)] {
        if !is_hex_digest(digest, 64, 64) {
            return Err(RkError::new(format!("approval record {name} must be a 64-character SHA-256 digest")));
        }
    }
    if record.watchdog_sha256.as_deref().is_some_and(|digest| !is_hex_digest(digest, 64, 64)) {
        return Err(RkError::new("approval record watchdogSha256 must be a 64-character SHA-256 digest"));
    }
    Ok(())
}

/// Refuses unless the approved binaries are exactly the ones being activated. Node has no
/// counterpart: section 12.9 binds approval to the binaries, and this is that binding. The watchdog is approved
/// or absent on both sides: a watchdog the approval does not name, or one it names that is not being installed, refuses.
pub fn require_approved_binaries(record: &ApprovalRecord, broker_sha256: &str, client_sha256: &str, watchdog_sha256: Option<&str>) -> RkResult<()> {
    let watchdog_matches = match (record.watchdog_sha256.as_deref(), watchdog_sha256) {
        (None, None) => true,
        (Some(approved), Some(given)) => approved.eq_ignore_ascii_case(given),
        _ => false,
    };
    if !record.broker_sha256.eq_ignore_ascii_case(broker_sha256) || !record.client_sha256.eq_ignore_ascii_case(client_sha256) || !watchdog_matches {
        return Err(RkError::new("activation refused: the binaries' digests differ from the approved digests; re-stage and re-approve"));
    }
    Ok(())
}

/// Reads the approval record. `Ok(None)` when no record exists; an unreadable or
/// malformed record is an error, never silently treated as absent.
pub fn read_approval(control_root: &Path) -> RkResult<Option<ApprovalRecord>> {
    let path = approval_path(control_root);
    let text = match fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(RkError::new(format!("cannot read approval record {}: {error}", path.display()))),
    };
    let record: ApprovalRecord = serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("approval record is invalid: {error}")))?;
    validate_record(&record)?;
    Ok(Some(record))
}

/// Activation gate: succeeds only when the record names exactly `commit`.
pub fn check_approval(control_root: &Path, commit: &str) -> RkResult<ApprovalRecord> {
    validate_commit(commit)?;
    let path = approval_path(control_root);
    match read_approval(control_root)? {
        None => Err(RkError::coded(ACTIVATION_NOT_APPROVED, format!("activation refused: no approval record at {} for commit {commit} (architecture section 12.9)", path.display()))),
        Some(record) if record.commit != commit => Err(RkError::coded(ACTIVATION_NOT_APPROVED, format!("activation refused: approval record is for commit {}, not {commit}", record.commit))),
        Some(record) => Ok(record),
    }
}

/// Writes the approval record atomically with owner-only permissions.
pub fn write_approval(control_root: &Path, record: &ApprovalRecord, platform: Platform) -> RkResult<()> {
    validate_record(record)?;
    let mut bytes = serde_json::to_vec_pretty(record).map_err(|error| RkError::new(error.to_string()))?;
    bytes.push(b'\n');
    write_atomic(&approval_path(control_root), &bytes, 0o600, platform)
}
