//! Status: LIST, STATUS, WATCH and the job and broker summaries. A child of `service` so it reaches `Inner`.

use super::reap_pending_impl::{not_ready_reason, reap_pending_reason};
use super::*;

impl Inner {
    /// Acts on confirmed gateway death only. The cache reports failed probes
    /// against a live gateway as admission blocks instead, so nothing cancels then.
    pub(super) fn drain_cache_events(&self) {
        for event in self.unavailable.take() {
            let mut affected = Vec::new();
            for id in &event.affected_jobs {
                if let Some(job) = self.job(id) {
                    if self.request_cancel_detail(&job, "sccache-unavailable", format!("the sccache gateway (pid {:?}, epoch {}) died: {}", event.gateway_pid, event.epoch, event.reason)) {
                        affected.push(id.clone());
                    }
                }
            }
            self.log(json!({
                "type": "CACHE_RUNTIME_BLOCKED",
                "reason": event.reason,
                "epoch": event.epoch,
                "gatewayPid": event.gateway_pid,
                "affectedJobIds": affected,
            }));
        }
    }

    /// The broker's own state, so a client can tell queued from refused from restarting:
    /// `INITIALIZING` while restart recovery of the remaining workspaces runs (`recovery` carries
    /// `recovered/total`), `DRAINING` during a cutover drain or shutdown, otherwise `READY`.
    pub(super) fn broker_status(&self) -> Value {
        let progress = self.recovery.progress();
        let recovery_complete = progress.complete && self.journal.recovered.load(Ordering::SeqCst);
        let draining = self.stopping.load(Ordering::SeqCst) || self.cutover_drain_pending().unwrap_or(false);
        let phase = if draining {
            "DRAINING"
        } else if !recovery_complete {
            "INITIALIZING"
        } else {
            "READY"
        };
        let mut status = json!({
            "phase": phase,
            "recovery": { "recovered": progress.recovered, "total": progress.total, "complete": recovery_complete },
            "quietLease": self.quiet_health(),
            "staleBlockers": lock(&self.stale_blockers).values().cloned().collect::<Vec<Value>>(),
            // The host compile-token pool, active tokens & memory-pressure withholding.
            "tokens": self.tokens.as_ref().map(|pool| json!({ "size": pool.size(), "held": pool.held(), "withheld": pool.withheld() })),
        });
        if !recovery_complete {
            // Why the broker is not READY (rustright#241): the job and its reap reason when a process tree is unproven, else the recovery progress.
            let pending = self.reap_pending_rows();
            let quarantined = if pending.is_empty() && progress.complete { self.quarantine_block() } else { None };
            status["reason"] = json!(quarantined.unwrap_or_else(|| not_ready_reason(&pending, progress.recovered, progress.total, progress.complete)));
            status["reapPending"] = json!(pending.iter().map(|row| json!({ "id": row.id, "reason": row.reason })).collect::<Vec<Value>>());
        }
        status
    }

    /// Queue position and blockers of every ticket in the scheduler queue, by job id. Built before any job
    /// lock is taken: each blocker's command is read from its own job, one lock at a time.
    pub(super) fn queue_index(&self) -> QueueIndex {
        self.scheduler
            .queue_view()
            .into_iter()
            .map(|view| {
                let blockers = view
                    .blockers
                    .iter()
                    .map(|blocker| {
                        let command = self.job(&blocker.id).map(|job| lock(&job).command.clone());
                        json!({ "id": blocker.id, "reason": blocker.reason, "command": command })
                    })
                    .collect();
                (view.id, QueueEntry { position: view.position, blockers })
            })
            .collect()
    }

    /// Jobs that may hold the lock `waiter` is blocked on (#92): other root jobs with a broker-started process
    /// in the same scope (see [`Job::lock_candidate`]) whose recorded process the OS still shows. The result
    /// names broker jobs only; an empty list means the holder is not one of them. Reads the jobs one at a
    /// time, so call it with no job locked.
    pub(super) fn find_lock_holders(&self, waiter: &Arc<Mutex<Job>>) -> Vec<Value> {
        let (step, cargo_home, workspace) = {
            let live = lock(waiter);
            let Some((step, _)) = live.lock_wait else {
                return Vec::new();
            };
            (step, live.execution_environment.get("CARGO_HOME").cloned(), live.workspace_root.clone())
        };
        let now = self.now();
        let others: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().filter(|other| !Arc::ptr_eq(other, waiter)).cloned().collect();
        let mut holders: Vec<(String, Value)> = Vec::new();
        for other in others {
            let candidate = lock(&other).lock_candidate(step, cargo_home.as_deref(), workspace.as_deref(), now);
            let Some(mut candidate) = candidate else { continue };
            let alive = candidate.root.as_ref().is_some_and(rustright_process::is_same_process);
            // A live job whose process is gone holds nothing; an unreaped tree may outlive its root.
            if !alive && !candidate.tree_unreaped {
                continue;
            }
            candidate.row["rootAlive"] = json!(alive);
            let id = candidate.row["jobId"].as_str().unwrap_or_default().to_owned();
            holders.push((id, candidate.row));
        }
        holders.sort_by(|a, b| a.0.cmp(&b.0));
        holders.into_iter().map(|(_, row)| row).collect()
    }

    /// Looks up the holders of the lock `job` waits on and records them in its status and receipt; a change in
    /// who may hold it is also written to the broker log. No job may be locked by the caller.
    pub(super) fn refresh_lock_holders(&self, job: &Arc<Mutex<Job>>) {
        let holders = self.find_lock_holders(job);
        let at = self.now();
        let (id, step, changed, held_by) = {
            let mut live = lock(job);
            let step = live.lock_wait.map(|(step, _)| step);
            let held_by: Vec<Value> = holders.iter().map(|row| row["jobId"].clone()).collect();
            let changed = live.record_lock_holders(holders, at);
            (live.id.clone(), step, changed, held_by)
        };
        if let (true, Some(step)) = (changed, step) {
            self.log(json!({ "type": "LOCK_WAIT_HOLDERS", "id": id, "lock": step, "heldBy": held_by, "unattributed": held_by.is_empty(), "brokerPid": std::process::id() }));
        }
    }

    pub(super) fn job_summary(&self, job: &Job, queue: &QueueIndex) -> Value {
        let now = self.now();
        let mut summary = json!({
            "id": job.id,
            "state": job.state.wire(),
            "phase": job.phase,
            "command": job.command,
            "workspace": job.workspace_root,
            "lane": job.lane,
            "priority": job.priority,
            "submittedAt": iso(job.submitted_at),
            "startedAt": job.started_at.map(iso),
            "elapsedMs": job.terminal.as_ref().and_then(|t| t["receipt"]["totalMs"].as_u64()).unwrap_or_else(|| now.saturating_sub(job.submitted_at)),
            "queueMs": job.started_at.map(|s| s.saturating_sub(job.submitted_at)),
            "outputBytes": job.output_bytes,
            "indexRefreshRetried": job.index_refresh_retried,
            "lastOutputAt": job.last_output_at.map(iso),
            "attachedClients": job.subscribers.iter().filter(|watcher| !watcher.is_closed()).count(),
            "coalescedClients": job.coalesced_clients,
        });
        if !job.exclusive.is_empty() {
            summary["exclusive"] = json!(job.exclusive);
        }
        if let Some(lease) = &job.quiet_lease {
            summary["quietLease"] = json!(lease);
        }
        if job.tree_unreaped {
            // The tree is not proven gone: why (the reap record's reason), so a drain or restart names it.
            summary["treeUnreaped"] = json!(true);
            summary["reapPending"] = json!(reap_pending_reason(job));
        }
        if job.parent_id.is_none() {
            summary["idempotency"] = json!(if self.idempotency_of(&job.id) == rustright_state::Idempotency::NonIdempotent { "non-idempotent" } else { "idempotent" });
        }
        if job.is_live() {
            // Where a live job is and what holds it: `position` is 1-based among the scheduler's queue,
            // `blockers` are the active holders (or the reserved ticket) it waits behind.
            let queued = queue.get(&job.id);
            summary["step"] = json!(job.step);
            summary["lockWaitMs"] = json!(job.lock_wait_total_ms(now));
            if let Some(units) = &job.lock_wait_units {
                let mut record = units.to_json();
                record["lent"] = json!(units.lent_since.is_some());
                summary["lockWaitUnits"] = record;
            }
            if job.lock_wait.is_some() {
                // #92: who may hold the lock this job waits on. No holder is itself the finding: it is held
                // outside the broker's live jobs, or by a handle that outlived its job.
                summary["lockHolders"] = json!(job.lock_holders);
                if job.lock_holders.is_empty() && job.lock_wait_logged {
                    summary["lockHolderUnattributed"] = json!({
                        "reason": "no live broker job shares this lock: it is held by a process outside the broker's jobs, or by a handle that outlived its job",
                        "brokerPid": std::process::id(),
                    });
                }
            }
            summary["position"] = json!(queued.map(|entry| entry.position));
            summary["blockers"] = json!(queued.map(|entry| entry.blockers.clone()).unwrap_or_default());
            if let Some(hold) = &job.hold {
                // Held by a host condition before the scheduler queue: shown with the scheduler's blockers.
                summary["blockers"] = json!([hold]);
            }
        }
        if job.state == JobState::Running {
            let quiet = now.saturating_sub(job.last_output_at.or(job.started_at).unwrap_or(job.submitted_at));
            summary["stalledAt"] = json!(job.stalled_at.map(iso));
            summary["quietMs"] = json!(quiet);
        }
        summary
    }

    /// Running and queued root jobs grouped by the checkout they work in (its repository root, else the
    /// workspace), busiest first, so a pile-up from one source is visible at once.
    pub(super) fn owner_summary(&self) -> Vec<Value> {
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let mut owners: BTreeMap<String, (u64, u64)> = BTreeMap::new();
        for job in &jobs {
            let job = lock(job);
            if !job.is_live() || job.parent_id.is_some() {
                continue;
            }
            let owner = job.repository_root.clone().or_else(|| job.workspace_root.clone()).unwrap_or_else(|| "(no workspace)".to_owned());
            let entry = owners.entry(owner).or_default();
            if job.state == JobState::Queued {
                entry.1 += 1;
            } else {
                entry.0 += 1;
            }
        }
        let mut summary: Vec<(String, u64, u64)> = owners.into_iter().map(|(owner, (running, queued))| (owner, running, queued)).collect();
        summary.sort_by(|a, b| (b.1 + b.2).cmp(&(a.1 + a.2)).then_with(|| a.0.cmp(&b.0)));
        summary.into_iter().map(|(owner, running, queued)| json!({ "checkout": owner, "running": running, "queued": queued })).collect()
    }

    pub(super) fn in_flight_with(&self, queue: &QueueIndex) -> Vec<Value> {
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let mut summaries: Vec<Value> = jobs
            .iter()
            .filter_map(|job| {
                let job = lock(job);
                ((job.is_live() || job.tree_unreaped) && job.parent_id.is_none()).then(|| self.job_summary(&job, queue))
            })
            .collect();
        summaries.sort_by(|a, b| a["submittedAt"].as_str().cmp(&b["submittedAt"].as_str()));
        summaries
    }

    /// Stop proof includes every broker-owned process, even a nested job whose parent finished first.
    /// General LIST/admission counts remain root-only; cutover must wait for every child receipt & reap.
    pub(super) fn drain_in_flight(&self) -> Vec<Value> {
        let queue = self.queue_index();
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let mut summaries: Vec<Value> = jobs
            .iter()
            .filter_map(|job| {
                let job = lock(job);
                if !job.is_live() && !job.tree_unreaped {
                    return None;
                }
                let mut summary = self.job_summary(&job, &queue);
                summary["treeUnreaped"] = json!(job.tree_unreaped);
                summary["parentId"] = json!(job.parent_id);
                Some(summary)
            })
            .collect();
        summaries.sort_by(|a, b| a["submittedAt"].as_str().cmp(&b["submittedAt"].as_str()).then_with(|| a["id"].as_str().cmp(&b["id"].as_str())));
        summaries
    }

    pub(super) fn recent(&self, queue: &QueueIndex) -> Vec<Value> {
        let order: Vec<String> = self.table().terminal_order.iter().rev().take(20).cloned().collect();
        order.iter().filter_map(|id| self.job(id)).filter(|job| lock(job).parent_id.is_none()).map(|job| self.job_summary(&lock(&job), queue)).collect()
    }

    /// `STATUS`: the job's status event, live or from its receipt, with the broker's own live state beside it (BR7).
    pub(super) fn status(&self, id: &str, emit: &Emitter) -> RkResult<()> {
        let mut event = self.status_event(id)?;
        event["broker"] = self.broker_status();
        Self::emit_value(emit, event);
        Ok(())
    }

    /// The `STATUS` event for `id`, live or finished: the one place its receipt (signed provenance included) is read,
    /// shared by `STATUS` and `GRANT_RECEIPTS` so the two can never differ.
    pub(super) fn status_event(&self, id: &str) -> RkResult<Value> {
        if let Some(job) = self.job(id) {
            let queue = self.queue_index();
            let job = lock(&job);
            let mut summary = self.job_summary(&job, &queue);
            summary["type"] = json!("STATUS");
            summary["receipt"] = job.terminal.as_ref().and_then(|t| t.get("receipt").cloned()).unwrap_or(Value::Null);
            return Ok(summary);
        }
        match self.state.receipt(id)? {
            Some(receipt) => Ok(json!({
                "type": "STATUS",
                "id": id,
                "state": receipt["state"],
                "coalescedClients": receipt["coalescedClients"].as_u64().unwrap_or(0),
                "receipt": receipt,
            })),
            None => Err(self.unknown_job(id)),
        }
    }

    /// The error for an id this broker has neither live nor with a receipt: `RK_JOB_SUSPENDED` when the journal still
    /// holds it (it was stopped for a restart and runs again on the next start), else `RK_JOB_NOT_FOUND`.
    pub(super) fn unknown_job(&self, id: &str) -> RkError {
        if matches!(self.state.journal_read(id), Ok(Some(_))) {
            return coded(RK_JOB_SUSPENDED, "job is journaled and runs again after the broker restarts; ask again then");
        }
        coded("RK_JOB_NOT_FOUND", "job not found")
    }

    pub(super) async fn watch(&self, id: &str, emit: &Emitter, disconnect: &Disconnect, coalesced: Option<Value>) -> RkResult<Value> {
        let Some(job) = self.job(id) else {
            let receipt = match self.state.receipt(id)? {
                Some(receipt) => receipt,
                None => return Err(self.unknown_job(id)),
            };
            let exit_code = if receipt["state"] != "SUCCEEDED" && receipt["exitCode"] == 0 { json!(125) } else { receipt["exitCode"].clone() };
            let result = json!({ "type": "RESULT", "id": id, "exitCode": exit_code, "status": receipt["state"], "receipt": receipt,
                "receiptPersisted": true, "receiptPath": self.state.paths().receipts.join(format!("{id}.json")) });
            Self::emit_value(emit, result.clone());
            return Ok(result);
        };
        let (history, terminal, rx) = {
            let mut live = lock(&job);
            let history: Vec<Value> = live.history.iter().cloned().collect();
            let terminal = live.terminal.clone();
            let rx = if terminal.is_none() {
                let (tx, rx) = tokio::sync::mpsc::channel(super::super::job::WATCHER_QUEUE_EVENTS);
                live.subscribers.push(tx);
                Some(rx)
            } else {
                None
            };
            let tail = String::from_utf8_lossy(&live.output_tail).into_owned();
            (history, terminal, rx.map(|r| (r, tail, live.id.clone())))
        };
        let replayed_result = history.iter().any(|event| event["type"] == "RESULT");
        if let Some(event) = coalesced.clone() {
            let attach = json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": format!("rustright: attached to in-flight identical job {id} (coalesced)\n") } });
            if !Self::emit_value(emit, attach) {
                return Ok(json!({ "type": "WATCH_DETACHED", "id": id, "reason": "RK_WATCH_BACKPRESSURE" }));
            }
            lock(&job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
            self.log(event);
        } else {
            for event in history {
                if !Self::emit_value(emit, event) {
                    return Ok(json!({ "type": "WATCH_DETACHED", "id": id, "reason": "RK_WATCH_BACKPRESSURE" }));
                }
            }
        }
        if let Some(terminal) = terminal {
            // The terminal event can exceed the replay cap and never enter history; deliver it regardless.
            if !replayed_result {
                Self::emit_value(emit, terminal.clone());
            }
            return Ok(terminal);
        }
        let Some((mut rx, _tail, _id)) = rx else {
            return Ok(Value::Null);
        };
        let mut disconnect = disconnect.clone();
        loop {
            tokio::select! {
                event = rx.recv() => match event {
                    Some(event) => {
                        if !Self::emit_value(emit, event.clone()) {
                            return Ok(json!({ "type": "WATCH_DETACHED", "id": id, "reason": "RK_WATCH_BACKPRESSURE" }));
                        }
                        if event.get("type").and_then(Value::as_str) == Some("RESULT") {
                            return Ok(event);
                        }
                    }
                    // The sender went away: the job ended (its terminal is delivered), or this watcher fell too far
                    // behind and was dropped (it detaches and may WATCH again to replay).
                    None => {
                        let (terminal, suspended) = {
                            let live = lock(&job);
                            (live.terminal.clone(), live.state.is_terminal())
                        };
                        return Ok(match terminal {
                            Some(terminal) => {
                                Self::emit_value(emit, terminal.clone());
                                terminal
                            }
                            // Stopped for a restart and kept in the journal (`suspend`): no RESULT, the stream just ends.
                            None if suspended => json!({ "type": "WATCH_DETACHED", "id": id, "reason": RK_JOB_SUSPENDED }),
                            None => json!({ "type": "WATCH_DETACHED", "id": id, "reason": "RK_WATCH_BACKPRESSURE" }),
                        });
                    }
                },
                _ = disconnect.wait_for(|closed| *closed) => {
                    return Ok(json!({ "type": "DETACHED", "id": id }));
                }
            }
        }
    }
}
