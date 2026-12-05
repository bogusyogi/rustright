//! Cancellation & the queue and compile-time deadlines. A child of `service` so it reaches `Inner`.

use super::*;

/// B02: whether a QUEUED job's current blockers (`{id, reason}`, the scheduler's holders plus the host hold) show it waiting behind its own app: an
/// `exclusive:<class>` holder (for example `exclusive:workspace:...`), the workspace's `workspace-admission-order` hold, or `workspace-exclusion`.
pub(super) fn waits_behind_own_app(blockers: &[Value]) -> bool {
    blockers.iter().any(|blocker| blocker["reason"].as_str().is_some_and(|reason| reason.starts_with("exclusive:") || reason == "workspace-exclusion" || reason == "workspace-admission-order"))
}

impl Inner {
    /// A client's `CANCEL`. `caller` is the identity the client volunteered beside the request, if any (B01): recorded as the cancellation's `requester`.
    pub(super) async fn cancel_by(self: &Arc<Self>, cancel: &CancelRequest, caller: Option<Value>, emit: &Emitter) -> RkResult<()> {
        let source = cancel.effective_source();
        if !source.is_client_source() {
            return Err(RkError::new("CANCEL source must be USER_CANCEL, OPERATOR_CANCEL, or CLIENT_SIGNAL; priority only orders waiting jobs"));
        }
        let Some(job) = self.job(&cancel.id) else {
            if let Some(receipt) = self.state.receipt(&cancel.id)? {
                if receipt["state"] != "ABANDONED" && receipt.pointer("/reap/reaped").and_then(Value::as_bool) != Some(false) {
                    Self::emit_value(emit, json!({ "type": "CANCEL_REQUESTED", "id": cancel.id, "accepted": false, "state": receipt["state"] }));
                    return Ok(());
                }
            }
            let requester = client_requester(source_wire(source), &cancel.runtime, caller.clone(), None);
            if let Some(receipt) = self.cancel_journaled(&cancel.id, source_wire(source), &requester).await? {
                Self::emit_value(emit, json!({ "type": "CANCEL_REQUESTED", "id": cancel.id, "accepted": true, "state": receipt["state"], "cancelReason": receipt["cancelReason"], "journaled": true }));
                return Ok(());
            }
            return Err(self.unknown_job(&cancel.id));
        };
        {
            let live = lock(&job);
            if live.terminal.is_some() && live.tree_unreaped {
                return Err(coded(
                    "RK_PROCESS_REAP_PENDING",
                    format!("job {} in {}: terminal outcome exists but owned process death is unproven; reconcile ownership before restarting", live.id, live.execution_cwd),
                ));
            }
        }
        // A client's own SIGINT/SIGTERM (CLIENT_SIGNAL) ends that client's interest, not the job: while another client is still
        // attached (an identical request coalesced onto it, or `rustright attach`) the job is theirs too, and it is cancelled only when
        // the last one has gone (docs/using-the-broker.md, "A run dies with its clients"; E2E L4-04). The signalled client exits and its
        // connection closing is the departure. `rustright cancel <id>` (USER_CANCEL) and the operator's cancel stay a cancel of the job.
        if source == rustright_protocol::CancellationSource::ClientSignal {
            let (attached, state) = {
                let live = lock(&job);
                (if live.terminal.is_none() { live.subscribers.iter().filter(|watcher| !watcher.is_closed()).count() } else { 0 }, live.state.wire())
            };
            if attached >= 2 {
                Self::emit_value(
                    emit,
                    json!({ "type": "CANCEL_REQUESTED", "id": cancel.id, "accepted": true, "state": state, "cancelReason": "USER", "detachedOnly": true, "attachedClients": attached }),
                );
                return Ok(());
            }
        }
        let requester = {
            let live = lock(&job);
            let attached = (live.terminal.is_none()).then(|| live.subscribers.iter().filter(|watcher| !watcher.is_closed()).count());
            client_requester(source_wire(source), &cancel.runtime, caller, attached)
        };
        {
            let live = lock(&job);
            if live.terminal.is_none() && !live.receipt_sealed && live.phase != "FINALIZING" {
                self.journal_cancel_intent(&cancel.id, "explicit-cancel", source_wire(source), &requester)?;
            }
        }
        let accepted = self.request_cancel_with(&job, "explicit-cancel", Some(source_wire(source)), Some(requester));
        // A cancel already registered (for example by a client disconnect) is not a refusal: the job is
        // already being cancelled. `accepted:false` is kept only for a job that has already finished.
        let (state, already_requested) = {
            let live = lock(&job);
            (live.state.wire(), !accepted && !live.receipt_sealed && live.terminal.is_none() && (live.cancel_reason.is_some() || live.late_cancel.is_some()))
        };
        let mut event = json!({ "type": "CANCEL_REQUESTED", "id": cancel.id, "accepted": accepted || already_requested, "state": state, "cancelReason": "USER" });
        if already_requested {
            event["alreadyRequested"] = json!(true);
        }
        Self::emit_value(emit, event);
        if accepted || already_requested {
            self.watch_cancelled_job(&job);
        }
        Ok(())
    }

    /// A job still RUNNING well past its cancel, whose recorded process is verifiably gone, has lost the task
    /// that would have finished it (#22): finalize it CANCELLED so it stops holding the repository's one slot.
    /// A process that is still alive, or whose death cannot be proven, is left to the job task.
    pub(super) fn watch_cancelled_job(self: &Arc<Self>, job: &Arc<Mutex<Job>>) {
        let (inner, job) = (self.clone(), job.clone());
        let wait = Duration::from_millis(self.config.bounds.process_grace_ms.unwrap_or(5_000).max(1)) * 2 + Duration::from_secs(1);
        tokio::spawn(async move {
            tokio::time::sleep(wait).await;
            let stuck = {
                let live = lock(&job);
                live.terminal.is_none() && matches!(live.phase, "RUNNING" | "WAITING_ON_LOCK") && live.cancel_reason.is_some()
            };
            if !stuck {
                return;
            }
            let Some(report) = inner.reap_orphaned_process(&job).await else { return };
            inner.finish_cancelled_orphan(&job, report).await;
        });
    }

    /// Records provenance and wakes queued or running work.
    pub(super) fn request_cancel(&self, job: &Arc<Mutex<Job>>, reason: &str, explicit_source: Option<&'static str>) -> bool {
        self.request_cancel_by(job, reason, explicit_source)
    }

    /// Ends a job that is still QUEUED when its queue deadline passes (BR7, rustright#212): the holders blocking it now (the scheduler's, and the
    /// host condition that holds it before the queue) are recorded as its scheduler blockers and published with the deadline, then it is cancelled
    /// TIMED_OUT (`queue-deadline`). Returns whether the deadline is settled: `false` only for a job past the scheduler's queue that has not started
    /// (the caller looks again later); a job that has started, ended, or is already being cancelled is left alone and settled.
    pub(super) fn end_queued_past_deadline(&self, job: &Arc<Mutex<Job>>, deadline_ms: u64) -> bool {
        let (id, hold) = {
            let live = lock(job);
            if live.terminal.is_some() || live.cancel_reason.is_some() || live.state != JobState::Queued {
                return true;
            }
            if live.phase != "QUEUED" {
                return false;
            }
            (live.id.clone(), live.hold.clone())
        };
        // Read outside the job lock: the scheduler's lock is never taken under a job's.
        let holders = self.scheduler.blockers_now(&id).unwrap_or_default();
        let mut blockers: Vec<Value> = holders.iter().map(|b| json!({ "id": b.id, "reason": b.reason })).collect();
        blockers.extend(hold);
        // B02: waiting behind its own app (an `exclusive:` class holder, the workspace's admission order or exclusion) is the app's own serial queue, not a
        // shortage of host capacity: the deadline is extended and looked at again, and says so once. A job held only by host capacity still ends below.
        if waits_behind_own_app(&blockers) {
            let extended = json!({ "type": "QUEUE_DEADLINE_EXTENDED", "id": id, "deadlineMs": deadline_ms, "blockers": blockers, "why": "the job is queued behind its own app (an exclusive class, the workspace's admission order or exclusion), not waiting for host capacity; the queue deadline is checked again every minute and still ends a job that waits for host capacity alone" });
            let first = {
                let mut live = lock(job);
                if live.terminal.is_some() || live.cancel_reason.is_some() || live.state != JobState::Queued {
                    return true;
                }
                if live.phase != "QUEUED" {
                    return false;
                }
                live.scheduler.blockers = blockers;
                live.queue_own_app_wait_at = Some(self.now());
                let first = !live.queue_deadline_extended;
                if first {
                    live.queue_deadline_extended = true;
                    live.publish(json!({ "type": "JOB_EVENT", "id": id, "event": extended.clone() }));
                }
                first
            };
            if first {
                self.log(extended);
            }
            return false;
        }
        let event = json!({ "type": "QUEUE_DEADLINE", "id": id, "deadlineMs": deadline_ms, "blockers": blockers });
        {
            let mut live = lock(job);
            if live.terminal.is_some() || live.cancel_reason.is_some() || live.state != JobState::Queued {
                return true;
            }
            if live.phase != "QUEUED" {
                return false;
            }
            // A root that waited behind its own app gets a full deadline of host-capacity waiting after that wait ended.
            if live.queue_own_app_wait_at.is_some_and(|at| self.now().saturating_sub(at) < deadline_ms) {
                return false;
            }
            live.scheduler.blockers = blockers;
            live.publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
        }
        self.log(event);
        self.request_cancel(job, QUEUE_DEADLINE_REASON, None);
        true
    }

    /// Arms a compiling root's time limits when it starts, so they count compile time and never queue time (the queue has its own
    /// deadline): the kill at `limits.compileKillMs` (TIMED_OUT, `class-deadline`), unless an explicit `limits.classDeadlineMs` for its
    /// class already bounds it from admission, and the three one-shot notices at `compileNoticeMs`, `compileWarnMs` and
    /// `compileLastWarnMs`. A job that has ended or is being cancelled when a timer fires emits nothing.
    pub(super) fn arm_compile_time_limits(self: &Arc<Self>, job: &Arc<Mutex<Job>>, capability: &rustright_policy::CommandClassification) {
        let limits = &self.config.limits;
        let class = compile_class(capability).unwrap_or("OTHER");
        let kill_ms = if limits.class_deadline_ms(class) > 0 { 0 } else { limits.compile_kill_ms() };
        // What the notices name as the stop time: the explicit class deadline when one applies, else the compile cap.
        let stop_ms = limits.class_deadline_ms(class).max(kill_ms);
        if kill_ms > 0 {
            let (inner, timer) = (Arc::downgrade(self), Arc::downgrade(job));
            tokio::spawn(async move {
                tokio::time::sleep(Duration::from_millis(kill_ms)).await;
                if let (Some(inner), Some(timer)) = (inner.upgrade(), timer.upgrade()) {
                    inner.request_cancel(&timer, "class-deadline", None);
                }
            });
        }
        let steps = [
            ("COMPILE_TIME_NOTICE", "notice", limits.compile_notice_ms()),
            ("COMPILE_TIME_WARNING", "warning", limits.compile_warn_ms()),
            ("COMPILE_TIME_LAST_WARNING", "last warning", limits.compile_last_warn_ms()),
        ];
        for (kind, label, after_ms) in steps {
            if after_ms == 0 {
                continue;
            }
            // Weak: a finished job must not stay in memory until its timer fires.
            let (inner, timer) = (Arc::downgrade(self), Arc::downgrade(job));
            tokio::spawn(async move {
                tokio::time::sleep(Duration::from_millis(after_ms)).await;
                if let (Some(inner), Some(timer)) = (inner.upgrade(), timer.upgrade()) {
                    inner.publish_compile_time_notice(&timer, kind, label, stop_ms);
                }
            });
        }
    }

    /// One compile time notice: a `JOB_EVENT` for the job's watchers, a STDERR line the client shows, and a log record.
    pub(super) fn publish_compile_time_notice(&self, job: &Arc<Mutex<Job>>, kind: &'static str, label: &str, kill_ms: u64) {
        let now = self.now();
        let event = {
            let mut live = lock(job);
            if live.terminal.is_some() || live.cancel_reason.is_some() {
                return;
            }
            let (id, command) = (live.id.clone(), live.command.clone());
            let elapsed_ms = now.saturating_sub(live.started_at.unwrap_or(live.submitted_at));
            let event = json!({ "type": kind, "id": id, "elapsedMs": elapsed_ms, "killAtMs": (kill_ms > 0).then_some(kill_ms), "command": command });
            let stops = if kill_ms > 0 { format!("the broker stops it at {} min", kill_ms / 60_000) } else { "the broker sets no time limit".to_owned() };
            let note = format!("rustright: job {id} ({command}) {label}: compiling for {} min; {stops}\n", elapsed_ms / 60_000);
            live.publish(json!({ "type": "JOB_EVENT", "id": id, "event": event.clone() }));
            live.publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": note } }));
            event
        };
        self.log(event);
    }

    /// Records cancellation provenance & stops nested children with their parent.
    /// Every cancellation carries a typed `cancelReason` ([`cancel_kind_for`]) in its receipt and lifecycle log.
    pub(super) fn request_cancel_by(&self, job: &Arc<Mutex<Job>>, reason: &str, explicit_source: Option<&'static str>) -> bool {
        self.request_cancel_with(job, reason, explicit_source, None)
    }

    /// A broker-raised cancel that observed something specific (B01): `detail` says what, and lands in the cancellation's `requester`.
    pub(super) fn request_cancel_detail(&self, job: &Arc<Mutex<Job>>, reason: &str, detail: String) -> bool {
        self.request_cancel_with(job, reason, None, Some(requester_for(reason, None, Some(detail))))
    }

    /// `request_cancel_by` with the requester recorded beside the source and reason (B01). `None` gives the default for the reason: a broker-raised
    /// cancel names why the broker raised it; a client source with no identity says the request carried none.
    pub(super) fn request_cancel_with(&self, job: &Arc<Mutex<Job>>, reason: &str, explicit_source: Option<&'static str>, requester: Option<Value>) -> bool {
        let id = {
            let mut job = lock(job);
            // E2E L5-03: once the receipt has been sealed a request can change nothing and cannot be recorded: it is refused as for a finished job.
            if job.terminal.is_some() || job.receipt_sealed {
                return false;
            }
            let provenance = explicit_source.unwrap_or_else(|| provenance_for(reason));
            let kind = cancel_kind_for(reason);
            if kind == "UNKNOWN" {
                // B01: UNKNOWN is only for a string no code path raises; if one arrives, the log says which.
                self.log(json!({ "type": "CANCEL_REASON_UNMAPPED", "id": job.id, "reason": reason, "source": provenance }));
            }
            let requester = requester.unwrap_or_else(|| requester_for(reason, explicit_source, None));
            let at = iso(self.now());
            job.cancel_requests.push(json!({ "source": provenance, "reason": reason, "cancelReason": kind, "at": at, "requester": requester }));
            if job.cancel_reason.is_some() {
                return false;
            }
            // E2E L5-03: a first cancel that lands while the job is FINALIZING (its process is gone; the evidence, the re-digest and the receipt are all that is
            // left) cannot change the outcome, and the receipt's `cancellation` block was settled when finalizing began. It is accepted as before and recorded
            // apart, with where it landed and who asked, so the receipt does not read "cancelled" for a job that finished.
            if job.phase == "FINALIZING" {
                if job.late_cancel.is_some() {
                    return false;
                }
                job.late_cancel = Some(json!({ "requestedAt": at, "step": job.step, "source": provenance, "requester": requester }));
            } else {
                if let Err(error) = self.journal_cancel_intent(&job.id, reason, provenance, &requester) {
                    // Still stop the process; the journal remains & recovery can never replay it.
                    self.log(json!({ "type": "CANCEL_INTENT_FAILED", "id": job.id, "error": error.message }));
                }
                job.cancel_reason = Some(reason.to_owned());
                job.cancel_kind = Some(kind);
                job.cancel_provenance = Some(provenance);
                job.cancel_requester = Some(requester.clone());
                job.cancel_tx.send_replace(true);
                // E2E L1-09: a stop the broker decides itself says why on the stream (the watchdogs, the lock-wait limit and the test-run cap already
                // do, before they call this). The client prints nothing for a CANCELLED or TIMED_OUT result, so without the note a `cargo --version`
                // stopped by the storage floor printed only its request id and exited 125.
                if let Some(why) = broker_stop_note(reason) {
                    let id = job.id.clone();
                    job.publish(json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDERR", "data": format!("rustright: job {id} stopped by the broker: {why} ({reason})\n") } }));
                }
            }
            self.log(json!({ "type": "CANCEL_REQUESTED", "id": job.id, "reason": reason, "cancelReason": kind, "requester": requester }));
            job.id.clone()
        };
        // Delegated children are cancelled with their parent. Collected after the parent's lock is released.
        let children: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().filter(|child| lock(child).parent_id.as_deref() == Some(id.as_str())).cloned().collect();
        for child in children {
            let why = requester_for(reason, None, Some(format!("its parent job {id} was cancelled ({reason})")));
            self.request_cancel_with(&child, &format!("parent-{reason}"), None, Some(why));
        }
        true
    }
}

#[cfg(test)]
mod queue_deadline_extension_tests {
    use super::waits_behind_own_app;
    use serde_json::json;

    #[test]
    fn a_job_behind_its_own_app_is_extended_and_one_held_by_host_capacity_alone_is_not() {
        assert!(waits_behind_own_app(&[json!({ "id": "job-a", "reason": "exclusive:workspace:/repo" })]));
        assert!(waits_behind_own_app(&[json!({ "id": "job-a", "reason": "workspace-exclusion" })]));
        assert!(waits_behind_own_app(&[json!({ "id": "job-a", "reason": "workspace-admission-order" })]));
        // One own-app holder among capacity holders is enough: the job still cannot start until its app's job is done.
        assert!(waits_behind_own_app(&[json!({ "id": "job-b", "reason": "host-memory" }), json!({ "id": "job-a", "reason": "exclusive:workspace:/repo" })]));
        // Host capacity only, a cutover hold, a quiet lease, and no blockers at all end at the deadline.
        assert!(!waits_behind_own_app(&[json!({ "id": "job-b", "reason": "host-memory" }), json!({ "id": "job-c", "reason": "lane-cap:compile" })]));
        assert!(!waits_behind_own_app(&[json!({ "id": "x", "reason": "cutover-hold" })]));
        assert!(!waits_behind_own_app(&[]));
        assert!(!waits_behind_own_app(&[json!({ "id": "job-a" })]));
    }
}
