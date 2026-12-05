//! Durable, owner-only atomic writes (`atomic_write_private` and `durable_sync`).
//!
//! Atomic means a temp file beside the destination plus rename; private
//! means owner-only permissions (0600 / owner-only DACL) from creation;
//! durable means fsync of the file, then of the directory on unix.

use std::fs::File;
#[cfg(not(windows))]
use std::fs::OpenOptions;
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

static COUNTER: AtomicU64 = AtomicU64::new(0);
const TEMP_ATTEMPTS: u32 = 32;
const TEMP_MARKER: &str = ".rktmp-";

/// Flush `file` to stable storage. On Apple platforms this walks the
/// `F_FULLFSYNC` -> `F_BARRIERFSYNC` -> `fsync` ladder, like the source.
pub fn durable_sync(file: &File) -> io::Result<()> {
    #[cfg(target_vendor = "apple")]
    {
        use std::os::fd::AsRawFd;
        const F_BARRIERFSYNC: libc::c_int = 85;
        let fd = file.as_raw_fd();
        let check = |rc: libc::c_int| {
            if rc == 0 {
                Ok(())
            } else {
                Err(io::Error::last_os_error())
            }
        };
        // SAFETY: `fd` is a valid open descriptor borrowed from `file`.
        if check(unsafe { libc::fcntl(fd, libc::F_FULLFSYNC) }).is_ok() {
            return Ok(());
        }
        // SAFETY: same descriptor as above.
        if check(unsafe { libc::fcntl(fd, F_BARRIERFSYNC) }).is_ok() {
            return Ok(());
        }
    }
    file.sync_all()
}

fn sync_dir(dir: &Path) -> io::Result<()> {
    #[cfg(unix)]
    {
        let directory = File::open(dir)?;
        durable_sync(&directory)
    }
    #[cfg(not(unix))]
    {
        let _ = dir;
        Ok(())
    }
}

fn temp_name(file_name: &std::ffi::OsStr, attempt: u32) -> PathBuf {
    let nanos = SystemTime::now().duration_since(UNIX_EPOCH).map(|d| d.as_nanos()).unwrap_or(0);
    let counter = COUNTER.fetch_add(1, Ordering::Relaxed);
    PathBuf::from(format!(".{}{}{}-{}-{:x}-{}", file_name.to_string_lossy(), TEMP_MARKER, std::process::id(), counter, nanos, attempt))
}

#[cfg(unix)]
fn open_temp(temp: &Path) -> io::Result<File> {
    use std::os::unix::fs::OpenOptionsExt;
    OpenOptions::new().write(true).create_new(true).mode(0o600).custom_flags(libc::O_NOFOLLOW | libc::O_CLOEXEC).open(temp)
}

#[cfg(windows)]
fn open_temp(temp: &Path) -> io::Result<File> {
    crate::fs_windows::create_new_owner_only(temp)
}

#[cfg(not(any(unix, windows)))]
fn open_temp(temp: &Path) -> io::Result<File> {
    OpenOptions::new().write(true).create_new(true).open(temp)
}

/// Renames `temp` over `path`. Windows: retries a sharing violation (32/33) and an access denial (5: another handle, often a scanner, holds the
/// target open without delete sharing; seen replacing a lease's process.json on the Dell) for about one second in all, backing off.
pub fn rename_replace(temp: &Path, path: &Path) -> io::Result<()> {
    #[cfg(windows)]
    {
        // Another process holding the replaced file without delete sharing (a virus scan of a file written a moment ago) refuses the
        // rename for as long as it holds it: 1 s was not enough under a full gate's load (the reservation record, 2026-11-06, twice).
        let started = std::time::Instant::now();
        let mut attempt: u64 = 0;
        loop {
            match std::fs::rename(temp, path) {
                Ok(()) => return Ok(()),
                Err(e) if matches!(e.raw_os_error(), Some(5) | Some(32) | Some(33)) && started.elapsed() < std::time::Duration::from_secs(10) => {
                    attempt += 1;
                    std::thread::sleep(std::time::Duration::from_millis((5 * attempt).min(250)));
                }
                Err(e) => return Err(e),
            }
        }
    }
    #[cfg(not(windows))]
    std::fs::rename(temp, path)
}

/// Atomically replace `path` with `bytes`, owner-only, fsyncing the temp
/// file before rename and the parent directory after it on unix.
pub fn atomic_write_private(path: &Path, bytes: &[u8]) -> io::Result<()> {
    let parent = match path.parent() {
        Some(p) if !p.as_os_str().is_empty() => p.to_path_buf(),
        _ => PathBuf::from("."),
    };
    let file_name = path.file_name().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "path has no file name"))?;
    let mut last_err = None;
    for attempt in 0..TEMP_ATTEMPTS {
        let temp = parent.join(temp_name(file_name, attempt));
        let mut file = match open_temp(&temp) {
            Ok(f) => f,
            Err(e) if e.kind() == io::ErrorKind::AlreadyExists => {
                last_err = Some(e);
                continue;
            }
            Err(e) => return Err(e),
        };
        let result = file
            .write_all(bytes)
            .and_then(|()| durable_sync(&file))
            .and_then(|()| {
                drop(file);
                rename_replace(&temp, path)
            })
            .and_then(|()| sync_dir(&parent));
        if result.is_err() {
            let _ = std::fs::remove_file(&temp);
        }
        return result;
    }
    Err(last_err.unwrap_or_else(|| io::Error::new(io::ErrorKind::AlreadyExists, "could not create temp file")))
}

/// Publishes `bytes` at `path` as a new owner-only file, durably and without ever replacing one: the content is written to an owner-only temp
/// created with its protection in the creating call (Unix: mode 0600, no-follow; Windows: a DACL granting the current token's user only, applied
/// by `CreateFileW`), synced, hard-linked to `path` (`AlreadyExists` when a file is there, on Unix and NTFS, so a concurrent creator never
/// overwrites the key another one published), the temp removed and the directory synced. The result is then checked from its metadata
/// ([`verify_owner_only`]); a file that is not owner-only is removed and refused. A crash or error at any stage leaves at most a temp, never a
/// partial `path`. Used for secrets (the attestation key), where the replacing [`atomic_write_private`] would be wrong.
pub fn publish_new_private(path: &Path, bytes: &[u8]) -> io::Result<()> {
    let parent = match path.parent() {
        Some(p) if !p.as_os_str().is_empty() => p.to_path_buf(),
        _ => PathBuf::from("."),
    };
    let file_name = path.file_name().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "path has no file name"))?;
    let mut last_err = None;
    for attempt in 0..TEMP_ATTEMPTS {
        let temp = parent.join(temp_name(file_name, attempt));
        let mut file = match open_temp(&temp) {
            Ok(f) => f,
            Err(e) if e.kind() == io::ErrorKind::AlreadyExists => {
                last_err = Some(e);
                continue;
            }
            Err(e) => return Err(e),
        };
        let written = file.write_all(bytes).and_then(|()| durable_sync(&file));
        drop(file);
        let published = written.and_then(|()| verify_owner_only(&temp)).and_then(|()| std::fs::hard_link(&temp, path));
        let _ = std::fs::remove_file(&temp);
        published?;
        if let Err(error) = verify_owner_only(path) {
            // Never leave a secret behind that another account can read.
            let _ = std::fs::remove_file(path);
            return Err(error);
        }
        return sync_dir(&parent);
    }
    Err(last_err.unwrap_or_else(|| io::Error::new(io::ErrorKind::AlreadyExists, "could not create temp file")))
}

/// Checks from the file's own metadata that only its owner can reach it: Unix, owned by this user with no group or world bits; Windows, owned by
/// the current token's user with a DACL that names no one but that user and SYSTEM. An error names what is wrong.
pub fn verify_owner_only(path: &Path) -> io::Result<()> {
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        let meta = std::fs::symlink_metadata(path)?;
        // SAFETY: geteuid has no preconditions.
        let uid = unsafe { libc::geteuid() };
        owner_only_unix(meta.mode(), meta.uid(), uid, path)
    }
    #[cfg(windows)]
    {
        crate::fs_windows::verify_owner_only(path)
    }
    #[cfg(not(any(unix, windows)))]
    {
        let _ = path;
        Ok(())
    }
}

/// The Unix rule of [`verify_owner_only`] over plain values, so every host tests it.
#[cfg_attr(not(unix), allow(dead_code))]
fn owner_only_unix(mode: u32, owner: u32, current: u32, path: &Path) -> io::Result<()> {
    if owner != current {
        return Err(io::Error::new(io::ErrorKind::PermissionDenied, format!("{} is owned by uid {owner}, not this user ({current})", path.display())));
    }
    if mode & 0o077 != 0 {
        return Err(io::Error::new(io::ErrorKind::PermissionDenied, format!("{} is reachable by group or others (mode {:o})", path.display(), mode & 0o777)));
    }
    Ok(())
}
