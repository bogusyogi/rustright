//! Operating-system ownership of snapshot records across overlapping brokers.
//!
//! Lock files are stable and never unlinked: unlinking a live lock would let a second broker lock a different inode under the same name.

use std::fs::{File, OpenOptions};
use std::io;
use std::path::Path;

/// A lock lasts until this value is dropped, including across a broker's async work.
pub(super) struct Guard {
    _file: File,
}

/// `None` means another process or lease holds the same guard. Any other error must fail closed.
#[cfg(unix)]
pub(super) fn try_lock(path: &Path) -> io::Result<Option<Guard>> {
    use std::os::fd::AsRawFd;
    let file = OpenOptions::new().read(true).write(true).create(true).truncate(false).open(path)?;
    // SAFETY: the owned descriptor remains open until Guard is dropped.
    if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } == 0 {
        return Ok(Some(Guard { _file: file }));
    }
    let error = io::Error::last_os_error();
    if error.kind() == io::ErrorKind::WouldBlock {
        Ok(None)
    } else {
        Err(error)
    }
}

/// Open for write while sharing only read; a competing writer or deletion fails until the handle closes.
#[cfg(windows)]
pub(super) fn try_lock(path: &Path) -> io::Result<Option<Guard>> {
    use std::os::windows::fs::OpenOptionsExt;
    const FILE_SHARE_READ: u32 = 1;
    const ERROR_SHARING_VIOLATION: i32 = 32;
    const ERROR_LOCK_VIOLATION: i32 = 33;
    match OpenOptions::new().read(true).write(true).create(true).truncate(false).share_mode(FILE_SHARE_READ).open(path) {
        Ok(file) => Ok(Some(Guard { _file: file })),
        Err(error) if matches!(error.raw_os_error(), Some(ERROR_SHARING_VIOLATION | ERROR_LOCK_VIOLATION)) => Ok(None),
        Err(error) => Err(error),
    }
}

#[cfg(not(any(unix, windows)))]
pub(super) fn try_lock(_path: &Path) -> io::Result<Option<Guard>> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "snapshot ownership requires a platform lock"))
}
