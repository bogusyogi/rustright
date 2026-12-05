//! Durable, no-replace publication for offline recovery records.
//!
//! This is an I/O primitive, not authorization to publish a revocation. The
//! caller must independently establish the full recovery preconditions, verify
//! the signed record, and retain exclusive control of the directory and locks.

use std::ffi::CString;
use std::fs::{self, OpenOptions};
use std::io::{self, Read, Write};
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::path::Path;

/// Publish exactly `bytes`, or recognize an identical previous publication.
/// Any error after the hard link may mean the record exists without a proven
/// directory sync; callers must retain their fence and retry or inspect it.
pub fn publish_new_or_identical(path: &Path, bytes: &[u8]) -> io::Result<()> {
    publish_with_hook(path, bytes, || Ok(()))
}

#[allow(clippy::unnecessary_cast)] // stat device/inode types differ between Unix targets.
fn publish_with_hook(path: &Path, bytes: &[u8], after_link: impl FnOnce() -> io::Result<()>) -> io::Result<()> {
    const MAX_RECORD: usize = 1024 * 1024;
    if bytes.is_empty() || bytes.len() > MAX_RECORD || !path.is_absolute() {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "invalid recovery record or path"));
    }
    let parent = path.parent().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "missing recovery record parent"))?;
    let name = path.file_name().and_then(|n| n.to_str()).ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "invalid recovery record name"))?;
    if name.len() != 64 || !name.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)) {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "invalid recovery record key"));
    }
    let directory = OpenOptions::new().read(true).custom_flags(libc::O_NOFOLLOW | libc::O_DIRECTORY).open(parent)?;
    let original_directory = directory.metadata()?;
    let check_directory = || -> io::Result<()> {
        let current = fs::symlink_metadata(parent)?;
        if !current.is_dir() || current.dev() != original_directory.dev() || current.ino() != original_directory.ino() {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "recovery directory changed"));
        }
        Ok(())
    };
    check_directory()?;
    let temporary = CString::new(format!(".{name}.{}.tmp", uuid::Uuid::new_v4())).map_err(io::Error::other)?;
    let final_name = CString::new(name).map_err(io::Error::other)?;
    let dirfd = directory.as_raw_fd();
    let mut temp_created = false;
    let result = (|| {
        // SAFETY: dirfd and the NUL-terminated name remain valid; a successful
        // open returns a new descriptor owned by File.
        let fd = unsafe { libc::openat(dirfd, temporary.as_ptr(), libc::O_WRONLY | libc::O_CREAT | libc::O_EXCL | libc::O_NOFOLLOW | libc::O_CLOEXEC, 0o600) };
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        temp_created = true;
        // SAFETY: fd is newly opened and transferred to exactly one File.
        let mut file = unsafe { fs::File::from_raw_fd(fd) };
        // SAFETY: fd belongs to file and is open for writing. Set the mode
        // explicitly so a restrictive umask cannot publish an unreadable file.
        if unsafe { libc::fchmod(file.as_raw_fd(), 0o600) } != 0 {
            return Err(io::Error::last_os_error());
        }
        if file.metadata()?.mode() & 0o777 != 0o600 {
            return Err(io::Error::new(io::ErrorKind::PermissionDenied, "cannot secure recovery temporary"));
        }
        file.write_all(bytes)?;
        rustright_core::fs::durable_sync(&file)?;
        drop(file);
        // SAFETY: both paths are relative names within the opened directory.
        if unsafe { libc::linkat(dirfd, temporary.as_ptr(), dirfd, final_name.as_ptr(), 0) } != 0 {
            let error = io::Error::last_os_error();
            if error.kind() != io::ErrorKind::AlreadyExists {
                return Err(error);
            }
        }
        after_link()?;
        // SAFETY: the open directory and relative temporary name remain valid.
        if unsafe { libc::unlinkat(dirfd, temporary.as_ptr(), 0) } != 0 {
            return Err(io::Error::last_os_error());
        }
        temp_created = false;
        // SAFETY: the directory and relative final name remain valid.
        let fd = unsafe { libc::openat(dirfd, final_name.as_ptr(), libc::O_RDONLY | libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_CLOEXEC) };
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: fd is newly opened and transferred to exactly one File.
        let mut existing = unsafe { fs::File::from_raw_fd(fd) };
        let metadata = existing.metadata()?;
        // SAFETY: geteuid has no preconditions.
        let user = unsafe { libc::geteuid() };
        if !metadata.is_file() || metadata.uid() != user || metadata.mode() & 0o077 != 0 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "recovery record is not a private regular file"));
        }
        let mut actual = Vec::new();
        (&mut existing).take((MAX_RECORD + 1) as u64).read_to_end(&mut actual)?;
        if actual != bytes {
            return Err(io::Error::new(io::ErrorKind::AlreadyExists, "different recovery record already exists"));
        }
        // A killed publisher can leave its UUID temporary as a hard link to
        // the final inode. Only remove a name in our exact namespace whose
        // opened inode is the already-verified final inode. Exclusive control
        // of the directory and its writers remains a caller precondition.
        check_directory()?;
        let prefix = format!(".{name}.");
        for entry in fs::read_dir(parent)? {
            let entry = entry?;
            let filename = entry.file_name();
            let Some(filename) = filename.to_str() else { continue };
            let Some(id) = filename.strip_prefix(&prefix).and_then(|s| s.strip_suffix(".tmp")) else { continue };
            if !uuid::Uuid::parse_str(id).is_ok_and(|parsed| parsed.to_string() == id) {
                continue;
            }
            let candidate = CString::new(filename).map_err(io::Error::other)?;
            // SAFETY: the directory, relative name, and stat output are valid.
            let mut found = std::mem::MaybeUninit::<libc::stat>::uninit();
            if unsafe { libc::fstatat(dirfd, candidate.as_ptr(), found.as_mut_ptr(), libc::AT_SYMLINK_NOFOLLOW) } != 0 {
                return Err(io::Error::last_os_error());
            }
            // SAFETY: successful fstatat initialized the stat structure.
            let found = unsafe { found.assume_init() };
            if found.st_dev as u64 == metadata.dev() && found.st_ino as u64 == metadata.ino() {
                // SAFETY: exclusive directory control excludes name replacement.
                if unsafe { libc::unlinkat(dirfd, candidate.as_ptr(), 0) } != 0 {
                    return Err(io::Error::last_os_error());
                }
            }
        }
        if existing.metadata()?.nlink() != 1 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "recovery record has an unrecognized alias"));
        }
        rustright_core::fs::durable_sync(&existing)?;
        rustright_core::fs::durable_sync(&directory)?;
        check_directory()?;
        // SAFETY: the directory and relative final name remain valid.
        let fd = unsafe { libc::openat(dirfd, final_name.as_ptr(), libc::O_RDONLY | libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_CLOEXEC) };
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: fd is newly opened and transferred to exactly one File.
        let readback = unsafe { fs::File::from_raw_fd(fd) };
        let final_metadata = readback.metadata()?;
        if metadata.dev() != final_metadata.dev() || metadata.ino() != final_metadata.ino() || final_metadata.nlink() != 1 {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "recovery record changed during publication"));
        }
        check_directory()
    })();
    if temp_created {
        // SAFETY: this name belongs to this invocation and dirfd is still open.
        let _ = unsafe { libc::unlinkat(dirfd, temporary.as_ptr(), 0) };
    }
    result
}

#[cfg(test)]
mod tests {
    use super::*;

    // Opt-in native qualification evidence. The caller supplies a fresh,
    // private directory; ordinary test runs do not write outside their tempdir.
    fn record_native_evidence(name: &str, temp: &Path, details: serde_json::Value) {
        let Some(dir) = std::env::var_os("RUSTRIGHT_RECOVERY_TEST_EVIDENCE_DIR") else { return };
        let temp = fs::canonicalize(temp).unwrap();
        let executable = fs::canonicalize(std::env::current_exe().unwrap()).unwrap();
        // SAFETY: geteuid has no preconditions.
        let effective_uid = unsafe { libc::geteuid() };
        let evidence = serde_json::json!({
            "test": name,
            "tempPath": temp,
            "tempDevice": fs::metadata(&temp).unwrap().dev(),
            "effectiveUid": effective_uid,
            "testExecutable": executable,
            "details": details,
        });
        let path = Path::new(&dir).join(format!("{name}.json"));
        let mut file = OpenOptions::new().write(true).create_new(true).mode(0o600).open(path).unwrap();
        writeln!(file, "{evidence}").unwrap();
        file.sync_all().unwrap();
    }

    #[test]
    fn publication_is_idempotent_and_does_not_replace() {
        let dir = tempfile::tempdir().unwrap();
        let key = "a".repeat(64);
        let path = dir.path().join(key);
        publish_new_or_identical(&path, b"first").unwrap();
        publish_new_or_identical(&path, b"first").unwrap();
        assert_eq!(publish_new_or_identical(&path, b"other").unwrap_err().kind(), io::ErrorKind::AlreadyExists);
        assert_eq!(fs::read(path).unwrap(), b"first");
    }

    #[test]
    fn refuses_symlink_destination_and_invalid_key() {
        let dir = tempfile::tempdir().unwrap();
        let target = dir.path().join("target");
        fs::write(&target, b"first").unwrap();
        let path = dir.path().join("b".repeat(64));
        std::os::unix::fs::symlink(&target, &path).unwrap();
        assert!(publish_new_or_identical(&path, b"first").is_err());
        assert_eq!(fs::read(&target).unwrap(), b"first");
        assert!(publish_new_or_identical(&dir.path().join("not-a-key"), b"first").is_err());
    }

    #[test]
    fn uncertain_link_is_retried_without_replacement() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("c".repeat(64));
        assert!(publish_with_hook(&path, b"record", || Err(io::Error::other("injected failure after link"))).is_err());
        assert_eq!(fs::read(&path).unwrap(), b"record");
        publish_new_or_identical(&path, b"record").unwrap();
        assert!(publish_new_or_identical(&path, b"different").is_err());
    }

    #[test]
    fn refuses_replaced_directory_and_existing_alias() {
        let root = tempfile::tempdir().unwrap();
        let parent = root.path().join("records");
        let moved = root.path().join("moved");
        fs::create_dir(&parent).unwrap();
        let path = parent.join("d".repeat(64));
        let result = publish_with_hook(&path, b"record", || {
            fs::rename(&parent, &moved)?;
            fs::create_dir(&parent)
        });
        assert!(result.is_err());
        assert!(!path.exists());
        assert_eq!(fs::read(moved.join("d".repeat(64))).unwrap(), b"record");

        let aliased = parent.join("e".repeat(64));
        let other = parent.join("other");
        fs::write(&aliased, b"record").unwrap();
        fs::set_permissions(&aliased, std::os::unix::fs::PermissionsExt::from_mode(0o600)).unwrap();
        fs::hard_link(&aliased, &other).unwrap();
        assert!(publish_new_or_identical(&aliased, b"record").is_err());
    }

    #[test]
    fn crash_after_link_is_recoverable() {
        const CHILD: &str = "RUSTRIGHT_RECOVERY_CRASH_TEST_PATH";
        if let Some(path) = std::env::var_os(CHILD) {
            let _ = publish_with_hook(Path::new(&path), b"record", || {
                // The parent kills this child only after the link exists. A
                // self-directed signal can be delivered after this hook returns.
                let _marker = fs::OpenOptions::new().write(true).create_new(true).open(Path::new(&path).with_file_name("crash-ready"))?;
                loop {
                    std::thread::park();
                }
            });
            panic!("test child did not reach the crash point");
        }
        let root = tempfile::tempdir().unwrap();
        let path = root.path().join("f".repeat(64));
        struct ReapChild(Option<std::process::Child>);
        impl Drop for ReapChild {
            fn drop(&mut self) {
                if let Some(child) = &mut self.0 {
                    let _ = child.kill();
                    let _ = child.wait();
                }
            }
        }
        let mut child_cmd = std::process::Command::new(std::env::current_exe().unwrap());
        child_cmd.args(["--exact", "recovery_publish::tests::crash_after_link_is_recoverable"]).env(CHILD, &path);
        rustright_core::spawn::windowless(&mut child_cmd);
        let child = child_cmd.spawn().unwrap();
        let mut child = ReapChild(Some(child));
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(20);
        while !root.path().join("crash-ready").exists() {
            assert!(child.0.as_mut().unwrap().try_wait().unwrap().is_none(), "child exited before the crash point");
            assert!(std::time::Instant::now() < deadline, "child did not reach the crash point");
            std::thread::sleep(std::time::Duration::from_millis(10));
        }
        child.0.as_mut().unwrap().kill().unwrap();
        let status = child.0.as_mut().unwrap().wait().unwrap();
        drop(child.0.take());
        use std::os::unix::process::ExitStatusExt;
        assert_eq!(status.signal(), Some(libc::SIGKILL));
        let original = fs::metadata(&path).unwrap();
        assert_eq!(original.nlink(), 2);
        publish_new_or_identical(&path, b"record").unwrap();
        let recovered = fs::metadata(&path).unwrap();
        assert_eq!((recovered.dev(), recovered.ino()), (original.dev(), original.ino()));
        assert_eq!(recovered.nlink(), 1);
        record_native_evidence(
            "crash-after-link",
            root.path(),
            serde_json::json!({
                "childSignal": status.signal(), "beforeDevice": original.dev(), "beforeInode": original.ino(), "beforeLinks": original.nlink(),
                "afterDevice": recovered.dev(), "afterInode": recovered.ino(), "afterLinks": recovered.nlink(),
            }),
        );
    }

    #[test]
    fn restrictive_umask_keeps_record_usable() {
        const CHILD: &str = "RUSTRIGHT_RECOVERY_UMASK_TEST_PATH";
        if let Some(path) = std::env::var_os(CHILD) {
            // SAFETY: this is an isolated subprocess, not the test runner.
            unsafe { libc::umask(0o777) };
            publish_new_or_identical(Path::new(&path), b"record").unwrap();
            assert_eq!(fs::read(&path).unwrap(), b"record");
            assert_eq!(fs::metadata(path).unwrap().mode() & 0o777, 0o600);
            return;
        }
        let root = tempfile::tempdir().unwrap();
        let path = root.path().join("a".repeat(64));
        let mut status_cmd = std::process::Command::new(std::env::current_exe().unwrap());
        status_cmd.args(["--exact", "recovery_publish::tests::restrictive_umask_keeps_record_usable"]).env(CHILD, &path);
        rustright_core::spawn::windowless(&mut status_cmd);
        let status = status_cmd.status().unwrap();
        assert!(status.success());
        assert_eq!(fs::read(&path).unwrap(), b"record");
        let metadata = fs::metadata(&path).unwrap();
        assert_eq!(metadata.mode() & 0o777, 0o600);
        record_native_evidence("restrictive-umask", root.path(), serde_json::json!({ "mode": metadata.mode() & 0o777, "device": metadata.dev(), "inode": metadata.ino() }));
    }
}
