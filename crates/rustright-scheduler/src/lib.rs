//! Thin build-control scheduler: five lanes, compile-budget units, workspace
//! read/write exclusion, priority with a 30 s age boost and bounded tier aging
//! (a long-waiting lower tier overtakes `Second`, then `First`), and the
//! starvation reservation of architecture section 13.1.4.
//!
//! Port of `build-control-broker/src/thin-scheduler.mjs`. Queued admission is
//! deferred the way Node defers it to a microtask: `enqueue` and permit release
//! schedule one coalesced drain on the tokio runtime, so tickets enqueued in one
//! synchronous burst are ranked together. With no runtime in scope the drain runs
//! at once. `try_acquire` still decides immediately and never queues. A
//! `compileCost` above the budget is rejected up front (Node queues it forever).
//!
//! An unmetered request (warm check/clippy analysis) takes no compile-budget unit and no lane slot: it starts as
//! soon as its workspace is free, whatever the budget and the lane caps hold, and never counts against them.
//!
//! A costed request may carry a [`CostRange`] instead of a fixed cost. It is runnable
//! once its `min` units fit and takes `min(preferred, free)`; [`Permit::granted_units`]
//! reports the job units it took. The budget charges that grant, raised to the root's measured memory need (see
//! [`Request::observed_peak_bytes`]), until release. A costed Build root also counts against `build_concurrency`.

mod scheduler;

use std::sync::Arc;

use serde::Serialize;

pub use scheduler::{memory_need_units, Permit, Scheduler, Ticket, QUEUE_ORDER_HOLD, QUIET_HOLD, RESERVATION_HOLD};

/// Each full age step of queue wait adds one rank point (Node: 30 s).
pub const AGE_STEP_MS: u64 = 30_000;

/// Default wait after which a ticket of a lower tier is ranked as `Second` work (`SchedulerConfig::aging_past_second_ms`).
pub const DEFAULT_AGING_PAST_SECOND_MS: u64 = 600_000;

/// Default wait after which a ticket of a lower tier is ranked as `First` work (`SchedulerConfig::aging_past_first_ms`).
pub const DEFAULT_AGING_PAST_FIRST_MS: u64 = 1_800_000;

/// Default wait before a blocked ticket reserves its resources (section 13.1.4).
pub const DEFAULT_RESERVATION_AFTER_MS: u64 = 60_000;

/// Scheduling lane. Wire names match the Node module.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum Lane {
    Control,
    Analysis,
    WorkspaceWrite,
    Build,
    ToolchainWrite,
}

impl Lane {
    /// Wire name, as used in snapshots and `lane-cap:` blocker reasons.
    pub fn wire(self) -> &'static str {
        match self {
            Self::Control => "CONTROL",
            Self::Analysis => "ANALYSIS",
            Self::WorkspaceWrite => "WORKSPACE_WRITE",
            Self::Build => "BUILD",
            Self::ToolchainWrite => "TOOLCHAIN_WRITE",
        }
    }
}

/// Workspace access a request needs. `None` and `Observe` never wait on or
/// block a workspace writer. A `Write` waits for the workspace's readers only
/// when its request sets [`Request::changes_lockfile`].
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Access {
    None,
    Read,
    Write,
    Observe,
}

/// Admission priority. Higher outranks lower. The scheduler itself never preempts an active holder; the broker's
/// priority-tier preemption (tier 1 only) cancels lower-tier jobs from outside and the permit then frees normally.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Default, Serialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum Priority {
    #[default]
    Batch,
    Installer,
    Interactive,
    /// Taken from the queue before every other job while the others have waited less than
    /// [`SchedulerConfig::aging_past_first_ms`] (RustRight's own builds). Still subject to resource permits; the
    /// scheduler never preempts an active holder for it.
    First,
    /// Taken from the queue before every job except `First` while the others have waited less than
    /// [`SchedulerConfig::aging_past_second_ms`]. The second tier is set by host config, not by the scheduler. Never
    /// preempts.
    Second,
}

impl Priority {
    pub(crate) fn rank(self) -> u64 {
        match self {
            Self::Batch => 0,
            Self::Installer => 1,
            Self::Interactive => 2,
            // Above any age boost a ticket can accumulate within the 2 h queue deadline.
            Self::First => 1 << 40,
            // The same, below First.
            Self::Second => 1 << 39,
        }
    }
}

/// Lane and workspace access a request needs (Node `capability`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Capability {
    pub lane: Lane,
    pub workspace_access: Access,
}

impl Capability {
    pub fn new(lane: Lane, workspace_access: Access) -> Self {
        Self { lane, workspace_access }
    }
}

/// Receives queue and activation updates for one request.
pub type HeartbeatFn = Arc<dyn Fn(Heartbeat) + Send + Sync>;

/// Live free-memory probe in bytes. `None` means unknown and never blocks.
pub type HostMemoryFn = Arc<dyn Fn() -> Option<u64> + Send + Sync>;

/// Compile-budget units a costed root needs: runnable once `min` fit, granted up to `preferred`.
///
/// A fixed cost is the range where both ends are equal.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CostRange {
    pub min: u32,
    pub preferred: u32,
}

impl CostRange {
    pub fn fixed(units: u32) -> Self {
        Self { min: units, preferred: units }
    }
}

/// A request for admission.
pub struct Request {
    pub id: String,
    /// Keep this ticket queued until its owner atomically supplies its remaining start resources.
    pub manual_start: bool,
    /// Shared nonblocking start resource. Oldest scheduler-eligible waiter gets first attempt.
    pub start_resource_group: Option<String>,
    /// Durable broker arrival sequence, preserved across normalization, replay & requeue.
    pub admission_order: Option<u64>,
    pub capability: Capability,
    pub workspace_key: Option<String>,
    pub priority: Priority,
    /// Compile-budget units this root costs; `None` for uncosted roots.
    pub compile_cost: Option<CostRange>,
    /// Observed peak memory of this kind of root, in bytes. When set, the live memory guard admits the root if the
    /// host can back this figure (plus headroom) instead of limiting its grant by the unit estimate.
    pub observed_peak_bytes: Option<u64>,
    /// Named exclusive classes the submitter declared (for example `mac-heavy-model`). At most one running
    /// request holds a class; another naming it queues behind the holder. Empty for ordinary requests.
    pub exclusive: Vec<String>,
    /// Uncosted warm analysis: admitted outside the compile budget and every lane cap. It takes no budget unit
    /// and no lane slot, so it neither waits for nor delays a costed root. It still obeys the workspace
    /// read/write exclusion, exclusive classes and toolchain writes. Never combined with a compile cost.
    pub unmetered: bool,
    /// The request may change `Cargo.lock` (an `update`, a `fetch`, a `generate-lockfile`, or a build without
    /// `--locked`). Only such a `Write` waits for the readers of its workspace; any other `Write` waits for another
    /// writer alone. `false` for ordinary requests.
    pub changes_lockfile: bool,
    /// The quiet lease this request runs under (`RUSTRIGHT_QUIET_LEASE`). While the scheduler holds a quiet gate
    /// (see [`Scheduler::set_quiet_gate`]) only a request naming the gate's lease starts, and, while that lease is
    /// still draining, `First` and `Second` requests; every other request waits in the queue, never refused. `None`
    /// for an ordinary request.
    pub quiet_lease: Option<String>,
    pub on_heartbeat: Option<HeartbeatFn>,
}

impl Request {
    pub fn new(id: impl Into<String>, capability: Capability) -> Self {
        Self {
            id: id.into(),
            manual_start: false,
            start_resource_group: None,
            admission_order: None,
            capability,
            workspace_key: None,
            priority: Priority::default(),
            compile_cost: None,
            observed_peak_bytes: None,
            exclusive: Vec::new(),
            unmetered: false,
            changes_lockfile: false,
            quiet_lease: None,
            on_heartbeat: None,
        }
    }

    pub fn workspace(mut self, key: impl Into<String>) -> Self {
        self.workspace_key = Some(key.into());
        self
    }

    /// A fixed cost in compile-budget units.
    pub fn cost(mut self, units: u32) -> Self {
        self.compile_cost = Some(CostRange::fixed(units));
        self
    }

    /// A flexible cost: runnable once `min` units are free, granted `min(preferred, free)`.
    /// A `preferred` above the configured budget is clamped to it.
    pub fn cost_range(mut self, min: u32, preferred: u32) -> Self {
        self.compile_cost = Some(CostRange { min, preferred });
        self
    }

    /// Observed peak memory (bytes) for the memory guard.
    pub fn observed_peak(mut self, bytes: u64) -> Self {
        self.observed_peak_bytes = Some(bytes);
        self
    }

    /// Declares the exclusive classes this request holds while it runs.
    pub fn exclusive(mut self, classes: impl IntoIterator<Item = String>) -> Self {
        self.exclusive = classes.into_iter().collect();
        self
    }

    /// Marks this request as uncosted warm analysis (see [`Request::unmetered`]).
    pub fn unmetered(mut self) -> Self {
        self.unmetered = true;
        self
    }

    /// Marks this request as one that may change `Cargo.lock` (see [`Request::changes_lockfile`]).
    pub fn changes_lockfile(mut self, changes: bool) -> Self {
        self.changes_lockfile = changes;
        self
    }

    /// Names the quiet lease this request runs under (see [`Request::quiet_lease`]).
    pub fn quiet_lease(mut self, lease: Option<String>) -> Self {
        self.quiet_lease = lease;
        self
    }

    pub fn priority(mut self, priority: Priority) -> Self {
        self.priority = priority;
        self
    }

    /// The callback runs while the scheduler lock is held; it must not call back into the scheduler.
    pub fn on_heartbeat(mut self, callback: impl Fn(Heartbeat) + Send + Sync + 'static) -> Self {
        self.on_heartbeat = Some(Arc::new(callback));
        self
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum HeartbeatState {
    Queued,
    Active,
}

/// Node heartbeat. `at_ms` replaces Node's ISO `at` string (Unix milliseconds).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Heartbeat {
    pub state: HeartbeatState,
    pub lane: Lane,
    /// 1-based queue position while queued; 0 when active.
    pub position: usize,
    pub at_ms: u64,
    /// Active holders (and reserved tickets) currently holding this ticket back; empty once active.
    pub blockers: Vec<Blocker>,
}

/// An active holder that blocked a ticket while it waited, with the first reason recorded.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Blocker {
    pub id: String,
    pub reason: String,
}

/// A queued ticket as an observer sees it: its 1-based place in arrival order and what holds it back.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct QueuedView {
    pub id: String,
    pub lane: Lane,
    pub position: usize,
    pub blockers: Vec<Blocker>,
}

/// What a quiet gate holds back and waits for, as the lease's grant and release report it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct QuietCounts {
    /// Admitted holders that do not run under the lease (and are not the holder's own job): what a grant waits for.
    pub in_flight_others: usize,
    /// Queued tickets that do not run under the lease: what the gate keeps waiting.
    pub queued_behind: usize,
    /// Of those, `First` and `Second` roots: a draining lease is not granted while any is queued, and a held lease
    /// reports them so its holder releases at its next checkpoint (rustright#133).
    pub priority_waiting: usize,
}

/// One entry in a [`Snapshot`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Slot {
    pub id: String,
    pub lane: Lane,
    pub workspace_key: Option<String>,
}

/// Point-in-time view of the scheduler: active holders and the queue in arrival order.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Snapshot {
    pub compile_budget: Option<u32>,
    pub active: Vec<Slot>,
    pub queued: Vec<Slot>,
    /// Budget units granted to active roots, lent ones included (ADR-0002 `used_real`).
    pub used_units: u64,
    /// Units active roots have lent back during a Cargo lock wait ([`Permit::lend_units`]).
    pub lent_units: u64,
    /// Units in use beyond the budget once every lent unit is counted again: what a mass resume over-commits.
    pub over_budget_units: u64,
}

/// Scheduler configuration. Defaults match the Node constructor.
#[derive(Clone)]
pub struct SchedulerConfig {
    pub control_concurrency: u32,
    pub analysis_concurrency: u32,
    pub workspace_write_concurrency: u32,
    pub build_concurrency: u32,
    /// Aggregate compile-budget units shared by all costed roots.
    pub compile_budget: Option<u32>,
    /// Bytes one budget unit is projected to need. Non-zero values enable the live memory guard.
    pub cost_unit_bytes: Option<u64>,
    pub host_available_memory: Option<HostMemoryFn>,
    /// Memory the live guard keeps free for the rest of the host: what the probe reports less this is what roots may use
    /// (interface item 21: 20% of total, so builds keep the machine below 80%). `None` keeps nothing back.
    pub memory_reserve_bytes: Option<u64>,
    /// Wait before a blocked ticket reserves its resources. `None` disables reservations (legacy behaviour).
    pub reservation_after_ms: Option<u64>,
    /// Tier aging: a queued ticket that has waited this long is ranked as `Second` work, so it is taken before
    /// `Second` tickets that have waited less. `None` turns the step off.
    pub aging_past_second_ms: Option<u64>,
    /// Tier aging: a queued ticket that has waited this long is ranked as `First` work, so it is taken before `First`
    /// tickets that have waited less. Not below `aging_past_second_ms`. `None` turns the step off.
    pub aging_past_first_ms: Option<u64>,
    /// ADR-0002, Sage C1: the most lent units the budget admission discounts, all lending roots together
    /// (`scheduler.lockWaitLendMaxUnits`). `0` turns lending off: [`Permit::lend_units`] lends nothing.
    pub lock_wait_lend_max_units: u32,
}

impl Default for SchedulerConfig {
    fn default() -> Self {
        Self {
            control_concurrency: 4,
            analysis_concurrency: 10,
            workspace_write_concurrency: 4,
            build_concurrency: 3,
            compile_budget: None,
            cost_unit_bytes: None,
            host_available_memory: None,
            memory_reserve_bytes: None,
            reservation_after_ms: Some(DEFAULT_RESERVATION_AFTER_MS),
            aging_past_second_ms: Some(DEFAULT_AGING_PAST_SECOND_MS),
            aging_past_first_ms: Some(DEFAULT_AGING_PAST_FIRST_MS),
            lock_wait_lend_max_units: 0,
        }
    }
}

/// Compile-budget costs derived from a budget (Node `deriveCompileCosts`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CompileCosts {
    pub analysis: u32,
    pub test: u32,
    pub build: u32,
}

/// Errors. Wire codes exist only for the two queue errors; they are not in
/// `rustright_core::ErrorCode` yet, so they are exposed through [`SchedulerError::code`].
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum SchedulerError {
    /// Node `ThinQueueCancelledError`.
    #[error("queued request cancelled")]
    Cancelled,
    /// Node `ThinQueueUnavailableError`.
    #[error("requested lane/workspace capacity is currently occupied")]
    Unavailable,
    /// Node `TypeError` cases: invalid configuration or request.
    #[error("{0}")]
    Invalid(String),
    /// A ticket's permit was already taken.
    #[error("permit already taken from this ticket")]
    AlreadyTaken,
}

impl SchedulerError {
    pub fn code(&self) -> Option<&'static str> {
        match self {
            Self::Cancelled => Some("RK_QUEUE_CANCELLED"),
            Self::Unavailable => Some("RK_QUEUE_UNAVAILABLE"),
            Self::Invalid(_) | Self::AlreadyTaken => None,
        }
    }
}

pub(crate) fn invalid(message: impl Into<String>) -> SchedulerError {
    SchedulerError::Invalid(message.into())
}

/// Node `deriveCompileCosts`: analysis roots cost about a third of a build, test roots about a half.
/// `build_cost` defaults to the whole budget.
pub fn derive_compile_costs(compile_budget_units: u32, build_cost: Option<u32>) -> Result<CompileCosts, SchedulerError> {
    if compile_budget_units == 0 {
        return Err(invalid("compileBudgetUnits must be a positive integer"));
    }
    let build_cost = build_cost.unwrap_or(compile_budget_units);
    if build_cost == 0 {
        return Err(invalid("buildCost must be a positive integer"));
    }
    let build = compile_budget_units.min(build_cost);
    Ok(CompileCosts { analysis: round_div(build, 3).max(1), test: round_div(build, 2).max(1), build })
}

/// `Math.round(n / d)` for non-negative integers (halves round up).
fn round_div(n: u32, d: u32) -> u32 {
    ((2 * u64::from(n) + u64::from(d)) / (2 * u64::from(d))) as u32
}
