//! Bounded, cancellable blocking maintenance work (BROKER-CONTRACT BR6; audit GB-20).
//!
//! A deadline on an `await` is not cancellation: the closure keeps running on its blocking thread. Every unit of blocking work
//! here therefore receives a [`Cancel`] it must poll in each loop, the waiter sets it when the deadline passes (or when the
//! waiting future is dropped), and the work stays counted in the pool's outstanding total until its closure actually returns,
//! never until the waiter gave up. A pool refuses new work once its outstanding total reaches its cap, so repeated timed-out
//! maintenance cannot grow the blocking thread pool without bound, and the refusal is a typed stop, not a hang.
//!
//! The pool belongs to one broker (`Inner::blocking`): a process-wide pool let the residual work of one broker refuse another's census
//! as `saturated`, which is only ever visible where several brokers share a process (the tests), and then as a flaky wrong reason.

use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::Duration;

/// Most blocking maintenance closures (running or abandoned past their deadline) one pool admits at once.
pub(super) const MAX_OUTSTANDING_BLOCKING: usize = 8;

/// Why a bounded blocking call returned no result.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum BoundedStop {
    /// The work was still running at the deadline. It was told to cancel and stays counted as outstanding until it stops.
    Deadline,
    /// The work panicked.
    Failed,
    /// The pool already holds its cap of outstanding closures: nothing was started.
    Saturated,
}

/// The cooperative cancellation a blocking closure polls.
#[derive(Clone, Debug, Default)]
pub(super) struct Cancel(Arc<AtomicBool>);

impl Cancel {
    pub(super) fn is_set(&self) -> bool {
        self.0.load(Ordering::SeqCst)
    }

    fn set(&self) {
        self.0.store(true, Ordering::SeqCst);
    }
}

/// Counts the closures a pool has admitted and not yet seen return.
pub(super) struct BlockingPool {
    outstanding: Arc<AtomicUsize>,
    cap: usize,
}

/// Decrements the outstanding total when the closure's thread is done with it, whatever the way out (return or panic).
struct Residual(Arc<AtomicUsize>);

impl Drop for Residual {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::SeqCst);
    }
}

/// Sets the cancel flag when the waiting future is dropped before the work finished (the job was cancelled or the broker stopped).
struct CancelOnDrop<'a>(&'a Cancel, bool);

impl Drop for CancelOnDrop<'_> {
    fn drop(&mut self) {
        if !self.1 {
            self.0.set();
        }
    }
}

impl BlockingPool {
    pub(super) fn new(cap: usize) -> Self {
        Self { outstanding: Arc::new(AtomicUsize::new(0)), cap }
    }

    /// Closures admitted and not yet returned, including those whose waiter timed out: the residual work, visible and bounded.
    pub(super) fn outstanding(&self) -> usize {
        self.outstanding.load(Ordering::SeqCst)
    }

    /// Runs `work` off the async workers and waits at most `deadline` for its result. At the deadline `work` is told to cancel; its
    /// slot is released only when it returns.
    pub(super) async fn run<T: Send + 'static>(&self, deadline: Duration, work: impl FnOnce(&Cancel) -> T + Send + 'static) -> Result<T, BoundedStop> {
        // `fetch_update` is deprecated in favour of `try_update`, which is newer than this workspace's MSRV (1.85).
        #[allow(deprecated)]
        let admitted = self.outstanding.fetch_update(Ordering::SeqCst, Ordering::SeqCst, |held| (held < self.cap).then_some(held + 1));
        if admitted.is_err() {
            return Err(BoundedStop::Saturated);
        }
        let residual = Residual(self.outstanding.clone());
        let cancel = Cancel::default();
        let worker = cancel.clone();
        let mut guard = CancelOnDrop(&cancel, false);
        let handle = tokio::task::spawn_blocking(move || {
            let _residual = residual;
            work(&worker)
        });
        let result = tokio::time::timeout(deadline, handle).await;
        guard.1 = result.is_ok();
        match result {
            Ok(Ok(value)) => Ok(value),
            Ok(Err(_)) => Err(BoundedStop::Failed),
            Err(_) => {
                cancel.set();
                Err(BoundedStop::Deadline)
            }
        }
    }
}
