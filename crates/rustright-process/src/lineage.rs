//! The lineage rule of the strict survivor scan (rustright#186: Sage's signed decision of 2026-10-29, with ruling 3b'
//! of the same day). A live process of this user whose environment the scan cannot read (every Apple platform binary
//! hides it) may carry a job's `RUSTRIGHT_JOB_ID` marker only if it inherited it, and it inherits only through its birth
//! lineage. The rule drops an unread process whose lineage provably cannot reach the job and keeps every other.
//!
//! Safety argument (checked by G4):
//! - The broker sets `RUSTRIGHT_JOB_ID` only in the environment of the processes it spawns for a job (the job's roots:
//!   each attempt, retry or delegate). The broker's own environment carries none, so no other process the broker
//!   starts (git, the admission checker, the compiler-cache gateway, version probes) has any job's marker. A child of the
//!   broker can carry this job's marker only if it is one of this job's recorded spawns (rule 3b').
//! - A descendant of this job's roots keeps a marked lineage: its `ppid` chain reaches a root unless an ancestor exited.
//!   On macOS an orphan is reparented to launchd (pid 1) and to nothing else: there is no subreaper. So a broken chain
//!   ends at launchd, and a launchd child younger than the job stays a candidate (rule 3c, final).
//! - Every fork descendant of a job's roots shares their kernel resource coalition: it survives fork, `setsid`, exec,
//!   `nohup`, reparenting and tracing, and an unprivileged process can neither leave it nor create one (decision 2 of
//!   2026-10-29, probes `p2-sage/probes.txt`). A process in another coalition is no descendant and is dropped (rule
//!   1b); launchd's own spawns are each in a coalition of their own. Coalition ids being reused can only make an
//!   unrelated process look like the job's (a candidate), never a descendant look unrelated. The kernel's birth-parent
//!   id (`p_puniqueid`) is not used: it follows reparenting (P1, reverted).
//! - A traced process's `ppid` names its tracer; it stays a candidate. Every unknown (unreadable or vanished parent,
//!   pid reuse, a walk past the limit) stays a candidate.
//!
//! Pure: the caller supplies the rows (`macos.rs` reads them from the kernel). Only the macOS scan applies it. Never
//! apply it on Linux, where a subreaper can adopt an orphan and hide that it descends from the job.

use crate::LineageAnchors;

/// Most `ppid` steps one walk takes before it gives up and keeps the process.
pub(crate) const WALK_LIMIT: usize = 1024;

/// The kernel facts the rule reads of one process.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct LineageRow {
    pub pid: u32,
    pub ppid: u32,
    pub start_us: u64,
    pub session: Option<u32>,
    pub pgid: u32,
    pub traced: bool,
    /// Its kernel resource coalition, read bound to `start_us`; `None` when unreadable or the pid was reused.
    pub coalition: Option<u64>,
}

/// One lookup of a process for the walk.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum LineageRead {
    Row(LineageRow),
    /// It has exited: its children were reparented, so a child's `ppid` no longer names it.
    Vanished,
    /// Alive but unreadable (denied, a zombie without task info, a race): nothing can be concluded.
    Unreadable,
}

/// Whether a process recorded as (pid, start ms) is the process `pid` started at `start_us`. The broker records start
/// times in whole milliseconds, so one millisecond of rounding is allowed.
pub(crate) fn is_identity(pid: u32, start_us: u64, recorded: &[(u32, u64)]) -> bool {
    recorded.iter().any(|(recorded_pid, start_ms)| *recorded_pid == pid && (start_us / 1000).abs_diff(*start_ms) <= 1)
}

/// `true` when the unread process may descend from the job, `false` when its lineage provably cannot reach it.
///
/// 1. It started before the job's earliest root: dropped.
///    1b. With the job's coalition recorded: in another coalition, dropped; its coalition unreadable (or its pid
///    reused between the reads), kept; in the job's own, judged by the steps below.
/// 2. It is in the root's session or process group: kept.
/// 3. Walking up `ppid` by `ppid`: a traced process, an unreadable or vanished parent, a parent younger than its child
///    (pid reuse) or a walk past [`WALK_LIMIT`] is kept; (a) a parent that is one of this job's roots: kept;
///    (b') a child of the broker is kept only if it is one of this job's recorded spawns, else dropped; (c) a child of
///    launchd is dropped only if it predates the job; (d) a parent that predates the job ends the walk: dropped.
pub(crate) fn lineage_candidate(process: &LineageRow, anchors: &LineageAnchors, since_us: Option<u64>, read: &mut dyn FnMut(u32) -> LineageRead) -> bool {
    let before_job = |start_us: u64| since_us.is_some_and(|since| start_us < since);
    if before_job(process.start_us) {
        return false;
    }
    // 1b (decision 2): another coalition than the job's is no fork descendant of it; an unprovable one is a candidate.
    if let Some(job) = anchors.job_coalition {
        match process.coalition {
            Some(coalition) if coalition != job => return false,
            Some(_) => {}
            None => return true,
        }
    }
    if (anchors.session.is_some() && process.session == anchors.session) || anchors.process_group == Some(process.pgid) {
        return true;
    }
    let mut current = *process;
    for _ in 0..WALK_LIMIT {
        if current.traced {
            return true;
        }
        if current.ppid == anchors.broker_pid {
            return is_identity(current.pid, current.start_us, &anchors.job_roots);
        }
        if current.ppid == 1 {
            return !before_job(current.start_us);
        }
        let parent = match read(current.ppid) {
            LineageRead::Row(parent) => parent,
            LineageRead::Vanished | LineageRead::Unreadable => return true,
        };
        if parent.start_us > current.start_us {
            return true;
        }
        if is_identity(parent.pid, parent.start_us, &anchors.job_roots) {
            return true;
        }
        if before_job(parent.start_us) {
            return false;
        }
        current = parent;
    }
    true
}
