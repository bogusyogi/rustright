//! Same-volume Trash: volume root lookup, Trash folder creation and moves into it.
//!
//! Renaming into Trash frees no bytes on its own; callers count the moved bytes as
//! pending trash until a separate purge removes them.

use super::{err, inside, io_at, no_symlink_path, unique_suffix, Ctx};
use rustright_core::RkResult;
use serde::Serialize;
use std::fs;
use std::path::{Path, PathBuf};

#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct TrashReceipt {
    pub source: PathBuf,
    pub destination: PathBuf,
    pub action: &'static str,
    pub applied: bool,
}

pub struct TrashOptions<'a> {
    /// When set, the source must resolve to this volume.
    pub volume: Option<&'a Path>,
    pub apply: bool,
    /// The per-user Trash folder name. Required.
    pub uid: Option<u32>,
    /// Volume locator; the default is [`volume_root`].
    pub locate: &'a dyn Fn(&Path) -> RkResult<PathBuf>,
}

/// Volume root: walk up while the device id stays the same.
#[cfg(unix)]
pub fn volume_root(path: &Path) -> RkResult<PathBuf> {
    use std::os::unix::fs::MetadataExt;
    let mut cursor = fs::canonicalize(path).map_err(|e| io_at(path, e))?;
    let dev = fs::metadata(&cursor).map_err(|e| io_at(&cursor, e))?.dev();
    while let Some(parent) = cursor.parent().map(Path::to_path_buf) {
        if parent == cursor {
            break;
        }
        let parent_dev = fs::metadata(&parent).map_err(|e| io_at(&parent, e))?.dev();
        if parent_dev != dev {
            break;
        }
        cursor = parent;
    }
    Ok(cursor)
}

/// `X:\` for a drive-letter path (verbatim prefix already stripped). UNC and device paths have no
/// drive root and yield `None`: Trash is only defined for a local volume.
#[cfg(not(unix))]
pub(crate) fn drive_root(text: &str) -> Option<String> {
    let bytes = text.as_bytes();
    (bytes.len() >= 2 && bytes[0].is_ascii_alphabetic() && bytes[1] == b':').then(|| format!("{}:\\", &text[..1]))
}

/// The same-volume Trash directory on Windows: `<volume>\.Trashes\rightkit`. Nothing empties it
/// automatically, as on macOS; the operator (or a later purge) removes what it holds.
#[cfg(not(unix))]
pub(crate) fn windows_trash_dir(volume: &Path) -> PathBuf {
    volume.join(".Trashes").join("rightkit")
}

#[cfg(not(unix))]
pub fn volume_root(path: &Path) -> RkResult<PathBuf> {
    let canonical = fs::canonicalize(path).map_err(|e| io_at(path, e))?;
    let text = rustright_core::strip_verbatim_prefix(&canonical.to_string_lossy());
    drive_root(&text).map(PathBuf::from).ok_or_else(|| err(format!("volume Trash needs a local drive path: {}", path.display())))
}

#[cfg(unix)]
fn ensure_volume_trash(actual_volume: &Path, uid: u32, device: u64) -> RkResult<PathBuf> {
    use std::os::unix::fs::{DirBuilderExt, MetadataExt, PermissionsExt};
    let root = actual_volume.join(".Trashes");
    let path = root.join(uid.to_string());
    no_symlink_path(&root)?;
    let mut root_created = false;
    match fs::DirBuilder::new().mode(0o1777).create(&root) {
        Ok(()) => root_created = true,
        Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {}
        Err(e) => return Err(io_at(&root, e)),
    }
    if root_created {
        fs::set_permissions(&root, fs::Permissions::from_mode(0o1777)).map_err(|e| io_at(&root, e))?;
    }
    no_symlink_path(&root)?;
    let root_stat = fs::symlink_metadata(&root).map_err(|e| io_at(&root, e))?;
    if !root_stat.is_dir() || root_stat.dev() != device || root_stat.mode() & 0o1000 == 0 {
        return Err(err("volume Trash root must be a same-volume sticky directory"));
    }
    no_symlink_path(&path)?;
    let mut path_created = false;
    match fs::DirBuilder::new().mode(0o700).create(&path) {
        Ok(()) => path_created = true,
        Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {}
        Err(e) => return Err(io_at(&path, e)),
    }
    if path_created {
        fs::set_permissions(&path, fs::Permissions::from_mode(0o700)).map_err(|e| io_at(&path, e))?;
    }
    no_symlink_path(&path)?;
    let path_stat = fs::symlink_metadata(&path).map_err(|e| io_at(&path, e))?;
    if !path_stat.is_dir() || path_stat.dev() != device || path_stat.uid() != uid || path_stat.mode() & 0o777 != 0o700 {
        return Err(err("volume Trash user directory must be current-user private storage"));
    }
    Ok(path)
}

/// Move to volume Trash. Dry run computes the destination without touching
/// the source; apply creates the sticky root and private user folder, then renames.
#[cfg(unix)]
pub fn move_to_volume_trash(ctx: &Ctx, path: &Path, options: &TrashOptions, now: f64) -> RkResult<TrashReceipt> {
    use std::os::unix::fs::MetadataExt;
    let _ = ctx;
    let source = fs::canonicalize(no_symlink_path(path)?).map_err(|e| io_at(path, e))?;
    let stat = fs::symlink_metadata(&source).map_err(|e| io_at(&source, e))?;
    let actual_volume = fs::canonicalize((options.locate)(&source)?).map_err(|e| io_at(&source, e))?;
    if let Some(volume) = options.volume {
        let wanted = fs::canonicalize(volume).map_err(|e| io_at(volume, e))?;
        if wanted != actual_volume {
            return Err(err("trash source is on another volume"));
        }
    }
    let uid = match options.uid {
        Some(uid) => uid,
        None => return Err(err("unsafe volume Trash selection")),
    };
    if source == actual_volume || inside(&source, &actual_volume.join(".Trashes")) {
        return Err(err("unsafe volume Trash selection"));
    }
    let trash = actual_volume.join(".Trashes").join(uid.to_string());
    no_symlink_path(&trash)?;
    let base = source.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
    let destination = trash.join(format!("{base}-{}-{}", now as u64, unique_suffix()));
    if options.apply {
        ensure_volume_trash(&actual_volume, uid, stat.dev())?;
        fs::rename(&source, &destination).map_err(|e| io_at(&source, e))?;
    }
    Ok(TrashReceipt { source, destination, action: "move-to-volume-trash", applied: options.apply })
}

/// Windows `moveToVolumeTrash`: same rules as Unix (the source must resolve to the requested volume,
/// is not the volume root, and is not already in Trash), with `<volume>\.Trashes\rightkit` as the
/// destination. There is no uid, so the per-user folder is fixed. Dry run touches nothing.
#[cfg(not(unix))]
pub fn move_to_volume_trash(ctx: &Ctx, path: &Path, options: &TrashOptions, now: f64) -> RkResult<TrashReceipt> {
    let _ = ctx;
    let display = |p: &Path| PathBuf::from(rustright_core::strip_verbatim_prefix(&p.to_string_lossy()));
    let source = fs::canonicalize(no_symlink_path(path)?).map_err(|e| io_at(path, e))?;
    let actual_volume = fs::canonicalize((options.locate)(&source)?).map_err(|e| io_at(&source, e))?;
    if let Some(volume) = options.volume {
        let wanted = fs::canonicalize(volume).map_err(|e| io_at(volume, e))?;
        if wanted != actual_volume {
            return Err(err("trash source is on another volume"));
        }
    }
    let trash = windows_trash_dir(&actual_volume);
    if source == actual_volume || inside(&source, &actual_volume.join(".Trashes")) {
        return Err(err("unsafe volume Trash selection"));
    }
    no_symlink_path(&trash)?;
    let base = source.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
    let destination = trash.join(format!("{base}-{}-{}", now as u64, unique_suffix()));
    if options.apply {
        fs::create_dir_all(&trash).map_err(|e| io_at(&trash, e))?;
        no_symlink_path(&trash)?;
        fs::rename(&source, &destination).map_err(|e| io_at(&source, e))?;
    }
    Ok(TrashReceipt { source: display(&source), destination: display(&destination), action: "move-to-volume-trash", applied: options.apply })
}
