//! The install readback (design D2, BR3's readback rule): what a committed cutover installed, written for the RightKit side to re-pin its trust record
//! from (`<control root>/install-readback.json`, schema `rustright.install-readback.v1`).
//!
//! It records the installed runtime's `brokerDigest` (the value a signed receipt names), the executables' digests, the attestation key's public half
//! (`keyId`, `publicKey`, read from `<control root>/attestation/key.json`; the secret is never read into the record) and the host name as the broker
//! signs it (`gethostname` on Unix, `COMPUTERNAME` on Windows). The gate side compares it with its pin: a digest-only change is an upgrade it re-pins,
//! a key or host change is a deliberate rotation. `attestedProbe` is true only for a record a cutover writes after its fixed-path probe attested the installed runtime; a record read from disk alone carries `false`.
//!
//! After the commit the cutover command adds a `watchdog` object (`registered`, `name`, `executable`, `intervalSecs`): whether the service manager knows
//! the broker watchdog, read back after it was registered (`watchdog::record_in_readback`). The body built here does not carry it, so a cutover that
//! registers no watchdog still verifies against its own record.

use std::path::{Path, PathBuf};

use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};

pub const READBACK_FILE: &str = "install-readback.json";
pub const READBACK_SCHEMA: &str = "rustright.install-readback.v1";

/// What the cutover knows about the runtime it committed.
pub struct Installed<'a> {
    pub version: &'a str,
    /// The runtime identity's `brokerDigest`: what a signed receipt's `/broker/brokerDigest` names (not the runtime directory's `contentDigest`).
    pub broker_digest: &'a str,
    pub content_digest: &'a str,
    pub broker_sha256: &'a str,
    pub client_sha256: &'a str,
    /// The service entry the installed runtime runs under (interface item 22): the one its manifest names. `None` for a manifest that names none.
    pub entry: Option<&'a str>,
    /// True only when the record is written by a cutover whose fixed-path probe attested the installed runtime.
    pub attested_probe: bool,
    pub at_ms: u64,
}

/// The key's public half: `(keyId, publicKey)`, checked against each other. `Ok(None)` when the host has no key.
pub fn public_key(control_root: &Path) -> RkResult<Option<(String, String)>> {
    let path = control_root.join("attestation").join("key.json");
    let text = match std::fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(RkError::new(format!("attestation key {}: {error}", path.display()))),
    };
    let record: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("attestation key {}: {error}", path.display())))?;
    let field = |name: &str| record.get(name).and_then(Value::as_str).map(str::to_owned).ok_or_else(|| RkError::new(format!("attestation key {}: {name} is missing", path.display())));
    let (key_id, public) = (field("keyId")?, field("publicKey")?);
    let bytes = hex::decode(&public).map_err(|_| RkError::new(format!("attestation key {}: publicKey is not hex", path.display())))?;
    if hex::encode(Sha256::digest(&bytes)) != key_id {
        return Err(RkError::new(format!("attestation key {}: keyId does not match publicKey", path.display())));
    }
    Ok(Some((key_id, public)))
}

/// The host name a receipt is signed for: the broker's `host_name` (`gethostname` on Unix, `COMPUTERNAME` on Windows).
pub fn signing_host() -> RkResult<String> {
    #[cfg(windows)]
    {
        std::env::var("COMPUTERNAME").map_err(|_| RkError::new("COMPUTERNAME is not set"))
    }
    #[cfg(not(windows))]
    {
        // hostname(1) prints gethostname(3), the call the broker makes.
        let output = std::process::Command::new("/bin/hostname").output().map_err(|error| RkError::new(format!("cannot run /bin/hostname: {error}")))?;
        let name = String::from_utf8_lossy(&output.stdout).trim().to_owned();
        if !output.status.success() || name.is_empty() {
            return Err(RkError::new("hostname printed no name"));
        }
        Ok(name)
    }
}

/// The readback body.
pub fn readback(installed: &Installed<'_>, key: Option<(String, String)>, host: &str) -> Value {
    let (key_id, public) = key.map_or((Value::Null, Value::Null), |(id, public)| (json!(id), json!(public)));
    json!({
        "schema": READBACK_SCHEMA,
        "atMs": installed.at_ms,
        "version": installed.version,
        "brokerDigest": installed.broker_digest,
        "contentDigest": installed.content_digest,
        "brokerSha256": installed.broker_sha256,
        "clientSha256": installed.client_sha256,
        "entry": installed.entry,
        "keyId": key_id,
        "publicKey": public,
        "host": host,
        "attestedProbe": installed.attested_probe,
    })
}

/// Writes the readback for `host` (the cutover passes [`signing_host`]) beside the key (owner-only, atomically) and returns its path.
pub fn write_readback(control_root: &Path, installed: &Installed<'_>, host: &str) -> RkResult<PathBuf> {
    let body = readback(installed, public_key(control_root)?, host);
    let path = control_root.join(READBACK_FILE);
    let text = format!("{}\n", serde_json::to_string_pretty(&body).map_err(|error| RkError::new(error.to_string()))?);
    rustright_core::fs::atomic_write_private(&path, text.as_bytes()).map_err(|error| RkError::new(format!("cannot write {}: {error}", path.display())))?;
    Ok(path)
}

/// What a cutover meant to install, to be compared with what is on disk (B13, BR3).
pub struct Intended<'a> {
    /// The live runtime directory (`<runtime root>/runtime`).
    pub runtime_dir: &'a Path,
    /// The manifest the staged candidate carries.
    pub manifest: &'a crate::runtime::RuntimeManifest,
    /// The pinned executable digests the cutover was asked to install.
    pub broker_sha256: &'a str,
    pub client_sha256: &'a str,
    /// The pinned watchdog digest, or `None` when the install ships none.
    pub watchdog_sha256: Option<&'a str>,
    /// The planned agent shims: every one is re-read from disk.
    pub shims: &'a crate::shims::ShimSet,
    /// The config the installed broker reads, and the exact bytes it was meant to hold.
    pub config_path: &'a Path,
    pub config_bytes: &'a [u8],
}

/// Re-reads the installed shims, config and runtime identity from disk and compares each with what was intended; any difference is an error that
/// names it (B13: "any difference fails the install"). Returns the runtime manifest as read from disk, which the readback record is built from.
/// Reads only.
pub fn reread_install(intended: &Intended<'_>) -> RkResult<crate::runtime::RuntimeManifest> {
    intended.shims.verify()?;
    let config = std::fs::read(intended.config_path).map_err(|error| RkError::new(format!("install readback: config {} cannot be read back: {error}", intended.config_path.display())))?;
    if config != intended.config_bytes {
        return Err(RkError::new(format!("install readback: config {} on disk differs from the config the install meant to leave", intended.config_path.display())));
    }
    let on_disk = crate::runtime::read_manifest(intended.runtime_dir).map_err(|error| RkError::new(format!("install readback: {}", error.message)))?;
    if on_disk != *intended.manifest {
        return Err(RkError::new(format!(
            "install readback: the runtime manifest in {} differs from the staged candidate's (version {} on disk, {} intended)",
            intended.runtime_dir.display(),
            on_disk.version,
            intended.manifest.version
        )));
    }
    crate::runtime::verify_bundle(intended.runtime_dir, &on_disk).map_err(|error| RkError::new(format!("install readback: {}", error.message)))?;
    let digests_match = |on_disk: &str, intended: &str| on_disk.eq_ignore_ascii_case(intended);
    if !digests_match(&on_disk.broker_binary.sha256, intended.broker_sha256) || !digests_match(&on_disk.client_binary.sha256, intended.client_sha256) {
        return Err(RkError::new("install readback: the installed executables' digests differ from the pinned ones the install was given"));
    }
    let installed_watchdog = on_disk.watchdog_binary.as_ref().map(|descriptor| descriptor.sha256.as_str());
    let watchdog_matches = match (installed_watchdog, intended.watchdog_sha256) {
        (None, None) => true,
        (Some(installed), Some(pinned)) => digests_match(installed, pinned),
        _ => false,
    };
    if !watchdog_matches {
        return Err(RkError::new("install readback: the installed watchdog differs from the pinned one the install was given (or is present without a pin, or pinned and missing)"));
    }
    Ok(on_disk)
}

/// The readback file as it is now, so a failed install can put it back (`None`: there was none).
pub fn capture(control_root: &Path) -> Option<Vec<u8>> {
    std::fs::read(control_root.join(READBACK_FILE)).ok()
}

/// Puts a captured readback back, or removes the one a failed install wrote. Best effort: the failure being reported is the install's.
pub fn restore(control_root: &Path, prior: Option<&[u8]>) {
    let path = control_root.join(READBACK_FILE);
    match prior {
        Some(bytes) => {
            let _ = rustright_core::fs::atomic_write_private(&path, bytes);
        }
        None => {
            let _ = std::fs::remove_file(&path);
        }
    }
}

/// [`write_readback`], then reads the file back from disk and compares it with the record that was meant to be written: a write that did not land, or
/// landed different, is an error (B13), not a note.
pub fn write_and_verify(control_root: &Path, installed: &Installed<'_>, host: &str) -> RkResult<PathBuf> {
    let expected = readback(installed, public_key(control_root)?, host);
    let path = write_readback(control_root, installed, host)?;
    let text = std::fs::read_to_string(&path).map_err(|error| RkError::new(format!("install readback: {} cannot be read back: {error}", path.display())))?;
    let actual: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("install readback: {} is not valid JSON: {error}", path.display())))?;
    if actual != expected {
        return Err(RkError::new(format!("install readback: {} on disk differs from the record the install wrote", path.display())));
    }
    Ok(path)
}
