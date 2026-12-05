//! The broker's only door to the sccache gateway state machine.
//!
//! `ThinCache` is one `&mut` state machine whose operations do blocking I/O (gateway probes, the
//! `sccache --show-stats` child, gateway recovery). Production symptoms S1 and S2 came from calling it
//! under a bare `Mutex` on tokio workers: one wedged probe stalled every PREPARING job and starved the
//! runtime workers that would have heard a cancel. Every call now:
//!
//! * runs on a blocking thread, never on a runtime worker;
//! * waits for the cache with a bounded `try_lock` loop that gives up as soon as its caller does, so an
//!   abandoned or timed-out caller never starts I/O it no longer needs;
//! * is awaited with a cancel signal and a deadline, so a job waiting on the cache still cancels promptly.
//!
//! The cache's own operations are bounded (timed connect, killed stats child, recovery deadline), so the
//! time the lock is held is bounded too. Calls that must happen regardless of the caller (releasing a
//! job's admission) are queued without an abandon flag.

use rustright_cache::ThinCache;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, TryLockError};
use std::time::Duration;
use tokio::sync::watch;

const LOCK_POLL: Duration = Duration::from_millis(5);

/// Why a call returned without a result.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CacheWait {
    /// The job was cancelled while waiting.
    Cancelled,
    /// The deadline passed (the cache is busy, or its operation is slow).
    TimedOut,
    /// The blocking thread failed.
    Failed(String),
}

#[derive(Clone)]
pub struct CacheHandle {
    cache: Arc<Mutex<ThinCache>>,
}

impl CacheHandle {
    pub fn new(cache: ThinCache) -> Self {
        Self { cache: Arc::new(Mutex::new(cache)) }
    }

    /// Queues `work` on a blocking thread. It runs once the cache is free, unless `abandon` is set first.
    fn queue<T: Send + 'static>(&self, abandon: Option<Arc<AtomicBool>>, work: impl FnOnce(&mut ThinCache) -> T + Send + 'static) -> tokio::task::JoinHandle<Option<T>> {
        let cache = self.cache.clone();
        tokio::task::spawn_blocking(move || {
            let abandoned = || abandon.as_ref().is_some_and(|flag| flag.load(Ordering::SeqCst));
            loop {
                if abandoned() {
                    return None;
                }
                match cache.try_lock() {
                    Ok(mut guard) => return if abandoned() { None } else { Some(work(&mut guard)) },
                    Err(TryLockError::Poisoned(poisoned)) => {
                        let mut guard = poisoned.into_inner();
                        return if abandoned() { None } else { Some(work(&mut guard)) };
                    }
                    Err(TryLockError::WouldBlock) => std::thread::sleep(LOCK_POLL),
                }
            }
        })
    }

    /// Runs `work`, giving up when `cancel` fires or `wait` elapses. A given-up call that had not started
    /// never starts; one already running finishes on its own thread and its result is dropped.
    pub async fn call<T: Send + 'static>(&self, wait: Duration, cancel: Option<&mut watch::Receiver<bool>>, work: impl FnOnce(&mut ThinCache) -> T + Send + 'static) -> Result<T, CacheWait> {
        let abandon = Arc::new(AtomicBool::new(false));
        let handle = self.queue(Some(abandon.clone()), work);
        let cancelled = async {
            match cancel {
                Some(rx) => super::admit::wait_for_cancel(rx).await,
                None => std::future::pending::<()>().await,
            }
        };
        let outcome = tokio::select! {
            done = handle => match done {
                Ok(Some(value)) => Ok(value),
                Ok(None) => Err(CacheWait::TimedOut),
                Err(error) => Err(CacheWait::Failed(error.to_string())),
            },
            _ = cancelled => Err(CacheWait::Cancelled),
            _ = tokio::time::sleep(wait) => Err(CacheWait::TimedOut),
        };
        if outcome.is_err() {
            abandon.store(true, Ordering::SeqCst);
        }
        outcome
    }

    /// Runs `work` whatever happens to the caller, waiting at most `wait` for its result. Used for steps
    /// that must not be skipped (deregistering a job); on a timeout the work still completes later.
    pub async fn call_always<T: Send + 'static>(&self, wait: Duration, work: impl FnOnce(&mut ThinCache) -> T + Send + 'static) -> Result<T, CacheWait> {
        let handle = self.queue(None, work);
        match tokio::time::timeout(wait, handle).await {
            Ok(Ok(Some(value))) => Ok(value),
            Ok(Ok(None)) => Err(CacheWait::TimedOut),
            Ok(Err(error)) => Err(CacheWait::Failed(error.to_string())),
            Err(_) => Err(CacheWait::TimedOut),
        }
    }

    /// Queues `work` and returns at once. It runs when the cache is free.
    pub fn spawn_always(&self, work: impl FnOnce(&mut ThinCache) + Send + 'static) {
        drop(self.queue(None, work));
    }

    /// Synchronous variant for contexts with no async runtime (never from a runtime worker).
    pub fn with_blocking<T>(&self, work: impl FnOnce(&mut ThinCache) -> T) -> T {
        let mut guard = self.cache.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
        work(&mut guard)
    }
}
