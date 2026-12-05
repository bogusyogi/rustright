//! Staging a runtime into `runtime.next` from two verified binaries.

use super::*;

/// Inputs for [`stage_runtime`]. Digests are the expected SHA-256 of each binary, supplied
/// by the operator; staging refuses binaries that do not match them.
#[derive(Debug, Clone, Copy)]
pub struct StageInput<'a> {
    pub runtime_root: &'a Path,
    pub version: &'a str,
    pub source_revision: &'a str,
    pub broker_binary: &'a Path,
    pub broker_sha256: &'a str,
    pub client_binary: &'a Path,
    pub client_sha256: &'a str,
    /// The optional watchdog and its pin: both or neither.
    pub watchdog_binary: Option<&'a Path>,
    pub watchdog_sha256: Option<&'a str>,
    /// Provenance: the source checkout the binaries were built from was clean. Staging refuses otherwise.
    pub source_tree_clean: bool,
    pub platform: Platform,
    /// macOS: a pre-signed `RustRight Broker.app`. When set, `broker_binary` must be its
    /// `Contents/MacOS/rustright-broker`, and the whole bundle is copied into the runtime.
    pub broker_bundle: Option<&'a Path>,
    /// The service entry the staged runtime will run under, recorded in its manifest (`RuntimeManifest::live_entry`). `None` records none.
    pub live_entry: Option<&'a str>,
}

/// A staged (or reused) runtime directory.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StagedRuntime {
    /// `runtime.next` after staging; the fixed `runtime` once the swap has happened.
    pub dir: PathBuf,
    pub manifest: RuntimeManifest,
}

/// RA-20: refuses to touch `runtime.next` while the unreaped fence for this runtime root exists. A candidate whose stop could not be proven may still run
/// from that tree, and staging replaces it in place. The fence is read here, in the one function that writes `runtime.next`, so no caller can skip it. A
/// fence that cannot be read still fences (`read_unreaped_candidate` fails closed), and a failure to read at all refuses too.
fn refuse_if_candidate_unreaped(runtime_root: &Path) -> RkResult<()> {
    let marker = unreaped_marker_path(runtime_root);
    let code = ErrorCode::new(CANDIDATE_UNREAPED_CODE);
    match read_unreaped_candidate(runtime_root) {
        Ok(None) => Ok(()),
        Ok(Some(candidate)) => Err(RkError::coded(
            code,
            format!(
                "{CANDIDATE_UNREAPED_CODE}: {} is fenced as possibly live ({}); it is kept intact and not replaced. Confirm the candidate stopped (probe directory {}), then run clear-unreaped for {}",
                candidate.staged_dir.display(),
                candidate.detail,
                candidate.probe_root.as_ref().map(|root| root.display().to_string()).unwrap_or_else(|| "unknown".to_owned()),
                marker.display()
            ),
        )),
        Err(error) => Err(RkError::coded(
            code,
            format!("{CANDIDATE_UNREAPED_CODE}: cannot read the fence {} ({}); {} is kept intact and not replaced", marker.display(), error.message, runtime_root.join(NEXT_DIR).display()),
        )),
    }
}

fn validate_stage_input(input: &StageInput<'_>) -> RkResult<()> {
    if !is_safe_identifier(input.version) {
        return Err(RkError::new("runtime version must be a safe immutable identifier"));
    }
    validate_commit(input.source_revision)?;
    if input.watchdog_binary.is_some() != input.watchdog_sha256.is_some() {
        return Err(RkError::new("the watchdog binary and its digest pin are given together or not at all"));
    }
    if !input.source_tree_clean {
        return Err(RkError::new("runtime staging refused: the source checkout has uncommitted or untracked changes"));
    }
    Ok(())
}

/// Stages a runtime from two binaries into `<runtime_root>/runtime.next`, replacing any stale candidate there. The standalone `stage` entry: it takes the
/// per-runtime mutation reservation itself (refusing with `RUNTIME_RESERVED` while another live holder has it), so a concurrent stage, probe or clear never
/// overwrites a tree in use. A caller that already holds a reservation calls [`stage_runtime_reserved`] instead (this function would find its own
/// live reservation and refuse). The temporary staging directory is removed on any failure.
pub fn stage_runtime(input: &StageInput<'_>) -> RkResult<StagedRuntime> {
    validate_stage_input(input)?;
    let clock = SystemClock;
    let deadline = RuntimeDeadline::new(clock.now_ms(), DEFAULT_STAGE_TOTAL_MS, DEFAULT_STAGE_PHASE_MS);
    let reservation = RuntimeReservation::acquire(input.runtime_root, input.platform, &clock, deadline, RuntimePhase::Stage)?;
    let staged = stage_runtime_reserved(&reservation, &clock, input);
    let released = reservation.release();
    match (staged, released) {
        (Ok(staged), Ok(())) => Ok(staged),
        (Ok(_), Err(error)) => Err(error),
        (Err(error), _) => Err(error),
    }
}

/// [`stage_runtime`] under a reservation the caller holds. The reservation is re-read before the fence check and again at the last moment before
/// `runtime.next` is replaced.
pub fn stage_runtime_reserved(reservation: &RuntimeReservation, clock: &dyn Clock, input: &StageInput<'_>) -> RkResult<StagedRuntime> {
    validate_stage_input(input)?;
    if reservation.runtime_root() != input.runtime_root {
        return Err(RkError::new("the reservation is for another runtime root"));
    }
    reservation.ensure_current(clock, RuntimePhase::Stage)?;
    refuse_if_candidate_unreaped(input.runtime_root)?;
    fs::create_dir_all(input.runtime_root).map_err(io_error)?;
    let staging = input.runtime_root.join(format!(".runtime-{}.staging", Uuid::new_v4().simple()));
    fs::create_dir(&staging).map_err(io_error)?;
    match stage_into(&staging, input, reservation, clock) {
        Ok(staged) => Ok(staged),
        Err(error) => {
            let _ = fs::remove_dir_all(&staging);
            Err(error)
        }
    }
}

fn stage_into(staging: &Path, input: &StageInput<'_>, reservation: &RuntimeReservation, clock: &dyn Clock) -> RkResult<StagedRuntime> {
    let platform = input.platform;
    let broker_bytes = verified_binary(input.broker_binary, input.broker_sha256, "broker")?;
    let client_bytes = verified_binary(input.client_binary, input.client_sha256, "client")?;
    let client_name = binary_name(CLIENT_STEM, platform);
    let broker_name = match input.broker_bundle {
        Some(bundle) => {
            let executable = check_bundle_layout(bundle)?;
            if input.broker_binary != executable {
                return Err(RkError::new("broker binary must be the bundle's Contents/MacOS/rustright-broker"));
            }
            copy_tree(bundle, &staging.join(BROKER_BUNDLE_DIR))?;
            BROKER_BUNDLE_EXECUTABLE.to_owned()
        }
        None => {
            let name = binary_name(BROKER_STEM, platform);
            write_binary(&staging.join(&name), &broker_bytes)?;
            name
        }
    };
    write_binary(&staging.join(&client_name), &client_bytes)?;
    let watchdog = match (input.watchdog_binary, input.watchdog_sha256) {
        (Some(path), Some(pin)) => {
            let bytes = verified_binary(path, pin, "watchdog")?;
            let name = binary_name(crate::watchdog::WATCHDOG_STEM, platform);
            write_binary(&staging.join(&name), &bytes)?;
            Some(BinaryDescriptor { path: name, sha256: sha256_hex(&bytes), size_bytes: bytes.len() as u64 })
        }
        _ => None,
    };
    let content_digest = digest_tree(staging)?;
    let manifest = RuntimeManifest {
        schema: RUNTIME_MANIFEST_SCHEMA.to_owned(),
        version: input.version.to_owned(),
        client_digest: sha256_hex(&client_bytes),
        broker_digest: sha256_hex(&broker_bytes),
        source_revision: input.source_revision.to_owned(),
        source_tree_clean: input.source_tree_clean,
        content_digest,
        client_binary: BinaryDescriptor { path: client_name, sha256: sha256_hex(&client_bytes), size_bytes: client_bytes.len() as u64 },
        broker_binary: BinaryDescriptor { path: broker_name, sha256: sha256_hex(&broker_bytes), size_bytes: broker_bytes.len() as u64 },
        watchdog_binary: watchdog,
        live_entry: input.live_entry.map(str::to_owned),
    };
    write_manifest(&staging.join(RUNTIME_MANIFEST_FILE), &manifest)?;
    let target = input.runtime_root.join(NEXT_DIR);
    // Read again at the last moment before the delete: the reservation must still be ours and a fence written while this stage was building is honoured.
    reservation.ensure_current(clock, RuntimePhase::Stage)?;
    refuse_if_candidate_unreaped(input.runtime_root)?;
    if target.symlink_metadata().is_ok() {
        // A candidate left by an earlier, unfinished cutover.
        remove_tree_with_retry(&target, platform)?;
    }
    fs::rename(staging, &target).map_err(io_error)?;
    sync_directory(input.runtime_root, platform)?;
    Ok(StagedRuntime { dir: target, manifest })
}

fn verified_binary(path: &Path, expected_sha256: &str, label: &str) -> RkResult<Vec<u8>> {
    if !is_hex_digest(expected_sha256, 64, 64) {
        return Err(RkError::new(format!("{label} binary digest pin is required (64 hex characters)")));
    }
    let metadata = fs::symlink_metadata(path).map_err(io_error)?;
    if !metadata.is_file() {
        return Err(RkError::new(format!("{label} binary must be a regular file: {}", path.display())));
    }
    let bytes = fs::read(path).map_err(io_error)?;
    if sha256_hex(&bytes) != expected_sha256.to_ascii_lowercase() {
        return Err(RkError::new(format!("{label} binary digest mismatch: {}", path.display())));
    }
    Ok(bytes)
}

fn write_binary(path: &Path, bytes: &[u8]) -> RkResult<()> {
    fs::write(path, bytes).map_err(io_error)?;
    set_mode(path, 0o555).map_err(io_error)
}

fn write_manifest(path: &Path, manifest: &RuntimeManifest) -> RkResult<()> {
    let mut bytes = serde_json::to_vec(manifest).map_err(|error| RkError::new(error.to_string()))?;
    bytes.push(b'\n');
    fs::write(path, bytes).map_err(io_error)?;
    set_mode(path, 0o444).map_err(io_error)
}
