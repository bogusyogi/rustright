//! A disposable disk image used as a lab data volume by V1 and V2.
//!
//! On macOS the image is a sparse APFS image: `hdiutil create -type SPARSE -fs APFS`
//! writes `vol.sparseimage`, and `hdiutil attach -nobrowse -mountpoint mnt` mounts it.
//! [`DiskImage::detach`] forces a detach, so a scenario can make the lab data volume
//! disappear without touching a real disk.
//!
//! On Windows the image is a VHDX driven by a diskpart script. That path is written
//! but has not been run: it is UNVERIFIED on this Mac.
//!
//! [`DiskImage`] removes its labs, detaches and deletes the image when it is
//! dropped, so a panicking scenario still leaves nothing mounted.

use crate::lab::{Host, Lab};
use rustright_core::{RkError, RkResult};
use std::fs::{self, File};
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

/// The image file name inside the directory given to [`DiskImage::create`].
const IMAGE_FILE: &str = if cfg!(windows) { "vol.vhdx" } else { "vol.sparseimage" };
/// The mountpoint directory, created inside the same directory.
pub const MOUNT_DIR: &str = "mnt";
/// Longest a single hdiutil or diskpart call may run.
const COMMAND_TIMEOUT: Duration = Duration::from_secs(180);
const DETACH_ATTEMPTS: u32 = 10;
const DETACH_RETRY: Duration = Duration::from_millis(500);
const FILL_CHUNK: usize = 1 << 20;

/// A disposable disk image attached at its mountpoint, plus the labs created on it.
pub struct DiskImage {
    image: PathBuf,
    mountpoint: PathBuf,
    host: Host,
    labs: Vec<Lab>,
}

impl DiskImage {
    /// Creates an image of `size_mb` MiB named `volume_name` in `dir`, and attaches it at `dir/mnt`.
    ///
    /// `dir` must exist and must not already hold an image. `host` is the template
    /// for labs made on this image: [`DiskImage::create_lab`] replaces its data volume.
    pub fn create(dir: &Path, volume_name: &str, size_mb: u64, host: &Host) -> RkResult<DiskImage> {
        let name_ok = !volume_name.is_empty() && volume_name.bytes().all(|byte| byte.is_ascii_alphanumeric() || byte == b'-');
        if !name_ok {
            return Err(RkError::new(format!("invalid volume name: {volume_name:?}")));
        }
        let mut disk = DiskImage { image: dir.join(IMAGE_FILE), mountpoint: mountpoint_for(dir), host: host.clone(), labs: Vec::new() };
        // `create_dir`, not `create_dir_all`: a leftover mountpoint is never reused.
        fs::create_dir(&disk.mountpoint).map_err(io_context("create image mountpoint"))?;
        platform::create(&disk.image, &disk.mountpoint, volume_name, size_mb)?;
        disk.attach()?;
        Ok(disk)
    }

    /// Whether the image is mounted right now. Checked against the system, not a flag.
    pub fn is_mounted(&self) -> bool {
        platform::is_mounted(&self.mountpoint)
    }

    /// Mounts the image at its mountpoint. A no-op when it is already mounted.
    pub fn attach(&mut self) -> RkResult<()> {
        if self.is_mounted() {
            return Ok(());
        }
        platform::attach(&self.image, &self.mountpoint)?;
        if !self.is_mounted() {
            return Err(RkError::new(format!("the image did not mount at {}", self.mountpoint.display())));
        }
        Ok(())
    }

    /// Force-detaches the image, retrying a bounded number of times. A no-op when it is not mounted.
    pub fn detach(&mut self) -> RkResult<()> {
        if !self.is_mounted() {
            return Ok(());
        }
        let mut last = String::from("still mounted after the detach");
        for _ in 0..DETACH_ATTEMPTS {
            match platform::detach(&self.image, &self.mountpoint) {
                Ok(()) if !self.is_mounted() => return Ok(()),
                Ok(()) => {}
                Err(error) => last = error.message,
            }
            thread::sleep(DETACH_RETRY);
        }
        Err(RkError::new(format!("cannot detach {}: {last}", self.mountpoint.display())))
    }

    /// Total capacity of the mounted volume, in bytes.
    pub fn total_bytes(&self) -> RkResult<u64> {
        self.require_mounted()?;
        platform::space(&self.mountpoint).map(|(total, _)| total)
    }

    /// Bytes available to unprivileged writers on the mounted volume.
    pub fn available_bytes(&self) -> RkResult<u64> {
        self.require_mounted()?;
        platform::space(&self.mountpoint).map(|(_, available)| available)
    }

    /// Writes filler into `<mountpoint>/<name>` one MiB at a time until the available
    /// space is at or below `target`. Never writes more than the space available now.
    /// Returns the bytes written.
    pub fn fill_until_available_at_most(&self, name: &str, target: u64) -> RkResult<u64> {
        self.require_mounted()?;
        let path = self.mountpoint.join(name);
        let mut file = File::create(&path).map_err(io_context("create filler file"))?;
        let mut chunk = vec![0u8; FILL_CHUNK];
        // Pseudo-random filler, so the volume cannot compress it away.
        let mut state: u64 = 0x9E37_79B9_7F4A_7C15;
        let mut written: u64 = 0;
        let budget = self.available_bytes()?;
        loop {
            rustright_core::fs::durable_sync(&file).map_err(io_context("sync filler file"))?;
            if self.available_bytes()? <= target {
                return Ok(written);
            }
            if written >= budget {
                return Err(RkError::new(format!("filler reached the volume's free space before the target {target}")));
            }
            for byte in chunk.iter_mut() {
                state ^= state << 13;
                state ^= state >> 7;
                state ^= state << 17;
                *byte = state as u8;
            }
            file.write_all(&chunk).map_err(io_context("write filler"))?;
            written += FILL_CHUNK as u64;
        }
    }

    /// Creates a lab whose data volume is this image's mountpoint. Fails while the image is detached.
    pub fn create_lab(&mut self, run_id: &str) -> RkResult<Lab> {
        self.require_mounted()?;
        let host = Host { data_volume: self.mountpoint.clone(), ..self.host.clone() };
        let lab = Lab::create(host, run_id)?;
        self.labs.push(lab.clone());
        Ok(lab)
    }

    /// Removes the control root and run directory of the lab `run_id` made on this image.
    pub fn cleanup_lab(&mut self, run_id: &str) -> RkResult<()> {
        match self.labs.iter().position(|lab| lab.run_id() == run_id) {
            Some(index) => self.labs.remove(index).cleanup(),
            None => Ok(()),
        }
    }

    /// Removes the labs still on this image, detaches it, and deletes the image file
    /// and mountpoint. Safe to call more than once. Keeps the image when it cannot detach.
    pub fn destroy(&mut self) -> RkResult<()> {
        let mut problems = Vec::new();
        for lab in std::mem::take(&mut self.labs) {
            if let Err(error) = lab.cleanup() {
                problems.push(error.message);
            }
        }
        if self.is_mounted() {
            if let Err(error) = self.detach() {
                return Err(RkError::new(format!("image kept in place: {}", error.message)));
            }
        }
        remove_file_if_present(&self.image)?;
        remove_dir_if_present(&self.mountpoint)?;
        if problems.is_empty() {
            Ok(())
        } else {
            Err(RkError::new(problems.join("; ")))
        }
    }

    fn require_mounted(&self) -> RkResult<()> {
        if self.is_mounted() {
            Ok(())
        } else {
            Err(RkError::new(format!("the image is not mounted at {}", self.mountpoint.display())))
        }
    }
}

impl Drop for DiskImage {
    fn drop(&mut self) {
        if let Err(error) = self.destroy() {
            eprintln!("rustright-parity: disk image {} not destroyed: {}", self.image.display(), error.message);
        }
    }
}

/// Where the image mounts. On Unix a short path under `/tmp`, because the lab's sccache
/// gateway socket lives under the data root and must fit macOS's 104-byte `sun_path`
/// limit. Windows keeps the mountpoint beside the image.
fn mountpoint_for(dir: &Path) -> PathBuf {
    if cfg!(unix) {
        let short = uuid::Uuid::new_v4().simple().to_string();
        PathBuf::from("/tmp").join(format!("rv{}", &short[..8]))
    } else {
        dir.join(MOUNT_DIR)
    }
}

fn remove_file_if_present(path: &Path) -> RkResult<()> {
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(RkError::new(format!("cannot remove {}: {error}", path.display()))),
    }
}

/// Removes an empty mountpoint. A directory that still has files is an error.
fn remove_dir_if_present(path: &Path) -> RkResult<()> {
    match fs::remove_dir(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(RkError::new(format!("cannot remove {}: {error}", path.display()))),
    }
}

fn io_context(context: &'static str) -> impl Fn(std::io::Error) -> RkError {
    move |error| RkError::new(format!("{context}: {error}"))
}

/// Runs `program` with `args`, bounded by [`COMMAND_TIMEOUT`]. Returns stdout on success.
fn run(program: &str, args: &[&str]) -> RkResult<String> {
    let mut command = Command::new(program);
    command.args(args).stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped());
    rustright_core::spawn::windowless(&mut command);
    let mut child = command.spawn().map_err(|error| RkError::new(format!("cannot run {program}: {error}")))?;
    let deadline = Instant::now() + COMMAND_TIMEOUT;
    loop {
        match child.try_wait().map_err(|error| RkError::new(format!("{program}: {error}")))? {
            Some(status) => {
                let stdout = read_pipe(child.stdout.take());
                let stderr = read_pipe(child.stderr.take());
                if status.success() {
                    return Ok(stdout);
                }
                return Err(RkError::new(format!("{program} {} failed ({status}): {}", args.first().copied().unwrap_or(""), stderr.trim())));
            }
            None if Instant::now() >= deadline => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(RkError::new(format!("{program} {} timed out", args.first().copied().unwrap_or(""))));
            }
            None => thread::sleep(Duration::from_millis(100)),
        }
    }
}

fn read_pipe<R: Read>(pipe: Option<R>) -> String {
    let mut text = String::new();
    if let Some(mut pipe) = pipe {
        let _ = pipe.read_to_string(&mut text);
    }
    text
}

fn path_text(path: &Path) -> RkResult<&str> {
    path.to_str().ok_or_else(|| RkError::new(format!("path is not valid UTF-8: {}", path.display())))
}

#[cfg(unix)]
mod platform {
    use super::{path_text, run, RkError, RkResult};
    use std::ffi::CString;
    use std::fs;
    use std::os::unix::fs::MetadataExt;
    use std::path::Path;

    pub fn create(image: &Path, _mountpoint: &Path, volume_name: &str, size_mb: u64) -> RkResult<()> {
        let size = format!("{size_mb}m");
        run("hdiutil", &["create", "-size", &size, "-fs", "APFS", "-type", "SPARSE", "-volname", volume_name, "-quiet", path_text(image)?]).map(|_| ())
    }

    pub fn attach(image: &Path, mountpoint: &Path) -> RkResult<()> {
        run("hdiutil", &["attach", "-nobrowse", "-noautoopen", "-mountpoint", path_text(mountpoint)?, path_text(image)?]).map(|_| ())
    }

    pub fn detach(_image: &Path, mountpoint: &Path) -> RkResult<()> {
        run("hdiutil", &["detach", "-force", path_text(mountpoint)?]).map(|_| ())
    }

    /// A mountpoint is mounted when its device differs from its parent's.
    pub fn is_mounted(mountpoint: &Path) -> bool {
        match (fs::metadata(mountpoint), mountpoint.parent().map(fs::metadata)) {
            (Ok(own), Some(Ok(parent))) => own.dev() != parent.dev(),
            _ => false,
        }
    }

    /// `(total, available)` bytes of the volume holding `path`.
    // `statvfs` fields are u64 on Linux and narrower on macOS, so the `u64::from` calls are needed on some targets only.
    #[allow(clippy::useless_conversion)]
    pub fn space(path: &Path) -> RkResult<(u64, u64)> {
        let c_path = CString::new(path_text(path)?).map_err(|_| RkError::new("path contains NUL"))?;
        // SAFETY: statvfs writes into the zeroed struct we own; `c_path` is NUL-terminated.
        let stats = unsafe {
            let mut stats: libc::statvfs = std::mem::zeroed();
            if libc::statvfs(c_path.as_ptr(), &mut stats) != 0 {
                return Err(RkError::new(format!("statvfs failed: {}", std::io::Error::last_os_error())));
            }
            stats
        };
        let block = stats.f_frsize;
        Ok((u64::from(stats.f_blocks).saturating_mul(block), u64::from(stats.f_bavail).saturating_mul(block)))
    }
}

/// UNVERIFIED: written for Windows, never run on this Mac. VHDX through diskpart.
#[cfg(windows)]
mod platform {
    use super::{path_text, run, RkError, RkResult};
    use std::fs;
    use std::path::{Path, PathBuf};

    /// Written into the volume once it is mounted. A mounted volume has it, an empty mountpoint does not.
    const MARKER: &str = ".rr-lab-volume";

    fn diskpart(image: &Path, verb: &str, script: &str) -> RkResult<()> {
        let script_path: PathBuf = image.with_file_name(format!("diskpart-{verb}.txt"));
        fs::write(&script_path, script).map_err(|error| RkError::new(format!("cannot write diskpart script: {error}")))?;
        let result = run("diskpart", &["/s", path_text(&script_path)?]).map(|_| ());
        let _ = fs::remove_file(&script_path);
        result
    }

    pub fn create(image: &Path, mountpoint: &Path, volume_name: &str, size_mb: u64) -> RkResult<()> {
        let image_text = path_text(image)?;
        let mount_text = path_text(mountpoint)?;
        let script = format!(
            "create vdisk file=\"{image_text}\" maximum={size_mb} type=expandable\n\
             select vdisk file=\"{image_text}\"\n\
             attach vdisk\n\
             create partition primary\n\
             format fs=ntfs quick label={volume_name}\n\
             assign mount=\"{mount_text}\"\n"
        );
        diskpart(image, "create", &script)?;
        fs::write(mountpoint.join(MARKER), b"rr-lab").map_err(|error| RkError::new(format!("cannot mark the volume: {error}")))
    }

    pub fn attach(image: &Path, _mountpoint: &Path) -> RkResult<()> {
        let script = format!("select vdisk file=\"{}\"\nattach vdisk\n", path_text(image)?);
        diskpart(image, "attach", &script)
    }

    pub fn detach(image: &Path, _mountpoint: &Path) -> RkResult<()> {
        let script = format!("select vdisk file=\"{}\"\ndetach vdisk\n", path_text(image)?);
        diskpart(image, "detach", &script)
    }

    /// A mounted volume carries the marker written at creation. An unmounted mountpoint is empty.
    pub fn is_mounted(mountpoint: &Path) -> bool {
        mountpoint.join(MARKER).is_file()
    }

    /// `(total, available)` bytes, read from `fsutil volume diskfree`. UNVERIFIED output parsing.
    pub fn space(path: &Path) -> RkResult<(u64, u64)> {
        let text = run("fsutil", &["volume", "diskfree", path_text(path)?])?;
        let total = number_after(&text, "Total # of bytes");
        let available = number_after(&text, "Total # of free bytes");
        match (total, available) {
            (Some(total), Some(available)) => Ok((total, available)),
            _ => Err(RkError::new("fsutil volume diskfree output was not understood")),
        }
    }

    fn number_after(text: &str, label: &str) -> Option<u64> {
        text.lines().find(|line| line.contains(label)).and_then(|line| line.rsplit(':').next()).and_then(|value| value.trim().replace(',', "").parse().ok())
    }
}
