//! Health of the broker's required periodic tasks (BROKER-CONTRACT BR7/BR8; audit GB-72).
//!
//! The lifecycle heartbeat shows the broker process is alive, not that its maintenance is: a cache tick that is skipped, a GC pass that
//! died, a census worker that is blocked all leave that heartbeat healthy. Each required task registers its period here and reports
//! when it starts, makes progress, succeeds or fails. A skipped call is not progress. Health is computed from the broker's clock
//! whenever it is read, independently of the tasks: a task with no success for two periods (counting from its registration or its
//! last success) is degraded and named, and it recovers only after a real successful pass.

use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::sync::Mutex;

/// A task is degraded after this many periods without a success.
pub(super) const MISSED_PERIODS: u64 = 2;

#[derive(Debug, Clone)]
struct Task {
    period_ms: u64,
    registered_ms: u64,
    started_ms: Option<u64>,
    last_progress_ms: Option<u64>,
    last_success_ms: Option<u64>,
    in_flight: bool,
    runs: u64,
    skipped: u64,
    last_error: Option<String>,
}

/// The required periodic tasks and what each has done.
#[derive(Default)]
pub(super) struct Tasks {
    tasks: Mutex<BTreeMap<&'static str, Task>>,
}

impl Tasks {
    pub(super) fn register(&self, name: &'static str, period_ms: u64, now_ms: u64) {
        let task =
            Task { period_ms: period_ms.max(1), registered_ms: now_ms, started_ms: None, last_progress_ms: None, last_success_ms: None, in_flight: false, runs: 0, skipped: 0, last_error: None };
        self.tasks.lock().unwrap_or_else(|p| p.into_inner()).insert(name, task);
    }

    fn with(&self, name: &'static str, change: impl FnOnce(&mut Task)) {
        if let Some(task) = self.tasks.lock().unwrap_or_else(|p| p.into_inner()).get_mut(name) {
            change(task);
        }
    }

    /// A pass of `name` starts.
    pub(super) fn begin(&self, name: &'static str, now_ms: u64) {
        self.with(name, |task| {
            task.in_flight = true;
            task.started_ms = Some(now_ms);
            task.last_progress_ms = Some(now_ms);
        });
    }

    /// A pass of `name` measured or did something real (one step of several). Not a success by itself.
    pub(super) fn progress(&self, name: &'static str, now_ms: u64) {
        self.with(name, |task| task.last_progress_ms = Some(now_ms));
    }

    /// A pass of `name` completed its work.
    pub(super) fn succeed(&self, name: &'static str, now_ms: u64) {
        self.with(name, |task| {
            task.in_flight = false;
            task.runs += 1;
            task.last_success_ms = Some(now_ms);
            task.last_progress_ms = Some(now_ms);
            task.last_error = None;
        });
    }

    /// A pass of `name` ended with an error. Not progress, not success.
    pub(super) fn fail(&self, name: &'static str, error: String) {
        self.with(name, |task| {
            task.in_flight = false;
            task.last_error = Some(error);
        });
    }

    /// A call of `name` did nothing (skipped, busy, refused): it neither progresses nor succeeds, and an earlier start stays in flight only
    /// when it really is.
    pub(super) fn skip(&self, name: &'static str, reason: String) {
        self.with(name, |task| {
            task.skipped += 1;
            task.last_error = Some(reason);
        });
    }

    /// The `health.json` rows and the names of the degraded tasks at `now_ms`.
    pub(super) fn health(&self, now_ms: u64) -> (Vec<Value>, Vec<&'static str>) {
        let tasks = self.tasks.lock().unwrap_or_else(|p| p.into_inner());
        let mut rows = Vec::new();
        let mut degraded = Vec::new();
        for (name, task) in tasks.iter() {
            let since = task.last_success_ms.unwrap_or(task.registered_ms);
            let overdue = now_ms.saturating_sub(since) >= task.period_ms.saturating_mul(MISSED_PERIODS);
            if overdue {
                degraded.push(*name);
            }
            rows.push(json!({
                "task": name,
                "periodMs": task.period_ms,
                "inFlight": task.in_flight,
                "startedMs": task.started_ms,
                "lastProgressMs": task.last_progress_ms,
                "lastSuccessMs": task.last_success_ms,
                "runs": task.runs,
                "skipped": task.skipped,
                "lastError": task.last_error,
                "degraded": overdue,
                "overdueMs": overdue.then(|| now_ms.saturating_sub(since)),
            }));
        }
        (rows, degraded)
    }
}
