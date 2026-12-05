//! The quiet lease as the job service runs it (`rustright quiet acquire | release | status`). A child of `service` so it
//! reaches `Inner`. The record and its lifecycle are `rustright_state::quiet`; this module wires them to the scheduler's
//! quiet gate, the holder's liveness, the cutover fence, `health.json` and `events.ndjson`.
//!
//! A lease keeps the host quiet for timing-sensitive work (the local gate's browser, hang-watchdog and daemon tests)
//! without refusing anybody:
//!
//! 1. `QUIET_ACQUIRE` opens the lease `DRAINING` and raises the scheduler's quiet gate at once. From then on every root
//!    that does not name the lease (`RUSTRIGHT_QUIET_LEASE=<id>`) is admitted into the queue and not started; work already
//!    running finishes. The gate is a queue hold, not `pause-admission`: nothing is refused and nothing is persisted.
//! 2. When no foreign work is left in flight (the holder's own job excluded) and no `FIRST`/`SECOND` root waits, the
//!    lease is granted and the client gets its id. While draining, `FIRST`/`SECOND` roots (the tier 1 and tier 2
//!    builds) pass the gate and the grant waits for them (rustright#133); once granted they queue like any other root,
//!    counted as `priorityWaiting` so the holder releases at its next checkpoint. A client that asked to wait only so long (`waitDrainMs`) and found the host still busy gets `LEASE_TIMEOUT`, and
//!    nothing is held.
//! 3. The holder's roots run under the lease; nested jobs ride their root's permit and need none. The lease ends by
//!    release, at its TTL, when its holder is gone, or when a cutover takes the drain fence (`LEASE_CANCELLED_CUTOVER`:
//!    the fence takes precedence, and the held roots then wait at the cutover hold as any root does). Every end lifts the
//!    gate and starts what it held, in queue order.
//!
//! The lease lives in memory only: a broker restart ends it, which is the safe direction. A liveness task runs while a
//! lease is in force and wakes at least every [`QUIET_TICK`], and exactly at the TTL or the drain deadline.

use super::*;
use rustright_process::IdentityState;
use rustright_protocol::request::QuietAcquireRequest;
use rustright_state::quiet::{EndedLease, LeaseEnd, QuietLeases, QuietLoad, QuietNow, QuietOwner, QuietRefusal, Released, CODE_BUSY, CODE_CANCELLED_CUTOVER, CODE_HOLDER_GONE, CODE_TIMEOUT};

/// The liveness tick: the longest a lease in force goes without a look at its holder, its TTL, its drain and the
/// cutover fence.
const QUIET_TICK: Duration = Duration::from_millis(250);
/// How often a waiting `QUIET_ACQUIRE` looks at its lease.
const QUIET_POLL: Duration = Duration::from_millis(50);

/// The broker's quiet leases and whether a liveness task is running for them.
pub(super) struct QuietState {
    leases: Mutex<QuietLeases>,
    ticking: AtomicBool,
    /// The origin of the monotonic clock every lease deadline is enforced on: the wall clock can be set back, this
    /// cannot, so a lease never outlives its TTL. Wall time is kept for records and events only.
    origin: std::time::Instant,
    /// `QUIET_LEASE_PRIORITY_WAITING` was logged for the waiting that is going on now (set back once none waits).
    priority_waiting_logged: AtomicBool,
}

impl Default for QuietState {
    fn default() -> Self {
        Self { leases: Mutex::default(), ticking: AtomicBool::default(), origin: std::time::Instant::now(), priority_waiting_logged: AtomicBool::default() }
    }
}

/// A terminal `QUIET_LEASE` event for a request that was refused before any lease existed.
fn refusal_event(code: &str, message: &str) -> Value {
    json!({ "type": "QUIET_LEASE", "granted": false, "state": "REFUSED", "code": code, "error": message })
}

/// A terminal `QUIET_LEASE` event for a lease that ended before its client was told it was granted.
fn ended_event(ended: &EndedLease) -> Value {
    let message = match ended.end {
        LeaseEnd::DrainTimeout => "the host did not go quiet within the wait the client allowed; no lease is held",
        LeaseEnd::CancelledCutover => "a runtime cutover took the drain fence; the quiet lease was cancelled",
        LeaseEnd::HolderGone => "the lease holder is gone; the quiet lease was released",
        LeaseEnd::Expired => "the quiet lease ran past its ttl and was released",
        LeaseEnd::Released | LeaseEnd::Abandoned => "the quiet lease was released before it was granted",
    };
    json!({ "type": "QUIET_LEASE", "granted": false, "state": ended.end.wire(), "code": ended.end.code(), "error": message, "id": ended.lease.id, "lease": ended.json() })
}

impl Inner {
    fn quiet_leases(&self) -> MutexGuard<'_, QuietLeases> {
        lock(&self.quiet.leases)
    }

    /// Now, as a lease reads it: the wall clock for the records, the monotonic clock for every deadline.
    fn quiet_now(&self) -> QuietNow {
        QuietNow { wall_ms: self.now(), mono_ms: self.quiet.origin.elapsed().as_millis() as u64 }
    }

    fn quiet_refuse(emit: &Emitter, code: &str, message: &str) -> RkResult<()> {
        Self::emit_value(emit, refusal_event(code, message));
        Ok(())
    }

    /// The broker job that owns a lease, when it has one: its own work is never counted as foreign.
    fn quiet_owner_job(owner: &QuietOwner) -> Option<&str> {
        match owner {
            QuietOwner::Job(id) => Some(id.as_str()),
            QuietOwner::Client(_) => None,
        }
    }

    /// What lease `lease` waits for and holds back right now.
    fn quiet_load(&self, lease: &str, owner_job: Option<&str>) -> QuietLoad {
        let counts = self.scheduler.quiet_counts(lease, owner_job);
        QuietLoad { in_flight_others: counts.in_flight_others, queued_behind: counts.queued_behind, priority_waiting: counts.priority_waiting }
    }

    /// [`Self::quiet_load`] for lease `id`, with its owner job read from the table when it is the lease in force.
    fn quiet_load_for(&self, leases: &QuietLeases, id: &str) -> QuietLoad {
        let owner_job = leases.current().filter(|lease| lease.id == id).and_then(|lease| Self::quiet_owner_job(&lease.owner));
        self.quiet_load(id, owner_job)
    }

    /// Whether the process or job that holds a lease is still there. A client with no process named is never gone:
    /// its TTL ends the lease.
    fn quiet_holder_alive(&self, owner: &QuietOwner) -> bool {
        match owner {
            QuietOwner::Job(id) => self.job(id).is_some_and(|job| lock(&job).is_live()),
            QuietOwner::Client(Some(identity)) => rustright_process::is_same_process(identity),
            QuietOwner::Client(None) => true,
        }
    }

    /// Who keeps the lease alive, from what the client named: a live broker job, else a running process, else nobody.
    fn quiet_owner(&self, request: &QuietAcquireRequest) -> Result<QuietOwner, (&'static str, String)> {
        if let Some(job) = request.owner_job.as_deref().filter(|job| !job.is_empty()) {
            return match self.job(job) {
                Some(found) if lock(&found).is_live() => Ok(QuietOwner::Job(job.to_owned())),
                _ => Err((CODE_HOLDER_GONE, format!("the owner job {job} is not live"))),
            };
        }
        match request.holder_pid.filter(|pid| *pid != 0) {
            None => Ok(QuietOwner::Client(None)),
            Some(pid) => {
                let identity = rustright_process::process_identity(pid);
                if rustright_process::identity_state(&identity) == IdentityState::Gone {
                    return Err((CODE_HOLDER_GONE, format!("the holder process {pid} is not running")));
                }
                Ok(QuietOwner::Client(Some(identity)))
            }
        }
    }

    /// One look at the lease in force: a cutover cancels it (the drain fence takes precedence), the host draining
    /// grants it, and its drain wait, TTL and holder end it. Returns what ended, and whether a lease is still in force.
    /// The gate follows the table under the same lock, so a lease that ends never leaves its gate up for the next one.
    fn quiet_step(&self) -> (Option<EndedLease>, bool) {
        let now = self.quiet_now();
        let mut leases = self.quiet_leases();
        let Some(current) = leases.current() else { return (None, false) };
        let id = current.id.clone();
        let owner_job = Self::quiet_owner_job(&current.owner).map(str::to_owned);
        let load = self.quiet_load(&id, owner_job.as_deref());
        if self.hold_active() {
            let ended = leases.cancel_for_cutover(now, load);
            self.scheduler.set_quiet_gate(None);
            return (ended, false);
        }
        // The scheduler checks that the host is quiet and closes the gate to tiered roots in one step, so none can start
        // between the look and the grant (rustright#133); the grant records the counts it closed on.
        if leases.current().is_some_and(|lease| !lease.is_held()) {
            if let Some(counts) = self.scheduler.close_quiet_gate_if_quiet(&id, owner_job.as_deref()) {
                let quiet = QuietLoad { in_flight_others: counts.in_flight_others, queued_behind: counts.queued_behind, priority_waiting: counts.priority_waiting };
                leases.try_grant(&id, now, quiet);
            }
        }
        // Held, and tier 1 or tier 2 builds wait: the holder is asked, never forced, to release at its next
        // checkpoint (`priorityWaiting` in quiet status and LIST); the TTL still bounds the wait (rustright#133).
        let held = leases.current().is_some_and(|lease| lease.is_held());
        if held && load.priority_waiting > 0 {
            if !self.quiet.priority_waiting_logged.swap(true, Ordering::SeqCst) {
                self.log(json!({ "type": "QUIET_LEASE_PRIORITY_WAITING", "id": id, "priorityWaiting": true, "priorityWaitingCount": load.priority_waiting }));
            }
        } else {
            self.quiet.priority_waiting_logged.store(false, Ordering::SeqCst);
        }
        let ended = leases.tick(now, &|owner: &QuietOwner| self.quiet_holder_alive(owner), load);
        if ended.is_some() {
            self.scheduler.set_quiet_gate(None);
        }
        (ended, leases.current().is_some())
    }

    fn quiet_log_end(&self, ended: &EndedLease) {
        self.log(json!({ "type": "QUIET_LEASE_ENDED", "id": ended.lease.id, "end": ended.end.wire(), "code": ended.end.code(), "lease": ended.json() }));
    }

    /// Releases lease `id` and lifts its gate: an ended or unknown lease changes nothing.
    fn quiet_release_by_id(&self, id: &str) -> Released {
        let now = self.quiet_now();
        let released = {
            let mut leases = self.quiet_leases();
            let load = self.quiet_load_for(&leases, id);
            let released = leases.release(id, now, load);
            if matches!(released, Released::Ended(_)) {
                self.scheduler.set_quiet_gate(None);
            }
            released
        };
        if let Released::Ended(ended) = &released {
            self.quiet_log_end(ended);
        }
        released
    }

    /// How long the liveness task may sleep: a tick, or less when the TTL or the drain deadline falls sooner.
    fn quiet_next_wake(&self) -> Duration {
        let now = self.quiet_now();
        let leases = self.quiet_leases();
        let until = leases.current().map(|lease| lease.expires_mono_ms().unwrap_or(lease.drain_deadline_mono_ms).saturating_sub(now.mono_ms));
        let tick = QUIET_TICK.as_millis() as u64;
        Duration::from_millis(until.map_or(tick, |ms| ms.min(tick)).max(1))
    }

    /// Starts the liveness task for the lease in force, unless one runs. It ends once no lease is in force.
    fn quiet_start_ticker(self: &Arc<Self>) {
        if self.quiet.ticking.swap(true, Ordering::SeqCst) {
            return;
        }
        let this = self.clone();
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(this.quiet_next_wake()).await;
                let (ended, more) = this.quiet_step();
                if let Some(ended) = &ended {
                    this.quiet_log_end(ended);
                }
                if !more || this.stopping.load(Ordering::SeqCst) {
                    break;
                }
            }
            this.quiet.ticking.store(false, Ordering::SeqCst);
            // A lease opened after the last look, while the flag was still set, has no task: start one for it.
            if this.quiet_leases().current().is_some() && !this.stopping.load(Ordering::SeqCst) {
                this.quiet_start_ticker();
            }
        });
    }

    /// `QUIET_ACQUIRE`: opens a lease, holds the gate while the host drains, and answers once it is granted or why it
    /// was not. The client's connection is the wait: it closing before the grant abandons the lease.
    pub(super) async fn quiet_acquire(self: &Arc<Self>, request: &QuietAcquireRequest, emit: &Emitter, disconnect: &Disconnect) -> RkResult<()> {
        if self.hold_active() {
            return Self::quiet_refuse(emit, CODE_CANCELLED_CUTOVER, "a runtime cutover is in progress; no quiet lease is granted while the drain fence is held");
        }
        let owner = match self.quiet_owner(request) {
            Ok(owner) => owner,
            Err((code, message)) => return Self::quiet_refuse(emit, code, &message),
        };
        let started = std::time::Instant::now();
        let id = format!("q-{}", uuid::Uuid::new_v4().simple());
        // The gate is free, or this waits for the lease in force to end, within the one wait the client allowed.
        loop {
            let waited_ms = started.elapsed().as_millis() as u64;
            let opened = {
                let mut leases = self.quiet_leases();
                let opened = leases.request(&id, owner.clone(), request.ttl_ms, &request.reason, request.wait_drain_ms.saturating_sub(waited_ms), self.quiet_now());
                if opened.is_ok() {
                    self.scheduler.set_quiet_gate(Some(&id));
                }
                opened
            };
            match opened {
                Ok(()) => break,
                Err(QuietRefusal::Busy { held_by }) => {
                    if waited_ms >= request.wait_drain_ms {
                        let code = if request.wait_drain_ms == 0 { CODE_BUSY } else { CODE_TIMEOUT };
                        return Self::quiet_refuse(emit, code, &format!("another quiet lease is in force ({held_by})"));
                    }
                    if *disconnect.borrow() {
                        return Ok(());
                    }
                    tokio::time::sleep(QUIET_POLL).await;
                }
                Err(refusal) => return Self::quiet_refuse(emit, refusal.code(), &refusal.message()),
            }
        }
        self.log(json!({
            "type": "QUIET_LEASE_REQUESTED",
            "id": id,
            "owner": owner.label(),
            "reason": request.reason,
            "ttlMs": request.ttl_ms,
            "waitDrainMs": request.wait_drain_ms,
        }));
        self.quiet_start_ticker();
        loop {
            let (ended, _) = self.quiet_step();
            if let Some(ended) = &ended {
                self.quiet_log_end(ended);
            }
            // `Ok(lease)`: granted. `Err(Some(ended))`: it ended first. `Err(None)`: lost track of it (cannot happen while
            // its end is kept). `None`: still draining.
            let outcome = {
                let leases = self.quiet_leases();
                match leases.current() {
                    Some(lease) if lease.id == id && lease.is_held() => Some(Ok(lease.clone())),
                    Some(lease) if lease.id == id => None,
                    _ => Some(Err(leases.end_of(&id).cloned())),
                }
            };
            match outcome {
                Some(Ok(lease)) => {
                    let now = self.quiet_now();
                    let event = json!({
                        "type": "QUIET_LEASE",
                        "granted": true,
                        "state": "HELD",
                        "id": lease.id,
                        "env": { "RUSTRIGHT_QUIET_LEASE": lease.id },
                        "lease": lease.json(now),
                    });
                    self.log(json!({ "type": "QUIET_LEASE_GRANTED", "id": lease.id, "owner": lease.owner.label(), "ttlMs": lease.ttl_ms, "atGrant": lease.at_grant.map(QuietLoad::json) }));
                    if !Self::emit_value(emit, event) {
                        // Nobody heard the id: nobody can release it, so it is released here.
                        self.quiet_release_by_id(&id);
                    }
                    return Ok(());
                }
                Some(Err(Some(ended))) => {
                    Self::emit_value(emit, ended_event(&ended));
                    return Ok(());
                }
                Some(Err(None)) => return Self::quiet_refuse(emit, CODE_TIMEOUT, "the quiet lease was lost before it was granted"),
                None => {}
            }
            if *disconnect.borrow() {
                self.quiet_release_by_id(&id);
                return Ok(());
            }
            tokio::time::sleep(QUIET_POLL).await;
        }
    }

    /// `QUIET_RELEASE`: idempotent. A lease that already ended, however it ended, answers with how it ended.
    pub(super) fn quiet_release(&self, id: &str, emit: &Emitter) -> RkResult<()> {
        let released = self.quiet_release_by_id(id);
        // `code` is set when the lease did not end by its holder's release: a cutover, the TTL or the holder's death.
        let (state, code, ended) = match &released {
            Released::Ended(ended) => (ended.end.wire(), ended.end.code(), Some(ended.json())),
            Released::Already(end) => (end.wire(), end.code(), None),
            Released::NotHeld => ("NOT_HELD", None, None),
        };
        Self::emit_value(emit, json!({ "type": "QUIET_RELEASED", "id": id, "released": matches!(released, Released::Ended(_)), "state": state, "code": code, "lease": ended }));
        Ok(())
    }

    /// `QUIET_STATUS`: the lease in force, the load around it and the recent ends.
    pub(super) fn quiet_status(&self, emit: &Emitter) -> RkResult<()> {
        let (ended, _) = self.quiet_step();
        if let Some(ended) = &ended {
            self.quiet_log_end(ended);
        }
        let now = self.quiet_now();
        let mut status = {
            let leases = self.quiet_leases();
            let id = leases.current().map(|lease| lease.id.clone()).unwrap_or_default();
            let load = self.quiet_load_for(&leases, &id);
            leases.status(now, load)
        };
        status["type"] = json!("QUIET_STATUS");
        Self::emit_value(emit, status);
        Ok(())
    }

    /// The `quietLease` member of `health.json` and of `LIST`'s broker status: `null` unless a lease is in force.
    /// Reading it is also a look at the lease, so a lease whose liveness task were ever lost still ends at its TTL.
    pub(super) fn quiet_health(&self) -> Value {
        let (ended, _) = self.quiet_step();
        if let Some(ended) = &ended {
            self.quiet_log_end(ended);
        }
        let now = self.quiet_now();
        let leases = self.quiet_leases();
        let Some(current) = leases.current() else { return Value::Null };
        let load = self.quiet_load(&current.id, Self::quiet_owner_job(&current.owner));
        leases.health(now, load)
    }

    /// The broker is stopping: the lease ends like any cutover's, and the gate comes down.
    pub(super) fn quiet_shutdown(&self) {
        let now = self.quiet_now();
        let ended = {
            let mut leases = self.quiet_leases();
            let id = leases.current().map(|lease| lease.id.clone()).unwrap_or_default();
            let load = self.quiet_load_for(&leases, &id);
            let ended = leases.cancel_for_cutover(now, load);
            self.scheduler.set_quiet_gate(None);
            ended
        };
        if let Some(ended) = &ended {
            self.quiet_log_end(ended);
        }
    }
}
