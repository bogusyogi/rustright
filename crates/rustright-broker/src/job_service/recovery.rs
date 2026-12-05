//! Restart recovery bookkeeping.
//!
//! Scanning every workspace directory before serving would take minutes with thousands of dead fixture records on a busy
//! disk, during which the broker would answer nothing. The broker serves as soon as the
//! persisted active index has been recovered (the only place an unreaped writer can be recorded in normal
//! operation) and recovers every other workspace in two ways:
//!
//! * lazily, before the first job uses the workspace; and
//! * in the background, so no workspace stays unchecked.
//!
//! Recovery never moves a workspace to a new generation (BROKER-CONTRACT §3, "the build folder never changes"):
//! a writer or resident that cannot be proven dead leaves its generation in place with an unreaped-writer pin on
//! it, and GC and eviction keep away from a pinned generation until a reap check proves the process gone. The
//! sweep is fenced per workspace by this tracker (`ThinState::workspace` waits for it), and GC is held back
//! until the whole sweep is complete, so nothing is evicted from a target before its writer was looked at. A
//! workspace whose persisted state still names an active writer also refuses `mark_running` ("workspace already
//! has active root"), so even a missed fence fails closed.

use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Condvar, Mutex};
use std::time::{Duration, Instant};

/// Longest a caller waits for another thread that is already recovering the workspace it needs.
const CLAIM_WAIT: Duration = Duration::from_secs(120);

#[derive(Default)]
struct Pending {
    waiting: HashSet<String>,
    claimed: HashSet<String>,
}

#[derive(Default)]
pub(super) struct Recovery {
    pending: Mutex<Pending>,
    changed: Condvar,
    total: AtomicU64,
    recovered: AtomicU64,
    complete: AtomicBool,
    /// Claims given back by a recovery that panicked.
    abandoned: AtomicU64,
    /// Woken whenever a claim ends (finished or given back), for callers that wait asynchronously (GB-78).
    settled: tokio::sync::Notify,
}

/// What [`Recovery::ensure`] did.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum Ensured {
    /// This call recovered the workspace: its persisted state may have changed under the caller.
    Recovered,
    /// This call waited while another thread recovered it, and it is recovered now: the state may have changed under the caller.
    Joined,
    /// Nothing was pending: it was recovered before.
    Unchanged,
    /// The wait ran out while another thread was still recovering it. Not recovered: admission must not proceed.
    Waiting { waited: Duration },
}

impl Ensured {
    /// Whether the workspace's persisted state may have changed under the caller (it must be re-read).
    pub fn changed(self) -> bool {
        matches!(self, Self::Recovered | Self::Joined)
    }
}

/// The claim on a key while its `recover` runs; a drop without `done` (a panic) re-queues the key.
struct Claim<'a> {
    recovery: &'a Recovery,
    key: &'a str,
    done: bool,
}

impl Drop for Claim<'_> {
    fn drop(&mut self) {
        if !self.done {
            let mut pending = self.recovery.lock();
            pending.claimed.remove(self.key);
            pending.waiting.insert(self.key.to_owned());
            self.recovery.abandoned.fetch_add(1, Ordering::SeqCst);
            self.recovery.complete.store(false, Ordering::SeqCst);
            self.recovery.changed.notify_all();
            self.recovery.settled.notify_waiters();
        }
    }
}

/// Recovery progress as `LIST` reports it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) struct Progress {
    pub recovered: u64,
    pub total: u64,
    pub complete: bool,
}

impl Recovery {
    /// Marks the workspaces still to be recovered. `already` counts those recovered up front.
    pub fn begin(&self, keys: impl IntoIterator<Item = String>, already: u64) {
        let mut pending = self.lock();
        pending.waiting = keys.into_iter().collect();
        let total = pending.waiting.len() as u64 + already;
        self.total.store(total, Ordering::SeqCst);
        self.recovered.store(already, Ordering::SeqCst);
        self.complete.store(pending.waiting.is_empty(), Ordering::SeqCst);
    }

    pub fn progress(&self) -> Progress {
        Progress { recovered: self.recovered.load(Ordering::SeqCst), total: self.total.load(Ordering::SeqCst), complete: self.complete.load(Ordering::SeqCst) }
    }

    pub fn is_complete(&self) -> bool {
        self.complete.load(Ordering::SeqCst)
    }

    /// Keys not yet recovered, for the background sweep.
    pub fn remaining(&self) -> Vec<String> {
        let mut keys: Vec<String> = self.lock().waiting.iter().cloned().collect();
        keys.sort();
        keys
    }

    /// [`Recovery::ensure_within`] with the standard bound ([`CLAIM_WAIT`]).
    pub fn ensure(&self, key: &str, recover: impl FnOnce()) -> Ensured {
        self.ensure_within(key, CLAIM_WAIT, recover)
    }

    /// Runs `recover` for `key` unless it was already recovered. A key another thread is recovering is waited for, at most `wait`. The answer says which
    /// of the four things happened (GB-78): this call recovered it, it waited while another thread did, nothing was pending (already recovered), or the wait
    /// ran out with the other thread still recovering: the workspace is NOT recovered and the caller must not proceed as if it were.
    ///
    /// A `recover` that panics gives its claim back (the key is pending again, never counted as recovered), so a panic never leaves an anonymous claimed
    /// entry that nothing will finish; the panic then propagates.
    pub fn ensure_within(&self, key: &str, wait: Duration, recover: impl FnOnce()) -> Ensured {
        let mut pending = self.lock();
        let started = Instant::now();
        let mut waited = false;
        loop {
            if pending.waiting.remove(key) {
                pending.claimed.insert(key.to_owned());
                drop(pending);
                let mut claim = Claim { recovery: self, key, done: false };
                recover();
                claim.done = true;
                drop(claim);
                let mut pending = self.lock();
                pending.claimed.remove(key);
                self.recovered.fetch_add(1, Ordering::SeqCst);
                if pending.waiting.is_empty() && pending.claimed.is_empty() {
                    self.complete.store(true, Ordering::SeqCst);
                }
                self.changed.notify_all();
                self.settled.notify_waiters();
                return Ensured::Recovered;
            }
            if !pending.claimed.contains(key) {
                return if waited { Ensured::Joined } else { Ensured::Unchanged };
            }
            if started.elapsed() >= wait {
                return Ensured::Waiting { waited: started.elapsed() };
            }
            waited = true;
            pending = self.changed.wait_timeout(pending, Duration::from_millis(200).min(wait.saturating_sub(started.elapsed()).max(Duration::from_millis(1)))).unwrap_or_else(|p| p.into_inner()).0;
        }
    }

    /// Whether a thread is recovering `key` right now.
    pub fn is_claimed(&self, key: &str) -> bool {
        self.lock().claimed.contains(key)
    }

    /// Resolves when no thread is recovering `key` (at once when none is). A recovery that panicked has given its claim back, so this resolves then
    /// too and the caller recovers the key itself. Holds no lock while waiting and is dropped freely (a cancelled job stops waiting).
    pub async fn until_unclaimed(&self, key: &str) {
        loop {
            let notified = self.settled.notified();
            tokio::pin!(notified);
            // Registered before the check, so a claim that ends in between is not missed.
            notified.as_mut().enable();
            if !self.is_claimed(key) {
                return;
            }
            notified.await;
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Pending> {
        self.pending.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
    }
}
