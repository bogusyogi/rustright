//! File helpers shared by the install modules: atomic replacement, directory sync
//! with the Windows EPERM allowance, tree copy that never follows links, base64 for
//! the rollback snapshot, and digests. Node counterparts: `writeRuntimeFileAtomic`,
//! `atomicWrite`, `syncDirectoryForPlatform`, `copyFile`/`cp` use in `control-migration.mjs`.

use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use sha2::{Digest, Sha256};
use std::fs::{self, File, OpenOptions};
use std::io::{self, Write};
use std::path::Path;
use uuid::Uuid;

/// Lowercase hex SHA-256 of `bytes`.
pub fn sha256_hex(bytes: &[u8]) -> String {
    hex::encode(Sha256::digest(bytes))
}

/// Lowercase hex SHA-256 of a file's bytes.
pub fn sha256_file(path: &Path) -> io::Result<String> {
    Ok(sha256_hex(&fs::read(path)?))
}

/// True when `value` is hex of a length within `min..=max`, case-insensitively.
pub fn is_hex_digest(value: &str, min: usize, max: usize) -> bool {
    (min..=max).contains(&value.len()) && value.bytes().all(|byte| byte.is_ascii_hexdigit())
}

/// The immutable identifiers Node accepts for versions and labels: `[A-Za-z0-9._-]+`.
pub fn is_safe_identifier(value: &str) -> bool {
    !value.is_empty() && value.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'_' | b'-'))
}

/// A fresh 64-character hex token from two random UUIDv4 values.
pub fn random_token() -> String {
    format!("{}{}", Uuid::new_v4().simple(), Uuid::new_v4().simple())
}

/// A name unique to this process run, `prefix` followed by a UUID.
pub fn unique_name(prefix: &str) -> String {
    format!("{prefix}{}", Uuid::new_v4().simple())
}

/// Sets the permission bits on Unix; on Windows only the owner-write bit is honoured.
pub fn set_mode(path: &Path, mode: u32) -> io::Result<()> {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(path, fs::Permissions::from_mode(mode))
    }
    #[cfg(not(unix))]
    {
        let mut permissions = fs::metadata(path)?.permissions();
        permissions.set_readonly(mode & 0o200 == 0);
        fs::set_permissions(path, permissions)
    }
}

/// Writes `bytes` to `path` by temp file, fsync and rename, then syncs the parent
/// directory. The temp file is removed on failure. Node `writeRuntimeFileAtomic`.
pub fn write_atomic(path: &Path, bytes: &[u8], mode: u32, platform: Platform) -> RkResult<()> {
    let parent = path.parent().ok_or_else(|| RkError::new(format!("path has no parent: {}", path.display())))?;
    fs::create_dir_all(parent).map_err(io_err)?;
    // Already these bytes: nothing to replace. An agent shim (`agent-bin\cargo.exe`) is usually unchanged across a
    // cutover and its rollback, and it is running whenever an agent builds. Windows only: a Unix write also sets
    // the mode, which an identical file may not have.
    if cfg!(windows) && fs::read(path).is_ok_and(|current| current == bytes) {
        return Ok(());
    }
    let name = path.file_name().map(|name| name.to_string_lossy().into_owned()).unwrap_or_default();
    let temporary = parent.join(format!(".{name}-{}.tmp", Uuid::new_v4().simple()));
    let result = (|| -> RkResult<()> {
        let mut file = create_new_with_mode(&temporary, mode).map_err(io_err)?;
        file.write_all(bytes).map_err(io_err)?;
        rustright_core::fs::durable_sync(&file).map_err(io_err)?;
        drop(file);
        replace_file(&temporary, path, parent, &name).map_err(io_err)?;
        sync_directory(parent, platform)
    })();
    if result.is_err() {
        let _ = fs::remove_file(&temporary);
    }
    result
}

/// Renames `temporary` over `path`. Windows refuses to replace an executable that is running (an agent's build runs
/// `agent-bin\cargo.exe` for as long as it waits, and a cutover holds new work): the 2026-10-23 Dell rollback failed
/// so, "Access is denied" (rustright#132). It does let a running executable be renamed, so the old file is moved
/// aside first, then the new one put in place; the aside copy goes once nothing runs it (here or on a later write).
fn replace_file(temporary: &Path, path: &Path, parent: &Path, name: &str) -> io::Result<()> {
    remove_replaced_copies(parent, name);
    match fs::rename(temporary, path) {
        Err(error) if is_transient_rename_error(&error) && path.is_file() => {
            let aside = parent.join(format!(".{name}-{}.replaced", Uuid::new_v4().simple()));
            rename_with_retry(path, &aside)?;
            if let Err(error) = rename_with_retry(temporary, path) {
                let _ = fs::rename(&aside, path);
                return Err(error);
            }
            let _ = fs::remove_file(&aside);
            Ok(())
        }
        other => other,
    }
}

/// Best effort: earlier aside copies of `name` that nothing runs any more.
fn remove_replaced_copies(parent: &Path, name: &str) {
    let prefix = format!(".{name}-");
    let Ok(entries) = fs::read_dir(parent) else { return };
    for entry in entries.flatten() {
        let file = entry.file_name().to_string_lossy().into_owned();
        if file.starts_with(&prefix) && file.ends_with(".replaced") {
            let _ = fs::remove_file(entry.path());
        }
    }
}

fn create_new_with_mode(path: &Path, mode: u32) -> io::Result<File> {
    let mut options = OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(mode);
    }
    #[cfg(not(unix))]
    let _ = mode;
    options.open(path)
}

/// Fsyncs a directory. On Windows a directory cannot always be opened for sync, so
/// `PermissionDenied` is tolerated there and rejected on POSIX. Node `syncDirectoryForPlatform`.
pub fn sync_directory(path: &Path, platform: Platform) -> RkResult<()> {
    // The tolerance follows the host the directory is opened on, not only the declared
    // platform: a Windows host cannot open a directory for sync whatever platform is modelled.
    let platform = if cfg!(windows) { Platform::Windows } else { platform };
    sync_directory_with(path, platform, &|directory| File::open(directory))
}

/// [`sync_directory`] with the directory opener injected.
pub fn sync_directory_with(path: &Path, platform: Platform, open: &dyn Fn(&Path) -> io::Result<File>) -> RkResult<()> {
    match open(path).and_then(|directory| rustright_core::fs::durable_sync(&directory)) {
        Ok(()) => Ok(()),
        Err(error) if platform == Platform::Windows && error.kind() == io::ErrorKind::PermissionDenied => Ok(()),
        Err(error) => Err(io_err(error)),
    }
}

/// Creates a symbolic link to `target` at `link`. Directory links on Windows are chosen
/// by whether `target` is a directory when the link is created.
pub fn create_symlink(target: impl AsRef<Path>, link: impl AsRef<Path>) -> io::Result<()> {
    let (target, link) = (target.as_ref(), link.as_ref());
    #[cfg(unix)]
    {
        std::os::unix::fs::symlink(target, link)
    }
    #[cfg(windows)]
    {
        // A relative target is relative to the link's directory, not the process cwd.
        let resolved = match link.parent() {
            Some(parent) if target.is_relative() => parent.join(target),
            _ => target.to_path_buf(),
        };
        if resolved.is_dir() {
            std::os::windows::fs::symlink_dir(target, link)
        } else {
            std::os::windows::fs::symlink_file(target, link)
        }
    }
    #[cfg(not(any(unix, windows)))]
    {
        let _ = (target, link);
        Err(io::Error::new(io::ErrorKind::Unsupported, "symbolic links are not supported on this platform"))
    }
}

/// Removes a symbolic link without following it. A Windows directory link needs `remove_dir`.
pub fn remove_link(link: &Path) -> io::Result<()> {
    #[cfg(windows)]
    {
        fs::remove_dir(link).or_else(|_| fs::remove_file(link))
    }
    #[cfg(not(windows))]
    {
        fs::remove_file(link)
    }
}

/// Creates a forwarding alias for a directory: at `link`, a name that resolves to the existing directory `target`.
/// On Windows it is a directory junction (made through `cmd /c mklink /J`, which needs no privilege; a junction made by
/// an elevated process is the kind RedirectionGuard trusts, so the cutover runs elevated, rustright#9). Elsewhere it is
/// a symbolic link. `link` must not exist. Both paths must be absolute.
pub fn create_dir_alias(target: &Path, link: &Path) -> io::Result<()> {
    #[cfg(unix)]
    {
        std::os::unix::fs::symlink(target, link)
    }
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        let plain = |path: &Path| {
            let text = path.to_string_lossy().into_owned();
            match text.strip_prefix(r"\\?\") {
                Some(rest) if rest.as_bytes().get(1) == Some(&b':') => rest.to_owned(),
                _ => text,
            }
        };
        let (target, link) = (plain(target), plain(link));
        // The command line is handed to cmd.exe as written, so a character it would expand or split on is refused.
        if [&target, &link].iter().any(|text| text.contains(['"', '%', '^', '&', '|', '<', '>'])) {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, format!("cannot make a junction for {link} -> {target}: the path has a character cmd.exe would interpret")));
        }
        // `/S` keeps the outer quotes from being mistaken for part of the command.
        let mut command = std::process::Command::new("cmd.exe");
        command.args(["/D", "/S", "/C"]).raw_arg(format!("\"mklink /J \"{link}\" \"{target}\"\""));
        rustright_core::spawn::windowless(&mut command);
        let output = command.output()?;
        if output.status.success() {
            Ok(())
        } else {
            let detail = format!("{} {}", String::from_utf8_lossy(&output.stdout).trim(), String::from_utf8_lossy(&output.stderr).trim());
            Err(io::Error::other(format!("mklink /J {link} {target} failed: {}", detail.trim())))
        }
    }
    #[cfg(not(any(unix, windows)))]
    {
        let _ = (target, link);
        Err(io::Error::new(io::ErrorKind::Unsupported, "directory aliases are not supported on this platform"))
    }
}

/// Recursively copies `from` to a new `to` (which must not exist). Symlinks are
/// recreated verbatim, never followed, and sockets and FIFOs are skipped. Node `cp`
/// with `errorOnExist`, `verbatimSymlinks` and the socket/FIFO filter.
pub fn copy_tree(from: &Path, to: &Path) -> RkResult<()> {
    let metadata = fs::symlink_metadata(from).map_err(io_err)?;
    let file_type = metadata.file_type();
    if file_type.is_symlink() {
        let target = fs::read_link(from).map_err(io_err)?;
        return create_symlink(&target, to).map_err(io_err);
    }
    if is_special(&file_type) {
        return Ok(());
    }
    if file_type.is_dir() {
        fs::create_dir(to).map_err(io_err)?;
        for entry in fs::read_dir(from).map_err(io_err)? {
            let entry = entry.map_err(io_err)?;
            copy_tree(&entry.path(), &to.join(entry.file_name()))?;
        }
        return Ok(());
    }
    fs::copy(from, to).map(|_| ()).map_err(io_err)
}

#[cfg(unix)]
fn is_special(file_type: &fs::FileType) -> bool {
    use std::os::unix::fs::FileTypeExt;
    file_type.is_socket() || file_type.is_fifo()
}

#[cfg(not(unix))]
fn is_special(_file_type: &fs::FileType) -> bool {
    false
}

/// Removes a directory tree, retrying briefly on Windows where a handle may still be
/// releasing. Node `removeHealthProbeRoot` (`maxRetries: 3`, `retryDelay: 100`).
pub fn remove_tree_with_retry(path: &Path, platform: Platform) -> RkResult<()> {
    let attempts = if platform == Platform::Windows { 4 } else { 1 };
    let mut last = None;
    for attempt in 0..attempts {
        match fs::remove_dir_all(path) {
            Ok(()) => return Ok(()),
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
            Err(error) => last = Some(error),
        }
        if attempt + 1 < attempts {
            std::thread::sleep(std::time::Duration::from_millis(100));
        }
    }
    Err(io_err(last.unwrap_or_else(|| io::Error::other("remove failed"))))
}

/// Whether a rename failure is the Windows "something still holds a handle" family: access denied (5),
/// sharing violation (32) or lock violation (33). A just-stopped broker, a virus scanner or the search
/// indexer can hold the directory for a moment. Always false off Windows.
pub fn is_transient_rename_error(error: &io::Error) -> bool {
    cfg!(windows) && matches!(error.raw_os_error(), Some(5 | 32 | 33))
}

/// Renames `from` to `to`, retrying a bounded number of times on a transient Windows sharing failure
/// (about 10 s in total). Any other error, and every error off Windows, is returned at once.
pub fn rename_with_retry(from: &Path, to: &Path) -> io::Result<()> {
    rename_with_retry_using(from, to, 40, std::time::Duration::from_millis(250), &|a, b| fs::rename(a, b))
}

/// [`rename_with_retry`] with the rename, the attempt budget and the delay injected.
pub fn rename_with_retry_using(from: &Path, to: &Path, attempts: u32, delay: std::time::Duration, rename: &dyn Fn(&Path, &Path) -> io::Result<()>) -> io::Result<()> {
    let mut attempt = 1;
    loop {
        match rename(from, to) {
            Ok(()) => return Ok(()),
            Err(error) if attempt < attempts && is_transient_rename_error(&error) => {
                attempt += 1;
                std::thread::sleep(delay);
            }
            Err(error) => return Err(error),
        }
    }
}

/// Converts an I/O error into the crate's error type with its text preserved.
pub fn io_err(error: io::Error) -> RkError {
    RkError::new(error.to_string())
}

const BASE64: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

/// Standard base64 with padding, as Node's `Buffer#toString('base64')`.
pub fn base64_encode(input: &[u8]) -> String {
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    for chunk in input.chunks(3) {
        let b0 = chunk[0];
        let b1 = chunk.get(1).copied().unwrap_or(0);
        let b2 = chunk.get(2).copied().unwrap_or(0);
        let n = (u32::from(b0) << 16) | (u32::from(b1) << 8) | u32::from(b2);
        out.push(BASE64[(n >> 18) as usize & 63] as char);
        out.push(BASE64[(n >> 12) as usize & 63] as char);
        out.push(if chunk.len() > 1 { BASE64[(n >> 6) as usize & 63] as char } else { '=' });
        out.push(if chunk.len() > 2 { BASE64[n as usize & 63] as char } else { '=' });
    }
    out
}

/// Strict base64 decoder: length must be a multiple of four and padding only at the end.
pub fn base64_decode(text: &str) -> RkResult<Vec<u8>> {
    let invalid = || RkError::new("invalid base64 in rollback snapshot");
    let bytes = text.as_bytes();
    if bytes.len() % 4 != 0 {
        return Err(invalid());
    }
    let quads = bytes.len() / 4;
    let mut out = Vec::with_capacity(quads * 3);
    for (index, quad) in bytes.chunks(4).enumerate() {
        let pad = quad.iter().rev().take_while(|byte| **byte == b'=').count();
        if pad > 2 || (pad > 0 && index + 1 != quads) {
            return Err(invalid());
        }
        let mut n: u32 = 0;
        for &byte in &quad[..4 - pad] {
            n = (n << 6) | u32::from(base64_value(byte).ok_or_else(invalid)?);
        }
        n <<= 6 * pad as u32;
        out.push((n >> 16) as u8);
        if pad < 2 {
            out.push((n >> 8) as u8);
        }
        if pad < 1 {
            out.push(n as u8);
        }
    }
    Ok(out)
}

fn base64_value(byte: u8) -> Option<u8> {
    match byte {
        b'A'..=b'Z' => Some(byte - b'A'),
        b'a'..=b'z' => Some(byte - b'a' + 26),
        b'0'..=b'9' => Some(byte - b'0' + 52),
        b'+' => Some(62),
        b'/' => Some(63),
        _ => None,
    }
}
