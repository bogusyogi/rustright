//! Run: the supervised task, `execute`, `run` and the cache and index steps of a job. A child of `service` so it reaches `Inner`.

use super::*;

pub(super) const OWNER_RECHECK_CONSECUTIVE_FAILURES: u32 = 5;

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum OwnerRecheckDecision {
    Keep { streak: u32, observed: Option<String>, transient: bool },
    Cancel { streak: u32, observed: String },
}

/// Tracks 1 Hz owner-liveness rechecks so only `OWNER_RECHECK_CONSECUTIVE_FAILURES` (5)
/// consecutive verified owner-dead / owner-changed checks cancel a running job. Transient
/// lock-read errors reset the verified streak and never cancel on their own.
#[derive(Debug, Default, Clone, Copy)]
pub(super) struct OwnerRecheckTracker {
    consecutive_verified_failures: u32,
}

impl OwnerRecheckTracker {
    pub(super) fn observe(&mut self, checked: Result<RkResult<()>, String>) -> OwnerRecheckDecision {
        match checked {
            Ok(Ok(())) => {
                self.consecutive_verified_failures = 0;
                OwnerRecheckDecision::Keep { streak: 0, observed: None, transient: false }
            }
            Ok(Err(error)) => {
                let observed = format!("{}{}", error.code.map(|code| format!("{}: ", code.as_str())).unwrap_or_default(), error.message);
                let verified_owner_loss = observed.contains("snapshot lock changed or its owning process exited/reused its PID")
                    || observed.contains("No such file")
                    || observed.contains("cannot find the file")
                    || observed.contains("os error 2");
                if !verified_owner_loss {
                    self.consecutive_verified_failures = 0;
                    return OwnerRecheckDecision::Keep { streak: 0, observed: Some(observed), transient: true };
                }
                self.consecutive_verified_failures = self.consecutive_verified_failures.saturating_add(1);
                if self.consecutive_verified_failures >= OWNER_RECHECK_CONSECUTIVE_FAILURES {
                    OwnerRecheckDecision::Cancel { streak: self.consecutive_verified_failures, observed }
                } else {
                    OwnerRecheckDecision::Keep { streak: self.consecutive_verified_failures, observed: Some(observed), transient: false }
                }
            }
            Err(join_error) => {
                self.consecutive_verified_failures = 0;
                OwnerRecheckDecision::Keep { streak: 0, observed: Some(format!("the owner recheck task failed: {join_error}")), transient: true }
            }
        }
    }
}

impl Inner {
    /// A root's exit does not prove that separately spawned nested jobs have stopped.
    async fn stop_reset_children(self: &Arc<Self>, job: &Arc<Mutex<Job>>, grace: Duration) -> bool {
        let ids: Vec<String> = {
            let mut live = lock(job);
            if live.parent_id.is_some() || live.gate_binding.is_none() {
                return true;
            }
            live.nested_sealed = true;
            live.nested_index.keys().cloned().collect()
        };
        let children: Vec<_> = {
            let table = self.table();
            ids.iter().filter_map(|id| table.jobs.get(id).cloned()).collect()
        };
        for child in &children {
            let executing = {
                let live = lock(child);
                live.terminal.is_none() && live.phase != "FINALIZING"
            };
            if executing {
                let parent = lock(job).id.clone();
                self.request_cancel_detail(child, "parent-exited", format!("parent job {parent}'s process exited while this nested job was still running"));
            }
        }
        let deadline = tokio::time::Instant::now() + grace.saturating_mul(2);
        loop {
            if children.iter().all(|child| {
                let live = lock(child);
                live.terminal.is_some() && !live.tree_unreaped
            }) {
                return true;
            }
            if tokio::time::Instant::now() >= deadline {
                return false;
            }
            tokio::time::sleep(Duration::from_millis(25)).await;
        }
    }

    /// Runs the job on a task of its own and watches
    /// that task. However the job task ends (a panic anywhere in `run` or `finish`, an abort), the
    /// supervisor drives the job to a terminal FAILED receipt and releases what it held, so a job can
    /// never stay RUNNING with no process, deaf to cancel, while `shutdown` waits for it forever.
    pub(super) fn spawn_supervised(self: &Arc<Self>, job: Arc<Mutex<Job>>) {
        let inner = self.clone();
        tokio::spawn(async move {
            let owner_watch = {
                let binding = {
                    let live = lock(&job);
                    live.gate_binding.clone().filter(|_| live.parent_id.is_none())
                };
                binding.map(|binding| {
                    let (inner, job) = (inner.clone(), job.clone());
                    tokio::spawn(async move {
                        let mut tick = tokio::time::interval(Duration::from_secs(1));
                        tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
                        let mut tracker = OwnerRecheckTracker::default();
                        loop {
                            tick.tick().await;
                            if lock(&job).terminal.is_some() {
                                return;
                            }
                            let owner = binding.clone();
                            let checked = tokio::task::spawn_blocking(move || owner.recheck_owner()).await.map_err(|e| e.to_string());
                            match tracker.observe(checked) {
                                OwnerRecheckDecision::Keep { observed: None, .. } => {}
                                OwnerRecheckDecision::Keep { streak, observed: Some(observed), transient } => {
                                    let id = lock(&job).id.clone();
                                    inner.log(json!({"type":"GATE_OWNER_RECHECK_MISS", "id":id, "streak":streak, "threshold": OWNER_RECHECK_CONSECUTIVE_FAILURES, "transient": transient, "observed":observed, "snapshot": binding.snapshot.display().to_string(), "commit": binding.commit}));
                                }
                                OwnerRecheckDecision::Cancel { streak, observed } => {
                                    let id = lock(&job).id.clone();
                                    let detail = format!(
                                        "gate owner check failed {streak} consecutive times ({observed}); snapshot {} commit {}; the gate's snapshot lock (file missing, rewritten, or its owner process gone) is no longer as admitted",
                                        binding.snapshot.display(),
                                        binding.commit
                                    );
                                    inner.log(json!({"type":"GATE_OWNER_LOST", "id":id, "streak":streak, "observed":observed, "snapshot": binding.snapshot.display().to_string(), "commit": binding.commit}));
                                    inner.request_cancel_detail(&job, "gate-owner-lost", detail);
                                    return;
                                }
                            }
                        }
                    })
                })
            };
            let worker = tokio::spawn({
                let (inner, job) = (inner.clone(), job.clone());
                async move { inner.execute(job).await }
            });
            if let Err(join_error) = worker.await {
                inner.finish_after_failure(&job, join_error).await;
            }
            if let Some(watch) = owner_watch {
                watch.abort();
            }
        });
    }

    /// Executes a single root job. Always leaves the job terminal.
    pub(super) async fn execute(self: Arc<Self>, job: Arc<Mutex<Job>>) {
        let outcome = self.clone().run(&job).await;
        if let Err(error) = outcome {
            let (status, reason) = self.classify_error(&job, &error);
            // E2E L1-04: a job the broker fails after admission (a policy refusal at start, an unreadable step) used to leave its reason in the
            // receipt only: the client printed nothing and exited 125. A REJECTED job's client prints the receipt's error itself (E2E L0-01); a
            // FAILED one has no such path, so the stream says why, as it does for the failures the broker decides after a clean exit (L0-08).
            if status == JobState::Failed {
                let id = lock(&job).id.clone();
                let code = error.code.map(|code| format!("{}: ", code.as_str())).unwrap_or_default();
                let note = format!("rustright: request {id} failed by the broker: {code}{}\n", error.message);
                lock(&job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": note } }));
            }
            let details = Details::rejected(reason.as_deref().unwrap_or("broker-execution-failure"), error.message.clone());
            let reap = self.reap_orphaned_process(&job).await;
            let identity = { ThinState::identity_of(lock(&job).process_ownership.as_ref()) };
            if let Some(identity) = identity {
                self.note_survivors(&job, identity).await;
            }
            let details = Details { exit_code: 125, reap, ..details };
            self.finish(&job, status, details).await;
        }
        // Whatever path ended the job, nothing it held may outlive it.
        self.release_job_resources(&job, false);
        self.reap_process_that_outlived_job(&job).await;
        // Reset cancellation is terminal; resubmission is explicit.
    }

    pub(super) async fn run(self: Arc<Self>, job: &Arc<Mutex<Job>>) -> RkResult<()> {
        let (id, shim, argv, _exec_cwd, capability, workspace_root, repository_root, target, _lane, priority) = {
            let live = lock(job);
            (
                live.id.clone(),
                live.shim.clone(),
                live.invoke_argv.clone(),
                live.execution_cwd.clone(),
                live.capability.clone(),
                live.workspace_root.clone(),
                live.repository_root.clone(),
                live.target_triple.clone(),
                live.lane,
                live.priority,
            )
        };
        let mut cancel_rx = lock(job).cancel_tx.subscribe();
        let cancel_now = |rx: &watch::Receiver<bool>| *rx.borrow();
        // Delegated work runs under its admitted root: no ownership scan, scheduler permit, or root services.
        let nested = lock(job).parent_id.is_some();
        // A root `cargo ndk` (Orthic-Labs/rustright#8): one job; the Cargo it drives runs inside it.
        let ndk_root_job = !nested && shim == "cargo" && capability.external && capability.command.as_deref() == Some("ndk");

        // Ownership admission moved to the gate's Class A check; the broker runs no scan.
        if capability.compile && !nested {
            let at = self.now();
            lock(job).enter_step("ownership-scan", at);
        }

        // What the root asks of the scheduler: a compile cost for compiling roots, a range of units for a Cargo
        // build whose grant becomes its `--jobs`. Non-compiling roots (fmt, metadata, ...) stay uncosted.
        let cost_plan = plan_cost(&self.config.bounds, self.config.defaults.cargo_build_jobs, &shim, &capability, &argv);
        if let Some(error) = self.tokens_error.as_ref().filter(|_| !nested && shim == "cargo" && capability.compile) {
            return Err(coded(
                RK_COMPILE_TOKEN_UNAVAILABLE,
                format!("{RK_COMPILE_TOKEN_UNAVAILABLE}: the host's compile-token pool could not be created ({error}); the build is refused rather than run without it"),
            ));
        }
        // A warm check/clippy asks for its own flexible range instead (D3); which plan applies is decided per request.
        let warm_plan = plan_warm_analysis(&self.config.bounds, self.config.defaults.cargo_build_jobs, &argv);
        // With a compile-token pool the width is the pool's, so each plan is charged its minimum (interface item 21).
        let (cost_plan, warm_plan) = if self.tokens.is_some() { (pooled(cost_plan), warm_plan.map(pooled)) } else { (cost_plan, warm_plan) };
        lock(job).scheduler.cost = cost_plan.cost.map(|cost| (cost.min, cost.preferred));
        // The scheduler reports queue position and blockers; watchers see them as HEARTBEAT.
        let on_heartbeat = self.heartbeat_sink(job, &id);
        // Measured memory for this kind of root (workspace, command class, profile), when one has been recorded.
        let command_class = compile_class(&capability).unwrap_or("OTHER");
        let profile = cache_profile(&shim, &argv);
        let peaks = self.peaks.clone();
        // GB-88: the dimensions that make one root's memory a different population from another's.
        let cohort_triple = lock(job).target_triple.clone();
        let cohort_selection = super::super::observed_peaks::argv_identity(&argv);
        let cohort_toolchain = super::super::observed_peaks::workspace_key(&self.toolchain_identity());
        // A root check/clippy over a warm target asks for the flexible warm-analysis range (D3). The verdict is
        // taken from the workspace the resolver returns, every time it resolves (before queueing and again under
        // the permit), and read when the scheduler request is built.
        let analysis_root = !nested && is_analysis_root(&shim, &capability);
        let toolchain = if analysis_root { self.toolchain_identity() } else { String::new() };
        let warmth_verdict: Arc<Mutex<Option<Warmth>>> = Arc::new(Mutex::new(None));
        let used_warm = Arc::new(AtomicBool::new(false));
        // Set once a warm check has gone cold too often while queued: it then queues costed for good.
        let force_costed = Arc::new(AtomicBool::new(false));
        // An adapter root (a compiling root that is not Cargo) is charged from its own command's recorded peak, or a fraction of the budget: never a Cargo build's range
        // or the whole build cost (BROKER-CONTRACT item 21, memory admission). Only its exact cohort counts: the coarse series mixes in the workspace's Cargo builds.
        let adapter_root = !nested && shim != "cargo" && cost_plan.cost.is_some();
        let mut make_request = |key: Option<String>| {
            {
                let at = self.now();
                lock(job).enter_step("scheduler-queue", at);
            }
            // No budget, no warm plan: such a check runs as a cold root (E5).
            let warm = warm_plan.is_some() && analysis_root && !force_costed.load(Ordering::SeqCst) && lock(&warmth_verdict).is_some_and(|verdict| verdict.warm);
            used_warm.store(warm, Ordering::SeqCst);
            let workspace_key = key.as_deref();
            let coarse_key = workspace_key.map(|workspace| peak_key(workspace, command_class, profile));
            let observed_key = workspace_key.map(|workspace| {
                cohort_key(&Cohort { workspace_key: workspace, command_class, profile, triple: cohort_triple.as_deref(), selection: &cohort_selection, toolchain: &cohort_toolchain })
            });
            let found = observed_key.as_deref().zip(coarse_key.as_deref()).and_then(|(exact, coarse)| {
                if adapter_root {
                    peaks.observed(exact).map(|bytes| (bytes, super::super::observed_peaks::Fidelity::Exact))
                } else {
                    peaks.observed_cohort(exact, coarse)
                }
            });
            let observed = found.map(|(bytes, _)| bytes);
            {
                let mut live = lock(job);
                live.observed_key = observed_key;
                live.observed_coarse_key = coarse_key;
                live.memory_fidelity = found.map(|(_, fidelity)| fidelity);
            }
            let exclusive = lock(job).exclusive.clone();
            let quiet_lease = lock(job).quiet_lease.clone();
            let heartbeat = on_heartbeat.clone();
            // Adrian, 2026-11-02 (interface item 15): expensive slots plus a cheap pool, at the same time. A warm analysis root (check, clippy, doc, rustdoc on a
            // warm target) queues in the Analysis lane on its warm plan, which is still charged to the compile budget below; a cold one queues costed in its
            // Build lane, and a warm one found cold too often while queued is pinned there (`force_costed`).
            let lane = if warm { rustright_scheduler::Lane::Analysis } else { scheduler_lane(capability.lane) };
            let mut request = Request::new(id.clone(), Capability::new(lane, scheduler_access(capability.workspace_access)))
                .exclusive(exclusive)
                .changes_lockfile(capability.changes_lockfile)
                .quiet_lease(quiet_lease)
                .priority(match priority {
                    "INSTALLER" => Priority::Installer,
                    "INTERACTIVE" => Priority::Interactive,
                    "FIRST" => Priority::First,
                    "SECOND" => Priority::Second,
                    _ => Priority::Batch,
                })
                .on_heartbeat(move |beat| heartbeat(beat));
            request.admission_order = Some(lock(job).admission_seq);
            if !nested && (shim == "cargo" || adapter_root) && capability.compile && self.tokens.is_some() {
                request.start_resource_group = Some("host-compile-root-token".into());
            }
            // A warm root in the cheap pool is charged its warm plan below; the scheduler's live memory guard also judges it by its memory (audit F02):
            // its measured peak, or without one the same estimate a costed root is granted by, one measured job's memory per Cargo job it runs.
            let memory = match observed {
                Some(bytes) => Some(bytes),
                None if warm => warm_plan.map(|plan| u64::from(plan.configured_jobs) * rustright_config::host_sizing::MEASURED_BUILD_MEMORY_PER_JOB_BYTES),
                None => None,
            };
            let request = match memory {
                Some(bytes) => request.observed_peak(bytes),
                None => request,
            };
            // Every root asks for its planned cost from the compile budget: a warm analysis root is charged
            // its warm plan, not run uncosted (Step 1B; BROKER-CONTRACT item 21).
            let planned = if warm { warm_plan.and_then(|plan| plan.cost) } else { cost_plan.cost };
            let planned = match planned {
                Some(cost) if adapter_root => Some(adapter_cost(&self.config.bounds, cost, observed)),
                other => other,
            };
            let request = match planned {
                Some(cost) => request.cost_range(cost.min, cost.preferred),
                None => request,
            };
            match key {
                Some(key) => request.workspace(key),
                None => request,
            }
        };
        // The exclusion key is the resolved (possibly adopted) workspace key, not the raw path: two paths can
        // be one workspace. Delegated work rides on its root's permit and holds no workspace of its own: taking
        // another permit would deadlock a build that is waiting for it.
        let state_free = !nested && lock(job).state_free;
        // Judge broker state roots before workspace resolution provisions under them (rustright#93):
        // resolution creates workspace identity/state and generation target/temp directories.
        if !nested && !self.config.build_rules.allow_internal_drive_writes {
            let paths = self.state.paths();
            let locations = super::super::storage_paths::pre_resolve_write_locations(&paths.base, &paths.workspaces, &paths.job_temp, &paths.temporary, workspace_root.as_deref());
            if let Err(error) = super::super::storage_paths::refuse_system_volume(&locations, &super::super::storage_paths::on_system_volume) {
                lock(job).write_locations = locations;
                return Err(error);
            }
        }
        // SSOT 1.4 item 32 (the machine cap of 4 November): a costed native or adapter root that compiles (a Tauri bundle, a pnpm build
        // that reaches Cargo, a native prepare) holds one host compile token like a Cargo compile root, so the pool bounds every compiling
        // root and not only Cargo's. Its nested Cargo calls share the root's token, as a Cargo root's children do.
        // The same roots the scheduler already puts in the "host-compile-root-token" start group above; before this only Cargo's took one.
        let pooled_root = !nested && (shim == "cargo" || adapter_root) && capability.compile && self.tokens.is_some();
        let acquired_token = Mutex::new(None);
        // GB-119: the native-prepare metadata question is asked now, before the job queues, and answered by the time its permit arrives.
        let native_prefetch = self.start_native_prefetch(
            job,
            &id,
            super::run_stage_impl::NativePrefetchInputs { shim: &shim, capability: &capability, nested, workspace_root: workspace_root.as_deref(), target: target.as_deref(), argv: &argv },
        );
        let (_warm_analysis, cost_plan, mut permit, workspace) = {
            let admitted = if nested {
                None
            } else {
                let root = workspace_root.clone();
                {
                    let at = self.now();
                    lock(job).enter_step("workspace-resolve", at);
                }
                // GB-78: queued behind a workspace another thread is recovering; never refused while the recovery is making progress.
                if let (false, Some(root)) = (state_free, root.as_deref()) {
                    self.wait_for_recovery(job, root, &mut cancel_rx).await?;
                }
                // The workspace is resolved again under the permit, which also catches a GC rotation while queued.
                // Restart recovery of that workspace, if still pending, finishes first.
                let resolve = || -> Resolver<Workspace> {
                    let (this, root) = (Arc::clone(&self), root.clone());
                    let (verdict, toolchain) = (warmth_verdict.clone(), toolchain.clone());
                    Box::new(move || match root.as_deref() {
                        // A state-free observation only looks: an existing workspace is observed for the scheduler's
                        // exclusion key, and none is ever created, adopted into, recovered or rotated (#138).
                        Some(root) if state_free => this.state.workspace_observed(Path::new(root)),
                        Some(root) => {
                            let workspace = this.workspace_cached_for(Path::new(root))?;
                            if analysis_root {
                                *lock(&verdict) = Some(warmth::classify(&workspace, Some(Path::new(root)), &toolchain));
                            }
                            Ok(Some(workspace))
                        }
                        None => Ok(None),
                    })
                };
                let heavy = matches!(scheduler_lane(capability.lane), rustright_scheduler::Lane::Build | rustright_scheduler::Lane::WorkspaceWrite);
                if heavy {
                    self.wait_for_internal_disk(job, &mut cancel_rx).await?;
                }
                // Priority changes queue order; running jobs finish.
                // A warm verdict is judged again under the permit. A check that went cold while it waited (its
                // generation rotated, a build changed the lockfile) gives its flexible permit back and queues with the
                // fixed analysis cost of a cold compile. Bounded, then it queues with that cost for good.
                let mut reclassified = 0u32;
                let admitted = loop {
                    let admitted = admit(
                        &self.scheduler,
                        &mut cancel_rx,
                        || self.now(),
                        &resolve,
                        |w: &Workspace| w.key.clone(),
                        &mut make_request,
                        || self.try_pass_gate(job),
                        || {
                            if let Some(pool) = self.tokens.as_ref().filter(|_| pooled_root) {
                                let token = pool.try_acquire().map_err(|error| coded(RK_COMPILE_TOKEN_UNAVAILABLE, format!("host compile-token pool failed: {error}")))?;
                                let ready = token.is_some();
                                *lock(&acquired_token) = token;
                                Ok(ready)
                            } else {
                                Ok(true)
                            }
                        },
                        || {
                            lock(&acquired_token).take();
                            self.set_past_gate(&id, false);
                        },
                    )
                    .await?;
                    let went_cold = used_warm.load(Ordering::SeqCst) && !lock(&warmth_verdict).is_some_and(|verdict| verdict.warm);
                    if !went_cold {
                        break admitted;
                    }
                    drop(admitted);
                    lock(&acquired_token).take();
                    self.set_past_gate(&id, false);
                    reclassified += 1;
                    if reclassified >= MAX_WARM_RECLASSIFY {
                        force_costed.store(true, Ordering::SeqCst);
                    }
                };
                Some(admitted)
            };
            let warm_analysis = admitted.is_some() && used_warm.load(Ordering::SeqCst);
            // A warm root ran on its flexible plan: its grant is its job count, like a build's.
            let cost_plan = warm_plan.filter(|_| warm_analysis).unwrap_or(cost_plan);
            let (permit, workspace) = match admitted {
                Some(admitted) => {
                    let granted_at = self.now();
                    let granted_units = admitted.permit.granted_units();
                    let granted_jobs = cost_plan.cost.map(|_| self.root_jobs(&cost_plan, granted_units, shim == "cargo")).filter(|_| cost_plan.grants_jobs);
                    let evidence = {
                        let mut live = lock(job);
                        live.scheduler.entered_at = Some(admitted.entered_at);
                        live.scheduler.permit_at = Some(granted_at);
                        live.phase = "PREPARING";
                        live.enter_step("storage-floor", self.now());
                        live.scheduler.granted_units = granted_units;
                        live.scheduler.granted_jobs = granted_jobs;
                        live.scheduler.blockers = admitted.blockers.iter().map(|b| json!({ "id": b.id, "reason": b.reason })).collect();
                        live.scheduler.reacquired = admitted.reacquired;
                        live.scheduler.quiet_lease = admitted.permit.quiet_lease().map(str::to_owned);
                        // The range the budget was asked for; a warm root is charged its warm plan (item 21).
                        live.scheduler.cost = cost_plan.cost.map(|cost| (cost.min, cost.preferred));
                        live.scheduler.warm_analysis = (*lock(&warmth_verdict))
                            .filter(|_| analysis_root)
                            .map(|verdict| (warm_analysis, if warm_plan.is_none() { super::super::admission::no_warm_plan_reason(&self.config.bounds) } else { verdict.reason }));
                        live.scheduler.to_json(None, iso)
                    };
                    let event = json!({ "type": "SCHEDULER_PERMIT", "id": id, "scheduler": evidence });
                    lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
                    self.log(event);
                    (Some(admitted.permit), admitted.workspace)
                }
                None => (None, None),
            };
            // The workspace an observation looked at is not its own to use: it runs with the managed `CARGO_HOME` and no
            // target directory, generation or temp of a workspace it never held.
            (warm_analysis, cost_plan, permit, workspace.filter(|_| !state_free))
        };
        if cancel_now(&cancel_rx) {
            return Err(coded("RK_QUEUE_CANCELLED", "queued request cancelled"));
        }
        // The conditional scheduler grant already crossed cutover & acquired the pooled root token.
        // Neither wait holds a scheduler permit, lane, budget or workspace exclusion.
        let _root_token = lock(&acquired_token).take();

        let (invoke_argv, nested_target, output_directory) = self.transform_invoke_argv(job, argv, &shim, &capability, &workspace, &target, nested)?;
        if let Some(binding) = lock(job).gate_binding.as_mut() {
            if let Some(output) = output_directory.as_ref().map(PathBuf::from).or_else(|| workspace.as_ref().map(|ws| ws.layout.target.clone())) {
                binding.output_dir = Some(output);
            }
        }
        lock(job).invoke_argv = invoke_argv.clone();
        lock(job).command = format!("{} {}", shim, redact_credential_argv(&shim, &invoke_argv).join(" ")).trim().to_owned();

        // Refuse broker-owned writes (selected output, generation layout, checkout) on the system volume
        // before storage and cache preparation write there. Recheck with effective env before spawn.
        if !self.config.build_rules.allow_internal_drive_writes {
            let layout = workspace.as_ref().map(|ws| (ws.layout.root.as_path(), ws.layout.target.as_path(), ws.layout.temp.as_path()));
            let locations = super::super::storage_paths::early_write_locations(output_directory.clone(), layout, workspace_root.as_deref());
            if let Err(error) = super::super::storage_paths::refuse_system_volume(&locations, &super::super::storage_paths::on_system_volume) {
                lock(job).write_locations = locations;
                return Err(error);
            }
        }

        // Storage admission for compiling roots: past the budget or under a floor, one bounded GC pass, then the root
        // runs whatever the pass freed. Low storage never refuses a root.
        if capability.compile && !nested {
            self.storage_budget_admission(job, workspace.as_ref().map(|w| w.key.as_str()), &mut cancel_rx).await?;
        }
        // The floor a running job's samples watch: under it a pass starts (`sample`), nothing is cancelled.
        let floor = self.config.bounds.free_floor_bytes.unwrap_or(0);

        // Final pre-spawn cancel gate for the cheap steps above (the cancel flag is checked again right before spawn).
        if cancel_now(&cancel_rx) {
            return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
        }
        // Compiler cache admission: strict, no uncached fallback.
        let prepared: Option<Prepared> = if capability.compile && !nested {
            Some(self.admit_cache(job, &id, &shim, &invoke_argv, &workspace, cost_plan, permit.as_ref().and_then(|p| p.granted_units()), &repository_root, &workspace_root, &mut cancel_rx).await?)
        } else {
            None
        };

        let root_token = lock(job).root_token.clone();
        let parent_id = lock(job).parent_id.clone();
        // A delegated child inherits its root's runtime environment. The cache
        // environment (prepared, the managed root environment, or nothing for delegated work) sits
        // under broker-owned runtime values; request values come last and never override them.
        let parent_environment = match &parent_id {
            Some(parent_id) => self.job(parent_id).map_or_else(BTreeMap::new, |parent| {
                let environment = lock(&parent).execution_environment.clone();
                environment
            }),
            None => BTreeMap::new(),
        };
        let cache_environment = match (&prepared, nested) {
            (Some(prepared), _) => prepared.environment.clone(),
            (None, true) => BTreeMap::new(),
            (None, false) => self.managed_environment(workspace.as_ref(), &id, &root_token),
        };
        let mut runtime = self.runtime_base();
        runtime.extend(parent_environment);
        runtime.extend(cache_environment);
        // Root or nested: a cargo started by a non-cargo root (`tauri build` under a pnpm job) inherits no pinned `RUSTC`, finds the agent
        // shim on PATH, and every rustc it runs would re-enter the broker as a managed request (refused: rustc's `--out-dir`).
        if shim == "cargo" {
            runtime.extend(self.compiler_environment.clone());
        }
        // cargo-ndk's Cargo builds without the `--target-dir` the broker adds to other roots (cargo-ndk would pass
        // it on, and look for its libraries elsewhere): the generation's target directory is pinned here instead.
        if let (true, Some(workspace)) = (ndk_root_job, &workspace) {
            let target_directory = workspace.layout.target.to_string_lossy().into_owned();
            runtime.insert("CARGO_TARGET_DIR".into(), target_directory.clone());
            runtime.insert("CARGO_BUILD_TARGET_DIR".into(), target_directory);
        }
        // A root compile adapter runs no Cargo itself, but a cargo it spawns re-enters the broker as a nested request that takes its target from this
        // root (`delegated_cargo`: `CARGO_TARGET_DIR` of the root's execution environment). The adapter's own child never sees these (`adapter_environment`
        // drops every `CARGO*` key).
        if let (true, false, Some(workspace)) = (shim == "adapter" && capability.compile, nested, &workspace) {
            let target_directory = workspace.layout.target.to_string_lossy().into_owned();
            runtime.insert("CARGO_TARGET_DIR".into(), target_directory.clone());
            runtime.insert("CARGO_BUILD_TARGET_DIR".into(), target_directory);
        }
        // A carried read-only call (`cargo metadata --no-deps`) names the workspace's managed target, the same directory its receipt's
        // `outputDir` records, so it never reads or creates a target directory of its own inside the snapshot.
        let carried = {
            let live = lock(job);
            live.gate_binding.is_some()
        };
        if let (true, false, false, Some(workspace)) = (carried, nested, capability.compile, &workspace) {
            let target_directory = workspace.layout.target.to_string_lossy().into_owned();
            runtime.insert("CARGO_TARGET_DIR".into(), target_directory.clone());
            runtime.insert("CARGO_BUILD_TARGET_DIR".into(), target_directory);
        }
        if let (true, Some(directory)) = (nested && shim == "cargo", &nested_target) {
            runtime.insert("CARGO_TARGET_DIR".into(), directory.clone());
            runtime.insert("CARGO_BUILD_TARGET_DIR".into(), directory.clone());
        }
        runtime.insert("PATH".into(), self.path_value());
        runtime.insert("RUSTRIGHT_PARENT_REQUEST_ID".into(), parent_id.clone().unwrap_or_else(|| id.clone()));
        // The marker every descendant of this root inherits: what the end-of-job survivor scan looks for.
        runtime.insert(JOB_ID_MARKER.into(), parent_id.clone().unwrap_or_else(|| id.clone()));
        // A test run says so to everything it starts: the test binary and whatever engines or sidecars it
        // spawns inherit this, so a resolver with a real per-user default can refuse it under test. Builds,
        // checks, lints and `cargo run` never carry it, whatever the submitter's own environment held.
        if !nested {
            if compile_class(&capability) == Some("TEST") {
                runtime.insert(UNDER_TEST_MARKER.into(), "1".into());
            } else {
                runtime.remove(UNDER_TEST_MARKER);
            }
        }
        runtime.insert("RUSTRIGHT_PARENT_CAPABILITY_TOKEN".into(), root_token.clone());
        runtime.retain(|key, _| !key.eq_ignore_ascii_case(BROKER_ENDPOINT_KEY));
        runtime.insert(BROKER_ENDPOINT_KEY.into(), self.broker_endpoint()?);
        // Loader authority stays broker-owned even when a cache adapter holds a stale value.
        if let Some(library) = self.dyld_fallback_library_path() {
            runtime.insert("DYLD_FALLBACK_LIBRARY_PATH".into(), library);
        }
        if ndk_root_job {
            // cargo-ndk runs the registered Cargo itself, inside this job: a build through the managed `cargo` shim
            // would be a second, nested Build request, which a root never has (`RK_NESTED_HEAVY_REJECTED`).
            let cargo_id = self.config.shims.get("cargo").cloned().unwrap_or_else(|| "cargo".into());
            let cargo = lock(&self.tools).verify(&cargo_id).map_err(RkError::from)?.tool.path;
            runtime.insert("CARGO".into(), cargo);
        } else if capability.external {
            runtime.insert("CARGO".into(), Path::new(&self.agent_bin).join("cargo").to_string_lossy().into_owned());
        }
        // `cargo deny` and `cargo audit` in the gate's Class A shapes run the registered, digest-pinned plugin, never one found on the
        // PATH (BROKER-CONTRACT interface item 9, GC-I20): its directory leads the job's PATH, and the receipt's executable names it.
        let scan_plugin = match (shim == "cargo").then(|| class_a_scan_plugin(&invoke_argv)).flatten() {
            Some(plugin) => {
                let record = lock(&self.tools).verify(plugin).map_err(RkError::from)?.tool;
                let directory = Path::new(&record.path)
                    .parent()
                    .map(|parent| parent.to_string_lossy().into_owned())
                    .ok_or_else(|| RkError::new(format!("registered {plugin} at {} has no directory", record.path)))?;
                // Cargo looks for a plugin in `$CARGO_HOME/bin` before the PATH: one there would run instead of the pinned copy.
                if let Some(cargo_home) = runtime.get("CARGO_HOME") {
                    let name = if cfg!(windows) { format!("{plugin}.exe") } else { plugin.to_owned() };
                    let shadow = Path::new(cargo_home).join("bin").join(name);
                    if shadow.exists() {
                        return Err(coded("TOOL_CHANGED", format!("{} would run in place of the registered {plugin}; remove it from CARGO_HOME", shadow.display())));
                    }
                }
                let delimiter = if cfg!(windows) { ";" } else { ":" };
                let path = runtime.get("PATH").cloned().unwrap_or_default();
                runtime.insert("PATH".into(), format!("{directory}{delimiter}{path}"));
                Some(json!({ "id": plugin, "path": record.path, "sha256": record.sha256 }))
            }
            None => None,
        };
        // No incremental cache in any broker build (one output, Adrian 2026-11-03); `buildRules.incrementalOff` is retired, every repository is off.
        if shim == "cargo" && capability.compile {
            runtime.insert("CARGO_INCREMENTAL".into(), "0".into());
            lock(job).transformations.push(json!({ "kind": "incremental-off", "reason": "the broker keeps no incremental cache" }));
        }
        // The runtime environment a job ran with, inherited by its delegated children.
        lock(job).execution_environment = runtime.clone();
        let request_pairs: Vec<(String, String)> = lock(job).request_environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect();
        let mut runtime_pairs: Vec<(String, String)> = runtime.into_iter().collect();
        // A cross-target check compiles its C code with the broker's cross toolchain: the broker names it, the request never does. A check or clippy
        // naming several targets gets each cross target's own wrappers; their variables carry the triple, so they never collide.
        let job_triples: Vec<String> = if shim == "cargo" {
            let locked = lock(job);
            if locked.target_triples.is_empty() {
                locked.target_triple.iter().cloned().collect()
            } else {
                locked.target_triples.clone()
            }
        } else {
            Vec::new()
        };
        let native = self.config.defaults.target_triple.as_deref();
        let cross_triples: Vec<String> = job_triples.iter().filter(|triple| rustright_policy::cross_target::is_cross_target(triple, native)).cloned().collect();
        // GB-112 retired (Step 1B, L12): non-host targets are refused at admission, so no cross-target
        // check reaches this point and no Tauri helper switch-off is set.
        if let (false, Some(dir)) = (cross_triples.is_empty(), self.config.defaults.cross_cc_dir.as_deref()) {
            for triple in &cross_triples {
                runtime_pairs.extend(rustright_policy::cross_target::cross_cc_environment(triple, dir, cfg!(windows)));
            }
            // zig keeps its cache in the user's profile unless told otherwise: the broker gives it one warm cache of its own, which is
            // also a write root of the confined job.
            let zig_cache = self.state.paths().base.join("global").join("zig-cache").to_string_lossy().into_owned();
            runtime_pairs.retain(|(key, _)| !key.eq_ignore_ascii_case("ZIG_GLOBAL_CACHE_DIR") && !key.eq_ignore_ascii_case("ZIG_LOCAL_CACHE_DIR"));
            runtime_pairs.extend([("ZIG_GLOBAL_CACHE_DIR".to_owned(), zig_cache.clone()), ("ZIG_LOCAL_CACHE_DIR".to_owned(), zig_cache)]);
        }
        // Offline-first (rustright#104, #92): when every package the lockfile needs is already in the broker's cache, the job never asks
        // for the exclusive package-cache lock, so it neither waits behind running builds nor holds new ones up.
        if shim == "cargo" && capability.compile && !nested {
            let lockfile = lock(job).gate_binding.as_ref().map(|binding| binding.snapshot.join("Cargo.lock"));
            let cargo_home = self.state.paths().base.join("global").join("cargo-home");
            // GB-117: the check reads two files per locked package, so it runs off the runtime worker (it used to stall one for the whole walk)
            // and its duration is recorded, so the pre-spawn cost of this step is visible in the receipt instead of being guessed.
            let check_started = self.now();
            let offline = match lockfile {
                Some(lockfile) => tokio::task::spawn_blocking(move || rustright_policy::cargo_offline::offline_ready(&lockfile, &cargo_home)).await.unwrap_or(false),
                None => false,
            };
            if offline {
                runtime_pairs.retain(|(key, _)| !key.eq_ignore_ascii_case("CARGO_NET_OFFLINE"));
                runtime_pairs.push(("CARGO_NET_OFFLINE".to_owned(), "true".to_owned()));
                let check_ms = self.now().saturating_sub(check_started);
                lock(job).transformations.push(json!({ "kind": "cargo-offline", "reason": "every package the lockfile needs is in the broker's cache (rustright#104)", "checkMs": check_ms }));
            }
        }
        // GB-114: a job's declared git sources are fetched as declared. Every job kind (cargo, nested cargo, adapters, tests) fetches git
        // through the git executable with no user or system git configuration, so a personal `insteadOf`, ssh command, proxy or credential
        // helper never changes what is fetched. A seal that cannot be applied refuses the job; it is never skipped.
        let sealed_config = sealed_git_config(&self.state.paths().base.join("global").join("git-sealed"))?;
        for (key, value) in rustright_policy::git_seal::config_pairs(&sealed_config) {
            runtime_pairs.retain(|(existing, _)| !existing.eq_ignore_ascii_case(&key));
            runtime_pairs.push((key, value));
        }
        lock(job).transformations.push(json!({ "kind": "git-config-sealed", "reason": "git sources are fetched by the git executable with no user or system git configuration (GB-114)" }));
        let delegated_compiler = nested && matches!(shim.as_str(), "rustc" | "rustdoc");
        let adapter = lock(job).adapter.clone();
        let environment = if let Some((_, spec)) = &adapter {
            self.adapter_environment(&id, spec, &runtime_pairs, &request_pairs)?
        } else {
            (if delegated_compiler {
                rustright_policy::inject_broker_environment(&request_pairs, &runtime_pairs, rustright_policy::normalize_delegated_compiler_environment)
            } else {
                rustright_policy::inject_broker_environment(&request_pairs, &runtime_pairs, rustright_policy::normalize_request_environment)
            })
            .map_err(policy_error)?
        };
        lock(job).generation = workspace.as_ref().map(|w| w.layout.generation);
        let mut environment = environment;
        // The one admitted `RUSTDOCFLAGS` value (normalisation judged it): set here because the request-environment rule above refuses the name.
        if lock(job).rustdoc_deny_warnings && adapter.is_none() && !nested {
            environment.retain(|key, _| !key.eq_ignore_ascii_case("RUSTDOCFLAGS"));
            environment.insert("RUSTDOCFLAGS".to_owned(), rustright_policy::environment::RUSTDOC_DENY_WARNINGS.to_owned());
        }
        // macOS: xcrun (behind `cc`, `ar` and the linker) keeps its lookup cache in DARWIN_USER_TEMP_DIR (/var/folders/.../T), which the job's
        // sandbox denies; its "couldn't create cache file" warning fails a gate row. `xcrun_db` names that file inside the job's TMPDIR, on the
        // data volume. Set on the final environment: a request may supply TMPDIR, which the runtime map does not hold.
        if cfg!(target_os = "macos") {
            if let Some(temp) = environment.iter().find(|(key, _)| key.as_str() == "TMPDIR").map(|(_, value)| value.clone()) {
                environment.insert("xcrun_db".to_owned(), Path::new(&temp).join("xcrun_db").to_string_lossy().into_owned());
            }
        }
        // A snapshot-bound adapter job is judged against its snapshot, so it never learns a request or a grant that could name another: the gate's snapshot
        // request, its attestation nonce and its calling gate stay out of its environment, whatever reached the broker's runtime or the request (rustright#190 D6).
        if adapter.is_some() && carried {
            environment.retain(|key, _| {
                let upper = key.to_ascii_uppercase();
                !(upper.starts_with("RUSTRIGHT_SNAPSHOT_") || upper == "RUSTRIGHT_ATTEST_NONCE" || upper == "RUSTRIGHT_CALLING_GATE")
            });
        }
        // cargo-ndk finds the NDK through ANDROID_NDK_HOME or NDK_HOME. A request that names none gets the
        // broker's own, when it holds one that is a valid root (absolute, no `..`).
        if ndk_root_job && !environment.keys().any(|key| rustright_policy::ndk::is_ndk_root_key(key)) {
            let ambient = rustright_policy::ndk::NDK_ROOT_KEYS.iter().find_map(|key| {
                let value = std::env::var(key).ok()?;
                rustright_policy::ndk::validate_ndk_root(&value).ok()?;
                Some(((*key).to_owned(), value))
            });
            environment.extend(ambient);
        }
        // Declared test variables reach the test process; their names were checked against the declaration. One that
        // names a variable the broker already set, in any case (`Path` is `PATH` on Windows), never replaces it.
        if adapter.is_none() {
            for (name, value) in lock(job).test_environment.clone() {
                if !environment.keys().any(|set| set.eq_ignore_ascii_case(&name)) {
                    environment.insert(name, value);
                }
            }
        }

        // Native build scripts (CMake, make) fan out on their own: cap them at the job count the root runs with, never above it (issue #65, step 2).
        // A Cargo compile root runs with `cost_plan.jobs(..)`, the value cache-prepare sets as its `CARGO_BUILD_JOBS`; any other root runs with the
        // `CARGO_BUILD_JOBS` its environment names, if it names one. A caller's lower CMAKE_BUILD_PARALLEL_LEVEL and a lower MAKEFLAGS `-j` stay.
        self.cap_native_parallelism(job, nested, &shim, &capability, cost_plan, permit.as_ref().and_then(Permit::granted_units), &mut environment);
        // Agents never write to the internal drive (rustright#93): judge the effective write locations before spawn.
        let mut locations = super::super::storage_paths::write_locations(&environment, output_directory);
        // The checkout itself is judged too: a build rooted in a temp dir on the internal drive is refused (Adrian, 2026-10-17).
        if let Some(root) = workspace_root.as_deref() {
            locations.insert("WORKSPACE".to_owned(), root.to_string());
        }
        lock(job).write_locations = locations.clone();
        if !self.config.build_rules.allow_internal_drive_writes {
            super::super::storage_paths::refuse_system_volume(&locations, &super::super::storage_paths::on_system_volume)?;
        }
        if let (true, Some(directory)) = (nested && shim == "cargo", &nested_target) {
            std::fs::create_dir_all(directory).map_err(|e| RkError::new(format!("nested target directory {directory} cannot be created: {e}")))?;
        }

        // Spawn into containment, then record ownership before any output is accepted.
        let tool_id = capability.external_tool_id.clone().or_else(|| self.config.shims.get(&shim).cloned()).ok_or_else(|| RkError::new(format!("no registered tool for shim {shim}")))?;
        let verified_tool = lock(&self.tools).verify(&tool_id).map_err(RkError::from)?.tool;
        let tool_path = verified_tool.path.clone();
        // The launcher's identity, for provenance: the digest-pinned tool, and an adapter's pinned script.
        let mut spawn_argv = invoke_argv.clone();
        let mut executable = json!({ "path": tool_path, "sha256": verified_tool.sha256, "kind": "native" });
        if let Some(plugin) = scan_plugin {
            executable["plugin"] = plugin;
        }
        if let Some((adapter_id, spec)) = &adapter {
            let mut leading = spec.args_prefix.clone();
            if let Some(script) = &spec.script {
                let pinned = script.path.clone();
                let actual = tokio::task::spawn_blocking(move || std::fs::read(&pinned).map(|bytes| hex::encode(Sha256::digest(&bytes))))
                    .await
                    .map_err(|e| RkError::new(format!("adapter script check failed: {e}")))?
                    .map_err(|e| coded(rustright_policy::adapter::RK_ADAPTER_DIGEST_MISMATCH, format!("adapter {adapter_id}: script {} cannot be read: {e}", script.path)))?;
                if !actual.eq_ignore_ascii_case(&script.sha256) {
                    return Err(coded(rustright_policy::adapter::RK_ADAPTER_DIGEST_MISMATCH, format!("adapter {adapter_id}: script {} does not match its pinned digest", script.path)));
                }
                leading.push(script.path.clone());
                executable["kind"] = json!("interpreter");
                executable["script"] = json!({ "path": script.path, "sha256": actual });
            }
            let before = spawn_argv.clone();
            leading.extend(spawn_argv);
            spawn_argv = leading;
            if let Some(record) = transformation("adapter-launcher", "the broker prepends the adapter's registered arguments and script", &before, &spawn_argv) {
                lock(job).transformations.push(record);
            }
        }
        if let Some((_, spec)) = &adapter {
            // A native launcher's fixed prefix is recorded; what it selects (a module, a subcommand) is not
            // attested, only the launcher binary is.
            if spec.script.is_none() && !spec.args_prefix.is_empty() {
                executable["argsPrefix"] = json!(spec.args_prefix);
                executable["prefixAttested"] = json!(false);
            }
        }
        executable["argv"] = json!(spawn_argv);
        lock(job).executable = Some(executable);
        // Prebuilt OpenSSL: a root cargo compile prepares the native cache. Fail-open:
        // a skip is recorded and never fails the build. A prepared entry is pinned to the generation.
        self.prepare_native_openssl(
            job,
            &id,
            &shim,
            &capability,
            workspace.as_ref(),
            workspace_root.as_deref(),
            target.as_deref(),
            &mut environment,
            &invoke_argv,
            &tool_path,
            native_prefetch,
            &mut cancel_rx,
        )
        .await?;

        // A request that required a warm target: the generation this root is about to compile in is judged now, after
        // the workspace is resolved under the permit and before anything is spawned. Cold refuses; the verdict is
        // recorded for the receipt either way. Without the flag nothing here runs.
        self.require_warm_target(job, nested, &capability, &workspace, &workspace_root).await?;
        // Attested run with a manifest: the copied root must equal the manifest before anything runs. The walk
        // covers the whole root (no ignore rules); an incomplete walk refuses the job rather than guessing.
        self.verify_input_boundary(job, &mut cancel_rx).await?;
        // Attested run with declared output roots: pin each root (its declared path, which must contain no link, and the identity of every component) before
        // anything runs. An absent root is created first. A link or special file refuses the job; the post-exit hashing
        // reopens exactly this chain and refuses any difference.
        self.pin_output_roots(job).await?;
        {
            let at = self.now();
            lock(job).enter_step("spawn", at);
        }
        let (mut spawn_argv, spawn_cwd) = (spawn_argv, exec_cwd_of(job));
        // Every snapshot-bound job (per-call carrier, grant-minted, carried read-only) names argv or a working directory the gate may
        // never have seen: after the move, its working directory and every path-valued cargo option must resolve inside the bound
        // snapshot (or the managed target). Refused before spawn. The check is idempotent on paths already moved.
        let contained = {
            let live = lock(job);
            live.gate_binding.as_ref().filter(|_| live.parent_id.is_none()).map(|b| (b.primary.clone(), b.snapshot.clone(), b.output_dir.clone()))
        };
        let mut swift_scratch: Option<PathBuf> = None;
        let mut native_output: Option<(String, PathBuf)> = None;
        // A native build tool never runs around the snapshot: with no bound snapshot there is no managed output to own (GB-51).
        if let (None, Some((_, spec))) = (&contained, &adapter) {
            if rustright_policy::native_adapters::NATIVE_ADAPTERS.iter().any(|native| native.tool == spec.tool) {
                return Err(coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, format!("the {} adapter requires gate snapshot admission", spec.tool)));
            }
        }
        if let Some((primary, snapshot, output_dir)) = contained {
            // An adapter's argv is not cargo's (`-C` is pnpm's directory, `--config` tauri's): its working directory alone goes through cargo's path
            // judgement, and its own arguments through the adapter's (rustright#190 D3, D4).
            let cargo_argv: &[String] = if adapter.is_some() { &[] } else { &spawn_argv };
            super::super::snapshot_paths::contain_paths(&primary, &snapshot, output_dir.as_deref(), Path::new(&spawn_cwd), cargo_argv)
                .map_err(|e| coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: snapshot paths: {e}")))?;
            if let Some((_, spec)) = &adapter {
                // The caller's arguments as they will run: after the launcher's own (its `argsPrefix` or pinned script), after START's move. Admission judged the primary
                // side; the directory the job really runs in is the snapshot's, so everything that reads the file system is judged again against it.
                let leading = spec.args_prefix.len() + usize::from(spec.script.is_some());
                let caller = spawn_argv.get(leading..).unwrap_or(&[]);
                let denied = |m: String| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m);
                let cwd = Path::new(&spawn_cwd);
                rustright_policy::adapter::snapshot_argv_check(spec, caller, &rustright_policy::adapter::SnapshotArgvRoots { snapshot: &snapshot, output_dir: output_dir.as_deref(), cwd: Some(cwd) })
                    .map_err(denied)?;
                rustright_policy::adapter::check_script_positional(spec, caller, cwd).map_err(denied)?;
                if spec.compile || spec.snapshot {
                    rustright_policy::adapter::check_workspace_paths(spec, caller, cwd).map_err(denied)?;
                }
                if spec.tool == "swift" {
                    rustright_policy::adapter::check_swift_package(caller, cwd).map_err(denied)?;
                    // SwiftPM's build state lives in the job's managed output, never in the snapshot: one stable directory per
                    // package, keyed by its canonical snapshot-relative path, so `build` and `build --show-bin-path` of the same
                    // package meet in the same warm directory run after run. The caller cannot name one (the adapter registers no
                    // `--scratch-path`); the broker appends it after the checks above.
                    let output = output_dir.as_deref().ok_or_else(|| denied("a snapshot-bound swift call needs the managed output directory".into()))?;
                    let package = rustright_policy::adapter::swift_package_dir(caller, cwd).map_err(denied)?;
                    let root = std::fs::canonicalize(&snapshot).map_err(|e| denied(format!("the snapshot cannot be resolved: {e}")))?;
                    let relative = package.strip_prefix(&root).map_err(|_| denied("the swift package is not inside the snapshot".into()))?;
                    swift_scratch = Some(rustright_policy::adapter::swiftpm_scratch_dir(output, relative));
                }
                rustright_policy::cargo_config::reject_workspace_cargo_configuration(&spawn_cwd, rustright_policy::cargo_config::DEFAULT_MAX_BYTES).map_err(policy_error)?;
                // GB-51: a native build tool's state lives in the job's managed output, never where the caller names (the grammar registers no such flag):
                // the broker appends the one managed location after the checks above. Gradle runs only through a wrapper whose distribution is pinned.
                if rustright_policy::native_adapters::NATIVE_ADAPTERS.iter().any(|native| native.tool == spec.tool) {
                    // RR-NATIVE: one judgment of the call's shape and of what only the file system can say (the Gradle wrapper's pinned distribution, the export options
                    // an Xcode export reads, CMake entries that move outputs), for every native tool and before any state is made: the pin is its own refusal, the rest
                    // is a denied argument.
                    if let Some(problem) = rustright_policy::native_adapters::native_call_problem(&spec.tool, cwd, caller) {
                        let code = if problem.pin_required { rustright_policy::adapter::RK_ADAPTER_PIN_REQUIRED } else { rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED };
                        return Err(coded(code, problem.message));
                    }
                    // A call that owns no state (xcodegen without `--use-cache`) needs no managed output directory.
                    if rustright_policy::native_adapters::native_state_needed(&spec.tool, caller) {
                        let output = output_dir.as_deref().ok_or_else(|| denied(format!("a snapshot-bound {} call needs the managed output directory", spec.tool)))?;
                        let root = std::fs::canonicalize(&snapshot).map_err(|e| denied(format!("the snapshot cannot be resolved: {e}")))?;
                        let real_cwd = std::fs::canonicalize(cwd).map_err(|e| denied(format!("the working directory cannot be resolved: {e}")))?;
                        let relative = real_cwd.strip_prefix(&root).map_err(|_| denied("the working directory is not inside the snapshot".into()))?;
                        let state = rustright_policy::native_adapters::native_output_dir(output, &spec.tool, relative);
                        native_output = Some((spec.tool.clone(), state));
                    }
                }
            }
            if let (Some((_, dir)), Some(output)) = (&native_output, output_dir.as_deref()) {
                std::fs::create_dir_all(dir).map_err(|e| coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: native output {}: {e}", dir.display())))?;
                let (resolved, output) = (std::fs::canonicalize(dir), std::fs::canonicalize(output));
                if !matches!((&resolved, &output), (Ok(dir), Ok(output)) if dir.starts_with(output) && dir != output) {
                    return Err(coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: native output {} is not inside the managed output", dir.display())));
                }
            }
            if let (Some(dir), Some(output)) = (&swift_scratch, output_dir.as_deref()) {
                std::fs::create_dir_all(dir).map_err(|e| coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: swiftpm scratch {}: {e}", dir.display())))?;
                let (resolved, output) = (std::fs::canonicalize(dir), std::fs::canonicalize(output));
                if !matches!((&resolved, &output), (Ok(dir), Ok(output)) if dir.starts_with(output) && dir != output) {
                    return Err(coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: swiftpm scratch {} is not inside the managed output", dir.display())));
                }
            }
        }
        if let Some((tool, state)) = native_output {
            let before = spawn_argv.clone();
            let caller_from = adapter.as_ref().map_or(0, |(_, spec)| spec.args_prefix.len() + usize::from(spec.script.is_some()));
            // RR-NATIVE (RA-07, RA-09): the broker rewrites the caller's words into the one managed call (every write under this job's managed state, the build
            // tree and install tree of CMake and the DerivedData/archive/export/result bundle of Xcode included, not appended flags alone), prepares what it names
            // (directories, the Gradle output init script) and maps the outputs it owns into the receipt. A call that cannot be given that form is refused here,
            // before any process: there is no generic spawn for a compiler-capable native phase.
            let denied = |message: String| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, message);
            let layout = rustright_policy::native_adapters::NativeLayout::new(&state, &native_run_token(&id)).map_err(denied)?;
            let call = rustright_policy::native_adapters::managed_call(&tool, spawn_argv.get(caller_from..).unwrap_or(&[]), &layout).map_err(denied)?;
            prepare_native_call(&call, &state).map_err(|message| coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: native call {tool}: {message}")))?;
            spawn_argv.truncate(caller_from);
            spawn_argv.extend(call.argv.iter().cloned());
            if let Some(record) = transformation("native-output", "the broker keeps the native build tool's state in the job's managed output, not where the caller names", &before, &spawn_argv) {
                lock(job).transformations.push(record);
            }
            // What really runs and what it may write, bound in the signed `executable` (its `argv` leaves the signed payload, `effectiveArgv` carries it) and
            // mirrored in the receipt: roles and absolute paths under the managed state, nothing the caller named.
            let outputs: Vec<Value> = call.outputs.iter().map(|output| json!({ "role": output.role, "path": output.path.to_string_lossy() })).collect();
            if let Some(executable) = lock(job).executable.as_mut() {
                executable["argv"] = json!(spawn_argv);
                executable["managedOutputs"] = json!({ "tool": tool, "state": state.to_string_lossy(), "outputs": outputs });
            }
        }
        if let Some(dir) = swift_scratch {
            let before = spawn_argv.clone();
            spawn_argv.extend(["--scratch-path".to_owned(), dir.to_string_lossy().into_owned()]);
            if let Some(record) = transformation("swiftpm-scratch", "the broker keeps SwiftPM's build state in the job's managed output, not the snapshot", &before, &spawn_argv) {
                lock(job).transformations.push(record);
            }
            if let Some(executable) = lock(job).executable.as_mut() {
                executable["argv"] = json!(spawn_argv);
            }
        }
        // Interface item 21: a compiling Cargo root (and, item 32, a compiling adapter or native root) joins the host's compile-token pool, and Cargo hands it on to the rustc and build scripts it
        // runs. A nested call (Cargo's rustc, through the shim) already carries the pool's `CARGO_MAKEFLAGS`; either way the child inherits
        // the pool's descriptors on Unix.
        if let Some(pool) = self.tokens.as_ref().filter(|_| pooled_root) {
            environment.insert("CARGO_MAKEFLAGS".into(), pool.makeflags());
        }
        // `defaults.windowsLinker = rust-lld`: a Cargo root links the host's MSVC target with the toolchain's own rust-lld (next to its
        // cargo, in `lib/rustlib/<host>/bin`), not MSVC's link.exe. A nested call inherits it from its root.
        if cfg!(windows) && !nested && shim == "cargo" && self.config.defaults.windows_linker.as_deref() == Some("rust-lld") {
            let host = "x86_64-pc-windows-msvc";
            if let Some(toolchain) = Path::new(&tool_path).parent().and_then(Path::parent) {
                let lld = toolchain.join("lib").join("rustlib").join(host).join("bin").join("rust-lld.exe");
                if lld.is_file() {
                    environment.insert("CARGO_TARGET_X86_64_PC_WINDOWS_MSVC_LINKER".into(), lld.to_string_lossy().into_owned());
                }
            }
        }
        let inherit_fds = self.tokens.as_ref().filter(|pool| environment.get("CARGO_MAKEFLAGS").is_some_and(|flags| pool.named_by(flags))).map(|pool| pool.inherited_fds()).unwrap_or_default();
        let mut spec = SpawnSpec { program: tool_path, args: spawn_argv, cwd: spawn_cwd, env: environment, stdin: lock(job).credential.take().map(|token| format!("{token}\n")), inherit_fds };
        if !nested && shim == "cargo" && capability.compile {
            lock(job).attribution = Some(Attribution::new());
        }
        let grace = Duration::from_millis(self.config.bounds.process_grace_ms.unwrap_or(5_000).max(1));
        let stall_quiet = self.config.bounds.stall_quiet_ms.unwrap_or(900_000);
        let stall_kill = self.config.bounds.stall_kill_ms.unwrap_or(2_700_000);
        // Every `min(heartbeat, STALL_SAMPLE_MS)` while stall watching is on, else the heartbeat.
        let heartbeat_ms = self.config.bounds.heartbeat_interval_ms.unwrap_or(DEFAULT_HEARTBEAT_MS).max(MIN_HEARTBEAT_MS);
        let sample_every = Duration::from_millis(if stall_quiet > 0 { heartbeat_ms.min(STALL_SAMPLE_MS) } else { heartbeat_ms });
        let sample_every_ms = u64::try_from(sample_every.as_millis()).unwrap_or(u64::MAX);
        // The first seconds of a job are also read every 250 ms (`sampling`), so a job that ends in a second still reports a peak; then the steady interval alone.
        let sample_plan = super::super::sampling::SamplePlan::new(sample_every_ms);
        {
            let mut live = lock(job);
            live.sample_every_ms = sample_every_ms;
            live.fast_sample_every_ms = sample_plan.fast_every_ms;
            live.fast_sample_window_ms = sample_plan.fast_window_ms;
        }
        // ADR-0002: one lock-wait record per job. Only a costed root lends; a nested job rides on its
        // root's permit and never does.
        {
            let mut live = lock(job);
            let costed = permit.as_ref().and_then(Permit::granted_units).is_some_and(|units| units > 0);
            if live.parent_id.is_none() && costed {
                let scheduler = &self.config.scheduler;
                let reason = super::super::admission::lend_ineligibility(scheduler, live.capability.command.as_deref());
                live.lock_wait_units = Some(LockWaitUnits::new(scheduler.lock_wait_return_after_ms, scheduler.lock_wait_lend_max_units, reason));
            }
        }
        // The implicit root token was acquired atomically with scheduler admission & stays held through tree exit.
        let (exit, reap) = {
            // The cancel flag is checked again immediately before spawn: a cancel that landed during any step above
            // must not start a process.
            if cancel_now(&cancel_rx) {
                return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
            }
            let queue_limit = lock(job).output_limit.max(1);
            // Every byte is recorded (count, digest, windows, log file) as the child produces it; the queue only
            // thins what is streamed live, so a stalled consumer never costs the receipt or the log any output.
            let tap: super::super::ports::OutputTap = {
                let (job, clock) = (job.clone(), self.clock.clone());
                Arc::new(move |stream, data: &[u8]| lock(&job).record_output(stream, data, clock.now_ms()))
            };
            let (event_tx, mut event_rx) = process_events_tapped(queue_limit, Some(tap));
            let mut dropped_seen: u64 = 0;
            if !nested {
                self.journal_mark_started(&id)?;
            }
            // Gate owns lock across queue, run & tests. Refuse loss/replacement immediately before each spawn.
            let gate_binding = { lock(job).gate_binding.clone() };
            if let Some(binding) = &gate_binding {
                // A job that was queued when another job's reap went pending is not failed for it: it waits here, bounded, while the pending
                // tree is read again, and only a tree that still cannot be proven gone after that refuses the spawn, naming the job that holds
                // it (rustright#241). A refusal at once would fail every row queued behind one unproven job within seconds.
                if !self.journal.recovered.load(Ordering::SeqCst) {
                    if !self.reopen_before_spawn().await {
                        return Err(coded("RK_RECOVERY_PENDING", format!("unresolved owned process blocks further execution: {}", self.recovery_pending_text())));
                    }
                    // A cancel that landed during the wait must not start a process.
                    if cancel_now(&cancel_rx) {
                        return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
                    }
                }
                if nested {
                    binding.recheck_owner()?;
                } else {
                    binding.recheck()?;
                }
                if !nested || (shim == "cargo" && Path::new(&spec.cwd).starts_with(&binding.snapshot)) {
                    binding.check_paths(Path::new(&spec.cwd), if adapter.is_none() { &spec.args } else { &[] }, binding.output_dir.as_deref())?;
                }
            }
            // A spawn can fail after creating a held tree. Until its identity or confirmed cleanup is
            // known, null ownership must not become a receipt claiming that no process existed.
            lock(job).spawn_unconfirmed = true;
            let mut running: Box<dyn RunningProcess> = match self.runner.spawn(&spec, event_tx) {
                Ok(running) => running,
                Err(error) => {
                    if matches!(error.code.map(|code| code.as_str()), Some(super::super::ports::SPAWN_FAILED | super::super::ports::SPAWN_HELD_REAPED | super::super::ports::CONTAINMENT_UNAVAILABLE)) {
                        lock(job).spawn_unconfirmed = false;
                    }
                    return Err(error);
                }
            };
            spec.stdin = None;
            // The process exists; what follows (ownership persisted, then release) is timed apart from the spawn call.
            {
                let at = self.now();
                lock(job).enter_step("ownership-persist", at);
            }
            let identity = running.identity();
            // Journaled before the tree runs, so a broker that crashes from here on leaves a record the next one ends it by.
            // The job's coalition, while its first root is held at its gate (rustright#186 decision 2).
            if lock(job).job_coalition.is_none() {
                let coalition = rustright_process::job_coalition(identity.pid, identity.start_time_ms);
                lock(job).job_coalition = coalition;
            }
            let mut ownership = json!({ "pid": identity.pid, "startTimeMs": identity.start_time_ms, "processGroupId": identity.pid });
            // The kernel identity read at spawn travels with the record, so a restarted broker can check it before it signals the tree.
            if let (Some(native), Some(record)) = (identity.native, ownership.as_object_mut()) {
                record.insert("native".into(), json!(native));
            }
            // Retain identity even if persisting it fails: error finalization must prove this held tree gone.
            {
                let mut live = lock(job);
                live.process_ownership = Some(ownership.clone());
                live.spawn_unconfirmed = false;
            }
            let started_at = self.now();
            // A nested job runs under its parent; the parent already holds the workspace as its active root.
            let nested = lock(job).parent_id.is_some();
            let state_root = lock(job).state_root();
            // Everything that can fail between the spawn and the release. The tree is held at its start gate (Unix shell,
            // Windows suspended child) and has run nothing until `release` succeeds.
            let persisted: RkResult<()> = (|| {
                if !nested {
                    self.journal_record_process(&id, identity)?;
                }
                let gate_binding = { lock(job).gate_binding.clone() };
                if let Some(binding) = &gate_binding {
                    if !self.journal.recovered.load(Ordering::SeqCst) {
                        return Err(coded("RK_RECOVERY_PENDING", "unresolved owned process blocks child release"));
                    }
                    if nested {
                        binding.recheck_owner()?;
                    } else {
                        binding.recheck()?;
                    }
                }
                lock(job).process_ownership = Some(ownership.clone());
                if let (Some(ws), true, false) = (state_root.as_deref(), capability.artifact_write, nested) {
                    self.state.mark_running(Path::new(ws), &id, Some(ownership.clone()), Some(json!(lock(job).command.clone())))?;
                }
                // START is sent only after ownership is persisted.
                running.release()
            })();
            if let Err(error) = persisted {
                // Stop the held tree explicitly; execute rechecks its recorded identity before terminal persistence.
                let (_held, _report) = terminate_async(running, grace).await;
                return Err(error);
            }
            {
                let mut live = lock(job);
                live.state = JobState::Running;
                live.phase = "RUNNING";
                live.started_at.get_or_insert(started_at);
                live.process_ownership = Some(ownership.clone());
            }
            self.log(json!({ "type": "STARTED", "id": id, "pid": identity.pid, "workspace": workspace_root, "generation": workspace.as_ref().map(|w| w.layout.generation) }));
            if !nested && capability.compile {
                self.arm_compile_time_limits(job, &capability);
            }
            {
                let at = self.now();
                lock(job).enter_step("running", at);
            }

            let mut exit: Option<(Option<i32>, Option<i32>)> = None;
            let mut resident = false;
            let mut resident_tail = String::new();
            let mut test_tail = String::new();
            let mut tick = tokio::time::interval(sample_every);
            tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            // The fast phase of the sampler: from the start of the process, until its window ends (or the job does).
            let sampling_began = tokio::time::Instant::now();
            let mut fast_tick = sample_plan.has_fast_phase().then(|| {
                let mut fast = tokio::time::interval(Duration::from_millis(sample_plan.fast_every_ms));
                fast.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
                fast
            });
            let mut reaped_early: Option<ReapReport> = None;
            // ADR-0002: a root blocked on a Cargo lock for `lockWaitReturnAfterMs` lends its units back, only while it
            // compiles (Sage C3): after the first `Finished` a lock line comes from a nested cargo its tests run, and the
            // root keeps its units.
            let lend_after_ms = self.config.scheduler.lock_wait_return_after_ms;
            let may_lend = lock(job).lock_wait_units.as_ref().is_some_and(LockWaitUnits::eligible);
            let mut json_tail = String::new();
            if cancel_now(&cancel_rx) {
                // A cancel requested before the subscription above is never observed as a change.
                let (returned, report) = terminate_async(running, grace).await;
                running = returned;
                reaped_early = Some(report);
            }
            // The first reading is taken here, once, not left to the interval's first tick: that tick raced the process's exit event in the one `select!`
            // below, so a job that exited at once could be reaped before any reading and carry none (and the run's reading count varied from run to run).
            // `interval` completes its first tick immediately; it is consumed so the loop does not read twice at the start.
            if reaped_early.is_none() {
                tick.tick().await;
                let (returned, sampled, free) = sample_async(running, self.free_space.clone(), self.config.broker.external_root.path.clone()).await;
                running = returned;
                self.sample(job, floor, stall_quiet, stall_kill, sampled, free);
                // The first tick of the fast interval is the reading just taken.
                if let Some(fast) = fast_tick.as_mut() {
                    fast.tick().await;
                }
            }
            loop {
                if reaped_early.as_ref().is_some_and(|r| !r.reaped) {
                    break;
                }
                tokio::select! {
                    event = event_rx.recv() => match event {
                        Some(ProcessEvent::Output(stream, data)) => {
                            let text = String::from_utf8_lossy(&data).into_owned();
                            let now = self.now();
                            // Let watchers run between chunks: a hot consumer must not starve a reader on a
                            // shared runtime thread into overflowing its bounded queue.
                            tokio::task::yield_now().await;
                            let stream_name = match stream { StreamKind::Stdout => "STDOUT", StreamKind::Stderr => "STDERR" };
                            self.note_output_drops(job, &event_rx, &mut dropped_seen);
                            let mut lock_wait_began = false;
                            let mut reclaim = false;
                            {
                                let mut live = lock(job);
                                live.last_output_at = Some(now);
                                match cargo_lock_signal(&text) {
                                    LockSignal::Waiting(step) => lock_wait_began = live.begin_lock_wait(step, now),
                                    LockSignal::Resumed => {
                                        reclaim = live.close_lock_wait_units(now);
                                        live.end_lock_wait(now);
                                    }
                                    LockSignal::None => {}
                                }
                                // Cargo's completion line ends lock-wait lending.
                                // Cargo writes it to stderr; scanning stops at the first one, so a later `Finished` (a nested
                                // cargo a test runs) cannot move the start.
                                // With `--message-format=json` the same moment is the `build-finished` message on stdout; the
                                // first of the two wins (Sage C7).
                                let tracked = live.lock_wait_units.is_some();
                                if tracked && live.compile_finished_at.is_none() {
                                    let tail = if stream == StreamKind::Stderr { &mut test_tail } else { &mut json_tail };
                                    tail.push_str(&text);
                                    keep_tail(tail, 4 * 1024);
                                    let finished = if stream == StreamKind::Stderr {
                                        super::super::cargo_output::compile_finished(tail)
                                    } else {
                                        super::super::cargo_output::build_finished_json(tail)
                                    };
                                    if finished {
                                        live.compile_finished_at = Some(now);
                                    }
                                }
                                // Standard output carries the cargo JSON stream; standard error carries Cargo's `Compiling <name> v<version>` lines
                                // (B05). The two are separate streams here (`StreamKind`), never one merged stream, and each is fed to the same attribution.
                                if let Some(attribution) = live.attribution.as_mut() {
                                    if stream == StreamKind::Stdout {
                                        attribution.feed(&text);
                                    } else {
                                        attribution.feed_stderr(&text);
                                    }
                                }
                            }
                            if reclaim {
                                // With no job locked: the scheduler takes its own lock.
                                self.reclaim_lock_wait_units(job, permit.as_ref(), now);
                            }
                            if lock_wait_began {
                                // Looked up with no job locked: it reads the other jobs one at a time.
                                self.refresh_lock_holders(job);
                            }
                            self.clear_stall(job, "output", None);
                            if !text.is_empty() {
                                lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": stream_name, "data": text } }));
                            }
                            if stream == StreamKind::Stderr && capability.resident_after_build && !resident {
                                resident_tail.push_str(&text);
                                keep_tail(&mut resident_tail, 16 * 1024);
                                if is_resident_marker(&resident_tail) {
                                    resident = true;
                                    let ws_root = lock(job).state_root().unwrap_or_default();
                                    let updated = self.state.mark_resident(Path::new(&ws_root), &id);
                                    match updated {
                                        Ok(_) => {
                                            // The build permit is released at Cargo's executable-start event.
                                            let at = self.now();
                                            lock(job).resident_at = Some(at);
                                            lock(job).state = JobState::Resident;
                                            // A lend still open goes with the permit: close its record here, so the exit does
                                            // not report it as lent until the app ends (Oracle N2-1).
                                            if let Some(record) = lock(job).lock_wait_units.as_mut() {
                                                if let Some(lent_at) = record.lent_since.take() {
                                                    record.lent_ms += at.saturating_sub(lent_at);
                                                }
                                            }
                                            permit.take();
                                            lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "RESIDENT", "at": iso(at), "buildLaneReleased": true } }));
                                            self.log(json!({ "type": "RESIDENT", "id": id, "at": iso(at), "workspace": ws_root, "buildLaneReleased": true }));
                                        }
                                        Err(error) => self.log(json!({ "type": "RESIDENT_TRANSITION_FAILED", "id": id, "error": error.message })),
                                    }
                                }
                            }
                        }
                        Some(ProcessEvent::Exited { code, signal, stdio_held_open }) => {
                            self.note_output_drops(job, &event_rx, &mut dropped_seen);
                            if stdio_held_open {
                                self.log(json!({
                                    "type": "STDIO_HELD_OPEN_AFTER_EXIT",
                                    "id": id,
                                    "pid": running.identity().pid,
                                    "drainMs": super::super::contained::STDIO_DRAIN.as_millis() as u64,
                                }));
                            }
                            exit = Some((code, signal));
                            break;
                        }
                        None => break,
                    },
                    _ = cancel_rx.changed() => {
                        if cancel_now(&cancel_rx) {
                            let (returned, report) = terminate_async(running, grace).await;
                            running = returned;
                            let reaped = report.reaped;
                            reaped_early = Some(report);
                            if !reaped {
                                break;
                            }
                        }
                    }
                    _ = async {
                        match fast_tick.as_mut() {
                            Some(fast) => {
                                fast.tick().await;
                            }
                            None => std::future::pending::<()>().await,
                        }
                    } => {
                        // A fast reading (`sampling`): only the tree's resources, off the worker; the window's end retires the interval.
                        if !sample_plan.fast_phase_open(u64::try_from(sampling_began.elapsed().as_millis()).unwrap_or(u64::MAX)) {
                            fast_tick = None;
                        } else {
                            let (returned, sampled) = sample_resources_async(running).await;
                            running = returned;
                            self.sample_fast(job, sampled);
                        }
                    }
                    _ = tick.tick() => {
                        // Reading the tree's resources and the volume's free space is blocking work: off the worker.
                        let (returned, sampled, free) = sample_async(running, self.free_space.clone(), self.config.broker.external_root.path.clone()).await;
                        running = returned;
                        // E2E L2-03: the root may be gone while a descendant holds its output open; its test run is over.
                        if running.root_exited() {
                            let at = self.now();
                            lock(job).root_exited_at.get_or_insert(at);
                        }
                        self.sample(job, floor, stall_quiet, stall_kill, sampled, free);
                        // A long wait outlives the job that was holding the lock when it began.
                        if lock(job).lock_wait.is_some() {
                            self.refresh_lock_holders(job);
                        }
                        if may_lend {
                            self.lend_lock_wait_units(job, permit.as_ref(), lend_after_ms);
                        }
                    }
                }
            }
            let ended_while_lent = {
                let mut live = lock(job);
                // A process that ends while lending: the permit may live on (a retry, an index refresh), so the units are
                // taken back here and the scheduler never stays lent without a record saying so (R2-2).
                let lent = live.close_lock_wait_units(self.now());
                if lent {
                    if let Some(record) = live.lock_wait_units.as_mut() {
                        record.ended_while_lent = true;
                    }
                }
                live.finish_lock_wait(self.now());
                live.phase = "FINALIZING";
                live.enter_step("process-exit", self.now());
                // B04: the moment the exit-to-release phases below are measured from.
                live.process_exit_at.get_or_insert(self.now());
                lent
            };
            self.log_step(job, "process-exit");
            if ended_while_lent {
                // With no job locked. Nothing resumed, so the over-commit is not this root's reclaim figure.
                if let Some(over_budget) = permit.as_ref().and_then(Permit::reclaim_units) {
                    self.log_lock_wait_reclaim(job, over_budget, self.now(), true);
                }
            }
            let mut reap = match reaped_early {
                Some(report) => report,
                None => terminate_async(running, grace).await.1,
            };
            // B04: the root's tree is proven reaped (or not) here.
            lock(job).reap_proof_at = Some(self.now());
            if !self.stop_reset_children(job, grace).await {
                reap.status = ReapState::ReapPending;
                reap.reaped = false;
                reap.reason = Some("nested-job-reap-unconfirmed".to_owned());
            }
            self.note_survivors(job, identity).await;
            // Close nested admission once the tree has stopped & its survivor census finishes.
            // finish seals again for a root that never reached this point.
            if !nested {
                lock(job).nested_sealed = true;
            }
            (exit, reap)
        };
        {
            let at = self.now();
            lock(job).enter_step("cache-finish", at);
        }
        self.log_step(job, "cache-finish");
        let cache_result = match &prepared {
            Some(prepared) => Some(self.cache_finish(job, prepared.clone()).await),
            // Delegated work reports the cache its root admitted.
            None if nested => Some(json!({ "mode": "sccache-inherited", "status": "OK", "delta": null })),
            None => None,
        };
        lock(job).cache_finish_at = Some(self.now());
        let (code, signal) = exit.unwrap_or((None, None));
        let (status, reason, exit_code) = Self::exit_outcome(job, code);
        lock(job).cache_result_hint = cache_result.clone();
        // B03: the app's next job must not wait for this job's evidence, snapshot verification, receipt and persist. Once the tree is proven gone and the
        // cache sample is taken, the scheduler permit (the app's exclusive class, the lane slot, the budget) and the compile token are released and the
        // workspace's active-writer marker cleared (the next job's `mark_running` refuses while it is set). The job stays in the job table
        // as FINALIZING with no terminal state, so every reader that asks "is anything live?" of the table still counts it.
        // A job whose receipt hashes build outputs (an attested root's boundary walk and output digests, a compile-only test run's executables) reads
        // them here first, while the permit still keeps the app's next job off those files; `finish` then signs what was read. Every gate job is
        // attested, so holding the permit through `finish` instead made each app's next job wait for the snapshot check, the receipt and the persist
        // (Dell, 2026-12-01, Pulse 802352a8: `permitReleasedAt` null on 29 of 29 cargo jobs, 289 s idle between them).
        if !nested && permit.is_some() {
            let (keep_for_hashing, proven_gone, state_root, artifact_write, compile_root) = {
                let live = lock(job);
                (
                    live.attestation.is_some() || live.boundary.is_some() || (status == JobState::Succeeded && super::finish_impl::compile_only_cargo_test(&live.shim, &live.invoke_argv)),
                    !live.spawn_unconfirmed && live.survivor_scan.tree_stopped(),
                    live.state_root(),
                    live.capability.artifact_write,
                    live.shim == "cargo" && live.capability.compile,
                )
            };
            if proven_gone && reap.is_complete() {
                if keep_for_hashing {
                    self.hash_before_release(job, status, &reap).await;
                }
                // The writer marker first: if it cannot be cleared the permit stays, as before, rather than let the next job fail on it.
                let writer_cleared = match state_root.filter(|_| artifact_write) {
                    Some(root) => {
                        let (inner, writer_id) = (self.clone(), id.clone());
                        match tokio::task::spawn_blocking(move || inner.state.release_writer(Path::new(&root), &writer_id)).await {
                            Ok(Ok(())) => true,
                            Ok(Err(error)) => {
                                self.log(json!({ "type": "PERMIT_RELEASE_DEFERRED", "id": id, "reason": "workspace writer could not be released", "error": error.message }));
                                false
                            }
                            Err(error) => {
                                self.log(json!({ "type": "PERMIT_RELEASE_DEFERRED", "id": id, "reason": "workspace writer release task failed", "error": error.to_string() }));
                                false
                            }
                        }
                    }
                    None => true,
                };
                if writer_cleared {
                    // The toolchain a receipt names is the one the job ran under: read it while the permit still excludes a toolchain write.
                    if compile_root {
                        let identity = self.checked_toolchain_identity();
                        lock(job).toolchain_identity_early = Some(identity);
                    }
                    let released_at = self.now();
                    drop(permit.take());
                    drop(_root_token);
                    lock(job).scheduler.permit_released_at = Some(released_at);
                    self.mark_step(job, "permit-release");
                }
            }
        }
        // The process has ended and its tree is proven gone: a client that asked to return at exit (`RUSTRIGHT_RETURN_AT_EXIT`) may leave
        // now with this exit status; the snapshot check, receipt and persist below still run, and the receipt is read later by id. A
        // FINALIZING job is never cancelled for a gone client (`cancel_if_abandoned`).
        let tree_gone = {
            let live = lock(job);
            !live.spawn_unconfirmed && live.survivor_scan.tree_stopped()
        };
        if !nested && tree_gone && reap.is_complete() {
            let event = json!({ "type": "EXITED", "id": id, "exitCode": exit_code, "status": status.wire(), "receiptPending": true });
            lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event }));
        }
        let error = None;
        self.finish(job, status, Details { exit_code, signal, reason, error, reap: Some(reap) }).await;
        Ok(())
    }

    /// Measures the job's cache reuse and releases its admission. The measurement is a stats RPC: it waits at most
    /// [`CACHE_FINISH_WAIT`], after which the receipt records `NOT_MEASURED` and the admission is still released
    /// (the queued call completes on its own thread). Never delays the job's terminal state past that bound.
    pub(super) async fn cache_finish(&self, job: &Arc<Mutex<Job>>, prepared: Prepared) -> Value {
        // The job hands its admission over to this call: `release_job_resources` must not release it again.
        lock(job).cache_prepared = None;
        let job_id = prepared.job_id.clone();
        let finish = self.cache.call_always(CACHE_FINISH_WAIT, move |cache| cache.finish(&prepared)).await;
        self.drain_cache_events();
        match finish {
            Ok(finish) => serde_json::to_value(&finish).unwrap_or(Value::Null),
            Err(wait) => {
                if let Some(job_id) = job_id {
                    // `finish` is queued and will run when the cache frees up; this release is a belt for a panicked call.
                    self.cache.spawn_always(move |cache| cache.release_job(&job_id));
                }
                json!({
                    "mode": "sccache",
                    "status": "NOT_MEASURED",
                    "healthStatus": "DEGRADED",
                    "reason": format!("cache-finish-{}", match wait { CacheWait::Cancelled => "cancelled", CacheWait::TimedOut => "timeout", CacheWait::Failed(_) => "failed" }),
                    "reuse": null,
                    "delta": null,
                    "strictNoFallback": true,
                })
            }
        }
    }
}

/// GB-114: the broker-owned empty file a job's git reads as its global configuration, `<base>/global/git-sealed/empty`. It lives on the data
/// volume (the job's sandbox denies the user temp directory) and the job only reads it. A directory or file that is a link, a file that is not
/// empty, or one that cannot be made refuses the job: a seal that cannot be applied is an error, never a skipped step.
fn sealed_git_config(dir: &std::path::Path) -> RkResult<std::path::PathBuf> {
    let refuse = |what: String| RkError::new(format!("RK_GIT_SEAL: {what}; the job's git configuration cannot be sealed (GB-114)"));
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        let mut builder = std::fs::DirBuilder::new();
        builder.recursive(true).mode(0o700);
        builder.create(dir).map_err(|e| refuse(format!("{} cannot be created: {e}", dir.display())))?;
    }
    #[cfg(not(unix))]
    std::fs::create_dir_all(dir).map_err(|e| refuse(format!("{} cannot be created: {e}", dir.display())))?;
    let dir_meta = std::fs::symlink_metadata(dir).map_err(|e| refuse(format!("{}: {e}", dir.display())))?;
    if crate::job_service::snapshot_paths::is_link(&dir_meta) || !dir_meta.is_dir() {
        return Err(refuse(format!("{} is not a plain directory", dir.display())));
    }
    let file = dir.join("empty");
    if std::fs::symlink_metadata(&file).is_err() {
        std::fs::write(&file, b"").map_err(|e| refuse(format!("{} cannot be written: {e}", file.display())))?;
    }
    let meta = std::fs::symlink_metadata(&file).map_err(|e| refuse(format!("{}: {e}", file.display())))?;
    if crate::job_service::snapshot_paths::is_link(&meta) || !meta.is_file() || meta.len() != 0 {
        return Err(refuse(format!("{} is not an empty plain file", file.display())));
    }
    Ok(file)
}

#[cfg(test)]
mod owner_recheck_tests {
    use super::*;

    fn err(code: &'static str, msg: &str) -> RkError {
        coded(code, msg)
    }

    #[test]
    fn five_consecutive_verified_failures_required_to_cancel() {
        let mut tracker = OwnerRecheckTracker::default();
        for streak in 1..OWNER_RECHECK_CONSECUTIVE_FAILURES {
            assert_eq!(
                tracker.observe(Ok(Err(err("RK_SNAPSHOT_LOCK", "snapshot lock changed or its owning process exited/reused its PID")))),
                OwnerRecheckDecision::Keep { streak, observed: Some("RK_SNAPSHOT_LOCK: snapshot lock changed or its owning process exited/reused its PID".into()), transient: false }
            );
        }
        assert_eq!(
            tracker.observe(Ok(Err(err("RK_SNAPSHOT_LOCK", "snapshot lock changed or its owning process exited/reused its PID")))),
            OwnerRecheckDecision::Cancel { streak: OWNER_RECHECK_CONSECUTIVE_FAILURES, observed: "RK_SNAPSHOT_LOCK: snapshot lock changed or its owning process exited/reused its PID".into() }
        );
    }

    #[test]
    fn ok_and_transient_unreadable_errors_reset_streak_and_never_cancel() {
        let mut tracker = OwnerRecheckTracker::default();
        for _ in 0..4 {
            assert!(matches!(
                tracker.observe(Ok(Err(err("RK_SNAPSHOT_LOCK", "snapshot lock changed or its owning process exited/reused its PID")))),
                OwnerRecheckDecision::Keep { transient: false, .. }
            ));
        }
        assert_eq!(tracker.observe(Ok(Ok(()))), OwnerRecheckDecision::Keep { streak: 0, observed: None, transient: false });
        for _ in 0..4 {
            assert!(matches!(
                tracker.observe(Ok(Err(err("RK_SNAPSHOT_LOCK", "snapshot lock changed or its owning process exited/reused its PID")))),
                OwnerRecheckDecision::Keep { transient: false, .. }
            ));
        }
        for _ in 0..10 {
            assert!(matches!(tracker.observe(Ok(Err(err("RK_SNAPSHOT_LOCK", "D:\\lock.json: permission denied sharing violation")))), OwnerRecheckDecision::Keep { streak: 0, transient: true, .. }));
        }
        assert!(matches!(tracker.observe(Err("task cancelled".into())), OwnerRecheckDecision::Keep { streak: 0, transient: true, .. }));
    }
}
