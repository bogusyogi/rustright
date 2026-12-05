//! Managed-volume identity and capacity.
//!
//! Filesystem and command access sit behind [`VolumeSystem`] so the parsing and
//! identity rules can be tested on any host. [`SystemVolumes`] is the real implementation.

use crate::paths::Platform;
use rustright_core::{ErrorCode, RkError, RkResult};
use std::io;

const MAX_SAFE_INTEGER: u64 = 9_007_199_254_740_991;

/// Filesystem statistics for a path, as `statfs` reports them: blocks and block size.
/// On Windows the total byte count is reported as `blocks` with `block_size` 1.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Statfs {
    pub blocks: u64,
    pub block_size: u64,
}

/// The volume identity and capacity of a managed root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ManagedVolume {
    /// The canonical path that was inspected.
    pub path: String,
    pub volume_id: Option<String>,
    pub capacity_bytes: u64,
    pub mounted: bool,
    pub writable: bool,
}

/// Everything volume discovery touches on the host.
pub trait VolumeSystem {
    /// Resolves symbolic links.
    fn canonical_path(&self, path: &str) -> io::Result<String>;
    fn statfs(&self, path: &str) -> io::Result<Statfs>;
    /// Runs a program and returns its standard output. A non-zero exit is an error.
    fn run(&self, program: &str, args: &[String]) -> io::Result<String>;
}

/// The real host. Command output is read through `std::process::Command`.
#[derive(Debug, Default, Clone, Copy)]
pub struct SystemVolumes;

impl VolumeSystem for SystemVolumes {
    fn canonical_path(&self, path: &str) -> io::Result<String> {
        Ok(rustright_core::canonicalize(path)?.to_string_lossy().into_owned())
    }

    fn statfs(&self, path: &str) -> io::Result<Statfs> {
        statfs_host(path)
    }

    fn run(&self, program: &str, args: &[String]) -> io::Result<String> {
        let mut command = std::process::Command::new(program);
        command.args(args);
        rustright_core::spawn::windowless(&mut command);
        let output = command.output()?;
        if !output.status.success() {
            return Err(io::Error::other(format!("{program} exited with {}", output.status)));
        }
        Ok(String::from_utf8_lossy(&output.stdout).into_owned())
    }
}

#[cfg(unix)]
fn statfs_host(path: &str) -> io::Result<Statfs> {
    let c_path = std::ffi::CString::new(path).map_err(|e| io::Error::new(io::ErrorKind::InvalidInput, e))?;
    // SAFETY: statvfs writes only into `buf`, which is a valid, zeroed out-buffer.
    let mut buf: libc::statvfs = unsafe { std::mem::zeroed() };
    // SAFETY: `c_path` is NUL-terminated and `buf` is valid for writes.
    if unsafe { libc::statvfs(c_path.as_ptr(), &mut buf) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(Statfs { blocks: buf.f_blocks as u64, block_size: buf.f_bsize as u64 })
}

#[cfg(windows)]
fn statfs_host(path: &str) -> io::Result<Statfs> {
    use windows_sys::Win32::Storage::FileSystem::GetDiskFreeSpaceExW;
    let wide: Vec<u16> = path.encode_utf16().chain(std::iter::once(0)).collect();
    let mut total: u64 = 0;
    // SAFETY: `wide` is NUL-terminated; `total` is a valid out-pointer; the other out-pointers may be null.
    let ok = unsafe { GetDiskFreeSpaceExW(wide.as_ptr(), std::ptr::null_mut(), &mut total, std::ptr::null_mut()) };
    if ok == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(Statfs { blocks: total, block_size: 1 })
}

#[cfg(not(any(unix, windows)))]
fn statfs_host(_path: &str) -> io::Result<Statfs> {
    Err(io::Error::new(io::ErrorKind::Unsupported, "volume statistics are not available on this platform"))
}

fn unreadable(message: impl Into<String>) -> RkError {
    RkError::coded(ErrorCode::ExternalRootUnreadable, message)
}

/// Capacity as blocks times block size, which must be a safe integer.
pub fn capacity_from_stats(stats: &Statfs) -> RkResult<u64> {
    if stats.blocks < 1 || stats.block_size < 1 {
        return Err(unreadable("managed volume capacity is unavailable"));
    }
    stats.blocks.checked_mul(stats.block_size).filter(|capacity| (1..=MAX_SAFE_INTEGER).contains(capacity)).ok_or_else(|| unreadable("managed volume capacity is out of range"))
}

/// Parses `df` output: the mount point is the last line's fields from the sixth onward.
fn mount_point_from_df(output: &str) -> Option<String> {
    let last = output.trim().lines().last()?;
    let fields: Vec<&str> = last.split_whitespace().collect();
    let mount = fields.get(5..).unwrap_or(&[]).join(" ");
    (!mount.is_empty()).then_some(mount)
}

/// Reads the first `<key>NAME</key><string>VALUE</string>` pair from a plist.
fn plist_value(xml: &str, key: &str) -> Option<String> {
    let needle = format!("<key>{key}</key>");
    let mut rest = xml;
    while let Some(position) = rest.find(&needle) {
        let after = &rest[position + needle.len()..];
        if let Some(body) = after.trim_start().strip_prefix("<string>") {
            if let Some(end) = body.find("</string>") {
                let value = &body[..end];
                if !value.is_empty() && !value.contains('<') {
                    return Some(value.to_string());
                }
            }
        }
        rest = after;
    }
    None
}

fn discover_volume_id(path: &str, platform: Platform, system: &dyn VolumeSystem) -> Option<String> {
    match platform {
        Platform::Darwin => {
            // diskutil accepts a device or mount point, not a directory inside the volume.
            let df = system.run("df", &["-P".to_string(), path.to_string()]).ok()?;
            let mount = mount_point_from_df(&df).unwrap_or_else(|| path.to_string());
            let info = system.run("diskutil", &["info".to_string(), "-plist".to_string(), mount]).ok()?;
            plist_value(&info, "VolumeUUID").or_else(|| plist_value(&info, "APFSVolumeUUID"))
        }
        Platform::Windows => {
            let escaped = path.replace('\'', "''");
            let script = format!("(Get-Volume -FilePath '{escaped}').UniqueId");
            let args = ["-NoProfile".to_string(), "-NonInteractive".to_string(), "-Command".to_string(), script];
            let output = system.run("powershell.exe", &args).ok()?;
            output.trim().split(['\r', '\n']).find(|line| !line.is_empty()).map(str::to_string)
        }
        // `statfs` provides no filesystem id here, so the identity is always null.
        Platform::Other => None,
    }
}

/// Resolves the identity and capacity of the volume that holds `path`.
///
/// Callers must compare the returned identity with the configured one before mutating anything.
/// Failures use [`ErrorCode::ExternalRootUnreadable`].
pub fn discover_managed_volume(path: &str, platform: Platform, system: &dyn VolumeSystem) -> RkResult<ManagedVolume> {
    if path.is_empty() {
        return Err(RkError::coded(ErrorCode::ConfigInvalid, "managed volume path is required"));
    }
    let canonical = system.canonical_path(path).map_err(|e| unreadable(format!("managed volume path cannot be resolved: {e}")))?;
    let stats = system.statfs(&canonical).map_err(|e| unreadable(format!("managed volume capacity is unavailable: {e}")))?;
    let capacity_bytes = capacity_from_stats(&stats)?;
    let volume_id = match discover_volume_id(&canonical, platform, system) {
        None => None,
        Some(id) => {
            let trimmed = id.trim();
            if trimmed.is_empty() {
                return Err(unreadable("managed volume identity is invalid"));
            }
            Some(trimmed.to_string())
        }
    };
    Ok(ManagedVolume { path: canonical, volume_id, capacity_bytes, mounted: true, writable: true })
}
