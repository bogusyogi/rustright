//! Stages of `run`: the pre-spawn gates and rewrites, the cache and native admissions, and the post-exit checks.
//! Each is a block of `run` moved out whole; none holds a lock across a call boundary. A child of `service` so it reaches `Inner`.

use super::finish_impl::compile_only_cargo_test;
use super::*;

/// GB-119: what [`Inner::start_native_prefetch`] needs to know about the job before it queues.
pub(super) struct NativePrefetchInputs<'a> {
    pub(super) shim: &'a str,
    pub(super) capability: &'a rustright_policy::CommandClassification,
    pub(super) nested: bool,
    pub(super) workspace_root: Option<&'a str>,
    pub(super) target: Option<&'a str>,
    pub(super) argv: &'a [String],
}

impl Inner {
    // The scheduler's heartbeat sink for one job: queue position and blockers reach watchers as `HEARTBEAT`, and a long wait behind one blocker as `BLOCKED_BY`.
    pub(super) fn heartbeat_sink(self: &Arc<Self>, job: &Arc<Mutex<Job>>, id: &str) -> Arc<dyn Fn(rustright_scheduler::Heartbeat) + Send + Sync> {
        let (job, id) = (job.clone(), id.to_owned());
        let blocked_watch = Arc::new(Mutex::new(BlockedWatch::default()));
        let weak_inner = Arc::downgrade(self);
        Arc::new(move |beat: rustright_scheduler::Heartbeat| {
            let blockers: Vec<Value> = beat.blockers.iter().map(|b| json!({ "id": b.id, "reason": b.reason })).collect();
            // BR26: a queued job held behind one blocker for BLOCKED_BY_AFTER_MS is named by BLOCKED_BY, and again every
            // such period. This runs before the dedup below, so a repeat is never suppressed as an unchanged heartbeat.
            let first = beat.blockers.first().map(|b| b.id.clone());
            let blocked = {
                let mut watch = lock(&blocked_watch);
                match (beat.state == rustright_scheduler::HeartbeatState::Queued, first) {
                    (true, Some(blocker)) => {
                        let since = match &watch.blocker {
                            Some((held, since)) if *held == blocker => *since,
                            _ => {
                                watch.blocker = Some((blocker.clone(), beat.at_ms));
                                watch.reported_at = None;
                                beat.at_ms
                            }
                        };
                        let age = beat.at_ms.saturating_sub(since);
                        let due = age >= BLOCKED_BY_AFTER_MS && watch.reported_at.is_none_or(|at| beat.at_ms.saturating_sub(at) >= BLOCKED_BY_AFTER_MS);
                        if due {
                            watch.reported_at = Some(beat.at_ms);
                            Some((blocker, age))
                        } else {
                            None
                        }
                    }
                    _ => {
                        watch.blocker = None;
                        watch.reported_at = None;
                        if let Some(inner) = weak_inner.upgrade() {
                            lock(&inner.stale_blockers).remove(&id);
                        }
                        None
                    }
                }
            };
            if let Some((blocker, age)) = blocked {
                let command = lock(&job).command.clone();
                let event = json!({ "type": "BLOCKED_BY", "id": id, "blockerId": blocker, "command": command, "ageMs": age });
                lock(&job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
                if let Some(inner) = weak_inner.upgrade() {
                    lock(&inner.stale_blockers).insert(id.clone(), json!({ "id": id, "blockerId": blocker, "command": command, "ageMs": age }));
                    // This runs inside the scheduler's lock (a heartbeat), and the log writes and rotates a file: the write goes to a blocking
                    // thread so a slow disk never holds up the scheduler (audit F09). Without a runtime it is written here, as before.
                    match tokio::runtime::Handle::try_current() {
                        Ok(handle) => drop(handle.spawn_blocking(move || inner.log(event))),
                        Err(_) => inner.log(event),
                    }
                }
            }
            let mut live = lock(&job);
            let key = (beat.position, blockers.clone());
            if beat.state == rustright_scheduler::HeartbeatState::Queued && live.last_heartbeat.as_ref() == Some(&key) {
                return;
            }
            live.last_heartbeat = Some(key);
            let state = match beat.state {
                rustright_scheduler::HeartbeatState::Queued => "QUEUED",
                rustright_scheduler::HeartbeatState::Active => "ACTIVE",
            };
            live.publish(json!({
                "type": "JOB_EVENT",
                "id": id,
                "event": { "type": "HEARTBEAT", "state": state, "lane": beat.lane.wire(), "position": beat.position, "at": iso(beat.at_ms), "blockers": blockers },
            }));
        })
    }

    // The broker's rewrites of the request's argv (target pinning, every-failure, compiler output, nested target, release profile, compile-only tests), each recorded in the job's `transformations`.
    #[allow(clippy::too_many_arguments)]
    pub(super) fn transform_invoke_argv(
        &self,
        job: &Arc<Mutex<Job>>,
        argv: Vec<String>,
        shim: &str,
        capability: &rustright_policy::CommandClassification,
        workspace: &Option<Workspace>,
        target: &Option<String>,
        nested: bool,
    ) -> RkResult<(Vec<String>, Option<String>, Option<String>)> {
        let mut invoke_argv = argv;
        let mut output_directory = None;
        if let Some(workspace) = workspace {
            if shim == "cargo" && capability.compile {
                if let Some(triple) = target {
                    // Every admitted target (several only for a root check or clippy, GATE-CONTRACT NN42), else the one resolved.
                    let triples = Some(lock(job).target_triples.clone()).filter(|all| !all.is_empty()).unwrap_or_else(|| vec![triple.clone()]);
                    let directory = workspace.layout.target.to_string_lossy().into_owned();
                    let before = invoke_argv.clone();
                    invoke_argv = normalize_cargo_target_argv(&invoke_argv, &triples, Some(&directory)).map_err(policy_error)?;
                    output_directory = Some(directory);
                    if let Some(record) =
                        transformation("cargo-target", "the broker pins the registered target triple and the generation's target directory (--target, --target-dir)", &before, &invoke_argv)
                    {
                        lock(job).transformations.push(record);
                    }
                }
                // BR29: one run reports every failure it can reach; a request cannot opt out by leaving the flags off.
                let before = invoke_argv.clone();
                invoke_argv = every_failure_cargo_argv(&invoke_argv);
                if let Some(record) = transformation(
                    "cargo-every-failure",
                    "the broker reports every failure in one run (--keep-going for build, check, clippy and doc; --no-fail-fast for test and bench)",
                    &before,
                    &invoke_argv,
                ) {
                    lock(job).transformations.push(record);
                }
            }
            if matches!(shim, "rustc" | "rustdoc") && capability.compile {
                let output_root = workspace.layout.target.join("rightkit-raw").to_string_lossy().into_owned();
                let before = invoke_argv.clone();
                invoke_argv = normalize_compiler_output_argv(&invoke_argv, shim, &output_root, target.as_deref().unwrap_or("")).map_err(policy_error)?;
                output_directory = Some(output_root);
                // E2E L1-07: the cargo rewrites are recorded in the receipt's `transformations`; this one (the caller's `-o`, `--out-dir`, `--emit`
                // paths moved below the managed output root, the target added) was visible only by diffing `effectiveArgv` against the request.
                if let Some(record) = transformation(
                    "compiler-output",
                    "the broker moves the compiler's output paths below the managed output directory and pins the registered target triple (-o, --out-dir, --emit, --target)",
                    &before,
                    &invoke_argv,
                ) {
                    lock(job).transformations.push(record);
                }
            }
        }
        // A nested cargo build uses its parent's target (a fixed subdirectory), never a workspace of its own.
        let nested_target = lock(job).nested_target.clone();
        if let (true, Some(directory)) = (nested && shim == "cargo", &nested_target) {
            let before = invoke_argv.clone();
            invoke_argv = with_target_dir(&invoke_argv, directory);
            output_directory = Some(directory.clone());
            if let Some(record) = transformation("cargo-nested-target", "the broker pins a nested cargo build to a subdirectory of its parent job's target (--target-dir)", &before, &invoke_argv) {
                lock(job).transformations.push(record);
            }
        }
        // Every compiling cargo request builds the release profile into the app's one output, root or nested; a nested one is judged here too.
        if shim == "cargo" {
            if let Some(reason) = rustright_policy::cargo_argv::release_only_refusal(&invoke_argv) {
                return Err(coded(rustright_policy::cargo_argv::RK_PROFILE_REFUSED, format!("{}: {reason}", rustright_policy::cargo_argv::RK_PROFILE_REFUSED)));
            }
            let before = invoke_argv.clone();
            invoke_argv = rustright_policy::cargo_argv::release_profile_argv(&invoke_argv);
            if let Some(record) = transformation("cargo-release-profile", "every broker build is release, the app's one output (--profile release)", &before, &invoke_argv) {
                lock(job).transformations.push(record);
            }
        }
        // Every cargo test and bench in the broker is compile-only, root or nested, whatever the request says (BROKER-CONTRACT interface item 13).
        if shim == "cargo" {
            let before = invoke_argv.clone();
            invoke_argv = rustright_policy::cargo_argv::compile_only_test_argv(&invoke_argv);
            if compile_only_cargo_test(shim, &invoke_argv) {
                // Complete executable enumeration requires Cargo JSON for explicit & implicit --no-run.
                let boundary = invoke_argv.iter().position(|arg| arg == "--").unwrap_or(invoke_argv.len());
                let mut own = invoke_argv[..boundary].to_vec();
                let mut at = 0;
                while at < own.len() {
                    if own[at] == "--message-format" {
                        own.remove(at);
                        if at < own.len() {
                            own.remove(at);
                        }
                    } else if own[at].starts_with("--message-format=") {
                        own.remove(at);
                    } else {
                        at += 1;
                    }
                }
                own.push("--message-format=json".into());
                own.extend_from_slice(&invoke_argv[boundary..]);
                invoke_argv = own;
            }
            if let Some(record) = transformation(
                "cargo-test-compile-only",
                "the broker compiles tests with complete executable evidence (--no-run, --message-format=json); they run outside the broker",
                &before,
                &invoke_argv,
            ) {
                lock(job).transformations.push(record);
            }
        }
        Ok((invoke_argv, nested_target, output_directory))
    }

    // Compiler cache admission for a root compile: strict, no uncached fallback. The job owns the admission once it is prepared.
    #[allow(clippy::too_many_arguments)]
    pub(super) async fn admit_cache(
        &self,
        job: &Arc<Mutex<Job>>,
        id: &str,
        shim: &str,
        invoke_argv: &[String],
        workspace: &Option<Workspace>,
        cost_plan: super::super::admission::CostPlan,
        granted_units: Option<u32>,
        repository_root: &Option<String>,
        workspace_root: &Option<String>,
        cancel_rx: &mut watch::Receiver<bool>,
    ) -> RkResult<Prepared> {
        {
            let at = self.now();
            lock(job).enter_step("cache-prepare", at);
        }
        let ws = workspace.as_ref().ok_or_else(|| coded("RK_WORKSPACE_REQUIRED", "compile roots need a managed workspace"))?;
        let request = PrepareRequest {
            layout: CacheLayout {
                target: ws.layout.target.to_string_lossy().into_owned(),
                temp: ws.layout.temp.to_string_lossy().into_owned(),
                root: Some(ws.layout.root.to_string_lossy().into_owned()),
            },
            cargo_build_jobs: self.root_jobs(&cost_plan, granted_units, shim == "cargo"),
            repository_root: repository_root.clone(),
            workspace_root: workspace_root.clone(),
            job_id: Some(id.to_owned()),
            profile: cache_profile(shim, invoke_argv).to_owned(),
            // A gate job compiles from its snapshot directory, which is none of the roots above: it joins SCCACHE_BASEDIRS.
            snapshot_root: lock(job).gate_binding.as_ref().map(|binding| binding.snapshot.to_string_lossy().into_owned()),
        };
        // Admission may probe the gateway and sleep through its recovery window: it runs on a blocking
        // thread, waits for the cache with a deadline, and gives way to a cancel.
        let result = self.cache.call(CACHE_PREPARE_WAIT, Some(cancel_rx), move |cache| cache.prepare(request)).await;
        self.drain_cache_events();
        let result = match result {
            Ok(result) => result,
            Err(wait) => {
                // The attempt may have admitted the job before we stopped waiting: release it either way.
                let release = id.to_owned();
                self.cache.spawn_always(move |cache| cache.release_job(&release));
                return Err(match wait {
                    CacheWait::Cancelled => coded(QUEUE_CANCELLED, "queued request cancelled"),
                    CacheWait::TimedOut => {
                        let reason = "cache-busy";
                        let event = json!({ "type": "CACHE_ADMISSION_BLOCKED", "id": id, "reason": reason, "code": CACHE_ADMISSION_BLOCKED });
                        lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
                        self.log(event);
                        coded("CACHE_ADMISSION_BLOCKED", format!("required sccache admission blocked: {reason}"))
                    }
                    CacheWait::Failed(error) => RkError::new(format!("cache admission failed: {error}")),
                });
            }
        };
        match result {
            Ok(prepared) => {
                // From here the job owns a cache admission; whatever ends it releases the admission.
                lock(job).cache_prepared = Some(prepared.clone());
                Ok(prepared)
            }
            Err(CacheError::AdmissionBlocked(blocked)) => {
                let blocked_value = serde_json::to_value(&*blocked).unwrap_or(Value::Null);
                let event = json!({ "type": "CACHE_ADMISSION_BLOCKED", "id": id, "reason": blocked.reason, "cache": blocked_value, "code": CACHE_ADMISSION_BLOCKED });
                lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event }));
                self.log(event);
                Err(coded("CACHE_ADMISSION_BLOCKED", format!("required sccache admission blocked: {}", blocked.reason)))
            }
            Err(CacheError::Unavailable(view)) => {
                // An unavailable required cache is published with its view before the typed rejection.
                let event = json!({
                    "type": "CACHE_ADMISSION_BLOCKED",
                    "id": id,
                    "command": lock(job).command.clone(),
                    "workspace": workspace_root,
                    "generation": workspace.as_ref().map(|w| w.layout.generation),
                    "cache": serde_json::to_value(&*view).unwrap_or(Value::Null),
                    "code": SCCACHE_UNAVAILABLE,
                    "error": CacheError::Unavailable(view.clone()).to_string(),
                });
                lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event }));
                self.log(event);
                Err(RkError::from(CacheError::Unavailable(view)))
            }
            Err(error) => Err(error.into()),
        }
    }

    // Caps native build tools (CMake, make) at the job count the root runs with, never above it (issue #65, step 2).
    #[allow(clippy::too_many_arguments)]
    pub(super) fn cap_native_parallelism(
        &self,
        job: &Arc<Mutex<Job>>,
        nested: bool,
        shim: &str,
        capability: &rustright_policy::CommandClassification,
        cost_plan: super::super::admission::CostPlan,
        granted_units: Option<u32>,
        environment: &mut BTreeMap<String, String>,
    ) {
        // Native build scripts (CMake, make) fan out on their own: cap them at the job count the root runs with, never above it (issue #65, step 2).
        // A Cargo compile root runs with `cost_plan.jobs(..)`, the value cache-prepare sets as its `CARGO_BUILD_JOBS`; any other root runs with the
        // `CARGO_BUILD_JOBS` its environment names, if it names one. A caller's lower CMAKE_BUILD_PARALLEL_LEVEL and a lower MAKEFLAGS `-j` stay.
        let native_jobs = if nested {
            None
        } else if shim == "cargo" && capability.compile {
            Some(self.root_jobs(&cost_plan, granted_units, true))
        } else {
            environment.get("CARGO_BUILD_JOBS").and_then(|value| value.trim().parse::<u32>().ok())
        };
        if let Some(jobs) = native_jobs {
            let jobs = jobs.max(1);
            let (mut added, mut removed): (Vec<String>, Vec<String>) = (Vec::new(), Vec::new());
            let cmake_level = environment.get("CMAKE_BUILD_PARALLEL_LEVEL").cloned();
            if cmake_level.as_deref().and_then(|v| v.trim().parse::<u32>().ok()).is_none_or(|level| level == 0 || level > jobs) {
                environment.insert("CMAKE_BUILD_PARALLEL_LEVEL".into(), jobs.to_string());
                added.push(format!("CMAKE_BUILD_PARALLEL_LEVEL={jobs}"));
                removed.extend(cmake_level.map(|old| format!("CMAKE_BUILD_PARALLEL_LEVEL={old}")));
            }
            match environment.get("MAKEFLAGS").cloned() {
                None => {
                    environment.insert("MAKEFLAGS".into(), format!("-j{jobs}"));
                    added.push(format!("MAKEFLAGS=-j{jobs}"));
                }
                Some(old) => {
                    if let Some(lowered) = cap_makeflags_jobs(&old, jobs) {
                        added.push(format!("MAKEFLAGS={lowered}"));
                        removed.push(format!("MAKEFLAGS={old}"));
                        environment.insert("MAKEFLAGS".into(), lowered);
                    }
                }
            }
            if !added.is_empty() {
                lock(job).transformations.push(json!({
                    "kind": "native-parallelism",
                    "reason": "the broker caps native build tools (CMake, make) at the job count the root runs with",
                    "added": added,
                    "removed": removed,
                    "before": removed,
                    "after": added,
                }));
            }
        }
    }

    // GB-119: the native-prepare metadata question of a Cargo compile root is asked while the job waits in the scheduler queue, not after its
    // permit (Dell, 2026-12-03: 4.57 s and 2.9 s between the permit and the spawn of two jobs that had queued 805 to 1009 s). Metadata only: it
    // never builds OpenSSL and never fails the job. The inputs are the ones the post-permit call uses, built the same way: the job's execution
    // directory and workspace root (known since admission), its target triple, its argv (the broker's later rewrites add no feature flag), the
    // registered cargo, and the runtime environment (managed CARGO_HOME, registered toolchain, PATH) through the same normalisation. The
    // answer is stored under the question's id; the call after the permit asks the same id, so it reads the answer, or waits for it while it
    // runs (the wait is recorded in the receipt), and a lock or manifest change since is caught by the re-hash of the inputs on every reuse.
    // Returns the slot the prefetch writes its own duration (ms) to, `None` when no prefetch applies.
    pub(super) fn start_native_prefetch(self: &Arc<Self>, job: &Arc<Mutex<Job>>, id: &str, inputs: NativePrefetchInputs<'_>) -> Option<Arc<Mutex<Option<u64>>>> {
        let NativePrefetchInputs { shim, capability, nested, workspace_root, target, argv } = inputs;
        let native = Arc::clone(self.native_openssl.as_ref()?);
        let (workspace_root, triple) = (workspace_root?.to_owned(), target?.to_owned());
        if nested || shim != "cargo" || !capability.compile {
            return None;
        }
        let (execution_cwd, adapter, request_pairs) = {
            let live = lock(job);
            (live.execution_cwd.clone(), live.adapter.is_some(), live.request_environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect::<Vec<(String, String)>>())
        };
        if adapter {
            return None;
        }
        let tool_id = capability.external_tool_id.clone().or_else(|| self.config.shims.get(shim).cloned())?;
        let (this, argv, id) = (Arc::clone(self), argv.to_vec(), id.to_owned());
        let duration: Arc<Mutex<Option<u64>>> = Arc::new(Mutex::new(None));
        let slot = Arc::clone(&duration);
        tokio::task::spawn_blocking(move || {
            let started = std::time::Instant::now();
            let tool_path = match lock(&this.tools).verify(&tool_id) {
                Ok(verified) => verified.tool.path,
                Err(_) => return,
            };
            let mut runtime = this.runtime_base();
            runtime.extend(this.compiler_environment.clone());
            let managed = this.managed_environment(None, &id, "");
            for key in ["CARGO_HOME", "RUSTUP_HOME"] {
                if let Some(value) = managed.get(key) {
                    runtime.insert(key.to_owned(), value.clone());
                }
            }
            runtime.insert("PATH".into(), this.path_value());
            runtime.insert("CARGO_INCREMENTAL".into(), "0".into());
            let runtime_pairs: Vec<(String, String)> = runtime.into_iter().collect();
            let Ok(environment) = rustright_policy::inject_broker_environment(&request_pairs, &runtime_pairs, rustright_policy::normalize_request_environment) else {
                return;
            };
            let request = NativePrepareRequest {
                lock_root: compiled_lock_root(Path::new(&execution_cwd), Path::new(&workspace_root)),
                target_triple: triple,
                environment: environment.clone(),
                argv,
                cargo_path: PathBuf::from(tool_path),
                producer_environment: Some(environment),
            };
            native.warm_resolution(&request);
            *lock(&slot) = Some(u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX));
        });
        Some(duration)
    }

    // Prebuilt OpenSSL: a root cargo compile prepares the native cache. Fail-open: a skip is recorded and never fails the build.
    #[allow(clippy::too_many_arguments)]
    pub(super) async fn prepare_native_openssl(
        &self,
        job: &Arc<Mutex<Job>>,
        id: &str,
        shim: &str,
        capability: &rustright_policy::CommandClassification,
        workspace: Option<&Workspace>,
        workspace_root: Option<&str>,
        target: Option<&str>,
        environment: &mut BTreeMap<String, String>,
        invoke_argv: &[String],
        tool_path: &str,
        prefetch: Option<Arc<Mutex<Option<u64>>>>,
        cancel_rx: &mut watch::Receiver<bool>,
    ) -> RkResult<()> {
        // Prebuilt OpenSSL: a root cargo compile prepares the native cache. Fail-open:
        // a skip is recorded and never fails the build. A prepared entry is pinned to the generation.
        if let (Some(native), Some(ws), Some(lock_root), Some(triple)) = (&self.native_openssl, workspace, workspace_root, target) {
            if shim == "cargo" && capability.compile {
                // The lock the job compiles under: the job runs in its execution directory (a gate snapshot), not in the
                // workspace root it is leased under, whose working tree can hold uncommitted manifest edits (Dell,
                // 2026-12-02: every compile read D:\Claude\rightkit\Cargo.lock, out of date with its manifests, and
                // paid 2.3 to 3.8 s of failed `cargo metadata` between the permit and the spawn).
                let execution_cwd = exec_cwd_of(job);
                let request = NativePrepareRequest {
                    lock_root: compiled_lock_root(Path::new(&execution_cwd), Path::new(lock_root)),
                    target_triple: triple.to_owned(),
                    environment: environment.clone(),
                    argv: invoke_argv.to_vec(),
                    cargo_path: PathBuf::from(tool_path),
                    producer_environment: Some(environment.clone()),
                };
                {
                    let at = self.now();
                    lock(job).enter_step("native-prepare", at);
                }
                // A first build of the prebuilt OpenSSL can take minutes: off the worker, and a cancel stops the wait.
                let producer = Arc::clone(native);
                let (prepared, metadata_wait_ms) = or_cancelled(cancel_rx, move || producer.prepare_waited(&request)).await?;
                if let Some(prepared) = prepared {
                    if prepared.status != NativeStatus::Skipped {
                        environment.extend(prepared.environment.clone());
                        if let Some(key) = &prepared.key {
                            // The pin belongs to the workspace that built.
                            let state_root = lock(job).state_root().unwrap_or_else(|| lock_root.to_owned());
                            self.state.record_native_reference(Path::new(&state_root), ws.layout.generation, "openssl", key)?;
                        }
                    }
                    let mut record = native_openssl_record(&prepared);
                    // GB-119: what the prefetch cost and what this job waited for it, so JOB_GAP stays measurable in the receipt.
                    // `metadataWaitMs` is the time this call waited for the prefetch still running at the permit (0: its answer was
                    // already there or it asked for itself); `prefetchMs` is the prefetch's own duration, absent while it still runs.
                    if let Some(slot) = &prefetch {
                        record["openssl"]["prefetchMs"] = json!(*lock(slot));
                    }
                    record["openssl"]["metadataWaitMs"] = json!(metadata_wait_ms);
                    let mut event = record["openssl"].clone();
                    event["type"] = json!("NATIVE_OPENSSL");
                    event["id"] = json!(id);
                    self.log(event);
                    lock(job).native = Some(record);
                } else {
                    // GB-119: a selection that needs no native build (the RightKit rows of 3 Dec: `Neither`) leaves no native record, but its
                    // question was still asked, so its cost is recorded where the receipt carries it.
                    let prefetch_ms = prefetch.as_ref().and_then(|slot| *lock(slot));
                    lock(job).transformations.push(json!({ "kind": "native-prefetch", "reason": "native-prepare metadata asked while queued (GB-119); no native build applies", "prefetchMs": prefetch_ms, "metadataWaitMs": metadata_wait_ms }));
                }
            }
        }
        Ok(())
    }

    // A request that required a warm target: the generation this root is about to compile in is judged now. Cold refuses; the verdict is recorded for the receipt either way.
    pub(super) async fn require_warm_target(
        &self,
        job: &Arc<Mutex<Job>>,
        nested: bool,
        capability: &rustright_policy::CommandClassification,
        workspace: &Option<Workspace>,
        workspace_root: &Option<String>,
    ) -> RkResult<()> {
        if !nested && capability.compile && lock(job).require_warm {
            let verdict = match workspace.clone() {
                Some(workspace) => {
                    let (toolchain, lock_root) = (self.toolchain_identity(), workspace_root.as_deref().map(PathBuf::from));
                    let generation = workspace.layout.generation;
                    tokio::task::spawn_blocking(move || (warmth::classify(&workspace, lock_root.as_deref(), &toolchain), Some(generation)))
                        .await
                        .unwrap_or((Warmth { warm: false, reason: "classification-failed" }, None))
                }
                None => (Warmth { warm: false, reason: "no-workspace" }, None),
            };
            let (verdict, generation) = verdict;
            lock(job).warmth_at_start = Some(json!({ "warm": verdict.warm, "reason": verdict.reason, "generation": generation }));
            if !verdict.warm {
                let named = workspace_root.clone().unwrap_or_default();
                let generation = generation.map_or_else(|| "none".to_owned(), |g| g.to_string());
                return Err(coded(
                    RK_TARGET_COLD,
                    format!("{RK_TARGET_COLD}: the target generation {generation} of {named} is cold ({}); the request required a warm target, nothing was spawned", verdict.reason),
                ));
            }
        }
        Ok(())
    }

    // Attested run with a manifest: the copied root must equal the manifest before anything runs.
    pub(super) async fn verify_input_boundary(&self, job: &Arc<Mutex<Job>>, cancel_rx: &mut watch::Receiver<bool>) -> RkResult<()> {
        let boundary = lock(job).boundary.clone();
        if let Some(boundary) = boundary {
            {
                let at = self.now();
                lock(job).enter_step("input-boundary", at);
            }
            let walked = closure_step(cancel_rx, BOUNDARY_DEADLINE, move |control| {
                let flag = control.cancel_flag();
                rustright_policy::input_boundary::walk(&boundary, rustright_policy::input_boundary::WalkBounds::default(), &flag)
                    .map(|seen| (rustright_policy::input_boundary::compare(&boundary, &seen), seen.root))
            })
            .await;
            match walked {
                Ok(Ok((difference, root))) if difference.is_empty() => {
                    // The post-exit walk must read this same directory.
                    if let Some(boundary) = lock(job).boundary.as_mut() {
                        boundary.pinned_root = root;
                    }
                }
                Ok(Ok((difference, _))) => {
                    let mut listed: Vec<String> = difference.changed.iter().map(|p| format!("changed {p}")).collect();
                    listed.extend(difference.deleted.iter().map(|p| format!("missing {p}")));
                    listed.extend(difference.added.iter().map(|p| format!("extra {p}")));
                    listed.truncate(20);
                    return Err(coded("RK_INPUT_MANIFEST_MISMATCH", format!("the copied root does not match its manifest: {}", listed.join(", "))));
                }
                Ok(Err(reason)) => return Err(coded("RK_INPUT_BOUNDARY_INCOMPLETE", format!("the copied root could not be fully read before spawn: {reason}"))),
                Err(ClosureStop::Cancelled) => return Err(coded(QUEUE_CANCELLED, "queued request cancelled")),
                Err(ClosureStop::Deadline) => return Err(coded("RK_INPUT_BOUNDARY_INCOMPLETE", "the copied root could not be read before the deadline")),
                Err(ClosureStop::Failed) => return Err(coded("RK_INPUT_BOUNDARY_INCOMPLETE", "the pre-spawn walk failed")),
            }
        }
        Ok(())
    }

    // Attested run with declared output roots: pin each root before anything runs.
    pub(super) async fn pin_output_roots(&self, job: &Arc<Mutex<Job>>) -> RkResult<()> {
        let declared_outputs = lock(job).attestation.as_ref().map(|a| a.outputs.clone()).unwrap_or_default();
        if !declared_outputs.is_empty() {
            // Fresh roots only: an output root must be absent (created by the pin) or an empty directory, so every file signed
            // after exit appeared during this job; nothing that was there before START is ever signed as its output.
            let pins = tokio::task::spawn_blocking(move || {
                let pins = rustright_policy::input_boundary::pin_output_roots(&declared_outputs)?;
                rustright_policy::input_boundary::require_fresh_output_roots(&pins)?;
                Ok::<_, String>(pins)
            })
            .await;
            match pins {
                Ok(Ok(pins)) => lock(job).output_pins = pins,
                Ok(Err(reason)) => return Err(coded("RK_OUTPUT_ROOT_INVALID", format!("an output root could not be pinned before spawn: {reason}"))),
                Err(_) => return Err(coded("RK_OUTPUT_ROOT_INVALID", "pinning the output roots failed before spawn")),
            }
        }
        Ok(())
    }

    // A snapshot-bound job is bound again at START, on a blocking thread, and its declared inputs must not have changed since admission.

    // A snapshot-bound job after exit: the writer must be confirmed reaped and the snapshot and its declared inputs unchanged.

    // The terminal state, receipt reason and exit code of a job whose tree has exited.
    pub(super) fn exit_outcome(job: &Arc<Mutex<Job>>, code: Option<i32>) -> (JobState, Option<String>, i32) {
        let live = lock(job);
        let status = {
            if live.cancel_reason.as_deref().is_some_and(is_deadline_reason) {
                JobState::TimedOut
            } else if live.cancel_reason.is_some() {
                JobState::Cancelled
            } else if code == Some(0) {
                JobState::Succeeded
            } else {
                JobState::Failed
            }
        };
        let reason = live
            .cancel_reason
            .clone()
            .map(|r| match r.as_str() {
                "lock-wait-timeout" => RK_LOCK_WAIT_TIMEOUT.to_owned(),
                _ => r,
            })
            .or_else(|| if code == Some(0) { None } else { Some("tool-exit".to_owned()) });
        let stalled = matches!(live.cancel_reason.as_deref(), Some("stalled" | "lock-wait-timeout"));
        let exit_code = match code {
            // Keep an observed process exit even when cancellation selected the outcome.
            Some(c) if (0..=255).contains(&c) => c,
            // With no process code, a watchdog kill gets its distinct non-test-failure code.
            _ if stalled => STALL_EXIT_CODE,
            _ => 125,
        };
        (status, reason, exit_code)
    }
}

/// The directory whose `Cargo.lock` the job compiles under: the nearest ancestor of `execution_cwd` (itself included) that holds
/// one, or `workspace_root` when none does or the job has no execution directory.
pub(super) fn compiled_lock_root(execution_cwd: &Path, workspace_root: &Path) -> PathBuf {
    if execution_cwd.as_os_str().is_empty() {
        return workspace_root.to_path_buf();
    }
    execution_cwd.ancestors().find(|dir| dir.join("Cargo.lock").is_file()).map_or_else(|| workspace_root.to_path_buf(), Path::to_path_buf)
}

#[cfg(test)]
mod compiled_lock_root_tests {
    use super::compiled_lock_root;
    use std::path::Path;

    #[test]
    fn the_lock_comes_from_the_tree_the_job_runs_in() {
        let base = std::env::temp_dir().join(format!("rr-lock-root-{}", std::process::id()));
        let snapshot = base.join("snapshot");
        let member = snapshot.join("crates").join("member");
        let checkout = base.join("checkout");
        std::fs::create_dir_all(&member).unwrap();
        std::fs::create_dir_all(&checkout).unwrap();
        std::fs::write(snapshot.join("Cargo.lock"), "").unwrap();
        assert_eq!(compiled_lock_root(&member, &checkout), snapshot, "a member job compiles under its snapshot's lock, not the checkout's");
        assert_eq!(compiled_lock_root(&snapshot, &checkout), snapshot);
        let outside = base.join("elsewhere");
        std::fs::create_dir_all(&outside).unwrap();
        let found = compiled_lock_root(&outside, &checkout);
        assert!(found == checkout || found.join("Cargo.lock").is_file(), "no lock in the job's tree falls back to the workspace root");
        assert_eq!(compiled_lock_root(Path::new(""), &checkout), checkout);
        let _ = std::fs::remove_dir_all(&base);
    }
}
