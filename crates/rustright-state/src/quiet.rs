//! The quiet lease: a client-held claim on a quiet host. While one is granted the broker keeps admitting root jobs
//! into its queue but starts none that does not run under the lease; work already running finishes, the holder's own
//! jobs run, and `pause-admission` is untouched (it refuses, a lease only queues). This module is the pure record and
//! its lifecycle: nothing here reads the clock, probes a process or touches the scheduler. The caller passes the time,
//! the holder-liveness probe and the load, so every transition is decided the same way in the broker and in a test.
//!
//! Two clocks meet here and never mix. Wall time ([`QuietNow::wall_ms`]) is for records and events only: when a lease
//! was requested, granted and ended. Every deadline (the drain wait, the TTL) is enforced on monotonic time
//! ([`QuietNow::mono_ms`], milliseconds since an origin the caller fixes once), so a wall clock that is set back can
//! never stretch a lease past its TTL.
//!
//! One lease at a time. A lease is first `DRAINING` (the gate is up, so no new foreign work starts, and it waits for
//! admitted foreign work to finish) and is granted when none is left, or ends with `DRAIN_TIMEOUT` once the wait the
//! client asked for has passed. A granted lease ends by release, by its TTL (at most [`QUIET_LEASE_MAX_TTL_MS`], from
//! the grant), when its holder is gone, or when a cutover cancels it. Every end is kept for a while, with the load at
//! grant and at release, so a receipt can prove a run happened inside a quiet window.

use rustright_core::ProcessIdentity;
use serde_json::{json, Value};
use std::collections::VecDeque;

/// Longest a lease may be held, from its grant.
pub const QUIET_LEASE_MAX_TTL_MS: u64 = 30 * 60_000;
/// Longest a client may ask a lease to wait for in-flight work to drain.
pub const QUIET_LEASE_MAX_DRAIN_WAIT_MS: u64 = QUIET_LEASE_MAX_TTL_MS;
/// Ended leases kept for `status` and for an idempotent release.
const ENDED_KEPT: usize = 16;

pub const CODE_TTL_INVALID: &str = "LEASE_TTL_INVALID";
pub const CODE_BUSY: &str = "LEASE_BUSY";
pub const CODE_TIMEOUT: &str = "LEASE_TIMEOUT";
pub const CODE_EXPIRED: &str = "LEASE_EXPIRED";
pub const CODE_HOLDER_GONE: &str = "LEASE_HOLDER_GONE";
pub const CODE_CANCELLED_CUTOVER: &str = "LEASE_CANCELLED_CUTOVER";

/// The time a caller passes in: wall time for the records, monotonic time for the deadlines.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct QuietNow {
    /// Unix milliseconds. Recorded, never compared to a deadline.
    pub wall_ms: u64,
    /// Milliseconds on a monotonic clock since a fixed origin. Every deadline is decided on this.
    pub mono_ms: u64,
}

/// Who keeps the lease alive.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum QuietOwner {
    /// A broker job that asked for a quiet window: the lease lasts while that job is live.
    Job(String),
    /// A client process: the lease lasts while that process is. `None` means no process is named, and only the TTL
    /// ends the lease.
    Client(Option<ProcessIdentity>),
}

impl QuietOwner {
    /// `job:<id>`, `client:<pid>` or `client:untracked`.
    pub fn label(&self) -> String {
        match self {
            Self::Job(id) => format!("job:{id}"),
            Self::Client(Some(identity)) => format!("client:{}", identity.pid),
            Self::Client(None) => "client:untracked".to_owned(),
        }
    }
}

/// What the scheduler holds around a lease at one moment.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct QuietLoad {
    /// Admitted holders that are neither the lease's work nor its owner's own job.
    pub in_flight_others: usize,
    /// Queued tickets the gate keeps waiting.
    pub queued_behind: usize,
    /// Of those, RustRight's and RightKit's own (`FIRST`/`SECOND`) roots: no grant while any waits (rustright#133).
    pub priority_waiting: usize,
}

impl QuietLoad {
    /// `{inFlightOthers, queuedBehind}`.
    pub fn json(self) -> Value {
        json!({ "inFlightOthers": self.in_flight_others, "queuedBehind": self.queued_behind })
    }
}

/// One lease, draining or held.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct QuietLease {
    pub id: String,
    pub owner: QuietOwner,
    pub reason: String,
    pub ttl_ms: u64,
    pub requested_at_ms: u64,
    /// When the lease was granted, in wall time, for the record; `None` while it waits for in-flight work to drain.
    pub acquired_at_ms: Option<u64>,
    /// When the lease was granted on the monotonic clock (its TTL runs from here).
    pub acquired_mono_ms: Option<u64>,
    /// The latest moment, on the monotonic clock, a draining lease may still be granted.
    pub drain_deadline_mono_ms: u64,
    /// The load when it was granted.
    pub at_grant: Option<QuietLoad>,
}

impl QuietLease {
    pub fn is_held(&self) -> bool {
        self.acquired_at_ms.is_some()
    }

    /// When a granted lease ends by TTL, in wall time as it was when the lease was granted. For the record: the TTL
    /// itself is enforced on [`Self::expires_mono_ms`].
    pub fn expires_at_ms(&self) -> Option<u64> {
        self.acquired_at_ms.map(|acquired| acquired.saturating_add(self.ttl_ms))
    }

    /// When a granted lease ends by TTL, on the monotonic clock.
    pub fn expires_mono_ms(&self) -> Option<u64> {
        self.acquired_mono_ms.map(|acquired| acquired.saturating_add(self.ttl_ms))
    }

    /// Milliseconds a granted lease has left, by the monotonic clock; `None` while it is still draining.
    pub fn remaining_ms(&self, now: QuietNow) -> Option<u64> {
        self.expires_mono_ms().map(|expires| expires.saturating_sub(now.mono_ms))
    }

    /// The lease as `status` and the grant event report it.
    pub fn json(&self, now: QuietNow) -> Value {
        json!({
            "id": self.id,
            "state": if self.is_held() { "HELD" } else { "DRAINING" },
            "owner": self.owner.label(),
            "reason": self.reason,
            "ttlMs": self.ttl_ms,
            "requestedAtMs": self.requested_at_ms,
            "acquiredAtMs": self.acquired_at_ms,
            "expiresAtMs": self.expires_at_ms(),
            "remainingMs": self.remaining_ms(now),
            "drainRemainingMs": if self.is_held() { None } else { Some(self.drain_deadline_mono_ms.saturating_sub(now.mono_ms)) },
            "atGrant": self.at_grant.map(QuietLoad::json),
        })
    }
}

/// How a lease ended.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LeaseEnd {
    Released,
    Expired,
    HolderGone,
    CancelledCutover,
    /// It never drained within the wait the client asked for.
    DrainTimeout,
    /// The client left, or released, before the lease was granted.
    Abandoned,
}

impl LeaseEnd {
    pub fn wire(self) -> &'static str {
        match self {
            Self::Released => "RELEASED",
            Self::Expired => "EXPIRED",
            Self::HolderGone => "HOLDER_GONE",
            Self::CancelledCutover => "CANCELLED_CUTOVER",
            Self::DrainTimeout => "DRAIN_TIMEOUT",
            Self::Abandoned => "ABANDONED",
        }
    }

    /// The code a client waiting on the lease sees, for an end that is not a release by its holder.
    pub fn code(self) -> Option<&'static str> {
        match self {
            Self::Released | Self::Abandoned => None,
            Self::Expired => Some(CODE_EXPIRED),
            Self::HolderGone => Some(CODE_HOLDER_GONE),
            Self::CancelledCutover => Some(CODE_CANCELLED_CUTOVER),
            Self::DrainTimeout => Some(CODE_TIMEOUT),
        }
    }
}

/// A lease that ended, with the load at its release.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EndedLease {
    pub lease: QuietLease,
    pub end: LeaseEnd,
    pub ended_at_ms: u64,
    pub at_release: QuietLoad,
}

impl EndedLease {
    /// The receipt form: the lease, how it ended, and the load at grant and at release.
    pub fn json(&self) -> Value {
        json!({
            "id": self.lease.id,
            "end": self.end.wire(),
            "code": self.end.code(),
            "owner": self.lease.owner.label(),
            "reason": self.lease.reason,
            "ttlMs": self.lease.ttl_ms,
            "requestedAtMs": self.lease.requested_at_ms,
            "acquiredAtMs": self.lease.acquired_at_ms,
            "endedAtMs": self.ended_at_ms,
            "atGrant": self.lease.at_grant.map(QuietLoad::json),
            "atRelease": self.at_release.json(),
        })
    }
}

/// Why a request for a lease was refused.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum QuietRefusal {
    /// The TTL is zero or above [`QUIET_LEASE_MAX_TTL_MS`], or the drain wait above its limit.
    Invalid(String),
    /// Another lease (draining or held) has the gate. The caller may wait for it.
    Busy { held_by: String },
}

impl QuietRefusal {
    pub fn code(&self) -> &'static str {
        match self {
            Self::Invalid(_) => CODE_TTL_INVALID,
            Self::Busy { .. } => CODE_BUSY,
        }
    }

    pub fn message(&self) -> String {
        match self {
            Self::Invalid(message) => message.clone(),
            Self::Busy { held_by } => format!("another quiet lease is in force ({held_by})"),
        }
    }
}

/// What a release found.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Released {
    /// This call ended the lease.
    Ended(Box<EndedLease>),
    /// The lease had already ended, however it ended.
    Already(LeaseEnd),
    /// No lease with that id is known (never granted here, or the broker restarted).
    NotHeld,
}

/// The quiet leases of one broker: at most one in force, and the recent ends.
#[derive(Debug, Default)]
pub struct QuietLeases {
    current: Option<QuietLease>,
    ended: VecDeque<EndedLease>,
}

impl QuietLeases {
    pub fn new() -> Self {
        Self::default()
    }

    /// The lease in force, draining or held.
    pub fn current(&self) -> Option<&QuietLease> {
        self.current.as_ref()
    }

    /// The recorded end of lease `id`, while it is still kept.
    pub fn end_of(&self, id: &str) -> Option<&EndedLease> {
        self.ended.iter().find(|ended| ended.lease.id == id)
    }

    /// Opens a lease in the `DRAINING` state: the caller raises the quiet gate now and calls [`Self::try_grant`] until
    /// in-flight work has drained. Refused when another lease is in force or the TTL or drain wait is out of range.
    pub fn request(&mut self, id: &str, owner: QuietOwner, ttl_ms: u64, reason: &str, wait_drain_ms: u64, now: QuietNow) -> Result<(), QuietRefusal> {
        if ttl_ms == 0 || ttl_ms > QUIET_LEASE_MAX_TTL_MS {
            return Err(QuietRefusal::Invalid(format!("a quiet lease's ttl must be 1 to {QUIET_LEASE_MAX_TTL_MS} ms, not {ttl_ms}")));
        }
        if wait_drain_ms > QUIET_LEASE_MAX_DRAIN_WAIT_MS {
            return Err(QuietRefusal::Invalid(format!("a quiet lease may wait at most {QUIET_LEASE_MAX_DRAIN_WAIT_MS} ms for the host to drain, not {wait_drain_ms}")));
        }
        if let Some(current) = &self.current {
            return Err(QuietRefusal::Busy { held_by: format!("{} held by {}", current.id, current.owner.label()) });
        }
        self.current = Some(QuietLease {
            id: id.to_owned(),
            owner,
            reason: reason.to_owned(),
            ttl_ms,
            requested_at_ms: now.wall_ms,
            acquired_at_ms: None,
            acquired_mono_ms: None,
            drain_deadline_mono_ms: now.mono_ms.saturating_add(wait_drain_ms),
            at_grant: None,
        });
        Ok(())
    }

    /// Grants the draining lease `id` once no foreign work is in flight and no `FIRST`/`SECOND` root waits. True when
    /// this call granted it; false when work is still in flight or waiting, or the lease is not draining. The TTL runs
    /// from this moment.
    pub fn try_grant(&mut self, id: &str, now: QuietNow, load: QuietLoad) -> bool {
        match self.current.as_mut() {
            Some(lease) if lease.id == id && !lease.is_held() && load.in_flight_others == 0 && load.priority_waiting == 0 => {
                lease.acquired_at_ms = Some(now.wall_ms);
                lease.acquired_mono_ms = Some(now.mono_ms);
                lease.at_grant = Some(load);
                true
            }
            _ => false,
        }
    }

    /// One liveness tick. Ends the lease in force when its drain wait has run out (`DRAIN_TIMEOUT`), its TTL has
    /// passed (`EXPIRED`), or its holder is gone (`HOLDER_GONE`); returns what ended. A lease still within its limits
    /// with a live holder is left alone.
    pub fn tick(&mut self, now: QuietNow, holder_alive: &dyn Fn(&QuietOwner) -> bool, load: QuietLoad) -> Option<EndedLease> {
        let end = {
            let lease = self.current.as_ref()?;
            if lease.is_held() {
                if lease.expires_mono_ms().is_some_and(|expires| now.mono_ms >= expires) {
                    Some(LeaseEnd::Expired)
                } else if !holder_alive(&lease.owner) {
                    Some(LeaseEnd::HolderGone)
                } else {
                    None
                }
            } else if now.mono_ms >= lease.drain_deadline_mono_ms {
                Some(LeaseEnd::DrainTimeout)
            } else if !holder_alive(&lease.owner) {
                Some(LeaseEnd::HolderGone)
            } else {
                None
            }
        }?;
        self.finish(end, now, load)
    }

    /// Releases lease `id`. Idempotent: a lease that already ended, however it ended, is reported as such.
    pub fn release(&mut self, id: &str, now: QuietNow, load: QuietLoad) -> Released {
        if self.current.as_ref().is_some_and(|lease| lease.id == id) {
            // A draining lease released by its client is abandoned, not released: it was never granted.
            let end = if self.current.as_ref().is_some_and(QuietLease::is_held) { LeaseEnd::Released } else { LeaseEnd::Abandoned };
            return match self.finish(end, now, load) {
                Some(ended) => Released::Ended(Box::new(ended)),
                None => Released::NotHeld,
            };
        }
        match self.end_of(id) {
            Some(ended) => Released::Already(ended.end),
            None => Released::NotHeld,
        }
    }

    /// A cutover cancels the lease in force, draining or held: the drain fence takes precedence over a lease.
    pub fn cancel_for_cutover(&mut self, now: QuietNow, load: QuietLoad) -> Option<EndedLease> {
        self.finish(LeaseEnd::CancelledCutover, now, load)
    }

    /// Ends the draining lease `id` as abandoned, for a client that left before it was granted. A granted lease is
    /// left alone: it is its holder's to release, or ends by TTL or holder liveness.
    pub fn abandon(&mut self, id: &str, now: QuietNow, load: QuietLoad) -> Option<EndedLease> {
        if self.current.as_ref().is_some_and(|lease| lease.id == id && !lease.is_held()) {
            return self.finish(LeaseEnd::Abandoned, now, load);
        }
        None
    }

    fn finish(&mut self, end: LeaseEnd, now: QuietNow, load: QuietLoad) -> Option<EndedLease> {
        let lease = self.current.take()?;
        let ended = EndedLease { lease, end, ended_at_ms: now.wall_ms, at_release: load };
        self.ended.push_front(ended.clone());
        self.ended.truncate(ENDED_KEPT);
        Some(ended)
    }

    /// `rustright quiet status`: the lease in force, the load now, and the recent ends, newest first.
    pub fn status(&self, now: QuietNow, load: QuietLoad) -> Value {
        json!({
            "held": self.current.as_ref().is_some_and(QuietLease::is_held),
            "draining": self.current.as_ref().is_some_and(|lease| !lease.is_held()),
            "lease": self.current.as_ref().map(|lease| {
                let mut json = lease.json(now);
                json["priorityWaiting"] = json!(load.priority_waiting > 0);
                json
            }),
            "inFlightOthers": load.in_flight_others,
            "queuedBehind": load.queued_behind,
            // True: a held lease's holder releases at its next checkpoint (rustright#133).
            "priorityWaiting": load.priority_waiting > 0,
            "priorityWaitingCount": load.priority_waiting,
            "maxTtlMs": QUIET_LEASE_MAX_TTL_MS,
            "recent": self.ended.iter().map(EndedLease::json).collect::<Vec<_>>(),
        })
    }

    /// The `quietLease` member of `health.json`: `null` unless a lease is in force.
    pub fn health(&self, now: QuietNow, load: QuietLoad) -> Value {
        match &self.current {
            Some(lease) => json!({
                "id": lease.id,
                "state": if lease.is_held() { "HELD" } else { "DRAINING" },
                "owner": lease.owner.label(),
                "remainingMs": lease.remaining_ms(now),
                "queuedBehind": load.queued_behind,
                "priorityWaiting": load.priority_waiting > 0,
                "priorityWaitingCount": load.priority_waiting,
            }),
            None => Value::Null,
        }
    }
}
