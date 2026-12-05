//! Producer exclusion held by the operating system.
//!
//! The lock file is created once and never unlinked, so no holder can delete another
//! holder's lock (the compare-then-delete race is gone by construction). Exclusion lasts exactly
//! as long as a live process keeps its handle: a crashed or PID-reused holder releases it
//! automatically, so a successor is admitted without any stale-age rule. Elapsed time never
//! revokes a live holder.

use std::fs::{self, File, OpenOptions};
use std::io::{self, Seek, SeekFrom, Write};
use std::path::Path;

/// Exclusive hold on one producer. Dropping it releases the operating-system lock.
pub(crate) struct ProducerLock {
    file: File,
}

pub(crate) enum Attempt {
    Acquired(ProducerLock),
    Busy,
}

impl ProducerLock {
    /// Replace the holder record (`{pid, at, startTimeMs, token}`). Only the holder writes it.
    pub(crate) fn write_record(&mut self, record: &str) -> io::Result<()> {
        self.file.set_len(0)?;
        self.file.seek(SeekFrom::Start(0))?;
        self.file.write_all(record.as_bytes())
    }
}

/// Holder record as last written, or `None` when unreadable (for example mid-write).
pub(crate) fn read_record(path: &Path) -> Option<String> {
    fs::read_to_string(path).ok()
}

/// Try to take the lock without waiting. Creates the lock file if needed; never removes it.
#[cfg(unix)]
pub(crate) fn try_acquire(path: &Path) -> io::Result<Attempt> {
    use std::os::unix::io::AsRawFd;
    let file = OpenOptions::new().read(true).write(true).create(true).truncate(false).open(path)?;
    // SAFETY: `file` owns the descriptor for the whole call, and flock takes no pointers.
    let rc = unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) };
    if rc == 0 {
        return Ok(Attempt::Acquired(ProducerLock { file }));
    }
    let err = io::Error::last_os_error();
    if err.raw_os_error() == Some(libc::EWOULDBLOCK) {
        Ok(Attempt::Busy)
    } else {
        Err(err)
    }
}

/// Windows: the holder keeps its handle open with `FILE_SHARE_READ` only. Any other open that asks for
/// write access (another producer) or delete access (a remover) fails with a sharing violation until the
/// handle closes, while read-only opens (describing the holder) still succeed.
#[cfg(windows)]
pub(crate) fn try_acquire(path: &Path) -> io::Result<Attempt> {
    use std::os::windows::fs::OpenOptionsExt;
    const ERROR_SHARING_VIOLATION: i32 = 32;
    const FILE_SHARE_READ: u32 = 1;
    let opened = OpenOptions::new().read(true).write(true).create(true).truncate(false).share_mode(FILE_SHARE_READ).open(path);
    match opened {
        Ok(file) => Ok(Attempt::Acquired(ProducerLock { file })),
        Err(err) if err.raw_os_error() == Some(ERROR_SHARING_VIOLATION) => Ok(Attempt::Busy),
        Err(err) => Err(err),
    }
}

#[cfg(not(any(unix, windows)))]
pub(crate) fn try_acquire(_path: &Path) -> io::Result<Attempt> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "producer exclusion needs flock or share modes"))
}
