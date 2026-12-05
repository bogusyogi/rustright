//! The config replacement of a cutover (BR3): its event lines, its rollback journal entry and the recovery of an interrupted swap.

use super::*;

/// One config replacement of a cutover (BR3): what its event lines carry and what its rollback restores.
pub(super) struct ConfigSwap {
    /// The receipt id both event lines of this replacement carry.
    pub(super) receipt_id: String,
    /// The keys removed or moved, with their old values.
    pub(super) changes: Vec<KeyChange>,
    /// The prior runtime's name from the snapshot; `None` on a first install.
    pub(super) from: Option<String>,
    /// The version this cutover installs.
    pub(super) to: String,
    /// The broker's `events.ndjson`.
    pub(super) event_log: PathBuf,
    /// Which path wrote the line, `migrate-roots` or `recovery`; absent from the ordinary cutover's lines.
    pub(super) path: Option<&'static str>,
}

/// The broker's own event log: `<control root>/logs/events.ndjson` when the config names a control root, else
/// `<external root>/build-control/logs/events.ndjson` (`rightkit-build-control` on a root that has not migrated). The same path the broker opens
/// (rustright-state `paths()`).
pub fn event_log_path(config: &BrokerConfig) -> PathBuf {
    let logs = match config.broker.control_root.as_deref() {
        Some(control) => PathBuf::from(control).join("logs"),
        None => rustright_core::layout::build_dir(Path::new(&config.broker.external_root.path)).join("logs"),
    };
    logs.join("events.ndjson")
}

/// The event line of one replacement: `removed` and `renamed` with the old values, the old and new runtime, and the receipt id.
pub(super) fn config_event(kind: &str, swap: &ConfigSwap) -> Value {
    let removed: Vec<Value> = swap.changes.iter().filter(|change| change.moved_to.is_none()).map(|change| json!({"key": change.key, "old": change.old_value})).collect();
    let renamed: Vec<Value> = swap.changes.iter().filter_map(|change| change.moved_to.as_ref().map(|to| json!({"from": change.key, "to": to, "old": change.old_value}))).collect();
    let mut event = json!({"type": kind, "removed": removed, "renamed": renamed, "from": swap.from, "to": swap.to, "receiptId": swap.receipt_id});
    if let Some(path) = swap.path {
        event["path"] = Value::String(path.to_owned());
    }
    event
}

/// Appends one event line to the broker's log in one write, ending in a newline. The broker is stopped while this runs.
pub(super) fn append_event(path: &Path, event: &Value) -> RkResult<()> {
    let mut line = serde_json::to_vec(event).map_err(|error| RkError::new(error.to_string()))?;
    line.push(b'\n');
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent).map_err(|error| RkError::new(format!("cannot create {}: {error}", parent.display())))?;
    }
    let mut options = std::fs::OpenOptions::new();
    options.create(true).append(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(0o600);
    }
    let mut file = options.open(path).map_err(|error| RkError::new(format!("cannot open the event log {}: {error}", path.display())))?;
    file.write_all(&line).map_err(|error| RkError::new(format!("cannot write the event log {}: {error}", path.display())))?;
    file.sync_data().map_err(|error| RkError::new(format!("cannot flush the event log {}: {error}", path.display())))
}

/// Appends the `kind` event of `swap`, when there was a replacement.
pub(super) fn log_config_event(kind: &str, swap: Option<&ConfigSwap>) -> RkResult<()> {
    match swap {
        Some(swap) => append_event(&swap.event_log, &config_event(kind, swap)),
        None => Ok(()),
    }
}

/// Copies the byte-exact original config to `<config>.pre-br3` before a first install replaces it, and returns the bytes.
/// The copy is kept afterwards as the rollback copy.
pub(super) fn backup_config(request: &CutoverRequest) -> RkResult<Vec<u8>> {
    let original = std::fs::read(&request.config_path).map_err(|error| RkError::new(format!("cannot read {} before replacing it: {error}", request.config_path.display())))?;
    let mut name = request.config_path.as_os_str().to_owned();
    name.push(".pre-br3");
    write_atomic(&PathBuf::from(name), &original, 0o600, request.platform)?;
    Ok(original)
}

/// The config replacement, in the stop window: saves the ORIGINAL config bytes and the digests of the replacement, with the gate's complete change record,
/// in the rollback journal (durably, before the config is touched), then replaces `config.json` with the replacement bytes by temp file, fsync and
/// rename. Nothing is done when the plan has no bytes (no `--config-next`, and no removed or renamed key). The journal's config bytes now ARE the exact
/// prior bytes the gate read, so every restore path puts them back; a crash between the journal write and the rename leaves the original in place and a
/// journal that restores the same bytes. The live bytes are read again here: if they are no longer the bytes the gate judged (the operator edited the
/// config while the cutover waited for its drain), the replacement is refused and nothing is written, so the rollback never overwrites that edit.
pub(super) fn apply_config_plan(request: &CutoverRequest, snapshot: Option<&mut RollbackSnapshot>, plan: &ConfigPlan, gated: &ConfigChangePlan, swap: Option<&ConfigSwap>) -> RkResult<()> {
    let Some(bytes) = &plan.bytes else { return Ok(()) };
    let now = std::fs::read(&request.config_path).map_err(|error| RkError::new(format!("cannot read {} before replacing it: {error}", request.config_path.display())))?;
    if now != gated.prior_bytes {
        return Err(RkError::new(format!(
            "{} changed after the config change was judged (sha256 {} then, {} now); it was not replaced",
            request.config_path.display(),
            gated.record.prior_sha256,
            sha256_hex(&now)
        )));
    }
    // A first install has no snapshot: its original is the backup copy `backup_config` wrote beside the config.
    if let Some(snapshot) = snapshot {
        // The journal keeps the receipt id, the version, the keys and the complete record, so an interrupted swap's recovery logs the same line.
        let receipt = SwapReceipt {
            receipt_id: swap.map(|swap| swap.receipt_id.clone()).unwrap_or_else(random_token),
            to: request.version.clone(),
            changes: plan.changes.clone(),
            record: Some(gated.record.clone()),
        };
        record_config_swap(snapshot, &gated.prior_bytes, &gated.record.candidate_sha256, receipt, request.platform)?;
    }
    write_atomic(&request.config_path, bytes, 0o600, request.platform)
}

/// Undoes an earlier cutover that replaced the config (`--config-next`) and never reached COMMITTED: it died, or was
/// killed, between the replacement and the commit, leaving the journal (the original config bytes, the digests, the
/// prior runtime and definition files) and usually a `PENDING` activation fence. Runs first in every cutover, under the
/// cutover fence so a live cutover is never raced; touches only a journal that carries a config replacement (bootstrap's
/// journal is left alone). A journal whose fence is `COMMITTED` after the swap was recorded is only discarded: that
/// cutover committed and merely failed to delete its journal. Otherwise the service stops, the journal restores the
/// original config, definition files and prior runtime (as a failed health check does), the stale fence goes, the prior
/// broker starts and the journal is deleted. The cutover then refuses: its inputs were read before the restore, so the
/// operator reruns it.
pub(super) fn recover_interrupted_config_swap(request: &CutoverRequest, deps: &CutoverDeps<'_>, reservation: &RuntimeReservation) -> Result<(), CutoverError> {
    let Some(snapshot) = load_snapshot(&request.runtime_root).map_err(CutoverError::before_stop)? else { return Ok(()) };
    let fence_path = deps.config.broker.activation_fence_path.as_deref().map(PathBuf::from);
    let fence = match fence_path.as_deref() {
        Some(path) => crate::activation::read_fence(path).map_err(CutoverError::before_stop)?,
        None => None,
    };
    if fence.as_ref().is_some_and(|fence| fence.schema != crate::activation::ACTIVATION_FENCE_SCHEMA || !matches!(fence.state.as_str(), "PENDING" | FENCE_COMMITTED)) {
        return Err(CutoverError::before_stop(RkError::new("activation fence is invalid; rollback journal was retained")));
    }
    let committed = match (&snapshot.record.candidate, &fence) {
        (Some(candidate), Some(fence)) if fence.state == FENCE_COMMITTED => {
            let manifest = read_manifest(&request.runtime_root.join(LIVE_DIR)).map_err(CutoverError::before_stop)?;
            if &manifest.content_digest != candidate || manifest.identity().map_err(CutoverError::before_stop)? != fence.runtime {
                return Err(CutoverError::before_stop(RkError::new("committed activation does not match the rollback journal; journal was retained")));
            }
            true
        }
        _ => false,
    };
    let handover_path = rustright_service::cutover::cutover_drain_fence_path(&request.control_root).with_file_name("handover.json");
    let legacy_handover = handover_path.try_exists().map_err(|error| CutoverError::before_stop(RkError::new(format!("cannot inspect legacy ownership {}: {error}", handover_path.display()))))?;
    if !committed && (legacy_handover || fence.as_ref().is_some_and(|fence| fence.handover && fence.state != FENCE_COMMITTED)) {
        return Err(CutoverError {
            message: "an interrupted handover needs successor-aware recovery; the candidate, predecessor & rollback journal were retained".to_owned(),
            broker_restored: Some(false),
            code: Some("RK_HANDOVER_RECOVERY_PENDING".to_owned()),
        });
    }
    let Some(swap) = snapshot.record.config_swap.clone() else { return Ok(()) };
    if Path::new(&snapshot.record.config_path) != request.config_path.as_path() {
        return Ok(());
    }
    // The recovery is a rollback: its fence records the rollback margin as its bound and starts in the rollback phase.
    let drain = begin_cutover_drain_bounded(&request.control_root, deps.clock, CUTOVER_ROLLBACK_MARGIN_MS).map_err(CutoverError::before_stop)?;
    mark_rollback(&drain, deps.clock);
    let outcome = (|| -> Result<bool, CutoverError> {
        if committed {
            say("a committed cutover left its rollback journal: discarded, config untouched");
            discard_snapshot(&snapshot).map_err(CutoverError::before_stop)?;
            return Ok(false);
        }
        say("an earlier cutover replaced the config and never committed: restoring the original config and the prior runtime first");
        let failed =
            |message: String| CutoverError { message: format!("recovery of the interrupted cutover failed: {message}; the rollback journal is kept"), broker_restored: Some(false), code: None };
        deps.service.stop().map_err(|error| failed(error.message))?;
        // The restore moves the candidate out of the fixed path: only under the reservation, and only while it is still ours.
        reservation.enter(deps.clock, RuntimePhase::Restore).map_err(|error| failed(error.message))?;
        restore_selection(&snapshot, &request.config_path, request.platform).map_err(|error| failed(error.message))?;
        let restored_bytes = std::fs::read(&request.config_path).map_err(|error| failed(error.to_string()))?;
        if sha256_hex(&restored_bytes) != swap.original_sha256 {
            return Err(failed("the restored config does not match the saved original".to_owned()));
        }
        // BR3: the restore is one event line too, written while the broker is stopped, with the keys and old values the
        // interrupted swap changed and the receipt id its migration line carried. A journal an earlier build wrote holds
        // neither, so the keys the restored original names are listed under a fresh id.
        let changes = if swap.changes.is_empty() { migrate_key_bytes(&restored_bytes).map(|(_, changes)| changes).unwrap_or_default() } else { swap.changes.clone() };
        let event = ConfigSwap {
            receipt_id: swap.receipt_id.clone().unwrap_or_else(random_token),
            changes,
            from: Some(snapshot.prior().to_owned()),
            to: swap.to.clone().unwrap_or_default(),
            event_log: event_log_path(&deps.config),
            path: Some("recovery"),
        };
        log_config_event("CONFIG_KEYS_RESTORED", Some(&event)).map_err(|error| failed(error.message))?;
        if let Some(path) = &fence_path {
            abandon_pending_fence(path, request.platform).map_err(|error| failed(error.message))?;
        }
        deps.service.start().map_err(|error| failed(format!("the prior broker did not start: {}", error.message)))?;
        discard_snapshot(&snapshot).map_err(|error| failed(error.message))?;
        Ok(true)
    })();
    let released = end_cutover_drain(&drain);
    match (outcome, released) {
        (Ok(true), Ok(())) => Err(CutoverError {
            message: format!(
                "an earlier cutover was interrupted before COMMITTED: the original config (sha256 {}) was restored and the prior broker restarted; rerun the cutover{}",
                swap.original_sha256,
                if request.config_next.is_none() { " (with --config-next if the new broker needs the new config shape)" } else { "" }
            ),
            broker_restored: Some(true),
            code: None,
        }),
        (Ok(false), Ok(())) => Ok(()),
        (Ok(_), Err(error)) => Err(CutoverError::before_stop(error)),
        (Err(error), _) => Err(error),
    }
}
