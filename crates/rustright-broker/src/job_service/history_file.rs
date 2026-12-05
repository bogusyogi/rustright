//! Atomic publication of a persisted history file (observed peaks, duration forecast).
//!
//! A store mutates its in-memory table under its state mutex, then calls [`publish`] with a dedicated publication
//! mutex. The snapshot is serialized inside the publication lock, so the bytes written are never older than the
//! state when the lock was taken and publication order equals revision order. Each write uses its own temporary
//! name in the file's directory, is fsynced before the rename (and the directory after it on unix), and the
//! temporary is removed on any failure.

use std::path::Path;
use std::sync::Mutex;

/// Serializes the current snapshot with `snapshot` and atomically replaces `path` with it (temp file, fsync, rename), all under `lock`.
/// `snapshot` may take the store's state mutex; no caller may hold that mutex when calling `publish`.
pub fn publish(lock: &Mutex<()>, path: &Path, snapshot: impl FnOnce() -> std::io::Result<Vec<u8>>) -> std::io::Result<()> {
    let _publishing = lock.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
    let bytes = snapshot()?;
    let parent = path.parent().unwrap_or_else(|| Path::new("."));
    std::fs::create_dir_all(parent)?;
    rustright_core::fs::atomic_write_private(path, &bytes)
}
