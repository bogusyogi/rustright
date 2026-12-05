//! Unix process facts: liveness, start time, process-group membership and
//! signalling. `GroupOps` is the seam that lets tests run
//! against scripted group states, while production uses `Os`.

use std::{io, sync::Arc};

pub(crate) const SIGTERM: i32 = libc::SIGTERM;
pub(crate) const SIGKILL: i32 = libc::SIGKILL;

/// One process that belongs to some process group.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Member {
    pub pid: u32,
    pub ppid: u32,
    pub pgid: u32,
    pub session: u32,
    pub uid: u32,
    pub zombie: bool,
    /// Process start in microseconds since the epoch (0 when unknown). Linux derives it from `/proc/<pid>/stat` field 22
    /// (clock ticks since boot) plus the boot time, so it is stable for a process's whole life and differs for a reused pid.
    pub start_us: u64,
    /// Captured before reading ownership facts; signalling never reacquires a numeric pid.
    pub target: Option<Arc<NativeTarget>>,
}

/// A handle on exactly one process, captured while the census read its facts. Signalling goes through it and never reacquires a numeric pid.
#[derive(Debug)]
pub(crate) struct NativeTarget {
    /// An open `/proc/<pid>` directory: it names the process, not the number, and stays valid until that process is reaped.
    #[cfg(target_os = "linux")]
    directory: std::os::fd::OwnedFd,
    /// The kernel's per-process-incarnation id: stable across `exec`, never given to a reused pid.
    #[cfg(target_os = "macos")]
    pub unique_id: u64,
}

impl PartialEq for NativeTarget {
    fn eq(&self, other: &Self) -> bool {
        #[cfg(target_os = "linux")]
        {
            use std::os::fd::AsRawFd;
            self.directory.as_raw_fd() == other.directory.as_raw_fd()
        }
        #[cfg(target_os = "macos")]
        {
            self.unique_id == other.unique_id
        }
        #[cfg(not(any(target_os = "linux", target_os = "macos")))]
        {
            let _ = other;
            false
        }
    }
}
impl Eq for NativeTarget {}

impl NativeTarget {
    /// Whether the captured process is still there (a zombie counts: it is unreaped, so its pid is still reserved).
    pub(crate) fn present(&self, pid: u32) -> io::Result<bool> {
        #[cfg(target_os = "linux")]
        {
            use std::os::fd::{AsRawFd, FromRawFd};
            let _ = pid;
            // SAFETY: the directory descriptor is open for as long as `self` lives, and `c"stat"` is a valid NUL-terminated path.
            let fd = unsafe { libc::openat(self.directory.as_raw_fd(), c"stat".as_ptr(), libc::O_RDONLY | libc::O_CLOEXEC) };
            if fd >= 0 {
                // SAFETY: openat returned a fresh descriptor that nothing else owns.
                drop(unsafe { std::os::fd::OwnedFd::from_raw_fd(fd) });
                return Ok(true);
            }
            let error = io::Error::last_os_error();
            if proc_gone(&error) {
                Ok(false)
            } else {
                Err(error)
            }
        }
        #[cfg(target_os = "macos")]
        {
            crate::macos::target_present(pid, self)
        }
        #[cfg(not(any(target_os = "linux", target_os = "macos")))]
        {
            let _ = pid;
            Err(io::Error::from(io::ErrorKind::Unsupported))
        }
    }

    /// Signals the captured process and no other: `ESRCH` when it has gone, including when its pid has since been reused.
    pub(crate) fn signal(&self, pid: u32, signal: i32) -> io::Result<()> {
        #[cfg(target_os = "linux")]
        {
            use std::os::fd::AsRawFd;
            let _ = pid;
            // Linux explicitly accepts an open /proc/<pid> directory here. The same
            // descriptor supplied the census facts, so PID reuse cannot redirect this call.
            // https://man7.org/linux/man-pages/man2/pidfd_send_signal.2.html
            // SAFETY: the descriptor is open, a null `siginfo` is allowed, and every argument is a plain integer.
            let rc = unsafe { libc::syscall(libc::SYS_pidfd_send_signal, self.directory.as_raw_fd(), signal, std::ptr::null::<libc::siginfo_t>(), 0u32) };
            if rc == 0 {
                Ok(())
            } else {
                Err(io::Error::last_os_error())
            }
        }
        #[cfg(target_os = "macos")]
        {
            crate::macos::signal_target(pid, self, signal)
        }
        #[cfg(not(any(target_os = "linux", target_os = "macos")))]
        {
            let _ = (pid, signal);
            Err(io::Error::from(io::ErrorKind::Unsupported))
        }
    }
}

/// Group enumeration and identity-bound signalling.
pub(crate) trait GroupOps {
    /// Atomic native identity-bound signal. No numeric-kill fallback is permitted.
    fn signal_member(&self, member: &Member, signal: i32) -> io::Result<()> {
        member.target.as_ref().ok_or_else(|| io::Error::other("process-member-native-identity-unavailable"))?.signal(member.pid, signal)
    }
    /// Every process whose process group is `pgid`, zombies included.
    fn members(&self, pgid: u32) -> io::Result<Vec<Member>>;
    /// Every process of `session` owned by `uid`, whatever its process group, zombies included. Fallible by
    /// contract: a process that cannot be read, or a listing that cannot be completed, is `Err`, never an
    /// omitted row (an omitted row would read as "gone" and prove a survivor dead).
    fn session_members(&self, session: u32, uid: u32) -> io::Result<Vec<Member>>;
    /// Every process owned by `uid`, whatever its session or group, zombies included. Fallible by the same contract as
    /// [`GroupOps::session_members`]. It serves the persisted-tree proof's lineage walk (a descendant that left the session
    /// is still its parent's child).
    fn user_members(&self, uid: u32) -> io::Result<Vec<Member>>;
    /// Reads one process's facts right now, together with the native target that signals exactly that process. `Ok(None)` means it
    /// has verifiably gone; `Err` means it exists or may exist but cannot be read. A contained owner captures its root through it at
    /// spawn, and a restarted owner captures the recorded root before any census. Signals never reacquire a pid through it: they
    /// go to the captured target.
    fn member(&self, pid: u32) -> io::Result<Option<Member>>;
    /// The pid of the process doing the reaping, which is never a member of the tree it reaps.
    fn own_pid(&self) -> u32;
}

#[derive(Debug, Clone, Copy)]
pub(crate) struct Os;

impl GroupOps for Os {
    fn members(&self, pgid: u32) -> io::Result<Vec<Member>> {
        list_group(pgid)
    }

    fn session_members(&self, session: u32, uid: u32) -> io::Result<Vec<Member>> {
        list_session_strict(session, uid)
    }

    fn user_members(&self, uid: u32) -> io::Result<Vec<Member>> {
        list_user_strict(uid)
    }

    fn member(&self, pid: u32) -> io::Result<Option<Member>> {
        read_member(pid)
    }

    fn own_pid(&self) -> u32 {
        std::process::id()
    }
}

pub(crate) fn pid_present(pid: u32) -> bool {
    let Ok(pid) = i32::try_from(pid) else {
        return false;
    };
    if pid < 1 {
        return false;
    }
    // SAFETY: signal 0 only probes existence and permission.
    if unsafe { libc::kill(pid, 0) } == 0 {
        return true;
    }
    // EPERM means the process exists but belongs to someone else.
    io::Error::last_os_error().raw_os_error() != Some(libc::ESRCH)
}

/// Linux boot time and tick rate, read once per listing, to turn `starttime` ticks into epoch microseconds.
#[cfg(target_os = "linux")]
#[derive(Debug, Clone, Copy)]
struct Clock {
    boot_secs: u64,
    hz: u64,
}

#[cfg(target_os = "linux")]
impl Clock {
    fn read() -> io::Result<Self> {
        let boot_secs: u64 = std::fs::read_to_string("/proc/stat")?
            .lines()
            .find_map(|line| line.strip_prefix("btime "))
            .and_then(|value| value.trim().parse().ok())
            .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "proc-boot-time-unreadable"))?;
        // SAFETY: sysconf takes a constant name and returns a value.
        let hz = unsafe { libc::sysconf(libc::_SC_CLK_TCK) };
        if hz <= 0 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "clock-tick-rate-unreadable"));
        }
        Ok(Self { boot_secs, hz: hz as u64 })
    }

    fn start_us(self, ticks: u64) -> u64 {
        self.boot_secs.saturating_mul(1_000_000).saturating_add(ticks.saturating_mul(1_000_000) / self.hz)
    }
}

/// The `/proc/<pid>/stat` fields after the command name's closing parenthesis that the censuses need.
#[cfg(target_os = "linux")]
struct StatFields {
    zombie: bool,
    ppid: u32,
    pgid: u32,
    session: u32,
    start_ticks: u64,
}

#[cfg(target_os = "linux")]
fn parse_stat(stat: &str) -> Option<StatFields> {
    let close = stat.rfind(')')?;
    let fields: Vec<&str> = stat[close + 1..].split_whitespace().collect();
    // Fields after ')': state (3), ppid (4), pgrp (5), session (6) ... starttime (22) is index 19.
    if fields.len() < 20 {
        return None;
    }
    Some(StatFields { zombie: fields[0] == "Z", ppid: fields[1].parse().ok()?, pgid: fields[2].parse().ok()?, session: fields[3].parse().ok()?, start_ticks: fields[19].parse().ok()? })
}

#[cfg(target_os = "linux")]
fn proc_gone(error: &io::Error) -> bool {
    error.kind() == io::ErrorKind::NotFound || error.raw_os_error() == Some(libc::ESRCH)
}

/// One process's current facts from `/proc`. A process that vanished is `Ok(None)`; any other failure is `Err`.
#[cfg(target_os = "linux")]
fn read_member(pid: u32) -> io::Result<Option<Member>> {
    read_member_at(pid, Clock::read()?)
}

/// [`read_member`] with the clock already read, so a scan of every process reads `/proc/stat` once.
#[cfg(target_os = "linux")]
fn read_member_at(pid: u32, clock: Clock) -> io::Result<Option<Member>> {
    use std::io::Read;
    use std::os::fd::{AsRawFd, FromRawFd};
    let path = std::ffi::CString::new(format!("/proc/{pid}")).map_err(io::Error::other)?;
    // Bind the kernel process before any ownership field is read.
    // SAFETY: `path` is a valid NUL-terminated string that lives across the call.
    let fd = unsafe { libc::open(path.as_ptr(), libc::O_RDONLY | libc::O_DIRECTORY | libc::O_CLOEXEC) };
    if fd < 0 {
        let error = io::Error::last_os_error();
        return if proc_gone(&error) { Ok(None) } else { Err(error) };
    }
    // SAFETY: open returned a fresh descriptor that nothing else owns.
    let target = Arc::new(NativeTarget { directory: unsafe { std::os::fd::OwnedFd::from_raw_fd(fd) } });
    // The owner is read first: the directory of a process that has since been reaped answers uid 0, so the owner is taken while
    // the process is known to be there, and the row is dropped below if it is gone by the time every field has been read.
    // SAFETY: an all-zero `stat` is a valid value, and fstat only writes to it.
    let mut metadata: libc::stat = unsafe { std::mem::zeroed() };
    // SAFETY: the descriptor is open and `metadata` is a valid out pointer.
    if unsafe { libc::fstat(target.directory.as_raw_fd(), &mut metadata) } != 0 {
        let error = io::Error::last_os_error();
        return if proc_gone(&error) { Ok(None) } else { Err(error) };
    }
    // SAFETY: `c"stat"` is a valid NUL-terminated path and the directory descriptor is open.
    let stat_fd = unsafe { libc::openat(target.directory.as_raw_fd(), c"stat".as_ptr(), libc::O_RDONLY | libc::O_CLOEXEC) };
    if stat_fd < 0 {
        let error = io::Error::last_os_error();
        return if proc_gone(&error) { Ok(None) } else { Err(error) };
    }
    let mut stat = String::new();
    // SAFETY: openat returned a fresh descriptor that nothing else owns; the file takes it over.
    if let Err(error) = unsafe { std::fs::File::from_raw_fd(stat_fd) }.read_to_string(&mut stat) {
        return if proc_gone(&error) { Ok(None) } else { Err(error) };
    }
    let row = parse_stat(&stat).ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "proc-stat-unparsable"))?;
    if !target.present(pid)? {
        return Ok(None);
    }
    Ok(Some(Member { pid, ppid: row.ppid, pgid: row.pgid, session: row.session, uid: metadata.st_uid, zombie: row.zombie, start_us: clock.start_us(row.start_ticks), target: Some(target) }))
}

#[cfg(target_os = "macos")]
fn read_member(pid: u32) -> io::Result<Option<Member>> {
    crate::macos::member(pid)
}

#[cfg(not(any(target_os = "macos", target_os = "linux")))]
fn read_member(_pid: u32) -> io::Result<Option<Member>> {
    Err(io::Error::from(io::ErrorKind::Unsupported))
}

#[cfg(target_os = "macos")]
pub(crate) fn start_time_ms(pid: u32) -> Option<u64> {
    crate::owned_identity::describe(pid).ok().flatten().map(|info| info.started_sec * 1_000 + info.started_usec / 1_000)
}

#[cfg(target_os = "linux")]
pub(crate) fn start_time_ms(pid: u32) -> Option<u64> {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let close = stat.rfind(')')?;
    // Fields after ')' start at state (field 3); starttime is field 22.
    let ticks: u64 = stat[close + 1..].split_whitespace().nth(19)?.parse().ok()?;
    let boot_secs: u64 = std::fs::read_to_string("/proc/stat").ok()?.lines().find_map(|line| line.strip_prefix("btime "))?.trim().parse().ok()?;
    // SAFETY: sysconf takes a constant name and returns a value.
    let hz = unsafe { libc::sysconf(libc::_SC_CLK_TCK) };
    if hz <= 0 {
        return None;
    }
    Some(boot_secs * 1_000 + ticks * 1_000 / hz as u64)
}

#[cfg(not(any(target_os = "macos", target_os = "linux")))]
pub(crate) fn start_time_ms(_pid: u32) -> Option<u64> {
    None
}

#[cfg(target_os = "macos")]
pub(crate) fn list_group(pgid: u32) -> io::Result<Vec<Member>> {
    crate::macos::list_group(pgid)
}

/// Fallible session listing for ownership proofs (the lenient `macos::list_session` serves telemetry): any process that cannot be read, or any row that cannot be
/// parsed, makes the whole listing `Err` instead of dropping the row. Only a process that has verifiably gone is skipped.
#[cfg(target_os = "macos")]
pub(crate) fn list_session_strict(session: u32, uid: u32) -> io::Result<Vec<Member>> {
    crate::macos::list_session_strict(session, uid)
}

#[cfg(target_os = "linux")]
pub(crate) fn list_group(pgid: u32) -> io::Result<Vec<Member>> {
    scan_proc(|row| row.pgid == pgid)
}

/// Fallible session listing for ownership proofs: every process of `session` owned by `uid`, whatever its process group (E2E L5-07: a
/// descendant that only moved to a group of its own is still in the session the job's root leads, and is still the job's). `/proc` entries that vanish mid-scan (`NotFound`/`ESRCH`) are gone;
/// every other read or parse failure is an incomplete scan.
#[cfg(target_os = "linux")]
pub(crate) fn list_session_strict(session: u32, uid: u32) -> io::Result<Vec<Member>> {
    scan_proc(|row| row.session == session && row.uid == uid)
}

/// Every process the filter accepts. Each row holds an open descriptor of its process, so the filter runs as each process is read and a
/// row it rejects is closed at once: a scan never holds one descriptor per process on the host.
#[cfg(target_os = "linux")]
fn scan_proc(wanted: impl Fn(&Member) -> bool) -> io::Result<Vec<Member>> {
    let clock = Clock::read()?;
    let mut rows = Vec::new();
    for entry in std::fs::read_dir("/proc")? {
        let entry = entry?;
        let Some(pid) = entry.file_name().to_str().and_then(|name| name.parse::<u32>().ok()) else {
            continue;
        };
        if let Some(row) = read_member_at(pid, clock)? {
            if wanted(&row) {
                rows.push(row);
            }
        }
    }
    Ok(rows)
}

/// Fallible listing of every process owned by `uid` (see [`GroupOps::user_members`]); macOS reads it through libproc.
#[cfg(target_os = "macos")]
pub(crate) fn list_user_strict(uid: u32) -> io::Result<Vec<Member>> {
    crate::macos::list_user_strict(uid)
}

/// Linux: every process of `uid`. `/proc` entries that vanish mid-scan (`NotFound`/`ESRCH`) are gone; every other read or parse
/// failure is an incomplete scan, never an omitted row.
#[cfg(target_os = "linux")]
pub(crate) fn list_user_strict(uid: u32) -> io::Result<Vec<Member>> {
    scan_proc(|row| row.uid == uid)
}

#[cfg(not(any(target_os = "macos", target_os = "linux")))]
pub(crate) fn list_group(_pgid: u32) -> io::Result<Vec<Member>> {
    Err(io::Error::from(io::ErrorKind::Unsupported))
}

/// No process enumeration on other Unix targets: an ownership proof there is never complete.
#[cfg(not(any(target_os = "macos", target_os = "linux")))]
pub(crate) fn list_session_strict(_session: u32, _uid: u32) -> io::Result<Vec<Member>> {
    Err(io::Error::from(io::ErrorKind::Unsupported))
}

/// No process enumeration on other Unix targets: an ownership proof there is never complete.
#[cfg(not(any(target_os = "macos", target_os = "linux")))]
pub(crate) fn list_user_strict(_uid: u32) -> io::Result<Vec<Member>> {
    Err(io::Error::from(io::ErrorKind::Unsupported))
}
