//! Platform primitives of the incremental trim (ADR-0003 slice 1): rustc's session lock, taken the way rustc
//! takes it, and the identity of a file on disk. Sage B-2: no other code opens a session's `.lock` file.
//!
//! rustc (`rustc_data_structures::flock`, 1.80.0 to 1.99.0) locks a session with:
//! - Windows: `LockFileEx`, exclusive and fail-immediately, over the whole file, on a handle opened with share
//!   READ, WRITE and DELETE (so the lock file can be renamed while it is held);
//! - Linux: `flock(2)` with `LOCK_EX | LOCK_NB`;
//! - every other Unix (macOS): `fcntl(F_SETLK)` with `F_WRLCK`, which is held per process.
//!
//! The trim opens an existing file (rustc's garbage collection never creates the lock file either) and never waits.
//!
//! Nothing else in the process may open a session's `.lock` file while the trim holds it (Sage B-2). On macOS the
//! `fcntl` record lock belongs to the process, not to the descriptor: closing any descriptor this process has on the
//! file, even one opened by unrelated code (a walk, a hash, a copy), drops the lock without a word, and the session
//! could then be collected under a rustc that thinks it is held. (rust-lang/rust#147821 is this same blindness inside
//! rustc: an `fcntl` lock cannot be told from a lock the same process holds, so since rustc 1.92 a compile never
//! collects its own session.) The tests `the_trim_gc_and_fsops_sources_open_no_session_lock_file` (a token scan of
//! `trim.rs`, `gc.rs` and `fsops.rs` only) and `a_held_session_lock_survives_the_planning_and_measuring_around_it`
//! pin this; the latter is the one that can fail on macOS only.

use std::fs::File;
use std::io;
use std::path::Path;

/// An exclusive hold on a rustc incremental session lock. Dropping it releases the lock.
#[derive(Debug)]
pub(crate) struct SessionLock {
    #[allow(dead_code)]
    file: File,
}

impl SessionLock {
    /// Takes the exclusive lock of `path` without waiting and without creating the file. `NotFound` when the lock
    /// file is gone; any other error means the lock is held (or cannot be opened), so the session is not ours.
    pub(crate) fn try_exclusive(path: &Path) -> io::Result<Self> {
        sys::lock_exclusive(path).map(|file| Self { file })
    }
}

impl Drop for SessionLock {
    fn drop(&mut self) {
        // rustc's fcntl variant unlocks explicitly before the descriptor closes; mirror it.
        #[cfg(all(unix, not(target_os = "linux")))]
        sys::unlock(&self.file);
    }
}

#[cfg(windows)]
mod sys {
    use std::fs::{File, OpenOptions};
    use std::io;
    use std::os::windows::fs::OpenOptionsExt;
    use std::os::windows::io::AsRawHandle;
    use std::path::Path;
    use windows_sys::Win32::Storage::FileSystem::{LockFileEx, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE, LOCKFILE_EXCLUSIVE_LOCK, LOCKFILE_FAIL_IMMEDIATELY};
    use windows_sys::Win32::System::IO::OVERLAPPED;

    pub(super) fn lock_exclusive(path: &Path) -> io::Result<File> {
        let file = OpenOptions::new().read(true).share_mode(FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE).open(path)?;
        // SAFETY: an all-zero OVERLAPPED is the documented "offset 0, no event" request, as rustc passes. The handle is
        // valid for the call because `file` owns it.
        let mut overlapped: OVERLAPPED = unsafe { std::mem::zeroed() };
        let locked = unsafe { LockFileEx(file.as_raw_handle() as _, LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY, 0, u32::MAX, u32::MAX, &mut overlapped) };
        if locked == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(file)
    }
}

#[cfg(target_os = "linux")]
mod sys {
    use std::fs::{File, OpenOptions};
    use std::io;
    use std::os::unix::io::AsRawFd;
    use std::path::Path;

    pub(super) fn lock_exclusive(path: &Path) -> io::Result<File> {
        let file = OpenOptions::new().read(true).write(true).open(path)?;
        // SAFETY: flock on a descriptor `file` owns.
        let ret = unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) };
        if ret == -1 {
            Err(io::Error::last_os_error())
        } else {
            Ok(file)
        }
    }
}

#[cfg(all(unix, not(target_os = "linux")))]
mod sys {
    use std::fs::{File, OpenOptions};
    use std::io;
    use std::os::unix::io::AsRawFd;
    use std::path::Path;

    /// A record covering the whole file. `F_WRLCK` is a `c_int` on some platforms and a `c_short` on others.
    #[allow(clippy::unnecessary_cast)]
    fn whole_file(exclusive: bool) -> libc::flock {
        // SAFETY: `libc::flock` is plain old data; all-zero is a valid value.
        let mut flock: libc::flock = unsafe { std::mem::zeroed() };
        flock.l_type = (if exclusive { libc::F_WRLCK } else { libc::F_UNLCK }) as libc::c_short;
        flock.l_whence = libc::SEEK_SET as libc::c_short;
        flock.l_start = 0;
        flock.l_len = 0;
        flock
    }

    pub(super) fn lock_exclusive(path: &Path) -> io::Result<File> {
        let file = OpenOptions::new().read(true).write(true).open(path)?;
        let flock = whole_file(true);
        // SAFETY: F_SETLK takes a pointer to a flock record that outlives the call.
        let ret = unsafe { libc::fcntl(file.as_raw_fd(), libc::F_SETLK, &flock as *const libc::flock) };
        if ret == -1 {
            Err(io::Error::last_os_error())
        } else {
            Ok(file)
        }
    }

    pub(super) fn unlock(file: &File) {
        let flock = whole_file(false);
        // SAFETY: as above.
        unsafe {
            libc::fcntl(file.as_raw_fd(), libc::F_SETLK, &flock as *const libc::flock);
        }
    }
}

/// A file's identity on its volume: two paths with the same key are one file.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub(crate) struct FileKey {
    pub(crate) volume: u64,
    pub(crate) index: u64,
}

/// A file's identity and how many directory entries name it.
#[derive(Debug, Clone, Copy)]
pub(crate) struct FileInfo {
    pub(crate) key: FileKey,
    pub(crate) links: u64,
}

/// Identity of the regular file at `path` (`meta` is its `symlink_metadata`). Unix reads it from `meta`; Windows
/// opens the file for attributes only (no share mode excluded, reparse points not followed).
#[cfg(unix)]
pub(crate) fn file_info(_path: &Path, meta: &std::fs::Metadata) -> io::Result<FileInfo> {
    use std::os::unix::fs::MetadataExt;
    Ok(FileInfo { key: FileKey { volume: meta.dev(), index: meta.ino() }, links: meta.nlink() })
}

#[cfg(windows)]
pub(crate) fn file_info(path: &Path, _meta: &std::fs::Metadata) -> io::Result<FileInfo> {
    use std::os::windows::fs::OpenOptionsExt;
    use std::os::windows::io::AsRawHandle;
    use windows_sys::Win32::Storage::FileSystem::{
        GetFileInformationByHandle, BY_HANDLE_FILE_INFORMATION, FILE_FLAG_BACKUP_SEMANTICS, FILE_FLAG_OPEN_REPARSE_POINT, FILE_READ_ATTRIBUTES, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE,
    };

    let file = std::fs::OpenOptions::new()
        .access_mode(FILE_READ_ATTRIBUTES)
        .share_mode(FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE)
        .custom_flags(FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT)
        .open(path)?;
    // SAFETY: all-zero is a valid BY_HANDLE_FILE_INFORMATION, and the handle is valid because `file` owns it.
    let mut info: BY_HANDLE_FILE_INFORMATION = unsafe { std::mem::zeroed() };
    if unsafe { GetFileInformationByHandle(file.as_raw_handle() as _, &mut info) } == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(FileInfo { key: FileKey { volume: u64::from(info.dwVolumeSerialNumber), index: (u64::from(info.nFileIndexHigh) << 32) | u64::from(info.nFileIndexLow) }, links: u64::from(info.nNumberOfLinks) })
}
