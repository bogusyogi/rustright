//! Isolated lab roots for one parity run. See docs/parity-suite.md, "Lab".
//!
//! Layout on macOS:
//!
//! - `<data volume>/.rustright-lab/<run-id>/` (the run directory) holds
//!   `data/` (the lab's external root), `logs/`, `src/` (clean checkouts) and
//!   `config.json` (the lab broker config).
//! - `<data volume>/scratch/rustright-lab/rr-lab-<short-id>/` is the control
//!   root (short, for the 104-byte Unix socket limit).
//!
//! On Windows the control root is `<data volume>\scratch\rustright-lab\<short-id>`.
//!
//! Removal goes through [`remove_contained`]: a path is removed only when it is
//! a real directory, not a symlink, whose canonical parent is the lab's parent
//! directory and whose name passes the lab's name rule.

use rustright_config::paths::Platform;
use rustright_core::{RkError, RkResult};
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};
use uuid::Uuid;

/// Directory under the data volume that holds every lab run.
pub const LAB_DIR_NAME: &str = ".rustright-lab";
/// Name prefix of macOS control roots under the lab's scratch parent.
pub const MAC_CONTROL_PREFIX: &str = "rr-lab-";
/// Longest run id accepted.
const MAX_RUN_ID_LEN: usize = 64;

/// The host a lab is built on.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Host {
    pub platform: Platform,
    /// Volume holding the lab data root. It must be the live data root's volume,
    /// so clonefile and rename semantics match.
    pub data_volume: PathBuf,
    /// Short control-root parent on the managed data volume, never the system volume.
    pub control_parent: PathBuf,
}

impl Host {
    /// This Mac's lab layout: data and control on `/Volumes/D`.
    pub fn macos() -> Self {
        Self { platform: Platform::Darwin, data_volume: PathBuf::from("/Volumes/D"), control_parent: PathBuf::from("/Volumes/D/scratch/rustright-lab") }
    }

    /// A Windows lab layout. Control and compiler temp stay on the managed volume.
    pub fn windows(data_volume: impl Into<PathBuf>) -> Self {
        let data_volume = data_volume.into();
        let control_parent = data_volume.join("scratch").join("rustright-lab");
        Self { platform: Platform::Windows, data_volume, control_parent }
    }

    /// The layout for the platform this binary runs on. Windows uses `D:\`.
    pub fn current() -> RkResult<Self> {
        if cfg!(target_os = "macos") {
            return Ok(Self::macos());
        }
        if cfg!(windows) {
            return Ok(Self::windows(r"D:\"));
        }
        Err(RkError::new("the parity suite runs on macOS and Windows only"))
    }
}

/// One lab: every path a parity run may write, all outside the live roots.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Lab {
    host: Host,
    run_id: String,
    short_id: String,
    /// The run directory's name: the run id, or the short id on Windows (see [`run_dir_name`]).
    dir_name: String,
    run_dir: PathBuf,
    data_root: PathBuf,
    control_root: PathBuf,
    logs_dir: PathBuf,
    src_dir: PathBuf,
    config_path: PathBuf,
}

impl Lab {
    /// Creates a lab for `run_id`. Fails if the data volume is not mounted, if the
    /// run directory already exists, or if the run id is not a safe path component.
    pub fn create(host: Host, run_id: &str) -> RkResult<Lab> {
        validate_run_id(run_id)?;
        // Never create `/Volumes/D` on the system disk when the volume is missing.
        if !host.data_volume.is_dir() {
            return Err(RkError::new(format!("lab data volume is not mounted: {}", host.data_volume.display())));
        }
        let lab_dir = host.data_volume.join(LAB_DIR_NAME);
        fs::create_dir_all(&lab_dir).map_err(io_context("create lab directory"))?;
        let short_id = Uuid::new_v4().simple().to_string()[..8].to_string();
        let dir_name = run_dir_name(host.platform, run_id, &short_id);
        let run_dir = lab_dir.join(&dir_name);
        // `create_dir`, not `create_dir_all`: a run directory that already exists belongs to someone else.
        fs::create_dir(&run_dir).map_err(io_context("create lab run directory"))?;
        let lab = Lab {
            host: host.clone(),
            run_id: run_id.to_string(),
            short_id: short_id.clone(),
            dir_name,
            data_root: run_dir.join("data"),
            logs_dir: run_dir.join("logs"),
            src_dir: run_dir.join("src"),
            config_path: run_dir.join("config.json"),
            control_root: host.control_parent.join(control_name(host.platform, &short_id)),
            run_dir,
        };
        if let Err(error) = lab.make_roots() {
            // Everything in here was created by this call, so removing it is safe.
            let _ = lab.clone().cleanup();
            return Err(error);
        }
        Ok(lab)
    }

    fn make_roots(&self) -> RkResult<()> {
        fs::create_dir(&self.data_root).map_err(io_context("create lab data root"))?;
        fs::create_dir(&self.logs_dir).map_err(io_context("create lab logs directory"))?;
        fs::create_dir_all(&self.host.control_parent).map_err(io_context("create lab control parent"))?;
        create_private_dir(&self.control_root)
    }

    /// Removes the control root and the run directory. Refuses any path outside
    /// the lab's own parents. Logs are removed too, so copy evidence out first.
    pub fn cleanup(self) -> RkResult<()> {
        let platform = self.host.platform;
        crate::broker::reap_windows_orphans();
        let control = remove_contained(&self.control_root, &self.host.control_parent, |name| control_name_accepted(platform, name));
        let dir_name = self.dir_name.as_str();
        let run = remove_contained(&self.run_dir, &self.host.data_volume.join(LAB_DIR_NAME), |name| name == dir_name);
        control.and(run)
    }

    pub fn host(&self) -> &Host {
        &self.host
    }
    pub fn run_id(&self) -> &str {
        &self.run_id
    }
    /// The 8-hex-digit id that names the control root and the pipe.
    pub fn short_id(&self) -> &str {
        &self.short_id
    }
    pub fn run_dir(&self) -> &Path {
        &self.run_dir
    }
    /// The lab's external root. Never the live data root.
    pub fn data_root(&self) -> &Path {
        &self.data_root
    }
    /// The lab's control root (socket, state file, activation fence).
    pub fn control_root(&self) -> &Path {
        &self.control_root
    }
    pub fn logs_dir(&self) -> &Path {
        &self.logs_dir
    }
    /// Parent of clean checkouts made by [`crate::checkout_app`].
    pub fn src_dir(&self) -> &Path {
        &self.src_dir
    }
    /// Where [`crate::write_lab_config`] writes the lab broker config.
    pub fn config_path(&self) -> &Path {
        &self.config_path
    }
}

/// A lab run id unique across concurrent parity processes: `<prefix>-<ms>-<pid>-<n>`.
/// Millisecond time alone collides when several runs start together.
pub fn unique_run_id(prefix: &str) -> String {
    use rustright_core::{Clock, SystemClock};
    use std::sync::atomic::{AtomicU64, Ordering};
    static NEXT: AtomicU64 = AtomicU64::new(0);
    let n = NEXT.fetch_add(1, Ordering::Relaxed);
    let suffix = format!("-{}-{}-{n}", SystemClock.now_ms(), std::process::id());
    // Long app names would exceed MAX_RUN_ID_LEN; the suffix alone keeps the id unique.
    let keep = MAX_RUN_ID_LEN.saturating_sub(suffix.len()).min(prefix.len());
    format!("{}{suffix}", prefix[..keep].trim_end_matches('-'))
}

/// Rejects run ids that are not a single safe path component.
pub fn validate_run_id(run_id: &str) -> RkResult<()> {
    let valid = !run_id.is_empty() && run_id.len() <= MAX_RUN_ID_LEN && !run_id.starts_with('-') && run_id.bytes().all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'_');
    if valid {
        Ok(())
    } else {
        Err(RkError::new(format!("invalid lab run id: {run_id:?}")))
    }
}

/// Writes `bytes` to `path` through a sibling temporary file and a rename, so
/// readers never see a partial file.
pub fn write_atomic(path: &Path, bytes: &[u8]) -> RkResult<()> {
    rustright_core::fs::atomic_write_private(path, bytes).map_err(|error| RkError::new(format!("cannot write {}: {error}", path.display())))
}

fn io_context(context: &'static str) -> impl Fn(io::Error) -> RkError {
    move |error| RkError::new(format!("{context}: {error}"))
}

/// The lab run directory's name. On Windows it is the short id: the run id (up to
/// [`MAX_RUN_ID_LEN`] bytes) plus the broker's own `data/build-control/...`
/// layout pushed registry sources past the 260-byte `MAX_PATH`, and MSVC's `cl.exe`
/// cannot open such files (aws-lc-sys has files 237 bytes below the live data root).
/// Elsewhere the run id stays, so a lab directory names its run.
fn run_dir_name(platform: Platform, run_id: &str, short_id: &str) -> String {
    match platform {
        Platform::Windows => short_id.to_string(),
        _ => run_id.to_string(),
    }
}

fn control_name(platform: Platform, short_id: &str) -> String {
    match platform {
        Platform::Darwin => format!("{MAC_CONTROL_PREFIX}{short_id}"),
        _ => short_id.to_string(),
    }
}

fn control_name_accepted(platform: Platform, name: &str) -> bool {
    match platform {
        Platform::Darwin => name.starts_with(MAC_CONTROL_PREFIX) && name.len() > MAC_CONTROL_PREFIX.len(),
        _ => name.len() == 8 && name.bytes().all(|byte| byte.is_ascii_hexdigit()),
    }
}

#[cfg(unix)]
fn create_private_dir(path: &Path) -> RkResult<()> {
    use std::os::unix::fs::DirBuilderExt;
    fs::DirBuilder::new().mode(0o700).create(path).map_err(io_context("create lab control root"))
}

#[cfg(not(unix))]
fn create_private_dir(path: &Path) -> RkResult<()> {
    fs::create_dir(path).map_err(io_context("create lab control root"))
}

/// Removes `path` recursively, but only if it is a real (non-symlink) entry whose
/// canonical parent is `parent` and whose name passes `accept_name`.
///
/// A missing path is not an error. Any other mismatch is refused, not repaired.
pub fn remove_contained(path: &Path, parent: &Path, accept_name: impl Fn(&str) -> bool) -> RkResult<()> {
    let refuse = |why: &str| RkError::new(format!("refusing to remove {}: {why}", path.display()));
    let metadata = match fs::symlink_metadata(path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(refuse(&format!("cannot inspect it: {error}"))),
    };
    if path.components().any(|part| matches!(part, Component::ParentDir | Component::CurDir)) {
        return Err(refuse("path is not normalized"));
    }
    if path.parent() != Some(parent) {
        return Err(refuse("not a direct child of the lab parent"));
    }
    if !path.file_name().and_then(|name| name.to_str()).is_some_and(&accept_name) {
        return Err(refuse("name is not a lab name"));
    }
    if metadata.file_type().is_symlink() {
        return Err(refuse("it is a symbolic link"));
    }
    let canonical_parent = fs::canonicalize(parent).map_err(|_| refuse("the lab parent cannot be resolved"))?;
    let canonical_path = fs::canonicalize(path).map_err(|error| refuse(&format!("cannot resolve it: {error}")))?;
    if canonical_path.parent() != Some(canonical_parent.as_path()) {
        return Err(refuse("it resolves outside the lab parent"));
    }
    // Windows keeps files locked for a moment after their owner exits (scanners, handle teardown of a
    // just-stopped broker tree), so a removal that fails with a sharing violation is retried briefly.
    let attempts = if cfg!(windows) { 60 } else { 1 };
    let mut last = None;
    for attempt in 0..attempts {
        if attempt > 0 {
            std::thread::sleep(std::time::Duration::from_millis(500));
        }
        let result = if metadata.is_dir() { fs::remove_dir_all(&canonical_path) } else { fs::remove_file(&canonical_path) };
        match result {
            Ok(()) => return Ok(()),
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
            Err(error) => last = Some(error),
        }
    }
    Err(refuse(&format!("removal failed: {}", last.map(|error| error.to_string()).unwrap_or_default())))
}
