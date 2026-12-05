//! The name of the broker's build directory inside a RustRight data root (and inside a control root).
//!
//! `docs/contracts/managed-roots.md`: the broker's own data lives in `<data root>/build-control` (targets, compiler cache,
//! `ws`, logs, events, receipts). Before the managed-roots migration (Adrian, 2026-11-04) it was `<root>/rightkit-build-control`.
//! A host that has not migrated keeps working: [`build_leaf`] names the legacy directory while only it exists.

use std::path::{Path, PathBuf};

/// The build directory of the current layout.
pub const BUILD_DIR: &str = "build-control";

/// The build directory of the layout before the managed-roots migration.
pub const LEGACY_BUILD_DIR: &str = "rightkit-build-control";

/// The build directory name that `root` uses: [`BUILD_DIR`] when it exists or when neither exists (a fresh root), else [`LEGACY_BUILD_DIR`]
/// while only that one exists. The migration renames the legacy directory in one step, so a root never holds both.
pub fn build_leaf(root: &Path) -> &'static str {
    if root.join(BUILD_DIR).is_dir() {
        BUILD_DIR
    } else if root.join(LEGACY_BUILD_DIR).is_dir() {
        LEGACY_BUILD_DIR
    } else {
        BUILD_DIR
    }
}

/// `<root>/<build leaf>`, see [`build_leaf`].
pub fn build_dir(root: &Path) -> PathBuf {
    root.join(build_leaf(root))
}
