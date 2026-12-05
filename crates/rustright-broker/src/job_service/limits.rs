//! Process resource limits the broker raises for itself so every child inherits them.
//!
//! launchd starts daemons with a soft `RLIMIT_NOFILE` of 256. cargo, rustc and sccache's
//! client-side hashing each open many files, and a child cannot raise a limit past what its
//! parent granted, so a build died with `Too many open files (os error 24)`. The broker raises
//! its own soft limit once at startup.

/// The soft limit the broker asks for, capped by the hard limit.
pub(super) const WANTED_NOFILE: u64 = 65_536;
/// Fallbacks when the kernel refuses the first request (macOS caps a process at
/// `kern.maxfilesperproc`, 10240 by default, whatever the hard limit says).
#[cfg(unix)]
const FALLBACKS: &[u64] = &[65_536, 32_768, 16_384, 10_240];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) struct NofileChange {
    pub before_soft: u64,
    pub after_soft: u64,
    pub hard: u64,
    /// `None` when nothing needed raising or the platform has no such limit.
    pub error: Option<i32>,
}

/// The soft limits to try, highest first: each is above `soft`, within `hard`, and no more than `wanted`.
#[cfg(unix)]
pub(super) fn candidates(soft: u64, hard: u64, wanted: u64) -> Vec<u64> {
    let ceiling = hard.min(wanted);
    let mut out: Vec<u64> = FALLBACKS.iter().map(|value| (*value).min(ceiling)).filter(|value| *value > soft).collect();
    if ceiling > soft && !out.contains(&ceiling) {
        out.insert(0, ceiling);
    }
    out.sort_unstable_by(|a, b| b.cmp(a));
    out.dedup();
    out
}

/// Raises the soft `RLIMIT_NOFILE` toward `wanted`. Never lowers it, never exceeds the hard limit.
#[cfg(unix)]
#[allow(clippy::unnecessary_cast)] // rlim_t is u64 on Linux and macOS but not on every unix target
pub(super) fn raise_nofile(wanted: u64) -> Option<NofileChange> {
    let mut current = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
    // SAFETY: `current` is a valid, writable rlimit for the duration of the call.
    if unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &mut current) } != 0 {
        return None;
    }
    let (soft, hard) = (current.rlim_cur as u64, current.rlim_max as u64);
    let mut change = NofileChange { before_soft: soft, after_soft: soft, hard, error: None };
    let mut last_error = None;
    for value in candidates(soft, hard, wanted) {
        let request = libc::rlimit { rlim_cur: value as libc::rlim_t, rlim_max: current.rlim_max };
        // SAFETY: `request` is a valid rlimit; only the soft limit changes and it is within the hard limit.
        if unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &request) } == 0 {
            change.after_soft = value;
            return Some(change);
        }
        last_error = std::io::Error::last_os_error().raw_os_error();
    }
    change.error = last_error;
    Some(change)
}

#[cfg(not(unix))]
pub(super) fn raise_nofile(_wanted: u64) -> Option<NofileChange> {
    None
}
