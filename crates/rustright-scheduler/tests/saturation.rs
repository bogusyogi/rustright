//! Admission under saturation, through the scheduler's public API only: many costed roots admitted concurrently never hold more than the compile budget
//! (charged units, measured memory need included), costed Build roots never exceed `build_concurrency`, and the live memory guard keeps
//! `memory_reserve_bytes` free for the rest of the host.
//!
//! Every property is checked where it can break: at each grant, while the scheduler is saturated, not only at the end of a run.

use rustright_scheduler::{Access, Capability, HostMemoryFn, Lane, Priority, Request, Scheduler, SchedulerConfig, SchedulerError};
use std::sync::atomic::{AtomicU32, AtomicU64, Ordering::SeqCst};
use std::sync::Arc;
use std::time::{Duration, Instant};
use tokio::sync::Semaphore;

const BUDGET: u32 = 8;
const UNIT_BYTES: u64 = 1 << 20;
/// How long a test waits for an observable condition of the scheduler.
const PATIENCE: Duration = Duration::from_secs(30);

/// What every grant is checked against, and what the run saw.
struct Stats {
    budget: u32,
    build_cap: u32,
    /// Job units of the permits held right now, counted from the moment this test holds the permit until just before it is dropped, so it never
    /// exceeds what the scheduler has granted.
    granted_held: AtomicU32,
    build_held: AtomicU32,
    grants: AtomicU32,
    peak_charged: AtomicU64,
    peak_build: AtomicU32,
}

impl Stats {
    fn new(budget: u32, build_cap: u32) -> Arc<Self> {
        Arc::new(Self { budget, build_cap, granted_held: AtomicU32::new(0), build_held: AtomicU32::new(0), grants: AtomicU32::new(0), peak_charged: AtomicU64::new(0), peak_build: AtomicU32::new(0) })
    }
}

/// One costed root of a load.
#[derive(Clone)]
struct Spec {
    id: String,
    lane: Lane,
    priority: Priority,
    min: u32,
    preferred: u32,
    peak_bytes: Option<u64>,
    /// How long the root works once admitted; `None` holds it until the test opens the gate.
    hold_ms: Option<u64>,
}

impl Spec {
    fn request(&self) -> Request {
        let request = Request::new(self.id.clone(), Capability::new(self.lane, Access::None)).cost_range(self.min, self.preferred).priority(self.priority);
        match self.peak_bytes {
            Some(bytes) => request.observed_peak(bytes),
            None => request,
        }
    }
}

/// Admits `spec`, checks every bound at the grant, works, and releases.
async fn run_root(scheduler: Scheduler, stats: Arc<Stats>, gate: Arc<Semaphore>, spec: Spec) {
    let permit = scheduler.acquire(spec.request()).await.unwrap_or_else(|error| panic!("{} was not admitted: {error}", spec.id));
    let granted = permit.granted_units().expect("a costed root is granted units");
    assert!(granted >= spec.min && granted <= spec.preferred.min(stats.budget), "{}: granted {granted}, asked {}..={}", spec.id, spec.min, spec.preferred);

    // The units this test holds are a subset of what the scheduler counts, so a total past the budget is an over-grant.
    let held = stats.granted_held.fetch_add(granted, SeqCst) + granted;
    assert!(held <= stats.budget, "{}: the permits held grant {held} job units, past the budget {}", spec.id, stats.budget);
    let is_build = spec.lane == Lane::Build;
    if is_build {
        let builds = stats.build_held.fetch_add(1, SeqCst) + 1;
        assert!(builds <= stats.build_cap, "{}: {builds} costed Build roots held, past build_concurrency {}", spec.id, stats.build_cap);
        stats.peak_build.fetch_max(builds, SeqCst);
    }
    // The scheduler's own account: units charged (granted, raised to measured memory need), and who is active.
    let snapshot = scheduler.snapshot();
    assert!(snapshot.used_units <= u64::from(stats.budget), "{}: {} units are charged, past the budget {}", spec.id, snapshot.used_units, stats.budget);
    assert_eq!(snapshot.over_budget_units, 0, "{}: the scheduler reports an over-commit", spec.id);
    assert!(snapshot.used_units >= u64::from(granted), "{}: its own grant is not in the charged units", spec.id);
    let active_builds = snapshot.active.iter().filter(|slot| slot.lane == Lane::Build).count() as u32;
    assert!(active_builds <= stats.build_cap, "{}: {active_builds} Build roots active, past build_concurrency {}", spec.id, stats.build_cap);
    stats.peak_charged.fetch_max(snapshot.used_units, SeqCst);
    stats.grants.fetch_add(1, SeqCst);

    match spec.hold_ms {
        Some(ms) => tokio::time::sleep(Duration::from_millis(ms)).await,
        None => gate.acquire().await.expect("gate open").forget(),
    }
    // Counted out before the permit goes, so the counters never run ahead of the scheduler.
    stats.granted_held.fetch_sub(granted, SeqCst);
    if is_build {
        stats.build_held.fetch_sub(1, SeqCst);
    }
    drop(permit);
}

/// Waits (bounded) until `condition` holds; panics with `what` when it never does.
async fn wait_until(what: &str, mut condition: impl FnMut() -> bool) {
    let deadline = Instant::now() + PATIENCE;
    while !condition() {
        assert!(Instant::now() < deadline, "never observed: {what}");
        tokio::time::sleep(Duration::from_millis(2)).await;
    }
}

/// Waits (bounded) for every task; a task that panicked fails the test with its assertion.
async fn join_all(tasks: Vec<tokio::task::JoinHandle<()>>) {
    tokio::time::timeout(PATIENCE, async {
        for task in tasks {
            task.await.expect("no grant broke a bound");
        }
    })
    .await
    .expect("every admitted root finished: the queue drained");
}

/// A repeatable pseudo-random stream, so a failing load can be replayed.
fn next(state: &mut u64) -> u64 {
    *state = state.wrapping_mul(6364136223846793005).wrapping_add(1442695040888963407);
    *state >> 33
}

fn costed_config(build_concurrency: u32, budget: u32) -> SchedulerConfig {
    SchedulerConfig { build_concurrency, compile_budget: Some(budget), cost_unit_bytes: Some(UNIT_BYTES), reservation_after_ms: Some(20), ..SchedulerConfig::default() }
}

fn holder(id: String, lane: Lane, units: u32) -> Spec {
    Spec { id, lane, priority: Priority::Batch, min: units, preferred: units, peak_bytes: None, hold_ms: None }
}

/// A saturated scheduler never charges past the budget: eight cost-1 roots fill it, ninety-six mixed costed requests (fixed and ranged costs, three
/// lanes, three priorities, a fifth with an observed peak that raises the charge, starvation reservations after 20 ms) queue behind them, and as they drain
/// each grant is checked against the budget, the Build cap and the scheduler's own account.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn the_sum_of_charged_units_never_exceeds_the_compile_budget() {
    let scheduler = Scheduler::new(costed_config(3, BUDGET)).expect("scheduler");
    let stats = Stats::new(BUDGET, 3);
    let gate = Arc::new(Semaphore::new(0));
    let mut tasks = Vec::new();

    // Saturate: 3 Build and 5 Analysis roots of one unit each hold the whole budget until the gate opens.
    for index in 0..BUDGET {
        let lane = if index < 3 { Lane::Build } else { Lane::Analysis };
        tasks.push(tokio::spawn(run_root(scheduler.clone(), Arc::clone(&stats), Arc::clone(&gate), holder(format!("hold-{index}"), lane, 1))));
    }
    wait_until("the holders fill the budget", || scheduler.snapshot().used_units == u64::from(BUDGET)).await;
    assert_eq!(scheduler.available_units(), Some(0), "a full budget leaves nothing to grant");

    // The load queues behind the full budget.
    let mut seed = 0x5eed_u64;
    let load = 96usize;
    for index in 0..load {
        let r = next(&mut seed);
        let min = 1 + (r % 3) as u32;
        let spec = Spec {
            id: format!("load-{index}"),
            lane: [Lane::Build, Lane::Analysis, Lane::WorkspaceWrite, Lane::Build][index % 4],
            priority: match r % 7 {
                0 => Priority::First,
                1 | 2 => Priority::Interactive,
                _ => Priority::Batch,
            },
            min,
            preferred: min + ((r >> 8) % 4) as u32,
            // 1 to 6 MiB observed, which is 2 to 8 units after headroom: the charge is raised to it, and clamped to the budget.
            peak_bytes: (r % 5 == 0).then(|| UNIT_BYTES + (r >> 16) % (5 * UNIT_BYTES)),
            hold_ms: Some(1 + (r >> 24) % 6),
        };
        tasks.push(tokio::spawn(run_root(scheduler.clone(), Arc::clone(&stats), Arc::clone(&gate), spec)));
    }
    wait_until("every load request queues behind the full budget", || scheduler.snapshot().queued.len() == load).await;
    let saturated = scheduler.snapshot();
    assert_eq!((saturated.active.len(), saturated.used_units), (BUDGET as usize, u64::from(BUDGET)), "nothing was admitted past the full budget");

    gate.add_permits(BUDGET as usize);
    join_all(tasks).await;

    assert_eq!(stats.grants.load(SeqCst) as usize, BUDGET as usize + load, "every request was admitted and ran");
    assert_eq!(stats.peak_charged.load(SeqCst), u64::from(BUDGET), "the budget was reached, so the bound was tested at saturation");
    let end = scheduler.snapshot();
    assert_eq!((end.used_units, end.active.len(), end.queued.len()), (0, 0, 0), "every unit is released at the end");
    assert_eq!(scheduler.available_units(), Some(BUDGET));
}

/// Costed Build roots are bounded by `build_concurrency` alone, while the budget has room: three run, the rest wait on the lane cap and name their
/// holders, and no more start however long they wait.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn costed_build_roots_never_exceed_build_concurrency() {
    const CAP: u32 = 3;
    const ROOTS: usize = 12;
    let scheduler = Scheduler::new(costed_config(CAP, 16)).expect("scheduler");
    let stats = Stats::new(16, CAP);
    let gate = Arc::new(Semaphore::new(0));
    let tasks: Vec<_> = (0..ROOTS).map(|index| tokio::spawn(run_root(scheduler.clone(), Arc::clone(&stats), Arc::clone(&gate), holder(format!("build-{index}"), Lane::Build, 1)))).collect();

    wait_until("the Build lane fills", || scheduler.snapshot().active.len() == CAP as usize).await;
    wait_until("the rest queue", || scheduler.snapshot().queued.len() == ROOTS - CAP as usize).await;
    assert_eq!(scheduler.available_units(), Some(16 - CAP), "the budget has room, so the lane cap is what holds the rest");
    let waiting = scheduler.snapshot().queued[0].id.clone();
    let blockers = scheduler.blockers_now(&waiting).expect("a queued root has blockers");
    assert!(!blockers.is_empty() && blockers.iter().all(|blocker| blocker.reason == "lane-cap:BUILD"), "{waiting} is held by the Build cap: {blockers:?}");

    // Nothing starts past the cap while the holders run.
    for _ in 0..20 {
        tokio::time::sleep(Duration::from_millis(5)).await;
        let snapshot = scheduler.snapshot();
        assert_eq!((snapshot.active.len(), snapshot.queued.len()), (CAP as usize, ROOTS - CAP as usize));
    }

    gate.add_permits(ROOTS);
    join_all(tasks).await;
    assert_eq!(stats.peak_build.load(SeqCst), CAP, "the cap was reached and never passed");
    assert_eq!(stats.grants.load(SeqCst) as usize, ROOTS);
    assert_eq!(scheduler.snapshot().used_units, 0);
}

fn probe_of(bytes: &Arc<AtomicU64>) -> HostMemoryFn {
    let bytes = Arc::clone(bytes);
    Arc::new(move || Some(bytes.load(SeqCst)))
}

fn memory_config(reserve: Option<u64>, free_bytes: &Arc<AtomicU64>) -> SchedulerConfig {
    SchedulerConfig {
        compile_budget: Some(BUDGET),
        cost_unit_bytes: Some(1_000),
        host_available_memory: Some(probe_of(free_bytes)),
        memory_reserve_bytes: reserve,
        reservation_after_ms: None,
        ..SchedulerConfig::default()
    }
}

fn analysis(id: &str) -> Request {
    Request::new(id, Capability::new(Lane::Analysis, Access::None))
}

/// The job units a second costed root (`1..=8` wanted) is granted beside a running one, or `None` when it is refused now. The running root is admitted
/// whatever the probe says: the first costed root is never limited by memory.
async fn second_root_grant(reserve: Option<u64>, free_bytes: u64) -> Option<u32> {
    let free = Arc::new(AtomicU64::new(free_bytes));
    let scheduler = Scheduler::new(memory_config(reserve, &free)).expect("scheduler");
    let _first = scheduler.try_acquire(analysis("first").cost(1)).expect("the first costed root is never held by memory").permit().await.expect("first permit");
    match scheduler.try_acquire(analysis("second").cost_range(1, 8)) {
        Ok(mut ticket) => ticket.permit().await.expect("second permit").granted_units(),
        Err(SchedulerError::Unavailable) => None,
        Err(other) => panic!("unexpected refusal: {other}"),
    }
}

/// The live guard grants what the host can back after the reserve: `(probe - memory_reserve_bytes) / cost_unit_bytes` whole units, rounded down, never
/// negative.
#[tokio::test]
async fn the_live_memory_guard_keeps_the_reserve_free() {
    // 7000 B free, one unit 1000 B: without a reserve the second root takes the 7 free units; keeping 3000 B back leaves 4.
    assert_eq!(second_root_grant(None, 7_000).await, Some(7), "no reserve: every free unit the host can back");
    assert_eq!(second_root_grant(Some(3_000), 7_000).await, Some(4), "the reserve is subtracted from the probe before units are counted");
    // Whole units only: 3999 B above the reserve is no unit at all, 4000 B is one.
    assert_eq!(second_root_grant(Some(3_000), 6_999).await, Some(3));
    assert_eq!(second_root_grant(Some(3_000), 3_999).await, None, "less than one unit beyond the reserve refuses a second root");
    assert_eq!(second_root_grant(Some(3_000), 4_000).await, Some(1));
    // A reserve past what the host has leaves nothing, without wrapping around.
    assert_eq!(second_root_grant(Some(3_000), 1_000).await, None, "a reserve larger than the probe leaves no unit");
    assert_eq!(second_root_grant(Some(u64::MAX), 7_000).await, None);
}

/// The reserve also bounds a root that carries an observed peak (the peak plus 25% headroom, in whole units), and a reading that rises is honoured at once:
/// a queued root the host could not back starts when its next reading can.
#[tokio::test]
async fn the_reserve_bounds_a_root_with_an_observed_peak_and_follows_the_live_reading() {
    let free = Arc::new(AtomicU64::new(7_000));
    let scheduler = Scheduler::new(memory_config(Some(3_000), &free)).expect("scheduler");
    let _first = scheduler.try_acquire(analysis("a").cost(1)).expect("first root").permit().await.expect("first permit");

    // 7000 B free less the 3000 B reserve backs 4 units. A peak of 3000 B needs 3750 B: 4 units, which fit, and the root is charged all 4.
    let mut fits = scheduler.try_acquire(analysis("c").cost(1).observed_peak(3_000)).expect("a root whose peak fits beyond the reserve starts");
    let fits = fits.permit().await.expect("permit");
    assert_eq!(scheduler.snapshot().used_units, 1 + 4, "the charge is raised to the measured need");
    drop(fits);
    assert_eq!(scheduler.snapshot().used_units, 1);

    // A peak of 4000 B needs 5000 B: 5 units. The host backs 4 beyond its reserve, so the root is held by memory, and says so.
    let mut waiting = scheduler.enqueue(analysis("d").cost(1).observed_peak(4_000)).expect("queued");
    let blockers = scheduler.blockers_now("d").expect("d is queued");
    assert_eq!(blockers.iter().map(|blocker| (blocker.id.as_str(), blocker.reason.as_str())).collect::<Vec<_>>(), [("a", "host-memory")], "held by the live memory guard, not the budget");
    assert!(matches!(scheduler.try_acquire(analysis("e").cost(1).observed_peak(4_000)), Err(SchedulerError::Unavailable)));

    // The host frees memory: 9000 B less the reserve backs 6 units, so the root starts on the next judgement of the queue.
    free.store(9_000, SeqCst);
    scheduler.reemit_queued_heartbeats();
    let permit = tokio::time::timeout(PATIENCE, waiting.permit()).await.expect("the root starts once the host can back it").expect("permit");
    assert_eq!(scheduler.snapshot().used_units, 1 + 5, "charged its whole measured need");
    drop(permit);
}
