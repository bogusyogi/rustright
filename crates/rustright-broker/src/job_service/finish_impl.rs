//! Finish: terminal classification, evidence, receipts, retirement of a job. A child of `service` so it reaches `Inner`.

use super::*;

/// Ownership lasts across every finalization await; unwinding releases it for supervisor recovery.
struct FinishOwner {
    job: Arc<Mutex<Job>>,
    done: watch::Sender<()>,
    orphan_phase: Option<&'static str>,
}

impl Drop for FinishOwner {
    fn drop(&mut self) {
        let mut live = lock(&self.job);
        live.finish_owner = None;
        // A cancelled watchdog task has no supervisor. Leave its original recovery path eligible.
        if live.terminal.is_none() {
            if let Some(phase) = self.orphan_phase {
                live.phase = phase;
            }
        }
        self.done.send_replace(());
    }
}

impl Inner {
    async fn claim_finish(job: &Arc<Mutex<Job>>, orphan_only: bool) -> Option<FinishOwner> {
        loop {
            let waiting = {
                let mut live = lock(job);
                // The post-reap phase check & ownership claim are indivisible. Normal execution
                // enters FINALIZING before its asynchronous cleanup, even before calling finish.
                if live.terminal.is_some() || (orphan_only && (!matches!(live.phase, "RUNNING" | "WAITING_ON_LOCK") || live.cancel_reason.is_none())) {
                    return None;
                }
                if let Some(owner) = &live.finish_owner {
                    owner.clone()
                } else {
                    let (done, receiver) = watch::channel(());
                    live.finish_owner = Some(receiver);
                    let orphan_phase = orphan_only.then_some(live.phase);
                    // Cancellation already recorded wins; later requests become late evidence.
                    live.phase = "FINALIZING";
                    return Some(FinishOwner { job: job.clone(), done, orphan_phase });
                }
            };
            // A competing supervisor waits for the owner, rather than mistaking an early return
            // for failed finalization & forcing a second receipt. Channel state cannot miss drop.
            let mut waiting = waiting;
            let _ = waiting.changed().await;
        }
    }

    // The `inputBoundary` verdict of an attested run. `intact` needs a complete walk after the job's process
    // tree is confirmed reaped; anything less is `unverified` with its reason, never read as equality.
    pub(super) async fn boundary_verdict(&self, job: &Arc<Mutex<Job>>, reap: Option<&ReapReport>) -> Value {
        use rustright_policy::input_boundary::{boundary_json, compare, walk, Difference, WalkBounds};
        let Some(boundary) = lock(job).boundary.clone() else {
            return json!({ "status": "unrequested" });
        };
        let empty = Difference::default();
        match reap {
            None => return boundary_json("unverified", Some("the job never started a process"), &empty),
            Some(report) if !report.reaped => return boundary_json("unverified", Some("the job's process tree was not confirmed reaped"), &empty),
            Some(_) => {}
        }
        // A descendant that escaped the tree may still be writing: a later walk could not prove the copy intact.
        let descendants = self.descendants(job, true);
        if descendants["status"] != "tree-contained" {
            let reason = format!("descendants: {}", descendants["reason"].as_str().unwrap_or("not contained"));
            return boundary_json("unverified", Some(&reason), &empty);
        }
        let walked = tokio::time::timeout(
            BOUNDARY_DEADLINE,
            tokio::task::spawn_blocking(move || {
                let never = std::sync::atomic::AtomicBool::new(false);
                walk(&boundary, WalkBounds::default(), &never).map(|seen| compare(&boundary, &seen))
            }),
        )
        .await;
        match walked {
            Ok(Ok(Ok(difference))) if difference.is_empty() => boundary_json("intact", None, &difference),
            Ok(Ok(Ok(difference))) => boundary_json("violated", None, &difference),
            Ok(Ok(Err(reason))) => boundary_json("unverified", Some(&format!("the post-exit walk was incomplete: {reason}")), &empty),
            Ok(Err(_)) => boundary_json("unverified", Some("the post-exit walk failed"), &empty),
            Err(_) => boundary_json("unverified", Some("the post-exit walk did not finish before the deadline"), &empty),
        }
    }

    // The signed `outputs` claim: the digests of the regular files the job left in its declared output roots.
    // `[]` when none were declared. `(null, reason)` when the files cannot be listed completely (a link, a bound,
    // an unreadable entry, an unreaped or uncontained tree): a partial list is never signed.
    /// B03: reads what the receipt of an attested root or a compile-only test run hashes from the build's files, while the job's permit is still
    /// held. `finish` takes these instead of reading the files again after the permit is gone.
    pub(super) async fn hash_before_release(&self, job: &Arc<Mutex<Job>>, status: JobState, reap: &ReapReport) {
        let attested = lock(job).attestation.clone();
        if let (Some(attestation), true) = (attested, self.attestation_key.is_some()) {
            let boundary = self.boundary_verdict(job, Some(reap)).await;
            let outputs = self.outputs_claim(job, &attestation, Some(reap)).await;
            let mut live = lock(job);
            live.early_boundary = Some(boundary);
            live.early_outputs = Some(outputs);
        }
        let compiled_tests = {
            let live = lock(job);
            status == JobState::Succeeded && compile_only_cargo_test(&live.shim, &live.invoke_argv)
        };
        if compiled_tests {
            let claim = self.test_executables_claim(job).await;
            lock(job).early_test_executables = Some(claim);
        }
    }

    /// The test executables a compile-only cargo test built, each with its sha256, or null with the reason.
    async fn test_executables_claim(&self, job: &Arc<Mutex<Job>>) -> (Value, Option<String>) {
        let listed = {
            let mut live = lock(job);
            if live.output_dropped_bytes > 0 {
                Err("truncated")
            } else {
                live.attribution.as_mut().map_or(Err("no-json"), Attribution::test_executables)
            }
        };
        match listed {
            Err(reason) => (Value::Null, Some(reason.to_owned())),
            Ok(executables) => match tokio::task::spawn_blocking(move || hash_test_executables(executables)).await {
                Ok(Ok(rows)) => (Value::Array(rows), None),
                Ok(Err(reason)) => (Value::Null, Some(reason)),
                Err(error) => (Value::Null, Some(format!("hashing the test executables failed: {error}"))),
            },
        }
    }

    pub(super) async fn outputs_claim(&self, job: &Arc<Mutex<Job>>, attestation: &rustright_protocol::attestation::Attestation, reap: Option<&ReapReport>) -> (Value, Option<String>) {
        if attestation.outputs.is_empty() {
            return (json!([]), None);
        }
        match reap {
            None => return (Value::Null, Some("the job never started a process".into())),
            Some(report) if !report.reaped => return (Value::Null, Some("the job's process tree was not confirmed reaped".into())),
            Some(_) => {}
        }
        let descendants = self.descendants(job, true);
        if descendants["status"] != "tree-contained" {
            return (Value::Null, Some(format!("descendants: {}", descendants["reason"].as_str().unwrap_or("not contained"))));
        }
        let pins = lock(job).output_pins.clone();
        if pins.len() != attestation.outputs.len() {
            return (Value::Null, Some("the output roots were not pinned at START".into()));
        }
        let hashed = tokio::time::timeout(
            BOUNDARY_DEADLINE,
            tokio::task::spawn_blocking(move || {
                let never = std::sync::atomic::AtomicBool::new(false);
                rustright_policy::input_boundary::hash_outputs(&pins, rustright_policy::input_boundary::OutputBounds::default(), &never)
            }),
        )
        .await;
        match hashed {
            Ok(Ok(Ok(files))) => (rustright_policy::input_boundary::outputs_json(&files), None),
            Ok(Ok(Err(reason))) => (Value::Null, Some(reason)),
            Ok(Err(_)) => (Value::Null, Some("the output hashing task failed".into())),
            Err(_) => (Value::Null, Some("the output hashing did not finish before the deadline".into())),
        }
    }

    // The signed provenance payload (`docs/contracts/attested-runs.md`, section 3).
    pub(super) fn provenance_payload(
        &self,
        job: &Arc<Mutex<Job>>,
        attestation: &rustright_protocol::attestation::Attestation,
        key_id: &str,
        receipt: &Value,
        boundary: Value,
        outputs: (Value, Option<String>),
    ) -> Value {
        let live = lock(job);
        let manifest_digest = attestation.input_manifest.as_ref().map(|m| rustright_protocol::attestation::sha256_hex(rustright_protocol::attestation::canonical_json(&json!(m)).as_bytes()));
        let env_digest = rustright_protocol::attestation::sha256_hex(rustright_protocol::attestation::canonical_json(&json!(live.request_environment)).as_bytes());
        let (outputs, outputs_error) = outputs;
        let mut payload = json!({
            "host": self.host_name,
            "broker": {
                "version": self.runtime.version,
                "brokerDigest": self.runtime.broker_digest,
                "clientDigest": self.runtime.client_digest,
            },
            "keyId": key_id,
            "jobId": live.id,
            "nonce": attestation.nonce,
            "requestDigest": live.request_digest,
            "request": {
                "kind": if live.adapter.is_some() { "adapter" } else { "cargo" },
                "shim": live.shim,
                "adapter": live.adapter.as_ref().map(|(id, _)| id.clone()),
                "requestedArgv": live.requested_argv,
                "effectiveArgv": receipt["effectiveArgv"],
                "transformations": live.transformations,
                // What the request digest binds (the caller's cwd) and what the broker resolved from it.
                "workspace": live.submitted_workspace,
                "workspaceRoot": live.workspace_root.clone().unwrap_or_else(|| live.execution_cwd.clone()),
                "envDigest": env_digest,
                "manifestDigest": manifest_digest,
                "outputs": attestation.outputs,
                "timeoutMs": live.adapter.as_ref().and_then(|(_, spec)| spec.timeout_ms),
            },
            "executable": live.executable.as_ref().map(|e| {
                let mut e = e.clone();
                if let Some(object) = e.as_object_mut() {
                    object.remove("argv");
                }
                e
            }),
            "descendants": descendants_claim(live.survivor_scan, &live.survivors, receipt["reap"]["reaped"] == true),
            "result": {
                "status": receipt["status"],
                "exitCode": receipt["exitCode"],
                "exit": receipt["exit"],
                "signal": receipt["signal"],
                "reap": receipt["reap"],
                // Signed beside the status it explains; a gate that predates it accepts extra members here (BROKER-CONTRACT GB-11).
                // Which post-run checks ran and failed; `null` on a receipt written before any check (admission, cancel, timeout paths).
                "postChecks": receipt["postChecks"],
            },
            "inputBoundary": boundary,
            "outputDigest": receipt["output"]["digest"],
            "outputs": outputs,
            "startedAt": live.started_at.map(iso),
            "terminalAt": receipt["terminalAt"],
        });
        if live.gate_binding.is_some() {
            payload["gate"] = receipt["gate"].clone();
            payload["testExecutables"] = receipt["testExecutables"].clone();
            payload["testExecutablesReason"] = receipt["testExecutablesReason"].clone();
            payload["outputDir"] = receipt["outputDir"].clone();
        }
        payload["timingsMs"] = receipt["timingsMs"].clone();
        payload["diagnosticsPath"] = receipt["diagnosticsPath"].clone();
        // The BR19 metadata too (profile, stage, resources, environment).
        let br19: serde_json::Map<String, Value> =
            rustright_protocol::attestation::BR19_EVIDENCE_FIELDS.iter().filter_map(|name| receipt.get(*name).map(|value| ((*name).to_owned(), value.clone()))).collect();
        payload["br19Evidence"] = Value::Object(br19);
        if let Some(reason) = outputs_error {
            payload["outputsError"] = json!(reason);
        }
        payload
    }

    // After a root job's tree has been stopped: lists processes that still carry its marker. They left the
    // job's process group and session (a daemonised or detached child), so the group kill did not reach
    // them. Report only: the rows go into the receipt and one log line, and nothing here signals a process.
    // Some survivors are meant to outlive a job; which may be stopped is decided from these reports.
    pub(super) async fn note_survivors(&self, job: &Arc<Mutex<Job>>, root_identity: rustright_core::ProcessIdentity) {
        let root_pid = root_identity.pid;
        // The root's real start (from the OS): processes older than the job cannot carry its marker.
        let since_ms = root_identity.start_time_ms;
        let (id, root, snapshot, job_coalition) = {
            let live = lock(job);
            (live.id.clone(), live.parent_id.is_none(), live.gate_binding.is_some(), live.job_coalition)
        };
        // The root led its own session, so its pid is the session id.
        let session = Some(root_pid);
        if !root {
            return;
        }
        let marker = id.clone();
        // The strict scan's lineage anchors (rustright#186): this job's root (the spawn that carries its marker), the
        // session and group it leads, and the broker itself. The root leads its own group, so its pid is the group id.
        let anchors = rustright_process::LineageAnchors {
            job_roots: root_identity.start_time_ms.map(|start| vec![(root_pid, start)]).unwrap_or_default(),
            session,
            process_group: Some(root_pid),
            broker_pid: std::process::id(),
            job_coalition,
        };
        let scanned = tokio::task::spawn_blocking(move || {
            select_survivor_scan(
                snapshot,
                || rustright_process::marked_survivors_strict(JOB_ID_MARKER, &marker, session, since_ms, MAX_REPORTED_SURVIVORS, &anchors),
                || rustright_process::marked_survivors(JOB_ID_MARKER, &marker, session, since_ms, MAX_REPORTED_SURVIVORS),
            )
        })
        .await;
        self.log_step(job, "survivor-scan");
        let survivors = match scanned {
            Ok(Ok(survivors)) => survivors,
            failed => {
                // An incomplete scan is never read as "none found". Sticky: a later attempt's clean scan
                // never clears an earlier failure or survivor.
                let reason = match failed {
                    Ok(Err(reason)) => reason,
                    _ => "the scan task failed".to_string(),
                };
                self.log(json!({ "type": "JOB_SURVIVOR_SCAN_INCOMPLETE", "id": id, "reason": reason }));
                let mut live = lock(job);
                // A failed scan after survivors were stopped proves nothing more: the job is unverified again. Known escapes stay known.
                if live.survivor_scan != SurvivorScan::Escaped {
                    live.survivor_scan = SurvivorScan::Failed;
                }
                return;
            }
        };
        if survivors.is_empty() {
            let mut live = lock(job);
            if live.survivor_scan == SurvivorScan::NotRun {
                live.survivor_scan = SurvivorScan::Clean;
            }
            return;
        }
        let survivors = if self.config.build_rules.stop_survivors {
            // Issue #42: only this job's marker, started after the job, never the broker (see `survivors`).
            // E2E L2-06: the start time of the root as the OS reports it, the same base the scan and `start_ms` read. The broker's
            // wall-clock `startedAt` is not comparable with /proc times (whole-second boot time), so it is only the fallback.
            let started = since_ms.or(lock(job).started_at);
            let protected = [std::process::id(), root_pid];
            tokio::task::spawn_blocking(move || super::super::survivors::stop_marked_survivors(survivors, started, &protected, super::super::survivors::STOP_GRACE)).await.unwrap_or_default()
        } else {
            survivors
        };
        self.log(json!({ "type": "JOB_SURVIVORS", "id": id, "count": survivors.len(), "survivors": survivors }));
        let mut live = lock(job);
        live.survivor_scan = survivor_outcome(live.survivor_scan, &survivors);
        live.survivors = survivors;
    }

    pub(super) fn descendants(&self, job: &Arc<Mutex<Job>>, reaped: bool) -> Value {
        let live = lock(job);
        descendants_claim(live.survivor_scan, &live.survivors, reaped)
    }

    // The job task died. Finish the job FAILED through the same path as any other failure, in a task of its
    // own so a second panic cannot take the supervisor down, then force a terminal state if even that fails.
    pub(super) async fn finish_after_failure(self: &Arc<Self>, job: &Arc<Mutex<Job>>, join_error: tokio::task::JoinError) {
        let message = if join_error.is_panic() {
            let payload = join_error.into_panic();
            let text = payload.downcast_ref::<&str>().map(|s| (*s).to_owned()).or_else(|| payload.downcast_ref::<String>().cloned()).unwrap_or_else(|| "non-text panic payload".to_owned());
            format!("broker job task panicked: {text}")
        } else {
            "broker job task was cancelled".to_owned()
        };
        let id = lock(job).id.clone();
        self.log(json!({ "type": "JOB_TASK_FAILED", "id": id, "error": message }));
        let already_terminal = { lock(job).terminal.is_some() };
        if already_terminal {
            self.release_job_resources(job, false);
            return;
        }
        // The child may have outlived the task that owned its handle: verify or reap it before the receipt.
        let reap = self.reap_orphaned_process(job).await;
        let details = Details { exit_code: 125, signal: None, reason: Some("broker-internal-error".into()), error: Some(message.clone()), reap };
        let attempt = tokio::spawn({
            let (inner, job) = (self.clone(), job.clone());
            async move { inner.finish(&job, JobState::Failed, details).await }
        })
        .await;
        if attempt.is_err() || lock(job).terminal.is_none() {
            self.force_terminal(job, &message).await;
        }
        let (inner, released) = (self.clone(), job.clone());
        let _ = tokio::task::spawn_blocking(move || inner.release_job_resources(&released, true)).await;
    }

    // Reaps the process tree recorded for a job whose task died, from the persisted ownership (identity-checked,
    // so a reused PID is never touched).
    pub(super) async fn reap_orphaned_process(&self, job: &Arc<Mutex<Job>>) -> Option<ReapReport> {
        let ownership = {
            let live = lock(job);
            if live.spawn_unconfirmed {
                return Some(ReapReport::pending("spawn-tree-cleanup-unconfirmed", false));
            }
            live.process_ownership.clone()?
        };
        let identity = ThinState::identity_of(Some(&ownership))?;
        let reaper = self.reaper.clone();
        let state = tokio::task::spawn_blocking(move || (reaper)(&identity)).await.unwrap_or(ReapState::ReapPending);
        Some(match state {
            ReapState::Reaped => ReapReport::verified(false),
            ReapState::ReapPending => ReapReport::pending("process-tree-not-verified-after-job-task-failure", false),
        })
    }

    // Last resort: a minimal terminal result built from nothing that can fail. The receipt is written best effort.
    pub(super) async fn force_terminal(&self, job: &Arc<Mutex<Job>>, message: &str) {
        let Some(_owner) = Self::claim_finish(job, false).await else { return };
        let terminal_at = self.now();
        let (id, submitted_at, command) = {
            let mut live = lock(job);
            if live.spawn_unconfirmed {
                live.tree_unreaped = true;
                live.closed_admission = true;
                self.journal.recovered.store(false, Ordering::SeqCst);
                self.note_admission_closed();
            }
            (live.id.clone(), live.submitted_at, live.command.clone())
        };
        let receipt = json!({
            "id": id,
            "state": "FAILED",
            "status": "FAILED",
            "command": command,
            "exitCode": 125,
            "reason": "broker-internal-error",
            "error": message,
            "submittedAt": iso(submitted_at),
            "terminalAt": iso(terminal_at),
            "totalMs": terminal_at.saturating_sub(submitted_at),
        });
        if self.state.write_receipt(&id, receipt.clone()).is_ok() && !lock(job).tree_unreaped {
            self.journal_forget(&id);
        }
        let terminal = json!({ "type": "RESULT", "id": id, "exitCode": 125, "status": "FAILED", "receipt": receipt });
        {
            let mut live = lock(job);
            live.state = JobState::Failed;
            live.phase = "TERMINAL";
            live.step = "done";
            live.terminal_at = Some(terminal_at);
            live.terminal = Some(terminal.clone());
            live.publish(terminal);
            live.subscribers.clear();
            live.output_log.close();
            live.stdout_log.close();
        }
        // A job that ends while queued gets no later heartbeat to clear it from `health.staleBlockers` (BR26).
        let ended = lock(job).id.clone();
        lock(&self.stale_blockers).remove(&ended);
        self.log(json!({ "type": "TERMINAL", "id": id, "status": "FAILED", "exitCode": 125, "forced": true }));
        self.retire(&id);
    }

    // Releases what a finished job may still hold when its task ended abnormally: its cache admission, and
    // the workspace's active-writer marker if the receipt path never cleared it. The scheduler permit and the
    // generation lease are dropped with the task's stack; this covers the state that outlives it.
    pub(super) fn release_job_resources(&self, job: &Arc<Mutex<Job>>, clear_workspace: bool) {
        let (id, workspace_root, artifact_write, cache) = {
            let mut live = lock(job);
            (live.id.clone(), live.state_root(), live.capability.artifact_write, live.cache_prepared.take())
        };
        if let Some(prepared) = cache {
            if let Some(job_id) = prepared.job_id {
                self.cache.spawn_always(move |cache| cache.release_job(&job_id));
            }
        }
        if let (Some(root), true, true) = (workspace_root, artifact_write, clear_workspace) {
            if self.state.workspace(Path::new(&root)).is_ok_and(|ws| ws.state.active.as_ref().is_some_and(|a| a.id == id)) {
                let receipt = lock(job).terminal.as_ref().and_then(|t| t.get("receipt").cloned()).unwrap_or_else(|| json!({ "id": id, "state": "FAILED" }));
                if let Err(error) = self.state.finish(Path::new(&root), &id, receipt) {
                    self.log(json!({ "type": "WORKSPACE_RELEASE_FAILED", "id": id, "error": error.message }));
                }
            }
        }
    }

    // The last guard on #92: a process the broker started for a job must be gone once the job is terminal,
    // or it keeps holding what it opened, cargo's package-cache lock among it, until the broker restarts.
    // If the job's recorded root is still the same process, reaps its tree (identity-checked, so a reused
    // pid is never touched), logs it, and marks the job's tree unreaped when that did not finish it, which
    // makes a job waiting on the same lock name this one as a possible holder.
    pub(super) async fn reap_process_that_outlived_job(&self, job: &Arc<Mutex<Job>>) {
        let (id, ownership) = {
            let live = lock(job);
            (live.id.clone(), live.process_ownership.clone())
        };
        let Some(identity) = ThinState::identity_of(ownership.as_ref()) else { return };
        // Strictly the same process: an unverifiable start time is not proof enough to signal anything here.
        let still_there = tokio::task::spawn_blocking(move || rustright_process::identity_state(&identity)).await.is_ok_and(|state| state == rustright_process::IdentityState::Same);
        if !still_there {
            return;
        }
        let reaper = self.reaper.clone();
        let state = tokio::task::spawn_blocking(move || (reaper)(&identity)).await.unwrap_or(ReapState::ReapPending);
        let reaped = state == ReapState::Reaped;
        lock(job).tree_unreaped = !reaped;
        self.log(json!({ "type": "PROCESS_OUTLIVED_JOB", "id": id, "pid": identity.pid, "reaped": reaped }));
    }

    pub(super) fn classify_error(&self, job: &Arc<Mutex<Job>>, error: &RkError) -> (JobState, Option<String>) {
        let code = error.code.map(|c| c.as_str().to_owned());
        let cancelled = lock(job).cancel_reason.clone();
        if let Some(reason) = cancelled {
            let status = if is_deadline_reason(&reason) { JobState::TimedOut } else { JobState::Cancelled };
            return (status, Some(reason));
        }
        match code.as_deref() {
            Some("RK_QUEUE_CANCELLED") => (JobState::Cancelled, code),
            Some("RK_SCCACHE_UNAVAILABLE" | "CACHE_ADMISSION_BLOCKED" | "RK_CLASS1_UNAVAILABLE" | "RK_INTERNAL_DRIVE_REFUSED") => (JobState::Rejected, code),
            // The workspace's restart recovery outlasted the queue wait (GB-78): nothing was admitted, and the request can be retried.
            Some(RK_RECOVERY_PENDING) => (JobState::Rejected, code),
            // Attested-run and adapter refusals happen before any process starts.
            Some("RK_INPUT_MANIFEST_MISMATCH" | "RK_INPUT_BOUNDARY_INCOMPLETE" | "RK_OUTPUT_ROOT_INVALID" | "RK_ADAPTER_DIGEST_MISMATCH") => (JobState::Rejected, code),
            // A request that required a warm target is refused before spawn when the generation is cold.
            Some(RK_TARGET_COLD) => (JobState::Rejected, code),
            // Ownership refusals (enforce) carry their typed verdict code and reject before capacity is taken.
            Some(code_text) if code_text.starts_with("RK_OWNERSHIP_") => (JobState::Rejected, code),
            _ => (JobState::Failed, code),
        }
    }

    // Consumes the stream or census measured during the run and classifies cold start.

    // Records a timed completion step of a job: its step log (the receipt's `steps`) and one `JOB_STEP` line, so a slow
    // stretch between the child's exit and the receipt is named (the 28-minute gap).
    pub(super) fn mark_step(&self, job: &Arc<Mutex<Job>>, step: &'static str) {
        let at = self.now();
        let id = {
            let mut live = lock(job);
            live.enter_step(step, at);
            live.id.clone()
        };
        self.log(json!({ "type": "JOB_STEP", "id": id, "step": step, "at": iso(at) }));
    }

    // Windows (BR11): waits, on a blocking thread and with no lock held, for the job's tree Job Object to report empty within
    // the lease's deadline, and records the proof on the lease for `confirm_reaped`. Elsewhere, and without a lease or an
    // attached job, it does nothing: nothing unproven is read as empty.

    // One `JOB_STEP` line for a completion step already entered in the job's step log (or one that is not a step of its
    // own, such as the survivor scan or the lease release), so the gap between the child's exit and the receipt is timed.
    pub(super) fn log_step(&self, job: &Arc<Mutex<Job>>, step: &'static str) {
        let id = lock(job).id.clone();
        self.log(json!({ "type": "JOB_STEP", "id": id, "step": step, "at": iso(self.now()) }));
    }

    // `<id>.evidence.json` beside the job's log, and each compact field names that file by path and sha256 in `detail`.
    // A file that cannot be written leaves `detail` with a null path and sha256 and the reason, so the receipt still
    // says what it could not keep.

    // Receipt, uncertain-writer hold, retirement and maintenance.
    // Retries a failed terminal write every [`RECEIPT_RETRY_EVERY`] for up to [`RECEIPT_RETRY_FOR`].
    pub(super) async fn retry_terminal_persist(self: Arc<Self>, release_root: Option<String>, id: String, receipt: Value, keep_journal: bool) {
        let started = std::time::Instant::now();
        let mut attempts = 0u32;
        while started.elapsed() < RECEIPT_RETRY_FOR {
            tokio::time::sleep(RECEIPT_RETRY_EVERY).await;
            attempts += 1;
            let inner = self.clone();
            let (root, job_id, body) = (release_root.clone(), id.clone(), receipt.clone());
            // Off the runtime: a write to a stalled volume can block its thread.
            let result = tokio::task::spawn_blocking(move || persist_terminal(&inner.state, root.as_deref(), &job_id, &body)).await;
            if let Ok(Ok(())) = result {
                if !keep_journal {
                    self.journal_forget(&id);
                }
                self.log(json!({ "type": "RECEIPT_WRITE_RECOVERED", "id": id, "attempts": attempts, "rootReleased": release_root.is_some() }));
                return;
            }
        }
        self.log(json!({ "type": "RECEIPT_WRITE_ABANDONED", "id": id, "attempts": attempts, "rootHeld": release_root.is_some() }));
    }

    pub(super) async fn finish(self: &Arc<Self>, job: &Arc<Mutex<Job>>, status: JobState, details: Details) {
        self.finish_claimed(job, status, details, false).await;
    }

    pub(super) async fn finish_cancelled_orphan(self: &Arc<Self>, job: &Arc<Mutex<Job>>, report: ReapReport) {
        if !report.reaped {
            return;
        }
        let reason = lock(job).cancel_reason.clone().unwrap_or_else(|| "explicit-cancel".into());
        let status = if is_deadline_reason(&reason) { JobState::TimedOut } else { JobState::Cancelled };
        let details = Details { exit_code: 125, signal: None, reason: Some(reason), error: Some("cancelled: the job's process was already gone".into()), reap: Some(report) };
        self.finish_claimed(job, status, details, true).await;
    }

    async fn finish_claimed(self: &Arc<Self>, job: &Arc<Mutex<Job>>, mut status: JobState, mut details: Details, orphan_only: bool) {
        let Some(_owner) = Self::claim_finish(job, orphan_only).await else { return };
        let terminal_at = self.now();
        {
            let mut live = lock(job);
            // claim_finish froze cancellation before yielding. Honour cancellation recorded after
            // exit_outcome/classify_error chose a provisional result; later requests are evidence only.
            if let Some(reason) = live.cancel_reason.as_deref() {
                status = if is_deadline_reason(reason) { JobState::TimedOut } else { JobState::Cancelled };
                details.reason = Some(if reason == "lock-wait-timeout" { RK_LOCK_WAIT_TIMEOUT.to_owned() } else { reason.to_owned() });
            }
            live.finish_lock_wait(self.now());
            // A tree not confirmed gone may still hold a cargo lock: a job waiting on that lock names it (#92).
            live.tree_unreaped = live.spawn_unconfirmed
                || details.reap.as_ref().is_some_and(|report| !report.is_complete())
                || (live.gate_binding.is_some() && live.parent_id.is_none() && live.process_ownership.is_some() && !live.survivor_scan.tree_stopped());
            if live.gate_binding.is_some() && live.tree_unreaped {
                live.closed_admission = true;
                self.journal.recovered.store(false, Ordering::SeqCst);
                self.note_admission_closed();
            }
            live.phase = "FINALIZING";
            live.enter_step("evidence", self.now());
            // From here a child asking to be admitted under this root is refused (`record_nested_child`).
            live.nested_sealed = true;
        }
        // Seal before waiting: cancellation cannot change an outcome while finalization is queued.
        // L10: bounded on its own, outside the compile budget. `finish` never waits on another job's finish, so the bound cannot deadlock.
        let _slot = self.finish_slots.acquire().await.ok();
        self.log_step(job, "evidence");
        // Update nested admission ledger before parent shutdown checks its children.
        self.update_nested_ledger_row(job, status, details.exit_code);
        // A delegated child rolls its round trip and broker time into its live root.
        let (child_id, parent_id, child_started) = {
            let live = lock(job);
            (live.id.clone(), live.parent_id.clone(), live.started_at)
        };
        if let Some(parent_id) = &parent_id {
            if let Some(parent_job) = self.job(parent_id) {
                let mut parent_live = lock(&parent_job);
                if parent_live.terminal.is_none() {
                    parent_live.compiler_children.push(child_id.clone());
                    parent_live.compiler_round_trips += 1;
                    if let Some(started) = child_started {
                        parent_live.compiler_broker_ms += terminal_at.saturating_sub(started);
                    }
                }
            }
        }
        let (compiler_round_trips, compiler_broker_ms, resident_at) = {
            let live = lock(job);
            (live.compiler_round_trips, live.compiler_broker_ms, live.resident_at)
        };
        let (
            id,
            shim,
            command,
            argv,
            workspace_root,
            repository_root,
            artifact_write,
            resident,
            generation,
            cancel,
            output,
            submitted_at,
            started_at,
            process_ownership,
            coalesced,
            cache_result,
            cache_profile,
            target,
            priority,
            capability_compile,
            lane,
        ) = {
            let live = lock(job);
            (
                live.id.clone(),
                live.shim.clone(),
                live.command.clone(),
                redact_credential_argv(&live.shim, &live.invoke_argv),
                live.workspace_root.clone(),
                live.repository_root.clone(),
                live.capability.artifact_write,
                live.resident_at.is_some(),
                live.generation,
                live.cancel_provenance
                    .map(|source| json!({ "source": source, "reason": live.cancel_reason, "cancelReason": live.cancel_kind, "requester": live.cancel_requester, "requests": live.cancel_requests })),
                live.output_json(),
                live.submitted_at,
                live.started_at,
                live.process_ownership.clone(),
                live.coalesced_clients,
                live.cache_result_hint.clone(),
                cache_profile(&live.shim, &live.invoke_argv),
                live.target_triple.clone(),
                live.priority,
                live.capability.compile,
                live.lane,
            )
        };
        let _ = (shim.as_str(), &argv);
        let cancel_kind = lock(job).cancel_kind;
        let lock_wait_units = lock(job).lock_wait_units.as_ref().map(LockWaitUnits::to_json);
        let uncertain = artifact_write && !resident && lock(job).tree_unreaped;
        let generation_out = generation;
        // The workspace the job held (hold, release, last good build).
        let state_root = lock(job).state_root();
        // A tree that is not confirmed dead never moves the build folder (BROKER-CONTRACT §3): the writer's record
        // ends so the workspace takes its next job, and the same generation is pinned for the process until a reap
        // check proves it gone. The receipt names the generation the job ran in, which stays the workspace's.
        if uncertain {
            if let Some(root) = state_root.as_deref() {
                match self.state.hold_unreaped_writer(Path::new(root), &id) {
                    Ok(pin) => self.log(json!({ "type": "UNREAPED_WRITER_HELD", "id": id, "workspace": root, "generation": pin.generation, "pin": pin.id })),
                    Err(error) => self.log(json!({ "type": "UNREAPED_WRITER_HOLD_FAILED", "id": id, "workspace": root, "error": error.message })),
                }
            }
        }
        let queue_ms = started_at.map(|s| s.saturating_sub(submitted_at));
        let run_ms = started_at.map(|s| terminal_at.saturating_sub(s));
        // One post-job snapshot check runs off async workers after process-tree shutdown.
        let evidence_started = self.now();
        let gate_binding = {
            let live = lock(job);
            live.parent_id.is_none().then(|| live.gate_binding.clone()).flatten()
        };
        // Reset jobs check their immutable source once at exit. Cargo freshness causes do not
        // decide whether a successful invocation passes.
        // B04: how long the exit verification of the snapshot took (`afterExitMs.snapshotVerify`); null when none ran.
        let mut snapshot_verify_ms: Option<u64> = None;
        let gate_failure = if let Some(binding) = &gate_binding {
            if started_at.is_some() && (details.reap.as_ref().is_none_or(|report| !report.is_complete()) || !lock(job).survivor_scan.tree_stopped()) {
                Some("snapshot cannot be verified until its complete process tree is stopped".to_owned())
            } else if matches!(status, JobState::Succeeded | JobState::Failed) {
                let binding = binding.clone();
                let verify_started = self.now();
                let verified = tokio::task::spawn_blocking(move || {
                    binding.recheck().map_err(|error| error.message)?;
                    let tree = super::super::snapshot_tree::verify_snapshot(&binding.primary, &binding.snapshot, &binding.commit)?;
                    if tree != binding.tree {
                        return Err("snapshot no longer matches the admitted tree".to_owned());
                    }
                    Ok::<(), String>(())
                })
                .await;
                snapshot_verify_ms = Some(self.now().saturating_sub(verify_started));
                match verified {
                    Ok(result) => result.err(),
                    Err(error) => Some(format!("snapshot exit verification failed: {error}")),
                }
            } else {
                None
            }
        } else {
            None
        };
        let evidence_ms = self.now().saturating_sub(evidence_started);
        let checked = matches!(status, JobState::Succeeded | JobState::Failed);
        // GB-66: the identity is built once, fallibly. If it cannot be (the tool changed or vanished after admission) the receipt says so in typed form
        // and the job fails; an empty name or digest is never signed.
        // B03: a job whose permit was released ahead of this receipt read the identity before the release.
        let toolchain_identity = (parent_id.is_none() && shim == "cargo" && capability_compile).then(|| lock(job).toolchain_identity_early.take().unwrap_or_else(|| self.checked_toolchain_identity()));
        let toolchain_failure = toolchain_identity.as_ref().and_then(|identity| identity.as_ref().err().cloned());
        let judged_failed = toolchain_failure.is_some() || gate_failure.is_some();
        let broker_failed = judged_failed;
        // Bind post-run check results beside actual process status in signed provenance.
        let failed_checks: Vec<&str> = [toolchain_failure.as_ref().map(|_| "toolchainIdentity"), gate_failure.as_ref().map(|_| "snapshot")].into_iter().flatten().collect();
        let post_checks = json!({ "schema": "rustright.post-checks.v1", "ran": checked, "failed": failed_checks });
        let status = if broker_failed { JobState::Failed } else { status };
        // E2E L0-08 / L6-08: a job the broker fails after its process exited 0 must not make the CLIENT exit 0 (a script reads `rustright cargo build`'s status), and
        // the stream must say why. A cancellation winning after process exit follows the same rule.
        // Terminal RESULT gets 125; receipt exit/exitCode & signed result keep actual process exit.
        let terminal_exit = if matches!(details.reason.as_deref(), Some("stalled" | RK_LOCK_WAIT_TIMEOUT)) {
            STALL_EXIT_CODE
        } else if status != JobState::Succeeded && details.exit_code == 0 {
            125
        } else {
            details.exit_code
        };
        // Completion diagnostics (process ownership & post-job snapshot proof) are part of the
        // job's wall time: the total is taken after them, not at the process's end.
        let receipt_at = self.now();
        {
            lock(job).enter_step("receipt", receipt_at);
        }
        self.log_step(job, "receipt");
        // Measured memory: the tree's peak over the run, kept for admission of its kind of root.
        let (peak_memory, memory_samples, sampled_every_ms, observed_key, observed_coarse_key, memory_fidelity) = {
            let live = lock(job);
            (live.peak_memory_bytes, live.memory_samples, live.sample_every_ms, live.observed_key.clone(), live.observed_coarse_key.clone(), live.memory_fidelity)
        };
        // The fast phase of the sampler (`sampling`): how many of the samples it took, at what interval and for how long. `null` for a job that had none.
        let (fast_samples, fast_every_ms, fast_window_ms) = {
            let live = lock(job);
            let phase = live.fast_sample_every_ms > 0;
            (live.fast_samples, phase.then_some(live.fast_sample_every_ms), phase.then_some(live.fast_sample_window_ms))
        };
        let (scheduler_evidence, granted_jobs, steps) = {
            let live = lock(job);
            let steps: Vec<Value> = live.step_log.iter().map(|(step, at)| json!({ "step": step, "atMs": at.saturating_sub(submitted_at) })).collect();
            (live.scheduler.to_json(live.started_at, iso), live.scheduler.granted_jobs, steps)
        };
        let mut receipt = json!({
            "id": id,
            "state": status.wire(),
            "status": status.wire(),
            "command": command,
            "argv": argv,
            "workspace": workspace_root,
            "repository": repository_root,
            "profile": cache_profile,
            "targetTriple": target,
            "generation": if artifact_write { generation_out } else { None },
            "priority": priority,
            "lane": lane,
            "totalMs": receipt_at.saturating_sub(submitted_at),
            "diagnosticsMs": receipt_at.saturating_sub(terminal_at),
            "queueMs": queue_ms,
            "runMs": run_ms.unwrap_or(0),
            "residentAt": resident_at.map(iso),
            "residentMs": resident_at.map(|at| terminal_at.saturating_sub(at)),
            "buildPermitMs": started_at.map(|start| resident_at.unwrap_or(terminal_at).saturating_sub(start)),
            "exitCode": details.exit_code,
            "signal": details.signal,
            "postChecks": post_checks,
            "reason": details.reason,
            "error": details.error,
            "cancellation": cancel,
            "cancelReason": cancel_kind,
            // ADR-0002: a costed root's units during its Cargo lock waits; null for a nested or uncosted job.
            "lockWaitUnits": lock_wait_units,
            "cache": cache_result.clone().unwrap_or_else(|| json!({ "mode": "direct", "status": "NOT_APPLICABLE", "delta": null })),
            // Step 1B: sccache hit/miss counts (the per-language delta summed to a number) and the compile command.
            "sccache": {
                "hits": cache_result.as_ref().and_then(|c| c.get("delta")).and_then(|d| d.get("cache_hits")).map(|v| json!(rustright_cache::telemetry::total_counts(Some(v)))).unwrap_or(Value::Null),
                "misses": cache_result.as_ref().and_then(|c| c.get("delta")).and_then(|d| d.get("cache_misses")).map(|v| json!(rustright_cache::telemetry::total_counts(Some(v)))).unwrap_or(Value::Null),
                "command": lock(job).command.clone(),
            },
            "coalescedClients": coalesced,
            "ownership": { "status": "not-evaluated" },
            "scheduler": scheduler_evidence,
            // Each step entered, as ms after submission: where queue and prepare time went.
            "steps": steps,
            "grantedJobs": granted_jobs,
            "processOwnership": process_ownership,
            "reap": details.reap,
            "submittedAt": iso(submitted_at),
            "terminalAt": iso(terminal_at),
            "output": output,
            "lockWaitMs": lock(job).lock_wait_total_ms(terminal_at),
            "discoveryMs": lock(job).discovery_ms,
            "outputDroppedBytes": lock(job).output_dropped_bytes,
            // Round trips and broker time are reported once, on the admitted root.
            "compilerBrokerRoundTrips": if parent_id.is_none() { json!(compiler_round_trips) } else { Value::Null },
            "compilerBrokerMs": if parent_id.is_none() { json!(compiler_broker_ms) } else { Value::Null },
            "indexRefreshRetried": lock(job).index_refresh_retried,
            "evidenceClass": "class2",
            "compilerRequired": capability_compile,
        });
        if let Some(binding) = &gate_binding {
            receipt["commit"] = json!(binding.commit);
            receipt["outputDir"] = json!(binding.output_dir);
            receipt["gate"] = json!({
                "commit": binding.commit, "tree": binding.tree,
                "snapshot": binding.snapshot, "classA": binding.class_a, "classASha256": binding.class_a_sha256,
                "snapshotUnchanged": checked && gate_failure.is_none(),
            });
            if let Some(reason) = &gate_failure {
                receipt["code"] = json!("RK_SNAPSHOT_CHANGED");
                receipt["error"] = json!(reason);
            }
        }
        // BR19 (GB-11): the granted resources beside the measured ones, the effective profile, the stage and the environment that reached the job.
        let (granted_units, stage_name, stage_source, environment_names) = {
            let live = lock(job);
            let command = (live.shim == "cargo")
                .then(|| rustright_policy::command_policy::command_index(&live.invoke_argv).map(|at| rustright_policy::cargo_argv::canonical_cargo_command(&live.invoke_argv[at]).to_owned()))
                .flatten();
            let (name, source) = match (&live.adapter, command) {
                (Some((id, _)), _) => (id.clone(), "adapter"),
                (None, Some(command)) => (command, "command"),
                (None, None) => (live.shim.clone(), "shim"),
            };
            let mut values: BTreeMap<String, String> = BTreeMap::new();
            for (key, value) in live.request_environment.iter().chain(live.test_environment.iter()) {
                values.insert(key.clone(), rustright_protocol::attestation::sha256_hex(value.as_bytes()));
            }
            // The admitted `RUSTDOCFLAGS` reached the job as the broker set it, so the caller-controlled digest covers it.
            if live.rustdoc_deny_warnings {
                values.insert("RUSTDOCFLAGS".to_owned(), rustright_protocol::attestation::sha256_hex(rustright_policy::environment::RUSTDOC_DENY_WARNINGS.as_bytes()));
            }
            (live.scheduler.granted_units, name, source, (values, live.dropped_env.clone()))
        };
        let unknown = |reason: &str| json!({ "state": "UNKNOWN", "reason": reason });
        let (forwarded, dropped) = (environment_names.0.keys().cloned().collect::<Vec<_>>(), environment_names.1);
        receipt["profile"] = json!(effective_profile(&shim, &argv, cache_profile));
        receipt["stage"] = json!({ "name": stage_name, "source": stage_source });
        receipt["resources"] = json!({
            "grantedJobs": granted_jobs.map_or_else(|| unknown("the scheduler granted no job count (an uncosted job)"), |jobs| json!(jobs)),
            "memoryReservation": granted_units
                .map_or_else(|| unknown("the scheduler granted no budget units (an uncosted job)"), |units| json!(u64::from(units) * rustright_config::host_sizing::MEASURED_BUILD_MEMORY_PER_JOB_BYTES)),
            "priority": priority,
            "peakRssBytes": peak_memory,
            // `samples` is every reading, the fast ones included; `sampledEveryMs` is the steady interval that follows the fast phase.
            "samples": memory_samples,
            "sampledEveryMs": sampled_every_ms,
            "fastSamples": fast_samples,
            "fastSampledEveryMs": fast_every_ms,
            "fastSampleWindowMs": fast_window_ms,
        });
        // GB-88: how the memory figure admission used was found: the root's exact cohort, the coarse series (a population mixed across components, targets,
        // features and toolchains, never an exact baseline), or none (the one-unit estimate).
        receipt["memoryCohort"] = json!({ "fidelity": memory_fidelity.map_or("unknown", |fidelity| fidelity.wire()) });
        // The digest covers the name and the sha256 of each value the caller controlled (the request environment and the forwarded test
        // environment), never a value itself; broker-injected variables are named by `writeLocations`.
        receipt["environment"] = json!({
            "digest": rustright_protocol::attestation::sha256_hex(rustright_protocol::attestation::canonical_json(&json!(environment_names.0)).as_bytes()),
            "forwarded": forwarded,
            "dropped": dropped,
        });
        if parent_id.is_none() {
            // `resumes` is how many times the journal re-admitted this request after a restart or a cutover stop.
            let resumes = self.resumes_of(&id);
            if resumes > 0 {
                receipt["resumes"] = json!(resumes);
            }
            receipt["idempotency"] = json!(if self.idempotency_of(&id) == rustright_state::Idempotency::NonIdempotent { "non-idempotent" } else { "idempotent" });
            // What the id named (GB-74): a later submit under the same id is judged against it once the journal record is gone.
            if let Some(fingerprint) = self.request_fingerprint_of(&id) {
                receipt["requestFingerprint"] = json!(fingerprint);
            }
        }
        // The phases behind `diagnosticsMs` (#73): a phase that did not run is null, one that hit its bound says so.
        receipt["diagnostics"] = json!({
            "ownershipScanMs": 0,
            "ownershipScanTimedOut": false,
            "evidenceMs": evidence_ms,
            "evidenceTimedOut": false,

            "boundaryMs": Value::Null,
        });
        receipt["compilerIdentity"] = self.compiler_identity.clone();
        // A request that required a warm target: the verdict it was judged by at START.
        if let Some(warmth) = lock(job).warmth_at_start.clone() {
            receipt["warmthAtStart"] = warmth;
        }
        // The exact cohort a Cargo root belongs to: what cache hit rates are grouped by.
        receipt["cacheCohort"] = if shim == "cargo" {
            let cargo_argv = argv.split(|v| v == "--").next().unwrap_or(&argv).to_vec();
            let cohort = cargo_cohort(&CohortInput {
                argv: cargo_argv,
                command: None,
                workspace: workspace_root.clone().unwrap_or_default(),
                profile: Some(cache_profile.to_owned()),
                target_triple: target.clone(),
                toolchain: self.rustup_toolchain.clone(),
                compiler_identity: Some(self.compiler_identity.clone()),
                cache_epoch: None,
                platform: rustright_policy::repository::current_platform().to_owned(),
                host_arch: std::env::consts::ARCH.to_owned(),
                host_name: self.host_name.clone(),
            });
            serde_json::to_value(&cohort).unwrap_or(Value::Null)
        } else {
            Value::Null
        };
        receipt["writeLocations"] = json!(lock(job).write_locations.clone());
        // Each lock this job waited on and which broker jobs may have held it (#92).
        let lock_waits = lock(job).lock_wait_log.clone();
        if !lock_waits.is_empty() {
            receipt["lockWaits"] = json!(lock_waits);
        }
        let declared = lock(job).test_environment.clone();
        if !declared.is_empty() {
            // Names and a digest of each value: the receipt shows what reached the tests without copying values.
            receipt["testEnvironment"] = json!(test_env_digests(&declared).iter().map(|(name, digest)| json!({ "name": name, "sha256": digest })).collect::<Vec<_>>());
            // Names the host's `buildRules.forwardTestEnv` admitted (not the repository's own declaration).
            let forwarded = lock(job).forwarded_env.clone();
            if !forwarded.is_empty() {
                receipt["forwardedEnv"] = json!(forwarded);
            }
        }
        // Storage was low when this root was admitted: the pass it ran and what it freed (the `STORAGE_LOW` event's numbers).
        if let Some(storage) = lock(&self.storage_low).remove(&id) {
            receipt["storage"] = storage;
        }
        // The contract's receipt names (BROKER-CONTRACT section 3, gate contract section 1). The values are the ones
        // this receipt already carries, under the contract's names. An attested receipt signs them directly.
        receipt["exit"] = json!(details.exit_code);
        let (entered_at, permit_at, bind_ms, after_exit_bind_ms, exit_phases) = {
            let live = lock(job);
            // B04: ms from the process's exit to each of these; null for a phase that did not run (a job that never ran, or one that held its permit
            // until this receipt was written).
            let since_exit = |at: Option<u64>| live.process_exit_at.zip(at).map(|(exit, at)| at.saturating_sub(exit));
            (
                live.scheduler.entered_at,
                live.scheduler.permit_at,
                live.bind_ms,
                live.after_exit_bind_ms,
                (since_exit(live.reap_proof_at), since_exit(live.cache_finish_at), since_exit(live.scheduler.permit_released_at)),
            )
        };
        // `admission`: submission until the root asked the scheduler for a permit. `queue`: that request until the
        // permit. `cargo`: the process's run. `diagnostics`: the completion phases up to the point the receipt is
        // signed, so the signature can cover it (the boundary walk of an attested root comes after and is reported
        // only as `diagnostics.boundaryMs`). A phase that did not run is null.
        receipt["timingsMs"] = json!({
            "admission": entered_at.map(|entered| entered.saturating_sub(submitted_at)),
            "queue": entered_at.zip(permit_at).map(|(entered, permit)| permit.saturating_sub(entered)),
            "bind": bind_ms,
            "cargo": run_ms,
            "afterExitBind": after_exit_bind_ms,
            "diagnostics": receipt_at.saturating_sub(terminal_at),
        });
        // B04: where the time between the process's exit and the next job's start went. Its own object, outside the signed `timingsMs`:
        // every verifier requires that one to hold exactly the six contract phases (rustright-protocol `RESULT_TIMING_FIELDS`), so a
        // key added there makes every installed verifier refuse the receipt.
        receipt["afterExitMs"] = json!({
            "exitToReapProof": exit_phases.0,
            "exitToCacheFinish": exit_phases.1,
            "exitToPermitRelease": exit_phases.2,
            "snapshotVerify": snapshot_verify_ms,
        });
        // The path of the job's output log (`output.log.path`) when one was written, otherwise null.
        receipt["diagnosticsPath"] = receipt["output"]["log"]["path"].clone();
        if let Some(parent) = &parent_id {
            receipt["nestedOf"] = json!(parent);
            if let Some(target) = lock(job).nested_target.clone() {
                receipt["nestedTarget"] = json!(target);
            }
        }
        let survivors = lock(job).survivors.clone();
        if !survivors.is_empty() {
            // Processes that outlived the job, found by its environment marker. Reported, not stopped.
            receipt["survivors"] = json!(survivors);
            if let Some(stopped) = super::super::survivors::stopped_report(&survivors) {
                receipt["survivorsStopped"] = stopped;
            }
        }
        // Every root receipt says what was asked and what ran (`docs/contracts/attested-runs.md`, section 3).
        if parent_id.is_none() {
            let (requested, transformations, executable) = {
                let live = lock(job);
                (live.requested_argv.clone(), live.transformations.clone(), live.executable.clone())
            };
            // What ran differs from the request's argv for an adapter, and for a root given the quiet override.
            let respawned = lock(job).adapter.is_some() || transformations.iter().any(|change| change["kind"] == "quiet-off");
            let effective = executable.as_ref().and_then(|e| e.get("argv").cloned()).filter(|_| respawned).unwrap_or_else(|| json!(argv));
            let effective = match serde_json::from_value::<Vec<String>>(effective.clone()) {
                Ok(list) => json!(redact_credential_argv(&shim, &list)),
                Err(_) => effective,
            };
            receipt["requestedArgv"] = json!(redact_credential_argv(&shim, &requested));
            receipt["effectiveArgv"] = effective;
            receipt["transformations"] = json!(transformations);
            // A native build tool's managed call (RR-NATIVE): the outputs the broker owns for it, as the signed `executable.managedOutputs` binds them.
            if let Some(managed) = executable.as_ref().and_then(|e| e.get("managedOutputs")) {
                receipt["nativeOutputs"] = managed.clone();
            }
        }
        // Classify the executed argv, not whether normalization changed it: callers may already supply --no-run (#235).
        let compiled_tests = {
            let live = lock(job);
            status == JobState::Succeeded && compile_only_cargo_test(&live.shim, &live.invoke_argv)
        };
        // A compile-only cargo test names every test executable it built, with its sha256, in the signed stage evidence, so the gate runs only a
        // binary the broker compiled (#224). Present exactly when the job ends COMPILED_READY_FOR_TESTING; otherwise null with the reason.
        if compiled_tests {
            // B03: read before the permit was released when it was; otherwise read now, under the permit this job still holds.
            let early = lock(job).early_test_executables.take();
            let (list, reason) = match early {
                Some(claim) => claim,
                None => self.test_executables_claim(job).await,
            };
            receipt["testExecutables"] = list;
            if let Some(reason) = reason {
                receipt["testExecutablesReason"] = json!(reason);
            }
        }
        if parent_id.is_none() && shim == "cargo" && capability_compile {
            // One row per package and target, so a batched invocation reports each unit; and the toolchain it ran
            // with, recorded the same way for a batched run and a per-crate one.
            let (attribution, dropped) = {
                let mut live = lock(job);
                (live.attribution.take(), live.output_dropped_bytes)
            };
            receipt["attribution"] = attribution.map_or_else(|| json!({ "available": false, "reason": "cargo-json-message-format-not-requested" }), Attribution::summary);
            // The counts are read from the job's output; when some of it was dropped they are a floor, and the receipt says so.
            receipt["attribution"]["outputDropped"] = json!(dropped > 0);
            receipt["toolchain"] = match &toolchain_identity {
                Some(Ok(identity)) => json!(identity),
                Some(Err(reason)) => json!({ "state": "UNKNOWN", "reason": reason }),
                None => json!({ "state": "UNKNOWN", "reason": "no toolchain identity was built for this receipt" }),
            };
        }
        if let Some(reason) = &toolchain_failure {
            receipt["code"] = json!(rustright_policy::error::RK_TOOLCHAIN_IDENTITY_UNAVAILABLE);
            receipt["error"] = json!(format!("{}: {reason}", rustright_policy::error::RK_TOOLCHAIN_IDENTITY_UNAVAILABLE));
        }
        // The closure verdict is in; an unattested receipt has no boundary to wait for. An attested one is completed again with its boundary below.
        complete_post_checks(&mut receipt, None);
        // An attested root: observe the copied input once more, then sign the whole result.
        self.sign_attested_receipt(job, &mut receipt, details.reap.as_ref(), terminal_at, submitted_at).await;
        // E2E L5-03: the last facts the receipt can hold. A cancel that landed after the outcome was sealed is reported under its own field (and only when
        // the job was not cancelled, which is when `cancellation` is null); it is not signed, and it never becomes a `cancellation`. From here a new request
        // can no longer be recorded, so `request_cancel_by` refuses it like one for a finished job.
        {
            let mut live = lock(job);
            live.receipt_sealed = true;
            if receipt["cancellation"].is_null() {
                if let Some(late) = live.late_cancel.clone() {
                    receipt["lateCancelRequest"] = late;
                }
            }
        }
        let keep_journal = lock(job).tree_unreaped;
        let release_root = state_root.clone().filter(|_| artifact_write && !uncertain);
        self.mark_step(job, "receipt-write");
        let persisted = persist_terminal(&self.state, release_root.as_deref(), &id, &receipt);
        let receipt_persisted = persisted.is_ok();
        // The receipt first, the journal record second: a crash between them leaves a record with a receipt, which
        // recovery proves predecessor death before deleting it, without replay.
        if persisted.is_ok() && parent_id.is_none() && !keep_journal {
            self.journal_forget(&id);
        }
        if let Err(error) = persisted {
            self.log(json!({ "type": "RECEIPT_WRITE_FAILED", "id": id, "error": error.message }));
            // The receipt write is also what releases the workspace's active root. A data volume or workspace
            // that is briefly unreachable (a removable volume dropping) must not leave that root held until the
            // next broker restart, so the write is retried until it lands.
            let inner = self.clone();
            let (retry_id, retry_receipt) = (id.clone(), receipt.clone());
            tokio::spawn(async move { inner.retry_terminal_persist(release_root, retry_id, retry_receipt, keep_journal).await });
        }
        // A completed process is not a durable result until its receipt lands. Keep the journal
        // and return failure rather than allowing the gate to cache an unrecorded success.
        let status = if receipt_persisted { status } else { JobState::Failed };
        let terminal_exit = if receipt_persisted { terminal_exit } else { 125 };
        // A root Cargo compile that succeeded is the generation's last good build: what warm analysis is judged by.
        if status == JobState::Succeeded && parent_id.is_none() && shim == "cargo" && capability_compile && !uncertain {
            // Best-effort bookkeeping: never let it delay the job's terminal result.
            let (inner, root) = (self.clone(), state_root.clone());
            let (profile, target) = (cache_profile, target.clone().unwrap_or_else(|| "host".to_owned()));
            tokio::spawn(async move { inner.record_good_build(root, generation, profile, target).await });
        }
        let mut terminal = json!({ "type": "RESULT", "id": id, "exitCode": terminal_exit, "status": status.wire(), "receipt": receipt, "receiptPersisted": receipt_persisted });
        if receipt_persisted {
            terminal["receiptPath"] = json!(self.state.paths().receipts.join(format!("{id}.json")));
        } else {
            terminal["error"] = json!("RK_RECEIPT_WRITE_FAILED: terminal receipt could not be persisted");
        }
        // Adrian, 2026-11-02: "Broker must not report it as passed, it must report it as compiled and ready for testing". A cargo test or bench the broker
        // made compile-only (interface item 13) ends COMPILED_READY_FOR_TESTING, never as a test pass: the tests have not run.
        if compiled_tests {
            terminal["testState"] = json!("COMPILED_READY_FOR_TESTING");
            terminal["testsExecuted"] = json!(false);
        }
        {
            let mut live = lock(job);
            live.state = status;
            // A terminal job is no longer FINALIZING: status and the repository-busy check read it as ended.
            live.phase = "TERMINAL";
            live.step = "done";
            live.terminal_at = Some(terminal_at);
            live.terminal = Some(terminal.clone());
            live.publish(terminal.clone());
            live.subscribers.clear();
            live.output_log.close();
            live.stdout_log.close();
        }
        // A job that ends while queued gets no later heartbeat to clear it from `health.staleBlockers` (BR26).
        let ended = lock(job).id.clone();
        lock(&self.stale_blockers).remove(&ended);
        // A completed run is a representative measurement. A cancelled or failed one is a truncated peak: a
        // lower bound, which may only raise the highest peak seen for its kind of root.
        self.record_observed_peak(status, terminal_at, observed_key, observed_coarse_key, peak_memory);
        self.log(json!({ "type": "TERMINAL", "id": id, "status": status.wire(), "exitCode": details.exit_code, "generation": generation_out, "uncertainWriter": uncertain }));
        self.retire(&id);
        // Only when the pass is due (`bounds.gcIntervalMs` since the last one): a full pass after every artifact-writing job
        // walked the whole managed tree and trimmed under the workspace's Write permit, and the next root's admission waits for
        // a pass in flight (GB-39), so each build stalled the next by 20 s or more. Low storage is still met at admission.
        if artifact_write {
            let inner = self.clone();
            tokio::spawn(async move {
                inner.gc_interval_tick().await;
            });
        }
    }

    // What the registered toolchain is, for comparing against a generation's last good build: the configured
    // toolchain name and the digests of the registered `cargo` and `rustc`. A change to any is a different toolchain.
    //
    // This form tolerates a missing component (it compares against a recorded identity and never signs anything). Signed evidence and admission use
    // [`Self::checked_toolchain_identity`], which never fabricates an empty name or digest.
    pub(super) fn toolchain_identity(&self) -> String {
        let digest = |shim: &str| self.config.shims.get(shim).and_then(|id| lock(&self.tools).verify(id).ok()).map(|record| record.tool.sha256).unwrap_or_default();
        format!("{}|cargo:{}|rustc:{}", self.config.defaults.toolchain.as_deref().unwrap_or(""), digest("cargo"), digest("rustc"))
    }

    // GB-66: the toolchain identity a receipt signs, or why there is none: a configured toolchain name, and for `cargo` and `rustc` a registered tool
    // that verifies (readable, unchanged) with a well-formed sha256. Nothing is defaulted to an empty string.
    pub(super) fn checked_toolchain_identity(&self) -> Result<String, String> {
        let name = self.config.defaults.toolchain.as_deref().filter(|name| !name.is_empty()).ok_or("no toolchain name is configured (defaults.toolchain)")?;
        let mut digests = Vec::new();
        for shim in ["cargo", "rustc"] {
            let id = self.config.shims.get(shim).ok_or_else(|| format!("no {shim} is registered"))?;
            let record = lock(&self.tools).verify(id).map_err(|error| format!("{shim} ({id}) does not verify: {error}"))?;
            let sha = record.tool.sha256;
            if sha.len() != 64 || !sha.bytes().all(|b| b.is_ascii_hexdigit()) {
                return Err(format!("{shim} ({id}) has no well-formed sha256"));
            }
            digests.push(sha);
        }
        Ok(format!("{name}|cargo:{}|rustc:{}", digests[0], digests[1]))
    }

    // Records the toolchain and lockfile a successful root compile left its generation with (see `warmth`).
    // The lockfile is read after the build, so a lock Cargo itself refreshed during it is what is recorded. The
    // same goes for the `rustc` hash the target's fingerprints carry, with the build's profile and target:
    // eviction judges the current toolchain by this record alone. A `rustc` that cannot be read is recorded
    // absent, which leaves eviction without a toolchain rule.
    // Best effort: a failed write only means the next check is judged cold.
    pub(super) async fn record_good_build(self: &Arc<Self>, workspace_root: Option<String>, generation: Option<u32>, profile: &'static str, target: String) {
        let (Some(root), Some(generation)) = (workspace_root, generation) else { return };
        let (inner, toolchain, at) = (self.clone(), self.toolchain_identity(), iso(self.now()));
        let logged = root.clone();
        let outcome = tokio::task::spawn_blocking(move || {
            let cargo_lock_sha256 = warmth::cargo_lock_digest(Path::new(&root));
            // The `rustc` hash is the toolchain's: a record of this generation and toolchain already names it. Only a new generation
            // or toolchain (or a record without one) scans the target, which stats every unit and takes 20 s or more on a large one.
            let recorded = inner.state.workspace_observed(Path::new(&root)).ok().flatten().and_then(|ws| ws.state.last_good_build);
            let rustc = recorded_rustc(recorded.as_ref(), generation, &toolchain).or_else(|| inner.state.observed_rustc(Path::new(&root)).ok().flatten());
            let build = LastGoodBuild { generation, toolchain, cargo_lock_sha256, at, rustc, profile: Some(profile.to_owned()), target: Some(target) };
            inner.state.record_last_good_build(Path::new(&root), build)
        })
        .await;
        match outcome {
            Ok(Ok(_)) => {}
            Ok(Err(error)) => self.log(json!({ "type": "LAST_GOOD_BUILD_NOT_RECORDED", "workspace": logged, "error": error.message })),
            Err(error) => self.log(json!({ "type": "LAST_GOOD_BUILD_NOT_RECORDED", "workspace": logged, "error": error.to_string() })),
        }
    }

    // Keeps at most [`RETAINED_TERMINAL_JOBS`] finished jobs in memory. Older ones answer from receipts.
    //
    // A finished job that closed admission (its process tree is not proven gone) is never evicted: it goes to the back of the line instead. The re-read that reopens
    // the broker (`resolve_pending_reaps`), the drain list and the stale-lock proof all find such a job in this table, and the jobs refused
    // behind it finish at once, so 64 of them would otherwise push it out within seconds and leave the broker closed with nothing left to re-read
    // (review of efb46f2, 2026-11-16). Only the trees still unproven can exceed the bound.
    pub(super) fn retire(&self, id: &str) {
        let line: Vec<(String, Option<Arc<Mutex<Job>>>)> = {
            let mut table = self.table();
            table.terminal_order.push_back(id.to_owned());
            if table.terminal_order.len() <= RETAINED_TERMINAL_JOBS {
                return;
            }
            table.terminal_order.iter().map(|old| (old.clone(), table.jobs.get(old).cloned())).collect()
        };
        // Job locks are taken with the table lock released, as everywhere else.
        let unproven: std::collections::HashSet<String> = line
            .iter()
            .filter(|(_, job)| {
                job.as_ref().is_some_and(|job| {
                    let live = lock(job);
                    live.tree_unreaped && live.closed_admission
                })
            })
            .map(|(old, _)| old.clone())
            .collect();
        let mut table = self.table();
        let mut looked = 0;
        let total = table.terminal_order.len();
        while table.terminal_order.len() > RETAINED_TERMINAL_JOBS && looked < total {
            looked += 1;
            let Some(old) = table.terminal_order.pop_front() else { break };
            if unproven.contains(&old) {
                table.terminal_order.push_back(old);
            } else {
                table.jobs.remove(&old);
            }
        }
    }
}

/// The `rustc` hash a last good build already recorded for this generation and toolchain: the hash is the toolchain's, so a
/// record that matches both answers without scanning the target. `None` when there is no such record or it names none.
fn recorded_rustc(recorded: Option<&LastGoodBuild>, generation: u32, toolchain: &str) -> Option<String> {
    recorded.filter(|last| last.generation == generation && last.toolchain == toolchain).and_then(|last| last.rustc.clone())
}

pub(super) fn compile_only_cargo_test(shim: &str, argv: &[String]) -> bool {
    shim == "cargo"
        && rustright_policy::command_policy::command_index(argv).is_some_and(|at| matches!(rustright_policy::cargo_argv::canonical_cargo_command(&argv[at]), "test" | "bench"))
        && argv.iter().take_while(|arg| arg.as_str() != "--").any(|arg| arg == "--no-run")
}

#[cfg(test)]
mod recorded_rustc_tests {
    use super::*;

    fn build(generation: u32, toolchain: &str, rustc: Option<&str>) -> LastGoodBuild {
        LastGoodBuild { generation, toolchain: toolchain.into(), cargo_lock_sha256: None, at: "t".into(), rustc: rustc.map(Into::into), profile: None, target: None }
    }

    #[test]
    fn a_matching_record_answers_without_a_scan_and_anything_else_scans() {
        assert_eq!(recorded_rustc(Some(&build(3, "tc", Some("123"))), 3, "tc"), Some("123".into()));
        assert_eq!(recorded_rustc(Some(&build(2, "tc", Some("123"))), 3, "tc"), None, "another generation");
        assert_eq!(recorded_rustc(Some(&build(3, "old", Some("123"))), 3, "tc"), None, "another toolchain");
        assert_eq!(recorded_rustc(Some(&build(3, "tc", None)), 3, "tc"), None, "a record without a hash");
        assert_eq!(recorded_rustc(None, 3, "tc"), None, "no record");
    }
}
