//! Stages of `admit_request`: the job deadline and the timers armed once the job is registered. A child of `service` so it reaches `Inner`.

use super::*;

impl Inner {
    /// The deadline a job is held to: the smaller of the broker-wide limit and the adapter's own, then the class deadline.
    /// Returns the deadline in milliseconds (0 for none) and the reason it is reported under.
    pub(super) fn job_deadline(&self, job: &Job) -> (u64, &'static str) {
        // An adapter's registered time limit applies on top of the broker-wide one: the smaller wins.
        let global_deadline_ms = self.config.bounds.job_deadline_ms.unwrap_or(0);
        let configured_deadline_ms = match job.adapter.as_ref().and_then(|(_, spec)| spec.timeout_ms).filter(|ms| *ms > 0) {
            Some(adapter_ms) if global_deadline_ms > 0 => adapter_ms.min(global_deadline_ms),
            Some(adapter_ms) => adapter_ms,
            None => global_deadline_ms,
        };
        // BR26 and BR7: the job's class deadline, sub-jobs included. A read-only job (no compile) takes
        // `limits.readOnlyDeadlineMs`; a compile takes an explicit `limits.classDeadlineMs` from admission. The default compile time cap
        // (`limits.compileKillMs`) counts compile time only and is armed when the job starts (`arm_compile_time_limits`).
        let (class_deadline_ms, class_reason) = if job.capability.compile {
            let class = compile_class(&job.capability).unwrap_or("OTHER");
            (self.config.limits.class_deadline_ms(class), "class-deadline")
        } else {
            (self.config.limits.read_only_deadline_ms(), "read-only-deadline")
        };
        let (deadline_ms, deadline_reason) = match (configured_deadline_ms, class_deadline_ms) {
            (configured, 0) => (configured, "deadline"),
            (0, class) => (class, class_reason),
            (configured, class) if class < configured => (class, class_reason),
            (configured, _) => (configured, "deadline"),
        };
        (deadline_ms, deadline_reason)
    }

    /// Cancels the job when its deadline passes. Weak: a finished job must not stay in memory until its deadline.
    pub(super) fn arm_job_deadline(self: &Arc<Self>, job: &Arc<Mutex<Job>>, deadline_ms: u64, deadline_reason: &'static str) {
        if deadline_ms > 0 {
            // Weak: a finished job must not stay in memory until its deadline.
            let (inner, timer) = (Arc::downgrade(self), Arc::downgrade(job));
            tokio::spawn(async move {
                tokio::time::sleep(Duration::from_millis(deadline_ms)).await;
                if let (Some(inner), Some(timer)) = (inner.upgrade(), timer.upgrade()) {
                    inner.request_cancel(&timer, deadline_reason, None);
                }
            });
        }
    }

    /// A root still QUEUED past the queue deadline ends TIMED_OUT and names what holds it, unless it is waiting behind its own app (B02: an `exclusive:` class
    /// holder, the workspace's admission order or exclusion), when the deadline is extended and `QUEUE_DEADLINE_EXTENDED` says so once. The timer is armed for every
    /// root and looks again every `QUEUE_DEADLINE_RECHECK` (`end_queued_past_deadline` answers `false` for a job it extended, so this loop sleeps and asks again).
    pub(super) fn arm_queue_deadline(self: &Arc<Self>, job: &Arc<Mutex<Job>>, nested: bool) {
        let queue_deadline_ms = self.config.limits.queue_deadline_ms();
        if queue_deadline_ms > 0 && !nested {
            // Weak: the timer is armed for every root, and a finished job must not stay in memory until it fires.
            let (inner, timer) = (Arc::downgrade(self), Arc::downgrade(job));
            tokio::spawn(async move {
                tokio::time::sleep(Duration::from_millis(queue_deadline_ms)).await;
                loop {
                    let settled = match (inner.upgrade(), timer.upgrade()) {
                        (Some(inner), Some(timer)) => inner.end_queued_past_deadline(&timer, queue_deadline_ms),
                        _ => true,
                    };
                    if settled {
                        return;
                    }
                    tokio::time::sleep(QUEUE_DEADLINE_RECHECK).await;
                }
            });
        }
    }
}
