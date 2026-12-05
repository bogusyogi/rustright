//! Windows process facts and cross-restart reaping. Live containment is done by
//! rustright-process, which assigns the child to a kill-on-close Job Object before
//! it resumes. This module verifies a recorded process by creation time and
//! terminates it through a fresh Job Object.
//!
//! Not compiled on the macOS development host; kept to the windows-sys 0.59
//! signatures checked against the crate source.

use crate::identity::{identity_state, IdentityState, PidStartRead};
use crate::tree::{PersistedTree, ReapReport};
use std::time::{Duration, Instant};
use windows_sys::Win32::Foundation::{CloseHandle, GetLastError, FILETIME, INVALID_HANDLE_VALUE};
use windows_sys::Win32::System::Diagnostics::ToolHelp::{CreateToolhelp32Snapshot, Process32FirstW, Process32NextW, PROCESSENTRY32W, TH32CS_SNAPPROCESS};
use windows_sys::Win32::System::JobObjects::{AssignProcessToJobObject, CreateJobObjectW, TerminateJobObject};
use windows_sys::Win32::System::Threading::{GetExitCodeProcess, GetProcessTimes, OpenProcess};

const PROCESS_TERMINATE: u32 = 0x0001;
const PROCESS_SET_QUOTA: u32 = 0x0100;
const PROCESS_QUERY_LIMITED_INFORMATION: u32 = 0x1000;
const SYNCHRONIZE: u32 = 0x0010_0000;
const STILL_ACTIVE: u32 = 259;
const ERROR_INVALID_PARAMETER: u32 = 87;
/// FILETIME ticks (100 ns) between 1601-01-01 and the Unix epoch.
const FILETIME_UNIX_EPOCH_TICKS: u64 = 116_444_736_000_000_000;

pub(crate) fn pid_present(pid: u32) -> bool {
    // SAFETY: OpenProcess takes plain values; the handle is closed on every path.
    unsafe {
        let handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if handle.is_null() {
            // Invalid parameter means no such PID; access denied means it exists.
            return GetLastError() != ERROR_INVALID_PARAMETER;
        }
        let mut code: u32 = 0;
        let ok = GetExitCodeProcess(handle, &mut code);
        CloseHandle(handle);
        ok == 0 || code == STILL_ACTIVE
    }
}

/// The parent process id `pid` was started by, from a process snapshot. `None` when the snapshot cannot be taken or
/// `pid` is not in it.
pub(crate) fn parent_pid(pid: u32) -> Option<u32> {
    // SAFETY: the entry is a local zeroed PROCESSENTRY32W with `dwSize` set as the API requires; the snapshot handle
    // is closed on every path.
    unsafe {
        let snapshot = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
        if snapshot == INVALID_HANDLE_VALUE {
            return None;
        }
        let mut entry: PROCESSENTRY32W = std::mem::zeroed();
        entry.dwSize = std::mem::size_of::<PROCESSENTRY32W>() as u32;
        let mut parent = None;
        let mut more = Process32FirstW(snapshot, &mut entry) != 0;
        while more {
            if entry.th32ProcessID == pid {
                parent = Some(entry.th32ParentProcessID);
                break;
            }
            more = Process32NextW(snapshot, &mut entry) != 0;
        }
        CloseHandle(snapshot);
        parent
    }
}

/// The live processes that may descend from the process `root_pid` started at `root_start_ms`: a process whose parent is the
/// root, or a descendant, and that started no earlier than that parent (so a recycled parent id never links a stranger).
/// A process whose start time cannot be read counts as a descendant when its parent id links: the scan never proves
/// absence from what it cannot see. `None` when the process snapshot cannot be taken.
pub fn live_descendants(root_pid: u32, root_start_ms: u64) -> Option<Vec<u32>> {
    let mut rows: Vec<(u32, u32)> = Vec::new();
    // SAFETY: the entry is a local zeroed PROCESSENTRY32W with `dwSize` set as the API requires; the snapshot handle
    // is closed on every path.
    unsafe {
        let snapshot = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
        if snapshot == INVALID_HANDLE_VALUE {
            return None;
        }
        let mut entry: PROCESSENTRY32W = std::mem::zeroed();
        entry.dwSize = std::mem::size_of::<PROCESSENTRY32W>() as u32;
        let mut more = Process32FirstW(snapshot, &mut entry) != 0;
        while more {
            rows.push((entry.th32ProcessID, entry.th32ParentProcessID));
            more = Process32NextW(snapshot, &mut entry) != 0;
        }
        CloseHandle(snapshot);
    }
    let started: std::collections::HashMap<u32, Option<u64>> = rows.iter().map(|(pid, _)| (*pid, start_time_ms(*pid))).collect();
    let mut linked: std::collections::HashMap<u32, u64> = std::collections::HashMap::from([(root_pid, root_start_ms)]);
    loop {
        let mut grew = false;
        for (pid, parent) in &rows {
            if *pid == root_pid || linked.contains_key(pid) {
                continue;
            }
            let Some(parent_start) = linked.get(parent).copied() else { continue };
            match started.get(pid).copied().flatten() {
                Some(start) if start < parent_start => {}
                Some(start) => {
                    linked.insert(*pid, start);
                    grew = true;
                }
                None => {
                    linked.insert(*pid, parent_start);
                    grew = true;
                }
            }
        }
        if !grew {
            break;
        }
    }
    let mut found: Vec<u32> = linked.into_keys().filter(|pid| *pid != root_pid).collect();
    found.sort_unstable();
    Some(found)
}

/// Creation time as Unix milliseconds, from GetProcessTimes.
pub(crate) fn start_time_ms(pid: u32) -> Option<u64> {
    // SAFETY: every out-pointer targets a local FILETIME; the handle is closed on every path.
    unsafe {
        let handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if handle.is_null() {
            return None;
        }
        let mut created = FILETIME { dwLowDateTime: 0, dwHighDateTime: 0 };
        let mut exited = FILETIME { dwLowDateTime: 0, dwHighDateTime: 0 };
        let mut kernel = FILETIME { dwLowDateTime: 0, dwHighDateTime: 0 };
        let mut user = FILETIME { dwLowDateTime: 0, dwHighDateTime: 0 };
        let ok = GetProcessTimes(handle, &mut created, &mut exited, &mut kernel, &mut user);
        CloseHandle(handle);
        // An exited process whose object is still held open (by us or anyone)
        // keeps its creation time; report it as gone, like Unix does.
        if ok == 0 || exited.dwHighDateTime != 0 || exited.dwLowDateTime != 0 {
            return None;
        }
        let ticks = (u64::from(created.dwHighDateTime) << 32) | u64::from(created.dwLowDateTime);
        ticks.checked_sub(FILETIME_UNIX_EPOCH_TICKS).map(|ticks| ticks / 10_000)
    }
}

#[link(name = "ntdll")]
extern "system" {
    /// `NtQuerySystemInformation`: no handle to the target is needed, so another logon session (an ssh session), another user or a
    /// higher integrity level does not hide a process from it.
    fn NtQuerySystemInformation(class: u32, information: *mut core::ffi::c_void, length: u32, returned: *mut u32) -> i32;
}

/// `SystemProcessInformation`.
const SYSTEM_PROCESS_INFORMATION_CLASS: u32 = 5;
const STATUS_INFO_LENGTH_MISMATCH: i32 = 0xC000_0004_u32 as i32;
const STATUS_BUFFER_TOO_SMALL: i32 = 0xC000_0023_u32 as i32;
/// Largest process table accepted (a host has a few hundred processes; the table is about 300 KiB).
const PROCESS_TABLE_LIMIT: usize = 64 << 20;
/// Offsets inside one `SYSTEM_PROCESS_INFORMATION` entry. The first six fields are the same on x86 and x64.
const ENTRY_NEXT_OFFSET: usize = 0;
const ENTRY_THREADS_OFFSET: usize = 4;
const ENTRY_CREATE_TIME_OFFSET: usize = 32;
/// `UniqueProcessId` follows `ImageName` (a UNICODE_STRING: 16 bytes on x64, 8 on x86) at 56 and the 4-byte `BasePriority`,
/// aligned to a pointer.
const ENTRY_PID_OFFSET: usize = if std::mem::size_of::<usize>() == 8 { 80 } else { 68 };
const ENTRY_MIN_LEN: usize = ENTRY_PID_OFFSET + std::mem::size_of::<usize>();

/// The creation time of `pid` as Unix milliseconds (the same value [`start_time_ms`] reports, from the same kernel field) read
/// from the system process table, which needs no handle to the process.
/// `Absent` when the table lists no live process with that PID; `Unknown` when the table cannot be read or is malformed.
pub(crate) fn start_time_without_handle(pid: u32) -> PidStartRead {
    if pid == 0 {
        // The idle pseudo-process: no identity to prove anything with, as `node_identity_token` says.
        return PidStartRead::Unknown;
    }
    // u64 words keep the buffer 8-byte aligned.
    let mut words: Vec<u64> = vec![0; (1 << 20) / 8];
    for _ in 0..8 {
        let capacity = words.len() * 8;
        let mut returned: u32 = 0;
        // SAFETY: `words` is a writable buffer of `capacity` bytes (below u32::MAX by the limit) and `returned` is a local.
        let status = unsafe { NtQuerySystemInformation(SYSTEM_PROCESS_INFORMATION_CLASS, words.as_mut_ptr().cast(), capacity as u32, &mut returned) };
        if status >= 0 {
            // SAFETY: the same allocation, read as bytes, no longer than it is.
            let table = unsafe { std::slice::from_raw_parts(words.as_ptr().cast::<u8>(), capacity) };
            return process_table_start(table, pid);
        }
        if status != STATUS_INFO_LENGTH_MISMATCH && status != STATUS_BUFFER_TOO_SMALL {
            return PidStartRead::Unknown;
        }
        // The table grows while it is read: ask for what was reported plus room, and at least double.
        let wanted = (returned as usize).saturating_add(256 << 10).max(capacity.saturating_mul(2));
        if wanted > PROCESS_TABLE_LIMIT {
            return PidStartRead::Unknown;
        }
        words = vec![0; wanted.div_ceil(8)];
    }
    PidStartRead::Unknown
}

/// Walks a `SYSTEM_PROCESS_INFORMATION` table for `pid`. A process with no threads has exited and only lingers because a handle to
/// it is open: it is absent, like `start_time_ms` treats an exited process. A truncated or unreadable entry is `Unknown`, never
/// `Absent`: the table never proves absence from what it cannot parse.
fn process_table_start(table: &[u8], pid: u32) -> PidStartRead {
    let u32_at = |at: usize| table.get(at..at.checked_add(4)?).map(|b| u32::from_le_bytes(b.try_into().unwrap()));
    let u64_at = |at: usize| table.get(at..at.checked_add(8)?).map(|b| u64::from_le_bytes(b.try_into().unwrap()));
    let mut offset = 0usize;
    loop {
        if offset.checked_add(ENTRY_MIN_LEN).is_none_or(|end| end > table.len()) {
            return PidStartRead::Unknown;
        }
        let (Some(next), Some(threads), Some(created)) = (u32_at(offset + ENTRY_NEXT_OFFSET), u32_at(offset + ENTRY_THREADS_OFFSET), u64_at(offset + ENTRY_CREATE_TIME_OFFSET)) else {
            return PidStartRead::Unknown;
        };
        let id = if std::mem::size_of::<usize>() == 8 { u64_at(offset + ENTRY_PID_OFFSET) } else { u32_at(offset + ENTRY_PID_OFFSET).map(u64::from) };
        let Some(id) = id else { return PidStartRead::Unknown };
        if id == u64::from(pid) {
            if threads == 0 {
                return PidStartRead::Absent;
            }
            return match created.checked_sub(FILETIME_UNIX_EPOCH_TICKS).map(|ticks| ticks / 10_000) {
                Some(ms) if created != 0 && created >> 63 == 0 => PidStartRead::Started(ms),
                _ => PidStartRead::Unknown,
            };
        }
        if next == 0 {
            return PidStartRead::Absent;
        }
        match offset.checked_add(next as usize) {
            Some(following) => offset = following,
            None => return PidStartRead::Unknown,
        }
    }
}

/// Cross-restart reap. A dead PID needs no identity proof, a reused PID is
/// never touched, and an unverifiable PID stays pending.
pub(crate) fn reap_persisted(record: &PersistedTree, grace: Duration) -> ReapReport {
    match identity_state(&record.identity) {
        IdentityState::Gone => ReapReport::verified(false),
        IdentityState::Reused => ReapReport::pending("process-identity-mismatch", false),
        IdentityState::Unverifiable => ReapReport::pending("process-identity-unavailable", false),
        IdentityState::Same => terminate_verified(record.pid, grace),
    }
}

/// Terminates the verified process through a fresh Job Object. Every handle is
/// closed on each return path.
fn terminate_verified(pid: u32, grace: Duration) -> ReapReport {
    // SAFETY: each handle is checked for null before use and closed before returning.
    unsafe {
        let process = OpenProcess(PROCESS_SET_QUOTA | PROCESS_TERMINATE | PROCESS_QUERY_LIMITED_INFORMATION | SYNCHRONIZE, 0, pid);
        if process.is_null() {
            return ReapReport::pending("process-open-failed", false);
        }
        let job = CreateJobObjectW(std::ptr::null(), std::ptr::null());
        if job.is_null() {
            CloseHandle(process);
            return ReapReport::pending("windows-job-create-failed", false);
        }
        if AssignProcessToJobObject(job, process) == 0 {
            CloseHandle(job);
            CloseHandle(process);
            return ReapReport::pending("windows-job-assign-failed", false);
        }
        TerminateJobObject(job, 1);
        let deadline = Instant::now() + grace;
        let report = loop {
            let mut code: u32 = 0;
            let exited = GetExitCodeProcess(process, &mut code) != 0 && code != STILL_ACTIVE;
            if exited {
                break ReapReport::verified(true);
            }
            if Instant::now() >= deadline {
                break ReapReport::pending("process-still-live", true);
            }
            std::thread::sleep(Duration::from_millis(5));
        };
        CloseHandle(job);
        CloseHandle(process);
        report
    }
}

/// Physical memory available to the system without paging (`GlobalMemoryStatusEx.ullAvailPhys`).
pub(crate) fn host_available_memory_bytes() -> std::io::Result<u64> {
    use windows_sys::Win32::System::SystemInformation::{GlobalMemoryStatusEx, MEMORYSTATUSEX};
    // SAFETY: MEMORYSTATUSEX is plain data; zero is a valid starting value before dwLength is set.
    let mut status: MEMORYSTATUSEX = unsafe { std::mem::zeroed() };
    status.dwLength = std::mem::size_of::<MEMORYSTATUSEX>() as u32;
    // SAFETY: `status` is a valid, writable MEMORYSTATUSEX whose dwLength is set as the API requires.
    if unsafe { GlobalMemoryStatusEx(&mut status) } == 0 {
        return Err(std::io::Error::last_os_error());
    }
    Ok(status.ullAvailPhys)
}

#[cfg(test)]
mod handleless_start_tests {
    // The creation time read without a handle to the process (another logon session hides the process from OpenProcess).
    use super::*;

    /// One synthetic table entry, `len` bytes, with the fields at the offsets `process_table_start` reads.
    fn entry(len: usize, next: u32, threads: u32, created: u64, pid: u64) -> Vec<u8> {
        let mut bytes = vec![0u8; len];
        bytes[ENTRY_NEXT_OFFSET..ENTRY_NEXT_OFFSET + 4].copy_from_slice(&next.to_le_bytes());
        bytes[ENTRY_THREADS_OFFSET..ENTRY_THREADS_OFFSET + 4].copy_from_slice(&threads.to_le_bytes());
        bytes[ENTRY_CREATE_TIME_OFFSET..ENTRY_CREATE_TIME_OFFSET + 8].copy_from_slice(&created.to_le_bytes());
        if std::mem::size_of::<usize>() == 8 {
            bytes[ENTRY_PID_OFFSET..ENTRY_PID_OFFSET + 8].copy_from_slice(&pid.to_le_bytes());
        } else {
            bytes[ENTRY_PID_OFFSET..ENTRY_PID_OFFSET + 4].copy_from_slice(&(pid as u32).to_le_bytes());
        }
        bytes
    }

    fn table(rows: &[(u32, u64, u64)]) -> Vec<u8> {
        const LEN: usize = 256;
        let mut table = Vec::new();
        for (index, (threads, created, pid)) in rows.iter().enumerate() {
            let next = if index + 1 == rows.len() { 0 } else { LEN as u32 };
            table.extend(entry(LEN, next, *threads, *created, *pid));
        }
        table
    }

    #[test]
    fn the_table_gives_the_same_milliseconds_as_get_process_times() {
        let ticks = FILETIME_UNIX_EPOCH_TICKS + 1_795_000_000_123 * 10_000;
        // Sub-millisecond ticks truncate exactly as `start_time_ms` does (integer division by 10_000).
        let rows = table(&[(0, 0, 0), (4, ticks - 5, 4), (7, ticks + 9_999, 4242)]);
        assert_eq!(process_table_start(&rows, 4242), PidStartRead::Started(1_795_000_000_123));
        assert_eq!(process_table_start(&rows, 4), PidStartRead::Started(1_795_000_000_122));
    }

    #[test]
    fn a_pid_not_in_the_table_or_with_no_threads_is_absent() {
        let ticks = FILETIME_UNIX_EPOCH_TICKS + 1_795_000_000_000 * 10_000;
        let rows = table(&[(2, ticks, 100), (0, ticks, 200), (3, ticks, 300)]);
        assert_eq!(process_table_start(&rows, 999), PidStartRead::Absent);
        assert_eq!(process_table_start(&rows, 200), PidStartRead::Absent, "an exited process kept alive by an open handle");
        assert!(matches!(process_table_start(&rows, 300), PidStartRead::Started(_)));
    }

    #[test]
    fn a_truncated_or_unreadable_table_is_unknown_never_absent() {
        let ticks = FILETIME_UNIX_EPOCH_TICKS + 1_795_000_000_000 * 10_000;
        let rows = table(&[(2, ticks, 100), (3, ticks, 300)]);
        assert_eq!(process_table_start(&rows[..ENTRY_MIN_LEN - 1], 300), PidStartRead::Unknown);
        assert_eq!(process_table_start(&rows[..256 + 10], 300), PidStartRead::Unknown);
        assert_eq!(process_table_start(&[], 300), PidStartRead::Unknown);
        // A creation time of zero, one before the Unix epoch or a negative one is not a time.
        for created in [0, FILETIME_UNIX_EPOCH_TICKS - 1, 1 << 63] {
            assert_eq!(process_table_start(&table(&[(2, created, 300)]), 300), PidStartRead::Unknown, "{created}");
        }
    }

    #[test]
    fn this_process_reads_the_same_start_by_the_table_and_by_the_handle_and_a_free_pid_is_absent() {
        let me = std::process::id();
        let by_handle = start_time_ms(me).expect("this process has a start time");
        assert_eq!(start_time_without_handle(me), PidStartRead::Started(by_handle));
        assert_eq!(start_time_without_handle(0xFFFF_FFF0), PidStartRead::Absent);
        assert_eq!(start_time_without_handle(0), PidStartRead::Unknown);
    }
}

#[cfg(test)]
mod live_descendant_tests {
    // The Windows proof the installer uses when a job ended with its reap pending (bogusyogi/rightkit#1514): a live child is a
    // descendant of the process that started it; once the child exits it is not; a root that started after every live process links nothing.
    use super::{live_descendants, start_time_ms};
    use std::process::Command;

    #[test]
    fn a_live_child_is_a_descendant_and_an_exited_one_is_not() {
        let me = std::process::id();
        let mine = start_time_ms(me).expect("this process has a start time");
        let mut command = Command::new("cmd");
        command.args(["/d", "/c", "ping -n 30 127.0.0.1 > nul"]);
        rustright_core::spawn::windowless(&mut command);
        let mut child = command.spawn().expect("spawn");
        let found = live_descendants(me, mine).expect("snapshot");
        assert!(found.contains(&child.id()), "the child {} is a descendant: {found:?}", child.id());
        child.kill().expect("kill");
        child.wait().expect("wait");
        let after = live_descendants(me, mine).expect("snapshot");
        assert!(!after.contains(&child.id()), "an exited child is not a descendant: {after:?}");
    }

    #[test]
    fn a_root_that_started_after_every_live_process_links_nothing() {
        let found = live_descendants(std::process::id(), u64::MAX / 2).expect("snapshot");
        assert!(found.is_empty(), "{found:?}");
    }
}
