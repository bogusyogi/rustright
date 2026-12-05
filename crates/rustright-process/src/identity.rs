//! Process identity: PID plus start time. A PID alone never proves that the
//! recorded process is still the one running at that PID.

use rustright_core::ProcessIdentity;

/// How a recorded identity relates to whatever runs at its PID right now.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IdentityState {
    /// The PID is alive and its start time matches the recording.
    Same,
    /// The PID is alive but started later: the PID was reused.
    Reused,
    /// No process holds the PID right now.
    Gone,
    /// The PID is alive, but a start time is missing on one side, so reuse
    /// cannot be ruled out.
    Unverifiable,
}

/// Captures the identity of `pid` now. `start_time_ms` is `None` when the
/// platform cannot report it (for example the process already exited).
pub fn process_identity(pid: u32) -> ProcessIdentity {
    ProcessIdentity { pid, start_time_ms: start_time_ms(pid), native: None }
}

/// What the OS reports for a PID right now, for callers that hold a PID but no recorded start time.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PidProbe {
    /// No process holds the PID (including PID 0 and values beyond `u32`).
    Absent,
    /// A process holds the PID. `start_ms` is its creation time in Unix milliseconds when
    /// readable (unreadable for protected processes, or one that is exiting).
    Present { start_ms: Option<u64> },
}

/// Probes `pid` without any recorded identity. The caller decides what a creation time means,
/// typically against the time its own record was written. Windows reads liveness with
/// `OpenProcess`/`GetExitCodeProcess` and creation time with `GetProcessTimes`; Unix uses
/// `kill(pid, 0)` and the platform start time.
pub fn probe_pid(pid: u64) -> PidProbe {
    let Ok(pid) = u32::try_from(pid) else {
        return PidProbe::Absent;
    };
    if pid == 0 || !pid_present(pid) {
        return PidProbe::Absent;
    }
    PidProbe::Present { start_ms: start_time_ms(pid) }
}

/// The PID of this process's parent, as the OS reports it now. `None` when the platform does not report one.
/// A caller that must outlive nothing but its own launcher (a lease whose holder is the script that started this
/// command) records the parent, and checks it with [`identity_state`] later.
pub fn parent_pid() -> Option<u32> {
    #[cfg(unix)]
    {
        // SAFETY: getppid has no preconditions and cannot fail.
        Some(unsafe { libc::getppid() } as u32)
    }
    #[cfg(windows)]
    {
        crate::windows::parent_pid(std::process::id())
    }
    #[cfg(not(any(unix, windows)))]
    {
        None
    }
}

/// Compares a recorded identity against the live process at its PID.
pub fn identity_state(recorded: &ProcessIdentity) -> IdentityState {
    if !pid_present(recorded.pid) {
        return IdentityState::Gone;
    }
    let Some(recorded_start) = recorded.start_time_ms else {
        return IdentityState::Unverifiable;
    };
    match start_time_ms(recorded.pid) {
        None => IdentityState::Unverifiable,
        Some(observed) if observed == recorded_start => IdentityState::Same,
        Some(_) => IdentityState::Reused,
    }
}

/// True when the recorded process may still be running. An unknown start time
/// never proves reuse, so it counts as the same process. Only a verified PID
/// reuse, or a PID with no process at all, returns false.
pub fn is_same_process(recorded: &ProcessIdentity) -> bool {
    matches!(identity_state(recorded), IdentityState::Same | IdentityState::Unverifiable)
}

/// The identity string recorded for `pid`: `darwin:<pid>:<ps lstart>` or
/// `linux:<pid>:<starttime>` or `win32:<pid>:<Unix start milliseconds>`.
/// `None` when unreadable; callers must never accept PID alone as proof.
pub fn node_identity_token(pid: u32) -> Option<String> {
    if pid == 0 {
        return None;
    }
    #[cfg(target_os = "macos")]
    {
        darwin_identity_token(pid, false)
    }
    #[cfg(target_os = "linux")]
    {
        let source = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
        let close = source.rfind(')')?;
        let starttime = source[close + 1..].split_whitespace().nth(19)?;
        starttime.bytes().all(|b| b.is_ascii_digit()).then(|| format!("linux:{pid}:{starttime}"))
    }
    #[cfg(windows)]
    {
        start_time_ms(pid).map(|start| format!("win32:{pid}:{start}"))
    }
    #[cfg(not(any(target_os = "macos", target_os = "linux", windows)))]
    {
        None
    }
}

/// `darwin:<pid>:<ps lstart>`, with `lstart` printed in UTC when `utc`, else in this process's time zone.
#[cfg(target_os = "macos")]
fn darwin_identity_token(pid: u32, utc: bool) -> Option<String> {
    let mut command = std::process::Command::new("/bin/ps");
    command.args(["-o", "lstart=", "-p", &pid.to_string()]).env("LC_ALL", "C").env("LANG", "C").stdin(std::process::Stdio::null()).stderr(std::process::Stdio::null());
    if utc {
        command.env("TZ", "UTC0");
    }
    let output = command.output().ok()?;
    let text = String::from_utf8(output.stdout).ok()?;
    let lstart = text.trim();
    (output.status.success() && !lstart.is_empty()).then(|| format!("darwin:{pid}:{lstart}"))
}

/// The identity string of `pid` in the spelling that does not depend on the host's time zone. On macOS `ps` prints `lstart` in the
/// caller's zone, so [`node_identity_token`] of one process reads differently after a time-zone or daylight-saving change (this Mac went
/// from +0530 to +0700 between 2026-11-11 and 2026-11-16); this one is printed in UTC. Linux and Windows identities hold no zone: the same
/// string as [`node_identity_token`].
pub fn node_identity_token_utc(pid: u32) -> Option<String> {
    if pid == 0 {
        return None;
    }
    #[cfg(target_os = "macos")]
    {
        darwin_identity_token(pid, true)
    }
    #[cfg(not(target_os = "macos"))]
    {
        node_identity_token(pid)
    }
}

/// What a recorded identity string (one a gate or a broker wrote) says about the process now at its pid.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IdentityTokenState {
    /// The process's identity, in the UTC spelling or in this host's current zone (what every published gate writes).
    Same,
    /// macOS: the recorded start differs from the process's by exactly a time-zone offset (the same second, a whole number of quarter hours
    /// between 12 h behind and 14 h ahead). This is what a live holder looks like when its gate wrote local time before a zone or
    /// daylight-saving change (this Mac went from +0530 to +0700 during one week). It cannot be told from a reused pid whose new process
    /// started exactly such an interval away, about one start in 900.
    ZoneShifted,
    /// The process reads as another one, or no process holds the pid at all.
    Other,
    /// The process's identity cannot be read at all, which proves nothing. On Windows this means neither the process handle nor the
    /// system process table could be read; a process in another logon session (an ssh session), of another user or at a higher
    /// integrity level that cannot be opened is read from the process table and is never this state while the table is readable.
    Unreadable,
}

/// What the system process table says about a pid, read without any handle to the process.
#[cfg(windows)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum PidStartRead {
    /// A live process holds the pid; its creation time in Unix milliseconds, computed as `GetProcessTimes` does.
    Started(u64),
    /// The table was read and lists no live process with the pid.
    Absent,
    /// The table could not be read or parsed.
    Unknown,
}

/// The state a handle-less read gives for `recorded` at `pid`. The comparison is the exact one the handle path makes: the recorded
/// string against `win32:<pid>:<creation ms>`, with no tolerance, because both read the same kernel creation time.
#[cfg(windows)]
fn state_from_start_read(pid: u32, recorded: &str, read: PidStartRead) -> IdentityTokenState {
    match read {
        PidStartRead::Absent => IdentityTokenState::Other,
        PidStartRead::Unknown => IdentityTokenState::Unreadable,
        PidStartRead::Started(start) if recorded == format!("win32:{pid}:{start}") => IdentityTokenState::Same,
        PidStartRead::Started(_) => IdentityTokenState::Other,
    }
}

/// The state when the process cannot be opened: Windows asks the system process table, which needs no handle to the target. Other
/// hosts have no second source, so the identity stays unreadable.
fn handleless_state(pid: u32, recorded: &str) -> IdentityTokenState {
    #[cfg(windows)]
    {
        state_from_start_read(pid, recorded, crate::windows::start_time_without_handle(pid))
    }
    #[cfg(not(windows))]
    {
        let _ = (pid, recorded);
        IdentityTokenState::Unreadable
    }
}

/// Reads [`IdentityTokenState`] for `recorded` against the process now at `pid`. `Same` and `ZoneShifted` say the holder lives,
/// `Other` says it is gone (no such pid, or another creation time), `Unreadable` says neither method could tell.
pub fn identity_token_state(pid: u32, recorded: &str) -> IdentityTokenState {
    let utc = node_identity_token_utc(pid);
    let local = node_identity_token(pid);
    if utc.is_none() && local.is_none() {
        return handleless_state(pid, recorded);
    }
    if utc.as_deref() == Some(recorded) || local.as_deref() == Some(recorded) {
        return IdentityTokenState::Same;
    }
    #[cfg(target_os = "macos")]
    if utc.as_deref().is_some_and(|utc| differs_by_a_zone_offset(recorded, utc)) {
        return IdentityTokenState::ZoneShifted;
    }
    IdentityTokenState::Other
}

/// Whether `recorded` names the process now at `pid`, for a caller that must never take a doubt for an answer: `Some(true)` the same
/// process, `Some(false)` another one, `None` when it cannot be told (unreadable, or a start a zone offset away). The stale-lock proof uses
/// this: only `Some(false)` frees a lock, so a live gate whose identity was written before a zone change is never declared gone.
pub fn identity_token_matches(pid: u32, recorded: &str) -> Option<bool> {
    match identity_token_state(pid, recorded) {
        IdentityTokenState::Same => Some(true),
        IdentityTokenState::Other => Some(false),
        IdentityTokenState::ZoneShifted | IdentityTokenState::Unreadable => None,
    }
}

/// Whether the process at `pid` is still the holder that wrote `recorded`, for a caller that keeps work running for a live holder: the
/// same process, or one whose recorded start is a zone offset away. The owner check of a running gate job uses this, so a zone or
/// daylight-saving change no longer cancels every job of a live gate within a second, with any gate ever published and no gate change.
/// The cost is the reused pid of [`IdentityTokenState::ZoneShifted`]: for it a job keeps running and a lock stays held until that
/// process exits; nothing is ever freed or started on that doubt.
pub fn identity_token_holds(pid: u32, recorded: &str) -> bool {
    matches!(identity_token_state(pid, recorded), IdentityTokenState::Same | IdentityTokenState::ZoneShifted)
}

/// Whether two `darwin:<pid>:<ps lstart>` strings of one pid name start times a time-zone offset apart: the same second, a whole number of
/// quarter hours, `recorded` between 12 h behind and 14 h ahead of `utc` (every offset in use), and not the same text. Text that is not
/// such a string is never a match.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
fn differs_by_a_zone_offset(recorded: &str, utc: &str) -> bool {
    let (Some((recorded_pid, recorded_at)), Some((utc_pid, utc_at))) = (darwin_token_seconds(recorded), darwin_token_seconds(utc)) else { return false };
    let ahead = recorded_at - utc_at;
    recorded_pid == utc_pid && ahead != 0 && ahead % 900 == 0 && (-12 * 3600..=14 * 3600).contains(&ahead)
}

/// The pid and the start time of a `darwin:<pid>:<ps lstart>` string, the time read as if it were UTC, in seconds since the epoch.
/// `lstart` under the C locale is `Mon Nov 16 19:21:07 2026`.
fn darwin_token_seconds(token: &str) -> Option<(u32, i64)> {
    let rest = token.strip_prefix("darwin:")?;
    let (pid, lstart) = rest.split_once(':')?;
    let pid = pid.parse::<u32>().ok()?;
    let mut words = lstart.split_whitespace();
    let (_weekday, month, day, clock, year) = (words.next()?, words.next()?, words.next()?, words.next()?, words.next()?);
    if words.next().is_some() {
        return None;
    }
    let month = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"].iter().position(|name| *name == month)? as i64 + 1;
    let day = day.parse::<i64>().ok().filter(|day| (1..=31).contains(day))?;
    let year = year.parse::<i64>().ok().filter(|year| (1970..=9999).contains(year))?;
    let mut parts = clock.split(':');
    let (hour, minute, second) = (parts.next()?.parse::<i64>().ok()?, parts.next()?.parse::<i64>().ok()?, parts.next()?.parse::<i64>().ok()?);
    if parts.next().is_some() || !(0..24).contains(&hour) || !(0..60).contains(&minute) || !(0..61).contains(&second) {
        return None;
    }
    // Days since 1970-01-01 of a proleptic Gregorian date (Howard Hinnant's `days_from_civil`).
    let shifted_year = if month <= 2 { year - 1 } else { year };
    let era = shifted_year.div_euclid(400);
    let year_of_era = shifted_year.rem_euclid(400);
    let day_of_year = (153 * (if month > 2 { month - 3 } else { month + 9 }) + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    let days = era * 146_097 + day_of_era - 719_468;
    Some((pid, days * 86_400 + hour * 3_600 + minute * 60 + second))
}

#[cfg(unix)]
pub(crate) fn pid_present(pid: u32) -> bool {
    crate::unix::pid_present(pid)
}

#[cfg(windows)]
pub(crate) fn pid_present(pid: u32) -> bool {
    crate::windows::pid_present(pid)
}

#[cfg(unix)]
pub(crate) fn start_time_ms(pid: u32) -> Option<u64> {
    crate::unix::start_time_ms(pid)
}

#[cfg(windows)]
pub(crate) fn start_time_ms(pid: u32) -> Option<u64> {
    crate::windows::start_time_ms(pid)
}

#[cfg(test)]
mod identity_token_tests {
    use super::*;

    #[test]
    fn a_process_matches_its_identity_in_the_utc_and_in_the_local_spelling() {
        let pid = std::process::id();
        let utc = node_identity_token_utc(pid).expect("this process has a readable identity");
        let local = node_identity_token(pid).expect("this process has a readable identity");
        assert_eq!(identity_token_matches(pid, &utc), Some(true));
        assert_eq!(identity_token_matches(pid, &local), Some(true));
    }

    #[test]
    fn another_identity_at_the_same_pid_is_not_a_match_and_an_unreadable_process_proves_nothing() {
        let pid = std::process::id();
        let other = node_identity_token_utc(pid).unwrap().replace(&format!(":{pid}:"), &format!(":{pid}:not-this-birth "));
        assert_eq!(identity_token_matches(pid, &other), Some(false));
        assert_eq!(identity_token_matches(0, "darwin:0:anything"), None);
    }

    #[cfg(windows)]
    #[test]
    fn a_handleless_read_maps_to_holds_gone_or_unknown() {
        let recorded = "win32:4242:1795000000123";
        // Same pid, same creation time: the holder lives, though its handle could not be opened.
        assert_eq!(state_from_start_read(4242, recorded, PidStartRead::Started(1_795_000_000_123)), IdentityTokenState::Same);
        // Another creation time (a reused pid), a wrong pid in the string and a non-Windows spelling are another process.
        assert_eq!(state_from_start_read(4242, recorded, PidStartRead::Started(1_795_000_000_124)), IdentityTokenState::Other);
        assert_eq!(state_from_start_read(4243, recorded, PidStartRead::Started(1_795_000_000_123)), IdentityTokenState::Other);
        assert_eq!(state_from_start_read(4242, "linux:4242:99", PidStartRead::Started(1_795_000_000_123)), IdentityTokenState::Other);
        // No live process with the pid: gone. A table that could not be read proves nothing.
        assert_eq!(state_from_start_read(4242, recorded, PidStartRead::Absent), IdentityTokenState::Other);
        assert_eq!(state_from_start_read(4242, recorded, PidStartRead::Unknown), IdentityTokenState::Unreadable);
    }

    /// A pid no process holds is gone on every host where it is readable at all, and the live test process holds.
    #[cfg(windows)]
    #[test]
    fn on_windows_a_free_pid_is_gone_and_this_process_holds() {
        let pid = std::process::id();
        let mine = node_identity_token(pid).unwrap();
        assert!(identity_token_holds(pid, &mine));
        assert_eq!(identity_token_state(0xFFFF_FFF0, "win32:4294967280:1"), IdentityTokenState::Other);
        assert!(!identity_token_holds(0xFFFF_FFF0, "win32:4294967280:1"));
        assert_eq!(identity_token_state(0, "win32:0:1"), IdentityTokenState::Unreadable);
    }

    #[test]
    fn a_recorded_start_a_zone_offset_away_is_unknown_and_a_real_difference_is_another_process() {
        let utc = "darwin:7:Mon Nov 16 19:21:07 2026";
        assert_eq!(darwin_token_seconds(utc), Some((7, 1_794_856_867)));
        assert_eq!(darwin_token_seconds("darwin:7:Thu Jan  1 00:00:00 1970"), Some((7, 0)));
        // Written in +01:30, in -07:00, and in +07:00 across midnight: the same instant under another zone.
        for recorded in ["darwin:7:Mon Nov 16 20:51:07 2026", "darwin:7:Mon Nov 16 12:21:07 2026", "darwin:7:Tue Nov 17 02:21:07 2026"] {
            assert!(differs_by_a_zone_offset(recorded, utc), "{recorded}");
        }
        // Seven seconds later, 15 hours ahead (no zone is), another pid, the same text, and text that is not an identity: not a zone offset.
        for recorded in ["darwin:7:Mon Nov 16 19:21:14 2026", "darwin:7:Tue Nov 17 10:21:07 2026", "darwin:8:Mon Nov 16 20:51:07 2026", utc, "darwin:7:not-this-birth", "linux:7:12345"] {
            assert!(!differs_by_a_zone_offset(recorded, utc), "{recorded}");
        }
    }

    /// On macOS the whole function: a holder whose lock was written in another zone is unknown, never another process.
    #[cfg(target_os = "macos")]
    #[test]
    fn a_live_holder_recorded_in_another_zone_is_unknown() {
        let pid = std::process::id();
        let read_in = |zone: &str| {
            let output = std::process::Command::new("/bin/ps").args(["-o", "lstart=", "-p", &pid.to_string()]).env("LC_ALL", "C").env("LANG", "C").env("TZ", zone).output().unwrap();
            format!("darwin:{pid}:{}", String::from_utf8(output.stdout).unwrap().trim())
        };
        // Kiritimati (+14) and Pago Pago (-11): at most one of them is this host's zone, and neither is UTC.
        let answers = [identity_token_matches(pid, &read_in("Pacific/Kiritimati")), identity_token_matches(pid, &read_in("Pacific/Pago_Pago"))];
        assert!(answers.contains(&None), "{answers:?}");
        assert!(!answers.contains(&Some(false)), "{answers:?}"); // The owner check of a running job keeps both: the holder is alive.
        assert!(identity_token_holds(pid, &read_in("Pacific/Kiritimati")) && identity_token_holds(pid, &read_in("Pacific/Pago_Pago")));
        // A start seven seconds away is another process for every caller.
        let utc = node_identity_token_utc(pid).unwrap();
        let clock = utc.split_whitespace().nth(3).unwrap().to_owned();
        let second: u32 = clock[6..8].parse().unwrap();
        let moved = utc.replace(&clock, &format!("{}{:02}", &clock[..6], (second + 7) % 60));
        assert_eq!(identity_token_state(pid, &moved), IdentityTokenState::Other, "{moved}");
        assert!(!identity_token_holds(pid, &moved));
        assert_eq!(identity_token_matches(pid, &moved), Some(false));
    }

    /// The UTC spelling is what `ps` prints under `TZ=UTC0` whatever zone this process runs in: a caller in another zone reads the same string.
    #[cfg(target_os = "macos")]
    #[test]
    fn the_utc_spelling_does_not_depend_on_the_callers_time_zone() {
        let pid = std::process::id();
        let read_in = |zone: &str| {
            let output = std::process::Command::new("/bin/ps").args(["-o", "lstart=", "-p", &pid.to_string()]).env("LC_ALL", "C").env("LANG", "C").env("TZ", zone).output().unwrap();
            format!("darwin:{pid}:{}", String::from_utf8(output.stdout).unwrap().trim())
        };
        // Two zones 90 minutes apart print different local strings for one process: the fault the UTC spelling removes.
        assert_ne!(read_in("Asia/Kolkata"), read_in("Asia/Bangkok"));
        assert_eq!(node_identity_token_utc(pid).unwrap(), read_in("UTC0"));
    }
}
