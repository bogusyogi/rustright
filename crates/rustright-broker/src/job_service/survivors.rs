//! Stopping a root job's survivors (issue #42), opt in through `buildRules.stopSurvivors`.
//!
//! A survivor is a process that still carries the job's exact `RUSTRIGHT_JOB_ID=<request id>` marker after the
//! job's tree was stopped. Only a process that started at or after the job did is ever signalled (a recycled
//! pid, or an older process that happens to hold the same marker, never qualifies), and never the broker
//! itself. The start time is read again right before each signal, so a pid reused during the grace period is
//! left alone. Gentle first: SIGTERM, a short grace, then SIGKILL for what is still alive.
//!
//! Only macOS and Linux (E2E L2-02, through `/proc/<pid>/environ`) report survivors today
//! (`rustright_process::marked_survivors`); on any other platform the scan returns no rows, so nothing is selected
//! and nothing is signalled. A process whose start time cannot be
//! read is never stopped.

use std::time::Duration;

use serde_json::{json, Value};

/// How long a TERMed survivor gets before it is killed.
pub(super) const STOP_GRACE: Duration = Duration::from_secs(3);

/// A marked process with its start time (milliseconds since the Unix epoch) when it could be read.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct Candidate {
    pub pid: u32,
    pub started_ms: Option<u64>,
}

/// The processes that may be stopped: started at or after the job did, with a readable start time, not
/// protected (the broker, the job root), and a real process id (never 0 or 1, which a signal would turn into
/// a group or everything). Pure.
pub(super) fn select_stoppable(candidates: &[Candidate], job_started_ms: u64, protected: &[u32]) -> Vec<Candidate> {
    candidates.iter().filter(|c| c.pid > 1 && c.pid <= i32::MAX as u32 && !protected.contains(&c.pid)).filter(|c| c.started_ms.is_some_and(|started| started >= job_started_ms)).cloned().collect()
}

/// Stops the qualifying survivors in `rows` (the scan's JSON rows) and returns every row, each stopped one
/// annotated with `"stopped": {"signal": "TERM"|"KILL", "gone": bool}`. Blocking: call from `spawn_blocking`.
pub(super) fn stop_marked_survivors(rows: Vec<Value>, job_started_ms: Option<u64>, protected: &[u32], grace: Duration) -> Vec<Value> {
    let Some(job_started_ms) = job_started_ms else { return rows };
    let candidates: Vec<Candidate> =
        rows.iter().filter_map(|row| row["pid"].as_u64().and_then(|pid| u32::try_from(pid).ok())).map(|pid| Candidate { pid, started_ms: platform::start_ms(pid) }).collect();
    let selected = select_stoppable(&candidates, job_started_ms, protected);
    if selected.is_empty() {
        return rows;
    }
    let outcome = platform::stop(&selected, grace);
    rows.into_iter()
        .map(|mut row| {
            let pid = row["pid"].as_u64();
            if let Some((_, signal, gone)) = outcome.iter().find(|(p, _, _)| Some(u64::from(*p)) == pid) {
                row["stopped"] = json!({ "signal": signal, "gone": gone });
            }
            row
        })
        .collect()
}

/// Receipt `survivorsStopped`: what was stopped, from the annotated rows. `None` when nothing was.
pub(super) fn stopped_report(rows: &[Value]) -> Option<Value> {
    let stopped: Vec<Value> = rows.iter().filter(|row| row.get("stopped").is_some()).cloned().collect();
    (!stopped.is_empty()).then(|| json!(stopped))
}

#[cfg(unix)]
mod platform {
    use super::Candidate;
    use std::time::{Duration, Instant};

    /// When the process started, in milliseconds since the epoch; `None` when it is gone or unreadable.
    pub(super) fn start_ms(pid: u32) -> Option<u64> {
        #[cfg(target_os = "macos")]
        {
            // SAFETY: proc_bsdinfo is plain old data; zero is a valid bit pattern.
            let mut info: libc::proc_bsdinfo = unsafe { std::mem::zeroed() };
            let size = std::mem::size_of::<libc::proc_bsdinfo>() as libc::c_int;
            // SAFETY: the buffer is `size` bytes and lives for the call.
            let got = unsafe { libc::proc_pidinfo(pid as libc::c_int, libc::PROC_PIDTBSDINFO, 0, (&mut info as *mut libc::proc_bsdinfo).cast(), size) };
            if got != size || info.pbi_start_tvsec == 0 {
                return None;
            }
            Some(info.pbi_start_tvsec * 1000 + info.pbi_start_tvusec / 1000)
        }
        #[cfg(target_os = "linux")]
        {
            // From /proc, the same source the scan reads, so the two agree about "started at or after the job".
            rustright_process::process_identity(pid).start_time_ms
        }
        #[cfg(not(any(target_os = "macos", target_os = "linux")))]
        {
            let _ = pid;
            None
        }
    }

    fn alive(pid: u32) -> bool {
        // SAFETY: signal 0 only checks existence; `pid` was bounds-checked by `select_stoppable`.
        let rc = unsafe { libc::kill(pid as libc::pid_t, 0) };
        rc == 0 || std::io::Error::last_os_error().raw_os_error() != Some(libc::ESRCH)
    }

    /// Signals the process only while it is still the one that was selected (same start time).
    fn signal_if_same(candidate: &Candidate, signal: libc::c_int) -> bool {
        if start_ms(candidate.pid) != candidate.started_ms {
            return false;
        }
        // SAFETY: a single positive process id, verified above to be the selected process.
        unsafe { libc::kill(candidate.pid as libc::pid_t, signal) == 0 }
    }

    fn gone(candidate: &Candidate) -> bool {
        start_ms(candidate.pid) != candidate.started_ms || !alive(candidate.pid)
    }

    /// `(pid, last signal sent, gone)` for each process that was signalled.
    pub(super) fn stop(selected: &[Candidate], grace: Duration) -> Vec<(u32, &'static str, bool)> {
        let mut sent: Vec<(&Candidate, &'static str, bool)> = Vec::new();
        for candidate in selected {
            if signal_if_same(candidate, libc::SIGTERM) {
                sent.push((candidate, "TERM", false));
            }
        }
        let deadline = Instant::now() + grace;
        loop {
            for entry in sent.iter_mut().filter(|e| !e.2) {
                entry.2 = gone(entry.0);
            }
            if sent.iter().all(|e| e.2) || Instant::now() >= deadline {
                break;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
        for entry in sent.iter_mut().filter(|e| !e.2) {
            if signal_if_same(entry.0, libc::SIGKILL) {
                entry.1 = "KILL";
            }
        }
        std::thread::sleep(Duration::from_millis(100));
        sent.into_iter().map(|(c, signal, done)| (c.pid, signal, done || gone(c))).collect()
    }
}

#[cfg(not(unix))]
mod platform {
    use super::Candidate;
    use std::time::Duration;

    pub(super) fn start_ms(_pid: u32) -> Option<u64> {
        None
    }

    /// The scan reports no survivors off macOS, so this is never handed a process (Windows jobs die with their
    /// job object); a TerminateProcess path belongs here once a Windows scan exists.
    pub(super) fn stop(_selected: &[Candidate], _grace: Duration) -> Vec<(u32, &'static str, bool)> {
        Vec::new()
    }
}
