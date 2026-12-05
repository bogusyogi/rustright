//! Run monitoring: sampling, stall and test-run-cap checks, lock-wait lending. A child of `service` so it reaches `Inner`.

use super::*;

impl Inner {
    /// ADR-0002: lends the root's units once its open lock wait has lasted `after_ms`, only before its compile finished
    /// (Sage C3). At most once per wait.
    pub(super) fn lend_lock_wait_units(&self, job: &Arc<Mutex<Job>>, permit: Option<&Permit>, after_ms: u64) {
        let now = self.now();
        let due = {
            let live = lock(job);
            let holding = live.lock_wait_units.as_ref().is_some_and(|units| units.lent_since.is_none());
            let compiling = live.compile_finished_at.is_none();
            live.lock_wait.filter(|(_, since)| holding && compiling && now.saturating_sub(*since) >= after_ms)
        };
        let Some((step, since)) = due else { return };
        // With no job locked: the scheduler takes its own lock.
        let Some(units) = permit.and_then(Permit::lend_units) else { return };
        let id = {
            let mut live = lock(job);
            if let Some(record) = live.lock_wait_units.as_mut() {
                record.held_ms = record.held_ms.max(now.saturating_sub(since));
                record.lent_since = Some(now);
                record.lends += 1;
            }
            live.id.clone()
        };
        let host = self.scheduler.snapshot();
        let event = json!({
            "type": "LOCK_WAIT_UNITS_LENT",
            "id": id,
            "step": step,
            "units": units,
            "waitedMs": now.saturating_sub(since),
            "usedUnits": host.used_units,
            "lentUnits": host.lent_units,
        });
        lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
        self.log(event);
    }

    /// ADR-0002: the lock wait ended while lending; the root takes its units back at once, whatever the budget.
    pub(super) fn reclaim_lock_wait_units(&self, job: &Arc<Mutex<Job>>, permit: Option<&Permit>, now: u64) {
        let Some(over_budget) = permit.and_then(Permit::reclaim_units) else { return };
        if let Some(record) = lock(job).lock_wait_units.as_mut() {
            record.reclaimed_over_budget_units = record.reclaimed_over_budget_units.max(over_budget);
        }
        self.log_lock_wait_reclaim(job, over_budget, now, false);
    }

    /// `LOCK_WAIT_UNITS_RECLAIMED`, with the host's units read with no job locked. `at_exit`: the process ended while
    /// lent, so nothing resumed.
    pub(super) fn log_lock_wait_reclaim(&self, job: &Arc<Mutex<Job>>, over_budget: u64, now: u64, at_exit: bool) {
        let (id, lent_ms) = {
            let live = lock(job);
            (live.id.clone(), live.lock_wait_units.as_ref().map_or(0, |record| record.lent_ms))
        };
        let host = self.scheduler.snapshot();
        let event = json!({
            "type": "LOCK_WAIT_UNITS_RECLAIMED",
            "id": id,
            "atMs": now,
            "lentMs": lent_ms,
            "overBudgetUnits": over_budget,
            "atExit": at_exit,
            "usedUnits": host.used_units,
            "lentUnits": host.lent_units,
        });
        lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
        self.log(event);
    }

    /// One fast reading, in the first seconds of a job (`sampling`): the tree's resources only, folded into the peak and the count. No event, storage check or
    /// stall check: those stay on the steady interval, so a fast reading costs one read of the tree.
    pub(super) fn sample_fast(&self, job: &Arc<Mutex<Job>>, sampled: Option<Value>) {
        let reading = sampled.unwrap_or_else(|| json!({ "status": "UNAVAILABLE", "reason": "process-resources-not-sampled" }));
        lock(job).record_resources(safe_resource_snapshot(Ok(reading)), true);
    }

    /// One sampling tick: storage-floor check, the tree's resources, the `RUNNING` sample event, and
    /// quiet-root stall reporting. `sampled` and `free` were read off the async worker by [`sample_async`].
    pub(super) fn sample(self: &Arc<Self>, job: &Arc<Mutex<Job>>, floor: u64, stall_quiet: u64, stall_kill: u64, sampled: Option<Value>, free: RkResult<u64>) {
        if let Ok(available) = &free {
            if floor > 0 && *available < floor {
                self.start_low_storage_pass(job, *available);
            }
        }
        // The tree's resources, normalised so a missing reading is never a zero.
        let reading = sampled.unwrap_or_else(|| json!({ "status": "UNAVAILABLE", "reason": "process-resources-not-sampled" }));
        let resources = safe_resource_snapshot(Ok(reading));
        let cpu_total = (resources["status"] == "OK").then(|| resources["cpuTotalMs"].as_u64()).flatten();
        let now = self.now();
        let mut sample = {
            let mut live = lock(job);
            // The latest snapshot, the count, and the peak resident memory of the whole tree: the largest reading over the run.
            live.record_resources(resources.clone(), false);
            json!({
                "type": "RUNNING",
                "id": live.id,
                "elapsedMs": now.saturating_sub(live.started_at.unwrap_or(live.submitted_at)),
                "outputBytes": live.output_bytes,
                "lastOutputAt": live.last_output_at.map(iso),
                "resources": { "processTree": resources },
            })
        };
        match &free {
            Ok(available) => sample["freeDiskBytes"] = json!(available),
            Err(error) => sample["storageError"] = json!(error.message),
        }
        self.log(sample);
        // Before the stall watchdog's early return: `stallQuietMs: 0` turns the watchdog off, never the cap (Sage, W0-C).
        if stall_quiet == 0 {
            return;
        }
        self.check_stall(job, now, cpu_total, stall_quiet, stall_kill);
    }

    /// A quiet root is reported once its tree stayed CPU-idle through one full confirmation
    /// window, and killed once total quiet time reaches the kill limit. CPU progress of at least
    /// [`STALL_MIN_CPU_MS`] per window neither confirms nor keeps a stall. A delegated child is checked too and reported against its root (BR7).
    pub(super) fn check_stall(&self, job: &Arc<Mutex<Job>>, now: u64, cpu_total: Option<u64>, quiet_limit: u64, kill_limit: u64) {
        let mut emitted: Vec<(&'static str, u64, Option<i128>, Option<&'static str>)> = Vec::new();
        // Cargo waiting for a lock another process holds (package cache, build directory) is queued behind it, not
        // stalled: no output and no CPU is expected, so the time is not counted. Only a wait past
        // LOCK_WAIT_LIMIT_MS ends the job, with its own reason (RK_LOCK_WAIT_TIMEOUT).
        let lock_timeout = {
            let mut live = lock(job);
            // A nested job's stall is reported too, against its root (BR7).
            if live.state != JobState::Running || live.cancel_reason.is_some() {
                return;
            }
            match live.lock_wait {
                Some((_, since)) if now.saturating_sub(since) >= LOCK_WAIT_LIMIT_MS => true,
                Some(_) => {
                    live.stall_probe = None;
                    return;
                }
                None => false,
            }
        };
        if lock_timeout {
            let id = lock(job).id.clone();
            let note = format!("rustright: job {id} stopped: waiting on a file lock for {} min ({RK_LOCK_WAIT_TIMEOUT})\n", LOCK_WAIT_LIMIT_MS / 60_000);
            lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": note } }));
            self.request_cancel(job, "lock-wait-timeout", None);
            return;
        }
        let kill = {
            // BR7: a sub-job is watched like a root, and its stall is reported against its parent (`parentId`).
            let mut live = lock(job);
            if live.state != JobState::Running || live.cancel_reason.is_some() {
                return;
            }
            let quiet = now.saturating_sub(live.last_output_at.or(live.started_at).unwrap_or(live.submitted_at));
            let previous_cpu = live.stall_last_cpu_ms;
            if let Some(cpu) = cpu_total {
                live.stall_last_cpu_ms = Some(cpu);
            }
            let advanced = match (live.stalled_at.is_some(), cpu_total, previous_cpu) {
                (true, Some(cpu), Some(previous)) => {
                    let delta = i128::from(cpu) - i128::from(previous);
                    (delta >= i128::from(STALL_MIN_CPU_MS)).then_some(delta)
                }
                _ => None,
            };
            // Each branch says whether the kill check still applies.
            let window_kill = if let Some(delta) = advanced {
                // CPU advanced, which clears the stall; a fresh confirmation window opens only if the root is still quiet.
                live.stalled_at = None;
                live.stall_probe = None;
                emitted.push(("JOB_STALL_CLEARED", quiet, Some(delta), Some("cpu")));
                if quiet >= quiet_limit {
                    live.stall_probe = Some(StallProbe { at: now, cpu_total_ms: cpu_total });
                }
                false
            } else if quiet < quiet_limit {
                live.stall_probe = None;
                false
            } else {
                match live.stall_probe {
                    None => {
                        live.stall_probe = Some(StallProbe { at: now, cpu_total_ms: cpu_total });
                        false
                    }
                    Some(probe) if now.saturating_sub(probe.at) >= STALL_SAMPLE_MS => {
                        let cpu_delta = match (cpu_total, probe.cpu_total_ms) {
                            (Some(cpu), Some(previous)) => Some(i128::from(cpu) - i128::from(previous)),
                            _ => None,
                        };
                        live.stall_probe = Some(StallProbe { at: now, cpu_total_ms: cpu_total });
                        if cpu_delta.is_none() {
                            // GB-81: UNKNOWN is neither CPU progress nor CPU idle. The tree's CPU could not be read (the sampler is unavailable or errored, as on a
                            // platform with no sampler), so the stall condition is not met and the job is never confirmed stalled or killed on that evidence;
                            // the sampler's state is reported once, with its reason, and nothing is fabricated as a zero delta.
                            if live.stall_unobservable_since.is_none() {
                                live.stall_unobservable_since = Some(now);
                                emitted.push(("JOB_STALL_UNOBSERVABLE", quiet, None, Some("cpu-unavailable")));
                            }
                            false
                        } else if cpu_delta.is_some_and(|delta| delta >= i128::from(STALL_MIN_CPU_MS)) {
                            live.stall_unobservable_since = None;
                            false
                        } else {
                            live.stall_unobservable_since = None;
                            if live.stalled_at.is_none() {
                                live.stalled_at = Some(now);
                                emitted.push(("JOB_STALLED", quiet, cpu_delta, None));
                            }
                            true
                        }
                    }
                    Some(_) => true,
                }
            };
            window_kill && kill_limit > 0 && live.stalled_at.is_some() && quiet >= kill_limit
        };
        for (kind, quiet, delta, reason) in emitted {
            self.emit_stall_event(job, kind, quiet, delta, reason);
        }
        if kill {
            let id = lock(job).id.clone();
            let note = format!("rustright: job {id} stopped by the stall watchdog: no output and no CPU for {} min (exit {STALL_EXIT_CODE})\n", kill_limit / 60_000);
            lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": note } }));
            self.request_cancel(job, "stalled", None);
        }
    }

    /// Folds the bounded queue's drop count into the job and publishes one `OUTPUT_TRUNCATED` event.
    pub(super) fn note_output_drops(&self, job: &Arc<Mutex<Job>>, rx: &super::super::ports::EventReceiver, seen: &mut u64) {
        let (total, _) = rx.take_drop_report();
        if total <= *seen {
            return;
        }
        let first = {
            let mut live = lock(job);
            live.output_dropped_bytes += total - *seen;
            !std::mem::replace(&mut live.output_truncated_reported, true)
        };
        *seen = total;
        if first {
            let id = lock(job).id.clone();
            let event = json!({ "type": "OUTPUT_TRUNCATED", "id": id, "droppedBytes": total, "kept": "head and tail" });
            lock(job).publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
            self.log(event);
        }
    }

    /// Output resumed, so any reported stall ends and its confirmation restarts.
    pub(super) fn clear_stall(&self, job: &Arc<Mutex<Job>>, reason: &'static str, cpu_delta: Option<i128>) {
        let now = self.now();
        let quiet = {
            let mut live = lock(job);
            live.stall_probe = None;
            if live.stalled_at.take().is_none() {
                return;
            }
            now.saturating_sub(live.last_output_at.or(live.started_at).unwrap_or(live.submitted_at))
        };
        self.emit_stall_event(job, "JOB_STALL_CLEARED", quiet, cpu_delta, Some(reason));
    }

    /// The typed event, a console line for `rightkit` callers, and the lifecycle log.
    pub(super) fn emit_stall_event(&self, job: &Arc<Mutex<Job>>, kind: &'static str, quiet: u64, cpu_delta: Option<i128>, reason: Option<&'static str>) {
        let (id, command, workspace, resources, parent) = {
            let live = lock(job);
            (live.id.clone(), live.command.clone(), live.workspace_root.clone(), live.process_resources.clone(), live.parent_id.clone())
        };
        let message = if kind == "JOB_STALL_UNOBSERVABLE" {
            format!(
                "no output for {:.1} min and the tree's CPU cannot be observed (process resources unavailable); not treated as idle, so the stall watchdog does not stop it on that evidence",
                quiet as f64 / 60_000.0
            )
        } else if kind == "JOB_STALLED" {
            format!("no output for {:.1} min and no CPU{}", quiet as f64 / 60_000.0, if cpu_delta.is_none() { " (process resources unavailable)" } else { "" })
        } else {
            format!("stall cleared: {}", if reason == Some("output") { "output resumed" } else { "CPU advanced" })
        };
        let mut event = json!({
            "type": kind,
            "id": id,
            "command": command,
            "workspace": workspace,
            "quietMs": quiet,
            "cpuDeltaMs": cpu_delta.map(|delta| delta as i64),
            "processResources": resources,
            "message": message,
            "parentId": parent,
        });
        if let Some(reason) = reason {
            event["reason"] = json!(reason);
        }
        {
            let mut live = lock(job);
            live.publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
            live.publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": format!("rustright: job {id} {message}\n") } }));
        }
        self.log(event);
    }
}
