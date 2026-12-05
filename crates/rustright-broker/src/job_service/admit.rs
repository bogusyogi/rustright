//! Scheduler admission for one root, with the workspace key resolved first.
//!
//! The workspace lock must name the workspace a job will really use. The state layer maps a root to its
//! adopted workspace (a warm parent checkout), so two different paths can be one workspace. Locking the
//! raw path would let two aliases of one adopted identity hold write permits together. The permit is taken on the
//! resolved `job.workspace.key`: resolve, take the permit on that key, resolve again
//! under the permit, and if the key moved while the job waited, release and queue again on the new key.
//! The retry is bounded.

use rustright_core::{ErrorCode, RkError, RkResult};
use rustright_scheduler::{Blocker, Permit, Request, Scheduler};
use std::sync::atomic::{AtomicU8, AtomicUsize, Ordering};
use std::sync::Arc;
use tokio::sync::watch;

/// Pre-spawn steps a cancelled job stopped waiting for that are still running on their blocking threads (audit F10). Process-wide: the
/// blocking threads are the runtime's, shared by every broker in the process.
static ABANDONED: AtomicUsize = AtomicUsize::new(0);

/// Pre-spawn blocking steps abandoned by a cancelled job and not yet returned: residual work, reported beside the maintenance pool's.
pub(super) fn abandoned_admission_work() -> usize {
    ABANDONED.load(Ordering::SeqCst)
}

/// Times a root may re-queue because its workspace key moved while it waited.
pub(super) const MAX_REACQUIRE: u32 = 3;

pub(super) const QUEUE_CANCELLED: &str = "RK_QUEUE_CANCELLED";
/// New pre-spawn work is refused while this many abandoned steps are still running (audit R05).
pub(super) const ADMISSION_SATURATED: &str = "RK_ADMISSION_SATURATED";

/// Most abandoned pre-spawn steps (cancelled jobs' work still running on blocking threads) the broker lets accumulate before it refuses
/// new pre-spawn work: the same bound as the maintenance pool's outstanding work (`blocking::MAX_OUTSTANDING_BLOCKING`).
pub(super) const MAX_ABANDONED_ADMISSION_WORK: usize = super::blocking::MAX_OUTSTANDING_BLOCKING;
pub(super) const WORKSPACE_KEY_UNSTABLE: &str = "RK_WORKSPACE_KEY_UNSTABLE";

fn coded(code: &'static str, message: impl Into<String>) -> RkError {
    RkError::coded(ErrorCode::new(code), message)
}

pub(super) async fn wait_for_cancel(rx: &mut watch::Receiver<bool>) {
    if *rx.borrow() {
        return;
    }
    let _ = rx.wait_for(|cancelled| *cancelled).await;
}

/// Runs blocking work off the async workers and gives up on it the moment the job is cancelled. The work
/// itself cannot be interrupted and finishes on its own thread; the job stops waiting for it and leaves
/// whatever it holds (permit, queue slot) at once. Every pre-spawn step that can take long goes through here,
/// so a cancelled job reaches a terminal state promptly wherever it is parked.
///
/// Abandoned work is not forgotten: it is counted in [`abandoned_admission_work`] from the moment the job gives up on it until its closure
/// returns (audit F10). State: 0 running and awaited, 1 abandoned and counted, 2 returned.
///
/// The residual work is bounded, not only counted (audit R05): while [`MAX_ABANDONED_ADMISSION_WORK`] abandoned steps are still running
/// (a filesystem or cache stall that cancellations keep piling onto), new work is refused with [`ADMISSION_SATURATED`] before it is
/// dispatched, so repeated cancellation cannot grow the blocking threads without bound. The refusal is a typed stop the caller can retry.
pub(super) async fn or_cancelled<T: Send + 'static>(cancel: &mut watch::Receiver<bool>, work: impl FnOnce() -> T + Send + 'static) -> RkResult<T> {
    // Already cancelled: nothing is dispatched, so nothing is abandoned.
    if *cancel.borrow() {
        return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
    }
    let abandoned = ABANDONED.load(Ordering::SeqCst);
    if abandoned >= MAX_ABANDONED_ADMISSION_WORK {
        return Err(coded(ADMISSION_SATURATED, format!("{abandoned} pre-spawn steps abandoned by cancelled jobs are still running (at most {MAX_ABANDONED_ADMISSION_WORK}); retry when they finish")));
    }
    let state = Arc::new(AtomicU8::new(0));
    let returned = Arc::clone(&state);
    let handle = tokio::task::spawn_blocking(move || {
        // Runs when the closure returns or panics, so abandoned work is never counted past its end.
        struct Returned(Arc<AtomicU8>);
        impl Drop for Returned {
            fn drop(&mut self) {
                if self.0.swap(2, Ordering::SeqCst) == 1 {
                    ABANDONED.fetch_sub(1, Ordering::SeqCst);
                }
            }
        }
        let _returned = Returned(returned);
        work()
    });
    tokio::select! {
        done = handle => done.map_err(|e| RkError::new(format!("blocking admission step failed: {e}"))),
        _ = wait_for_cancel(cancel) => {
            // Counted before it is marked abandoned, so the closure's decrement (which needs the mark) never comes first.
            ABANDONED.fetch_add(1, Ordering::SeqCst);
            if state.compare_exchange(0, 1, Ordering::SeqCst, Ordering::SeqCst).is_err() {
                ABANDONED.fetch_sub(1, Ordering::SeqCst);
            }
            Err(coded(QUEUE_CANCELLED, "queued request cancelled"))
        }
    }
}

/// Resolution of a root's workspace, run on a blocking thread.
pub(super) type Resolver<W> = Box<dyn FnOnce() -> RkResult<Option<W>> + Send + 'static>;

/// A granted permit with the workspace it was granted for.
pub(super) struct Admitted<W> {
    pub permit: Permit,
    pub workspace: Option<W>,
    /// Holders and reserved tickets that held the root back, from the permit that was kept.
    pub blockers: Vec<Blocker>,
    /// Permits released and re-requested because the workspace key moved.
    pub reacquired: u32,
    /// `now` when the root first joined the scheduler queue, after its workspace was first resolved.
    pub entered_at: u64,
}

/// Takes a permit on the resolved workspace key. `resolve` returns the root's workspace (`None` for a root
/// with none); `key_of` names its exclusion key; `request` builds the scheduler request for a key.
#[allow(clippy::too_many_arguments)]
pub(super) async fn admit<W: Send + 'static>(
    scheduler: &Scheduler,
    cancel: &mut watch::Receiver<bool>,
    now: impl Fn() -> u64,
    resolve: impl Fn() -> Resolver<W>,
    key_of: impl Fn(&W) -> String,
    mut request: impl FnMut(Option<String>) -> Request,
    before_attempt: impl Fn() -> bool,
    mut acquire_resource: impl FnMut() -> RkResult<bool>,
    release_attempt: impl Fn(),
) -> RkResult<Admitted<W>> {
    let cancelled = || coded(QUEUE_CANCELLED, "queued request cancelled");
    let mut workspace = or_cancelled(cancel, resolve()).await??;
    let entered_at = now();
    let mut reacquired = 0;
    loop {
        let key = workspace.as_ref().map(&key_of);
        let mut planned = request(key.clone());
        planned.manual_start = true;
        let mut ticket = scheduler.enqueue(planned).map_err(|e| coded(QUEUE_CANCELLED, e.to_string()))?;
        loop {
            // The cutover/predecessor check can perform I/O; it runs outside the scheduler lock.
            // Its start claim remains published until the conditional scheduler grant is settled.
            let ready = before_attempt();
            ticket.set_start_ready(ready);
            if *cancel.borrow() {
                release_attempt();
                return Err(cancelled());
            }
            match if ready { ticket.try_start_with(&mut acquire_resource) } else { Ok(false) } {
                Ok(true) => break,
                Ok(false) => release_attempt(),
                Err(error) => {
                    release_attempt();
                    return Err(error);
                }
            }
            tokio::select! {
                _ = tokio::time::sleep(std::time::Duration::from_millis(25)) => {},
                _ = wait_for_cancel(cancel) => return Err(cancelled()),
            }
        }
        let permit = ticket.permit().await.map_err(|e| coded(QUEUE_CANCELLED, e.to_string()))?;
        let blockers = ticket.blockers();
        let current = or_cancelled(cancel, resolve()).await??;
        if current.as_ref().map(&key_of) == key {
            return Ok(Admitted { permit, workspace: current, blockers, reacquired, entered_at });
        }
        drop(permit);
        release_attempt();
        reacquired += 1;
        if reacquired > MAX_REACQUIRE {
            return Err(coded(WORKSPACE_KEY_UNSTABLE, format!("workspace key kept changing while queued ({reacquired} attempts)")));
        }
        workspace = current;
    }
}
