//! `handover.json`: what the old broker of a handover leaves for the new one (BROKER-CONTRACT interface item 22).
//!
//! It sits beside the cutover drain fence (`<control root>/rightkit-build-control/state/handover.json`) and is written by the old broker, atomically
//! and owner-only, after it has judged its running jobs and before it closes its listener and releases the broker singleton. It holds:
//!
//! * the old broker's process identity, which is how the new broker tells a live old broker (its finishing jobs are left alone) from a dead one
//!   (their records are read as after a crash);
//! * the ids it moved (stopped, still journaled, re-run by the new broker) and the ids it finishes itself;
//! * the compile tokens it still uses, which the new broker holds back from its own pool until they come back (item 21's 80% across both brokers);
//! * where to clean up once it exits: its service entry and the `runtime.previous` it ran from. The new broker removes both.
//!
//! The old broker rewrites it as its tokens come back and as its jobs end, so a reader always has a recent figure. It is removed by whoever finishes
//! the clean-up (the new broker) or by the old broker when `RESUME` takes the handover back.

use rustright_core::{ProcessIdentity, RkError, RkResult};
use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};

/// File name beside the drain fence.
pub const HANDOVER_FILE: &str = "handover.json";
/// Schema string of the file.
pub const HANDOVER_SCHEMA: &str = "rustright.broker-handover.v1";

/// What one broker still uses of the host's compile-token pool (item 21).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct HandoverTokens {
    /// The old broker's pool size.
    pub size: u32,
    /// Tokens its running jobs use right now: its pool minus what the throttle withholds and what it has taken back from its own pool.
    pub in_use: u32,
}

/// What the new broker removes once the old one has exited.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Retire {
    /// The old broker's service entry (launchd label, scheduled task name).
    pub entry: String,
    /// The entry's definition file (the launchd plist), when it has one.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub entry_definition: Option<String>,
    /// The directory the old broker runs from, renamed to `runtime.previous` while it runs. Removed once the old broker has exited.
    pub previous_runtime: String,
}

/// The compiler-cache gateway the old broker hands over (interface item 22, "the compiler cache is handed over"). The new broker adopts this process, on
/// this endpoint and epoch, instead of reconciling it away, so the old broker's finishing jobs and its own jobs share one live cache.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct GatewayHandover {
    /// Where clients reach the gateway (`127.0.0.1:<port>` or a Unix socket path). The new broker adopts only a gateway on the endpoint it is configured for.
    pub endpoint: String,
    /// The gateway's epoch, kept so the cache attribution of jobs that began on the old broker still names the generation they ran against.
    pub epoch: String,
    /// The gateway process, as the old broker recorded it (`global/gateway.json`). The new broker takes ownership of exactly this tree, and only while
    /// its identity (pid and start time) still matches.
    pub tree: rustright_process::PersistedTree,
    /// The gateway's pid and the pid the old broker owned it by (equal today).
    pub gateway_pid: u32,
    pub owner_pid: u32,
    /// The lease the old broker held: when it last proved the gateway healthy, and how long that lasts. The old broker renews nothing after `HANDOVER`; the
    /// new broker takes a fresh one.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lease_sampled_at_ms: Option<u64>,
    pub lease_ms: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub storage: Option<serde_json::Value>,
}

/// The file's content.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Handover {
    pub schema: String,
    /// The old broker process.
    pub owner: ProcessIdentity,
    /// When it was last written (Unix ms, the old broker's clock).
    pub written_at_ms: u64,
    /// Jobs it stopped and left journaled for the new broker to re-run.
    pub moved: Vec<String>,
    /// Jobs it finishes itself and writes receipts for. Shrinks as they end.
    pub finishing: Vec<String>,
    /// The predecessor protects snapshot leases with cross-process guards. Missing in older broker versions.
    #[serde(default)]
    pub snapshot_lease_guards: bool,
    pub tokens: HandoverTokens,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub retire: Option<Retire>,
    /// The compiler-cache gateway handed over, when the old broker had a healthy one it could release.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gateway: Option<GatewayHandover>,
}

/// Where the old broker of a handover answers `RESUME`. Its main endpoint is closed from `HANDOVER_READY` on (the new broker owns it), so the installer
/// could not otherwise reach it to take the handover back. This endpoint answers `RESUME` and nothing else, and exists from `HANDOVER_READY` until the
/// handover ends (`RESUME`, or the old broker's exit). A Unix socket beside the main one, or a named pipe named after the main one.
pub fn resume_endpoint(endpoint: &str) -> String {
    if cfg!(windows) {
        format!("{endpoint}-resume")
    } else {
        format!("{endpoint}.resume")
    }
}

/// Where the file is for a control root.
pub fn handover_path(control_root: &Path) -> PathBuf {
    crate::cutover::cutover_drain_fence_path(control_root).with_file_name(HANDOVER_FILE)
}

/// Writes the file atomically and owner-only.
pub fn write_handover(path: &Path, handover: &Handover) -> RkResult<()> {
    let mut body = serde_json::to_vec_pretty(handover).map_err(|error| RkError::new(format!("handover record cannot be written: {error}")))?;
    body.push(b'\n');
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent).map_err(|error| RkError::new(format!("{}: {error}", parent.display())))?;
    }
    rustright_core::fs::atomic_write_private(path, &body).map_err(|error| RkError::new(format!("{}: {error}", path.display())))
}

/// Reads the file. `Ok(None)` when there is none. A file that is not a handover record of this schema is an error: it is never read as absent, since
/// absent means no live old broker and its finishing jobs would be re-run.
pub fn read_handover(path: &Path) -> RkResult<Option<Handover>> {
    let bytes = match std::fs::read(path) {
        Ok(bytes) => bytes,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(RkError::new(format!("{}: {error}", path.display()))),
    };
    let handover: Handover = serde_json::from_slice(&bytes).map_err(|error| RkError::new(format!("{} is not a handover record: {error}", path.display())))?;
    if handover.schema != HANDOVER_SCHEMA {
        return Err(RkError::new(format!("{} has schema {:?}, not {HANDOVER_SCHEMA}", path.display(), handover.schema)));
    }
    Ok(Some(handover))
}

/// Removes the file. A file that is already gone is fine.
pub fn remove_handover(path: &Path) -> RkResult<()> {
    match std::fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(RkError::new(format!("{}: {error}", path.display()))),
    }
}

/// Whether the broker that wrote a handover is still running. A process whose identity cannot be verified counts as live, since reuse cannot be
/// ruled out and the cost of being wrong is dropping a running job's tree.
pub fn owner_is_live(handover: &Handover) -> bool {
    matches!(rustright_process::identity_state(&handover.owner), rustright_process::IdentityState::Same | rustright_process::IdentityState::Unverifiable)
}

/// How many tokens the new broker holds back from a pool of `new_size` for a handover that still uses `in_use`. Never more than the pool.
pub fn reservation_target(in_use: u32, new_size: u32) -> u32 {
    in_use.min(new_size)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample() -> Handover {
        Handover {
            schema: HANDOVER_SCHEMA.to_owned(),
            owner: ProcessIdentity { pid: 4242, start_time_ms: Some(1_700_000_000_000), native: None },
            written_at_ms: 1_700_000_100_000,
            moved: vec!["a".into(), "b".into()],
            finishing: vec!["c".into()],
            snapshot_lease_guards: true,
            tokens: HandoverTokens { size: 16, in_use: 5 },
            retire: Some(Retire { entry: "RustRightBrokerB".into(), entry_definition: None, previous_runtime: "D:\\.rustright\\runtime.previous".into() }),
            gateway: Some(GatewayHandover {
                endpoint: "127.0.0.1:4227".into(),
                epoch: "epoch-7".into(),
                tree: rustright_process::PersistedTree {
                    pid: 5150,
                    process_group_id: None,
                    identity: ProcessIdentity { pid: 5150, start_time_ms: Some(1_700_000_000_500), native: None },
                    uid: None,
                    session_id: None,
                },
                gateway_pid: 5150,
                owner_pid: 5150,
                lease_sampled_at_ms: Some(1_700_000_099_000),
                lease_ms: 10_000,
                storage: None,
            }),
        }
    }

    #[test]
    fn the_gateway_handover_round_trips_and_an_older_file_without_one_still_reads() {
        let dir = tempfile::tempdir().unwrap();
        let path = handover_path(dir.path());
        write_handover(&path, &sample()).unwrap();
        let wire: serde_json::Value = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
        assert_eq!(wire["gateway"]["endpoint"], "127.0.0.1:4227");
        assert_eq!(wire["gateway"]["epoch"], "epoch-7");
        assert_eq!(wire["gateway"]["tree"]["pid"], 5150);
        assert_eq!(wire["gateway"]["leaseMs"], 10_000);
        assert_eq!(read_handover(&path).unwrap().unwrap().gateway, sample().gateway);
        // A file the old broker wrote with no gateway (none was healthy, or the cache is off) has no key at all, and reads as none.
        let mut none = sample();
        none.gateway = None;
        write_handover(&path, &none).unwrap();
        let wire: serde_json::Value = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
        assert!(wire.get("gateway").is_none());
        assert_eq!(read_handover(&path).unwrap().unwrap().gateway, None);
    }

    #[test]
    fn a_handover_round_trips_and_an_absent_file_reads_as_none() {
        let dir = tempfile::tempdir().unwrap();
        let path = handover_path(dir.path());
        assert_eq!(read_handover(&path).unwrap(), None);
        write_handover(&path, &sample()).unwrap();
        assert_eq!(read_handover(&path).unwrap(), Some(sample()));
        let wire: serde_json::Value = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
        assert_eq!(wire["owner"]["pid"], 4242);
        assert_eq!(wire["tokens"]["inUse"], 5);
        assert_eq!(wire["retire"]["previousRuntime"], "D:\\.rustright\\runtime.previous");
        remove_handover(&path).unwrap();
        remove_handover(&path).unwrap();
        assert_eq!(read_handover(&path).unwrap(), None);
    }

    #[test]
    fn older_handover_does_not_claim_snapshot_guard_support() {
        let mut wire = serde_json::to_value(sample()).unwrap();
        wire.as_object_mut().unwrap().remove("snapshotLeaseGuards");
        let old: Handover = serde_json::from_value(wire).unwrap();
        assert!(!old.snapshot_lease_guards);
        assert!(sample().snapshot_lease_guards);
    }

    #[test]
    fn a_file_that_is_not_a_handover_is_an_error_never_absent() {
        let dir = tempfile::tempdir().unwrap();
        let path = handover_path(dir.path());
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(&path, b"{not json").unwrap();
        assert!(read_handover(&path).is_err());
        let mut other = sample();
        other.schema = "something.else".into();
        std::fs::write(&path, serde_json::to_vec(&other).unwrap()).unwrap();
        assert!(read_handover(&path).is_err());
    }

    #[test]
    fn the_resume_endpoint_is_beside_the_main_one() {
        let resume = resume_endpoint("/run/rustright/broker.sock");
        assert_ne!(resume, "/run/rustright/broker.sock");
        assert!(resume.starts_with("/run/rustright/broker.sock"));
        assert!(resume.len() < "/run/rustright/broker.sock".len() + 10, "the longest socket paths stay under the platform limit");
    }

    #[test]
    fn the_reservation_never_exceeds_the_new_pool() {
        assert_eq!(reservation_target(5, 16), 5);
        assert_eq!(reservation_target(20, 16), 16);
        assert_eq!(reservation_target(0, 16), 0);
    }

    #[test]
    fn this_process_is_a_live_owner_and_a_gone_one_is_not() {
        let mut handover = sample();
        handover.owner = rustright_process::process_identity(std::process::id());
        assert!(owner_is_live(&handover));
        handover.owner = ProcessIdentity { pid: u32::MAX - 1, start_time_ms: Some(1), native: None };
        assert!(!owner_is_live(&handover));
    }
}
