//! Processes that outlived a job: found by the marker the broker stamps into every job's environment
//! (`RUSTRIGHT_JOB_ID=<request id>`), which every descendant inherits unless it deliberately clears it. A
//! descendant that started its own session or daemonised leaves the job's process group and session, so the
//! group kill never reaches it; the marker still names its job.
//!
//! Reading only. What to do with a survivor is the caller's decision: some are meant to outlive a job (a
//! compiler-cache server, a build daemon, a simulator service).

use serde_json::Value;

/// Live processes of this user whose environment holds `name=value`, as JSON rows: `pid`, `command`,
/// `memoryBytes`, `processGroupId`, `sessionId`, and `inJobSession` (still in the session the job root led).
/// At most `limit` rows. `job_started_ms`: the job root's start (from the OS, not a broker clock); processes
/// older than it cannot carry its marker and are not inspected for it. `Err` when the scan was incomplete (macOS: the process list or a live process could
/// not be read); an empty `Ok` is then a completed scan that found nothing. On Linux the environments are read from
/// `/proc/<pid>/environ` (E2E L2-02). On other platforms environments are not read and the result is always an empty
/// `Ok`: callers must not read that as a completed scan (Windows jobs die with their job object; elsewhere containment
/// is unproven).
pub fn marked_survivors(name: &str, value: &str, job_session: Option<u32>, job_started_ms: Option<u64>, limit: usize) -> Result<Vec<Value>, String> {
    marked_survivors_mode(name, value, job_session, job_started_ms, limit, None)
}

/// What the broker knows of a job's process tree, for the strict scan's lineage rule (rustright#186, Sage's signed
/// decision of 2026-10-29). A process whose environment the scan cannot read is a possible carrier of the marker only
/// when its birth lineage can reach the job; these anchors decide that. macOS only: never port the rule to Linux,
/// where a subreaper can adopt an orphan and hide that it descends from the job.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LineageAnchors {
    /// Every process the broker started with this job's marker, as (pid, start time in ms from the OS).
    pub job_roots: Vec<(u32, u64)>,
    /// The session and process group the job's root leads.
    pub session: Option<u32>,
    pub process_group: Option<u32>,
    /// The broker's own pid. Only its spawns for this job (in `job_roots`) carry this job's marker; every other child of
    /// the broker (another job's root, git, the admission checker, the compiler-cache gateway) carries none of it.
    pub broker_pid: u32,
    /// The kernel resource coalition of the job's roots, recorded at spawn ([`job_coalition`]); `None` for a record
    /// that predates it. Every fork descendant of a root shares it and cannot leave it (rustright#186 decision 2).
    pub job_coalition: Option<u64>,
}

/// The kernel resource coalition of a job (macOS; rustright#186 decision 2): the root's, read bound to its recorded
/// start, or, once the root is gone, this process's own, which every root inherits and cannot leave. `None` where
/// there are no coalitions (every other platform) or the read fails; the strict scan then judges as before.
pub fn job_coalition(root_pid: u32, root_start_ms: Option<u64>) -> Option<u64> {
    #[cfg(target_os = "macos")]
    {
        crate::macos::job_coalition(root_pid, root_start_ms)
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (root_pid, root_start_ms);
        None
    }
}

/// Snapshot leases need positive visibility of every eligible environment before they can be released. An
/// environment the scan cannot read counts as a possible carrier unless `anchors` prove the process cannot descend
/// from the job (see [`LineageAnchors`]).
pub fn marked_survivors_strict(name: &str, value: &str, job_session: Option<u32>, job_started_ms: Option<u64>, limit: usize, anchors: &LineageAnchors) -> Result<Vec<Value>, String> {
    marked_survivors_mode(name, value, job_session, job_started_ms, limit, Some(anchors))
}

fn marked_survivors_mode(name: &str, value: &str, job_session: Option<u32>, job_started_ms: Option<u64>, limit: usize, strict: Option<&LineageAnchors>) -> Result<Vec<Value>, String> {
    #[cfg(target_os = "macos")]
    {
        // SAFETY: getuid has no preconditions.
        let uid = unsafe { libc::getuid() };
        let marker = format!("{name}={value}");
        let found = match strict {
            Some(anchors) => crate::macos::marked_processes_strict(marker.as_bytes(), uid, job_started_ms, anchors)?,
            None => crate::macos::marked_processes(marker.as_bytes(), uid, job_started_ms)?,
        };
        Ok(found
            .into_iter()
            .take(limit)
            .map(|found| {
                serde_json::json!({
                    "pid": found.member.pid,
                    "command": found.command,
                    "memoryBytes": found.memory_bytes,
                    "processGroupId": found.member.pgid,
                    "sessionId": found.member.session,
                    "inJobSession": job_session == Some(found.member.session),
                })
            })
            .collect())
    }
    #[cfg(target_os = "linux")]
    {
        // The lineage rule of `strict` is macOS only (a Linux subreaper can adopt an orphan and hide its descent); the
        // marker itself is read the same way for both.
        let _ = strict;
        crate::survivors_linux::marked_survivors(&format!("{name}={value}"), job_session, job_started_ms, limit)
    }
    #[cfg(not(any(target_os = "macos", target_os = "linux")))]
    {
        let _ = (name, value, job_session, job_started_ms, limit, strict);
        Ok(Vec::new())
    }
}
