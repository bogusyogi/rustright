//! The runtime manifest, bundle verification and the content digest.

use super::*;

/// A pinned file inside the bundle: its name relative to the runtime directory,
/// its digest and its size.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BinaryDescriptor {
    pub path: String,
    pub sha256: String,
    pub size_bytes: u64,
}

/// `runtime-manifest.json`. The identity fields are the protocol's [`RuntimeIdentity`];
/// the rest records provenance. Extra fields are ignored by the protocol reader.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct RuntimeManifest {
    pub schema: String,
    pub version: String,
    pub client_digest: String,
    pub broker_digest: String,
    pub source_revision: String,
    /// True only when the checkout had no uncommitted or untracked changes at build time.
    /// Absent in manifests written before provenance was recorded, which reads as not clean.
    #[serde(default)]
    pub source_tree_clean: bool,
    /// Digest of every file in the runtime directory except this manifest (`digest_tree`). The
    /// directory name no longer carries it: the live directory is always `runtime`.
    #[serde(default)]
    pub content_digest: String,
    pub client_binary: BinaryDescriptor,
    pub broker_binary: BinaryDescriptor,
    /// The pinned `rustright-watchdog`. Absent means the runtime ships none (a manifest staged before the watchdog was pinned), and then none is registered.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub watchdog_binary: Option<BinaryDescriptor>,
    /// The service entry the runtime runs under (launchd label, scheduled task name): one of the host's two alternating entries (interface item 22,
    /// `crate::entries`). Absent in a manifest written before the entries alternated, which reads as the first entry. Readers other than the cutover (the
    /// readback, the watchdog, the verify scripts) take the live entry from here.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub live_entry: Option<String>,
}

impl RuntimeManifest {
    /// The protocol identity this manifest declares, validated by the protocol type.
    pub fn identity(&self) -> RkResult<RuntimeIdentity> {
        RuntimeIdentity::new(&self.schema, &self.version, &self.client_digest, &self.broker_digest)
    }
}

/// Reads and parses the manifest of a runtime directory.
pub fn read_manifest(dir: &Path) -> RkResult<RuntimeManifest> {
    let text = fs::read_to_string(dir.join(RUNTIME_MANIFEST_FILE)).map_err(|error| RkError::new(format!("runtime manifest is unreadable: {error}")))?;
    serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("runtime manifest is malformed: {error}")))
}

/// Verifies a runtime directory against an expected manifest: the on-disk manifest must
/// equal it, every binary it names (the watchdog only when the manifest has one) must match its descriptor, and the directory's content
/// digest must match the manifest's `contentDigest`. Node `verifyRuntimeBundle`.
pub fn verify_bundle(dir: &Path, expected: &RuntimeManifest) -> RkResult<()> {
    if read_manifest(dir)? != *expected {
        return Err(RkError::new("runtime manifest mismatch"));
    }
    for descriptor in [Some(&expected.broker_binary), Some(&expected.client_binary), expected.watchdog_binary.as_ref()].into_iter().flatten() {
        let path = dir.join(&descriptor.path);
        let metadata = fs::symlink_metadata(&path).map_err(io_error)?;
        if !metadata.is_file() || metadata.len() != descriptor.size_bytes {
            return Err(RkError::new(format!("runtime binary missing or size mismatch: {}", descriptor.path)));
        }
        if sha256_file(&path).map_err(io_error)? != descriptor.sha256 {
            return Err(RkError::new(format!("runtime binary digest mismatch: {}", descriptor.path)));
        }
    }
    if digest_tree(dir)? != expected.content_digest {
        return Err(RkError::new("runtime content digest mismatch"));
    }
    Ok(())
}

/// SHA-256 over every file in the directory except the manifest, in name order.
/// Each entry contributes `name NUL bytes NUL`. Node `digestTree` with `excludeManifest`.
pub fn digest_tree(dir: &Path) -> RkResult<String> {
    let mut files = Vec::new();
    collect_files(dir, dir, &mut files)?;
    files.retain(|name| name != RUNTIME_MANIFEST_FILE);
    files.sort();
    let mut hasher = Sha256::new();
    for name in files {
        let bytes = fs::read(dir.join(&name)).map_err(io_error)?;
        hasher.update(name.as_bytes());
        hasher.update([0]);
        hasher.update(&bytes);
        hasher.update([0]);
    }
    Ok(hex::encode(hasher.finalize()))
}

/// Every regular file under `dir`, as `/`-separated paths relative to `root`. A flat directory
/// yields plain names, so a bare-binary runtime keeps its digest. Symlinks and special files are refused.
fn collect_files(root: &Path, dir: &Path, out: &mut Vec<String>) -> RkResult<()> {
    for entry in fs::read_dir(dir).map_err(io_error)? {
        let entry = entry.map_err(io_error)?;
        let path = entry.path();
        let kind = fs::symlink_metadata(&path).map_err(io_error)?.file_type();
        if kind.is_dir() {
            collect_files(root, &path, out)?;
        } else if kind.is_file() {
            let relative = path.strip_prefix(root).map_err(|error| RkError::new(error.to_string()))?;
            out.push(relative.components().map(|part| part.as_os_str().to_string_lossy().into_owned()).collect::<Vec<_>>().join("/"));
        } else {
            return Err(RkError::new(format!("runtime content must be regular files: {}", path.display())));
        }
    }
    Ok(())
}
