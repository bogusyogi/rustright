//! Tier ordering and bounded aging, driven by a manual clock. With no tokio runtime in scope every drain runs at once,
//! so each release admits the next ticket before it returns.

use std::collections::HashMap;

use rustright_core::ManualClock;

use super::*;
use crate::{Capability, DEFAULT_AGING_PAST_FIRST_MS, DEFAULT_AGING_PAST_SECOND_MS, DEFAULT_RESERVATION_AFTER_MS};

const MINUTE: u64 = 60_000;

#[tokio::test]
async fn next_queued_job_starts_within_two_seconds_of_permit_release() {
    // AA05 (Step 1B): an app's next queued job starts as soon as its previous job's permit is
    // released (the broker releases it when the process tree exits), never on a periodic tick.
    let scheduler = Scheduler::new(SchedulerConfig::default()).unwrap();
    let request = |id: &str| Request::new(id, Capability::new(Lane::Build, Access::Write)).workspace("app").exclusive(["workspace:app".into()]);
    let mut first = scheduler.enqueue(request("first")).unwrap();
    let first_permit = first.permit().await.unwrap();
    let mut second = scheduler.enqueue(request("second")).unwrap();
    tokio::task::yield_now().await;
    assert!(scheduler.snapshot().active.iter().all(|active| active.id != "second"), "second must wait for first");
    let released = std::time::Instant::now();
    drop(first_permit);
    let second_permit = tokio::time::timeout(std::time::Duration::from_secs(2), second.permit()).await.expect("second job must start within 2 s of the previous permit release (AA05)").unwrap();
    assert!(released.elapsed() < std::time::Duration::from_secs(2));
    drop(second_permit);
}

#[tokio::test]
async fn durable_arrival_order_survives_reverse_enqueue_and_reacquisition() {
    let scheduler = Scheduler::new(SchedulerConfig::default()).unwrap();
    let request = |id: &str, order| {
        let mut request = Request::new(id, Capability::new(Lane::Build, Access::Write)).workspace("adopted").exclusive(["workspace:canonical".into()]);
        request.manual_start = true;
        request.admission_order = Some(order);
        request
    };
    let later = scheduler.enqueue(request("later", 20)).unwrap();
    let mut earlier = scheduler.enqueue(request("earlier", 10)).unwrap();
    assert!(!later.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    assert!(earlier.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    drop(earlier.permit().await.unwrap());
    // Workspace re-resolution releases a permit, but its replacement retains broker arrival order.
    let earlier_again = scheduler.enqueue(request("earlier", 10)).unwrap();
    assert!(!later.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    assert!(earlier_again.cancel());
    assert!(later.try_start_with(|| Ok::<_, ()>(true)).unwrap());
}

#[test]
fn shared_token_order_survives_reverse_enqueue_and_replay() {
    let scheduler = Scheduler::new(SchedulerConfig::default()).unwrap();
    let request = |id: &str, order| {
        let mut request = Request::new(id, Capability::new(Lane::Control, Access::None)).workspace(id);
        request.manual_start = true;
        request.admission_order = Some(order);
        request.start_resource_group = Some("tokens".into());
        request
    };
    let later = scheduler.enqueue(request("later", 20)).unwrap();
    let earlier = scheduler.enqueue(request("earlier", 10)).unwrap();
    assert!(!later.try_start_with(|| -> Result<bool, ()> { panic!("new ticket sequence must not replace arrival order") }).unwrap());
    assert!(earlier.cancel());
    let replay = scheduler.enqueue(request("earlier", 10)).unwrap();
    assert!(!later.try_start_with(|| -> Result<bool, ()> { panic!("replayed earlier arrival must get first pool attempt") }).unwrap());
    assert!(replay.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    assert!(later.try_start_with(|| Ok::<_, ()>(true)).unwrap());
}

#[test]
fn shared_start_resource_goes_to_oldest_eligible_ticket_even_if_younger_polls_first() {
    let scheduler = Scheduler::new(SchedulerConfig::default()).unwrap();
    let request = |id: &str| {
        let mut request = Request::new(id, Capability::new(Lane::Control, Access::None)).workspace(id);
        request.manual_start = true;
        request.start_resource_group = Some("tokens".into());
        request
    };
    let older = scheduler.enqueue(request("older")).unwrap();
    let younger = scheduler.enqueue(request("younger")).unwrap();
    assert!(!older.try_start_with(|| Ok::<_, ()>(false)).unwrap());
    assert!(!younger.try_start_with(|| -> Result<bool, ()> { panic!("younger must not touch the pool first") }).unwrap());
    assert!(older.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    assert!(younger.try_start_with(|| Ok::<_, ()>(true)).unwrap());
}

#[test]
fn externally_held_or_cancelled_token_waiter_does_not_hold_disjoint_work() {
    let scheduler = Scheduler::new(SchedulerConfig::default()).unwrap();
    let request = |id: &str| {
        let mut request = Request::new(id, Capability::new(Lane::Control, Access::None)).workspace(id);
        request.manual_start = true;
        request.start_resource_group = Some("tokens".into());
        request
    };
    let held = scheduler.enqueue(request("held")).unwrap();
    held.set_start_ready(false);
    let cancelled = scheduler.enqueue(request("cancelled")).unwrap();
    assert!(cancelled.cancel());
    let ready = scheduler.enqueue(request("ready")).unwrap();
    assert!(ready.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    assert!(!held.try_start_with(|| -> Result<bool, ()> { panic!("held root must not touch the pool") }).unwrap());
}

#[tokio::test]
async fn conditional_start_keeps_resources_free_and_fifo_until_grant() {
    let scheduler = Scheduler::new(SchedulerConfig { compile_budget: Some(2), ..SchedulerConfig::default() }).unwrap();
    let mut first = Request::new("first", Capability::new(Lane::Build, Access::Write)).workspace("workspace").exclusive(["workspace:one".into()]).cost(2);
    first.manual_start = true;
    let mut first = scheduler.enqueue(first).unwrap();
    let mut second = Request::new("second", Capability::new(Lane::Build, Access::Write)).workspace("workspace").exclusive(["workspace:one".into()]).cost(2).priority(Priority::First);
    second.manual_start = true;
    let second = scheduler.enqueue(second).unwrap();
    tokio::task::yield_now().await;
    assert!(scheduler.snapshot().active.is_empty());
    assert!(!first.try_start_with(|| Ok::<_, ()>(false)).unwrap());
    assert!(scheduler.snapshot().active.is_empty());
    assert!(!second.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    // A higher-ranked follower blocked by this head cannot reserve against the head: that is a FIFO deadlock.
    assert!(first.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    let permit = first.permit().await.unwrap();
    assert_eq!(permit.granted_units(), Some(2));
    assert!(!second.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    drop(permit);
    assert!(second.try_start_with(|| Ok::<_, ()>(true)).unwrap());
}

#[test]
fn conditional_start_failure_and_cancellation_never_claim_capacity() {
    let scheduler = Scheduler::new(SchedulerConfig::default()).unwrap();
    let mut request = Request::new("fault", Capability::new(Lane::Build, Access::Write)).workspace("workspace");
    request.manual_start = true;
    let ticket = scheduler.enqueue(request).unwrap();
    assert_eq!(ticket.try_start_with(|| Err::<bool, _>("pool-failure")), Err("pool-failure"));
    assert!(scheduler.snapshot().active.is_empty());
    assert!(ticket.cancel());
    assert!(!ticket.try_start_with(|| Ok::<_, ()>(true)).unwrap());
    assert!(scheduler.snapshot().active.is_empty());
}

/// One control slot, no reservations: the queue order alone decides who starts when the holder ends.
fn config() -> SchedulerConfig {
    SchedulerConfig { control_concurrency: 1, reservation_after_ms: None, ..SchedulerConfig::default() }
}

fn request(id: &str, priority: Priority) -> Request {
    Request::new(id, Capability::new(Lane::Control, Access::None)).priority(priority)
}

/// A scheduler on a manual clock, with `holder` running in the only slot.
struct Rig {
    scheduler: Scheduler,
    clock: ManualClock,
    live: HashMap<String, Ticket>,
    running: String,
}

impl Rig {
    fn new(cfg: SchedulerConfig) -> Self {
        let clock = ManualClock::new(1_000_000);
        let scheduler = Scheduler::with_clock(cfg, Arc::new(clock.clone())).expect("valid config");
        let mut rig = Self { scheduler, clock, live: HashMap::new(), running: "holder".into() };
        let holder = rig.scheduler.try_acquire(request("holder", Priority::Batch)).expect("the slot is free");
        rig.live.insert("holder".into(), holder);
        rig
    }

    fn queue(&mut self, id: &str, priority: Priority) {
        let ticket = self.scheduler.enqueue(request(id, priority)).expect("unique id");
        self.live.insert(id.into(), ticket);
    }

    fn wait(&self, ms: u64) {
        self.clock.advance(ms);
    }

    /// Ends the running job and returns the id the scheduler admits in its place.
    fn finish_running(&mut self) -> Option<String> {
        drop(self.live.remove(&self.running));
        let next = self.scheduler.snapshot().active.first().map(|slot| slot.id.clone());
        if let Some(id) = &next {
            self.running = id.clone();
        }
        next
    }
}

#[test]
fn first_goes_before_a_lower_tier_that_has_waited_less_than_the_aging_threshold() {
    let mut rig = Rig::new(config());
    rig.queue("batch", Priority::Batch);
    rig.queue("interactive", Priority::Interactive);
    rig.wait(DEFAULT_AGING_PAST_SECOND_MS - 1);
    rig.queue("second", Priority::Second);
    rig.queue("first", Priority::First);
    assert_eq!(rig.finish_running().as_deref(), Some("first"));
    assert_eq!(rig.finish_running().as_deref(), Some("second"));
    assert_eq!(rig.finish_running().as_deref(), Some("interactive"));
    assert_eq!(rig.finish_running().as_deref(), Some("batch"));
}

#[test]
fn workspace_commands_wait_in_arrival_order_across_priorities() {
    let scheduler =
        Scheduler::with_clock(SchedulerConfig { build_concurrency: 3, reservation_after_ms: None, ..SchedulerConfig::default() }, Arc::new(ManualClock::new(1_000_000))).expect("valid config");
    let request = |id, priority| Request::new(id, Capability::new(Lane::Build, Access::Write)).workspace("workspace-a").exclusive(["workspace:repo#workspace-a".to_owned()]).priority(priority);
    let holder = scheduler.try_acquire(request("holder", Priority::Batch)).expect("workspace is free");
    let _earlier = scheduler.enqueue(request("earlier", Priority::Batch)).expect("earlier queued");
    let _later = scheduler.enqueue(request("later", Priority::First)).expect("later queued");
    drop(holder);
    let active = scheduler.snapshot().active.into_iter().map(|slot| slot.id).collect::<Vec<_>>();
    assert_eq!(active, ["earlier"], "a higher-priority command must not jump its workspace queue");
}

#[test]
fn quiet_holder_can_pass_an_earlier_held_workspace_ticket() {
    let scheduler = Scheduler::with_clock(SchedulerConfig::default(), Arc::new(ManualClock::new(1_000_000))).expect("valid config");
    scheduler.set_quiet_gate(Some("owner"));
    let request = |id| Request::new(id, Capability::new(Lane::Build, Access::Write)).workspace("workspace-a").exclusive(["workspace:repo#workspace-a".to_owned()]);
    let _held = scheduler.enqueue(request("held")).expect("held ticket queued");
    let _owner = scheduler.try_acquire(request("owner").quiet_lease(Some("owner".to_owned()))).expect("quiet owner starts");
    assert_eq!(scheduler.snapshot().active[0].id, "owner");
}

#[test]
fn a_lower_tier_past_the_second_threshold_goes_before_fresh_second_work_but_not_before_first() {
    let mut rig = Rig::new(config());
    rig.queue("batch", Priority::Batch);
    rig.wait(DEFAULT_AGING_PAST_SECOND_MS);
    rig.queue("second", Priority::Second);
    rig.queue("first", Priority::First);
    assert_eq!(rig.finish_running().as_deref(), Some("first"));
    assert_eq!(rig.finish_running().as_deref(), Some("batch"));
    assert_eq!(rig.finish_running().as_deref(), Some("second"));
}

#[test]
fn a_lower_tier_past_the_first_threshold_goes_before_fresh_first_work() {
    let mut rig = Rig::new(config());
    rig.queue("batch", Priority::Batch);
    rig.wait(DEFAULT_AGING_PAST_FIRST_MS);
    rig.queue("second", Priority::Second);
    rig.queue("first", Priority::First);
    assert_eq!(rig.finish_running().as_deref(), Some("batch"));
    assert_eq!(rig.finish_running().as_deref(), Some("first"));
    assert_eq!(rig.finish_running().as_deref(), Some("second"));
}

#[test]
fn a_second_that_waited_past_the_first_threshold_goes_before_fresh_first_work() {
    let mut rig = Rig::new(config());
    rig.queue("second", Priority::Second);
    rig.wait(DEFAULT_AGING_PAST_FIRST_MS);
    rig.queue("first", Priority::First);
    assert_eq!(rig.finish_running().as_deref(), Some("second"));
    assert_eq!(rig.finish_running().as_deref(), Some("first"));
}

/// A new First job arrives every time the running one ends, for as long as it takes. Returns the minutes the batch job
/// waited before it started, or `None` when it had not started after `rounds` jobs of five minutes each.
fn minutes_a_batch_job_waits_behind_a_stream_of_first_work(cfg: SchedulerConfig, rounds: u32) -> Option<u64> {
    let mut rig = Rig::new(cfg);
    let queued_at = rig.clock.now_ms();
    rig.queue("batch", Priority::Batch);
    for round in 0..rounds {
        rig.queue(&format!("first-{round}"), Priority::First);
        rig.wait(5 * MINUTE);
        if rig.finish_running().as_deref() == Some("batch") {
            return Some((rig.clock.now_ms() - queued_at) / MINUTE);
        }
    }
    None
}

#[test]
fn a_stream_of_first_work_starves_a_batch_job_for_no_longer_than_the_first_threshold() {
    // Started by a release at the first 5-minute boundary at or past the threshold.
    let waited = minutes_a_batch_job_waits_behind_a_stream_of_first_work(config(), 100).expect("the batch job starts");
    let threshold = DEFAULT_AGING_PAST_FIRST_MS / MINUTE;
    assert!(waited >= threshold, "it waited {waited} minutes, less than the {threshold}-minute threshold");
    assert!(waited <= threshold + 5, "it waited {waited} minutes, more than one job past the {threshold}-minute threshold");
}

#[test]
fn a_stream_of_first_work_starves_a_batch_job_without_bound_when_aging_is_off() {
    let cfg = SchedulerConfig { aging_past_second_ms: None, aging_past_first_ms: None, ..config() };
    assert_eq!(minutes_a_batch_job_waits_behind_a_stream_of_first_work(cfg, 100), None);
}

#[test]
fn a_shorter_configured_threshold_ends_the_starvation_sooner() {
    let cfg = SchedulerConfig { aging_past_second_ms: Some(2 * MINUTE), aging_past_first_ms: Some(10 * MINUTE), ..config() };
    assert_eq!(minutes_a_batch_job_waits_behind_a_stream_of_first_work(cfg, 100), Some(10));
}

#[test]
fn aged_tickets_start_longest_wait_first_and_arrival_breaks_a_tie() {
    let mut rig = Rig::new(config());
    rig.queue("a", Priority::Batch);
    rig.queue("b", Priority::Installer);
    rig.queue("c", Priority::Second);
    rig.wait(MINUTE);
    rig.queue("d", Priority::Batch);
    rig.wait(DEFAULT_AGING_PAST_FIRST_MS);
    rig.queue("fresh-first", Priority::First);
    // a, b and c share an arrival instant and tie on age: arrival order. d waited a minute less. All four are ahead of
    // the fresh First job, which has no wait.
    for expected in ["a", "b", "c", "d", "fresh-first"] {
        assert_eq!(rig.finish_running().as_deref(), Some(expected));
    }
}

#[test]
fn the_order_does_not_change_between_drains() {
    let mut rig = Rig::new(config());
    for (id, priority) in [("a", Priority::Batch), ("b", Priority::Interactive), ("c", Priority::Second), ("d", Priority::First)] {
        rig.queue(id, priority);
        rig.wait(MINUTE);
    }
    let before = rig.scheduler.queue_view().into_iter().map(|view| view.id).collect::<Vec<_>>();
    rig.scheduler.reemit_queued_heartbeats();
    let after = rig.scheduler.queue_view().into_iter().map(|view| view.id).collect::<Vec<_>>();
    assert_eq!(before, after);
    // Re-ranking at the same instant is stable: the ranked order is the same twice, and equal scores keep arrival order.
    let core = lock(&rig.scheduler.shared.core);
    let order = |core: &Core| core.ranked(&rig.scheduler.shared.cfg, rig.clock.now_ms()).into_iter().map(|idx| core.queue[idx].id.clone()).collect::<Vec<_>>();
    assert_eq!(order(&core), order(&core));
    // a (Batch, 4 minutes: 8 points) and b (Interactive, 3 minutes: 2 + 6 points) tie, so arrival order puts a first.
    assert_eq!(order(&core), ["d", "c", "a", "b"]);
}

#[test]
fn rank_never_falls_as_a_ticket_waits_and_never_ranks_a_lower_tier_above_a_higher_one_below_the_thresholds() {
    let cfg = config();
    for priority in [Priority::Batch, Priority::Installer, Priority::Interactive, Priority::Second, Priority::First] {
        let mut last = 0;
        for waited in (0..=DEFAULT_AGING_PAST_FIRST_MS + 4 * MINUTE).step_by(5_000) {
            let now = rank(&cfg, priority, waited);
            assert!(now >= last, "{priority:?} fell from {last} to {now} at {waited} ms");
            last = now;
        }
    }
    let just_short = DEFAULT_AGING_PAST_SECOND_MS - 1;
    assert!(rank(&cfg, Priority::Second, 0) > rank(&cfg, Priority::Interactive, just_short));
    assert!(rank(&cfg, Priority::First, 0) > rank(&cfg, Priority::Second, DEFAULT_AGING_PAST_FIRST_MS - 1));
}

#[test]
fn aging_thresholds_are_validated() {
    let zero = SchedulerConfig { aging_past_second_ms: Some(0), ..SchedulerConfig::default() };
    assert!(Scheduler::new(zero).is_err());
    let inverted = SchedulerConfig { aging_past_second_ms: Some(10 * MINUTE), aging_past_first_ms: Some(MINUTE), ..SchedulerConfig::default() };
    assert!(Scheduler::new(inverted).is_err());
    let off = SchedulerConfig { aging_past_second_ms: None, aging_past_first_ms: None, ..SchedulerConfig::default() };
    assert!(Scheduler::new(off).is_ok());
}

/// Pulse 92f50eba on the Dell: a reserved ticket blocked only by its own workspace's holder must not hold another
/// workspace's root out of the build lane's free slot, and it still starts the moment its workspace frees.
#[test]
fn a_reservation_waiting_on_its_own_workspace_does_not_hold_other_workspaces_out_of_the_lane() {
    let clock = Arc::new(ManualClock::new(1_000_000));
    let scheduler = Scheduler::with_clock(SchedulerConfig { build_concurrency: 2, ..SchedulerConfig::default() }, clock.clone()).expect("valid config");
    let request = |id: &str, workspace: &str| Request::new(id, Capability::new(Lane::Build, Access::Write)).workspace(workspace).exclusive([format!("workspace:repo#{workspace}")]);
    let holder = scheduler.try_acquire(request("a-running", "a")).expect("workspace a is free");
    let _waiting = scheduler.enqueue(request("a-waiting", "a")).expect("queued behind its workspace");
    clock.advance(DEFAULT_RESERVATION_AFTER_MS + 1);
    let _other = scheduler.enqueue(request("b-first", "b")).expect("queued");
    let active = |s: &Scheduler| {
        let mut ids = s.snapshot().active.into_iter().map(|slot| slot.id).collect::<Vec<_>>();
        ids.sort();
        ids
    };
    assert_eq!(active(&scheduler), ["a-running", "b-first"], "workspace b takes the free build slot beside workspace a");
    drop(holder);
    assert_eq!(active(&scheduler), ["a-waiting", "b-first"], "the reserved ticket starts as soon as its workspace frees");
}
