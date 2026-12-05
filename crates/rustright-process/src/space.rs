//! Free space of the volume that holds a path: `GetDiskFreeSpaceExW` on Windows, `statvfs` elsewhere.
//! One implementation behind the broker's GC floor.

use rustright_core::{RkError, RkResult};
use std::path::Path;

/// Bytes free to an unprivileged writer, and the volume size.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct VolumeSpace {
    pub free_bytes: u64,
    pub total_bytes: u64,
}

fn nearest_existing(path: &Path) -> &Path {
    let mut current = path;
    while !current.exists() {
        match current.parent() {
            Some(parent) if !parent.as_os_str().is_empty() => current = parent,
            _ => break,
        }
    }
    current
}

/// Space of the volume holding `path`. The nearest existing ancestor is used when `path` is absent.
#[cfg(unix)]
pub fn volume_space(path: &Path) -> RkResult<VolumeSpace> {
    use std::os::unix::ffi::OsStrExt;
    let target = nearest_existing(path);
    let c_path = std::ffi::CString::new(target.as_os_str().as_bytes()).map_err(|_| RkError::new("free-space path contains NUL"))?;
    // SAFETY: `statvfs` writes into the zeroed struct we own; `c_path` is NUL-terminated.
    let stats = unsafe {
        let mut stats: libc::statvfs = std::mem::zeroed();
        if libc::statvfs(c_path.as_ptr(), &mut stats) != 0 {
            return Err(RkError::new(format!("statvfs failed: {}", std::io::Error::last_os_error())));
        }
        stats
    };
    let unit = stats.f_frsize as u64;
    Ok(VolumeSpace { free_bytes: (stats.f_bavail as u64).saturating_mul(unit), total_bytes: (stats.f_blocks as u64).saturating_mul(unit) })
}

#[cfg(windows)]
pub fn volume_space(path: &Path) -> RkResult<VolumeSpace> {
    use std::os::windows::ffi::OsStrExt;
    use windows_sys::Win32::Storage::FileSystem::GetDiskFreeSpaceExW;
    let target = nearest_existing(path);
    let wide: Vec<u16> = target.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
    let (mut available, mut total, mut free) = (0u64, 0u64, 0u64);
    // SAFETY: `wide` is NUL-terminated and the three out-pointers reference live locals.
    let ok = unsafe { GetDiskFreeSpaceExW(wide.as_ptr(), &mut available, &mut total, &mut free) };
    if ok == 0 {
        return Err(RkError::new(format!("GetDiskFreeSpaceExW failed: {}", std::io::Error::last_os_error())));
    }
    Ok(VolumeSpace { free_bytes: available, total_bytes: total })
}

#[cfg(not(any(unix, windows)))]
pub fn volume_space(_path: &Path) -> RkResult<VolumeSpace> {
    Err(RkError::new("free-space sampling is not ported for this platform"))
}
