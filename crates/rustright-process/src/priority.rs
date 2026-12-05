//! Lower scheduling priority for a process tree that must not compete with interactive work.
//!
//! Applied to the root of a tree right after it is spawned; descendants inherit it. On Unix the root is held at
//! the START gate when this runs, so nothing it execs has started yet. On Windows the child runs from spawn, so
//! a grandchild started in the first milliseconds could keep the normal class; a later one inherits the lowered
//! class (`BELOW_NORMAL_PRIORITY_CLASS` is inherited by new child processes).

use std::io;

/// Nice value given to a lowered Unix process: below a normal build, above idle.
#[cfg(unix)]
const LOWERED_NICE: libc::c_int = 10;

/// `BELOW_NORMAL_PRIORITY_CLASS`.
#[cfg(windows)]
const BELOW_NORMAL_PRIORITY_CLASS: u32 = 0x0000_4000;
/// `PROCESS_SET_INFORMATION`.
#[cfg(windows)]
const PROCESS_SET_INFORMATION: u32 = 0x0200;

/// Lowers the scheduling priority of process `pid` (and, by inheritance, what it starts afterwards).
#[cfg(unix)]
pub fn lower_process_priority(pid: u32) -> io::Result<()> {
    // SAFETY: setpriority takes plain integers and no pointers.
    let status = unsafe { libc::setpriority(libc::PRIO_PROCESS, pid as libc::id_t, LOWERED_NICE) };
    if status == 0 {
        Ok(())
    } else {
        Err(io::Error::last_os_error())
    }
}

/// Lowers the scheduling priority of process `pid` (and, by inheritance, what it starts afterwards).
#[cfg(windows)]
pub fn lower_process_priority(pid: u32) -> io::Result<()> {
    use windows_sys::Win32::Foundation::CloseHandle;
    use windows_sys::Win32::System::Threading::{OpenProcess, SetPriorityClass};
    // SAFETY: OpenProcess takes plain values; the handle is closed on every path.
    unsafe {
        let handle = OpenProcess(PROCESS_SET_INFORMATION, 0, pid);
        if handle.is_null() {
            return Err(io::Error::last_os_error());
        }
        let ok = SetPriorityClass(handle, BELOW_NORMAL_PRIORITY_CLASS);
        let error = (ok == 0).then(io::Error::last_os_error);
        CloseHandle(handle);
        match error {
            None => Ok(()),
            Some(error) => Err(error),
        }
    }
}
