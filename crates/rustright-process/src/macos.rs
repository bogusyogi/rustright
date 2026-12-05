//! macOS resource telemetry: libproc process-group listing, `proc_pid_rusage`
//! physical-footprint sampling, and reclaimable-aware host memory via
//! `host_statistics64`. Note that `ri_user_time`/`ri_system_time` are mach absolute ticks, so
//! they are converted with `mach_timebase_info` rather than read as nanoseconds.

use crate::lineage::{lineage_candidate, LineageRead, LineageRow};
use crate::unix::{Member, NativeTarget};
use serde_json::{json, Value};
use std::collections::HashMap;
use std::io;
use std::sync::{Arc, OnceLock};

extern "C" {
    fn mach_port_deallocate(task: libc::mach_port_t, name: libc::mach_port_t) -> libc::kern_return_t;
}

const PARENT_WALK_LIMIT: usize = 1024;

fn pid_t_of(pid: u32) -> io::Result<libc::pid_t> {
    libc::pid_t::try_from(pid).map_err(|_| io::Error::from(io::ErrorKind::InvalidInput))
}

/// `proc_pidinfo(PROC_PIDTBSDINFO)`; `NotFound` when the process has gone.
pub(crate) fn bsd_info(pid: u32) -> io::Result<libc::proc_bsdinfo> {
    let pid = pid_t_of(pid)?;
    // SAFETY: proc_bsdinfo is plain old data; zero is a valid bit pattern.
    let mut info: libc::proc_bsdinfo = unsafe { std::mem::zeroed() };
    let size = std::mem::size_of::<libc::proc_bsdinfo>() as libc::c_int;
    // SAFETY: the buffer is exactly `size` bytes and lives for the call.
    let written = unsafe { libc::proc_pidinfo(pid, libc::PROC_PIDTBSDINFO, 0, (&mut info as *mut libc::proc_bsdinfo).cast(), size) };
    if written == size {
        Ok(info)
    } else {
        Err(io::Error::from(io::ErrorKind::NotFound))
    }
}

/// `proc_pidinfo` flavor `PROC_PIDT_BSDINFOWITHUNIQID`: BSD facts and the kernel's unique identity from one process reference.
const PROC_PIDT_BSDINFOWITHUNIQID: libc::c_int = 18;

// Layout & flavor are pinned by Apple's xnu/bsd/sys/proc_info.h (`proc_uniqidentifierinfo`, `proc_bsdinfowithuniqid`).
#[repr(C)]
struct UniqueIdentifierInfo {
    uuid: [u8; 16],
    /// Assigned once per process incarnation: it survives `exec` and is never given to a reused pid.
    unique_id: u64,
    parent_unique_id: u64,
    /// Changes on every `exec`, so it names an image, not a process. Only the signal call takes it, and it is read right before.
    pid_version: i32,
    parent_pid_version: i32,
    reserved: [u64; 2],
}

#[repr(C)]
struct BsdInfoWithUniqueId {
    bsd: libc::proc_bsdinfo,
    unique: UniqueIdentifierInfo,
}

/// One kernel read of `pid`: BSD facts and unique identity together. `ESRCH` when the process has gone. A zombie is described too.
fn native_info(pid: u32) -> io::Result<BsdInfoWithUniqueId> {
    let raw = pid_t_of(pid)?;
    // SAFETY: both structs are plain old data; zero is a valid bit pattern.
    let mut info: BsdInfoWithUniqueId = unsafe { std::mem::zeroed() };
    let size = std::mem::size_of::<BsdInfoWithUniqueId>() as libc::c_int;
    // SAFETY: errno is thread-local and writable.
    unsafe { *libc::__error() = 0 };
    // Flavor 18 returns BSD facts & unique identity from one kernel process reference;
    // arg=1 includes zombies, which remain the contained tree's identity anchor.
    // SAFETY: `info` is a writable buffer of exactly `size` bytes.
    let written = unsafe { libc::proc_pidinfo(raw, PROC_PIDT_BSDINFOWITHUNIQID, 1, (&mut info as *mut BsdInfoWithUniqueId).cast(), size) };
    if written != size {
        let error = io::Error::last_os_error();
        // A process that has gone answers ESRCH, or fills nothing and sets no errno (as `owned_identity::describe` reads it).
        return Err(match error.raw_os_error() {
            Some(libc::ESRCH) | Some(0) | None if written <= 0 => io::Error::from_raw_os_error(libc::ESRCH),
            _ => error,
        });
    }
    if info.bsd.pbi_pid != pid || info.unique.unique_id == 0 {
        return Err(io::Error::other("process-native-identity-unreadable"));
    }
    Ok(info)
}

#[repr(C)]
struct AuditToken {
    val: [u32; 8],
}

extern "C" {
    fn proc_signal_with_audittoken(token: *mut AuditToken, signal: libc::c_int) -> libc::c_int;
}

/// How often `signal_target` re-reads a process whose `exec` landed between its identity read and the signal.
const SIGNAL_ATTEMPTS: usize = 8;

/// Sends `signal` to the process `target` captured, and to no other. `ESRCH` when it has gone.
///
/// The kernel resolves pid and `pid_version` under one process reference, so the version must be the process's current one. An `exec` changes
/// it while `unique_id` stays, so it is read now, right before the call, and only after `unique_id` is confirmed. A reused pid has another
/// `unique_id` and is refused; an `exec` that lands between the read and the call answers `ESRCH`, and the read is repeated.
pub(crate) fn signal_target(pid: u32, target: &NativeTarget, signal: i32) -> io::Result<()> {
    for _ in 0..SIGNAL_ATTEMPTS {
        let info = native_info(pid)?;
        if info.unique.unique_id != target.unique_id || info.bsd.pbi_status == libc::SZOMB {
            // Another process holds the pid now, or the target has exited and only awaits its reaper: nothing to signal.
            return Err(io::Error::from_raw_os_error(libc::ESRCH));
        }
        // SAFETY: AuditToken is plain old data; zero is a valid bit pattern.
        let mut token: AuditToken = unsafe { std::mem::zeroed() };
        token.val[5] = pid;
        token.val[7] = info.unique.pid_version as u32;
        // This API returns errno itself; it atomically resolves pid & pidversion under
        // the kernel process reference. Reading start time then kill(pid) cannot do that.
        // SAFETY: `token` is a live, writable audit token; the call reads it and returns an errno value.
        let error = unsafe { proc_signal_with_audittoken(&mut token, signal) };
        match error {
            0 => return Ok(()),
            // The process exec'd (new pid_version) or exited since the read: read it again.
            libc::ESRCH => {}
            other => return Err(io::Error::from_raw_os_error(other)),
        }
    }
    Err(io::Error::other("process-member-identity-unverified"))
}

/// Whether `pid` still names the process `target` captured: the same `unique_id` (stable across `exec`, different for a reused pid).
pub(crate) fn target_present(pid: u32, target: &NativeTarget) -> io::Result<bool> {
    match native_info(pid) {
        Ok(info) => Ok(info.unique.unique_id == target.unique_id),
        Err(error) if error.raw_os_error() == Some(libc::ESRCH) => Ok(false),
        Err(error) => Err(error),
    }
}

pub(crate) fn start_us(info: &libc::proc_bsdinfo) -> u64 {
    info.pbi_start_tvsec * 1_000_000 + info.pbi_start_tvusec
}

/// `PROC_PGRP_ONLY` for `proc_listpids`: only processes in the given group.
const PROC_PGRP_ONLY: u32 = 2;

/// `PROC_UID_ONLY` for `proc_listpids`: only processes owned by the given user.
const PROC_UID_ONLY: u32 = 4;

/// PIDs matching one `proc_listpids` filter. `proc_listpids` reports bytes; `proc_listpgrppids` reports a
/// PID count, so this uses the byte-sized form.
fn list_pids(kind: u32, value: u32) -> io::Result<Vec<libc::pid_t>> {
    let width = std::mem::size_of::<libc::pid_t>();
    // SAFETY: a null buffer with size 0 asks libproc for the required byte count.
    let probe = unsafe { libc::proc_listpids(kind, value, std::ptr::null_mut(), 0) };
    if probe < 0 {
        return Err(io::Error::last_os_error());
    }
    if probe == 0 {
        return Ok(Vec::new());
    }
    let mut capacity = probe as usize / width + 16;
    loop {
        let mut buffer: Vec<libc::pid_t> = vec![0; capacity];
        // SAFETY: the buffer holds `capacity` pid_t values, and that byte count is passed.
        let bytes = unsafe { libc::proc_listpids(kind, value, buffer.as_mut_ptr().cast(), (capacity * width) as libc::c_int) };
        if bytes < 0 {
            return Err(io::Error::last_os_error());
        }
        let count = bytes as usize / width;
        if count < capacity {
            buffer.truncate(count);
            buffer.retain(|pid| *pid > 0);
            return Ok(buffer);
        }
        capacity *= 2;
    }
}

/// The facts about one live process, or `None` when it has gone or its session cannot be read.
fn member_of(pid: libc::pid_t) -> Option<Member> {
    member(pid as u32).ok().flatten()
}

/// How often `member` re-reads a process that changed under the read, and the pause between reads. A process that is mid-exit answers
/// `getsid` with `ESRCH` while its status is not yet a zombie's; it is a zombie or gone within milliseconds.
const MEMBER_READ_ATTEMPTS: usize = 8;
const MEMBER_READ_PAUSE: std::time::Duration = std::time::Duration::from_millis(2);

/// One process's current facts and the native identity that signals it, or `Ok(None)` when it has verifiably gone. A live process whose
/// facts cannot be read is `Err`, never `None`.
///
/// The session lookup sits between two identity reads of the same process, so a pid that changed hands meanwhile cannot splice another
/// process's facts onto this one: `unique_id` is stable across `exec`, so the same `unique_id` on both reads is the same process (its second,
/// newer facts are used), a different one means the process read first has gone, and `ESRCH` on the second read means the same.
pub(crate) fn member(pid: u32) -> io::Result<Option<Member>> {
    let raw = pid_t_of(pid)?;
    for attempt in 0..MEMBER_READ_ATTEMPTS {
        if attempt > 0 {
            std::thread::sleep(MEMBER_READ_PAUSE);
        }
        let first = match native_info(pid) {
            Ok(info) => info,
            Err(error) if error.raw_os_error() == Some(libc::ESRCH) => return Ok(None),
            Err(error) => return Err(error),
        };
        // SAFETY: getsid takes a plain pid and returns a value.
        let session = unsafe { libc::getsid(raw) };
        let session_error = if session < 1 { Some(io::Error::last_os_error()) } else { None };
        let second = match native_info(pid) {
            Ok(info) => info,
            Err(error) if error.raw_os_error() == Some(libc::ESRCH) => return Ok(None),
            Err(error) => return Err(error),
        };
        if second.unique.unique_id != first.unique.unique_id {
            return Ok(None);
        }
        let zombie = second.bsd.pbi_status == libc::SZOMB;
        if let Some(error) = session_error {
            // getsid cannot describe a zombie on every Darwin version. A zombie never gets signalled; keep it in
            // census with its root/group identity.
            if !zombie {
                if error.raw_os_error() == Some(libc::ESRCH) {
                    // Alive by the second read, yet getsid saw it going: it is mid-exit. Look again and classify it.
                    continue;
                }
                return Err(error);
            }
        }
        let target = Arc::new(NativeTarget { unique_id: second.unique.unique_id });
        return Ok(Some(Member {
            pid,
            ppid: second.bsd.pbi_ppid,
            pgid: second.bsd.pbi_pgid,
            session: if session > 0 { session as u32 } else { second.bsd.pbi_pgid },
            uid: second.bsd.pbi_uid,
            zombie,
            start_us: start_us(&second.bsd),
            target: Some(target),
        }));
    }
    Err(io::Error::other("process-member-changed-during-census"))
}

/// Every process whose process group is `pgid`, read through libproc. Fallible by the census contract: a live process that cannot be read is `Err`.
pub(crate) fn list_group(pgid: u32) -> io::Result<Vec<Member>> {
    let mut rows = Vec::new();
    for pid in list_pids(PROC_PGRP_ONLY, pgid)? {
        if let Some(row) = member(pid as u32)? {
            if row.pgid == pgid {
                rows.push(row);
            }
        }
    }
    Ok(rows)
}

/// Every readable process whose process group is `pgid`, for telemetry: a process that cannot be read is left out (the ownership proofs use
/// the fallible [`list_group`]).
fn list_group_lenient(pgid: u32) -> io::Result<Vec<Member>> {
    Ok(list_pids(PROC_PGRP_ONLY, pgid)?.into_iter().filter_map(member_of).filter(|member| member.pgid == pgid).collect())
}

/// Every process of user `uid` whose session is `session`. A job's root leads its own session, so this also
/// finds a descendant that moved to another process group (which `list_group` no longer sees). A descendant
/// that started a new session is not found.
pub(crate) fn list_session(session: u32, uid: u32) -> io::Result<Vec<Member>> {
    let Ok(wanted) = libc::pid_t::try_from(session) else { return Ok(Vec::new()) };
    Ok(list_pids(PROC_UID_ONLY, uid)?
        .into_iter()
        // One cheap call per process first: this runs on every poll of a stopping tree, over every process
        // the user owns, and almost none of them is in the session.
        // SAFETY: getsid takes a plain pid and returns a value.
        .filter(|pid| unsafe { libc::getsid(*pid) } == wanted)
        .filter_map(member_of)
        .filter(|member| member.session == session && member.uid == uid)
        .collect())
}

/// Fallible `list_session` for ownership proofs. A process that has verifiably gone (`ESRCH`, or no longer present) is skipped;
/// a live process whose session or details cannot be read, or an unrepresentable session id, makes the listing `Err`, so an
/// unreadable survivor is never read as absent.
pub(crate) fn list_session_strict(session: u32, uid: u32) -> io::Result<Vec<Member>> {
    pid_t_of(session)?;
    Ok(list_user_strict(uid)?.into_iter().filter(|row| row.session == session).collect())
}

/// Every process of user `uid`, whatever its session or group, for the persisted-tree proof's lineage walk and escape check
/// (a descendant that started its own session is not in `list_session_strict`). Same failure contract: a process that has
/// verifiably gone is skipped; a live process whose session or details cannot be read makes the whole listing `Err`, so an
/// unreadable process is never read as absent.
pub(crate) fn list_user_strict(uid: u32) -> io::Result<Vec<Member>> {
    let mut rows = Vec::new();
    for pid in list_pids(PROC_UID_ONLY, uid)? {
        if let Some(row) = member(pid as u32)? {
            if row.uid == uid {
                rows.push(row);
            }
        }
    }
    Ok(rows)
}

/// Cumulative `RUSAGE_INFO_V4` for one process, or `None` when it cannot be read.
/// A live process that carries a job's environment marker.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Marked {
    pub member: Member,
    pub command: String,
    pub memory_bytes: u64,
}

/// `KERN_PROCARGS2` for one process into `buffer`; the number of bytes written, or the OS error number
/// (`None` when there was none to read) when the process has gone, is denied, or is caught mid-exec.
fn procargs(pid: u32, buffer: &mut [u8]) -> Result<usize, Option<i32>> {
    let Some(pid) = libc::c_int::try_from(pid).ok() else { return Err(Some(libc::EINVAL)) };
    let mut mib = [libc::CTL_KERN, libc::KERN_PROCARGS2, pid];
    let mut size = buffer.len();
    // SAFETY: `mib` names three integers, `buffer` is writable for `size` bytes and `size` is updated in place.
    let rc = unsafe { libc::sysctl(mib.as_mut_ptr(), 3, buffer.as_mut_ptr().cast(), &mut size, std::ptr::null_mut(), 0) };
    if rc != 0 {
        return Err(io::Error::last_os_error().raw_os_error());
    }
    if size <= buffer.len() {
        Ok(size)
    } else {
        Err(None)
    }
}

/// The executable path of a `KERN_PROCARGS2` block when its environment holds the exact entry `marker`
/// (`NAME=value`). Layout: argc, executable path, NUL padding, argc argument strings, environment strings.
fn marked_executable(block: &[u8], marker: &[u8]) -> Option<String> {
    let argc = usize::try_from(i32::from_ne_bytes(block.get(..4)?.try_into().ok()?)).ok()?;
    let rest = &block[4..];
    let path_end = rest.iter().position(|byte| *byte == 0)?;
    let mut position = path_end;
    while rest.get(position) == Some(&0) {
        position += 1;
    }
    for _ in 0..argc {
        position += rest.get(position..)?.iter().position(|byte| *byte == 0)? + 1;
    }
    while position < rest.len() {
        let tail = &rest[position..];
        let end = tail.iter().position(|byte| *byte == 0).unwrap_or(tail.len());
        if end == 0 {
            break;
        }
        if &tail[..end] == marker {
            return Some(String::from_utf8_lossy(&rest[..path_end]).into_owned());
        }
        position += end + 1;
    }
    None
}

/// A missing environment cannot prove that a process lacks a job marker.
fn environment_visible(block: &[u8]) -> bool {
    let Some(argc) = block.get(..4).and_then(|n| <[u8; 4]>::try_from(n).ok()).and_then(|n| usize::try_from(i32::from_ne_bytes(n)).ok()) else { return false };
    let rest = &block[4..];
    let Some(mut position) = rest.iter().position(|byte| *byte == 0) else { return false };
    while rest.get(position) == Some(&0) {
        position += 1;
    }
    for _ in 0..argc {
        let Some(end) = rest.get(position..).and_then(|s| s.iter().position(|byte| *byte == 0)) else { return false };
        position += end + 1;
    }
    rest.get(position).is_some_and(|byte| *byte != 0)
}

/// What a scan saw of one process whose environment (or member facts) could not be read.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Observed {
    /// The OS error of the failed read, when there was one.
    read_errno: Option<i32>,
    /// `(zombie, uid)` from `proc_pidinfo`, or `None` when that could not be read either.
    info: Option<(bool, u32)>,
    /// Outcome of `kill(pid, 0)`, consulted only when `info` is `None`: the OS error number on failure.
    signal: Result<(), i32>,
    /// Whether the process was still in the user's process list when it was last looked up.
    listed: bool,
}

/// How an unreadable process affects the scan.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Verdict {
    /// It exited between listing and inspection (or left the list): it cannot carry the marker any more.
    Vanished,
    /// It is a zombie or belongs to another user: it cannot carry the marker of a live job of `uid`.
    Harmless,
    /// It is alive, ours and unread (denied, or caught mid-exec): it could carry the marker, so the scan is
    /// incomplete until it can be read.
    Pending,
}

/// Classifies one unreadable process. Only a process that is alive, owned by `uid` and still unread
/// stays `Pending`; everything else is dropped rather than failing the whole scan.
fn classify(observed: &Observed, uid: u32) -> Verdict {
    if !observed.listed || observed.read_errno == Some(libc::ESRCH) {
        return Verdict::Vanished;
    }
    match observed.info {
        Some((zombie, owner)) if zombie || owner != uid => Verdict::Harmless,
        Some(_) => Verdict::Pending,
        None => match observed.signal {
            Err(errno) if errno == libc::ESRCH => Verdict::Vanished,
            _ => Verdict::Pending,
        },
    }
}

/// The leading fields of `extern_proc`, the first member of the `kinfo_proc` row `sysctl KERN_PROC_PID` returns
/// (the libc crate carries no `kinfo_proc` for Apple targets). Only `p_stat` is read: 64-bit layout, `p_un` 16
/// bytes, two pointers, `p_flag`, then `p_stat` at offset 36. `zombie_by_sysctl`'s test checks it on a real zombie.
#[repr(C)]
struct ExternProcPrefix {
    p_un: [u8; 16],
    p_vmspace: *mut libc::c_void,
    p_sigacts: *mut libc::c_void,
    p_flag: libc::c_int,
    p_stat: libc::c_char,
}

/// Whether the process table lists `pid` as a zombie (`SZOMB`); `None` when it has no row for it or the table
/// could not be read. `proc_pidinfo` answers ESRCH for a zombie (it has no task any more) while `kill(pid, 0)`
/// still succeeds, so this is the one lookup that tells a zombie from a live, unreadable process.
fn zombie_by_sysctl(pid: libc::pid_t) -> Option<bool> {
    let mut mib = [libc::CTL_KERN, libc::KERN_PROC, libc::KERN_PROC_PID, pid];
    let mut size: libc::size_t = 0;
    // SAFETY: `mib` names four integers; a null buffer with `size` 0 asks for the row's size.
    if unsafe { libc::sysctl(mib.as_mut_ptr(), 4, std::ptr::null_mut(), &mut size, std::ptr::null_mut(), 0) } != 0 {
        return None;
    }
    let mut row = vec![0u8; size.max(1)];
    // SAFETY: `row` is writable for `size` bytes and `size` is updated in place to the bytes written.
    if unsafe { libc::sysctl(mib.as_mut_ptr(), 4, row.as_mut_ptr().cast(), &mut size, std::ptr::null_mut(), 0) } != 0 {
        return None;
    }
    if size < std::mem::size_of::<ExternProcPrefix>() {
        return None; // no row: the process is gone
    }
    // SAFETY: the row holds at least a full prefix and the read is unaligned.
    let prefix = unsafe { std::ptr::read_unaligned(row.as_ptr().cast::<ExternProcPrefix>()) };
    Some(u32::from(prefix.p_stat as u8) == libc::SZOMB)
}

/// Looks at an unreadable process again and classifies it.
fn verdict_for(pid: libc::pid_t, read_errno: Option<i32>, listed: bool, uid: u32) -> Verdict {
    let info = bsd_info(pid as u32)
        .ok()
        .map(|info| (info.pbi_status == libc::SZOMB, info.pbi_uid))
        // A zombie has no task, so proc_pidinfo fails for it (ESRCH) while kill(pid, 0) succeeds: without the
        // process table it stayed Pending and one zombie of any app of the user's (2026-10-27: a Codex daemon's
        // child) held every scan on the host incomplete. A zombie is harmless whoever owned it.
        .or_else(|| zombie_by_sysctl(pid).filter(|zombie| *zombie).map(|zombie| (zombie, uid)));
    let signal = if info.is_some() {
        Ok(())
    } else {
        // SAFETY: kill with signal 0 only checks for existence and permission.
        let rc = unsafe { libc::kill(pid, 0) };
        if rc == 0 {
            Ok(())
        } else {
            Err(io::Error::last_os_error().raw_os_error().unwrap_or(0))
        }
    };
    classify(&Observed { read_errno, info, signal, listed }, uid)
}

/// Inspects one listed process for `marker`, recording a match in `found`. `true` when the process is alive,
/// ours and could not be read, so the scan is still incomplete for it.
fn inspect(pid: libc::pid_t, uid: u32, marker: &[u8], buffer: &mut [u8], listed: bool, found: &mut Vec<Marked>, strict: bool) -> bool {
    let size = match procargs(pid as u32, buffer) {
        Ok(size) => size,
        Err(errno) => return verdict_for(pid, errno, listed, uid) == Verdict::Pending,
    };
    if strict && !environment_visible(&buffer[..size]) {
        return verdict_for(pid, None, listed, uid) == Verdict::Pending;
    }
    let Some(command) = marked_executable(&buffer[..size], marker) else { return false };
    match member_of(pid) {
        Some(member) if !member.zombie && member.uid == uid => {
            let memory_bytes = rusage(member.pid).map_or(0, |usage| usage.ri_phys_footprint);
            found.push(Marked { member, command, memory_bytes });
            false
        }
        Some(_) => false,
        None => verdict_for(pid, None, listed, uid) == Verdict::Pending,
    }
}

/// Replaces this process image with `program` (same pid, session, process group and inherited descriptors)
/// and disclaims macOS responsibility for it, so privacy checks such as Local Network treat the new image
/// as its own responsible process instead of attributing it to the app this process was started from. Only
/// returns on failure. `responsibility_spawnattrs_setdisclaim` is a libsystem export (macOS 10.14+) used by
/// Chromium and LLDB for the same purpose.
pub fn exec_disclaimed(program: &std::ffi::OsStr, args: &[std::ffi::OsString]) -> io::Error {
    use std::ffi::CString;
    use std::os::unix::ffi::OsStrExt;
    extern "C" {
        fn responsibility_spawnattrs_setdisclaim(attrs: *mut libc::posix_spawnattr_t, disclaim: libc::c_int) -> libc::c_int;
    }
    let Ok(path) = CString::new(program.as_bytes()) else { return io::Error::new(io::ErrorKind::InvalidInput, "program has a NUL byte") };
    let mut owned = vec![path.clone()];
    for arg in args {
        match CString::new(arg.as_bytes()) {
            Ok(arg) => owned.push(arg),
            Err(_) => return io::Error::new(io::ErrorKind::InvalidInput, "argument has a NUL byte"),
        }
    }
    let mut argv: Vec<*mut libc::c_char> = owned.iter().map(|arg| arg.as_ptr().cast_mut()).collect();
    argv.push(std::ptr::null_mut());
    // SAFETY: attr is initialised before use and destroyed on the failure path; argv and path outlive the
    // call; the environment pointer comes from _NSGetEnviron, which is valid for the life of the process.
    unsafe {
        let mut attr: libc::posix_spawnattr_t = std::ptr::null_mut();
        let rc = libc::posix_spawnattr_init(&mut attr);
        if rc != 0 {
            return io::Error::from_raw_os_error(rc);
        }
        let mut rc = libc::posix_spawnattr_setflags(&mut attr, libc::POSIX_SPAWN_SETEXEC as libc::c_short);
        if rc == 0 {
            rc = responsibility_spawnattrs_setdisclaim(&mut attr, 1);
        }
        if rc == 0 {
            let mut pid: libc::pid_t = 0;
            rc = libc::posix_spawn(&mut pid, path.as_ptr(), std::ptr::null(), &attr, argv.as_ptr(), *libc::_NSGetEnviron() as *const *mut libc::c_char);
        }
        libc::posix_spawnattr_destroy(&mut attr);
        io::Error::from_raw_os_error(rc)
    }
}

/// Every live process of `uid` whose environment holds `marker`, this process excluded. Read-only.
/// `Err` when the scan is incomplete: the process list could not be read, or a live process of `uid` that could
/// carry the marker could not be inspected. An empty `Ok` therefore means every such process was read and none
/// matched. `since_ms`: when the marker was first set (the job root's start). A process that started before it
/// cannot have inherited the marker, so it never makes the scan incomplete; on a busy Mac some processes stay
/// unreadable for good (macOS hides the environment of Apple platform binaries), and every scan failed on them
/// (rustright#136).
pub(crate) fn marked_processes(marker: &[u8], uid: u32, since_ms: Option<u64>) -> Result<Vec<Marked>, String> {
    marked_processes_mode(marker, uid, since_ms, None)
}

pub(crate) fn marked_processes_strict(marker: &[u8], uid: u32, since_ms: Option<u64>, anchors: &crate::LineageAnchors) -> Result<Vec<Marked>, String> {
    marked_processes_mode(marker, uid, since_ms, Some(anchors))
}

fn marked_processes_mode(marker: &[u8], uid: u32, since_ms: Option<u64>, strict: Option<&crate::LineageAnchors>) -> Result<Vec<Marked>, String> {
    // Process churn on a busy host can leave one scan incomplete; a second, fresh scan almost always is not.
    match scan_marked(marker, uid, since_ms, strict) {
        Ok(found) => Ok(found),
        Err(_) => {
            std::thread::sleep(std::time::Duration::from_millis(50));
            scan_marked(marker, uid, since_ms, strict)
        }
    }
}

/// `PROC_FLAG_TRACED` in `pbi_flags` (`<sys/proc_info.h>`): a traced process's `ppid` is its tracer, not its parent.
const PROC_FLAG_TRACED: u32 = 0x2;

/// `PROC_PIDCOALITIONINFO`: the flavor of `proc_pidinfo` that reads [`CoalitionInfo`]. Private in the SDK (xnu
/// `bsd/sys/proc_info_private.h`); a changed layout fails closed (a wrong size is no answer).
const PROC_PIDCOALITIONINFO: libc::c_int = 20;

/// `COALITION_TYPE_RESOURCE`, the index of the resource coalition in [`CoalitionInfo`].
const COALITION_TYPE_RESOURCE: usize = 0;

/// xnu's `struct proc_pidcoalitioninfo`: one id per coalition type (resource, jetsam), then reserved words, kept for
/// the layout.
#[repr(C)]
#[allow(dead_code)]
struct CoalitionInfo {
    coalition_id: [u64; 2],
    reserved: [u64; 3],
}

/// The resource coalition of `pid`, the process that started at `started_us`: its start is read before and after
/// the coalition, and both must be `started_us`, so a reused pid gives no answer. `None` when it cannot be read.
fn resource_coalition(pid: u32, started_us: u64) -> Option<u64> {
    let same = || bsd_info(pid).is_ok_and(|info| start_us(&info) == started_us);
    if !same() {
        return None;
    }
    let raw = pid_t_of(pid).ok()?;
    // SAFETY: the struct is plain old data; zero is a valid bit pattern.
    let mut info: CoalitionInfo = unsafe { std::mem::zeroed() };
    let size = std::mem::size_of::<CoalitionInfo>() as libc::c_int;
    // SAFETY: the buffer is exactly `size` bytes and lives for the call.
    let written = unsafe { libc::proc_pidinfo(raw, PROC_PIDCOALITIONINFO, 0, (&mut info as *mut CoalitionInfo).cast(), size) };
    let id = info.coalition_id[COALITION_TYPE_RESOURCE];
    (written == size && id != 0 && same()).then_some(id)
}

/// See [`crate::job_coalition`]: the root's coalition when it is alive and the one recorded, else this process's own.
pub(crate) fn job_coalition(root_pid: u32, root_start_ms: Option<u64>) -> Option<u64> {
    match bsd_info(root_pid) {
        Ok(info) => {
            let started = start_us(&info);
            let recorded = root_start_ms.is_some_and(|ms| (started / 1000).abs_diff(ms) <= 1);
            recorded.then(|| resource_coalition(root_pid, started)).flatten()
        }
        // The root is gone: it inherited this process's coalition and could not leave it.
        Err(_) => {
            let own = std::process::id();
            resource_coalition(own, start_us(&bsd_info(own).ok()?))
        }
    }
}

/// The kernel's row for `pid`, read with `proc_pidinfo(PROC_PIDTBSDINFO)`, `getsid` and its resource coalition.
fn lineage_read(pid: u32) -> LineageRead {
    match bsd_info(pid) {
        Ok(info) => {
            // SAFETY: getsid takes a plain pid and returns a value.
            let session = libc::pid_t::try_from(pid).ok().map(|pid| unsafe { libc::getsid(pid) }).filter(|session| *session > 0).map(|session| session as u32);
            let started = start_us(&info);
            LineageRead::Row(LineageRow {
                pid,
                ppid: info.pbi_ppid,
                start_us: started,
                session,
                pgid: info.pbi_pgid,
                traced: info.pbi_flags & PROC_FLAG_TRACED != 0,
                coalition: resource_coalition(pid, started),
            })
        }
        Err(_) => {
            let Ok(raw) = libc::pid_t::try_from(pid) else { return LineageRead::Unreadable };
            // SAFETY: kill with signal 0 only checks for existence and permission.
            if unsafe { libc::kill(raw, 0) } != 0 && io::Error::last_os_error().raw_os_error() == Some(libc::ESRCH) {
                LineageRead::Vanished
            } else {
                LineageRead::Unreadable
            }
        }
    }
}

/// The lineage rule (`crate::lineage`) against the live process table; a process that cannot be read itself is a
/// candidate.
fn lineage_candidate_pid(pid: libc::pid_t, anchors: &crate::LineageAnchors, since_ms: Option<u64>) -> bool {
    match lineage_read(pid as u32) {
        LineageRead::Row(row) => lineage_candidate(&row, anchors, since_ms.map(|ms| ms.saturating_mul(1000)), &mut lineage_read),
        LineageRead::Vanished => false,
        LineageRead::Unreadable => true,
    }
}

/// Whether `pid` provably started before `since_ms`. Exact: a process the marker reached was spawned after the
/// marker was set, so it started at or after the root. Unknown (its info cannot be read) is never "before".
/// Both times are the kernel's wall-clock start times, so only a backward clock step between the root's start and a
/// descendant's could misplace an unreadable descendant; a readable one is always inspected.
fn started_before(pid: libc::pid_t, since_ms: Option<u64>) -> bool {
    let Some(since_ms) = since_ms else { return false };
    bsd_info(pid as u32).is_ok_and(|info| start_us(&info) < since_ms.saturating_mul(1000))
}

/// One scan; see [`marked_processes`]. A process that exited (or left the list, or became a zombie or
/// another user's) between listing and inspection is dropped; one that is alive, ours and unreadable fails
/// the scan once its re-reads are exhausted.
fn scan_marked(marker: &[u8], uid: u32, since_ms: Option<u64>, anchors: Option<&crate::LineageAnchors>) -> Result<Vec<Marked>, String> {
    let strict = anchors.is_some();
    // Strict: an unread process counts only while its lineage can reach the job (rustright#186).
    let may_carry = |pid: libc::pid_t| anchors.is_none_or(|anchors| lineage_candidate_pid(pid, anchors, since_ms));
    // One megabyte is macOS's `ARG_MAX`; the buffer is reused for every process.
    let mut buffer = vec![0u8; 1024 * 1024];
    let own = std::process::id();
    let mut found = Vec::new();
    let mut unreadable = Vec::new();
    let pids = list_pids(PROC_UID_ONLY, uid).map_err(|error| format!("the process list could not be read: {error}"))?;
    // libproc's wrapper turns a failed `__proc_info` into 0, so an empty or short list can be a failure. When
    // scanning our own user, this process must be listed; if it is not, the list is not a complete one.
    // SAFETY: getuid has no preconditions.
    if uid == unsafe { libc::getuid() } && !pids.iter().any(|pid| *pid as u32 == own) {
        let errno = io::Error::last_os_error();
        return Err(format!("the process list did not include this process ({} entries; last OS error: {errno})", pids.len()));
    }
    for pid in pids {
        if pid as u32 == own {
            continue;
        }
        if inspect(pid, uid, marker, &mut buffer, true, &mut found, strict) && !started_before(pid, since_ms) && may_carry(pid) {
            unreadable.push(pid);
        }
    }
    // A process caught mid-exec is briefly unreadable; on a busy host one always is. Look again before
    // calling the scan incomplete, and drop any that has left the process list in the meantime.
    for _ in 0..20 {
        if unreadable.is_empty() {
            break;
        }
        std::thread::sleep(std::time::Duration::from_millis(10));
        // If the list cannot be re-read, every pending pid is treated as still listed (fail closed).
        let listed: Option<std::collections::HashSet<libc::pid_t>> = list_pids(PROC_UID_ONLY, uid).ok().map(|pids| pids.into_iter().collect());
        unreadable.retain(|&pid| {
            let still_listed = listed.as_ref().is_none_or(|listed| listed.contains(&pid));
            inspect(pid, uid, marker, &mut buffer, still_listed, &mut found, strict) && may_carry(pid)
        });
    }
    if !unreadable.is_empty() {
        unreadable.truncate(20);
        return Err(format!("live processes could not be inspected: {unreadable:?}"));
    }
    Ok(found)
}

fn rusage(pid: u32) -> Option<libc::rusage_info_v4> {
    let pid = i32::try_from(pid).ok()?;
    // SAFETY: rusage_info_v4 is plain old data; zero is a valid bit pattern.
    let mut usage: libc::rusage_info_v4 = unsafe { std::mem::zeroed() };
    // The C header declares `rusage_info_t *buffer`; the kernel writes the
    // flavor's struct through it, so the struct's address is passed here.
    // SAFETY: `usage` is a full RUSAGE_INFO_V4 buffer and outlives the call.
    let rc = unsafe { libc::proc_pid_rusage(pid, libc::RUSAGE_INFO_V4, (&mut usage as *mut libc::rusage_info_v4).cast()) };
    (rc == 0).then_some(usage)
}

// libc marks the mach calls deprecated in favour of the `mach2` crate, which is
// not an allowed dependency. The symbols are stable libSystem ABI.
#[allow(deprecated)]
fn timebase() -> (u64, u64) {
    static TIMEBASE: OnceLock<(u64, u64)> = OnceLock::new();
    *TIMEBASE.get_or_init(|| {
        // SAFETY: mach_timebase_info writes into the struct we pass.
        let mut info: libc::mach_timebase_info = unsafe { std::mem::zeroed() };
        let rc = unsafe { libc::mach_timebase_info(&mut info) };
        if rc != libc::KERN_SUCCESS || info.numer == 0 || info.denom == 0 {
            (1, 1)
        } else {
            (u64::from(info.numer), u64::from(info.denom))
        }
    })
}

/// Converts mach absolute ticks to nanoseconds.
fn ticks_to_ns(ticks: u64) -> u64 {
    let (numer, denom) = timebase();
    (u128::from(ticks) * u128::from(numer) / u128::from(denom)) as u64
}

fn ns_to_ms(ns: u64) -> u64 {
    ns / 1_000_000
}

fn read_children_usage() -> io::Result<(u64, u64)> {
    // SAFETY: rusage is plain old data; zero is a valid bit pattern.
    let mut usage: libc::rusage = unsafe { std::mem::zeroed() };
    // SAFETY: getrusage writes into the struct we pass.
    if unsafe { libc::getrusage(libc::RUSAGE_CHILDREN, &mut usage) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok((timeval_ns(usage.ru_utime), timeval_ns(usage.ru_stime)))
}

fn timeval_ns(time: libc::timeval) -> u64 {
    (time.tv_sec.max(0) as u64) * 1_000_000_000 + (time.tv_usec.max(0) as u64) * 1_000
}

/// True when `pid` is `root` or has `root` among its ancestors within the group.
fn is_descendant(root: u32, pid: u32, parents: &HashMap<u32, u32>) -> bool {
    if pid == root {
        return true;
    }
    let mut current = pid;
    for _ in 0..PARENT_WALK_LIMIT {
        let Some(&parent) = parents.get(&current) else {
            return false;
        };
        if parent == root {
            return true;
        }
        if parent <= 1 || parent == current {
            return false;
        }
        current = parent;
    }
    false
}

/// Per-tree CPU and physical-footprint sampler for one contained root process.
#[derive(Debug)]
pub(crate) struct TreeSampler {
    root: u32,
    pgid: Option<u32>,
    /// `(session, uid)` when the root leads its own session, so session membership is ownership.
    session: Option<(u32, u32)>,
    root_start_us: Option<u64>,
    /// Last cumulative (user, system) nanoseconds seen for each (pid, start).
    last: HashMap<(u32, u64), (u64, u64)>,
    raw_user_ns: u64,
    raw_system_ns: u64,
    children_baseline: Option<(u64, u64)>,
    children_user_ns: u64,
    children_system_ns: u64,
    peak_memory: u64,
    total_processes: u32,
    active_processes: u32,
    sampled: bool,
}

impl TreeSampler {
    /// Records the reaped-children baseline now so later samples only count
    /// children that finished after this point.
    pub(crate) fn new(root: u32) -> Self {
        Self {
            root,
            pgid: None,
            session: None,
            root_start_us: None,
            last: HashMap::new(),
            raw_user_ns: 0,
            raw_system_ns: 0,
            children_baseline: read_children_usage().ok(),
            children_user_ns: 0,
            children_system_ns: 0,
            peak_memory: 0,
            total_processes: 0,
            active_processes: 0,
            sampled: false,
        }
    }

    /// One sample of the live tree. Errors mean the tree could not be read.
    pub(crate) fn sample(&mut self) -> io::Result<Value> {
        let pgid = match self.pgid {
            Some(pgid) => pgid,
            None => {
                let info = bsd_info(self.root)?;
                self.root_start_us = Some(start_us(&info));
                self.pgid = Some(info.pbi_pgid);
                // Only a root that leads its own session: otherwise its session is the broker's own.
                let own_session = pid_t_of(self.root).ok().map(|pid| {
                    // SAFETY: getsid takes a plain pid and returns a value.
                    unsafe { libc::getsid(pid) }
                });
                self.session = own_session.filter(|session| *session > 0 && *session as u32 == self.root).map(|session| (session as u32, info.pbi_uid));
                info.pbi_pgid
            }
        };
        let mut members = list_group_lenient(pgid)?;
        // A descendant that changed its process group is still in the job's session: measure it too.
        let in_session = self.session.and_then(|(session, uid)| list_session(session, uid).ok()).unwrap_or_default();
        let session_pids: std::collections::HashSet<u32> = in_session.iter().map(|member| member.pid).collect();
        for member in in_session {
            if !members.iter().any(|known| known.pid == member.pid) {
                members.push(member);
            }
        }
        if members.is_empty() {
            // The tree has gone. A zero reading would look like real data, so report absence.
            return Err(io::Error::from(io::ErrorKind::NotFound));
        }
        let parents: HashMap<u32, u32> = members.iter().map(|m| (m.pid, m.ppid)).collect();
        let mut memory: u64 = 0;
        let mut active: u32 = 0;
        for member in members.iter().filter(|m| session_pids.contains(&m.pid) || is_descendant(self.root, m.pid, &parents)) {
            if member.pid == self.root && self.root_start_us.is_some_and(|start| start != member.start_us) {
                return Err(io::Error::other("process-tree-root-reused"));
            }
            let Some(usage) = rusage(member.pid) else {
                continue;
            };
            let user = ticks_to_ns(usage.ri_user_time);
            let system = ticks_to_ns(usage.ri_system_time);
            match self.last.insert((member.pid, member.start_us), (user, system)) {
                Some((previous_user, previous_system)) => {
                    self.raw_user_ns += user.saturating_sub(previous_user);
                    self.raw_system_ns += system.saturating_sub(previous_system);
                }
                None => {
                    self.total_processes += 1;
                    self.raw_user_ns += user;
                    self.raw_system_ns += system;
                }
            }
            memory = memory.saturating_add(usage.ri_phys_footprint);
            if !member.zombie {
                active += 1;
            }
        }
        self.active_processes = active;
        self.peak_memory = self.peak_memory.max(memory);
        self.sampled = true;
        Ok(self.snapshot())
    }

    /// The last sample, or `UNAVAILABLE` when no sample ever succeeded.
    pub(crate) fn finalize(&mut self) -> Value {
        if self.sampled {
            self.snapshot()
        } else {
            json!({"status": "UNAVAILABLE", "reason": "process-resources-final-sample-unavailable"})
        }
    }

    fn reconcile_children(&mut self) {
        if let Ok((user, system)) = read_children_usage() {
            let (base_user, base_system) = *self.children_baseline.get_or_insert((user, system));
            self.children_user_ns = user.saturating_sub(base_user);
            self.children_system_ns = system.saturating_sub(base_system);
        }
    }

    fn snapshot(&mut self) -> Value {
        self.reconcile_children();
        // Live samples and reaped-children accounting overlap; the larger view
        // avoids double counting while still covering short-lived processes.
        let user = self.raw_user_ns.max(self.children_user_ns);
        let system = self.raw_system_ns.max(self.children_system_ns);
        json!({
            "status": "OK",
            "cpuUserMs": ns_to_ms(user),
            "cpuKernelMs": ns_to_ms(system),
            "cpuTotalMs": ns_to_ms(user + system),
            "peakMemoryBytes": self.peak_memory,
            "memoryKind": "physical-footprint",
            "memorySemantics": "sampled-physical-footprint-peak",
            "totalProcesses": self.total_processes,
            "activeProcesses": self.active_processes,
        })
    }
}

/// Free plus inactive pages, scaled by the page size.
#[allow(deprecated)]
pub(crate) fn host_available_memory_bytes() -> io::Result<u64> {
    // SAFETY: mach_host_self returns a send right that we release below.
    let host = unsafe { libc::mach_host_self() };
    // SAFETY: vm_statistics64 is plain old data; zero is a valid bit pattern.
    let mut stats: libc::vm_statistics64 = unsafe { std::mem::zeroed() };
    let mut count = (std::mem::size_of::<libc::vm_statistics64>() / std::mem::size_of::<libc::integer_t>()) as libc::mach_msg_type_number_t;
    // SAFETY: the buffer is HOST_VM_INFO64-sized and `count` tells the kernel its length.
    let rc = unsafe { libc::host_statistics64(host, libc::HOST_VM_INFO64, (&mut stats as *mut libc::vm_statistics64).cast(), &mut count) };
    // SAFETY: releasing the send right we obtained from mach_host_self.
    unsafe { mach_port_deallocate(libc::mach_task_self(), host) };
    if rc != libc::KERN_SUCCESS {
        return Err(io::Error::other(format!("host_statistics64 returned {rc}")));
    }
    // SAFETY: sysconf with a constant name.
    let page = unsafe { libc::sysconf(libc::_SC_PAGESIZE) }.max(1) as u64;
    let reclaimable_pages = u64::from(stats.free_count) + u64::from(stats.inactive_count);
    Ok(reclaimable_pages * page)
}
