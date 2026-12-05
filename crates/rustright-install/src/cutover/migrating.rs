//! The cutover that also migrates the pre-rename layout (issue #91), and its rollback.

use super::*;

/// A cutover that also migrates the pre-rename layout (issue #91; Adrian, 2026-10-17: RustRight is the proper
/// name). The host still runs under the old names: roots, service label or task, endpoint, agent directory.
/// `request` carries the NEW names; `legacy_service` addresses the OLD service definition.
///
/// Order, with the broker drained and the old service stopped before anything moves:
/// 1. Gates, staging and the drain run against the old layout (the old approval, config, plist, socket).
/// 2. The old service stops. Nothing has moved, so a failure here restarts it where it is.
/// 3. Each old root is renamed to its new path on the same volume (atomic, never a copy; a cross-volume move
///    is refused), then a forwarding alias (a junction on Windows, a symlink on macOS) is left at each old path. A
///    failure removes the aliases, undoes the renames and restarts the old service.
/// 4. The rollback snapshot is taken at the new paths, then the config paths are rewritten to the new roots.
/// 5. The usual activation runs under the new names: swap `runtime.next` into `runtime`, write the new plist
///    (or launcher and task) and the shims, start the new service, probe it.
/// 6. On success the old service definition is removed, the aliases are checked, and the fence is released at its
///    new location.
/// 7. On failure the new service stops and its definition goes, the snapshot is restored, the aliases are removed,
///    every rename is reversed and the old service starts again from its own paths.
///
/// A host that is already on the new layout runs the ordinary [`run_cutover`] instead.
pub fn run_migrating_cutover(request: &CutoverRequest, deps: &CutoverDeps<'_>, legacy_service: &dyn Service) -> Result<CutoverReceipt, CutoverError> {
    let Some(plan) = layout::detect(request).map_err(CutoverError::before_stop)? else {
        return run_cutover(request, deps);
    };
    refuse_fenced_staged_runtime(&request.runtime_root)?;
    // The runtime root does not move with the control and data roots, so one reservation covers the whole migrating cutover.
    let reservation = reserve_runtime(request, deps)?;
    if request.config_next.is_some() {
        return Err(CutoverError::before_stop(RkError::new("--config-next is not supported together with the pre-rename layout migration; run the migration first")));
    }
    // The aliases must be trusted (Windows: made by an elevated process), or nothing is touched.
    if let Some(runner) = deps.runner {
        plan.require_alias_trust(request.platform, runner).map_err(CutoverError::before_stop)?;
    }
    require_windows_pipe(request).map_err(CutoverError::before_stop)?;
    let before = plan.legacy_request(request).map_err(CutoverError::before_stop)?;
    // The split migration copies instead of renaming: the entries, their destinations and the absence of links are checked before anything stops.
    if let Some(split) = &plan.split {
        split.preflight().map_err(CutoverError::before_stop)?;
    }
    // The managed-roots migration renames in place: the entries, their destinations, the absence of links and the volumes are checked before anything stops.
    if let Some(managed) = &plan.managed {
        managed.scan().map_err(CutoverError::before_stop)?;
    }
    // The same preflights as the in-place cutover, against the layout the live broker still runs from.
    preflight_cutover(&before, deps, Some(reservation.deadline().absolute_ms)).map_err(CutoverError::before_stop)?;
    if !deps.service.domain_available().map_err(CutoverError::before_stop)? {
        return Err(CutoverError::before_stop(RkError::new(format!(
            "no GUI login session for uid {} (launchctl gui/{} unavailable); log in at the Mac before bootstrap or cutover — the running broker was left untouched",
            request.uid.unwrap_or_default(),
            request.uid.unwrap_or_default()
        ))));
    }
    // The old broker runs from the old runtime root, but the candidate is staged where the new runtime lives: the split migration's new runtime root.
    let split_staging;
    let staging: &CutoverRequest = if plan.split.is_some() {
        split_staging = CutoverRequest { runtime_root: request.runtime_root.clone(), ..before.clone() };
        &split_staging
    } else {
        &before
    };
    let staged = stage_candidate(staging, deps, &reservation, None)?;
    let fence = begin_cutover_drain_bounded(&before.control_root, deps.clock, switch_budget_ms(request.cutover_grace_ms)).map_err(CutoverError::before_stop)?;
    let (result, moved) = run_migrating_fenced(request, deps, LegacyLayout { before: &before, plan: &plan, legacy_service }, &staged, &fence, &reservation);
    // The fence file moved with the control root.
    let fence = if moved { CutoverDrainFence { path: plan.moved_path(&fence.path, &before.control_root, &request.control_root), token: fence.token } } else { fence };
    // GB-113: as in the plain cutover; a failed migration's running broker is the one at the old paths.
    let reopen_at = if result.is_ok() { request } else { &before };
    settle_admission(result, || resume_cutover_admission(reopen_at, deps), || end_cutover_drain(&fence))
}

/// The legacy layout a migrating cutover moves from: the legacy request, the migration plan and the service still running at the old paths.
struct LegacyLayout<'a> {
    before: &'a CutoverRequest,
    plan: &'a MigrationPlan,
    legacy_service: &'a dyn Service,
}

/// Everything after the fence is raised. The flag is true when the roots are left at their new names.
fn run_migrating_fenced(
    request: &CutoverRequest,
    deps: &CutoverDeps<'_>,
    legacy: LegacyLayout<'_>,
    staged: &StagedRuntime,
    fence: &CutoverDrainFence,
    reservation: &RuntimeReservation,
) -> (Result<CutoverReceipt, CutoverError>, bool) {
    let LegacyLayout { before, plan, legacy_service } = legacy;
    let drained = match drain_for_cutover(before, deps) {
        Ok(drained) => drained,
        Err(error) => return (Err(CutoverError::before_stop(error)), false),
    };
    mark_phase(fence, FENCE_PHASE_ACTIVATE);
    let stop = match legacy_service.stop() {
        Ok(stop) if !stop.listener_open => stop,
        Ok(_) => return (Err(CutoverError::before_stop(RkError::new("the old broker listener is still open after service stop"))), false),
        Err(error) => {
            mark_rollback(fence, deps.clock);
            return (Err(restart_legacy(legacy_service, error.message)), false);
        }
    };
    let txn = match plan.apply_renames() {
        Ok(txn) => txn,
        Err(error) => {
            mark_rollback(fence, deps.clock);
            return (Err(restart_legacy(legacy_service, error.message)), false);
        }
    };
    match activate_migrated(request, before, deps, plan, staged, reservation) {
        Ok(Migrated { activation, snapshot, config_keys, readback }) => {
            if let Some(snapshot) = &snapshot {
                let _ = discard_snapshot(snapshot);
            }
            let migration = plan.commit(request, legacy_service, &txn);
            let receipt = CutoverReceipt {
                config_path: request.config_path.clone(),
                control_root: request.control_root.clone(),
                data_root: request.data_root.clone(),
                broker_drain: drained.broker,
                thin_drain: drained.thin,
                drain_path: drained.path,
                stop,
                activation,
                migration: Some(migration),
                config_keys,
                config_change: None,
                readback,
            };
            // The split migration copies, so the fence file stays where it was raised, in the old control root.
            (Ok(receipt), !txn.is_split())
        }
        Err(failure) => {
            // The roots are at their new names here, and the fence file moved with the control root.
            // The split migration's fence file never moved: it is still in the old control root.
            let current = if txn.is_split() {
                CutoverDrainFence { path: fence.path.clone(), token: fence.token.clone() }
            } else {
                CutoverDrainFence { path: plan.moved_path(&fence.path, &before.control_root, &request.control_root), token: fence.token.clone() }
            };
            rollback_migration(request, deps, legacy_service, &txn, *failure, &current)
        }
    }
}

/// A failure after the roots moved, with what the rollback needs.
struct MigratedFailure {
    message: String,
    commit_uncertain: bool,
    /// The activation already swapped the prior runtime back and restored the snapshot.
    runtime_restored: bool,
    snapshot: Option<RollbackSnapshot>,
    /// The config's bytes as they were right after the move, before the path rewrite.
    original_config: Option<Vec<u8>>,
    /// The `CONFIG_KEYS_MIGRATED` line this migration wrote, with the log's path once the renames are undone: the rollback
    /// writes the matching `CONFIG_KEYS_RESTORED` line.
    restored_event: Option<(ConfigSwap, PathBuf)>,
    /// The post-swap health probe's candidate could not be proven stopped (RA-20): nothing is rolled back or deleted while it may run.
    unreaped: Option<UnreapedHealth>,
    /// The typed runtime outcome of the failed activation: the actual candidate path, the proof and the fence.
    runtime: Option<RuntimeOutcome>,
}

/// Where a log file under the new roots lives once `--migrate-roots` is undone: the same place under the old root.
fn path_under_old_roots(path: &Path, request: &CutoverRequest, before: &CutoverRequest) -> PathBuf {
    if path.starts_with(&request.control_root) {
        layout::rebase(path, &request.control_root, &before.control_root)
    } else {
        layout::rebase(path, &request.data_root, &before.data_root)
    }
}

/// What a migrating activation that committed hands back to its receipt.
struct Migrated {
    activation: ActivationReceipt,
    snapshot: Option<RollbackSnapshot>,
    config_keys: Vec<KeyChange>,
    readback: Option<PathBuf>,
}

/// Steps 4 and 5 of [`run_migrating_cutover`], at the new paths.
fn activate_migrated(
    request: &CutoverRequest,
    before: &CutoverRequest,
    deps: &CutoverDeps<'_>,
    plan: &MigrationPlan,
    staged: &StagedRuntime,
    reservation: &RuntimeReservation,
) -> Result<Migrated, Box<MigratedFailure>> {
    let early = |message: String| {
        Box::new(MigratedFailure { message, commit_uncertain: false, runtime_restored: false, snapshot: None, original_config: None, restored_event: None, unreaped: None, runtime: None })
    };
    let original = std::fs::read(&request.config_path).map_err(|error| early(format!("cannot read the moved config {}: {error}", request.config_path.display())))?;
    let failed = |message: String, snapshot: Option<RollbackSnapshot>| {
        Box::new(MigratedFailure { message, commit_uncertain: false, runtime_restored: false, snapshot, original_config: Some(original.clone()), restored_event: None, unreaped: None, runtime: None })
    };
    let shims = shim_plan(request).map_err(|error| failed(error.message, None))?;
    let mut captured = definition_files(request);
    captured.extend(shims.touched_files());
    let snapshot =
        snapshot_selection_split(&request.runtime_root, Some(&request.control_root), &request.config_path, None, &captured, request.platform).map_err(|error| failed(error.message, None))?;

    let text = String::from_utf8_lossy(&original).into_owned();
    let value: Value = serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| failed(format!("the moved config is not valid JSON: {error}"), snapshot.clone()))?;
    let rewritten = plan.rewrite_config(&value, request);
    let mut rewritten_bytes = serde_json::to_vec_pretty(&rewritten).map_err(|error| failed(error.to_string(), snapshot.clone()))?;
    rewritten_bytes.push(b'\n');
    // BR3: the removed and renamed keys are migrated in the bytes the new broker reads, and only those bytes are validated.
    let (bytes, config_keys) = migrate_key_bytes(&rewritten_bytes).map_err(|error| failed(error.message, snapshot.clone()))?;
    for change in &config_keys {
        say(&format!("config key: {}", change.describe()));
    }
    let migrated: Value = serde_json::from_slice(&bytes).map_err(|error| failed(format!("the rewritten config is not valid JSON: {error}"), snapshot.clone()))?;
    let new_config = rustright_config::validate_broker_config(&migrated).map_err(|error| failed(format!("the rewritten config is invalid: {}", error.message), snapshot.clone()))?;
    if normalize(Path::new(&new_config.broker.external_root.path)) != normalize(&request.data_root) {
        return Err(failed("the rewritten config's broker.externalRoot.path differs from --external-root".to_owned(), snapshot));
    }
    crate::fsutil::write_atomic(&request.config_path, &bytes, 0o600, request.platform).map_err(|error| failed(error.message, snapshot.clone()))?;
    // BR3: each key removed or moved is one `CONFIG_KEYS_MIGRATED` event line in the broker's log, written now, while the
    // old broker is stopped and the new one not yet started. A failure to write it rolls the migration back.
    let swap = (!config_keys.is_empty()).then(|| ConfigSwap {
        receipt_id: random_token(),
        changes: config_keys.clone(),
        from: snapshot.as_ref().map(|snapshot| snapshot.prior().to_owned()),
        to: request.version.clone(),
        event_log: event_log_path(&new_config),
        path: Some("migrate-roots"),
    });
    log_config_event("CONFIG_KEYS_MIGRATED", swap.as_ref()).map_err(|error| failed(error.message, snapshot.clone()))?;
    let readback_root = history_control_root(&new_config);

    // The new plist keeps the operator's PATH from the old one.
    let mut post = request.clone();
    post.plist_contents = before.plist_contents.clone();
    let post_deps = CutoverDeps { service: deps.service, broker: deps.broker, clock: deps.clock, sleep_ms: deps.sleep_ms, health: deps.health, config: new_config, runner: deps.runner };
    let rewrite = || write_definition_and_shims(&post);
    // The split migration keeps the task's name, so the task is registered again from the new definition: an existing task would otherwise be re-enabled as it is.
    let migrating = MigratingService { inner: deps.service, reregister: plan.keeps_service_name() };
    // B13, BR3 (#209 item 1): the same install readback as the in-place path, taken before the commit.
    let readback = InstallReadback {
        request,
        shims: &shims,
        config_bytes: &bytes,
        manifest: &staged.manifest,
        control_root: readback_root,
        clock: deps.clock,
        prior: std::cell::RefCell::new(None),
        written: std::cell::RefCell::new(None),
    };
    // As in `run.rs`: `after_probe` runs only after the fixed-path probe attested the candidate.
    let verify = || readback.verify_and_write(true);
    let hooked = HookedService { inner: &migrating, before_install: &rewrite, after_probe: Some(&verify) };
    let staged_now = StagedRuntime { dir: request.runtime_root.join(NEXT_DIR), manifest: staged.manifest.clone() };
    let guard = ActivationGuard { reservation, clock: deps.clock, prior_config: None };
    let activation_request = ActivationRequest {
        control_root: &request.control_root,
        runtime_root: &request.runtime_root,
        fence_path: Path::new(post_deps.config.broker.activation_fence_path.as_deref().unwrap_or_default()),
        config_path: &request.config_path,
        version: &request.version,
        source_revision: &request.source_revision,
        broker_binary: &request.broker_binary,
        broker_bundle: request.broker_bundle.as_deref(),
        broker_sha256: &request.broker_sha256,
        client_binary: &request.client_binary,
        client_sha256: &request.client_sha256,
        watchdog_binary: request.watchdog_binary.as_deref(),
        watchdog_sha256: request.watchdog_sha256.as_deref(),
        source_tree_clean: request.provenance.clean,
        platform: request.platform,
        timeout_ms: request.timeout_ms,
        rollback: snapshot.as_ref(),
        staged: Some(&staged_now),
        // The migrating rollback renames the roots back itself; a candidate that may still run keeps the fail-safe there.
        restore_prior_on_unreaped: false,
        // No prior config here: the migration's own rollback restores the moved config bytes (with a readback) after it renames the roots back.
        guard: Some(&guard),
        keep_previous: false,
    };
    let probe = post_swap_probe(request, &post_deps, reservation);
    match activate(&activation_request, &hooked, &probe) {
        Ok(activation) => Ok(Migrated { activation, snapshot, config_keys, readback: readback.path() }),
        Err(error) => {
            if !error.commit_uncertain {
                readback.rollback();
            }
            let restored_event = swap.map(|swap| {
                let old_log = match &plan.managed {
                    Some(managed) => managed.path_before_move(&swap.event_log),
                    None => path_under_old_roots(&swap.event_log, request, before),
                };
                (swap, old_log)
            });
            Err(Box::new(MigratedFailure {
                message: error.message,
                commit_uncertain: error.commit_uncertain,
                runtime_restored: error.runtime_restored,
                snapshot,
                original_config: Some(original.clone()),
                restored_event,
                unreaped: error.unreaped,
                runtime: error.runtime,
            }))
        }
    }
}

/// Step 7: undoes a migrating cutover that failed after the roots moved. Returns the error and whether the
/// roots are left at their new names (only when the rename back itself failed).
fn rollback_migration(
    request: &CutoverRequest,
    deps: &CutoverDeps<'_>,
    legacy_service: &dyn Service,
    txn: &MigrationTxn,
    failure: MigratedFailure,
    fence: &CutoverDrainFence,
) -> (Result<CutoverReceipt, CutoverError>, bool) {
    // A candidate that may still run from the live runtime: the stop, the definition removal, the snapshot restore and the renames below would all
    // move or delete what it runs from. Nothing is touched; the roots stay at their new names and the runtime root is fenced until a reap is proven.
    // The split migration renamed no root, and its fence file is still in the old control root.
    let split = txn.is_split();
    if failure.commit_uncertain {
        return (Err(CutoverError { message: failure.message, broker_restored: Some(false), code: Some("RK_ACTIVATION_COMMIT_UNKNOWN".to_owned()) }), !split);
    }
    if let Some(unreaped) = &failure.unreaped {
        let failed = Failed {
            message: failure.message.clone(),
            commit_uncertain: failure.commit_uncertain,
            runtime_restored: false,
            unreaped: Some(unreaped.clone()),
            kept_at: None,
            runtime: failure.runtime.clone(),
        };
        return (Err(unreaped_failure(&request.runtime_root, &failed)), !split);
    }
    mark_rollback(fence, deps.clock);
    let platform = request.platform;
    let mut notes: Vec<String> = Vec::new();
    if let Err(error) = deps.service.stop() {
        notes.push(format!("stopping the new service: {}", error.message));
    }
    // The split and the managed-roots migrations keep the service's name: the old and new task (or plist) are one name, so the old definition is
    // registered again below instead of the service being deleted.
    let same_service = txn.keeps_service_name();
    if !same_service {
        if let Err(error) = deps.service.remove_definition() {
            notes.push(format!("removing the new service definition: {}", error.message));
        }
    }
    if !failure.runtime_restored {
        if let Some(snapshot) = &failure.snapshot {
            if let Err(error) = restore_selection(snapshot, &request.config_path, platform) {
                notes.push(format!("restoring the snapshot: {}", error.message));
            }
        }
    }
    if let Some(original) = &failure.original_config {
        // The exact moved config bytes, read back: a restore that did not read back the original is reported, never assumed.
        if let Err(error) = restore_prior_config(&request.config_path, Some(original), platform) {
            notes.push(format!("restoring the config bytes: {}", error.message));
        }
    }
    if let Some(snapshot) = &failure.snapshot {
        let _ = discard_snapshot(snapshot);
    }
    let undone = txn.undo();
    // BR3: the rollback puts the removed keys back, and says so with the same receipt id as the migration line. The old
    // broker is still stopped. The log is under the old roots once they are renamed back, else still under the new ones.
    // The split migration's migrated line was in the new log, which the undo removed.
    if let Some((swap, old_log)) = failure.restored_event.as_ref().filter(|_| !split) {
        let log = if undone.is_ok() { old_log } else { &swap.event_log };
        if let Err(error) = append_event(log, &config_event("CONFIG_KEYS_RESTORED", swap)) {
            notes.push(format!("the event log could not record the rollback: {}", error.message));
        }
    }
    let detail = if notes.is_empty() { String::new() } else { format!(" ({})", notes.join("; ")) };
    if let Err(error) = undone {
        let (what, left) = if split { ("removing the copies failed", "the copies stay") } else { ("the rename back failed", "the roots stay at their new names") };
        let message = format!("{}; {what}: {}; {left} and the old service was not restarted{detail}", failure.message, error.message);
        return (Err(CutoverError { message, broker_restored: Some(false), code: None }), !split);
    }
    if same_service {
        // The old launcher, task XML and config were never changed (the split) or are renamed back with their root (the managed-roots migration): the task is
        // registered again from the old definition, then the old broker starts from its own files.
        if let Err(error) = legacy_service.reregister_definition() {
            notes.push(format!("registering the old scheduled task again: {}", error.message));
        }
    }
    let detail = if notes.is_empty() { String::new() } else { format!(" ({})", notes.join("; ")) };
    let error = match legacy_service.start() {
        Ok(()) => CutoverError { message: format!("{}; migration rolled back: the old names are restored{detail}", failure.message), broker_restored: Some(true), code: None },
        Err(error) => {
            CutoverError { message: format!("{}; migration rolled back but the old service did not start: {}{detail}", failure.message, error.message), broker_restored: Some(false), code: None }
        }
    };
    (Err(error), false)
}

/// Starts the old service again after a failure before anything moved.
fn restart_legacy(legacy_service: &dyn Service, message: String) -> CutoverError {
    match legacy_service.start() {
        Ok(()) => CutoverError { message, broker_restored: Some(true), code: None },
        Err(error) => CutoverError { message: format!("{message}; broker restart also failed: {}", error.message), broker_restored: Some(false), code: None },
    }
}

/// The new service during a migrating activation. It is the real service except for `rollback`, which does
/// nothing: a failed activation is undone by [`rollback_migration`] (new service down, definition removed,
/// renames reversed, old service started), never by starting the prior runtime under the new name.
struct MigratingService<'a> {
    inner: &'a dyn Service,
    /// Register the scheduled task again from the definition just written (the split migration, where the old and new task are one name).
    reregister: bool,
}

impl Service for MigratingService<'_> {
    fn domain_available(&self) -> RkResult<bool> {
        self.inner.domain_available()
    }
    fn stop(&self) -> RkResult<StopProof> {
        self.inner.stop()
    }
    fn start(&self) -> RkResult<()> {
        self.inner.start()
    }
    fn install_definition(&self) -> RkResult<()> {
        self.inner.install_definition()?;
        if self.reregister {
            self.inner.reregister_definition()?;
        }
        Ok(())
    }
    fn restart_candidate(&self, candidate: &ActivationCandidate, timeout_ms: u64) -> RkResult<ServiceInstance> {
        self.inner.restart_candidate(candidate, timeout_ms)
    }
    fn probe_candidate(&self, candidate: &ActivationCandidate, restart: &ServiceInstance, timeout_ms: u64) -> RkResult<ServiceInstance> {
        self.inner.probe_candidate(candidate, restart, timeout_ms)
    }
    fn process_state(&self, pid: i64, runtime_dir: &Path) -> RkResult<ProcessState> {
        self.inner.process_state(pid, runtime_dir)
    }
    fn rollback(&self, _prior: Option<&str>, _timeout_ms: u64) -> RkResult<RollbackOutcome> {
        Ok(RollbackOutcome { pid: None, legacy: false, stopped: true })
    }
    fn remove_definition(&self) -> RkResult<()> {
        self.inner.remove_definition()
    }
    fn reregister_definition(&self) -> RkResult<()> {
        self.inner.reregister_definition()
    }
}
