//! Hashes of a build's final artifacts, recorded as evidence for a build.
//!
//! A final artifact is a binary, library or dynamic library at a profile
//! directory's top level or in a non-pruned subdirectory. Pruned directories are
//! `deps/`, `incremental/`, `.fingerprint/` and `build/`, which hold intermediate
//! and build-script output. Dependency info (`.d`), metadata (`.rmeta`), objects
//! (`.o`) and PDBs are not artifacts. Symlinks are skipped.
//!
//! Executables are recognised by extension (`.exe`) on Windows, and by the
//! executable bit with no extension on Unix. Bundles such as `.dSYM` are not
//! descended into beyond their files' own modes.

use crate::lab::write_atomic;
use rustright_core::{RkError, RkResult};
use sha2::{Digest, Sha256};
use std::collections::BTreeMap;
use std::fs::{self, Metadata};
use std::io::{self, Read};
use std::path::{Component, Path};

/// Directory names never descended into.
const PRUNED_DIRS: [&str; 4] = ["deps", "incremental", ".fingerprint", "build"];
/// Extensions of final library and dynamic library artifacts.
const ARTIFACT_EXTENSIONS: [&str; 7] = ["rlib", "dylib", "so", "a", "dll", "lib", "exe"];

/// Maps each final artifact's path, relative to `profile_dir` with `/` separators,
/// to its lowercase hex SHA-256.
///
/// `profile_dir` is a Cargo profile directory, such as `<target>/release`.
pub fn artifact_manifest(profile_dir: &Path) -> RkResult<BTreeMap<String, String>> {
    let mut manifest = BTreeMap::new();
    walk(profile_dir, profile_dir, &mut manifest)?;
    Ok(manifest)
}

/// Writes `manifest` as pretty JSON to `path`, atomically.
pub fn write_manifest(path: &Path, manifest: &BTreeMap<String, String>) -> RkResult<()> {
    let mut text = serde_json::to_string_pretty(manifest).map_err(|error| RkError::new(format!("cannot encode manifest: {error}")))?;
    text.push('\n');
    write_atomic(path, text.as_bytes())
}

fn walk(root: &Path, dir: &Path, manifest: &mut BTreeMap<String, String>) -> RkResult<()> {
    let entries = fs::read_dir(dir).map_err(|error| RkError::new(format!("cannot read {}: {error}", dir.display())))?;
    for entry in entries {
        let entry = entry.map_err(|error| RkError::new(format!("cannot read {}: {error}", dir.display())))?;
        let path = entry.path();
        let metadata = fs::symlink_metadata(&path).map_err(|error| RkError::new(format!("cannot inspect {}: {error}", path.display())))?;
        if metadata.file_type().is_symlink() {
            continue;
        }
        if metadata.is_dir() {
            let pruned = entry.file_name().to_str().is_some_and(|name| PRUNED_DIRS.contains(&name));
            if pruned {
                continue;
            }
            walk(root, &path, manifest)?;
            continue;
        }
        if metadata.is_file() && is_final_artifact(&path, &metadata) {
            let relative = relative_key(root, &path)?;
            manifest.insert(relative, sha256_file(&path)?);
        }
    }
    Ok(())
}

/// Whether `path` is a final artifact by name and mode.
pub fn is_final_artifact(path: &Path, metadata: &Metadata) -> bool {
    match path.extension().and_then(|extension| extension.to_str()) {
        Some(extension) => ARTIFACT_EXTENSIONS.contains(&extension),
        None => is_executable(metadata),
    }
}

#[cfg(unix)]
fn is_executable(metadata: &Metadata) -> bool {
    use std::os::unix::fs::PermissionsExt;
    metadata.permissions().mode() & 0o111 != 0
}

#[cfg(not(unix))]
fn is_executable(_metadata: &Metadata) -> bool {
    false
}

fn relative_key(root: &Path, path: &Path) -> RkResult<String> {
    let relative = path.strip_prefix(root).map_err(|_| RkError::new(format!("{} is outside {}", path.display(), root.display())))?;
    let parts: Vec<String> = relative
        .components()
        .filter_map(|part| match part {
            Component::Normal(name) => Some(name.to_string_lossy().into_owned()),
            _ => None,
        })
        .collect();
    Ok(parts.join("/"))
}

fn sha256_file(path: &Path) -> RkResult<String> {
    let mut file = fs::File::open(path).map_err(|error| RkError::new(format!("cannot open {}: {error}", path.display())))?;
    let mut hasher = Sha256::new();
    let mut buffer = [0u8; 64 * 1024];
    loop {
        match file.read(&mut buffer) {
            Ok(0) => break,
            Ok(count) => hasher.update(&buffer[..count]),
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) => return Err(RkError::new(format!("cannot read {}: {error}", path.display()))),
        }
    }
    Ok(hex::encode(hasher.finalize()))
}
