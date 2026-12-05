//! Admission engine behind [`Scheduler`].
//!
//! All state sits behind one `std::sync::Mutex` that is never held across an
//! await: permit release and ticket abandonment run from `Drop`, which cannot
//! await. Permits reach waiters through tokio oneshot channels. A permit that
//! cannot be delivered (its waiter is gone) is collected and dropped only after
//! the lock is released, because dropping a permit re-enters the lock.
//!
//! Lock order: the core lock comes first, then any lock a heartbeat callback takes (the broker's job state).
//! Heartbeat callbacks run under the core lock and may lock job state, so no caller may drop a [`Permit`] or a
//! [`Ticket`], or call into the scheduler, while holding a lock a heartbeat callback takes.

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

use rustright_core::{Clock, SystemClock};
use tokio::runtime::Handle;
use tokio::sync::oneshot;

use crate::{
    invalid, Access, Blocker, CostRange, Heartbeat, HeartbeatFn, HeartbeatState, Lane, Priority, QueuedView, QuietCounts, Request, SchedulerConfig, SchedulerError, Slot, Snapshot, AGE_STEP_MS,
};

#[cfg(test)]
mod tests;

/// Blocker reason for a ticket held back by another ticket's starvation reservation (the blocker id is that ticket).
pub const RESERVATION_HOLD: &str = "reservation";

/// Blocker reason for a ticket held back by the quiet gate (the blocker id is the lease).
pub const QUIET_HOLD: &str = "quiet-lease";
/// Blocker reason for a ticket held behind an earlier-ranked queued ticket it conflicts with.
pub const QUEUE_ORDER_HOLD: &str = "queue-order";

type Delivery = Result<Permit, SchedulerError>;
type BlockerList = Arc<Mutex<Vec<Blocker>>>;

struct Shared {
    cfg: SchedulerConfig,
    clock: Arc<dyn Clock>,
    core: Mutex<Core>,
    /// Set when a scheduled drain was dropped unrun while the core lock was held (runtime shutdown).
    drain_abandoned: AtomicBool,
}

#[derive(Default)]
struct Core {
    next_seq: u64,
    /// Queued tickets in arrival order.
    queue: Vec<Waiting>,
    /// Admitted holders in start order.
    active: Vec<Active>,
    workspaces: HashMap<String, Workspace>,
    toolchain_active: bool,
    /// A coalesced drain task is queued on the runtime and has not run yet.
    drain_scheduled: bool,
    /// The quiet lease holding the gate. While set, only a request naming this lease starts; the rest stay queued.
    quiet: Option<String>,
    /// The gate's lease is still draining (not yet granted): `First` and `Second` roots pass it and the grant waits
    /// for them (rustright#133). Once granted, they queue like any other root and the lease reports them waiting.
    quiet_draining: bool,
}

#[derive(Default, Clone, Copy)]
struct Workspace {
    readers: u32,
    writer: bool,
}

struct Waiting {
    seq: u64,
    order: u64,
    manual_start: bool,
    start_resource_group: Option<String>,
    externally_ready: bool,
    id: String,
    lane: Lane,
    access: Access,
    workspace_key: Option<String>,
    priority: Priority,
    cost: Option<CostRange>,
    /// Measured memory in whole budget units, when the root has an observed peak.
    memory_need: Option<u32>,
    /// Exclusive classes declared by the submitter.
    exclusive: Vec<String>,
    /// Outside the compile budget and every lane cap (see [`Request::unmetered`]).
    unmetered: bool,
    /// Whether a `Write` here waits for the workspace's readers (see [`Request::changes_lockfile`]).
    changes_lockfile: bool,
    /// The quiet lease the request names (see [`Request::quiet_lease`]).
    quiet_lease: Option<String>,
    queued_at: u64,
    blockers: BlockerList,
    on_heartbeat: Option<HeartbeatFn>,
    delivery: oneshot::Sender<Delivery>,
}

struct Active {
    seq: u64,
    id: String,
    lane: Lane,
    access: Access,
    workspace_key: Option<String>,
    /// Job units this holder was granted (equal to its cost for a fixed-cost root).
    cost: Option<u32>,
    /// Budget units the holder is charged: its job units, raised to its measured memory need. `0` when uncosted.
    held: u32,
    /// Units of `held` lent back while the root waits on a Cargo lock (ADR-0002): `0`, or all of `held`.
    lent: u32,
    /// Exclusive classes this holder keeps until it ends.
    exclusive: Vec<String>,
    /// Outside the compile budget and every lane cap: never counted against a lane.
    unmetered: bool,
    /// The quiet lease this holder named when it was queued.
    quiet_lease: Option<String>,
}

/// [`Scheduler::quiet_counts`] on a locked core.
fn quiet_counts_in(core: &Core, lease: &str, owner_job: Option<&str>) -> QuietCounts {
    QuietCounts {
        in_flight_others: core.active.iter().filter(|a| a.quiet_lease.as_deref() != Some(lease) && owner_job != Some(a.id.as_str())).count(),
        queued_behind: core.queue.iter().filter(|w| w.quiet_lease.as_deref() != Some(lease)).count(),
        priority_waiting: core.queue.iter().filter(|w| w.quiet_lease.as_deref() != Some(lease) && is_tiered(w.priority)).count(),
    }
}

/// The `First` and `Second` tiers: a quiet lease is never granted ahead of them.
fn is_tiered(priority: Priority) -> bool {
    matches!(priority, Priority::First | Priority::Second)
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

/// Runs `f` under the scheduler lock, then drops any undeliverable permits outside it.
fn locked<R>(shared: &Arc<Shared>, f: impl FnOnce(&mut Core, &mut Vec<Permit>) -> R) -> R {
    let mut orphans = Vec::new();
    let out = f(&mut lock(&shared.core), &mut orphans);
    drop(orphans);
    out
}

fn emit(callback: &Option<HeartbeatFn>, state: HeartbeatState, lane: Lane, position: usize, now: u64, blockers: &BlockerList) {
    if let Some(callback) = callback {
        let blockers = lock(blockers).clone();
        callback(Heartbeat { state, lane, position, at_ms: now, blockers });
    }
}

/// What a costed root is admitted with: the job count it runs with and the budget units it is charged.
#[derive(Clone, Copy)]
struct Grant {
    jobs: u32,
    held: u32,
}

/// Budget units a costed root needs at least: its `min`, raised to its measured memory need, clamped to the budget.
fn min_charge(cfg: &SchedulerConfig, cost: CostRange, memory_need: Option<u32>) -> u32 {
    cost.min.max(charged_memory(cfg, memory_need))
}

/// Budget units a measured memory need charges: the need in whole units, clamped to the budget. `0` without one.
fn charged_memory(cfg: &SchedulerConfig, memory_need: Option<u32>) -> u32 {
    memory_need.unwrap_or(0).min(cfg.compile_budget.unwrap_or(u32::MAX))
}

/// Whether a host that can back `units` of memory cannot back a root's measured `memory_need`. A root without one is
/// never short: the guard then limits its grant instead.
fn memory_short(units: u32, memory_need: Option<u32>) -> bool {
    memory_need.is_some_and(|need| units < need)
}

/// A queued ticket's rank: its tier, raised to `Second` and then `First` once it has waited past the aging thresholds
/// (`SchedulerConfig::aging_past_second_ms`, `aging_past_first_ms`), plus one point per full [`AGE_STEP_MS`] waited.
/// A raised ticket keeps gaining age points, so among tickets of one effective tier the longest wait goes first.
fn rank(cfg: &SchedulerConfig, priority: Priority, waited_ms: u64) -> u64 {
    let aged_to = |threshold: Option<u64>| threshold.is_some_and(|after| waited_ms >= after);
    let tier = if aged_to(cfg.aging_past_first_ms) {
        Priority::First.rank()
    } else if aged_to(cfg.aging_past_second_ms) {
        Priority::Second.rank()
    } else {
        0
    };
    priority.rank().max(tier) + waited_ms / AGE_STEP_MS
}

fn budgeted(cfg: &SchedulerConfig, cost: Option<CostRange>) -> bool {
    cost.is_some() && cfg.compile_budget.is_some()
}

fn limit(cfg: &SchedulerConfig, lane: Lane) -> u32 {
    match lane {
        Lane::Control => cfg.control_concurrency,
        Lane::Analysis => cfg.analysis_concurrency,
        Lane::WorkspaceWrite => cfg.workspace_write_concurrency,
        Lane::Build => cfg.build_concurrency,
        Lane::ToolchainWrite => 1,
    }
}

/// Live guard: whole budget units the host can currently back with memory, after the reserve it keeps for the rest of the
/// host. `None` when the guard is off or the probe cannot tell, which never blocks.
fn memory_units(cfg: &SchedulerConfig) -> Option<u32> {
    let (unit, probe) = (cfg.cost_unit_bytes?, cfg.host_available_memory.as_ref()?);
    let units = probe()?.saturating_sub(cfg.memory_reserve_bytes.unwrap_or(0)) / unit.max(1);
    Some(u32::try_from(units).unwrap_or(u32::MAX))
}

/// Whether a holder in the given workspace state blocks an access mode. A writer waits for the readers only when
/// it may change the lockfile (`changes_lockfile`, BR26); any other writer waits for another writer alone.
fn workspace_blocks(ws: Workspace, access: Access, changes_lockfile: bool) -> bool {
    match access {
        Access::Read => ws.writer,
        Access::Write => ws.writer || (changes_lockfile && ws.readers > 0),
        Access::None | Access::Observe => false,
    }
}

/// Records a queued ticket `id` as what holds `w`, keeping the first reason per ticket.
fn hold_for(w: &Waiting, id: &str, reason: &str) {
    let mut held_by = lock(&w.blockers);
    if !held_by.iter().any(|b| b.id == id) {
        held_by.push(Blocker { id: id.to_string(), reason: reason.into() });
    }
}

/// Section 13.1.4: a blocked ticket that has waited at least the configured reservation threshold.
fn starved(cfg: &SchedulerConfig, waiting: &Waiting, now: u64) -> bool {
    cfg.reservation_after_ms.is_some_and(|after| now.saturating_sub(waiting.queued_at) >= after)
}

impl Core {
    fn is_known(&self, id: &str) -> bool {
        self.active.iter().any(|a| a.id == id) || self.queue.iter().any(|w| w.id == id)
    }

    /// Every granted unit, lent ones included (ADR-0002 `used_real`). The memory guard's "a costed root is running"
    /// and the reservation math use this (Sage C2): a lent root still holds its memory and resumes on its own.
    fn used(&self) -> u64 {
        self.active.iter().map(|a| u64::from(a.held)).sum()
    }

    fn lent(&self) -> u64 {
        self.active.iter().map(|a| u64::from(a.lent)).sum()
    }

    /// What the budget admission charges (Sage C1): `used − min(lent, lockWaitLendMaxUnits)`. Admission keeps this
    /// within the budget, so `used` never passes the budget plus the ceiling, however many lent roots resume at once.
    fn charged(&self, cfg: &SchedulerConfig) -> u64 {
        self.used() - self.lent().min(u64::from(cfg.lock_wait_lend_max_units))
    }

    /// Budget units free right now, ignoring reservations and the memory guard.
    fn free_units(&self, cfg: &SchedulerConfig) -> Option<u32> {
        let budget = cfg.compile_budget?;
        Some(u32::try_from(u64::from(budget).saturating_sub(self.charged(cfg))).unwrap_or(u32::MAX))
    }

    /// What a costed request would be granted if it started now, holding `reserve` units back for a reserved
    /// ticket. `None` when its minimum charge does not fit, because of the budget or, for a root joining running
    /// costed roots, the live memory guard. The first costed root is never limited by memory, and its charge is
    /// clamped to the budget.
    ///
    /// `memory_need` is the root's measured memory in whole units (see [`memory_need_units`]). With it, the root is
    /// charged at least that many units and the live guard asks whether the host can back that figure; without it,
    /// the guard limits the grant itself, as the estimate (one unit per granted job) always did.
    fn grant(&self, cfg: &SchedulerConfig, cost: CostRange, memory_need: Option<u32>, reserve: u32) -> Option<Grant> {
        let floor = min_charge(cfg, cost, memory_need);
        let mut available = self.free_units(cfg)?.saturating_sub(reserve);
        if let Some(units) = self.joined_memory_units(cfg) {
            if memory_short(units, memory_need) {
                return None;
            }
            if memory_need.is_none() {
                available = available.min(units);
            }
        }
        (available >= floor).then(|| {
            let jobs = cost.preferred.min(available);
            Grant { jobs, held: jobs.max(charged_memory(cfg, memory_need)) }
        })
    }

    /// Why a costed request cannot start now for the budget: `compile-budget` when its minimum charge does not
    /// fit the free units, `host-memory` when it fits and only the live memory guard holds it. `None` when it fits,
    /// and for an uncosted request or one without a budget.
    fn costed_block(&self, cfg: &SchedulerConfig, w: &Waiting) -> Option<&'static str> {
        let cost = w.cost?;
        if self.free_units(cfg)? < min_charge(cfg, cost, w.memory_need) {
            Some("compile-budget")
        } else if self.grant(cfg, cost, w.memory_need, 0).is_none() {
            Some("host-memory")
        } else {
            None
        }
    }

    /// Units a new costed request could take right now (budget and memory guard), or `None` without a budget.
    fn available_units(&self, cfg: &SchedulerConfig) -> Option<u32> {
        let free = self.free_units(cfg)?;
        Some(self.joined_memory_units(cfg).map_or(free, |memory| free.min(memory)))
    }

    /// The live memory guard's whole units for a root that would join running costed work: `None` when nothing is
    /// running (the first costed root is never limited by memory), or when the guard is off or the probe cannot tell.
    fn joined_memory_units(&self, cfg: &SchedulerConfig) -> Option<u32> {
        if self.used() > 0 {
            memory_units(cfg)
        } else {
            None
        }
    }

    /// Holders counted against a lane's cap. An unmetered holder takes no lane slot.
    fn lane_count(&self, lane: Lane) -> u32 {
        self.active.iter().filter(|a| a.lane == lane && !a.unmetered).count() as u32
    }

    /// Whether `extra` more holders fit under a lane's cap beside the running ones.
    fn lane_room_for(&self, cfg: &SchedulerConfig, lane: Lane, extra: u32) -> bool {
        self.lane_count(lane) + extra <= limit(cfg, lane)
    }

    /// Whether a lane cap applies to `w`: uncosted roots (the cheap pool) and costed Build roots. A costed root
    /// in another lane is governed by the budget alone, and an unmetered root by neither.
    fn lane_limited(cfg: &SchedulerConfig, w: &Waiting) -> bool {
        !w.unmetered && (!budgeted(cfg, w.cost) || w.lane == Lane::Build)
    }

    /// Whether `w`'s lane cap is already reached by the running holders.
    fn lane_full(&self, cfg: &SchedulerConfig, w: &Waiting) -> bool {
        Self::lane_limited(cfg, w) && !self.lane_room_for(cfg, w.lane, 1)
    }

    fn workspace_of(&self, key: Option<&str>) -> Option<Workspace> {
        key.map(|k| self.workspaces.get(k).copied().unwrap_or_default())
    }

    /// Whether the quiet gate holds `w` back: a gate is set and `w` does not name its lease. A held ticket stays
    /// queued; it never takes part in a starvation reservation or in a toolchain write's hold on the queue, because
    /// it cannot start and the lease holder's own work must not wait for it.
    fn quiet_held(&self, w: &Waiting) -> bool {
        self.quiet.as_deref().is_some_and(|gate| w.quiet_lease.as_deref() != Some(gate)) && !(self.quiet_draining && is_tiered(w.priority))
    }

    /// Workspace classes serialize Cargo work in arrival order, independently of priority.
    /// Tickets held by the quiet gate must not block its holder.
    fn workspace_predecessor(&self, w: &Waiting) -> bool {
        self.queue.iter().any(|q| (q.order, q.seq) < (w.order, w.seq) && !self.quiet_held(q) && w.exclusive.iter().any(|class| class.starts_with("workspace:") && q.exclusive.contains(class)))
    }

    /// Node `#canRun`: whether this candidate may start now, ignoring reservations.
    fn can_run(&self, cfg: &SchedulerConfig, w: &Waiting) -> bool {
        if self.quiet_held(w) {
            return false;
        }
        if w.lane == Lane::ToolchainWrite {
            return self.active.is_empty();
        }
        if self.toolchain_active || self.queue.iter().any(|q| q.lane == Lane::ToolchainWrite && !self.quiet_held(q)) {
            return false;
        }
        // The lane cap bounds uncosted roots and costed Build roots; the budget bounds every costed root. An
        // unmetered root is governed by neither: only the workspace, exclusive classes and the toolchain writer hold it back.
        if self.lane_full(cfg, w) || self.costed_block(cfg, w).is_some() {
            return false;
        }
        // The cheap pool takes no budget units, so the live memory guard is its only resource check (audit F02): joining running work, its
        // memory must fit what the host can back now. The first root to run is never held by memory, as for a costed root.
        if self.cheap_memory_blocked(cfg, w) {
            return false;
        }
        if self.exclusive_holder(w).is_some() {
            return false;
        }
        match self.workspace_of(w.workspace_key.as_deref()) {
            Some(ws) => !workspace_blocks(ws, w.access, w.changes_lockfile),
            None => true,
        }
    }

    /// The running holder of an exclusive class `w` declares, with that class, when there is one.
    fn exclusive_holder<'a>(&'a self, w: &'a Waiting) -> Option<(&'a Active, &'a str)> {
        w.exclusive.iter().find_map(|class| self.active.iter().find(|a| a.id != w.id && a.exclusive.contains(class)).map(|a| (a, class.as_str())))
    }

    /// The cheap pool takes no budget units, so the live memory guard is its only resource check (audit F02): an uncosted Analysis-lane root
    /// whose memory the host cannot back now waits while other work (anything but control requests) runs. The first such root is never held,
    /// as for a costed root. The live reading changes without a scheduler event, so the periodic heartbeat drains the queue again
    /// ([`Scheduler::reemit_queued_heartbeats`]).
    fn cheap_memory_blocked(&self, cfg: &SchedulerConfig, w: &Waiting) -> bool {
        w.cost.is_none() && w.lane == Lane::Analysis && !w.unmetered && self.active.iter().any(|a| a.lane != Lane::Control) && memory_units(cfg).is_some_and(|units| memory_short(units, w.memory_need))
    }

    /// Whether `r` fits the compile budget right now and only the live memory guard keeps it from starting.
    fn memory_blocked(&self, cfg: &SchedulerConfig, r: &Waiting) -> bool {
        self.costed_block(cfg, r) == Some("host-memory")
    }

    /// Section 13.1.4: whether admitting `w` would consume a resource the reserved ticket `r` needs.
    /// Budget units, uncosted lane slots, and workspace exclusion are reserved. The memory guard is a live host probe:
    /// when it alone blocks `r`, every other costed root is held (see `memory_blocked`).
    /// The reservation holds `r`'s `min` units: `w` conflicts unless it fits beside them even at its own `min`.
    fn conflicts(&self, cfg: &SchedulerConfig, w: &Waiting, r: &Waiting) -> bool {
        if let (Some(wc), Some(rc), Some(budget)) = (w.cost, r.cost, cfg.compile_budget) {
            // Units held by the roots that hold `r` out through its own workspace or an exclusive class come back the moment `r` can
            // start, so the reservation counts only what would still be short then (GB-120).
            let returning = self.units_returning_to(r);
            if self.used().saturating_sub(returning) + u64::from(min_charge(cfg, wc, w.memory_need)) + u64::from(min_charge(cfg, rc, r.memory_need)) > u64::from(budget) {
                return true;
            }
            // The memory guard is a live probe and cannot be reserved in units. A starved ticket that fits the
            // budget but not host memory would otherwise wait for ever while smaller costed roots keep the host
            // busy. Hold every other costed root until it starts: the first costed root is never limited by
            // memory, so it is admitted as soon as the running ones finish. A ticket its own workspace or exclusive
            // class holds out cannot start whatever memory frees, so holding others for it buys nothing (GB-120).
            if returning == 0 && !self.held_out_by_holder(r) && self.memory_blocked(cfg, r) {
                return true;
            }
        }
        if w.lane == r.lane && Self::lane_limited(cfg, w) && Self::lane_limited(cfg, r) && !self.lane_room_for(cfg, w.lane, 2) && !self.lane_slot_returns_to(r) {
            return true;
        }
        // Two queued requests naming the same exclusive class cannot both start: the earlier-ranked one goes first.
        if w.exclusive.iter().any(|class| r.exclusive.contains(class)) {
            return true;
        }
        if w.workspace_key.is_some() && w.workspace_key == r.workspace_key {
            // A reserved writer that does not change the lockfile is never delayed by a reader, so a reader does not wait for it.
            let holds_back = match (r.access, w.access) {
                (Access::Write, Access::Write) | (Access::Read, Access::Write) => true,
                (Access::Write, Access::Read) => r.changes_lockfile,
                _ => false,
            };
            return holds_back && !self.reader_costs_nothing(cfg, w, r);
        }
        false
    }

    /// Whether a running root holds `r` out through `r`'s own workspace or an exclusive class `r` names: a hold no budget unit,
    /// memory or lane slot can lift, so a reservation of those resources for `r` buys nothing while it lasts.
    fn held_out_by_holder(&self, r: &Waiting) -> bool {
        self.exclusive_holder(r).is_some() || self.workspace_of(r.workspace_key.as_deref()).is_some_and(|ws| workspace_blocks(ws, r.access, r.changes_lockfile))
    }

    /// Budget units held by the running roots that hold `r` out (see [`Self::held_out_by_holder`]): they free the moment `r` can start.
    /// Dell, 2026-12-04: playright root 479d7bbd (5 units) queued 132 s, blockers [], held for rightkit root e41d10d0 (7 units), itself
    /// held out of its workspace for 59 min by a9e05ba0, whose 10 units were the very units the reservation waited for.
    fn units_returning_to(&self, r: &Waiting) -> u64 {
        let workspace_held = self.workspace_of(r.workspace_key.as_deref()).is_some_and(|ws| workspace_blocks(ws, r.access, r.changes_lockfile));
        self.active
            .iter()
            .filter(|a| a.id != r.id)
            .filter(|a| {
                r.exclusive.iter().any(|class| a.exclusive.contains(class))
                    || (workspace_held && a.workspace_key.is_some() && a.workspace_key == r.workspace_key && matches!(a.access, Access::Read | Access::Write))
            })
            .map(|a| u64::from(a.held))
            .sum()
    }

    /// Whether the lane slot the reserved ticket `r` needs comes back to it with no hold: `r` waits on its own workspace, and a
    /// holder in that workspace runs in `r`'s lane under its cap, so the exit that frees the workspace frees a slot of the lane
    /// at the same moment. Holding another workspace's root out of the lane's remaining slot then buys `r` nothing: on the
    /// Dell (Pulse 92f50eba, 2026-11-05) eight workspaces of one repository ran 83 of 83 roots one at a time behind it.
    fn lane_slot_returns_to(&self, r: &Waiting) -> bool {
        let Some(key) = r.workspace_key.as_deref() else { return false };
        let blocked_by_workspace = self.workspace_of(Some(key)).is_some_and(|ws| workspace_blocks(ws, r.access, r.changes_lockfile));
        blocked_by_workspace && self.active.iter().any(|a| a.workspace_key.as_deref() == Some(key) && a.lane == r.lane && !a.unmetered && matches!(a.access, Access::Read | Access::Write))
    }

    /// Bounded exception to the reader hold of section 13.1.4. Readers must not prolong a writer's wait, so an
    /// uncosted reader in the reserved writer's workspace is normally held. Holding it buys nothing while the
    /// writer is blocked by capacity the reader does not use. All of these must hold:
    /// - `w` is uncosted, reads (or observes) the workspace, and runs in the Analysis or Control lane with a free slot;
    /// - `r` is a writer in the same workspace, and that workspace's exclusion is not what blocks it right now
    ///   (no reader or writer is active in it);
    /// - `r` cannot start now for the compile budget or memory guard (if costed), or a full lane of its own
    ///   (if uncosted and in a lane other than `w`'s).
    ///
    /// The exception ends the moment that capacity frees: `r` is then blocked by the workspace alone, or by
    /// nothing, and later readers are held again. A writer blocked by the workspace exclusion never qualifies,
    /// so only a reader already running can still delay it.
    fn reader_costs_nothing(&self, cfg: &SchedulerConfig, w: &Waiting, r: &Waiting) -> bool {
        if w.cost.is_some()
            || !matches!(w.access, Access::Read | Access::Observe)
            || r.access != Access::Write
            || !matches!(w.lane, Lane::Analysis | Lane::Control)
            || !self.lane_room_for(cfg, w.lane, 1)
        {
            return false;
        }
        let workspace_blocks_writer = self.workspace_of(r.workspace_key.as_deref()).is_some_and(|ws| workspace_blocks(ws, r.access, r.changes_lockfile));
        if workspace_blocks_writer {
            return false;
        }
        match (r.cost, cfg.compile_budget) {
            (Some(_), Some(_)) => self.costed_block(cfg, r).is_some() || (r.lane != w.lane && self.lane_full(cfg, r)),
            _ => r.lane != w.lane && self.lane_full(cfg, r),
        }
    }

    /// Units a candidate must leave free for ticket `r`: its `min`, when both are costed under a budget.
    fn reserve_for(cfg: &SchedulerConfig, w: &Waiting, r: &Waiting) -> u32 {
        match (w.cost, r.cost) {
            (Some(_), Some(rc)) if cfg.compile_budget.is_some() => min_charge(cfg, rc, r.memory_need),
            _ => 0,
        }
    }

    /// Admission for `try_acquire`: never queues, decides immediately.
    ///
    /// Besides the reservation check, a candidate must not take what an already-queued ticket that outranks it
    /// would need. A queued ticket outranks a fresh candidate when its score is at least the candidate's priority
    /// rank: the candidate has no age and arrived last, so ties go to the queued ticket. Such a queued ticket may
    /// not have been drained yet (the drain is deferred), so its claim is checked here rather than assumed.
    ///
    /// Returns the units to hold back from the candidate's grant for those tickets (the largest `min` among them),
    /// or `None` when it may not start.
    fn admits_now(&self, cfg: &SchedulerConfig, w: &Waiting, now: u64) -> Option<u32> {
        if self.workspace_predecessor(w) || !self.can_run(cfg, w) {
            return None;
        }
        let reserved = self.reserved_ticket(cfg, now).map(|idx| &self.queue[idx]);
        if let Some(r) = reserved.filter(|r| self.conflicts(cfg, w, r)) {
            // Section 13.1.4 hold, recorded as `drain` records it, so the wait is attributable (GB-120: it was `blockers []`).
            hold_for(w, &r.id, RESERVATION_HOLD);
            return None;
        }
        let candidate_rank = rank(cfg, w.priority, now.saturating_sub(w.queued_at));
        let outranks_candidate = |q: &&Waiting| {
            let score = rank(cfg, q.priority, now.saturating_sub(q.queued_at));
            q.seq != w.seq && (score > candidate_rank || (score == candidate_rank && (q.order, q.seq) < (w.order, w.seq)))
        };
        let outranking: Vec<&Waiting> = self.queue.iter().filter(outranks_candidate).filter(|q| !self.quiet_held(q) && !self.workspace_predecessor(q)).collect();
        if let Some(q) = outranking.iter().find(|q| w.lane == Lane::ToolchainWrite || q.lane == Lane::ToolchainWrite || self.conflicts(cfg, w, q)) {
            hold_for(w, &q.id, QUEUE_ORDER_HOLD);
            return None;
        }
        Some(outranking.into_iter().chain(reserved).map(|q| Self::reserve_for(cfg, w, q)).max().unwrap_or(0))
    }

    /// Queue order: tier (raised once a ticket has waited past the aging thresholds) plus age boost (one point per
    /// full 30 s), then arrival.
    fn ranked(&self, cfg: &SchedulerConfig, now: u64) -> Vec<usize> {
        let score = |w: &Waiting| rank(cfg, w.priority, now.saturating_sub(w.queued_at));
        let mut order: Vec<usize> = (0..self.queue.len()).collect();
        order.sort_by(|&a, &b| {
            let (x, y) = (&self.queue[a], &self.queue[b]);
            score(y).cmp(&score(x)).then((x.order, x.seq).cmp(&(y.order, y.seq)))
        });
        order
    }

    /// The ticket holding the starvation reservation: the oldest blocked ticket past the reservation threshold,
    /// whatever its tier. Normal admission stays in rank order; the reservation does not, so a higher tier cannot
    /// starve a lower one for ever.
    fn reserved_ticket(&self, cfg: &SchedulerConfig, now: u64) -> Option<usize> {
        (0..self.queue.len())
            .filter(|&idx| {
                let q = &self.queue[idx];
                !self.quiet_held(q) && !self.workspace_predecessor(q) && starved(cfg, q, now) && !self.can_run(cfg, q)
            })
            .min_by_key(|&idx| (self.queue[idx].queued_at, self.queue[idx].seq))
    }

    /// Node `#noteBlockers`: records active holders that block `w`, keeping the first reason per holder.
    fn note_into(&self, cfg: &SchedulerConfig, w: &Waiting, out: &mut Vec<Blocker>) {
        if self.quiet_held(w) {
            if let Some(lease) = &self.quiet {
                if !out.iter().any(|b| b.id == *lease) {
                    out.push(Blocker { id: lease.clone(), reason: QUIET_HOLD.into() });
                }
            }
        }
        let mut note = |other: &Active, reason: String| {
            if other.id != w.id && !out.iter().any(|b| b.id == other.id) {
                out.push(Blocker { id: other.id.clone(), reason });
            }
        };
        if w.lane == Lane::ToolchainWrite {
            for other in &self.active {
                note(other, "toolchain-exclusive".into());
            }
            return;
        }
        if self.toolchain_active {
            for other in self.active.iter().filter(|a| a.lane == Lane::ToolchainWrite) {
                note(other, "toolchain-write-active".into());
            }
        }
        if self.lane_full(cfg, w) {
            for other in self.active.iter().filter(|a| a.lane == w.lane && !a.unmetered) {
                note(other, format!("lane-cap:{}", w.lane.wire()));
            }
        }
        for class in &w.exclusive {
            for other in self.active.iter().filter(|a| a.exclusive.contains(class)) {
                note(other, format!("exclusive:{class}"));
            }
        }
        let workspace_blocked = self.workspace_of(w.workspace_key.as_deref()).is_some_and(|ws| workspace_blocks(ws, w.access, w.changes_lockfile));
        if workspace_blocked {
            // A holder blocks through its writer access, or through its reader access when `w` waits for readers.
            let waits_for_readers = w.access == Access::Write && w.changes_lockfile;
            for other in self.active.iter().filter(|a| a.workspace_key == w.workspace_key && (a.access == Access::Write || (a.access == Access::Read && waits_for_readers))) {
                note(other, "workspace-exclusion".into());
            }
        }
        if let Some(reason) = self.costed_block(cfg, w) {
            for other in self.active.iter().filter(|a| a.cost.is_some()) {
                note(other, reason.into());
            }
        }
        // A cheap root held by memory names what is running, so its wait is visible (BLOCKED_BY) like a costed root's.
        if self.cheap_memory_blocked(cfg, w) {
            for other in self.active.iter().filter(|a| a.lane != Lane::Control) {
                note(other, "host-memory".into());
            }
        }
    }

    fn reindex(&self, cfg: &SchedulerConfig, now: u64) {
        for (index, waiting) in self.queue.iter().enumerate() {
            self.note_into(cfg, waiting, &mut lock(&waiting.blockers));
            emit(&waiting.on_heartbeat, HeartbeatState::Queued, waiting.lane, index + 1, now, &waiting.blockers);
        }
    }

    fn take_queued(&mut self, seq: u64) -> Option<Waiting> {
        let index = self.queue.iter().position(|w| w.seq == seq)?;
        Some(self.queue.remove(index))
    }

    /// Node `queueMicrotask(() => this.#drain())`. Admission is deferred so every ticket enqueued in one
    /// synchronous burst is ranked together. A single drain is coalesced onto the tokio runtime. With no runtime
    /// in scope the drain runs at once, since nothing else could run it.
    fn schedule_drain(&mut self, shared: &Arc<Shared>, orphans: &mut Vec<Permit>) {
        // A drain whose task was dropped unrun while this lock was held left its flag set: it never ran.
        if shared.drain_abandoned.swap(false, Ordering::SeqCst) {
            self.drain_scheduled = false;
        }
        match Handle::try_current() {
            Ok(handle) => {
                if !self.drain_scheduled {
                    self.drain_scheduled = true;
                    let task = ScheduledDrain { shared: Arc::clone(shared), ran: false };
                    drop(handle.spawn(async move { run_scheduled_drain(task) }));
                }
            }
            Err(_) => {
                self.drain_scheduled = false;
                self.drain(shared, orphans);
            }
        }
    }

    /// Admits a candidate: records it as active and hands its permit to the waiter. A costed root is granted
    /// `min(preferred, available)` job units, leaving `reserve` free for a reserved ticket, and is charged the
    /// larger of that grant and its measured memory need.
    fn start(&mut self, shared: &Arc<Shared>, waiting: Waiting, reserve: u32, now: u64, orphans: &mut Vec<Permit>) {
        let Waiting { seq, id, lane, access, workspace_key, cost, memory_need, exclusive, unmetered, quiet_lease, on_heartbeat, delivery, .. } = waiting;
        // The memory probe is live: should it have moved since the admission check, the root still gets its `min`.
        let granted = cost.map(|range| self.grant(&shared.cfg, range, memory_need, reserve).unwrap_or(Grant { jobs: range.min, held: min_charge(&shared.cfg, range, memory_need) }));
        if let Some(key) = workspace_key.as_ref().filter(|_| matches!(access, Access::Read | Access::Write)) {
            let ws = self.workspaces.entry(key.clone()).or_default();
            if access == Access::Read {
                ws.readers += 1;
            } else {
                ws.writer = true;
            }
        }
        if lane == Lane::ToolchainWrite {
            self.toolchain_active = true;
        }
        emit(&on_heartbeat, HeartbeatState::Active, lane, 0, now, &Arc::new(Mutex::new(Vec::new())));
        // The permit records the lease only while it is the gate's: a request naming a lease that is gone is ordinary.
        let under_quiet = self.quiet.is_some() && self.quiet == quiet_lease;
        let permit_lease = quiet_lease.clone().filter(|_| under_quiet);
        self.active.push(Active { seq, id, lane, access, workspace_key, cost: granted.map(|g| g.jobs), held: granted.map_or(0, |g| g.held), lent: 0, exclusive, unmetered, quiet_lease });
        if let Err(Ok(undelivered)) = delivery.send(Ok(Permit { shared: Arc::clone(shared), seq, granted: granted.map(|g| g.jobs), quiet_lease: permit_lease })) {
            orphans.push(undelivered);
        }
    }

    /// Node `#drain` with the section 13.1.4 reservation. Ranked candidates run in order. The oldest blocked ticket
    /// that has waited past the reservation threshold, whatever its tier, becomes the reservation. Every other
    /// candidate that would consume the reserved resources is held back. Reservations are recomputed on every pass,
    /// so a started or cancelled reserved ticket releases its hold immediately.
    fn drain(&mut self, shared: &Arc<Shared>, orphans: &mut Vec<Permit>) {
        let now = shared.clock.now_ms();
        loop {
            let reserved = self.reserved_ticket(&shared.cfg, now);
            let mut pick = None;
            for idx in self.ranked(&shared.cfg, now) {
                let candidate = &self.queue[idx];
                if candidate.manual_start {
                    continue;
                }
                // A ticket the quiet gate holds cannot start, so it neither reserves resources nor is held for another.
                if self.quiet_held(candidate) {
                    continue;
                }
                if self.workspace_predecessor(candidate) {
                    continue;
                }
                // The reserved ticket cannot start by definition.
                if reserved == Some(idx) {
                    continue;
                }
                let mut reserve = 0;
                if let Some(r) = reserved {
                    let r = &self.queue[r];
                    if self.conflicts(&shared.cfg, candidate, r) {
                        // Section 13.1.4 hold: record the reserved ticket so a wait it caused is attributable.
                        let mut held_by = lock(&candidate.blockers);
                        if !held_by.iter().any(|b| b.id == r.id) {
                            held_by.push(Blocker { id: r.id.clone(), reason: RESERVATION_HOLD.into() });
                        }
                        continue;
                    }
                    reserve = Self::reserve_for(&shared.cfg, candidate, r);
                }
                if self.can_run(&shared.cfg, candidate) {
                    pick = Some((idx, reserve));
                    break;
                }
            }
            let Some((idx, reserve)) = pick else { break };
            let waiting = self.queue.remove(idx);
            self.start(shared, waiting, reserve, now, orphans);
        }
        self.reindex(&shared.cfg, now);
    }

    /// Units in use past the budget with every lent unit counted again.
    fn over_budget(&self, cfg: &SchedulerConfig) -> u64 {
        cfg.compile_budget.map_or(0, |budget| self.used().saturating_sub(u64::from(budget)))
    }

    fn release(&mut self, shared: &Arc<Shared>, seq: u64, orphans: &mut Vec<Permit>) {
        let Some(index) = self.active.iter().position(|a| a.seq == seq) else {
            return;
        };
        let done = self.active.remove(index);
        if let Some(key) = done.workspace_key.as_ref().filter(|_| matches!(done.access, Access::Read | Access::Write)) {
            let idle = match self.workspaces.get_mut(key) {
                Some(ws) => {
                    if done.access == Access::Read {
                        ws.readers = ws.readers.saturating_sub(1);
                    } else {
                        ws.writer = false;
                    }
                    ws.readers == 0 && !ws.writer
                }
                None => false,
            };
            if idle {
                self.workspaces.remove(key);
            }
        }
        if done.lane == Lane::ToolchainWrite {
            self.toolchain_active = false;
        }
        self.schedule_drain(shared, orphans);
    }
}

/// Owns a queued drain task. If the runtime drops the task before it runs (runtime shutdown), `Drop` clears the
/// pending flag so a later enqueue on another runtime schedules a new drain instead of stalling.
struct ScheduledDrain {
    shared: Arc<Shared>,
    ran: bool,
}

impl Drop for ScheduledDrain {
    fn drop(&mut self) {
        if self.ran {
            return;
        }
        // An unrun drain is dropped only when its runtime is shutting down. Tokio then drops the task inside
        // `Handle::spawn` itself, so this can run on the thread that holds the core lock in `schedule_drain`:
        // blocking here would wait on ourselves forever (a hung runtime drop). Never block; if the lock is held,
        // the holder clears the flag on its next pass instead.
        match self.shared.core.try_lock() {
            Ok(mut core) => core.drain_scheduled = false,
            Err(std::sync::TryLockError::Poisoned(poisoned)) => poisoned.into_inner().drain_scheduled = false,
            Err(std::sync::TryLockError::WouldBlock) => self.shared.drain_abandoned.store(true, Ordering::SeqCst),
        }
    }
}

/// Body of the coalesced drain task.
fn run_scheduled_drain(mut task: ScheduledDrain) {
    locked(&task.shared, |core, orphans| {
        core.drain_scheduled = false;
        core.drain(&task.shared, orphans);
    });
    task.ran = true;
}

fn validate_config(mut cfg: SchedulerConfig) -> Result<SchedulerConfig, SchedulerError> {
    let limits = [
        ("controlConcurrency", cfg.control_concurrency),
        ("analysisConcurrency", cfg.analysis_concurrency),
        ("workspaceWriteConcurrency", cfg.workspace_write_concurrency),
        ("buildConcurrency", cfg.build_concurrency),
    ];
    for (name, value) in limits {
        if value == 0 {
            return Err(invalid(format!("{name} must be a positive integer")));
        }
    }
    if cfg.compile_budget == Some(0) {
        return Err(invalid("compileBudget must be a positive integer or null"));
    }
    // Node ignores a non-positive unit size and runs without the memory guard.
    if cfg.cost_unit_bytes == Some(0) {
        cfg.cost_unit_bytes = None;
    }
    // A zero threshold would rank every ticket as First work from its arrival and end the tiers.
    if cfg.aging_past_second_ms == Some(0) || cfg.aging_past_first_ms == Some(0) {
        return Err(invalid("agingPastSecondMs and agingPastFirstMs must be positive integers or null"));
    }
    if let (Some(second), Some(first)) = (cfg.aging_past_second_ms, cfg.aging_past_first_ms) {
        if first < second {
            return Err(invalid("agingPastFirstMs must not be below agingPastSecondMs"));
        }
    }
    Ok(cfg)
}

fn validate_request(cfg: &SchedulerConfig, request: &Request) -> Result<(), SchedulerError> {
    if request.id.is_empty() {
        return Err(invalid("id, capability and priority are required"));
    }
    if request.unmetered && request.compile_cost.is_some() {
        return Err(invalid("an unmetered request carries no compile cost"));
    }
    if let Some(cost) = request.compile_cost {
        if cost.min == 0 {
            return Err(invalid("compileCost must be a positive integer or null"));
        }
        if cost.preferred < cost.min {
            return Err(invalid("compileCost preferred must not be below its minimum"));
        }
        let Some(budget) = cfg.compile_budget else {
            return Err(invalid("compileCost requires a configured compileBudget"));
        };
        // Node queues an over-budget root forever. Rejecting it keeps a reservation from waiting on an impossible fit.
        // Only the minimum must fit: a preferred size above the budget is clamped when the request is queued.
        if cost.min > budget {
            return Err(invalid("compileCost exceeds compileBudget"));
        }
    }
    Ok(())
}

fn waiting(cfg: &SchedulerConfig, seq: u64, request: Request, queued_at: u64, blockers: BlockerList, delivery: oneshot::Sender<Delivery>) -> Waiting {
    Waiting {
        seq,
        order: request.admission_order.unwrap_or(seq),
        manual_start: request.manual_start,
        start_resource_group: request.start_resource_group,
        externally_ready: true,
        id: request.id,
        lane: request.capability.lane,
        access: request.capability.workspace_access,
        workspace_key: request.workspace_key,
        priority: request.priority,
        cost: request.compile_cost.map(|range| CostRange { min: range.min, preferred: cfg.compile_budget.map_or(range.preferred, |budget| range.preferred.min(budget)) }),
        memory_need: request.observed_peak_bytes.and_then(|bytes| memory_need_units(cfg, bytes)),
        exclusive: request.exclusive,
        unmetered: request.unmetered,
        changes_lockfile: request.changes_lockfile,
        quiet_lease: request.quiet_lease,
        queued_at,
        blockers,
        on_heartbeat: request.on_heartbeat,
        delivery,
    }
}

/// Memory a root with an observed peak asks of the live guard: the peak plus 25% headroom, rounded up to whole
/// budget units, at least one. `None` when the guard has no unit size.
pub fn memory_need_units(cfg: &SchedulerConfig, observed_peak_bytes: u64) -> Option<u32> {
    let unit = cfg.cost_unit_bytes?.max(1);
    let with_headroom = u128::from(observed_peak_bytes) * 5 / 4;
    let units = with_headroom.div_ceil(u128::from(unit)).max(1);
    Some(u32::try_from(units).unwrap_or(u32::MAX))
}

/// Lane scheduler with compile-budget admission. Cheap to clone; clones share state.
#[derive(Clone)]
pub struct Scheduler {
    shared: Arc<Shared>,
}

impl Scheduler {
    /// Uses the system clock.
    pub fn new(config: SchedulerConfig) -> Result<Self, SchedulerError> {
        Self::with_clock(config, Arc::new(SystemClock))
    }

    pub fn with_clock(config: SchedulerConfig, clock: Arc<dyn Clock>) -> Result<Self, SchedulerError> {
        let cfg = validate_config(config)?;
        Ok(Self { shared: Arc::new(Shared { cfg, clock, core: Mutex::new(Core::default()), drain_abandoned: AtomicBool::new(false) }) })
    }

    /// Budget units a new costed root could be granted right now: the unused budget, further limited by the live
    /// memory guard when other costed roots are running. `None` without a configured compile budget. Admission
    /// itself decides on the same figures, so this is a point-in-time diagnostic, not a reservation.
    pub fn available_units(&self) -> Option<u32> {
        lock(&self.shared.core).available_units(&self.shared.cfg)
    }

    /// Raises the quiet gate for `lease`, or lifts it with `None`. While it is up only a request that names the lease
    /// starts; every other request, queued before or after, stays queued (never refused), blocked by `quiet-lease`.
    /// Admitted holders are untouched and finish. Lifting it starts what was held, in queue order.
    /// A gate raised here is draining: `First` and `Second` roots still start (see [`Self::close_quiet_gate_if_quiet`]).
    pub fn set_quiet_gate(&self, lease: Option<&str>) {
        let shared = &self.shared;
        locked(shared, |core, orphans| {
            core.quiet = lease.map(str::to_owned);
            core.quiet_draining = lease.is_some();
            core.reindex(&shared.cfg, shared.clock.now_ms());
            core.schedule_drain(shared, orphans);
        });
    }

    /// Closes the draining gate of `lease` to `First` and `Second` roots too, when the host is quiet for it: no foreign
    /// holder runs (`owner_job` is the lease owner's own) and no `First`/`Second` root waits. Checked and closed under
    /// one lock, so no tiered root can start between the look and the close (rustright#133). From then on nothing starts
    /// beside the holder's measured work: tiered roots wait, counted in [`QuietCounts::priority_waiting`], for the
    /// holder to release at its next checkpoint or for the lease's TTL. Returns the counts it closed on, or `None`
    /// when the host is not quiet yet or `lease` does not hold a draining gate.
    pub fn close_quiet_gate_if_quiet(&self, lease: &str, owner_job: Option<&str>) -> Option<QuietCounts> {
        let shared = &self.shared;
        locked(shared, |core, orphans| {
            if core.quiet.as_deref() != Some(lease) || !core.quiet_draining {
                return None;
            }
            let counts = quiet_counts_in(core, lease, owner_job);
            if counts.in_flight_others > 0 || counts.priority_waiting > 0 {
                return None;
            }
            core.quiet_draining = false;
            core.reindex(&shared.cfg, shared.clock.now_ms());
            core.schedule_drain(shared, orphans);
            Some(counts)
        })
    }

    /// The lease holding the quiet gate, if any.
    pub fn quiet_gate(&self) -> Option<String> {
        lock(&self.shared.core).quiet.clone()
    }

    /// What `lease` waits for and holds back: admitted holders and queued tickets that do not run under it.
    /// `owner_job` is a holder that is the lease owner's own job and is never counted as foreign.
    pub fn quiet_counts(&self, lease: &str, owner_job: Option<&str>) -> QuietCounts {
        quiet_counts_in(&lock(&self.shared.core), lease, owner_job)
    }

    /// Changes the priority of a queued ticket (an owner's promotion, #103) and re-ranks the queue. False when no
    /// ticket with that id is waiting (it already started, or never queued).
    pub fn set_priority(&self, id: &str, priority: Priority) -> bool {
        let shared = &self.shared;
        locked(shared, |core, orphans| {
            let Some(waiting) = core.queue.iter_mut().find(|w| w.id == id) else { return false };
            waiting.priority = priority;
            core.schedule_drain(shared, orphans);
            true
        })
    }

    /// The queue in arrival order with each ticket's blockers: what `LIST` reports for a waiting job.
    pub fn queue_view(&self) -> Vec<QueuedView> {
        let core = lock(&self.shared.core);
        core.queue.iter().enumerate().map(|(index, w)| QueuedView { id: w.id.clone(), lane: w.lane, position: index + 1, blockers: lock(&w.blockers).clone() }).collect()
    }

    /// The active holders that hold the queued ticket `id` back right now, recomputed against the current
    /// holders (a ticket's own blocker list is cumulative: every holder that ever blocked it while it waited).
    /// `None` when no ticket with that id is queued. Reservation holds are not included.
    pub fn blockers_now(&self, id: &str) -> Option<Vec<Blocker>> {
        let core = lock(&self.shared.core);
        let waiting = core.queue.iter().find(|w| w.id == id)?;
        let mut out = Vec::new();
        core.note_into(&self.shared.cfg, waiting, &mut out);
        Some(out)
    }

    /// Emits every queued ticket's heartbeat again, with its current position and blockers. A queued ticket otherwise hears
    /// only of queue changes, so a wait nothing interrupts would never be reported; the service calls this on a timer
    /// (BR26 `BLOCKED_BY`).
    pub fn reemit_queued_heartbeats(&self) {
        // The live memory guard changes without any scheduler event (memory frees while a build runs), so a root it held is judged again here,
        // on the periodic tick, instead of waiting for the next enqueue or release (audit F02). Draining is what every event does; `drain` reindexes.
        locked(&self.shared, |core, orphans| core.drain(&self.shared, orphans));
    }

    pub fn snapshot(&self) -> Snapshot {
        let core = lock(&self.shared.core);
        Snapshot {
            compile_budget: self.shared.cfg.compile_budget,
            used_units: core.used(),
            lent_units: core.lent(),
            over_budget_units: core.over_budget(&self.shared.cfg),
            active: core.active.iter().map(|a| Slot { id: a.id.clone(), lane: a.lane, workspace_key: a.workspace_key.clone() }).collect(),
            queued: core.queue.iter().map(|w| Slot { id: w.id.clone(), lane: w.lane, workspace_key: w.workspace_key.clone() }).collect(),
        }
    }

    /// Queues a request. Admission is deferred to a coalesced drain on the tokio runtime (immediate with no
    /// runtime in scope), so tickets enqueued in one synchronous burst are ranked together. Dropping the returned
    /// ticket before its permit is taken removes it from the queue.
    pub fn enqueue(&self, request: Request) -> Result<Ticket, SchedulerError> {
        let shared = &self.shared;
        validate_request(&shared.cfg, &request)?;
        let id = request.id.clone();
        let blockers: BlockerList = Arc::new(Mutex::new(Vec::new()));
        let (delivery, receiver) = oneshot::channel();
        let seq = locked(shared, |core, orphans| {
            if core.is_known(&id) {
                return Err(invalid("scheduler id must be unique"));
            }
            core.next_seq += 1;
            let seq = core.next_seq;
            let now = shared.clock.now_ms();
            core.queue.push(waiting(&shared.cfg, seq, request, now, Arc::clone(&blockers), delivery));
            // Node `#noteBlockers` and `#emitHeartbeat` for the new ticket run synchronously; only admission is deferred.
            let index = core.queue.len() - 1;
            core.note_into(&shared.cfg, &core.queue[index], &mut lock(&blockers));
            let entry = &core.queue[index];
            emit(&entry.on_heartbeat, HeartbeatState::Queued, entry.lane, index + 1, now, &entry.blockers);
            core.schedule_drain(shared, orphans);
            Ok(seq)
        })?;
        Ok(Ticket { seq, id, shared: Arc::clone(shared), blockers: Arc::clone(&blockers), delivery: Some(receiver) })
    }

    /// Admits a request only if it can start now. Never queues; fails with [`SchedulerError::Unavailable`].
    pub fn try_acquire(&self, request: Request) -> Result<Ticket, SchedulerError> {
        let shared = &self.shared;
        validate_request(&shared.cfg, &request)?;
        let id = request.id.clone();
        let blockers: BlockerList = Arc::new(Mutex::new(Vec::new()));
        let (delivery, receiver) = oneshot::channel();
        let seq = locked(shared, |core, orphans| {
            if core.is_known(&id) {
                return Err(invalid("scheduler id must be unique"));
            }
            core.next_seq += 1;
            let seq = core.next_seq;
            let now = shared.clock.now_ms();
            let candidate = waiting(&shared.cfg, seq, request, now, Arc::clone(&blockers), delivery);
            let Some(reserve) = core.admits_now(&shared.cfg, &candidate, now) else {
                return Err(SchedulerError::Unavailable);
            };
            core.start(shared, candidate, reserve, now, orphans);
            Ok(seq)
        })?;
        Ok(Ticket { seq, id, shared: Arc::clone(shared), blockers, delivery: Some(receiver) })
    }

    /// Queues the request and waits until it is admitted. Cancelling the future removes the queued ticket.
    pub async fn acquire(&self, request: Request) -> Result<Permit, SchedulerError> {
        let mut ticket = self.enqueue(request)?;
        ticket.permit().await
    }
}

/// A queued or admitted request.
pub struct Ticket {
    seq: u64,
    id: String,
    shared: Arc<Shared>,
    blockers: BlockerList,
    delivery: Option<oneshot::Receiver<Delivery>>,
}

impl Ticket {
    /// Publish external eligibility without changing this ticket's arrival order or holding resources.
    pub fn set_start_ready(&self, ready: bool) {
        locked(&self.shared, |core, _| {
            if let Some(waiting) = core.queue.iter_mut().find(|w| w.seq == self.seq) {
                waiting.externally_ready = ready;
            }
        });
    }

    /// Commit a queued manual ticket only when scheduler eligibility & the owner's nonblocking
    /// resource acquisition both succeed. The callback must perform no I/O, blocking wait or
    /// scheduler call. A false result keeps the same queue position with zero scheduler resources.
    pub fn try_start_with<E>(&self, acquire: impl FnOnce() -> Result<bool, E>) -> Result<bool, E> {
        locked(&self.shared, |core, orphans| {
            let Some(index) = core.queue.iter().position(|w| w.seq == self.seq && w.manual_start) else { return Ok(false) };
            let now = self.shared.clock.now_ms();
            let candidate = &core.queue[index];
            if !candidate.externally_ready {
                return Ok(false);
            }
            if let Some(group) = &candidate.start_resource_group {
                if core.queue.iter().any(|q| {
                    (q.order, q.seq) < (candidate.order, candidate.seq) && q.externally_ready && q.start_resource_group.as_ref() == Some(group) && core.admits_now(&self.shared.cfg, q, now).is_some()
                }) {
                    return Ok(false);
                }
            }
            let Some(reserve) = core.admits_now(&self.shared.cfg, &core.queue[index], now) else { return Ok(false) };
            if !acquire()? {
                return Ok(false);
            }
            let waiting = core.queue.remove(index);
            core.start(&self.shared, waiting, reserve, now, orphans);
            core.reindex(&self.shared.cfg, now);
            Ok(true)
        })
    }

    pub fn id(&self) -> &str {
        &self.id
    }

    /// Every active holder that blocked this ticket while it waited, with the first reason recorded.
    pub fn blockers(&self) -> Vec<Blocker> {
        lock(&self.blockers).clone()
    }

    /// Cancels a queued ticket. Returns `false` if it is already admitted or cancelled.
    pub fn cancel(&self) -> bool {
        locked(&self.shared, |core, orphans| {
            let Some(waiting) = core.take_queued(self.seq) else {
                return false;
            };
            let _ = waiting.delivery.send(Err(SchedulerError::Cancelled));
            core.schedule_drain(&self.shared, orphans);
            true
        })
    }

    /// Waits for admission and returns the permit. Resolves with `Cancelled` if the ticket was cancelled.
    pub async fn permit(&mut self) -> Result<Permit, SchedulerError> {
        let Some(receiver) = self.delivery.take() else {
            return Err(SchedulerError::AlreadyTaken);
        };
        receiver.await.unwrap_or(Err(SchedulerError::Cancelled))
    }
}

impl Drop for Ticket {
    fn drop(&mut self) {
        locked(&self.shared, |core, orphans| {
            if core.take_queued(self.seq).is_some() {
                core.schedule_drain(&self.shared, orphans);
            }
        });
    }
}

/// RAII admission. Dropping it releases its lane, budget and workspace slots and admits waiting work.
pub struct Permit {
    shared: Arc<Shared>,
    seq: u64,
    granted: Option<u32>,
    quiet_lease: Option<String>,
}

impl Permit {
    /// The quiet lease this permit was granted under: set only when the request named the lease that held the gate
    /// at the moment of admission. `None` for every other permit.
    pub fn quiet_lease(&self) -> Option<&str> {
        self.quiet_lease.as_deref()
    }

    /// Job units this root was granted (its `--jobs`). For a fixed cost that is the cost; for a range it is
    /// `min(preferred, free)` at admission. The budget charges at least this, more when the root has a measured
    /// memory need. `None` for uncosted roots.
    pub fn granted_units(&self) -> Option<u32> {
        self.granted
    }

    /// ADR-0002: the root is blocked on a Cargo lock, so it lends all its granted units back to admission and
    /// queued roots may start in them, within `lockWaitLendMaxUnits` (Sage C1). Its lane slot, workspace claim and
    /// exclusive classes stay held, and the memory guard still counts it (C2). Returns the units lent; `None` when
    /// lending is off, the root is uncosted or already lending.
    pub fn lend_units(&self) -> Option<u32> {
        locked(&self.shared, |core, orphans| {
            if self.shared.cfg.lock_wait_lend_max_units == 0 {
                return None;
            }
            let holder = core.active.iter_mut().find(|a| a.seq == self.seq)?;
            let units = Some(holder.held).filter(|units| *units > 0 && holder.lent == 0)?;
            holder.lent = units;
            core.schedule_drain(&self.shared, orphans);
            Some(units)
        })
    }

    /// ADR-0002: the lock wait ended, so the root takes its lent units back. Unconditional: the units are the
    /// root's, and the roots admitted in them keep running. Returns the host's active over-commit right after this
    /// reclaim: units held by roots not lending, past the budget (`0` within it or without one). It is host-wide, not
    /// this root's share, so it is never summed across roots. `None` when nothing was lent. Dropping a lending permit
    /// needs no reclaim.
    pub fn reclaim_units(&self) -> Option<u64> {
        locked(&self.shared, |core, _| {
            let holder = core.active.iter_mut().find(|a| a.seq == self.seq && a.lent > 0)?;
            holder.lent = 0;
            let active = core.used() - core.lent();
            Some(self.shared.cfg.compile_budget.map_or(0, |budget| active.saturating_sub(u64::from(budget))))
        })
    }
}

impl Drop for Permit {
    fn drop(&mut self) {
        locked(&self.shared, |core, orphans| core.release(&self.shared, self.seq, orphans));
    }
}
