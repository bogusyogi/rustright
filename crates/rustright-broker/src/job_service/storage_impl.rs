//! Storage maintenance: GC, census, storage-floor admission, sweeps and the periodic tick. A child of `service` so it reaches `Inner`.

use super::*;

impl Inner {
    pub(super) async fn storage_gc(self: &Arc<Self>, dry_run: bool, lead: bool, emit: &Emitter) -> RkResult<()> {
        if !dry_run && !lead {
            return Err(coded("RK_STORAGE_GC_LEAD_ONLY", "storage GC apply is lead-only"));
        }
        let result = self.maintenance_gc(dry_run).await;
        let status = result.get("status").and_then(Value::as_str).map(str::to_owned).unwrap_or_else(|| {
            if result.get("error").is_some() {
                "ERROR".into()
            } else if dry_run {
                "PLANNED".into()
            } else {
                "APPLIED".into()
            }
        });
        // `targetsDryRun` false under holdDeletions means build targets were reclaimed for real (reclaimBuildTargets).
        let targets_dry_run = dry_run;
        Self::emit_value(emit, json!({ "type": "STORAGE_GC", "dryRun": dry_run, "targetsDryRun": targets_dry_run, "status": status, "result": result }));
        Ok(())
    }

    /// Background maintenance GC. Concurrent passes get BUSY.
    pub(super) async fn maintenance_gc(self: &Arc<Self>, dry_run: bool) -> Value {
        // buildRules.holdDeletions holds only what cannot be made again. Three classes of deletion:
        //  - targets (generations, in-target trim): held unless `reclaimBuildTargets` is set (#113), then the generation
        //    pass (superseded, idle, dead, cap and floor) applies;
        //  - regenerable (job temp and output logs, native OpenSSL, the compiler cache's own expiry): time-based and
        //    rebuilt on demand, so a hold does not stop them;
        //  - held (toolchain retention, receipts and runtimes, and anything irreplaceable): planned only. Receipts are
        //    job history, which nothing rebuilds.
        // A requested dry run plans all three.
        let requested_dry_run = dry_run;
        let hold = self.config.build_rules.hold_deletions;
        let targets_dry_run = requested_dry_run;
        let regenerable_dry_run = requested_dry_run;
        let held_dry_run = requested_dry_run || hold;
        // GC retires and deletes generations: it waits until restart recovery has covered every workspace, so a
        // generation an unreaped writer may still use is never deleted.
        if !self.recovery.is_complete() {
            self.tasks.skip("maintenance-gc", "restart-recovery-in-progress".into());
            return json!({ "status": "BUSY", "dryRun": requested_dry_run, "reason": "restart-recovery-in-progress" });
        }
        let Some(_flight) = GcFlight::claim(self) else {
            self.tasks.skip("maintenance-gc", "maintenance-in-flight".into());
            return json!({ "status": "BUSY", "dryRun": requested_dry_run, "reason": "maintenance-in-flight" });
        };
        // GB-72: a requested dry run is an operator's read, not the required pass. The pass is registered from claim to its tail: a pass that
        // dies, hangs or panics never reaches `succeed`, and the clock names the task degraded.
        if !requested_dry_run {
            self.tasks.begin("maintenance-gc", self.now());
        }
        let bounds = &self.config.bounds;
        let external_root = self.config.broker.external_root.path.clone();
        let free_bytes = {
            let probe = self.free_space.clone();
            let root = external_root.clone();
            tokio::task::spawn_blocking(move || probe.available_bytes(&root).ok()).await.ok().flatten()
        };
        let retention = &self.config.retention;
        // Without primary checkout roots every target is tier 0 and `idleDays` would apply to real checkouts, so the
        // primary window stands for all of them.
        let idle_days = if self.config.build_rules.primary_checkout_roots.is_empty() { retention.primary_idle_days } else { retention.idle_days };
        let options = GcOptions {
            cap_bytes: bounds.target_cache_cap_bytes,
            free_bytes,
            free_floor_bytes: bounds.gc_free_floor_bytes,
            // Set from `pressure_armed()` below (armed by default).
            pressure_armed: false,
            stale_ms: DAY_MS.saturating_mul(idle_days),
            primary_stale_ms: Some(DAY_MS.saturating_mul(retention.primary_idle_days)),
            grace_ms: bounds.gc_grace_ms.unwrap_or(30 * 60_000),
            absence_grace_ms: DAY_MS,
            settled_absence_is_dead: true,
            dry_run: targets_dry_run,
            primary_roots: canonical_primary_roots(&self.config.build_rules.primary_checkout_roots),
            // Built on the blocking pool below: resolving the pins reads directories and git configs.
            keep_score: None,
        };
        // Stale units can only be evicted from an idle target through the scheduler's workspace write
        // exclusion, the same one BUILD and WORKSPACE_WRITE jobs hold. `try_acquire` never queues: a busy
        // workspace is left alone and is counted as declined. Eviction never retires or replaces a generation
        // (BROKER-CONTRACT §3, "the build folder never changes"): it removes least-recently-used units no
        // package of the last good build's lockfile owns, inside that app's target, and logs each one.
        //
        // The pass deletes files, which takes minutes on a full data root, so it runs on the
        // blocking pool. On a runtime worker it starved the scheduler: the drain task its own permit releases
        // spawn is parked behind it, and no queued job was admitted until the pass ended.
        let grace_ms = options.grace_ms;
        // ADR-0003: with `bounds.incrementalTrim` set, the same blocking task trims superseded rustc incremental
        // sessions inside live targets before `gc`. `dry-run` (and any pass that only plans deletions) plans and reports.
        let trim_options = match bounds.incremental_trim.unwrap_or_default() {
            rustright_config::IncrementalTrim::Off => None,
            rustright_config::IncrementalTrim::DryRun => Some(rustright_state::TrimOptions { apply: false, persist: !requested_dry_run, cap_bytes: bounds.target_cache_cap_bytes }),
            rustright_config::IncrementalTrim::On => Some(rustright_state::TrimOptions { apply: !targets_dry_run, persist: !requested_dry_run, cap_bytes: bounds.target_cache_cap_bytes }),
        };
        let pass = self.clone();
        let collected = tokio::task::spawn_blocking(move || {
            // One forecast-table scan and one directory read per pin, once per pass.
            let mut options = options;
            // Floor eviction is armed by default; a requested dry run plans with the floor armed (it deletes nothing)
            // and records the marker afterwards.
            options.pressure_armed = requested_dry_run || pass.pressure_armed();
            options.keep_score = Some(rustright_state::KeepScore { pinned_roots: warm_pinned_roots(&pass.warm_repositories(), &options.primary_roots), ..Default::default() });
            let mut evictor = |candidate: &rustright_state::IdleCandidate| -> Option<rustright_state::Evicted> {
                // A dry run's plan changes nothing, so it needs no exclusion.
                if candidate.plan_only {
                    return pass.state.evict_candidate_with_grace(candidate, grace_ms);
                }
                let request =
                    Request::new(format!("gc-evict-{}-{}", candidate.workspace_key, uuid::Uuid::new_v4().simple()), Capability::new(rustright_scheduler::Lane::WorkspaceWrite, Access::Write))
                        .workspace(candidate.workspace_key.clone())
                        .changes_lockfile(true);
                let mut ticket = pass.scheduler.try_acquire(request).ok()?;
                let permit = poll_ready(ticket.permit())?.ok()?;
                let evicted = pass.state.evict_candidate_with_grace(candidate, grace_ms);
                drop(permit);
                evicted
            };
            // Pins left by restart recovery are released only for a writer proven dead. Dry runs change nothing.
            if !options.dry_run {
                if let Err(error) = pass.state.release_verified_pins(&mut proven_dead_writer) {
                    pass.log(json!({ "type": "PIN_RELEASE_FAILED", "error": error.to_string() }));
                }
            }
            // Past the restart-recovery gate above, before `gc`: the trim rolls incomplete journals forward first, then moves
            // sessions into trash under each workspace's Write permit, released before `gc` purges the trash.
            let trim = trim_options.as_ref().map(|trim_options| pass.incremental_trim(trim_options));
            let collected = pass.state.gc(&options, Some(&mut evictor)).map(|mut report| {
                report.trim = trim;
                report
            });
            if trim_options.is_some() {
                if let Err(error) = pass.state.trim_finish() {
                    pass.log(json!({ "type": "TARGET_TRIM_FAILED", "error": error.to_string() }));
                }
            }
            collected
        })
        .await
        .unwrap_or_else(|error| Err(RkError::new(format!("generation GC task failed: {error}"))));
        let result = match collected {
            Ok(report) => {
                let summary = report.summary_json();
                // How each class of deletion ran, so a hold is visible instead of read off a missing line.
                let class_state = |dry: bool, held: bool| -> &'static str {
                    if !dry {
                        "applied"
                    } else if held && !requested_dry_run {
                        "held"
                    } else {
                        "planned"
                    }
                };
                let classes = json!({
                    "targets": class_state(targets_dry_run, hold),
                    "regenerable": class_state(regenerable_dry_run, false),
                    "held": class_state(held_dry_run, hold),
                });
                let skipped_classes: Vec<&str> = ["targets", "regenerable", "held"].into_iter().filter(|name| classes[*name] == "held").collect();
                // Every eviction says what it removed and why, one event per app target.
                for eviction in &report.evicted {
                    self.log_target_eviction(eviction);
                }
                if report.warrants_event() {
                    let evicted: Vec<Value> = report
                        .evicted
                        .iter()
                        .take(50)
                        .map(|e| {
                            json!({
                                "workspaceKey": e.workspace_key, "canonicalRoot": e.canonical_root, "generation": e.generation, "sizeBytes": e.size_bytes, "reason": e.reason,
                                "units": e.units.len(), "protectedUnits": e.protected_units, "failedUnits": e.failed_units,
                            })
                        })
                        .collect();
                    let deleted: Vec<Value> = report.deleted.iter().take(50).map(|d| json!({ "workspaceKey": d.workspace_key, "generation": d.generation, "sizeBytes": d.size_bytes })).collect();
                    self.log(json!({ "type": "GENERATION_GC", "summary": summary, "classes": classes, "skippedClasses": skipped_classes, "evicted": evicted, "deleted": deleted }));
                }
                if requested_dry_run {
                    self.arm_pressure_eviction(&report).await;
                }
                if let Some(unenforceable) = &report.unenforceable {
                    if !targets_dry_run {
                        self.log(json!({
                            "type": "TARGET_CACHE_CAP_UNENFORCEABLE",
                            "capBytes": report.cap_bytes,
                            "targetBytes": report.after_bytes,
                            "overByBytes": unenforceable.over_by_bytes,
                            "idleCandidatesRemaining": unenforceable.idle_candidates_remaining,
                            "reasons": unenforceable.reasons,
                        }));
                    }
                }
                let budget_pressure = report.cap_bytes.is_some_and(|cap| report.before_bytes > cap);
                // The cache's files are listed on the blocking pool with no lock held (the walk of a large cache outlasts any wait the lock
                // may impose). Only the deletions hold the cache lock, and they stop at half the call's wait: job preparation never waits
                // behind a trim past it.
                let listing = match self.cache.call(CACHE_CLOSE_WAIT, None, move |cache| cache.trim_wanted(budget_pressure)).await.ok().flatten() {
                    Some(root) => tokio::task::spawn_blocking(move || rustright_cache::ThinCache::list_cache_files(&root)).await.ok(),
                    None => None,
                };
                let cache = self
                    .cache
                    .call(CACHE_CLOSE_WAIT, None, move |cache| cache.gc(regenerable_dry_run, budget_pressure, std::time::Instant::now() + CACHE_CLOSE_WAIT / 2, listing).ok())
                    .await
                    .ok()
                    .flatten();
                self.drain_cache_events();
                // The native-cache sweep and the temp sweep walk and delete trees: blocking pool, as above.
                if !regenerable_dry_run {
                    let pass = self.clone();
                    let _ = tokio::task::spawn_blocking(move || pass.sweep_native_and_temp()).await;
                }
                if !held_dry_run {
                    let pass = self.clone();
                    let _ = tokio::task::spawn_blocking(move || pass.sweep_receipts_and_runtimes()).await;
                }
                // Registered toolchains nothing pins: removed on apply only from a RustRight-owned store.
                let pass = self.clone();
                let toolchains = tokio::task::spawn_blocking(move || pass.toolchain_retention(held_dry_run)).await.ok();
                // BR16: the creator's cleanup of the broker's own leftovers (sweep holdings, the Dell canary tree), as a
                // regenerable class. The census walks the whole managed root, so it runs only for a requested dry run.
                let (root, now) = (PathBuf::from(&external_root), self.now());
                let leftovers = tokio::task::spawn_blocking(move || {
                    let report = rustright_service::leftovers::clean_leftovers(&root, &[], now, regenerable_dry_run);
                    let census = requested_dry_run.then(|| rustright_service::leftovers::census(&root));
                    (report, census)
                })
                .await
                .ok()
                .map(|(report, census)| {
                    let found: Vec<Value> = report.leftovers.iter().take(50).map(|left| json!({ "path": left.path.to_string_lossy(), "class": left.class, "bytes": left.bytes })).collect();
                    let census = census.map(|census| Self::census_json(&census));
                    json!({ "dryRun": report.dry_run, "found": found, "removed": report.removed, "bytesFreed": report.bytes_freed, "failed": report.failed, "census": census })
                });
                if let Some(leftovers) = leftovers.as_ref().filter(|l| l["removed"].as_u64().unwrap_or(0) > 0 || l["failed"].as_u64().unwrap_or(0) > 0) {
                    self.log(json!({ "type": "LEFTOVERS_REMOVED", "removed": leftovers["removed"], "bytesFreed": leftovers["bytesFreed"], "failed": leftovers["failed"] }));
                }
                json!({
                    "status": if requested_dry_run { "PLANNED" } else { "APPLIED" },
                    "classes": classes,
                    "skippedClasses": skipped_classes,
                    "gc": summary,
                    "cache": cache,
                    "toolchains": toolchains,
                    "leftovers": leftovers,
                })
            }
            Err(error) => {
                self.log(json!({ "type": "GENERATION_GC_FAILED", "error": error.message }));
                json!({ "error": error.message, "code": error.code.map(|c| c.as_str()) })
            }
        };
        // A finished pass restarts the interval clock: the ticker only fills the gap between passes. A requested dry
        // run changed nothing, so it leaves the clock alone.
        if !requested_dry_run {
            self.last_gc_pass_ms.store(self.now(), Ordering::SeqCst);
            if result.get("error").is_some() {
                self.tasks.fail("maintenance-gc", result["error"].as_str().unwrap_or("maintenance pass failed").to_owned());
            } else {
                self.tasks.succeed("maintenance-gc", self.now());
            }
        }
        // `_flight` releases the in-flight claim as this future ends, on every path including a panic (GB-39).
        result
    }

    /// One `TARGET_UNITS_EVICTED` event per hundred units an eviction removed from one app's target: which units, from
    /// which workspace, why (the pass's reason, and why each unit was stale), how many bytes, and what stayed.
    pub(super) fn log_target_eviction(&self, eviction: &rustright_state::Evicted) {
        const UNITS_PER_EVENT: usize = 100;
        let parts = eviction.units.len().div_ceil(UNITS_PER_EVENT).max(1);
        for (part, units) in eviction.units.chunks(UNITS_PER_EVENT).enumerate() {
            let rows: Vec<Value> = units
                .iter()
                .map(|unit| json!({ "profile": unit.profile, "unit": unit.unit, "package": unit.package, "why": unit.why, "bytes": unit.bytes, "lastUsedMs": unit.last_used_ms }))
                .collect();
            self.log(json!({
                "type": "TARGET_UNITS_EVICTED",
                "workspaceKey": eviction.workspace_key,
                "canonicalRoot": eviction.canonical_root,
                "generation": eviction.generation,
                "reason": eviction.reason,
                "sizeBytes": eviction.size_bytes,
                "protectedUnits": eviction.protected_units,
                "failedUnits": eviction.failed_units,
                "part": part + 1,
                "parts": parts,
                "units": rows,
            }));
        }
    }

    /// `<control root>/state/gc-pressure-armed.json`: written by a requested dry run, read by every pass.
    pub(super) fn pressure_marker_path(&self) -> PathBuf {
        let control_root = self.config.broker.control_root.as_ref().unwrap_or(&self.config.broker.external_root.path);
        Path::new(control_root).join("state").join(PRESSURE_MARKER_FILE)
    }

    /// Free-floor eviction is armed by default on every host; the marker only records that an operator dry run ran.
    pub(super) fn pressure_armed(&self) -> bool {
        true
    }

    /// Arms free-floor eviction after a requested dry run completed. The marker is what survives a restart.
    pub(super) async fn arm_pressure_eviction(self: &Arc<Self>, report: &rustright_state::GcReport) {
        let marker = json!({
            "schema": 1,
            "armedAt": iso(self.now()),
            "plannedEvicted": report.planned.evicted.len(),
            "plannedBytes": report.planned.evicted.iter().map(|c| c.size_bytes).sum::<u64>(),
        });
        let path = self.pressure_marker_path();
        let written = tokio::task::spawn_blocking({
            let (path, marker) = (path.clone(), marker.clone());
            move || write_marker(&path, &marker)
        })
        .await
        .unwrap_or_else(|error| Err(std::io::Error::other(error)));
        match written {
            Ok(()) => self.log(json!({ "type": "STORAGE_PRESSURE_ARMED", "marker": path, "plannedEvicted": marker["plannedEvicted"], "plannedBytes": marker["plannedBytes"] })),
            Err(error) => self.log(json!({ "type": "STORAGE_PRESSURE_ARM_FAILED", "marker": path, "error": error.to_string() })),
        }
    }

    /// Pre-admission storage check of a compiling root. A bounded pass runs when the other workspaces' last measured
    /// bytes plus `buildBudget.slack` exceed the target cap, or free space is under `bounds.gcFreeFloorBytes` or
    /// `bounds.freeFloorBytes`; at most one such pass per [`BUDGET_PASS_WINDOW_MS`], however many roots arrive, the result
    /// reused inside the window. The root waits for the pass only when free space is under a floor or cannot be read; when only
    /// the cap is passed, the pass runs beside the job. The root is admitted whatever the pass freed: low storage prunes, it never refuses. The
    /// wait for a pass already running is bounded by `bounds.budgetAdmissionWaitMs`; past it the root proceeds. One
    /// `STORAGE_LOW` event and the job's receipt `storage` carry the numbers. The pass is a detached task, so a cancelled
    /// root stops waiting without cutting it short.
    pub(super) async fn storage_budget_admission(self: &Arc<Self>, job: &Arc<Mutex<Job>>, own_key: Option<&str>, cancel: &mut watch::Receiver<bool>) -> RkResult<()> {
        let cap = self.config.bounds.target_cache_cap_bytes;
        let soft_floor = self.config.bounds.gc_free_floor_bytes.filter(|floor| *floor > 0);
        let hard_floor = self.config.bounds.free_floor_bytes.filter(|floor| *floor > 0);
        if cap.is_none() && soft_floor.is_none() && hard_floor.is_none() {
            return Ok(());
        }
        let slack = self.config.build_budget.map_or(0, |budget| budget.slack);
        let measure = {
            let (inner, own) = (self.clone(), own_key.map(str::to_owned));
            move || {
                let others = inner.state.measured_target_bytes_excluding(own.as_deref()).unwrap_or(0);
                let free = inner.free_space.available_bytes(&inner.config.broker.external_root.path).ok();
                (others, free)
            }
        };
        let triggered =
            |others: u64, free: Option<u64>| cap.is_some_and(|cap| others.saturating_add(slack) > cap) || soft_floor.into_iter().chain(hard_floor).any(|floor| free.is_some_and(|free| free < floor));
        let (others, free_before) = or_cancelled(cancel, measure.clone()).await?;
        if !triggered(others, free_before) {
            return Ok(());
        }
        // B10 (the wait in front of every job): a root waits for a pass only when free space is under a floor, or cannot be read. With the target cap
        // passed and free space above both floors, nothing this job writes can fill the disk, so the pass runs beside the job (one per window,
        // `start_low_storage_pass`) and the job starts now. On the Dell on 30 November every compile job waited 12 to 26 s for a pass that reclaimed
        // 0 bytes, with 596 GB free against a 400 GB floor: the 13 to 35 s between jobs that Adrian's fix list names.
        let under_floor = free_before.is_none_or(|free| soft_floor.into_iter().chain(hard_floor).any(|floor| free < floor));
        if !under_floor {
            if let Some(free) = free_before {
                self.start_low_storage_pass(job, free);
            }
            return Ok(());
        }
        let id = lock(job).id.clone();
        let wait = Duration::from_millis(self.config.bounds.budget_admission_wait_ms.unwrap_or(DEFAULT_BUDGET_ADMISSION_WAIT_MS));
        let wait_deadline = tokio::time::Instant::now() + wait;
        let timed_out = || self.log(json!({ "type": "STORAGE_BUDGET_WAIT_TIMED_OUT", "waitMs": wait.as_millis() as u64, "maintenanceInFlight": self.gc_in_flight.load(Ordering::SeqCst) }));
        // Roots that arrive while a pass runs queue here and take its result, instead of each running another.
        let gate = tokio::select! {
            gate = self.budget_gate.lock() => Some(gate),
            _ = wait_for_cancel(cancel) => return Err(coded(QUEUE_CANCELLED, "queued request cancelled")),
            _ = tokio::time::sleep_until(wait_deadline) => None,
        };
        let Some(_gate) = gate else {
            timed_out();
            let record = self.storage_low_record(free_before, free_before, cap, false);
            self.log_storage_low(&id, "admission", &record);
            lock(&self.storage_low).insert(id, record);
            return Ok(());
        };
        // The numbers are re-read behind the gate: the pass that just ended may have settled this root's trigger.
        let (others, free_before) = or_cancelled(cancel, measure.clone()).await?;
        if !triggered(others, free_before) {
            return Ok(());
        }
        let now = self.now();
        let reused = lock(&self.budget_verdict).clone().filter(|verdict| verdict.covers(now, cap, others));
        if let Some(verdict) = reused {
            lock(&self.storage_low).insert(id, verdict.storage);
            return Ok(());
        }
        if cancel_now_flag(cancel) {
            return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
        }
        lock(job).enter_step("storage-budget-pass", now);
        // A pass already in flight (the one after the last job, the interval's) is waited for, then ours runs: its
        // numbers were taken before this root arrived. GB-39: the whole wait has one deadline (`bounds.budgetAdmissionWaitMs`); a pass that
        // outlasts it keeps running in its own task under its own in-flight claim (no second pass overlaps it), and this root proceeds without it.
        let mut result = Value::Null;
        let mut waited_out = false;
        for _ in 0..BUDGET_PASS_WAIT_POLLS {
            let pass = {
                let inner = self.clone();
                tokio::spawn(async move { inner.maintenance_gc(false).await })
            };
            result = tokio::select! {
                done = pass => done.unwrap_or(Value::Null),
                _ = wait_for_cancel(cancel) => return Err(coded(QUEUE_CANCELLED, "queued request cancelled")),
                _ = tokio::time::sleep_until(wait_deadline) => {
                    waited_out = true;
                    Value::Null
                }
            };
            if waited_out || result.get("reason").and_then(Value::as_str) != Some("maintenance-in-flight") {
                break;
            }
            tokio::select! {
                _ = tokio::time::sleep(BUDGET_PASS_POLL) => {}
                _ = wait_for_cancel(cancel) => return Err(coded(QUEUE_CANCELLED, "queued request cancelled")),
                _ = tokio::time::sleep_until(wait_deadline) => waited_out = true,
            }
            if waited_out {
                break;
            }
        }
        if waited_out {
            timed_out();
        }
        // A pass that never ran (restart recovery is open, or another pass outlasted the wait) decided nothing: the root
        // is admitted all the same, and the next root asks again.
        let pass_ran = !waited_out && result.get("status").and_then(Value::as_str).is_some_and(|status| status != "BUSY");
        let (others, free_after) = or_cancelled(cancel, measure).await?;
        let record = self.storage_low_record(free_before, free_after, cap, pass_ran);
        if pass_ran {
            *lock(&self.budget_verdict) = Some(BudgetVerdict { at_ms: self.now(), others, storage: record.clone() });
        }
        self.log_storage_low(&id, "admission", &record);
        lock(&self.storage_low).insert(id, record);
        Ok(())
    }

    /// The record of a low-storage admission or sample: free space before and after the pass, the floors and cap, what
    /// the pass freed (the free-space difference), and whether `buildRules.holdDeletions` held the deletions back.
    pub(super) fn storage_low_record(&self, free_before: Option<u64>, free_after: Option<u64>, cap: Option<u64>, pass_ran: bool) -> Value {
        json!({
            "freeBeforeBytes": free_before,
            "freeAfterBytes": free_after,
            "floorBytes": self.config.bounds.free_floor_bytes,
            "gcFreeFloorBytes": self.config.bounds.gc_free_floor_bytes,
            "capBytes": cap,
            "reclaimedBytes": free_before.zip(free_after).map(|(before, after)| after.saturating_sub(before)),
            "held": self.config.build_rules.hold_deletions,
            "passRan": pass_ran,
        })
    }

    /// Logs one `STORAGE_LOW` event for `record` (`stage` is `admission` or `running`).
    pub(super) fn log_storage_low(&self, id: &str, stage: &str, record: &Value) {
        let mut event = record.clone();
        event["type"] = json!("STORAGE_LOW");
        event["id"] = json!(id);
        event["stage"] = json!(stage);
        self.log(event);
    }

    /// A running job saw free space under the floor: start one bounded pass, at most one per [`BUDGET_PASS_WINDOW_MS`]
    /// for the whole broker, and log `STORAGE_LOW` when it ends. The job is never cancelled and never waits for it.
    pub(super) fn start_low_storage_pass(self: &Arc<Self>, job: &Arc<Mutex<Job>>, free_before: u64) {
        let now = self.now();
        // `fetch_update` is deprecated in favour of `try_update`, which is newer than this workspace's MSRV (1.85).
        #[allow(deprecated)]
        let due = self.mid_run_pass_ms.fetch_update(Ordering::SeqCst, Ordering::SeqCst, |last| (last == 0 || now.saturating_sub(last) >= BUDGET_PASS_WINDOW_MS).then_some(now));
        if due.is_err() {
            return;
        }
        let (inner, id) = (self.clone(), lock(job).id.clone());
        tokio::spawn(async move {
            let result = inner.maintenance_gc(false).await;
            let pass_ran = result.get("status").and_then(Value::as_str).is_some_and(|status| status != "BUSY");
            let probe = inner.free_space.clone();
            let root = inner.config.broker.external_root.path.clone();
            let free_after = tokio::task::spawn_blocking(move || probe.available_bytes(&root).ok()).await.ok().flatten();
            let record = inner.storage_low_record(Some(free_before), free_after, inner.config.bounds.target_cache_cap_bytes, pass_ran);
            inner.log_storage_low(&id, "running", &record);
        });
    }

    /// The scheduled pass (`bounds.gcIntervalMs`): runs `maintenance_gc(false)` once the interval has passed since any
    /// pass last finished, idle or not. `None` when it is not due, a pass is already in flight, or the broker is stopping.
    pub(super) async fn gc_interval_tick(self: &Arc<Self>) -> Option<Value> {
        if self.stopping.load(Ordering::SeqCst) || self.gc_in_flight.load(Ordering::SeqCst) {
            return None;
        }
        let interval = self.config.bounds.gc_interval_ms.unwrap_or(DEFAULT_GC_INTERVAL_MS);
        if self.now().saturating_sub(self.last_gc_pass_ms.load(Ordering::SeqCst)) < interval {
            return None;
        }
        Some(self.maintenance_gc(false).await)
    }

    /// The census as the wire shows it: every registered class, the unregistered entries and whether that is the whole root (GB-40).
    pub(super) fn census_json(census: &rustright_service::leftovers::Census) -> Value {
        json!({
            "classes": census.classes.iter().map(|c| json!({ "class": c.class, "owner": c.owner, "entries": c.entries, "bytes": c.bytes })).collect::<Vec<_>>(),
            "unregistered": census.unregistered.iter().map(|u| json!({ "path": u.path.to_string_lossy(), "bytes": u.bytes })).collect::<Vec<_>>(),
            "completeness": {
                "complete": census.completeness.complete,
                "reasons": census.completeness.reasons,
                "skipped": census.completeness.skipped.iter().map(|s| json!({ "path": s.path.to_string_lossy(), "reason": s.reason })).collect::<Vec<_>>(),
                "continueAfter": census.completeness.continue_after,
            },
        })
    }

    /// One bounded step of the periodic directory census (GB-40): measures up to `max_entries` top-level entries of the managed root after the
    /// last step's cursor, off the async workers on the bounded pool (cancellable, one step at a time), and when the root has been covered logs
    /// `DIRECTORY_CENSUS` with the merged counts and their completeness. Reads only; deletes nothing. Returns whether a whole pass finished now.
    pub(super) async fn census_step(self: &Arc<Self>, max_entries: usize) -> bool {
        let (cursor, mut partial) = {
            let mut state = lock(&self.census);
            if state.running {
                return false;
            }
            state.running = true;
            (state.cursor.clone(), state.partial.take())
        };
        let root = PathBuf::from(&self.config.broker.external_root.path);
        let after = cursor.clone();
        if cursor.is_none() {
            self.tasks.begin("directory-census", self.now());
        }
        // The closure stops itself 10 s before the pool deadline, so a step that runs long returns its
        // progress (cursor past the last measured entry) instead of being abandoned with it.
        let step = self
            .blocking
            .run(CENSUS_STEP_DEADLINE, move |cancel| {
                let started = std::time::Instant::now();
                rustright_service::leftovers::census_from(&root, after.as_deref(), max_entries, &|| cancel.is_set() || started.elapsed() >= CENSUS_STEP_DEADLINE - Duration::from_secs(10))
            })
            .await;
        let mut finished = false;
        let mut state = lock(&self.census);
        state.running = false;
        match step {
            Ok(step) => {
                // A capped or stopped step is resumable progress, not the end of the pass: the next step continues after `continue_after`
                // (from the first entry when the step was stopped before it measured one).
                let capped = step.completeness.reasons.contains(&"entry-cap") || step.completeness.reasons.contains(&"cancelled");
                // Merge this step into the pass so far.
                let merged = match partial.take() {
                    None => step,
                    Some(mut so_far) => {
                        for (row, add) in so_far.classes.iter_mut().zip(&step.classes) {
                            row.entries += add.entries;
                            row.bytes += add.bytes;
                        }
                        so_far.unregistered.extend(step.unregistered);
                        so_far.completeness.skipped.extend(step.completeness.skipped);
                        for reason in step.completeness.reasons {
                            if !so_far.completeness.reasons.contains(&reason) && reason != "entry-cap" && reason != "cancelled" {
                                so_far.completeness.reasons.push(reason);
                            }
                        }
                        so_far.completeness.continue_after = step.completeness.continue_after;
                        so_far
                    }
                };
                if capped {
                    self.tasks.progress("directory-census", self.now());
                    state.cursor = merged.completeness.continue_after.clone();
                    state.partial = Some(merged);
                } else {
                    let mut whole = merged;
                    whole.completeness.continue_after = None;
                    // The pass ended whole: the cap and the stops of its earlier steps were resumed, so they are not reasons it is incomplete.
                    whole.completeness.reasons.retain(|reason| *reason != "entry-cap" && *reason != "cancelled");
                    whole.completeness.complete = whole.completeness.reasons.is_empty();
                    let event = json!({ "type": "DIRECTORY_CENSUS", "census": Self::census_json(&whole) });
                    state.cursor = None;
                    state.last_finished_ms = Some(self.now());
                    // Only a whole, complete pass is a success; an incomplete one is reported and the task stays unsettled.
                    if whole.completeness.complete {
                        self.tasks.succeed("directory-census", self.now());
                    } else {
                        self.tasks.fail("directory-census", format!("incomplete: {:?}", whole.completeness.reasons));
                    }
                    state.last = Some(event.clone());
                    drop(state);
                    self.log(event);
                    finished = true;
                }
            }
            // The step was stopped or refused: nothing was measured. A deadline stop keeps the cursor (below); any other stop abandons the
            // pass and the next one waits a full GC interval, as after a whole pass.
            Err(stop) => {
                if stop == super::super::blocking::BoundedStop::Deadline {
                    // Keep the cursor and partial pass: resetting them restarted the walk from the first entry
                    // every interval, so a root with one large entry never finished and every tick was a skip.
                    // `cursor.is_some()` makes the next tick due at once, and no skip is recorded.
                    state.cursor = cursor;
                    state.partial = partial;
                    drop(state);
                    self.tasks.progress("directory-census", self.now());
                    self.log(json!({ "type": "DIRECTORY_CENSUS_STEP_STOPPED", "stop": format!("{stop:?}"), "resumed": true }));
                    return false;
                }
                state.cursor = None;
                state.last_finished_ms = Some(self.now());
                drop(partial);
                drop(state);
                self.tasks.skip("directory-census", format!("{stop:?}"));
                self.log(json!({ "type": "DIRECTORY_CENSUS_STEP_STOPPED", "stop": format!("{stop:?}") }));
            }
        }
        finished
    }

    /// One periodic tick. A queued job hears of nothing but queue changes; the heartbeat keeps its wait reported (BR26 `BLOCKED_BY`). The
    /// maintenance pass the interval may start runs in its own task (GB-39), so a stalled pass never suppresses the next heartbeat tick; the
    /// pass's own lifetime holds its in-flight claim, so a second pass cannot start over it.
    pub(super) fn periodic_tick(self: &Arc<Self>) {
        self.tasks.begin("queue-heartbeat", self.now());
        self.scheduler.reemit_queued_heartbeats();
        self.queue_heartbeat_ticks.fetch_add(1, Ordering::SeqCst);
        self.tasks.succeed("queue-heartbeat", self.now());
        let pass = self.clone();
        tokio::spawn(async move { pass.gc_interval_tick().await });
        // A job whose reap is pending is read again on every tick, so a tree the census can now prove gone ends the block without a submission or a
        // restart (rustright#241). A broker that is recovered, or closed for another reason, does nothing here.
        if !self.journal.recovered.load(Ordering::SeqCst) {
            let reaps = self.clone();
            tokio::spawn(async move {
                // What startup recovery left unsettled first (GB-108), then the jobs of this broker (GB-90).
                reaps.retry_startup_recovery().await;
                reaps.resolve_pending_reaps("timer", None).await;
            });
        }
        // GB-40: the directory census runs on its own, a bounded step per tick, once per GC interval after the last whole pass.
        let due = {
            let state = lock(&self.census);
            let interval = self.config.bounds.gc_interval_ms.unwrap_or(DEFAULT_GC_INTERVAL_MS);
            !state.running && (state.cursor.is_some() || state.last_finished_ms.is_none_or(|at| self.now().saturating_sub(at) >= interval))
        };
        if due {
            let census = self.clone();
            tokio::spawn(async move { census.census_step(CENSUS_STEP_ENTRIES).await });
        }
    }

    /// Checks the interval every [`GC_TICK`] of real time. The pass itself is gated on the broker's clock.
    pub(super) fn arm_gc_interval(self: &Arc<Self>) {
        let inner = self.clone();
        tokio::spawn(async move {
            let mut ticker = tokio::time::interval(GC_TICK);
            ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            ticker.tick().await;
            loop {
                ticker.tick().await;
                if inner.stopping.load(Ordering::SeqCst) {
                    return;
                }
                inner.periodic_tick();
            }
        });
    }

    /// The repositories whose primary checkouts keep their warm target: `buildRules.warmRepositories`, else the
    /// scheduler's priority tiers. An explicit empty list pins nothing.
    pub(super) fn warm_repositories(&self) -> Vec<String> {
        match &self.config.build_rules.warm_repositories {
            Some(list) => list.clone(),
            None => self.config.scheduler.priority_tiers.iter().flatten().cloned().collect(),
        }
    }

    /// One in-target incremental trim pass (ADR-0003). Blocking: call it on the blocking pool. Each workspace is moved
    /// only while this pass holds that workspace's scheduler Write permit, taken with `try_acquire` (never queued, and
    /// not the idle evictor's closure): a busy workspace is skipped, counted and retried on the next pass. Logs
    /// `TARGET_TRIMMED` per workspace, `TARGET_TRIM_STARVED` past 24 consecutive busy passes, `TARGET_TRIM_LOCKED_STREAK`
    /// past 24 consecutive passes that left a session with another process and moved nothing (with the last refusal's
    /// error text), `TARGET_TRIM_FAILED`, and `TARGET_TRIM_TOOLCHAIN_UNVERIFIED` (once per workspace and generation) for
    /// a target whose toolchain is outside the verified range, which therefore keeps growing.
    pub(super) fn incremental_trim(&self, options: &rustright_state::TrimOptions) -> rustright_state::TrimReport {
        let mut acquire = |key: &str| -> Option<Box<dyn std::any::Any>> {
            let request = Request::new(format!("gc-trim-{key}-{}", uuid::Uuid::new_v4().simple()), Capability::new(rustright_scheduler::Lane::WorkspaceWrite, Access::Write))
                .workspace(key.to_string())
                .changes_lockfile(true);
            let mut ticket = self.scheduler.try_acquire(request).ok()?;
            let permit = poll_ready(ticket.permit())?.ok()?;
            Some(Box::new((ticket, permit)))
        };
        let report = self.state.trim_pass(options, &mut acquire);
        for workspace in &report.workspaces {
            self.log(json!({
                "type": "TARGET_TRIMMED",
                "workspaceKey": workspace.workspace_key,
                "sessions": workspace.sessions,
                "logicalBytes": workspace.logical_bytes,
                "physicalBytes": workspace.physical_bytes,
                "dryRun": workspace.dry_run,
                "toolchain": workspace.toolchain,
            }));
        }
        for (workspace_key, streak) in &report.starved {
            self.log(json!({ "type": "TARGET_TRIM_STARVED", "workspaceKey": workspace_key, "skippedBusyStreak": streak }));
        }
        for (workspace_key, streak, error) in &report.locked_streak {
            self.log(json!({ "type": "TARGET_TRIM_LOCKED_STREAK", "workspaceKey": workspace_key, "skippedLockedStreak": streak, "error": error }));
        }
        for (workspace_key, generation, release) in &report.toolchain_unverified {
            self.log(json!({ "type": "TARGET_TRIM_TOOLCHAIN_UNVERIFIED", "workspaceKey": workspace_key, "generation": generation, "release": release }));
        }
        if report.failures > 0 {
            self.log(json!({ "type": "TARGET_TRIM_FAILED", "failures": report.failures, "errors": report.errors }));
        }
        report
    }

    /// Plan (and, unless `dry_run`, apply) the toolchain retention pass. Blocking: call it on the blocking pool.
    /// Each removal is logged as `RETENTION_DELETED { path, reason, bytes }`.
    pub(super) fn toolchain_retention(&self, dry_run: bool) -> Value {
        let inputs = super::super::toolchain_prune::ToolchainInputs {
            registered_tools: self.config.tools.iter().map(|tool| PathBuf::from(&tool.path)).collect(),
            default_toolchain: self.config.defaults.toolchain.clone(),
            primary_roots: self.config.build_rules.primary_checkout_roots.iter().map(PathBuf::from).collect(),
            owned_root: PathBuf::from(&self.config.broker.external_root.path),
            trash: self.state.paths().trash,
            prune_enabled: self.config.retention.prune_toolchains,
        };
        let plan = super::super::toolchain_prune::plan(&inputs);
        let mut report = plan.to_json();
        if dry_run {
            return report;
        }
        let applied = super::super::toolchain_prune::apply(&plan, &inputs);
        for entry in &applied.removed {
            self.log(json!({ "type": "RETENTION_DELETED", "path": entry.path.display().to_string(), "reason": "toolchain-unpinned", "bytes": entry.bytes }));
        }
        for (entry, error) in &applied.failed {
            self.log(json!({ "type": "RETENTION_DELETE_FAILED", "path": entry.path.display().to_string(), "reason": "toolchain-unpinned", "error": error }));
        }
        report["removed"] = json!(applied.removed.iter().map(|e| e.path.display().to_string()).collect::<Vec<_>>());
        report["failed"] = json!(applied.failed.iter().map(|(e, error)| json!({ "path": e.path.display().to_string(), "error": error })).collect::<Vec<_>>());
        report
    }

    /// The non-generation part of an applied maintenance pass. Blocking: call it on the blocking pool.
    /// Where root jobs keep their whole output: on the data volume, beside the workspaces. Not under the
    /// control root, which on the Mac is the internal disk: one job may write up to the cap.
    pub(super) fn job_output_dir(&self) -> PathBuf {
        self.state.paths().base.join("logs").join(JOB_OUTPUT_DIR)
    }

    /// Removes job output logs last written more than [`JOB_OUTPUT_KEEP`] ago. Their receipts stay.
    pub(super) fn sweep_job_output_logs(&self) {
        let dir = self.job_output_dir();
        let Ok(entries) = std::fs::read_dir(&dir) else { return };
        let mut removed = 0u64;
        for entry in entries.flatten() {
            let stale = entry
                .metadata()
                .ok()
                .filter(|metadata| metadata.is_file())
                .and_then(|metadata| metadata.modified().ok())
                .and_then(|modified| modified.elapsed().ok())
                .is_some_and(|age| age > JOB_OUTPUT_KEEP);
            if stale && std::fs::remove_file(entry.path()).is_ok() {
                removed += 1;
            }
        }
        if removed > 0 {
            self.log(json!({ "type": "JOB_OUTPUT_SWEEP", "removed": removed }));
        }
    }

    /// Retention for old receipts and unused runtime directories (issue #63). Failures are logged and
    /// never fail the maintenance pass.
    pub(super) fn sweep_receipts_and_runtimes(&self) {
        let now_ms = self.clock.now_ms();
        let retention = &self.config.retention;
        match self.state.expire_receipts(retention.receipt_max_age_ms, usize::try_from(retention.receipt_keep_newest).unwrap_or(usize::MAX), now_ms) {
            Ok(expired) if !expired.is_empty() => {
                self.log(json!({ "type": "RECEIPTS_EXPIRED", "count": expired.len() }));
            }
            Ok(_) => {}
            Err(error) => self.log(json!({ "type": "RECEIPTS_EXPIRE_FAILED", "error": error.message })),
        }
        let Some(control_root) = self.config.broker.control_root.as_deref() else { return };
        let mut policy = rustright_service::retention::RuntimeRetention::new(now_ms);
        // This broker's own runtime directory is an ancestor of its executable; every ancestor is named so
        // that the layout under the runtime directory does not matter.
        if let Ok(exe) = std::env::current_exe() {
            policy.in_use = exe.ancestors().skip(1).map(Path::to_path_buf).collect();
            // The runtime root is the parent of the fixed `runtime` directory this broker runs from. It sits apart
            // from the control root, and nothing in it is ever collected.
            policy.runtime_root = exe.ancestors().find(|dir| dir.file_name().is_some_and(|name| name == "runtime")).and_then(Path::parent).map(Path::to_path_buf);
        }
        let collection = rustright_service::retention::collect_unused_runtimes(Path::new(control_root), &policy);
        if !collection.removed.is_empty() {
            self.log(json!({ "type": "RUNTIMES_COLLECTED", "removed": collection.removed, "kept": collection.kept.len(), "skipped": collection.skipped }));
        }
    }

    pub(super) fn sweep_native_and_temp(&self) {
        self.sweep_job_output_logs();
        // Prebuilt OpenSSL entries are swept, never ones a live generation pins.
        {
            if let Some(native) = &self.native_openssl {
                let pinned = self.state.pinned_native_keys("openssl");
                match native.gc(&pinned, NATIVE_KEEP_UNPINNED) {
                    Ok(gc) if !gc.evicted.is_empty() => self.log(json!({ "type": "NATIVE_OPENSSL_GC", "evicted": gc.evicted, "pinned": gc.pinned })),
                    Ok(_) => {}
                    Err(error) => self.log(json!({ "type": "NATIVE_OPENSSL_GC_FAILED", "error": error.message })),
                }
            }
        }
        // Leaked job temp is swept per entry: anything untouched for the TTL that predates
        // every running job. Job TMPDIR is its own directory, so it is a root of its own;
        // the old location under the short temp root is swept too until it is empty.
        {
            let running_since = self
                .table()
                .jobs
                .values()
                .filter_map(|job| {
                    let job = lock(job);
                    job.is_live().then_some(job.submitted_at)
                })
                .min();
            let mut options = rustright_service::sweep::SweepOptions::new(self.now());
            options.not_after_ms = running_since;
            if let Some(ttl) = self.config.bounds.temp_sweep_older_than_ms {
                options.older_than_ms = ttl;
            }
            let paths = self.state.paths();
            let mut roots = vec![paths.job_temp.clone(), paths.temporary.clone(), paths.temporary.join(rustright_state::JOB_TEMP_DIR)];
            let mut seen = std::collections::HashSet::new();
            roots.retain(|root| seen.insert(root.clone()));
            // `gc_in_flight` is held for the whole pass: a concurrent request sees BUSY, never a half-finished sweep.
            let mut swept = rustright_service::sweep::SweepResult::default();
            for root in &roots {
                swept.merge(rustright_service::sweep::sweep_temporary(root, &options));
            }
            if swept.removed > 0 || swept.skipped > 0 {
                self.log(json!({
                    "type": "TEMP_SWEEP",
                    "removed": swept.removed,
                    "skipped": swept.skipped,
                    "scanned": swept.scanned,
                    "bytesFreed": swept.bytes_freed,
                }));
            }
        }
    }

    /// Parks a root that would build or write a workspace while the internal volume is under its floor. The
    /// root stays QUEUED with blocker `host-internal-disk` and is admitted by itself once space is back: it is
    /// never refused. A cancel leaves the park at once. Roots that only read or answer (control, analysis) are
    /// not held, so `status`, `list` and an installer's health check keep working on a full disk.
    pub(super) async fn wait_for_internal_disk(&self, job: &Arc<Mutex<Job>>, cancel: &mut watch::Receiver<bool>) -> RkResult<()> {
        let Some(floor) = self.internal_disk.clone() else { return Ok(()) };
        let mut announced = false;
        loop {
            let probe = floor.free_bytes.clone();
            let free = tokio::task::spawn_blocking(move || probe()).await.ok().flatten();
            let Some(free) = free.filter(|free| *free < floor.floor_bytes) else {
                let held = lock(job).hold.take().is_some();
                if held {
                    self.log(json!({ "type": "INTERNAL_DISK_RELEASED", "id": lock(job).id.clone(), "freeBytes": free }));
                }
                return Ok(());
            };
            let id = {
                let mut live = lock(job);
                live.enter_step("host-internal-disk", self.now());
                live.hold = Some(json!({ "id": Value::Null, "reason": "host-internal-disk", "freeBytes": free, "floorBytes": floor.floor_bytes }));
                live.id.clone()
            };
            if !announced {
                announced = true;
                self.log(json!({ "type": "INTERNAL_DISK_HOLD", "id": id, "freeBytes": free, "floorBytes": floor.floor_bytes }));
            }
            tokio::select! {
                _ = tokio::time::sleep(floor.recheck) => {}
                _ = wait_for_cancel(cancel) => {
                    lock(job).hold = None;
                    return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
                }
            }
        }
    }
}
