//! In-memory job record. Output history is bounded by event count and bytes,
//! and bytes are accounted incrementally (architecture section 14, item 2).

use rustright_core::ProcessIdentity;
use rustright_policy::CommandClassification;
use rustright_state::ThinState;
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, VecDeque};
use tokio::sync::mpsc::Sender;
use tokio::sync::watch;

/// What the scheduler did with one root, kept apart from what happened after its permit so a long
/// `queueMs` can be attributed: waiting for admission, or preparing to spawn.
#[derive(Debug, Clone, Default)]
pub struct SchedulerEvidence {
    /// First moment the root asked the scheduler for a permit.
    pub entered_at: Option<u64>,
    /// When the (last) permit was granted.
    pub permit_at: Option<u64>,
    /// Requested compile-budget units (`min`, `preferred`); `None` only for an uncosted root. A warm root in the cheap pool is charged its warm plan (Step 1B).
    pub cost: Option<(u32, u32)>,
    pub granted_units: Option<u32>,
    /// Cargo `--jobs` the grant was turned into, for a flexible build root.
    pub granted_jobs: Option<u32>,
    /// Active holders and reserved tickets that held the root back while it waited (`{id, reason}`).
    pub blockers: Vec<Value>,
    /// Permits released and re-requested because the workspace key moved while the root waited.
    pub reacquired: u32,
    /// For a root `check`/`clippy`: whether it was admitted as warm analysis (the flexible 2 to `cargoBuildJobs`
    /// range, low priority) and the warmth verdict's reason. `None` for every other root.
    pub warm_analysis: Option<(bool, &'static str)>,
    /// The quiet lease the (last) permit was granted under: set only when the root named the lease that held the
    /// scheduler's gate at that moment, so a receipt proves the run happened inside the quiet window. `None` otherwise.
    pub quiet_lease: Option<String>,
    /// B03/B04: when the root's permit was released ahead of its receipt (the tree proven gone, the cache sampled). `None` for a root that held the permit
    /// until `finish` ended (its finish hashes build outputs), for one never granted a permit, and for a nested job.
    pub permit_released_at: Option<u64>,
}

impl SchedulerEvidence {
    /// Receipt and event form. `started_at` is when the process was released to run.
    pub fn to_json(&self, started_at: Option<u64>, iso: impl Fn(u64) -> String) -> Value {
        let wait_ms = self.entered_at.zip(self.permit_at).map(|(entered, permit)| permit.saturating_sub(entered));
        let prepare_ms = self.permit_at.zip(started_at).map(|(permit, start)| start.saturating_sub(permit));
        json!({
            "enteredAt": self.entered_at.map(&iso),
            "permitGrantedAt": self.permit_at.map(&iso),
            "spawnedAt": started_at.map(&iso),
            "schedulerWaitMs": wait_ms,
            "postPermitPrepareMs": prepare_ms,
            "cost": self.cost.map(|(min, preferred)| json!({ "min": min, "preferred": preferred })),
            "grantedUnits": self.granted_units,
            "grantedJobs": self.granted_jobs,
            "blockers": self.blockers,
            "reacquired": self.reacquired,
            "warmAnalysis": self.warm_analysis.map(|(warm, reason)| json!({ "warm": warm, "reason": reason })),
            "quietLease": self.quiet_lease,
            "permitReleasedAt": self.permit_released_at.map(&iso),
        })
    }
}

pub const HISTORY_EVENT_LIMIT: usize = 512;
/// Events one watcher may have queued and unread (issue #18). A watcher that falls this far behind is detached
/// (it can WATCH again and replay history) instead of letting its queue grow without bound.
pub const WATCHER_QUEUE_EVENTS: usize = 1024;
pub const DEFAULT_OUTPUT_BYTES: usize = 8 * 1024 * 1024;
pub const DEFAULT_HEAD_BYTES: usize = 16 * 1024;
pub const DEFAULT_TAIL_BYTES: usize = 16 * 1024;

/// What the survivor scans of a root job found (`docs/contracts/attested-runs.md`, `descendants`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SurvivorScan {
    NotRun,
    Clean,
    Escaped,
    Failed,
    /// Processes carrying the job's marker outlived its root, and the broker stopped every one of them and saw each gone. The receipt
    /// still reports them (`descendants`: escaped, with the rows), but the job's tree is stopped: the snapshot is verified and the
    /// broker stays open (a build that leaves a background process behind must not fail a compile that passed, nor close the broker).
    Stopped,
}

impl SurvivorScan {
    /// Whether the scans leave nothing of the job running: none found, or every one found was stopped and seen gone.
    pub fn tree_stopped(self) -> bool {
        matches!(self, Self::Clean | Self::Stopped)
    }
}

/// What a scan that found survivors leaves the job with. `Stopped` only when every row was stopped and seen gone; a row the broker did
/// not stop (it predates the job, or is protected) or could not see gone keeps `Escaped`. An earlier `Escaped` is never downgraded.
pub fn survivor_outcome(prior: SurvivorScan, rows: &[serde_json::Value]) -> SurvivorScan {
    let all_gone = !rows.is_empty() && rows.iter().all(|row| row.pointer("/stopped/gone") == Some(&serde_json::Value::Bool(true)));
    if all_gone && prior != SurvivorScan::Escaped {
        SurvivorScan::Stopped
    } else {
        SurvivorScan::Escaped
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum JobState {
    Queued,
    Running,
    Resident,
    Succeeded,
    Failed,
    Cancelled,
    TimedOut,
    Rejected,
}

impl JobState {
    pub fn wire(self) -> &'static str {
        match self {
            Self::Queued => "QUEUED",
            Self::Running => "RUNNING",
            Self::Resident => "RESIDENT",
            Self::Succeeded => "SUCCEEDED",
            Self::Failed => "FAILED",
            Self::Cancelled => "CANCELLED",
            Self::TimedOut => "TIMED_OUT",
            Self::Rejected => "REJECTED",
        }
    }

    pub fn is_terminal(self) -> bool {
        matches!(self, Self::Succeeded | Self::Failed | Self::Cancelled | Self::TimedOut | Self::Rejected)
    }
}

/// Most of a job's output a log file may hold. Past it the file stops growing and says so.
pub const OUTPUT_LOG_CAP_BYTES: u64 = 256 * 1024 * 1024;

/// A job's complete output, appended to one file as it arrives: stdout and stderr in arrival order, as the
/// client saw them. The receipt keeps a head and a tail window; a failing run with many errors loses the
/// middle there, and this file has it. Opened on the first byte, so a silent job leaves no file. A file that
/// cannot be opened or written is given up on quietly: the job's result never depends on it.
#[derive(Debug, Default)]
pub struct OutputLog {
    path: Option<std::path::PathBuf>,
    file: Option<std::fs::File>,
    written: u64,
    truncated: bool,
}

impl OutputLog {
    /// Names the file. Nothing is created until output arrives.
    pub fn at(path: std::path::PathBuf) -> Self {
        Self { path: Some(path), file: None, written: 0, truncated: false }
    }

    fn append(&mut self, data: &[u8]) {
        use std::io::Write;
        let Some(path) = self.path.clone() else { return };
        if self.truncated || data.is_empty() {
            return;
        }
        if self.file.is_none() {
            if let Some(parent) = path.parent() {
                let _ = std::fs::create_dir_all(parent);
            }
            match std::fs::OpenOptions::new().create(true).append(true).open(&path) {
                Ok(file) => self.file = Some(file),
                Err(_) => {
                    self.path = None;
                    return;
                }
            }
        }
        let room = OUTPUT_LOG_CAP_BYTES.saturating_sub(self.written);
        let take = (room.min(data.len() as u64)) as usize;
        let Some(file) = self.file.as_mut() else { return };
        if file.write_all(&data[..take]).is_err() {
            self.path = None;
            self.file = None;
            return;
        }
        self.written += take as u64;
        if take < data.len() {
            self.truncated = true;
        }
    }

    /// Lets go of the file when the job ends: an ended job stays in the job table, and its open handle would stay with it
    /// (65 on the Mac, 2026-11-07). Late output reopens the file in append mode.
    pub fn close(&mut self) {
        self.file = None;
    }

    /// `{path, bytes, truncated}` once something has been written.
    fn describe(&self) -> Option<Value> {
        let path = self.path.as_ref().filter(|_| self.written > 0)?;
        Some(json!({ "path": path.to_string_lossy(), "bytes": self.written, "truncated": self.truncated }))
    }
}

pub struct Job {
    pub id: String,
    pub shim: String,
    pub invoke_argv: Vec<String>,
    pub command: String,
    pub execution_cwd: String,
    pub workspace_root: Option<String>,
    pub repository_root: Option<String>,
    pub capability: CommandClassification,
    pub priority: &'static str,
    pub lane: &'static str,
    pub coalescing_key: Option<String>,
    /// Exclusive classes this root declared and holds while it runs.
    pub exclusive: Vec<String>,
    /// The quiet lease this root names (`RUSTRIGHT_QUIET_LEASE`); the scheduler starts it while that lease holds the gate.
    pub quiet_lease: Option<String>,
    /// The request required a warm target (`RUSTRIGHT_REQUIRE_WARM=1`): a root compile is refused before spawn when cold.
    pub require_warm: bool,
    /// The verdict a `require_warm` root compile was judged by at START (`{warm, reason, generation}`), warm or not.
    pub warmth_at_start: Option<Value>,
    /// Processes found still alive after the job ended, by its environment marker. Reported, never killed.
    pub survivors: Vec<serde_json::Value>,
    /// Outcome of the survivor scans across attempts; never moves back towards `Clean`.
    pub survivor_scan: SurvivorScan,
    /// The workspace the request carried (the caller's cwd), which the request digest binds.
    pub submitted_workspace: Option<String>,
    /// The argument vector exactly as the request carried it, before any broker rewrite.
    pub requested_argv: Vec<String>,
    /// Each rewrite the broker applied between `requested_argv` and the argument vector it ran.
    pub transformations: Vec<serde_json::Value>,
    /// Attested request (`docs/contracts/attested-runs.md`): what the caller sent and the digest of its core.
    pub attestation: Option<rustright_protocol::attestation::Attestation>,
    pub request_digest: Option<String>,
    /// The validated copied-input boundary, when the attestation carried a manifest.
    pub boundary: Option<rustright_policy::input_boundary::BoundarySpec>,
    /// The declared output roots as pinned at START (canonical path and the identity of every component); empty before START.
    pub output_pins: Vec<rustright_policy::input_boundary::OutputRootPin>,
    /// The registered adapter this root runs, for shim `adapter`.
    pub adapter: Option<(String, rustright_policy::adapter::AdapterSpec)>,
    /// The launcher the broker verified and spawned: `{path, sha256, kind, script?}`.
    pub executable: Option<serde_json::Value>,
    /// What holds this root before it joins the scheduler queue (a host condition, not another job).
    pub hold: Option<serde_json::Value>,
    /// B02: the queue deadline passed while this root waited behind its own app, and the one `QUEUE_DEADLINE_EXTENDED` event was published.
    pub queue_deadline_extended: bool,
    /// B02: when (broker clock, ms) a deadline look last found this root waiting behind its own app. The queue deadline then counts from
    /// here, so a root is not dropped in the moments after its app's holder ends and before a lane slot frees.
    pub queue_own_app_wait_at: Option<u64>,
    pub coalesced_clients: u64,
    /// Set for a fire-and-forget `SUBMIT` that did not ask to be cancelled with its clients: nobody is
    /// expected to stay attached, so the last watcher leaving does not cancel it. Every other root is
    /// cancelled when its last attached client disconnects.
    pub outlives_clients: bool,
    /// The job's Rust target: its first, when it names several.
    pub target_triple: Option<String>,
    /// Every Rust target the job builds for, each once in the order named. More than one only for a root `cargo check` or `cargo clippy`
    /// (one cargo process type-checks every target; GATE-CONTRACT NN42). Empty when `target_triple` is `None`.
    pub target_triples: Vec<String>,
    pub request_environment: BTreeMap<String, String>,
    /// The root `cargo doc` / `cargo rustdoc` named `RUSTDOCFLAGS=-D warnings`, the one admitted value: the job runs with it (receipt transformation `rustdoc-deny-warnings`).
    pub rustdoc_deny_warnings: bool,
    /// Declared test variables forwarded by the client (the repository's `forwardEnv` names in `.rustright/broker.json`).
    pub test_environment: BTreeMap<String, String>,
    /// The names of `test_environment` the host's `buildRules.forwardTestEnv` admitted (receipt `forwardedEnv`).
    pub forwarded_env: Vec<String>,
    /// Environment names that never reached the job (BR5/BR19 `environment.dropped`), sorted: those the broker removed from a delegated nested
    /// compiler request, and the caller variables the client named as not forwarded. A root's request environment is never silently trimmed.
    pub dropped_env: Vec<String>,
    pub(in crate::job_service) gate_binding: Option<super::service::gate_admission::GateBinding>,
    /// Nested child admission ledger for root shutdown & late-child refusal.
    pub(super) nested_children: Vec<Value>,
    /// Position of each listed child in `nested_children`, by request id: a child's terminal row replaces its admission row without a scan.
    pub(super) nested_index: std::collections::HashMap<String, usize>,
    /// Set when root finalization starts; later nested children are refused.
    pub(super) nested_sealed: bool,
    /// Adoption discovery time spent resolving the workspace before the permit (receipt `discoveryMs`).
    pub discovery_ms: u64,
    /// Cargo is blocked on a file lock another process holds: `(step, since ms)`. While set the job's phase is
    /// `WAITING_ON_LOCK` and the stall watchdog does not count the time (issue #85).
    pub lock_wait: Option<(&'static str, u64)>,
    /// Lock-wait time already ended, in ms; the receipt's `lockWaitMs` adds any wait still open.
    pub lock_wait_ms: u64,
    /// Jobs that may hold the lock this job is waiting on (#92), refreshed while it waits. Empty when it is
    /// not waiting, or when no live broker job could hold it (see `lock_wait_log`'s `unattributed`).
    pub lock_holders: Vec<Value>,
    /// One entry per distinct lock and holder set seen during lock waits (`{step, atMs, holders, unattributed}`),
    /// bounded; the receipt's `lockWaits`.
    pub lock_wait_log: Vec<Value>,
    /// The current wait already has an entry in `lock_wait_log`.
    pub lock_wait_logged: bool,
    /// The job's process tree was not verified gone when the job ended, or was still alive after it: it may
    /// still hold a cargo lock, so a job waiting on that lock names it as a possible holder.
    pub tree_unreaped: bool,
    /// This job is why admission is closed: it ended with its tree unproven and set `recovered` false. Only such a job has to be proven gone
    /// for the broker to reopen, and only such a job is kept in the job table past the retained bound until it is; any other job with an
    /// unproven tree neither closed the broker nor keeps it closed.
    pub closed_admission: bool,
    /// Output bytes the bounded process-event queue dropped (issue #18) and whether `OUTPUT_TRUNCATED` was published.
    pub output_dropped_bytes: u64,
    pub output_truncated_reported: bool,
    /// Effective write locations (variable to path), recorded in the receipt (`writeLocations`).
    pub write_locations: BTreeMap<String, String>,
    /// The repository this root claims under the one-build-per-repository rule.
    pub build_repository: Option<String>,
    /// The run this root belongs to (the request's `run`, else the job's own id); `None` for a nested job. Roots of
    /// one repository remain diagnostics of their caller; scheduling never supersedes another run.
    pub run: Option<String>,
    /// The checkout's `origin` as `owner/name` (root jobs): what tiers and owner promotions (#103) match on.
    pub origin: Option<String>,
    /// A read-only observation (locked `metadata`/`tree`, `metadata --no-deps`) admitted from a non-primary checkout
    /// (rustright#138). It holds no managed workspace state: `<external>/rightkit-build-control/ws` gains nothing for it
    /// (no identity, generation, active-writer marker, warmth, rotation or last-good-build record), so
    /// [`Job::state_root`] is `None` and every state call keyed by it is skipped.
    pub state_free: bool,
    /// How long the snapshot START bind and the after-exit re-verification took (receipt `timingsMs.bind` and
    /// `timingsMs.afterExitBind`); `None` for a job without a snapshot binding, or before that step ran.
    pub bind_ms: Option<u64>,
    pub after_exit_bind_ms: Option<u64>,
    pub observed_environment: BTreeMap<String, String>,
    pub scheduler: SchedulerEvidence,
    /// Finer than `state`: `QUEUED` (waiting for a permit), `PREPARING` (permit held, cache admission),
    /// `RUNNING`, then `FINALIZING` (tree cleanup, cache measurement, snapshot proof & receipt).
    pub phase: &'static str,
    /// What the job is doing inside its phase: `ownership-scan`, `workspace-resolve`, `scheduler-queue` while
    /// QUEUED; `storage-floor`, `cache-prepare`, `native-prepare`,
    /// `spawn`, `ownership-persist` while PREPARING; `running` while RUNNING, from the moment the process is
    /// released; `process-exit`, `cache-finish`, `evidence`, `receipt` while FINALIZING.
    pub step: &'static str,
    /// Each step entered and when (`now` ms), oldest first: the receipt's timeline of where a job's time went.
    pub step_log: Vec<(&'static str, u64)>,
    /// The cache admission this job holds, released when the job ends (measured on the normal path).
    pub cache_prepared: Option<rustright_cache::Prepared>,
    /// Peak resident memory of the process tree over all samples (physical footprint, or committed bytes on
    /// Windows), `None` until a sample reads it.
    pub peak_memory_bytes: Option<u64>,
    /// Resource samples taken, and the period between them.
    pub memory_samples: u64,
    pub sample_every_ms: u64,
    /// Of `memory_samples`, those taken in the job's fast phase, and that phase's interval and length (`0` when the job had none): see `sampling`.
    pub fast_samples: u64,
    pub fast_sample_every_ms: u64,
    pub fast_sample_window_ms: u64,
    /// Key of this root in the observed-peaks table, set when it is admitted.
    pub observed_key: Option<String>,
    /// The coarse (workspace, class, profile) key the same peak is folded into, and how the admission figure was found (GB-88).
    pub observed_coarse_key: Option<String>,
    pub memory_fidelity: Option<super::observed_peaks::Fidelity>,
    /// Last scheduler heartbeat published to watchers, so an unchanged queue state is not repeated.
    pub last_heartbeat: Option<(usize, Vec<Value>)>,
    /// The prebuilt OpenSSL record for a root compile (`{openssl: {...}}`).
    pub native: Option<serde_json::Value>,
    pub state: JobState,
    pub submitted_at: u64,
    pub admission_seq: u64,
    pub started_at: Option<u64>,
    pub resident_at: Option<u64>,
    pub terminal_at: Option<u64>,
    pub generation: Option<u32>,
    pub cancel_reason: Option<String>,
    /// Typed cancel reason recorded in the receipt and lifecycle log.
    pub cancel_kind: Option<&'static str>,
    /// `scheduler.priorityTiers` tier of the job's repository: `Some(1)` or `Some(2)`; `None` when untiered.
    pub tier: Option<u8>,
    pub cancel_provenance: Option<&'static str>,
    /// B04: the moment the root's process ended, and the moments after it the tree was proven reaped and the cache sampled (receipt `afterExitMs`).
    pub process_exit_at: Option<u64>,
    pub reap_proof_at: Option<u64>,
    pub cache_finish_at: Option<u64>,
    /// B03: the toolchain identity read before the permit was released, for the receipt to name (the permit excludes a toolchain write while it is held).
    pub toolchain_identity_early: Option<Result<String, String>>,
    /// B03: what an attested root's receipt hashes from the build's files (the input boundary verdict, the output digests, a compile-only test
    /// run's executables), read before the permit was released: the app's next job rewrites those files, so the receipt names them as read here.
    pub early_boundary: Option<Value>,
    pub early_outputs: Option<(Value, Option<String>)>,
    pub early_test_executables: Option<(Value, Option<String>)>,
    /// B01: who or what asked for the cancel that took effect: `{kind: "client" | "broker", detail, ...}` (see `requester_for`). Recorded with the cancel, never later.
    pub cancel_requester: Option<Value>,
    pub cancel_requests: Vec<Value>,
    /// E2E L5-03: the first cancel request that arrived once the job's outcome was sealed (it was FINALIZING: its process gone) and no earlier cancel had
    /// been recorded: `{requestedAt, step, source}`. The receipt reports it as `lateCancelRequest`, never as a `cancellation` (the job was not cancelled).
    pub(super) late_cancel: Option<Value>,
    /// E2E L5-03: the receipt has been read for its last facts; a cancel after this can no longer be recorded in it, so it is refused as for a finished job.
    pub(super) receipt_sealed: bool,
    /// One live terminal writer. Its channel closes if that writer returns, panics or is dropped.
    pub(super) finish_owner: Option<watch::Receiver<()>>,
    pub cancel_tx: watch::Sender<bool>,
    pub last_output_at: Option<u64>,
    pub output_bytes: u64,
    pub output_digest: Sha256,
    pub output_head: Vec<u8>,
    pub output_tail: Vec<u8>,
    /// The job's whole output on disk (the receipt keeps only a head and a tail window).
    pub output_log: OutputLog,
    /// The job's stdout alone on disk, in order (GB-100). The whole-output log takes both streams chunk by chunk, so an error line can sit
    /// inside a Cargo JSON record there; a reader that judges crates from the records reads this one.
    pub stdout_log: OutputLog,
    /// Every stdout byte the job produced: equal to the stdout log's bytes exactly when that log is whole.
    pub stdout_bytes: u64,
    pub output_limit: usize,
    pub head_limit: usize,
    pub tail_limit: usize,
    pub history: VecDeque<Value>,
    pub history_bytes: usize,
    pub subscribers: Vec<Sender<Value>>,
    pub terminal: Option<Value>,
    pub stalled_at: Option<u64>,
    /// E2E L2-03: when the watchdog first saw the root process gone while its output was still draining (a descendant
    /// held the pipes open). A test run that already ended is never capped.
    pub root_exited_at: Option<u64>,
    /// ADR-0002: how a costed root's units went during its Cargo lock waits, over all its attempts. `None` for a
    /// nested or uncosted job.
    pub lock_wait_units: Option<LockWaitUnits>,
    /// When this attempt's compile finished (Cargo's `Finished`, first seen); `None` while it compiles. Tracked for every
    /// costed or capped root: a lock wait after it is a nested Cargo the tests started and never lends (Sage C3).
    pub compile_finished_at: Option<u64>,
    pub process_ownership: Option<Value>,
    /// A spawn began but neither a usable identity nor proof that no tree remains was returned.
    pub spawn_unconfirmed: bool,
    pub cache_result_hint: Option<Value>,
    /// Capability token shared with delegated children of this root.
    pub root_token: String,
    /// Admitted root this request was delegated from.
    pub parent_id: Option<String>,
    /// A nested cargo build's target directory: a fixed subdirectory of its parent's workspace target
    /// (never a new workspace entry). Recorded in the receipt with `nestedOf`.
    pub nested_target: Option<String>,
    /// Delegated children rolled up into this root.
    pub compiler_children: Vec<String>,
    /// Delegated compiler round trips.
    pub compiler_round_trips: u64,
    /// Broker time spent in delegated children.
    pub compiler_broker_ms: u64,
    /// Runtime environment this job ran with; nested children inherit it.
    pub execution_environment: BTreeMap<String, String>,
    /// The kernel resource coalition of the job's roots, read at the first spawn (macOS; rustright#186 decision 2).
    pub job_coalition: Option<u64>,
    /// Per package and target counts of the JSON stream: the receipt's `attribution` (roots that request JSON).
    pub attribution: Option<super::cargo_output::Attribution>,
    /// The request retried once after an index refresh.
    pub index_refresh_retried: bool,
    /// Quiet-root confirmation window in progress.
    pub stall_probe: Option<StallProbe>,
    /// Tree CPU at the previous sample.
    pub stall_last_cpu_ms: Option<u64>,
    /// When the stall watchdog first could not observe the tree's CPU while the root was quiet (GB-81); cleared once a sample is known again.
    pub stall_unobservable_since: Option<u64>,
    /// Latest normalised resource snapshot of the tree.
    pub process_resources: Value,
    /// Registry token for `cargo login`, held until the first spawn writes it to stdin. Never serialised.
    pub credential: Option<String>,
}

/// Most distinct lock-wait holder sets a receipt keeps (`lockWaits`); the oldest drop first.
pub const MAX_LOCK_WAIT_LOG: usize = 16;

/// A job that may hold the lock another job waits on: the row to report, and the root process the broker
/// recorded for it so the OS can confirm it is still there.
#[derive(Debug, Clone)]
pub struct LockCandidate {
    pub row: Value,
    pub root: Option<ProcessIdentity>,
    pub tree_unreaped: bool,
}

/// One quiet-root confirmation sample: when it was taken and the tree's CPU then.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct StallProbe {
    pub at: u64,
    pub cpu_total_ms: Option<u64>,
}

impl Job {
    /// The root the state layer knows this job's workspace by: the checkout root.
    pub fn state_root(&self) -> Option<String> {
        if self.state_free {
            return None;
        }
        self.workspace_root.clone()
    }

    /// Enters `step` at `at` and records it in the timeline.
    pub fn enter_step(&mut self, step: &'static str, at: u64) {
        self.step = step;
        self.step_log.push((step, at));
    }

    /// Cargo reported a lock wait: the job is `WAITING_ON_LOCK`, naming the lock in its step. Returns true when
    /// a wait (or a different lock's wait) began, so the caller looks up what holds it (#92).
    pub fn begin_lock_wait(&mut self, step: &'static str, at: u64) -> bool {
        if self.state != JobState::Running {
            return false;
        }
        if self.lock_wait.map(|(current, _)| current) == Some(step) {
            return false;
        }
        let since = self.lock_wait.map_or(at, |(_, since)| since);
        self.lock_wait = Some((step, since));
        self.lock_holders.clear();
        self.lock_wait_logged = false;
        self.phase = "WAITING_ON_LOCK";
        self.enter_step(step, at);
        true
    }

    /// Ends any open lock wait, adding its time to `lock_wait_ms`; the phase is left to the caller.
    pub fn finish_lock_wait(&mut self, at: u64) {
        if let Some((_, since)) = self.lock_wait.take() {
            self.lock_wait_ms += at.saturating_sub(since);
        }
        self.lock_holders.clear();
        self.lock_wait_logged = false;
    }

    /// Output resumed after a lock wait: back to `RUNNING`.
    pub fn end_lock_wait(&mut self, at: u64) {
        if self.lock_wait.is_some() {
            self.finish_lock_wait(at);
            if self.state == JobState::Running {
                self.phase = "RUNNING";
                self.enter_step("running", at);
            }
        }
    }

    /// Records who may hold the lock this job is waiting on. The current list is replaced every time; the
    /// receipt log gains an entry only when the lock or the set of holder jobs differs from the last entry of
    /// this wait. Returns true when an entry was added. No holder is a result too (`unattributed`): no live
    /// broker job shares the lock, so it is held outside the broker's jobs or by a handle that outlived its job.
    pub fn record_lock_holders(&mut self, holders: Vec<Value>, at: u64) -> bool {
        let Some((step, _)) = self.lock_wait else {
            return false;
        };
        let ids = |rows: &[Value]| -> Vec<String> { rows.iter().filter_map(|row| row["jobId"].as_str().map(str::to_owned)).collect() };
        let unchanged = self.lock_wait_logged && self.lock_wait_log.last().is_some_and(|last| last["step"] == step && last["holders"].as_array().is_some_and(|rows| ids(rows) == ids(&holders)));
        let entry = json!({
            "step": step,
            "atMs": at.saturating_sub(self.submitted_at),
            "holders": holders,
            "unattributed": holders.is_empty(),
        });
        self.lock_holders = holders;
        if unchanged {
            return false;
        }
        if self.lock_wait_log.len() >= MAX_LOCK_WAIT_LOG {
            self.lock_wait_log.remove(0);
        }
        self.lock_wait_log.push(entry);
        self.lock_wait_logged = true;
        true
    }

    /// Whether this job may hold the lock another job's cargo is waiting on, as a row naming it. `step` is the
    /// waiter's lock step. Only a root job whose process the broker started can: a delegated compiler round
    /// trip runs no cargo. A package-cache wait is shared by every job with the waiter's `CARGO_HOME`, a build
    /// directory wait by jobs in the waiter's workspace. A live job counts unless it is itself waiting on that
    /// same lock; an ended job counts only while its tree was not verified gone. The caller still checks the
    /// recorded process against the OS ([`LockCandidate::root`]).
    pub fn lock_candidate(&self, step: &str, cargo_home: Option<&str>, workspace: Option<&str>, now: u64) -> Option<LockCandidate> {
        if self.parent_id.is_some() {
            return None;
        }
        let ownership = self.process_ownership.as_ref()?;
        let same_scope = if step == "waiting-on-build-directory-lock" {
            self.workspace_root.is_some() && self.workspace_root.as_deref() == workspace
        } else {
            self.execution_environment.get("CARGO_HOME").map(String::as_str) == cargo_home
        };
        if !same_scope {
            return None;
        }
        let ended = self.state.is_terminal();
        if ended && !self.tree_unreaped {
            return None;
        }
        if !ended && self.lock_wait.is_some_and(|(waiting_on, _)| waiting_on == step) {
            return None;
        }
        let root = ThinState::identity_of(Some(ownership));
        Some(LockCandidate {
            row: json!({
                "jobId": self.id,
                "command": self.command,
                "state": self.state.wire(),
                "phase": self.phase,
                "step": self.step,
                "pid": root.map(|identity| identity.pid),
                "runningMs": self.started_at.map(|started| now.saturating_sub(started)),
                "afterJob": ended,
                "treeUnreaped": self.tree_unreaped,
                "evidence": if step == "waiting-on-build-directory-lock" { "broker-job-same-workspace" } else { "broker-job-same-cargo-home" },
            }),
            root,
            tree_unreaped: self.tree_unreaped,
        })
    }

    /// ADR-0002: the open lock wait ends at `at` (output resumed, or the process is done). Closes its share of
    /// `lock_wait_units`. Returns true when the root was lending, so the caller reclaims the units. Call before
    /// [`Job::end_lock_wait`] or [`Job::finish_lock_wait`], which forget when the wait began.
    pub fn close_lock_wait_units(&mut self, at: u64) -> bool {
        let Some((_, since)) = self.lock_wait else {
            return false;
        };
        let after_compile = self.compile_finished_at.is_some_and(|finished| finished <= since);
        let Some(units) = self.lock_wait_units.as_mut() else {
            return false;
        };
        match units.lent_since.take() {
            Some(lent_at) => {
                units.lent_ms += at.saturating_sub(lent_at);
                true
            }
            None if after_compile => {
                units.held_after_compile_ms = units.held_after_compile_ms.max(at.saturating_sub(since));
                false
            }
            None => {
                units.held_ms = units.held_ms.max(at.saturating_sub(since));
                false
            }
        }
    }

    /// Total time spent waiting on a lock, including a wait still open at `now`.
    pub fn lock_wait_total_ms(&self, now: u64) -> u64 {
        self.lock_wait_ms + self.lock_wait.map_or(0, |(_, since)| now.saturating_sub(since))
    }

    #[allow(clippy::too_many_arguments)]
    pub fn new(id: String, shim: String, invoke_argv: Vec<String>, execution_cwd: String, capability: CommandClassification, submitted_at: u64, output_limit: usize) -> Self {
        let (cancel_tx, _rx) = watch::channel(false);
        let command = format!("{} {}", shim, invoke_argv.join(" "));
        Self {
            id,
            shim,
            command: command.trim().to_owned(),
            invoke_argv,
            execution_cwd,
            workspace_root: None,
            repository_root: None,
            capability,
            priority: "BATCH",
            lane: "CONTROL",
            coalescing_key: None,
            exclusive: Vec::new(),
            quiet_lease: None,
            require_warm: false,
            warmth_at_start: None,
            survivors: Vec::new(),
            survivor_scan: SurvivorScan::NotRun,
            submitted_workspace: None,
            requested_argv: Vec::new(),
            transformations: Vec::new(),
            attestation: None,
            request_digest: None,
            boundary: None,
            output_pins: Vec::new(),
            adapter: None,
            executable: None,
            hold: None,
            queue_deadline_extended: false,
            queue_own_app_wait_at: None,
            coalesced_clients: 0,
            outlives_clients: false,
            target_triple: None,
            target_triples: Vec::new(),
            request_environment: BTreeMap::new(),
            rustdoc_deny_warnings: false,
            test_environment: BTreeMap::new(),
            forwarded_env: Vec::new(),
            dropped_env: Vec::new(),
            discovery_ms: 0,
            lock_wait: None,
            lock_wait_ms: 0,
            output_dropped_bytes: 0,
            output_truncated_reported: false,
            write_locations: BTreeMap::new(),
            build_repository: None,
            run: None,
            origin: None,
            state_free: false,
            bind_ms: None,
            after_exit_bind_ms: None,
            observed_environment: BTreeMap::new(),
            scheduler: SchedulerEvidence::default(),
            phase: "QUEUED",
            step: "ownership-scan",
            step_log: vec![("ownership-scan", submitted_at)],
            cache_prepared: None,
            peak_memory_bytes: None,
            memory_samples: 0,
            sample_every_ms: 0,
            fast_samples: 0,
            fast_sample_every_ms: 0,
            fast_sample_window_ms: 0,
            observed_key: None,
            observed_coarse_key: None,
            memory_fidelity: None,
            last_heartbeat: None,
            native: None,
            state: JobState::Queued,
            submitted_at,
            admission_seq: 0,
            started_at: None,
            resident_at: None,
            terminal_at: None,
            generation: None,
            cancel_reason: None,
            cancel_kind: None,
            tier: None,
            cancel_provenance: None,
            cancel_requester: None,
            process_exit_at: None,
            reap_proof_at: None,
            cache_finish_at: None,
            toolchain_identity_early: None,
            early_boundary: None,
            early_outputs: None,
            early_test_executables: None,
            cancel_requests: Vec::new(),
            late_cancel: None,
            receipt_sealed: false,
            finish_owner: None,
            cancel_tx,
            last_output_at: None,
            output_bytes: 0,
            output_digest: Sha256::new(),
            output_head: Vec::new(),
            output_tail: Vec::new(),
            output_log: OutputLog::default(),
            stdout_log: OutputLog::default(),
            stdout_bytes: 0,
            output_limit,
            head_limit: DEFAULT_HEAD_BYTES,
            tail_limit: DEFAULT_TAIL_BYTES,
            history: VecDeque::new(),
            history_bytes: 0,
            subscribers: Vec::new(),
            terminal: None,
            stalled_at: None,
            root_exited_at: None,
            lock_wait_units: None,
            compile_finished_at: None,
            process_ownership: None,
            spawn_unconfirmed: false,
            cache_result_hint: None,
            root_token: String::new(),
            parent_id: None,
            nested_target: None,
            compiler_children: Vec::new(),
            compiler_round_trips: 0,
            compiler_broker_ms: 0,
            execution_environment: BTreeMap::new(),
            gate_binding: None,
            nested_children: Vec::new(),
            nested_index: std::collections::HashMap::new(),
            nested_sealed: false,
            job_coalition: None,
            attribution: None,
            index_refresh_retried: false,
            stall_probe: None,
            stall_unobservable_since: None,
            stall_last_cpu_ms: None,
            process_resources: Value::Null,
            credential: None,
            lock_holders: Vec::new(),
            lock_wait_log: Vec::new(),
            lock_wait_logged: false,
            tree_unreaped: false,
            closed_admission: false,
        }
    }

    pub fn is_live(&self) -> bool {
        !self.state.is_terminal()
    }

    /// Append an event to the bounded replay history and fan it out to watchers.
    /// Watchers whose channel closed are dropped.
    pub fn publish(&mut self, event: Value) {
        let bytes = serde_json::to_vec(&event).map(|v| v.len()).unwrap_or(0);
        while !self.history.is_empty() && (self.history.len() >= HISTORY_EVENT_LIMIT || self.history_bytes + bytes > self.output_limit) {
            if let Some(old) = self.history.pop_front() {
                self.history_bytes -= serde_json::to_vec(&old).map(|v| v.len()).unwrap_or(0);
            }
        }
        if bytes <= self.output_limit {
            self.history.push_back(event.clone());
            self.history_bytes += bytes;
        }
        // A closed watcher or one whose bounded queue is full is dropped; a full one sees the channel end and detaches.
        self.subscribers.retain(|tx| tx.try_send(event.clone()).is_ok());
    }

    /// Folds one reading of the process tree's resources in: the latest snapshot, the count (`fast` for a reading of the job's fast phase) and the
    /// largest memory reading of the run. An unavailable reading counts and is never a zero peak.
    pub fn record_resources(&mut self, resources: Value, fast: bool) {
        if let Some(bytes) = super::sampling::peak_of(&resources) {
            self.peak_memory_bytes = Some(self.peak_memory_bytes.unwrap_or(0).max(bytes));
        }
        self.memory_samples += 1;
        if fast {
            self.fast_samples += 1;
        }
        self.process_resources = resources;
    }

    /// Record process output: counters, digest, head and tail windows, the whole-output log, and for stdout its own count and log.
    pub fn record_output(&mut self, stream: super::ports::StreamKind, data: &[u8], now: u64) {
        self.output_bytes += data.len() as u64;
        self.output_digest.update(data);
        self.last_output_at = Some(now);
        if self.output_head.len() < self.head_limit {
            let take = (self.head_limit - self.output_head.len()).min(data.len());
            self.output_head.extend_from_slice(&data[..take]);
        }
        self.output_log.append(data);
        if stream == super::ports::StreamKind::Stdout {
            self.stdout_bytes += data.len() as u64;
            self.stdout_log.append(data);
        }
        self.output_tail.extend_from_slice(data);
        if self.output_tail.len() > self.tail_limit {
            let excess = self.output_tail.len() - self.tail_limit;
            self.output_tail.drain(..excess);
        }
    }

    pub fn output_json(&self) -> Value {
        let mut output = json!({
            "bytes": self.output_bytes,
            "digest": hex::encode(self.output_digest.clone().finalize()),
            "head": String::from_utf8_lossy(&self.output_head),
            "tail": String::from_utf8_lossy(&self.output_tail),
        });
        if let Some(log) = self.output_log.describe() {
            output["log"] = log;
        }
        // GB-100: stdout alone. `log` is absent when no stdout was written or the file was given up; the log is whole exactly when its
        // `bytes` equal these `bytes` and it is not `truncated`.
        let mut stdout = json!({ "bytes": self.stdout_bytes });
        if let Some(log) = self.stdout_log.describe() {
            stdout["log"] = log;
        }
        output["stdout"] = stdout;
        output
    }
}

/// ADR-0002 `lockWaitUnits`: a costed root lends its budget units back while Cargo blocks it on a lock.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LockWaitUnits {
    /// `scheduler.lockWaitReturnAfterMs` for this job.
    pub returned_after_ms: u64,
    /// `scheduler.lockWaitLendMaxUnits` for this job; `0`: lending is off.
    pub max_units: u64,
    /// Why this root may not lend (`lending-off`, `runtime-start-undetectable`); `None`: it may.
    pub ineligible_reason: Option<&'static str>,
    /// The longest continuous time the root held its units in a lock wait before its compile finished.
    pub held_ms: u64,
    /// The longest lock wait after its compile finished (a nested Cargo its tests run): never lends (Sage C3).
    pub held_after_compile_ms: u64,
    /// Total time its units were lent.
    pub lent_ms: u64,
    /// Host-wide active over-commit right after one of this root's reclaims, the highest seen (R1-1). Not additive
    /// across receipts.
    pub reclaimed_over_budget_units: u64,
    /// Times it lent.
    pub lends: u32,
    /// A process ended while its units were lent; they were reclaimed at its exit.
    pub ended_while_lent: bool,
    /// When the current lend began; `None` while the root holds its units. Some exactly while the scheduler holder is
    /// lent, outside the lend and reclaim helpers.
    pub lent_since: Option<u64>,
}

impl LockWaitUnits {
    pub fn new(returned_after_ms: u64, max_units: u64, ineligible_reason: Option<&'static str>) -> Self {
        Self { returned_after_ms, max_units, ineligible_reason, ..Self::default() }
    }

    /// Lending is on for this root and its command allows it.
    pub fn eligible(&self) -> bool {
        self.ineligible_reason.is_none()
    }

    pub fn to_json(&self) -> Value {
        json!({
            "returnedAfterMs": self.returned_after_ms,
            "maxUnits": self.max_units,
            "eligible": self.eligible(),
            "ineligibleReason": self.ineligible_reason,
            "heldMs": self.held_ms,
            "heldAfterCompileMs": self.held_after_compile_ms,
            "lentMs": self.lent_ms,
            "reclaimedOverBudgetUnits": self.reclaimed_over_budget_units,
            "lends": self.lends,
            "endedWhileLent": self.ended_while_lent,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::super::ports::StreamKind;
    use super::{survivor_outcome, Job, OutputLog, SurvivorScan};

    #[test]
    fn survivors_all_stopped_and_gone_leave_the_tree_stopped_and_anything_less_is_an_escape() {
        let gone = serde_json::json!({ "pid": 41, "stopped": { "signal": "TERM", "gone": true } });
        let alive = serde_json::json!({ "pid": 42, "stopped": { "signal": "KILL", "gone": false } });
        let untouched = serde_json::json!({ "pid": 43 });
        assert_eq!(survivor_outcome(SurvivorScan::NotRun, &[gone.clone(), gone.clone()]), SurvivorScan::Stopped);
        assert_eq!(survivor_outcome(SurvivorScan::Clean, std::slice::from_ref(&gone)), SurvivorScan::Stopped);
        assert_eq!(survivor_outcome(SurvivorScan::NotRun, &[gone.clone(), alive]), SurvivorScan::Escaped);
        assert_eq!(survivor_outcome(SurvivorScan::NotRun, &[gone.clone(), untouched]), SurvivorScan::Escaped);
        assert_eq!(survivor_outcome(SurvivorScan::NotRun, &[]), SurvivorScan::Escaped);
        // An escape an earlier scan could not stop is never forgotten by a later scan that stopped others.
        assert_eq!(survivor_outcome(SurvivorScan::Escaped, &[gone]), SurvivorScan::Escaped);
        assert!(SurvivorScan::Clean.tree_stopped() && SurvivorScan::Stopped.tree_stopped());
        assert!(!SurvivorScan::Escaped.tree_stopped() && !SurvivorScan::Failed.tree_stopped() && !SurvivorScan::NotRun.tree_stopped());
    }

    #[test]
    fn stdout_has_its_own_log_and_count_while_the_whole_output_log_keeps_both_streams() {
        let dir = tempfile::tempdir().unwrap();
        let capability = rustright_policy::ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &["check".to_owned()]).unwrap();
        let mut job = Job::new("job-1".into(), "cargo".into(), vec!["check".into()], "/work".into(), capability, 0, 1024);
        job.output_log = OutputLog::at(dir.path().join("job-1.log"));
        job.stdout_log = OutputLog::at(dir.path().join("job-1.stdout.log"));
        // A Cargo record arrives in two stdout chunks with an error line between them.
        job.record_output(StreamKind::Stdout, b"{\"reason\":\"compiler-", 1);
        job.record_output(StreamKind::Stderr, b"warning: unused\n", 2);
        job.record_output(StreamKind::Stdout, b"artifact\"}\n", 3);
        assert_eq!(std::fs::read(dir.path().join("job-1.log")).unwrap(), b"{\"reason\":\"compiler-warning: unused\nartifact\"}\n");
        assert_eq!(std::fs::read(dir.path().join("job-1.stdout.log")).unwrap(), b"{\"reason\":\"compiler-artifact\"}\n");
        let output = job.output_json();
        assert_eq!((output["bytes"].as_u64(), output["stdout"]["bytes"].as_u64()), (Some(47), Some(31)));
        assert_eq!((output["stdout"]["log"]["bytes"].as_u64(), output["stdout"]["log"]["truncated"].as_bool()), (Some(31), Some(false)));

        // A job that wrote only to stderr has a stdout count of zero and no stdout log.
        let capability = rustright_policy::ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &["check".to_owned()]).unwrap();
        let mut quiet = Job::new("job-2".into(), "cargo".into(), vec!["check".into()], "/work".into(), capability, 0, 1024);
        quiet.stdout_log = OutputLog::at(dir.path().join("job-2.stdout.log"));
        quiet.record_output(StreamKind::Stderr, b"error\n", 1);
        let output = quiet.output_json();
        assert_eq!((output["stdout"]["bytes"].as_u64(), output["stdout"].get("log")), (Some(0), None));
        assert!(!dir.path().join("job-2.stdout.log").exists());
    }

    #[test]
    fn output_log_closes_its_file_and_reopens_for_late_output() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("job.log");
        let mut log = OutputLog::at(path.clone());
        log.append(b"before ");
        log.close();
        assert!(log.file.is_none());
        log.append(b"after");
        assert_eq!(std::fs::read(&path).unwrap(), b"before after");
        assert_eq!(log.describe().unwrap()["bytes"], 12);
    }
}
