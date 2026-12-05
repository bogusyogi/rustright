//! Unix broker endpoint preparation and securing. Cargo-config screening is not here: it needs a TOML
//! parser, which is not a workspace dependency (see the ignored test in this file).

use crate::io_error;
use rustright_core::{ErrorCode, RkError, RkResult};
use std::fs;
use std::io;
use std::os::unix::fs::{DirBuilderExt, FileTypeExt, MetadataExt, PermissionsExt};
use std::path::{Component, Path, PathBuf};
use std::time::{Duration, Instant};

/// The lexically normalized paths of a prepared endpoint.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SocketPaths {
    pub root: PathBuf,
    pub endpoint: PathBuf,
    pub parent: PathBuf,
}

/// Effective uid of the current process.
pub fn current_uid() -> u32 {
    // SAFETY: getuid has no preconditions and cannot fail.
    unsafe { libc::getuid() }
}

/// Prepares a private endpoint: the endpoint must be contained in `external_root`,
/// the parent is created `0700` if missing, and every directory from the root down to
/// the parent must be a non-symlink directory owned by `uid` and not group/world writable.
/// The parent must be exactly `0700`.
pub fn prepare_unix_socket_endpoint(endpoint: &Path, external_root: &Path, uid: u32) -> RkResult<SocketPaths> {
    if !endpoint.is_absolute() || !external_root.is_absolute() {
        return Err(RkError::new("absolute Unix socket endpoint & broker externalRoot are required"));
    }
    let paths = contained_path(external_root, endpoint)?;
    fs::DirBuilder::new().recursive(true).mode(0o700).create(&paths.parent).map_err(io_error)?;
    for directory in directory_chain(&paths.root, &paths.parent) {
        let require_private = directory == paths.parent;
        inspect_socket_directory(&directory, uid, require_private)?;
    }
    Ok(paths)
}

/// Locks a newly bound socket down to `0600`, then proves it is still an owned socket.
/// The socket type is checked before `chmod` so a symlink is never followed.
pub fn secure_unix_socket_endpoint(endpoint: &Path, uid: u32) -> RkResult<()> {
    let before = fs::symlink_metadata(endpoint).map_err(io_error)?;
    if !before.file_type().is_socket() {
        return Err(RkError::new("broker endpoint is not a Unix socket after bind"));
    }
    fs::set_permissions(endpoint, fs::Permissions::from_mode(0o600)).map_err(io_error)?;
    let info = fs::symlink_metadata(endpoint).map_err(io_error)?;
    if !info.file_type().is_socket() {
        return Err(RkError::new("broker endpoint is not a Unix socket after bind"));
    }
    if info.uid() != uid {
        return Err(RkError::new("broker endpoint owner does not match current uid after bind"));
    }
    if info.mode() & 0o777 != 0o600 {
        return Err(RkError::new("broker endpoint mode is not 0600 after bind"));
    }
    Ok(())
}

/// Removes only a stale Unix socket owned by `uid`. Missing paths return `Ok(false)`.
/// Any non-socket or foreign-owned entry is refused, never unlinked.
pub fn remove_stale_unix_socket(endpoint: &Path, uid: u32) -> RkResult<bool> {
    let info = match fs::symlink_metadata(endpoint) {
        Ok(info) => info,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(false),
        Err(error) => return Err(io_error(error)),
    };
    if !info.file_type().is_socket() {
        return Err(RkError::new("refusing to remove non-socket broker endpoint"));
    }
    if info.uid() != uid {
        return Err(RkError::new("refusing to remove broker socket owned by another user"));
    }
    fs::remove_file(endpoint).map_err(io_error)?;
    Ok(true)
}

/// How long a start waits for another start that holds the endpoint's directory, and for a live-looking socket to answer a probe.
const CLAIM_WAIT: Duration = Duration::from_secs(10);
const PROBE_WAIT: Duration = Duration::from_secs(2);

/// Exclusive claim on an endpoint's directory for the span of prepare, stale-socket removal and bind (E2E L6-01). It is an `flock` on the
/// directory itself, so two brokers starting together are serialized and a crash leaves nothing behind. Drop it once the new socket is bound.
#[derive(Debug)]
pub struct EndpointClaim {
    _directory: fs::File,
}

/// Prepares the endpoint like [`prepare_unix_socket_endpoint`], then claims it for this process: the one place a socket path is unlinked at start.
/// A socket that answers a connection belongs to a live broker and is refused with `RK_BROKER_ALREADY_RUNNING`, untouched. Only a socket that
/// refuses connections is stale and removed; a non-socket or foreign-owned entry is refused; an unanswering socket (full backlog, hung owner) is
/// treated as live, never taken over.
pub fn claim_unix_socket_endpoint(endpoint: &Path, external_root: &Path, uid: u32) -> RkResult<EndpointClaim> {
    use std::os::fd::AsRawFd;
    let paths = prepare_unix_socket_endpoint(endpoint, external_root, uid)?;
    let directory = fs::File::open(&paths.parent).map_err(io_error)?;
    let deadline = Instant::now() + CLAIM_WAIT;
    loop {
        // SAFETY: flock on a descriptor `directory` owns, with no pointers.
        if unsafe { libc::flock(directory.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } == 0 {
            break;
        }
        let error = io::Error::last_os_error();
        if error.kind() != io::ErrorKind::WouldBlock || Instant::now() >= deadline {
            return Err(RkError::coded(ErrorCode::new("RK_BROKER_ALREADY_RUNNING"), format!("RK_BROKER_ALREADY_RUNNING: another broker is starting on {} ({error})", paths.endpoint.display())));
        }
        std::thread::sleep(Duration::from_millis(25));
    }
    match fs::symlink_metadata(&paths.endpoint) {
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(io_error(error)),
        Ok(info) => {
            if !info.file_type().is_socket() {
                return Err(RkError::new("refusing to remove non-socket broker endpoint"));
            }
            if info.uid() != uid {
                return Err(RkError::new("refusing to remove broker socket owned by another user"));
            }
            match probe_socket(&paths.endpoint) {
                SocketProbe::Refused | SocketProbe::Gone => {
                    remove_stale_unix_socket(&paths.endpoint, uid)?;
                }
                SocketProbe::Live => {
                    return Err(RkError::coded(
                        ErrorCode::new("RK_BROKER_ALREADY_RUNNING"),
                        format!("RK_BROKER_ALREADY_RUNNING: a broker is already listening on {}; this one does not start", paths.endpoint.display()),
                    ));
                }
            }
        }
    }
    Ok(EndpointClaim { _directory: directory })
}

enum SocketProbe {
    Live,
    Refused,
    Gone,
}

/// Connects once, bounded: an accepted (or backlogged, or unanswering) socket is live; `ECONNREFUSED` is a dead listener; `ENOENT` is gone.
fn probe_socket(endpoint: &Path) -> SocketProbe {
    let (sender, receiver) = std::sync::mpsc::channel();
    let target = endpoint.to_path_buf();
    std::thread::spawn(move || {
        let _ = sender.send(std::os::unix::net::UnixStream::connect(&target).map(drop));
    });
    match receiver.recv_timeout(PROBE_WAIT) {
        Ok(Ok(())) => SocketProbe::Live,
        Ok(Err(error)) if error.kind() == io::ErrorKind::ConnectionRefused => SocketProbe::Refused,
        Ok(Err(error)) if error.kind() == io::ErrorKind::NotFound => SocketProbe::Gone,
        Ok(Err(_)) | Err(_) => SocketProbe::Live,
    }
}

fn contained_path(root: &Path, endpoint: &Path) -> RkResult<SocketPaths> {
    let root = lexical_normalize(root);
    let endpoint = lexical_normalize(endpoint);
    let contained_error = || RkError::new("broker Unix socket endpoint must be contained in broker externalRoot");
    let relative = endpoint.strip_prefix(&root).map_err(|_| contained_error())?;
    if relative.as_os_str().is_empty() || relative.components().any(|part| !matches!(part, Component::Normal(_))) {
        return Err(contained_error());
    }
    let parent = endpoint.parent().ok_or_else(contained_error)?.to_path_buf();
    Ok(SocketPaths { root, endpoint, parent })
}

fn lexical_normalize(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

/// Directories from `root` down to `parent`, inclusive, outermost first.
fn directory_chain(root: &Path, parent: &Path) -> Vec<PathBuf> {
    let mut chain = Vec::new();
    let mut current = parent.to_path_buf();
    loop {
        chain.push(current.clone());
        if current == root {
            break;
        }
        match current.parent() {
            Some(next) => current = next.to_path_buf(),
            None => break,
        }
    }
    chain.reverse();
    chain
}

fn inspect_socket_directory(path: &Path, uid: u32, require_private: bool) -> RkResult<()> {
    let info = fs::symlink_metadata(path).map_err(io_error)?;
    if !info.is_dir() || info.file_type().is_symlink() {
        return Err(RkError::new(format!("broker socket directory must be a non-symlink directory: {}", path.display())));
    }
    if info.uid() != uid {
        return Err(RkError::new(format!("broker socket directory owner does not match current uid: {}", path.display())));
    }
    let mode = info.mode() & 0o777;
    if mode & 0o022 != 0 {
        return Err(RkError::new(format!("broker socket directory must not be group/world writable: {}", path.display())));
    }
    if require_private && mode != 0o700 {
        return Err(RkError::new(format!("broker socket parent must have mode 0700: {}", path.display())));
    }
    Ok(())
}
