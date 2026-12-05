//! The job service. Implements [`Dispatch`]
//! and owns admission, execution, cancellation, receipts and maintenance.
//!
//! What it handles, and what it refuses with a typed code rather than fake, is recorded in `job_service/mod.rs`.

use super::admission::{adapter_cost, command_kind, is_analysis_root, live_memory_probe, plan_cost, plan_warm_analysis, pooled, scheduler_config};
use super::admit::{admit, or_cancelled, wait_for_cancel, Resolver, QUEUE_CANCELLED};
use super::cache_handle::{CacheHandle, CacheWait};
use super::cargo_output::{strip_ansi, Attribution};
use super::job::{survivor_outcome, Job, JobState, LockWaitUnits, StallProbe, SurvivorScan, DEFAULT_OUTPUT_BYTES};
use super::observed_peaks::{cohort_key, peak_key, Cohort, ObservedPeaks};
use super::ports::{
    process_events_tapped, resolve_repository_root, CargoLocateResolver, FreeSpace, ProcessEvent, ProcessRunner, RunningProcess, SpawnSpec, StreamKind, SystemFreeSpace, WorkspaceResolver,
};
use super::recovery::Recovery;
use super::target_state::{self as warmth, Warmth};
use crate::{is_root_admission, lock, Disconnect, Dispatch, Emitter};
use rustright_cache::{cargo_cohort, CacheError, CohortInput, Layout as CacheLayout, PrepareRequest, Prepared, ThinCache, UnavailableEvent};
use rustright_config::BrokerConfig;
use rustright_core::{Clock, ErrorCode, ProcessIdentity, ReapState, RkError, RkResult};
use rustright_policy::input_closure::Control;
use rustright_policy::{
    compile_class, every_failure_cargo_argv, normalize_cargo_target_argv, normalize_compiler_output_argv, normalize_managed_agent_request, validate_managed_rustup_invocation, BuildRequestInput,
    ImmutableToolRegistry, ThinCommandPolicy,
};
use rustright_process::{safe_resource_snapshot, PersistedTree, ReapReport};
use rustright_protocol::{check_protocol, BrokerRequest, BuildPriority, CancelRequest, ManagedAgentRequest, RuntimeIdentity, SOURCE_RUNTIME_IDENTITY};
use rustright_scheduler::{Access, Capability, Permit, Priority, Request, Scheduler, SchedulerConfig};
use rustright_service::{time::iso8601_utc_millis, ThinLogger};
use rustright_state::native::{NativeOpenSslCache, PrepareRequest as NativePrepareRequest, Prepared as NativePrepared, Status as NativeStatus};
use rustright_state::{GcOptions, LastGoodBuild, ThinState, Workspace};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, HashMap, VecDeque};
use std::future::Future;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::Duration;
use tokio::sync::watch;

#[path = "admission_impl.rs"]
mod admission_impl;
#[path = "admission_stage_impl.rs"]
mod admission_stage_impl;
#[path = "cancel_impl.rs"]
mod cancel_impl;
#[path = "finish_impl.rs"]
mod finish_impl;
#[path = "finish_stage_impl.rs"]
mod finish_stage_impl;
#[path = "gate_admission.rs"]
pub(super) mod gate_admission;
#[path = "helpers_impl.rs"]
mod helpers_impl;
#[path = "journal_impl.rs"]
pub(super) mod journal_impl;
#[path = "monitor_impl.rs"]
mod monitor_impl;
#[path = "normalize_impl.rs"]
mod normalize_impl;
#[path = "normalize_stage_impl.rs"]
mod normalize_stage_impl;
#[path = "quiet_impl.rs"]
pub(super) mod quiet_impl;
#[path = "reap_pending_impl.rs"]
mod reap_pending_impl;
#[path = "run_impl.rs"]
mod run_impl;
#[path = "run_stage_impl.rs"]
mod run_stage_impl;
#[path = "snapshot_idle.rs"]
mod snapshot_idle;
#[path = "status_impl.rs"]
mod status_impl;
#[path = "storage_impl.rs"]
mod storage_impl;
use helpers_impl::*;
#[cfg(all(test, unix))]
#[path = "finish_ownership_tests.rs"]
mod finish_ownership_tests;
#[cfg(all(test, unix))]
#[path = "held_spawn_tests.rs"]
mod held_spawn_tests;
use journal_impl::{request_fingerprint, supplied_request_id, AdmittingGuard, IntentReservation, JournalState, DEFAULT_DISCONNECT_GRACE_MS, DEFAULT_NON_IDEMPOTENT_WAIT_MS, RK_JOB_SUSPENDED};

/// Terminal jobs kept in memory for LIST and fast STATUS; older ones answer from receipts.
pub const RETAINED_TERMINAL_JOBS: usize = 64;
/// A quiet root must stay quiet for one full window before it is reported.
pub const STALL_SAMPLE_MS: u64 = 10_000;
/// CPU below this per confirmation window is idle housekeeping, neither progress nor a clear.
const STALL_MIN_CPU_MS: u64 = 500;
/// Most time a whole-root walk of an attested run's copied input may take, before spawn or after reap.
const BOUNDARY_DEADLINE: Duration = Duration::from_secs(600);
/// Stamped into every job's environment with the root request id; the end-of-job survivor scan reads it.
const JOB_ID_MARKER: &str = "RUSTRIGHT_JOB_ID";
/// Set to `1` in the environment of test roots only (`cargo test`, `cargo nextest`, `cargo bench`).
const UNDER_TEST_MARKER: &str = "RUSTRIGHT_UNDER_TEST";
/// Under the log directory: one `<request id>.log` per root job that printed anything.
const JOB_OUTPUT_DIR: &str = "jobs";
/// How many characters of a job's id name its temp folder (GB-106): `xxxxxxxx-xxxx`, 48 random bits of a version 4 id.
const JOB_TEMP_NAME_CHARS: usize = 13;

/// The folder under the job temp root that an adapter job gets as `TMPDIR`. The full 36-character id made that path 74 characters on the Mac
/// (`/Volumes/D/.rightkit-managed/tmp/jobs/<id>`), and a Unix socket path holds 104 bytes there, so a test had 30 characters left for a socket under
/// its temp folder: RightKit's own test suite failed on a 106-character path on 17 November. Nothing reads the folder back by name (the sweep goes
/// by age, and never before the oldest running job), so two jobs meeting in one folder, one chance in 2^48 for a pair, share it as every Cargo job
/// already shares the root.
fn job_temp_name(id: &str) -> &str {
    id.char_indices().nth(JOB_TEMP_NAME_CHARS).map_or(id, |(at, _)| &id[..at])
}

/// Whether a job's receipt shows that no process ever existed for it, so a snapshot claim it left with no lease record has no writer (GB-109).
/// Either it was refused at admission (`REJECTED`, `write_rejection`), or it is terminal and the broker's own record says it never owned a
/// process: `processOwnership` and `reap` are both there and both null, and no start time is recorded. A job that ended before its spawn (a
/// failed snapshot bind, a failed check) is the second kind and is not a rejection; the pre-reset broker left its claim uncompleted. Not this:
/// a receipt that lacks those two fields (a forced terminal receipt says nothing about a process), and a job with a recorded owner and no reap
/// proof (a process existed).
fn receipt_shows_no_process(receipt: &Value) -> bool {
    if receipt["state"] == "REJECTED" {
        return true;
    }
    let null = |key: &str| receipt.get(key) == Some(&Value::Null);
    receipt["terminalAt"].is_string() && null("processOwnership") && null("reap") && receipt.get("startedAt").is_none_or(Value::is_null)
}

/// How long a job's full output is kept after its last write.
const JOB_OUTPUT_KEEP: Duration = Duration::from_secs(7 * 24 * 60 * 60);
/// A runaway job could leave thousands of processes; the receipt carries the first of them.
const MAX_REPORTED_SURVIVORS: usize = 50;
/// The running-job sample period, before the stall cap.
const DEFAULT_HEARTBEAT_MS: u64 = 5_000;
const MIN_HEARTBEAT_MS: u64 = 100;
/// Longest a job waits for the cache gateway state machine before it is refused as busy.
const CACHE_PREPARE_WAIT: Duration = Duration::from_secs(60);
/// Longest a queued job waits for another thread's restart recovery of its workspace (GB-78), when the request has no earlier deadline of its own.
const RECOVERY_QUEUE_WAIT: Duration = Duration::from_secs(120);
/// The most one reconciliation of leftover snapshot lease records may take (each record's reap check is bounded by the reaper itself).
const LEASE_RECONCILE_DEADLINE: Duration = Duration::from_secs(60);

/// `bounds.gcIntervalMs` when the config leaves it out (the config crate's default, not exported from it).
const DEFAULT_GC_INTERVAL_MS: u64 = 900_000;
/// How often the GC interval is checked against the broker's clock (the interval itself is `bounds.gcIntervalMs`).
const GC_TICK: Duration = Duration::from_secs(30);
/// A compile admission that finds storage low or over budget runs one pass and reuses its result this long; a running job that sees free space under the floor starts at most one pass per this long.
const BUDGET_PASS_WINDOW_MS: u64 = 60_000;
/// How a compile admission waits for a pass already in flight before running its own: 600 polls of 50 ms.
const BUDGET_PASS_POLL: Duration = Duration::from_millis(50);
const BUDGET_PASS_WAIT_POLLS: u32 = 600;
/// `bounds.budgetAdmissionWaitMs` when the config leaves it out (the config crate's default, not exported from it).
const DEFAULT_BUDGET_ADMISSION_WAIT_MS: u64 = 600_000;
/// Under `<control root>/state`: records that an operator dry run ran (see `maintenance_gc`). Free-floor eviction is armed by default.
const PRESSURE_MARKER_FILE: &str = "gc-pressure-armed.json";

/// BR26: a job queued behind one blocker for this long gets `BLOCKED_BY`, and again every such period.
const BLOCKED_BY_AFTER_MS: u64 = 15 * 60 * 1000;
/// How often a root past its permit that has not started is checked again against the queue deadline.
const QUEUE_DEADLINE_RECHECK: Duration = Duration::from_secs(60);

/// The blocker a queued job waits behind (and since when), and when `BLOCKED_BY` was last emitted for it.
#[derive(Default)]
struct BlockedWatch {
    blocker: Option<(String, u64)>,
    reported_at: Option<u64>,
}

/// `check_build_rules`: claimed repository, admission route & whether the
/// root is a read-only observation admitted from a non-primary checkout, which holds no managed workspace state (#138),
/// (the snapshot admission was judged by `admit_compile`; no check block is kept).
type BuildRuleVerdict = (Option<String>, bool);
/// Longest the receipt waits for the cache's reuse measurement; the job's admission is released regardless.
const CACHE_FINISH_WAIT: Duration = Duration::from_secs(5);
/// Longest `shutdown` and the GC wait for the cache.
const CACHE_CLOSE_WAIT: Duration = Duration::from_secs(15);
/// Extra time past a closure deadline before the wait on its blocking thread is abandoned.
const CLOSURE_GRACE: Duration = Duration::from_secs(5);
const CACHE_ADMISSION_BLOCKED: &str = "CACHE_ADMISSION_BLOCKED";
const SCCACHE_UNAVAILABLE: &str = "RK_SCCACHE_UNAVAILABLE";
const DAY_MS: u64 = 86_400_000;
/// Times a warm check may give its flexible permit back because it went cold while queued, before it queues
/// with the fixed analysis cost for good.
const MAX_WARM_RECLASSIFY: u32 = 3;

/// Cache unavailability notifications. The cache calls its sink while holding
/// its own lock, so the service only queues here and acts after the call returns.
#[derive(Clone, Default)]
pub struct UnavailableQueue(Arc<Mutex<Vec<UnavailableEvent>>>);

impl UnavailableQueue {
    /// Sink to pass as `CacheDeps::on_unavailable`.
    pub fn sink(&self) -> Box<dyn FnMut(UnavailableEvent) + Send> {
        let queue = self.0.clone();
        Box::new(move |event| {
            if let Ok(mut pending) = queue.lock() {
                pending.push(event);
            }
        })
    }

    fn take(&self) -> Vec<UnavailableEvent> {
        self.0.lock().map(|mut v| std::mem::take(&mut *v)).unwrap_or_default()
    }
}

/// Reaps a process tree recorded before a restart. Default: `reap_persisted`.
pub type Reaper = Arc<dyn Fn(&ProcessIdentity) -> ReapState + Send + Sync>;

/// Everything the service is built from. [`JobServiceDeps::new`] supplies the
/// production defaults; tests replace the process, workspace and disk seams.
pub struct JobServiceDeps {
    pub config: BrokerConfig,
    pub runtime: RuntimeIdentity,
    pub state: ThinState,
    pub cache: ThinCache,
    pub unavailable: UnavailableQueue,
    pub tools: ImmutableToolRegistry,
    pub logger: ThinLogger,
    pub clock: Arc<dyn Clock>,
    pub runner: Arc<dyn ProcessRunner>,
    pub workspace_resolver: Arc<dyn WorkspaceResolver>,
    pub free_space: Arc<dyn FreeSpace>,
    pub reaper: Reaper,
    /// Prebuilt OpenSSL cache. Built on Windows only; `None` disables it everywhere else.
    pub native_openssl: Option<Arc<NativeOpenSslCache>>,
    /// Live free-memory probe for the scheduler's host-memory guard. `None` reads the host
    /// (macOS reclaimable-aware, Windows available physical memory, elsewhere unknown and permissive).
    pub host_memory: Option<rustright_scheduler::HostMemoryFn>,
    /// Legacy caller option; startup now always reconciles persisted ownership before admitting roots.
    pub background_recovery: bool,
    /// Floor on the host's internal (system) volume. `None` disables it.
    pub internal_disk: Option<InternalDiskFloor>,
    /// How long a job whose last client left waits for one to come back before it is cancelled (0: at once).
    pub disconnect_grace_ms: u64,
    /// Longest a stopping broker waits for non-idempotent running jobs (run, install, publish, login).
    pub non_idempotent_wait_ms: u64,
    /// Run Cargo roots from the host's compile-token pool (interface item 21). Off, a root runs with its grant as `--jobs`.
    pub compile_tokens: bool,
}

/// Holds new builds and workspace writes while the host's internal volume is nearly full. The broker keeps
/// its own data on the external volume, but everything a job runs (test homes, app copies, caches, swap)
/// lands on the internal one, and a full system volume takes the whole host down.
#[derive(Clone)]
pub struct InternalDiskFloor {
    pub floor_bytes: u64,
    /// Physically free bytes now. `None` (unreadable) never holds a job.
    pub free_bytes: Arc<dyn Fn() -> Option<u64> + Send + Sync>,
    pub recheck: Duration,
}

impl InternalDiskFloor {
    /// 10 GiB physically free on the system volume, read when a root is about to queue and every five seconds while it is held:
    /// the data volume on macOS, the system drive (`%SystemDrive%`, `C:` when unset) on Windows. The broker's own volume is covered by
    /// the storage floor, which evicts.
    pub fn host_default() -> Option<Self> {
        #[cfg(target_os = "macos")]
        {
            Some(Self {
                floor_bytes: 10 * 1024 * 1024 * 1024,
                free_bytes: Arc::new(|| rustright_process::volume_space(Path::new("/System/Volumes/Data")).ok().map(|space| space.free_bytes)),
                recheck: Duration::from_secs(5),
            })
        }
        #[cfg(windows)]
        {
            let drive = std::env::var("SystemDrive").ok().filter(|drive| !drive.is_empty()).unwrap_or_else(|| "C:".to_owned());
            let root = std::path::PathBuf::from(format!("{drive}\\"));
            Some(Self {
                floor_bytes: 10 * 1024 * 1024 * 1024,
                free_bytes: Arc::new(move || rustright_process::volume_space(&root).ok().map(|space| space.free_bytes)),
                recheck: Duration::from_secs(5),
            })
        }
        #[cfg(not(any(target_os = "macos", windows)))]
        {
            None
        }
    }
}

impl JobServiceDeps {
    /// Production defaults. Process spawning is refused until containment is wired.
    pub fn new(config: BrokerConfig, state: ThinState, cache: ThinCache, unavailable: UnavailableQueue, logger: ThinLogger, clock: Arc<dyn Clock>) -> Self {
        let grace = Duration::from_millis(config.bounds.process_grace_ms.unwrap_or(5_000).max(1));
        // 10 minute cache; the timeout default is RustRight's own (rustright#4).
        let config_ttl = config.bounds.workspace_discovery_ttl_ms.unwrap_or(600_000);
        let config_timeout = config.bounds.workspace_discovery_timeout_ms.unwrap_or(rustright_config::WORKSPACE_DISCOVERY_TIMEOUT_MS);
        Self {
            config,
            runtime: SOURCE_RUNTIME_IDENTITY.clone(),
            state,
            cache,
            unavailable,
            tools: ImmutableToolRegistry::new(),
            logger,
            clock,
            runner: Arc::new(super::contained::ContainedRunner),
            workspace_resolver: Arc::new(CargoLocateResolver::new(Duration::from_millis(config_ttl), Duration::from_millis(config_timeout), super::ports::DISCOVERY_CONCURRENCY)),
            free_space: Arc::new(SystemFreeSpace),
            reaper: persisted_reaper(grace),
            native_openssl: None,
            host_memory: None,
            background_recovery: true,
            internal_disk: InternalDiskFloor::host_default(),
            disconnect_grace_ms: DEFAULT_DISCONNECT_GRACE_MS,
            non_idempotent_wait_ms: DEFAULT_NON_IDEMPOTENT_WAIT_MS,
            compile_tokens: true,
        }
    }
}

/// Reaper built on `rustright_process::reap_persisted`. The recorded identity is
/// verified before anything is signalled, so a reused PID is never touched.
pub fn persisted_reaper(grace: Duration) -> Reaper {
    Arc::new(move |identity: &ProcessIdentity| {
        // Unix jobs lead their own session (see rustright-process tree.rs), so the session id is the pid.
        #[cfg(unix)]
        // SAFETY: getuid has no preconditions.
        let (uid, session_id) = (Some(unsafe { libc::getuid() }), Some(identity.pid));
        #[cfg(not(unix))]
        let (uid, session_id) = (None, None);
        // The identity carries the kernel identity its owner read at spawn when there was one; the reap checks it before any signal.
        let tree = PersistedTree { pid: identity.pid, process_group_id: Some(identity.pid), identity: *identity, uid, session_id };
        // Only a complete owned-tree proof is `Reaped`. A survivor, or a proof that could not be made (a partial census, an untrusted identity, a
        // root that is no tree of its own), keeps ownership: it is `ReapPending`, never read as empty (RR-REAP `TreeProof`).
        if rustright_process::reap_persisted(&tree, grace).is_complete() {
            ReapState::Reaped
        } else {
            ReapState::ReapPending
        }
    })
}

struct Table {
    jobs: HashMap<String, Arc<Mutex<Job>>>,
    terminal_order: VecDeque<String>,
}

struct Inner {
    config: BrokerConfig,
    runtime: RuntimeIdentity,
    state: ThinState,
    cache: CacheHandle,
    unavailable: UnavailableQueue,
    tools: Mutex<ImmutableToolRegistry>,
    scheduler: Scheduler,
    logger: ThinLogger,
    clock: Arc<dyn Clock>,
    runner: Arc<dyn ProcessRunner>,
    resolver: Arc<dyn WorkspaceResolver>,
    free_space: Arc<dyn FreeSpace>,
    internal_disk: Option<InternalDiskFloor>,
    /// The host's compile-token pool (interface item 21); `None` when it is off or could not be created.
    tokens: Option<Arc<rustright_process::token_pool::TokenPool>>,
    /// Construction failure is distinct from a deliberately disabled pool.
    tokens_error: Option<String>,
    /// L10: normalisation (before the scheduler permit) and `finish` (after it) run outside the compile budget, so each is bounded on its
    /// own: at most one per logical CPU at a time. A burst of submissions or exits waits here instead of crowding the host.
    normalize_slots: tokio::sync::Semaphore,
    finish_slots: tokio::sync::Semaphore,
    policy: ThinCommandPolicy,
    table: Mutex<Table>,
    stopping: AtomicBool,
    /// Requests between arrival and registration in the job table (normalising, or refused): drain counts them
    /// as open work so it cannot report idle while one is about to be registered.
    admitting: AtomicUsize,
    /// The typed `TOOL_CHANGED` event of a request whose pinned tool changed during admission (GB-74), by request id, until the
    /// rejection that follows writes it to the client.
    tool_changes: Mutex<HashMap<String, Value>>,
    /// RA-15: the stopping epoch. Admission intents are written in the current one; a stop closes it (increments it), so an intent from an
    /// older epoch is refused at the table.
    admission_epoch: AtomicU64,
    /// RA-15: identifies this broker process in the intents it writes, so recovery tells a predecessor's intent from a live admission.
    admission_boot: String,
    /// RA-15: the admissions that hold a durable intent right now, by journal id of the intent.
    admission_intents: Mutex<HashMap<String, std::sync::Weak<super::service::journal_impl::AdmissionCore>>>,
    /// RA-15: uncertain admissions the start-up recovery reconciled (refused, not replayed) in this process.
    admissions_reconciled: AtomicU64,
    gc_in_flight: AtomicBool,
    /// The incremental directory census (GB-40).
    census: Mutex<CensusState>,
    /// This broker's bounded blocking maintenance work: evidence scans, the census, lease reconciliation, consume and qualify steps (GB-20).
    blocking: super::blocking::BlockingPool,
    /// How long a queued job waits for another thread's restart recovery of its workspace before it is refused `RK_RECOVERY_PENDING` (GB-78).
    recovery_queue_wait_ms: AtomicU64,
    /// The required periodic tasks and their liveness, read into `health.json` (GB-72).
    tasks: super::periodic::Tasks,
    /// Periodic ticks that re-emitted the queued tickets' heartbeats (GB-39: independent of any maintenance pass).
    queue_heartbeat_ticks: AtomicU64,
    /// When a maintenance pass last finished, by the broker's clock (set at start-up). The interval ticker reads it.
    last_gc_pass_ms: AtomicU64,
    /// The last storage-budget verdict of a compile admission, reused for [`BUDGET_PASS_WINDOW_MS`].
    budget_verdict: Mutex<Option<BudgetVerdict>>,
    /// The `STORAGE_LOW` record of each job admitted under low storage, by job id, for its receipt's `storage`.
    storage_low: Mutex<HashMap<String, Value>>,
    /// When a running job's sample last started a pass for free space under the floor (0: never), by the broker's clock.
    mid_run_pass_ms: AtomicU64,
    /// Held across the trigger-driven pass of a compile admission and the verdict it stores, so concurrent roots
    /// share one pass instead of each running their own.
    budget_gate: tokio::sync::Mutex<()>,
    /// An abandoned activation fence naming this broker was logged (`ACTIVATION_FENCE_ABANDONED`).
    abandoned_fence_logged: AtomicBool,
    /// `<externalRoot>/agent-bin`: the managed shim directory placed first on PATH.
    agent_bin: String,
    /// `cargo -V` and `rustc -vV` answers from the pinned tool digest (`version_probe`).
    versions: super::version_probe::Answers,
    legacy_owners: Arc<super::legacy_ownership::LegacyOwners>,
    /// Serialises recovery steps. Holds when the last re-read of pending reaps left the broker closed, so a burst of refused submissions
    /// re-reads the process list once, not once each (`resolve_pending_reaps`).
    recovery_serial: tokio::sync::Mutex<Option<std::time::Instant>>,
    /// BR26: the jobs that have waited behind one blocker for over [`BLOCKED_BY_AFTER_MS`], by job id (`health.staleBlockers`).
    stale_blockers: Mutex<BTreeMap<String, Value>>,
    /// Directory holding the registered cargo.
    toolchain_bin: String,
    /// `<toolchain>/lib` for the registered cargo.
    toolchain_library_path: String,
    /// Rustup toolchain name when cargo lives under `toolchains/<name>/bin`.
    rustup_toolchain: Option<String>,
    /// Rustup home owning the registered cargo, or `None` for the managed default.
    rustup_home: Option<String>,
    /// Prebuilt OpenSSL cache, when the platform runs it.
    native_openssl: Option<Arc<NativeOpenSslCache>>,
    /// Pinned `RUSTC` / `RUSTDOC` exported to direct cargo roots.
    compiler_environment: BTreeMap<String, String>,
    /// Digests of the registered cargo and rustc, as the receipt's `compilerIdentity`.
    compiler_identity: Value,
    /// Reaps a process tree recorded before a restart (restart recovery, eager and lazy).
    reaper: Reaper,
    /// Which workspaces restart recovery has covered; GC waits for all of them.
    recovery: Recovery,
    /// Measured peak memory per kind of root, for admission.
    peaks: Arc<ObservedPeaks>,
    /// What `HANDSHAKE.capabilities` advertises: the static list, `adapter:<id>` for each native adapter registered exactly as the reference
    /// registration, and `external:cargo-ndk` for a Build-lane `cargo ndk` registration (GB-51, GB-62).
    capabilities: Vec<String>,
    /// Signs attested receipts. `None`: attested requests are refused with `RK_ATTESTATION_UNAVAILABLE`.
    attestation_key: Option<Arc<super::attestation::AttestationKey>>,
    /// Broker-registered adapters by id.
    adapters: rustright_policy::adapter::AdapterRegistry,
    /// This host's name, as signed into provenance.
    host_name: String,
    /// What the broker remembers about each journaled root (see `journal_impl`).
    journal: JournalState,
    /// The quiet lease in force and its liveness task (see `quiet_impl`).
    quiet: quiet_impl::QuietState,
    disconnect_grace_ms: u64,
}

/// The job service. Cheap to clone-by-`Arc` internally; the server holds one.
pub struct JobService {
    inner: Arc<Inner>,
}

/// A queued job's place in the scheduler queue, as `LIST` and `STATUS` report it.
struct QueueEntry {
    position: usize,
    blockers: Vec<Value>,
}

type QueueIndex = HashMap<String, QueueEntry>;

/// How a job ended before or during execution.
struct Details {
    exit_code: i32,
    signal: Option<i32>,
    reason: Option<String>,
    error: Option<String>,
    reap: Option<ReapReport>,
}

impl Details {
    fn rejected(code: &str, error: impl Into<String>) -> Self {
        Self { exit_code: 125, signal: None, reason: Some(code.into()), error: Some(error.into()), reap: None }
    }
}

/// Pin-release probe for maintenance: `Reaped` only when the recorded writer is proven dead (no process at
/// that pid, or the pid now belongs to a process with a different start time). It never signals anything; an
/// unverifiable or live writer stays `ReapPending`, so its pin is kept.
pub(super) fn proven_dead_writer(identity: &ProcessIdentity) -> ReapState {
    match rustright_process::identity_state(identity) {
        rustright_process::IdentityState::Gone | rustright_process::IdentityState::Reused => ReapState::Reaped,
        _ => ReapState::ReapPending,
    }
}

/// Unpinned OpenSSL entries kept after a maintenance sweep, least recently used first.
const NATIVE_KEEP_UNPINNED: usize = 2;

/// The shortest job-id prefix a client may use in place of the full id.
pub(super) const MIN_JOB_ID_PREFIX: usize = 8;

/// Whether `requested` has the shape of a job-id prefix: at least `MIN_JOB_ID_PREFIX` characters, hex digits and dashes.
pub(super) fn is_job_id_prefix(requested: &str) -> bool {
    requested.len() >= MIN_JOB_ID_PREFIX && requested.bytes().all(|b| b.is_ascii_hexdigit() || b == b'-')
}

/// Resolves a client-supplied job id against the ids the broker knows. An exact id wins. Otherwise a prefix of at
/// least `MIN_JOB_ID_PREFIX` hex characters that matches one id resolves to it, a prefix that matches several is
/// `RK_JOB_ID_AMBIGUOUS` (listing them), and anything else is `None` so the caller's own not-found path applies.
pub(super) fn resolve_job_prefix(requested: &str, known: impl IntoIterator<Item = String>) -> RkResult<Option<String>> {
    let wanted = requested.to_ascii_lowercase();
    let mut matches = std::collections::BTreeSet::new();
    for id in known {
        if id == requested {
            return Ok(Some(id));
        }
        if is_job_id_prefix(requested) && id.to_ascii_lowercase().starts_with(&wanted) {
            matches.insert(id);
        }
    }
    let mut matches: Vec<String> = matches.into_iter().collect();
    match matches.len() {
        0 => Ok(None),
        1 => Ok(matches.pop()),
        _ => Err(coded("RK_JOB_ID_AMBIGUOUS", format!("job id prefix {requested} is ambiguous; it matches: {}", matches.join(", ")))),
    }
}

/// The classification of a registered adapter: a compile only when its entry says `compile` (rightkit#1241), never a cache user.
/// A `compile` adapter is a Build-lane job with write access to its workspace, so every guarantee of a cargo build applies to it
/// unchanged: class A check admission, the scheduler ticket and START freshness, the per-repository claim and the in-place freeze
/// (`check_build_rules`, the `capability.compile` steps of `execute`). Any other adapter has no Cargo workspace and none of them.
pub(super) fn adapter_capability(id: &str, spec: &rustright_policy::adapter::AdapterSpec, argv: &[String]) -> rustright_policy::CommandClassification {
    let lane = if spec.lane == "ANALYSIS" && !spec.compile { rustright_policy::Lane::Analysis } else { rustright_policy::Lane::Build };
    rustright_policy::CommandClassification {
        lane,
        workspace_access: if spec.compile { rustright_policy::WorkspaceAccess::Write } else { rustright_policy::WorkspaceAccess::None },
        compile: spec.compile,
        // Conservative: an adapter's compile is taken to change the lockfile (the scheduler then waits for readers).
        changes_lockfile: spec.compile,
        artifact_write: false,
        cache: false,
        resident_after_build: false,
        credential_stdin: false,
        shim: "adapter".into(),
        command: Some(id.to_owned()),
        argv: argv.to_vec(),
        external: false,
        external_tool_id: Some(spec.tool.clone()),
        external_digest: None,
        nested_override: false,
    }
}

/// `RK_NESTED_WITHOUT_PARENT`: a nested cargo request names no live parent job.
const RK_NESTED_WITHOUT_PARENT: &str = "RK_NESTED_WITHOUT_PARENT";
const RK_NESTED_CWD_OUTSIDE: &str = "RK_NESTED_CWD_OUTSIDE";
/// A root compile whose request required a warm target (`require_warm`) found its target generation cold; refused before spawn.
const RK_TARGET_COLD: &str = "RK_TARGET_COLD";

impl JobService {
    /// Build the service: register tools, recover active workspaces, log readiness,
    /// and start background maintenance. Per-workspace recovery failures are
    /// reported and logged; they do not stop the broker from starting.
    pub async fn create(deps: JobServiceDeps) -> RkResult<Self> {
        let JobServiceDeps {
            config,
            runtime,
            state,
            cache,
            unavailable,
            mut tools,
            logger,
            clock,
            runner,
            workspace_resolver,
            free_space,
            reaper,
            native_openssl,
            host_memory,
            background_recovery: _,
            internal_disk,
            disconnect_grace_ms,
            non_idempotent_wait_ms: _,
            compile_tokens,
        } = deps;
        for tool in config.tools.iter() {
            tools
                .register(&rustright_policy::ToolInput {
                    id: Some(tool.id.clone()),
                    path: tool.path.clone(),
                    root: Some(tool.root.clone()),
                    sha256: tool.sha256.clone(),
                    mutable: false,
                    version: None,
                })
                .map_err(|e| RkError::new(format!("tool registration failed: {e}")))?;
        }
        let policy = ThinCommandPolicy::new(
            &config
                .external_commands
                .clone()
                .unwrap_or_default()
                .into_iter()
                .map(|c| rustright_policy::ExternalCommand { shim: c.shim, command: c.command, tool_id: c.tool_id, digest: c.digest })
                .collect::<Vec<_>>(),
        )
        .map_err(policy_error)?;
        let bounds = &config.bounds;
        // ADR-0002 (Sage C1): how many lent units the budget admission may discount; 0 lends nothing.
        let lend_max = u32::try_from(config.scheduler.lock_wait_lend_max_units).unwrap_or(u32::MAX);
        // Interface item 21: one jobserver for every Cargo the broker starts, 80% of the logical CPUs unless `bounds.compileTokens` names a size.
        let pool_size = bounds.compile_tokens.map_or_else(
            || rustright_process::token_pool::default_pool_size(u32::try_from(rustright_config::host_sizing::detect_cpu_count()).unwrap_or(u32::MAX)),
            |size| u32::try_from(size).unwrap_or(u32::MAX).max(1),
        );
        let (tokens, tokens_error) = match compile_tokens.then(|| rustright_process::token_pool::TokenPool::new(pool_size)) {
            Some(Ok(pool)) => (Some(pool), None),
            Some(Err(error)) => (None, Some(error.to_string())),
            None => (None, None),
        };
        // The live guard keeps 20% of the host's memory for everything else, so builds keep it below 80% (item 21). An injected probe (tests)
        // reports a host of its own, so it keeps nothing back.
        let memory_reserve = if host_memory.is_none() { rustright_config::host_sizing::detect_total_memory_bytes().map(|total| total / 5) } else { None };
        let scheduler_cfg =
            SchedulerConfig { lock_wait_lend_max_units: lend_max, ..scheduler_config(bounds, host_memory.unwrap_or_else(live_memory_probe), tokens.as_ref().map(|pool| pool.size()), memory_reserve) };
        let scheduler = Scheduler::with_clock(scheduler_cfg, clock.clone()).map_err(|e| RkError::new(format!("scheduler configuration invalid: {e:?}")))?;
        let cargo_id = config.shims.get("cargo").cloned().ok_or_else(|| coded("RK_TOOL_REQUIRED", "registered tool is required: shims.cargo"))?;
        let cargo_tool = tools.verify(&cargo_id).map_err(RkError::from)?.tool;
        let cargo_sha256 = cargo_tool.sha256.clone();
        let cargo_path = cargo_tool.path;
        let rustc_id = config.defaults.rustc_tool_id.clone().or_else(|| config.shims.get("rustc").cloned());
        let rustc_id = rustc_id.ok_or_else(|| coded("RK_TOOL_REQUIRED", "registered tool is required: defaults.rustcToolId or shims.rustc"))?;
        let rustdoc_id = config.defaults.rustdoc_tool_id.clone().or_else(|| config.shims.get("rustdoc").cloned());
        let rustdoc_id = rustdoc_id.ok_or_else(|| coded("RK_TOOL_REQUIRED", "registered tool is required: defaults.rustdocToolId or shims.rustdoc"))?;
        let rustc_tool = tools.verify(&rustc_id).map_err(RkError::from)?.tool;
        let compiler_identity = json!({ "rustc": { "sha256": rustc_tool.sha256, "version": rustc_tool.version }, "cargo": { "sha256": cargo_sha256 } });
        let rustc_path = rustc_tool.path;
        let rustdoc_path = tools.verify(&rustdoc_id).map_err(RkError::from)?.tool.path;
        let cargo = Path::new(&cargo_path);
        let toolchain_bin = cargo.parent().map(|p| p.to_string_lossy().into_owned()).unwrap_or_default();
        let toolchain_library_path = cargo.parent().and_then(Path::parent).map(|root| root.join("lib").to_string_lossy().into_owned()).unwrap_or_default();
        let (rustup_toolchain, rustup_home) = registered_rustup_context(cargo);
        let compiler_environment = BTreeMap::from([("RUSTC".to_owned(), rustc_path), ("RUSTDOC".to_owned(), rustdoc_path)]);
        let agent_bin = Path::new(&config.broker.external_root.path).join("agent-bin").to_string_lossy().into_owned();
        let control_root = config.broker.control_root.clone().unwrap_or_else(|| config.broker.external_root.path.clone());
        let (peaks, peaks_problem) = ObservedPeaks::load(ObservedPeaks::path_in(Path::new(&control_root)));
        // A broken key file never stops the broker: attestation is then unavailable and the reason logged.
        let (attestation_key, attestation_problem) = match super::attestation::AttestationKey::load(Path::new(&control_root)) {
            Ok(key) => (key.map(Arc::new), None),
            Err(error) => (None, Some(error.message)),
        };
        // A ledger that cannot be opened never stops the broker: stage grants are then refused and the reason logged.
        let mut adapters = rustright_policy::adapter::AdapterRegistry::new();
        for (id, value) in &config.adapters {
            let spec: rustright_policy::adapter::AdapterSpec = serde_json::from_value(value.clone()).map_err(|e| RkError::new(format!("invalid broker config: adapters.{id}: {e}")))?;
            rustright_policy::adapter::check_spec(id, &spec).map_err(|message| RkError::new(format!("invalid broker config: {message}")))?;
            adapters.insert(id.clone(), spec);
        }
        let mut capabilities: Vec<String> = rustright_protocol::BROKER_CAPABILITIES.iter().map(|c| (*c).to_owned()).collect();
        capabilities.extend(rustright_policy::native_adapters::adapter_capabilities(&adapters));
        capabilities.extend(rustright_policy::native_adapters::external_capabilities(
            config.external_commands.iter().flatten().map(|command| (command.shim.as_str(), command.command.as_str(), command.lane.as_str())),
        ));
        // Advertised only while the cross toolchain is complete and every cross triple is registered, so the gate never plans a check this host refuses.
        let mut cross_unavailable = None;
        if let Some(dir) = config.defaults.cross_cc_dir.as_deref() {
            let native = config.defaults.target_triple.as_deref();
            let registered = config.defaults.target_triples.clone().unwrap_or_default();
            let missing: Vec<&str> = rustright_policy::cross_target::required_cross_targets(native).into_iter().filter(|triple| !registered.iter().any(|known| known == triple)).collect();
            match rustright_policy::cross_target::cross_toolchain_problem(dir, native, cfg!(windows)) {
                None if missing.is_empty() => capabilities.push(rustright_protocol::CAPABILITY_CROSS_TARGET_CHECK_V1.to_owned()),
                problem => cross_unavailable = Some(json!({ "type": "CROSS_TARGETS_UNAVAILABLE", "crossCcDir": dir, "unregistered": missing, "reason": problem })),
            }
        }
        let host_name = host_name();
        let started_ms = clock.now_ms();
        let legacy_owners = Arc::new(super::legacy_ownership::LegacyOwners::new(Path::new(&config.broker.external_root.path), Path::new(&control_root), reaper.clone(), false));
        let inner = Arc::new(Inner {
            config,
            runtime,
            state,
            cache: CacheHandle::new(cache),
            unavailable,
            tools: Mutex::new(tools),
            scheduler,
            logger,
            clock,
            runner,
            resolver: workspace_resolver,
            free_space,
            internal_disk,
            tokens,
            tokens_error: tokens_error.clone(),
            normalize_slots: tokio::sync::Semaphore::new(usize::try_from(rustright_config::host_sizing::detect_cpu_count()).unwrap_or(1).max(1)),
            finish_slots: tokio::sync::Semaphore::new(usize::try_from(rustright_config::host_sizing::detect_cpu_count()).unwrap_or(1).max(1)),
            policy,
            table: Mutex::new(Table { jobs: HashMap::new(), terminal_order: VecDeque::new() }),
            stopping: AtomicBool::new(false),
            admitting: AtomicUsize::new(0),
            tool_changes: Mutex::new(HashMap::new()),
            admission_epoch: AtomicU64::new(0),
            admission_boot: uuid::Uuid::new_v4().to_string(),
            admission_intents: Mutex::new(HashMap::new()),
            admissions_reconciled: AtomicU64::new(0),
            gc_in_flight: AtomicBool::new(false),
            census: Mutex::new(CensusState::default()),
            blocking: super::blocking::BlockingPool::new(super::blocking::MAX_OUTSTANDING_BLOCKING),
            recovery_queue_wait_ms: AtomicU64::new(RECOVERY_QUEUE_WAIT.as_millis() as u64),
            tasks: super::periodic::Tasks::default(),
            queue_heartbeat_ticks: AtomicU64::new(0),
            last_gc_pass_ms: AtomicU64::new(started_ms),
            budget_verdict: Mutex::new(None),
            storage_low: Mutex::new(HashMap::new()),
            mid_run_pass_ms: AtomicU64::new(0),
            budget_gate: tokio::sync::Mutex::new(()),
            abandoned_fence_logged: AtomicBool::new(false),
            agent_bin,
            versions: Default::default(),
            legacy_owners,
            recovery_serial: tokio::sync::Mutex::new(None),
            stale_blockers: Mutex::new(BTreeMap::new()),
            toolchain_bin,
            toolchain_library_path,
            rustup_toolchain,
            rustup_home,
            compiler_environment,
            compiler_identity,
            native_openssl,
            reaper,
            recovery: Recovery::default(),
            peaks: Arc::new(peaks),
            capabilities,
            attestation_key,
            adapters,
            host_name,
            journal: JournalState::default(),
            disconnect_grace_ms,
            quiet: Default::default(),
        });
        if let Some(problem) = peaks_problem {
            inner.log(json!({ "type": "OBSERVED_PEAKS_RESET", "reason": problem }));
        }
        match (&inner.attestation_key, attestation_problem) {
            (_, Some(problem)) => inner.log(json!({ "type": "ATTESTATION_UNAVAILABLE", "reason": problem })),
            (Some(key), None) => inner.log(json!({ "type": "ATTESTATION_READY", "keyId": key.key_id })),
            (None, None) => {}
        }
        if let Some(note) = cross_unavailable {
            inner.log(note);
        }
        // Serve as soon as the persisted active set is recovered: only those workspaces can hold an
        // unreaped writer. Every other workspace directory is recovered before its first use and by a
        // background sweep; see `recovery.rs` for the safety argument.
        let started = std::time::Instant::now();
        let indexed = inner.state.indexed_active_keys();
        let directories = inner.state.workspace_directory_keys()?;
        let first = inner.state.recover_keys(&indexed, &mut inner.recovery_reaper());
        for failure in &first.failures {
            inner.log(json!({ "type": "RECOVER_FAILED", "workspaceKey": failure.workspace_key, "error": failure.message }));
        }
        let indexed_set: std::collections::HashSet<&String> = indexed.iter().collect();
        inner.recovery.begin(directories.iter().filter(|key| !indexed_set.contains(key)).cloned(), indexed.len() as u64);
        let progress = inner.recovery.progress();
        inner.log(json!({
            "type": "RECOVERY_INDEXED",
            "recovered": first.recovered.len(),
            "failures": first.failures.len(),
            "workspaces": progress.total,
            "deferred": progress.total - progress.recovered,
            "ms": started.elapsed().as_millis() as u64,
        }));
        // launchd hands daemons a soft limit of 256 open files and children inherit the broker's.
        if let Some(change) = super::limits::raise_nofile(super::limits::WANTED_NOFILE) {
            inner.log(json!({
                "type": "FD_LIMIT",
                "beforeSoft": change.before_soft,
                "afterSoft": change.after_soft,
                "hard": change.hard,
                "raised": change.after_soft > change.before_soft,
                "error": change.error,
            }));
        }
        match (&inner.tokens, tokens_error) {
            (Some(pool), _) => inner.log(json!({ "type": "COMPILE_TOKENS", "size": pool.size() })),
            (None, Some(error)) => inner.log(json!({ "type": "COMPILE_TOKENS_UNAVAILABLE", "size": pool_size, "error": error })),
            (None, None) => {}
        }
        inner.log(json!({ "type": "BROKER_READY", "runtime": inner.runtime }));
        // Reconcile persisted requests after tree recovery; cancelled work is never replayed.
        inner.register_periodic_tasks();
        inner.arm_token_throttle();
        inner.start_post_commit_work();
        Ok(Self { inner })
    }

    pub fn runtime_identity(&self) -> &RuntimeIdentity {
        &self.inner.runtime
    }

    /// The required periodic tasks as `health.json` reports them at the broker's clock now (GB-72): the rows and the names of the degraded ones.
    pub fn task_health(&self) -> (Vec<Value>, Vec<&'static str>) {
        let (mut rows, degraded) = self.inner.tasks.health(self.inner.now());
        // Blocking maintenance work abandoned past its deadline is residual, visible and bounded (GB-20); it is not a task and never degrades health.
        rows.push(json!({ "task": "residual-blocking-work", "outstanding": self.inner.blocking.outstanding(), "cap": super::blocking::MAX_OUTSTANDING_BLOCKING }));
        // Pre-spawn steps a cancelled job stopped waiting for, still running until their closures return (audit F10).
        rows.push(json!({ "task": "abandoned-admission-work", "outstanding": super::admit::abandoned_admission_work(), "cap": super::admit::MAX_ABANDONED_ADMISSION_WORK }));
        (rows, degraded)
    }
}

impl JobService {
    /// Synchronous load snapshot: live root jobs, how many of them are still queued, and requests being admitted.
    pub fn load_counts(&self) -> crate::LoadCounts {
        let jobs: Vec<Arc<Mutex<Job>>> = self.inner.table().jobs.values().cloned().collect();
        let (mut in_flight, mut queued) = (0, 0);
        for job in &jobs {
            let job = lock(job);
            if (job.is_live() || job.tree_unreaped) && job.parent_id.is_none() {
                in_flight += 1;
                if job.state == JobState::Queued {
                    queued += 1;
                }
            }
        }
        crate::LoadCounts { in_flight, queued, admitting: self.inner.admitting.load(Ordering::SeqCst) }
    }
}

impl Dispatch for JobService {
    fn load(&self) -> Option<crate::LoadCounts> {
        Some(self.load_counts())
    }

    fn quiet_lease(&self) -> Option<Value> {
        Some(self.inner.quiet_health()).filter(|lease| !lease.is_null())
    }

    fn capabilities(&self) -> Option<Vec<String>> {
        Some(self.inner.capabilities.clone())
    }

    fn task_health(&self) -> Option<(Vec<Value>, Vec<String>)> {
        let (rows, degraded) = JobService::task_health(self);
        Some((rows, degraded.into_iter().map(str::to_owned).collect()))
    }

    fn admission_block(&self) -> Option<String> {
        self.inner.admission_block()
    }

    fn dispatch(&self, request: Value, emit: Emitter, disconnect: Disconnect) -> impl Future<Output = ()> + Send {
        let inner = self.inner.clone();
        async move { inner.dispatch(request, emit, disconnect).await }
    }

    fn record_termination_signal(&self, signal: &str, detail: Value) -> impl Future<Output = ()> + Send {
        let inner = self.inner.clone();
        let signal = signal.to_owned();
        async move { inner.record_termination_signal(&signal, detail).await }
    }

    fn shutdown(&self) -> impl Future<Output = ()> + Send {
        let inner = self.inner.clone();
        async move { inner.shutdown().await }
    }

    fn data_root_restored(&self) {
        self.inner.data_root_restored();
    }

    fn record_paused_refusal(&self, request: &Value) {
        let agent = match serde_json::from_value::<BrokerRequest>(without_evidence_class(request)) {
            Ok(BrokerRequest::Submit(submit)) => {
                let rustright_protocol::ManagedAgentJob::ManagedAgent(agent) = submit.job;
                agent
            }
            Ok(BrokerRequest::ManagedAgent(agent)) => agent,
            _ => return,
        };
        let id = supplied_request_id(request).ok().flatten().unwrap_or_else(|| uuid::Uuid::new_v4().to_string());
        self.inner.write_rejection(&id, &agent, &coded("RK_ADMISSION_PAUSED", "admission is paused; resume with 'rustright resume-admission'"));
    }
}

impl Inner {
    /// Refuse new root work once cancel/restart shutdown begins.
    pub(super) fn admission_closed(&self) -> bool {
        self.stopping.load(Ordering::SeqCst)
    }

    fn start_post_commit_work(self: &Arc<Self>) {
        let reconcile = self.clone();
        tokio::spawn(async move { reconcile.reconcile_leases("startup").await });
        let sweep = (!self.recovery.is_complete()).then(|| {
            let sweep = self.clone();
            tokio::task::spawn_blocking(move || sweep.recover_remaining())
        });
        self.arm_cache_heartbeat();
        self.arm_gc_interval();
        let background = self.clone();
        tokio::spawn(async move {
            if let Some(sweep) = sweep {
                if let Err(error) = sweep.await {
                    background.log(json!({ "type": "JOURNAL_RECOVERY_PENDING", "error": error.to_string() }));
                    return;
                }
            }
            // New roots stay outside admission until both persisted workspace ownership &
            // predecessor requests settle. The census cannot contain current-boot work.
            background.recover_journal().await;
            background.maintenance_gc(false).await;
        });
    }

    /// The data root returned after an outage. The sccache gateway's socket and
    /// cache lived on it, so restart the gateway when no admitted job uses it;
    /// otherwise admissions stay blocked until those jobs finish (logged).
    fn data_root_restored(self: &Arc<Self>) {
        // Restarting the gateway can sleep through its recovery window: never on the caller's thread.
        let inner = self.clone();
        let restart = move || {
            let outcome = inner.cache.with_blocking(|cache| cache.restart_after_data_root_loss());
            match outcome {
                Ok(true) => inner.log(json!({ "type": "CACHE_RESTARTED_AFTER_DATA_ROOT" })),
                Ok(false) => inner.log(json!({ "type": "CACHE_RESTART_DEFERRED", "reason": "cache disabled" })),
                Err(error) => inner.log(json!({ "type": "CACHE_RESTART_FAILED", "code": error.code(), "error": error.to_string() })),
            }
            inner.drain_cache_events();
        };
        match tokio::runtime::Handle::try_current() {
            Ok(handle) => drop(handle.spawn_blocking(restart)),
            Err(_) => restart(),
        }
    }

    /// The reaper restart recovery uses. The persisted reaper stops the recorded root and its process group, which is all it
    /// can know from a process identity; a job that daemonised a helper (`setsid`, a double fork) left it outside both, and the
    /// recovery receipt then claimed REAPED over a live orphan for ever (E2E L5-06). So the job's own survivors are looked up
    /// the way a finished job's are (the `RUSTRIGHT_JOB_ID` marker, started at or after the root), stopped when
    /// `buildRules.stopSurvivors` asks for it, and the tree is `Reaped` only when none is left: otherwise `ReapPending`,
    /// which keeps the writer's generation pinned (BROKER-CONTRACT s3) instead of claiming a proof it does not have.
    fn recovery_reaper(&self) -> impl FnMut(&ProcessIdentity) -> ReapState + '_ {
        let jobs: HashMap<u32, String> = self.state.indexed_active_jobs().into_iter().map(|(id, pid)| (pid, id)).collect();
        move |identity| {
            let state = (self.reaper)(identity);
            match (state, jobs.get(&identity.pid)) {
                (ReapState::Reaped, Some(id)) => self.reap_recovered_survivors(id, identity),
                _ => state,
            }
        }
    }

    fn reap_recovered_survivors(&self, id: &str, root: &ProcessIdentity) -> ReapState {
        self.reap_marked(id, Some(root.pid), root.start_time_ms)
    }

    /// Ends what a spawn that was never confirmed may have left (`RK_SPAWN_MAY_HAVE_RUN`: a process was created, the broker never learned its
    /// identity). There is no root to read, so the proof is the job's marker: every process the job started carries it in its environment, the
    /// held root included. A scan that completes and finds none proves nothing of the job is alive; any it finds are stopped as a finished job's
    /// survivors are, and the scan is repeated. Only processes started since the job was accepted are looked at (two seconds of slack for a
    /// start time read to the whole second). This is the exit for a job that otherwise kept the broker closed, and kept it closed again after
    /// every restart, until someone removed its journal record by hand (review of 07cc516, R7a). Where the scan is not a real scan (Windows: a
    /// job's tree dies with its job object) nothing is proven here.
    pub(super) fn reap_unconfirmed_spawn(&self, id: &str, accepted_at_ms: u64) -> ReapState {
        if !cfg!(any(target_os = "macos", target_os = "linux")) {
            return ReapState::ReapPending;
        }
        self.reap_marked(id, None, Some(accepted_at_ms.saturating_sub(2_000)))
    }

    /// Stops and proves gone every process carrying job `id`'s marker that started at or after `since_ms` (`session`: the session the job's
    /// root led, when known). `Reaped` only when a completed scan finds none left.
    fn reap_marked(&self, id: &str, session: Option<u32>, since_ms: Option<u64>) -> ReapState {
        let root_start = since_ms;
        let scan = |marker: &str| rustright_process::marked_survivors(JOB_ID_MARKER, marker, session, root_start, MAX_REPORTED_SURVIVORS);
        let mut rows = match scan(id) {
            Ok(rows) => rows,
            Err(reason) => {
                self.log(json!({ "type": "RECOVERY_SURVIVOR_SCAN_INCOMPLETE", "id": id, "reason": reason }));
                return ReapState::ReapPending;
            }
        };
        if rows.is_empty() {
            return ReapState::Reaped;
        }
        if self.config.build_rules.stop_survivors {
            rows = super::survivors::stop_marked_survivors(rows, root_start, &[std::process::id()], super::survivors::STOP_GRACE);
        }
        self.log(json!({ "type": "JOB_SURVIVORS", "id": id, "count": rows.len(), "survivors": rows, "recovered": true }));
        match scan(id) {
            Ok(left) if left.is_empty() => ReapState::Reaped,
            _ => ReapState::ReapPending,
        }
    }

    /// Recovers one workspace not covered by the active index. The answer says whether this call recovered it, joined another thread's recovery,
    /// found nothing pending, or ran out of wait while another thread is still recovering (GB-78).
    fn recover_lazily(&self, key: &str) -> super::recovery::Ensured {
        self.recover_lazily_within(key, None)
    }

    /// [`Self::recover_lazily`] waiting at most `wait` for another thread's claim (`None`: the standard bound). A zero wait never blocks behind a claim:
    /// the caller then waits asynchronously, queued and cancellable ([`Self::wait_for_recovery`]).
    fn recover_lazily_within(&self, key: &str, wait: Option<Duration>) -> super::recovery::Ensured {
        let recover = || {
            let report = self.state.recover_keys(&[key.to_owned()], &mut self.recovery_reaper());
            for failure in &report.failures {
                self.log(json!({ "type": "RECOVER_FAILED", "workspaceKey": failure.workspace_key, "error": failure.message }));
            }
            if !report.recovered.is_empty() {
                self.log(json!({ "type": "RECOVERED_ON_FIRST_USE", "workspaceKey": key, "recovered": report.recovered.len() }));
            }
        };
        match wait {
            Some(wait) => self.recovery.ensure_within(key, wait, recover),
            None => self.recovery.ensure(key, recover),
        }
    }

    /// GB-78: a job whose workspace another thread is still recovering stays queued, and runs when that recovery completes. Nothing here blocks a
    /// thread behind the claim: the wait is asynchronous, the job's cancel (a client leaving, its own deadline timer) ends it at once, and the job is
    /// listed as held by `restart-recovery` meanwhile. If the claim has not ended by the bounded wait (the request's own deadline when it has one,
    /// else `RECOVERY_QUEUE_WAIT`) the job is refused with the retryable `RK_RECOVERY_PENDING`, never admitted on a workspace that was not recovered.
    /// A workspace nobody is recovering yet is recovered by this call, off the async workers.
    async fn wait_for_recovery(self: &Arc<Self>, job: &Arc<Mutex<Job>>, root: &str, cancel: &mut watch::Receiver<bool>) -> RkResult<()> {
        if self.recovery.is_complete() {
            return Ok(());
        }
        let key = {
            let (this, root) = (Arc::clone(self), root.to_owned());
            or_cancelled(cancel, move || this.state.workspace_cached(Path::new(&root)).map(|workspace| workspace.key)).await??
        };
        let wait = Duration::from_millis(self.recovery_queue_wait_ms.load(Ordering::SeqCst));
        let bound = tokio::time::Instant::now() + wait;
        let mut announced = false;
        loop {
            let ensured = {
                let (this, key) = (Arc::clone(self), key.clone());
                or_cancelled(cancel, move || this.recover_lazily_within(&key, Some(Duration::ZERO))).await?
            };
            let super::recovery::Ensured::Waiting { .. } = ensured else {
                lock(job).hold = None;
                return Ok(());
            };
            let id = {
                let mut live = lock(job);
                live.enter_step("restart-recovery", self.now());
                live.hold = Some(json!({ "id": Value::Null, "reason": "restart-recovery", "workspaceKey": key }));
                live.id.clone()
            };
            if !announced {
                announced = true;
                self.log(json!({ "type": "RECOVERY_WAIT", "id": id, "workspaceKey": key, "waitMs": wait.as_millis() as u64 }));
            }
            tokio::select! {
                _ = self.recovery.until_unclaimed(&key) => {}
                _ = wait_for_cancel(cancel) => {
                    lock(job).hold = None;
                    return Err(coded(QUEUE_CANCELLED, "queued request cancelled"));
                }
                _ = tokio::time::sleep_until(bound) => {
                    lock(job).hold = None;
                    self.log(json!({ "type": "RECOVERY_WAIT_EXPIRED", "id": id, "workspaceKey": key, "waitMs": wait.as_millis() as u64 }));
                    return recovery_wait_refusal(&key, super::recovery::Ensured::Waiting { waited: wait });
                }
            }
        }
    }

    /// The background sweep: every workspace the index did not name.
    fn recover_remaining(&self) {
        let started = std::time::Instant::now();
        for key in self.recovery.remaining() {
            if self.stopping.load(Ordering::SeqCst) {
                return;
            }
            self.recover_lazily(&key);
        }
        let progress = self.recovery.progress();
        self.log(json!({ "type": "RECOVERY_COMPLETE", "recovered": progress.recovered, "total": progress.total, "ms": started.elapsed().as_millis() as u64 }));
    }

    /// Applies the host build rules (`buildRules`) to a root Cargo request. Returns the repository identity the
    /// one-build-per-repository rule claims for a compiling job.
    /// The repository the root claims (one build per app), admission route &
    /// whether it is a read-only observation from a non-primary checkout.
    #[allow(clippy::too_many_arguments)]
    fn check_build_rules(
        &self,
        request: &ManagedAgentRequest,
        workspace: &str,
        argv: &[String],
        compiles: bool,
        compiler: bool,
        adapter: bool,
        gate: Option<&gate_admission::GateBinding>,
    ) -> RkResult<BuildRuleVerdict> {
        use rustright_policy::build_rules::{repository_of, RK_NOT_PRIMARY_CHECKOUT};
        if compiles && !self.journal.recovered.load(Ordering::SeqCst) {
            return Err(coded("RK_RECOVERY_PENDING", format!("prior owned work is unresolved; no new compile can start until recovery proves it stopped: {}", self.recovery_pending_text())));
        }
        let rules = &self.config.build_rules;
        // Tests compile in the broker and run outside it (rustright#135, #145; BROKER-CONTRACT interface item 13). `cargo test` and `bench` are made
        // compile-only at execution (`compile_only_test_argv`); what has no compile-only form is refused here, before the job queues.
        if !compiler && !adapter {
            if let Some(reason) = rustright_policy::build_rules::test_run_refusal(argv) {
                use rustright_policy::build_rules::RK_TESTS_RUN_OUTSIDE_BROKER;
                return Err(coded(RK_TESTS_RUN_OUTSIDE_BROKER, format!("{RK_TESTS_RUN_OUTSIDE_BROKER}: {reason}; tests compile in the broker and run outside it")));
            }
        }
        let repository = repository_of(Path::new(workspace));
        // Astra review 2026-10-26: `compiler` is a root rustc/rustdoc compile. Its argv is not Cargo's, so the argv rules (profile, pipeline effect, grant,
        // local command, slots, forecast) cannot clear it: it takes no grant and is refused where they apply; every other rule, check admission included, judges it as a cargo root.
        let unprofiled = "a root rustc/rustdoc call names no Cargo profile, so it cannot be shown to be a development build; build through cargo";
        // M24 (rustright#119): a converted repository's release, publish and bundle effects start only inside the
        // official pipeline. No grant, origin or caller claim admits a raw one.
        if rustright_policy::build_rules::listed_repository(repository.as_ref(), &canonical_primary_roots(&rules.primary_checkout_roots), &rules.pipeline_enforced) {
            if let Some(reason) = if compiler {
                Some(unprofiled.to_owned())
            } else if adapter {
                None
            } else {
                rustright_policy::build_rules::pipeline_effect(argv, &rules.allowed_profiles)
            } {
                use rustright_policy::build_rules::RK_PIPELINE_REQUIRED;
                return Err(coded(RK_PIPELINE_REQUIRED, format!("{RK_PIPELINE_REQUIRED}: {reason}; {workspace} builds, signs and uploads only through the RustRight pipeline (right-release)")));
            }
        }
        let mut observed_only = false;
        // One output per app (Adrian, 2026-11-03: "i want all dev completely gone. all debug too ... never another, hard block"): every compiling
        // Cargo request is release, whoever sends it. `buildRules.devProfileOnly` is retired: it refused release, the opposite of this rule.
        if !compiler && !adapter {
            if let Some(reason) = rustright_policy::cargo_argv::release_only_refusal(argv) {
                return Err(coded(rustright_policy::cargo_argv::RK_PROFILE_REFUSED, format!("{}: {reason}", rustright_policy::cargo_argv::RK_PROFILE_REFUSED)));
            }
        }
        // rustright#138: from a checkout that is not the primary, only a read-only Cargo observation is admitted (locked
        // `metadata`/`tree`, `metadata --no-deps`); it never compiles, and it holds no managed workspace state.
        // A version probe (`cargo --version`, `rustc -vV`, `rustup target list`) is one too: `command_policy::uncarried_snapshot_probe` lets it run uncarried
        // inside a snapshot, which is no repository (HR ecceaf04 on the Dell: right-release's host-tools `cargo --version` was refused RK_NOT_PRIMARY_CHECKOUT).
        let observation = !compiles && (rustright_policy::build_rules::observation_only_cargo(argv) || rustright_policy::command_policy::uncarried_snapshot_probe(&request.shim, argv));
        if !rules.primary_checkout_roots.is_empty() {
            let roots = canonical_primary_roots(&rules.primary_checkout_roots);
            let primary = repository.as_ref().is_some_and(|r| r.is_primary_under(&roots));
            // One checkout per repository on this host: a second clone directly under a root is not the primary.
            if let Some(r) = repository.as_ref().filter(|_| primary) {
                if let Some(main) = r.origin.as_deref().and_then(|origin| rustright_policy::build_rules::primary_checkout_of(origin, &roots)) {
                    if !rustright_policy::build_rules::same_checkout(&main, &r.toplevel) {
                        if !observation {
                            return Err(coded(
                                RK_NOT_PRIMARY_CHECKOUT,
                                format!(
                                    "{RK_NOT_PRIMARY_CHECKOUT}: {} is a second checkout of {}; its primary checkout is {}: build there",
                                    r.toplevel.display(),
                                    r.origin.as_deref().unwrap_or(""),
                                    main.display()
                                ),
                            ));
                        }
                        observed_only = true;
                    }
                }
            }
            if !primary && observation {
                observed_only = true;
            } else if !primary {
                let what = match &repository {
                    Some(r) if r.linked_worktree => format!("{} is a git worktree", r.toplevel.display()),
                    Some(r) => format!("{} is not a primary checkout", r.toplevel.display()),
                    None => format!("{workspace} is not in a repository"),
                };
                return Err(coded(RK_NOT_PRIMARY_CHECKOUT, format!("{RK_NOT_PRIMARY_CHECKOUT}: {what}; builds run from the app's primary checkout under {}", rules.primary_checkout_roots.join(", "))));
            }
            if observed_only {
                observation_stays_in_workspace(workspace, argv)?;
            }
        }
        let claims = (gate.is_some() || rules.one_build_per_repository) && compiles;
        // Class A runs at gate entry. Every root compile rechecks its immutable gate verdict & live owner here.
        if compiles {
            gate.ok_or_else(|| coded("RK_CLASS_A_INVALID", "a compile requires the gate's passing Class A verdict"))?.recheck()?;
        }
        Ok((if claims { repository.map(|r| r.key()) } else { None }, observed_only))
    }

    fn workspace_cached_for(&self, root: &Path) -> RkResult<Workspace> {
        let workspace = self.state.workspace_cached(root)?;
        let ensured = self.recover_lazily(&workspace.key);
        recovery_wait_refusal(&workspace.key, ensured)?;
        if ensured.changed() {
            return self.state.workspace_cached(root);
        }
        Ok(workspace)
    }

    /// The cache's health check, recovery and stats snapshot every half lease.
    /// Probe failure is not death: the cache decides, this only drives it and acts on confirmed death.
    /// Registers every required periodic task with its period (GB-72): the queue heartbeat, the cache heartbeat (when the cache is enabled), the
    /// maintenance pass (GC, trim, sweeps, retention, the disk floor) and the directory census.
    fn register_periodic_tasks(&self) {
        let now = self.now();
        let gc_interval = self.config.bounds.gc_interval_ms.unwrap_or(DEFAULT_GC_INTERVAL_MS);
        self.tasks.register("queue-heartbeat", GC_TICK.as_millis() as u64, now);
        if let Some(period) = self.cache.with_blocking(|cache| cache.is_enabled().then(|| cache.heartbeat_interval_ms())) {
            self.tasks.register("cache-heartbeat", period, now);
        }
        self.tasks.register("maintenance-gc", gc_interval, now);
        self.tasks.register("directory-census", gc_interval, now);
    }

    /// Interface item 21: once a second, while memory in use is above 80% of the host's total, one token is withheld from the pool (taken
    /// as compilers return them); once it is below 75%, one withheld token goes back. A running root keeps its own token, so it keeps going.
    fn arm_token_throttle(self: &Arc<Self>) {
        let Some(pool) = self.tokens.clone() else { return };
        let Some(total) = rustright_config::host_sizing::detect_total_memory_bytes() else { return };
        let inner = self.clone();
        tokio::spawn(async move {
            let mut ticker = tokio::time::interval(TOKEN_THROTTLE_TICK);
            ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            let mut throttling = false;
            loop {
                ticker.tick().await;
                if inner.stopping.load(Ordering::SeqCst) {
                    return;
                }
                let pool = pool.clone();
                let step = tokio::task::spawn_blocking(move || {
                    // With no root holding a token, tokens a killed compiler took are put back (the pool is reset to its size).
                    let _ = pool.reconcile();
                    let available = rustright_process::host_available_memory_bytes().ok()?;
                    let used_percent = total.saturating_sub(available).saturating_mul(100) / total.max(1);
                    let changed = if used_percent > 80 {
                        pool.withhold_one().ok()?
                    } else if used_percent < 75 {
                        pool.return_one().ok()?
                    } else {
                        false
                    };
                    Some((used_percent, pool.withheld(), changed))
                })
                .await
                .ok()
                .flatten();
                let Some((used_percent, withheld, changed)) = step else { continue };
                if changed && (withheld > 0) != throttling {
                    throttling = withheld > 0;
                    inner.log(json!({
                        "type": if throttling { "COMPILE_TOKENS_THROTTLED" } else { "COMPILE_TOKENS_RESTORED" },
                        "memoryUsedPercent": used_percent,
                        "withheld": withheld,
                    }));
                }
            }
        });
    }

    /// Cargo jobs a root runs with: the pool's size for a Cargo root when the host has a pool, otherwise its grant.
    fn root_jobs(&self, cost_plan: &super::admission::CostPlan, granted: Option<u32>, cargo: bool) -> u32 {
        match &self.tokens {
            Some(pool) if cargo => pool.size(),
            _ => cost_plan.jobs(granted),
        }
    }

    fn arm_cache_heartbeat(self: &Arc<Self>) {
        let period = self.cache.with_blocking(|cache| cache.is_enabled().then(|| cache.heartbeat_interval_ms()));
        let Some(period) = period else { return };
        let inner = self.clone();
        tokio::spawn(async move {
            let mut ticker = tokio::time::interval(Duration::from_millis(period));
            ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            ticker.tick().await;
            loop {
                ticker.tick().await;
                if inner.stopping.load(Ordering::SeqCst) {
                    return;
                }
                // Bounded wait: a wedged probe delays only this tick, never a job or a runtime worker.
                inner.tasks.begin("cache-heartbeat", inner.now());
                let beat = inner.cache.call(CACHE_CLOSE_WAIT, None, |cache| cache.heartbeat()).await;
                match beat {
                    // GB-72: only a heartbeat that ran is progress; a skipped call is not.
                    Ok(()) => inner.tasks.succeed("cache-heartbeat", inner.now()),
                    Err(wait) => {
                        inner.tasks.skip("cache-heartbeat", format!("{wait:?}"));
                        inner.log(json!({ "type": "CACHE_HEARTBEAT_SKIPPED", "reason": format!("{wait:?}") }));
                    }
                }
                inner.drain_cache_events();
            }
        });
    }

    fn now(&self) -> u64 {
        self.clock.now_ms()
    }

    /// GB-55: completes the leftover lease records whose trees are proven gone (`Leases::reconcile_orphans`) on the bounded maintenance pool.
    /// What it retained is logged when it changes, with the reason; nothing unproven is ever read as complete.
    async fn reconcile_leases(self: &Arc<Self>, why: &'static str) {
        let leases = self.legacy_owners.clone();
        let inner = Arc::clone(self);
        // The lease index's periodic full read and the temp sweep run here, on the bounded pool, never on a request (audit R04).
        match self
            .blocking
            .run(LEASE_RECONCILE_DEADLINE, move |cancel| {
                leases.resync_index_if_due();
                leases.sweep_temps_if_due();
                // A claim is completed as unspawned only for a job whose receipt shows that no process ever existed for it
                // (`receipt_shows_no_process`). A job still in the table is never judged here.
                let never_spawned = |id: &str| inner.job(id).is_none() && inner.state.receipt(id).ok().flatten().is_some_and(|receipt| receipt_shows_no_process(&receipt));
                leases.reconcile_orphans(cancel, &never_spawned)
            })
            .await
        {
            Ok(report) if report.changed => {
                let retained: Vec<Value> = report.retained.iter().map(|(record, reason)| json!({ "record": record, "reason": reason })).collect();
                self.log(json!({ "type": "SNAPSHOT_LEASE_RECONCILED", "why": why, "completed": report.completed, "retained": retained }));
            }
            Ok(_) => {}
            Err(stop) => self.log(json!({ "type": "SNAPSHOT_LEASE_RECONCILE_STOPPED", "why": why, "stop": format!("{stop:?}") })),
        }
    }

    fn log(&self, event: Value) {
        let _ = self.logger.append(event);
    }

    fn table(&self) -> MutexGuard<'_, Table> {
        lock(&self.table)
    }

    fn job(&self, id: &str) -> Option<Arc<Mutex<Job>>> {
        self.table().jobs.get(id).cloned()
    }

    /// The snapshot-bound adapter root a nested job runs under, found by walking its parent chain (rustright#190): the job whose receipt lists the
    /// nested children. `None` for a root, and for any child whose root is not a snapshot-bound adapter. Takes the table lock: never call it holding that.
    fn nested_ledger_root(&self, job: &Arc<Mutex<Job>>) -> Option<Arc<Mutex<Job>>> {
        // Its own statement: the job's lock is released before `self.job` takes the table lock.
        let named = lock(job).parent_id.clone()?;
        let parent = self.job(&named)?;
        // The same walk, from the same job and within the same bound, as admission's `snapshot_ancestor`: only roots are ever bound, so for a child of a
        // snapshot-bound adapter root both stop at that root, and admission has already refused any chain this walk could not finish.
        walk_parent_chain(
            parent,
            |job| {
                let live = lock(job);
                (live.parent_id.is_none() && live.gate_binding.is_some(), live.parent_id.clone())
            },
            |id| self.job(id),
        )
        .ok()
        .flatten()
    }

    /// The nearest job bound to a snapshot on `parent`'s chain, `parent` itself first (rustright#190). A nested request names any live job of its tree as its
    /// parent (they share the root's capability token), not necessarily the root, so the containment a snapshot binding imposes is taken from the chain, never
    /// from the named parent alone. Fails closed (`walk_parent_chain`): a chain longer than `MAX_NESTING_DEPTH`, a cycle, or an ancestor the broker no longer
    /// knows is refused.
    fn snapshot_ancestor(&self, parent: &Arc<Mutex<Job>>) -> RkResult<Option<Arc<Mutex<Job>>>> {
        walk_parent_chain(
            parent.clone(),
            |job| {
                let live = lock(job);
                (live.gate_binding.is_some(), live.parent_id.clone())
            },
            |id| self.job(id),
        )
        .map_err(|message| coded("RK_PARENT_NOT_ACTIVE", message))
    }

    /// Lists `child` on its snapshot-bound adapter root `root` at admission, `UNFINISHED` until it ends. `false` when the root's list is already closed (it is
    /// finalizing or finished): the child is then refused rather than left out of the signed receipt. Takes no table lock; safe to call holding it.
    /// Also `false` past `MAX_NESTED_CHILDREN`: the signed list stays bounded and a child is refused rather than dropped from it.
    fn record_nested_child(root: &Arc<Mutex<Job>>, child: &Arc<Mutex<Job>>) -> bool {
        let (child_id, row) = {
            let live = lock(child);
            (live.id.clone(), nested_child_row(&live, "UNFINISHED", Value::Null))
        };
        let mut live = lock(root);
        if live.terminal.is_some() || live.nested_sealed || live.nested_children.len() >= MAX_NESTED_CHILDREN {
            return false;
        }
        let position = live.nested_children.len();
        live.nested_children.push(row);
        live.nested_index.insert(child_id, position);
        true
    }

    /// The full id a client's `requested` id names: itself when it is a known job, else the one live or receipted id
    /// it is a unique prefix of. An unmatched id comes back unchanged so the caller reports its usual not-found.
    fn resolve_job_id(&self, requested: &str) -> RkResult<String> {
        if self.job(requested).is_some() {
            return Ok(requested.to_owned());
        }
        if !is_job_id_prefix(requested) {
            return Ok(requested.to_owned());
        }
        let mut known: Vec<String> = self.table().jobs.keys().cloned().collect();
        known.extend(self.state.receipt_ids_with_prefix(requested)?);
        Ok(resolve_job_prefix(requested, known)?.unwrap_or_else(|| requested.to_owned()))
    }

    fn emit_value(emit: &Emitter, value: Value) -> bool {
        emit(value)
    }

    fn assert_envelope(&self, request: &Value) -> RkResult<()> {
        let protocol = request.get("protocol").and_then(Value::as_str).unwrap_or("");
        check_protocol(protocol)?;
        let runtime = request.get("runtime").ok_or_else(|| RkError::new("RustRight client/broker runtime digest mismatch"))?;
        let parsed: RuntimeIdentity = serde_json::from_value(runtime.clone()).map_err(|_| RkError::new("RustRight client/broker runtime digest mismatch"))?;
        // A job is named by its id, which outlives a runtime change: WATCH, STATUS and CANCEL are served to a client
        // that holds the previous runtime's digest (it is reattaching after a cutover). Everything else is strict.
        let by_id = rustright_protocol::is_by_id_request(request.get("type").and_then(Value::as_str));
        if !by_id && (parsed.version != self.runtime.version || parsed.client_digest != self.runtime.client_digest || parsed.broker_digest != self.runtime.broker_digest) {
            return Err(RkError::new("RustRight client/broker runtime digest mismatch"));
        }
        Ok(())
    }

    /// A PENDING activation fence refuses work. A fence whose installer (`owner`) is gone
    /// and that names this very broker is an abandoned activation of what already runs: it no longer refuses
    /// (rustright#132). One without an owner (an older installer), or naming another runtime, still does.
    fn activation_pending(&self) -> RkResult<bool> {
        let Some(path) = self.config.broker.activation_fence_path.as_deref() else {
            return Ok(false);
        };
        match std::fs::read_to_string(path) {
            Ok(text) => {
                let fence: Value = serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|e| coded("RK_ACTIVATION_FENCE_INVALID", format!("activation fence cannot be read: {e}")))?;
                // E2E L6-06: the gate fails closed. Only the two states the installer writes mean anything: COMMITTED admits, PENDING holds work unless its
                // installer is provably gone. A fence that parses but is not one (an array, no `state`, a state this build never writes) is as unreadable as
                // garbage text, not "not pending".
                match fence.get("state").and_then(Value::as_str) {
                    Some("COMMITTED") => Ok(false),
                    Some("PENDING") => Ok(!self.abandoned_fence_names_this_broker(&fence)),
                    _ => Err(coded("RK_ACTIVATION_FENCE_INVALID", "activation fence cannot be read: it is not an object with a PENDING or COMMITTED state".to_owned())),
                }
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(false),
            Err(error) => Err(coded("RK_ACTIVATION_FENCE_INVALID", format!("activation fence cannot be read: {error}"))),
        }
    }

    /// Whether a PENDING `fence` was left by an installer that is gone (its pid absent, or reused by another process)
    /// for exactly this broker's runtime. Logged once per broker.
    fn abandoned_fence_names_this_broker(&self, fence: &Value) -> bool {
        let Some(owner) = fence.get("owner").and_then(|owner| serde_json::from_value::<rustright_core::ProcessIdentity>(owner.clone()).ok()) else {
            return false;
        };
        let runtime = &fence["runtime"];
        let names_this = runtime.get("version").and_then(Value::as_str) == Some(self.runtime.version.as_str())
            && runtime.get("clientDigest").and_then(Value::as_str) == Some(self.runtime.client_digest.as_str())
            && runtime.get("brokerDigest").and_then(Value::as_str) == Some(self.runtime.broker_digest.as_str());
        if !names_this || !matches!(rustright_process::identity_state(&owner), rustright_process::IdentityState::Gone | rustright_process::IdentityState::Reused) {
            return false;
        }
        if !self.abandoned_fence_logged.swap(true, Ordering::SeqCst) {
            self.log(json!({ "type": "ACTIVATION_FENCE_ABANDONED", "ownerPid": owner.pid, "runtime": runtime["version"] }));
        }
        true
    }

    /// The host values a job keeps, plus the registered toolchain selectors.
    fn runtime_base(&self) -> BTreeMap<String, String> {
        let mut env = BTreeMap::new();
        for key in ["PATH", "LANG", "LC_ALL", "LC_CTYPE", "SystemRoot", "ComSpec"] {
            if let Ok(value) = std::env::var(key) {
                env.insert(key.to_owned(), value);
            }
        }
        // libuv's spawn re-adds these from the parent on Windows when a cleared environment
        // omits them; without them rustc cannot locate link.exe. Nothing beyond that set is passed.
        if cfg!(windows) {
            add_libuv_windows_variables(&mut env, |key| std::env::var(key).ok());
        }
        // Account identity is selected by the broker, never accepted from callers.
        if cfg!(target_os = "macos") {
            if let Ok(home) = std::env::var("HOME") {
                env.insert("HOME".into(), home);
            }
        }
        if let Some(toolchain) = &self.rustup_toolchain {
            env.insert("RUSTUP_TOOLCHAIN".into(), toolchain.clone());
        }
        if let Some(library) = self.dyld_fallback_library_path() {
            env.insert("DYLD_FALLBACK_LIBRARY_PATH".into(), library);
        }
        env
    }

    /// `DYLD_FALLBACK_LIBRARY_PATH` is set only on macOS, from the registered toolchain's `lib`.
    fn dyld_fallback_library_path(&self) -> Option<String> {
        (cfg!(target_os = "macos") && !self.toolchain_library_path.is_empty()).then(|| self.toolchain_library_path.clone())
    }

    /// Managed shims first, then the registered toolchain, then the ambient PATH.
    fn path_value(&self) -> String {
        let delimiter = if cfg!(windows) { ";" } else { ":" };
        let ambient = std::env::var("PATH").unwrap_or_default();
        format!("{}{delimiter}{}{delimiter}{ambient}", self.agent_bin, self.toolchain_bin)
    }

    /// The validated socket (Unix) or pipe (Windows).
    fn broker_endpoint(&self) -> RkResult<String> {
        let (value, field) = if cfg!(windows) { (self.config.windows_pipe.clone(), "windowsPipe") } else { (self.config.unix_socket.clone(), "unixSocket") };
        value.filter(|endpoint| !endpoint.is_empty()).ok_or_else(|| RkError::new(format!("validated broker {field} is required")))
    }

    /// The environment a root receives when no cache applies.
    fn managed_environment(&self, workspace: Option<&Workspace>, root_id: &str, root_token: &str) -> BTreeMap<String, String> {
        let cargo_home = self.state.paths().base.join("global").join("cargo-home").to_string_lossy().into_owned();
        let rustup_home = self.rustup_home.clone().unwrap_or_else(|| {
            let toolchain = self.config.defaults.toolchain.clone().unwrap_or_else(|| "default".into());
            let key = hex::encode(Sha256::digest(toolchain.as_bytes()));
            self.state.paths().base.join("global").join("toolchains").join(&key[..24]).to_string_lossy().into_owned()
        });
        let mut env = BTreeMap::from([("CARGO_HOME".to_owned(), cargo_home), ("RUSTUP_HOME".to_owned(), rustup_home)]);
        if let Some(workspace) = workspace {
            let target = workspace.layout.target.to_string_lossy().into_owned();
            let temp = workspace.layout.temp.to_string_lossy().into_owned();
            env.insert("CARGO_TARGET_DIR".into(), target.clone());
            env.insert("CARGO_BUILD_TARGET_DIR".into(), target);
            for key in ["TMPDIR", "TMP", "TEMP"] {
                env.insert(key.into(), temp.clone());
            }
        }
        env.insert("RUSTRIGHT_PARENT_REQUEST_ID".into(), root_id.to_owned());
        env.insert(JOB_ID_MARKER.into(), root_id.to_owned());
        env.insert("RUSTRIGHT_PARENT_CAPABILITY_TOKEN".into(), root_token.to_owned());
        env
    }

    /// Whether a cutover drain is pending on the control root (else the external root).
    fn cutover_drain_pending(&self) -> RkResult<bool> {
        let control_root = self.config.broker.control_root.as_deref().unwrap_or(&self.config.broker.external_root.path);
        rustright_service::cutover::cutover_drain_pending(Path::new(control_root))
    }

    /// The roots and endpoint THIS broker answers with (RA-18, GB-63): read from the configuration it was started from, never from the client's environment or
    /// request, so a doctor or storage report can compare what a client asked for with what answered. Additive to the probe's `STATUS` (a client that reads only
    /// `state` and `runtime` is unaffected). A value the broker does not hold is `null`, never a default: `controlRoot` is `null` when the configuration names
    /// none (the data root then also holds the control files), and `endpoint` is the unix socket or Windows pipe of the configuration, `null` when it names none.
    fn answering_roots(&self) -> Value {
        let config = &self.config;
        let endpoint = if cfg!(windows) { config.windows_pipe.clone() } else { config.unix_socket.clone() };
        json!({
            "schema": "rustright.answering-roots.v1",
            "source": "answering-broker-config",
            "dataRoot": config.broker.external_root.path,
            // RightKit's root, where `snapshots` are (the managed-roots contract): `broker.gateRoot`, else the data root. Additive: a gate that reads only `dataRoot` is unaffected on a single-root host.
            "gateRoot": config.broker.gate_root(),
            "controlRoot": config.broker.control_root,
            "stateFile": config.broker.state_file,
            // Where receipts are written (the state's own path), not `broker.receiptsDir`, which nothing writes to (audit F07).
            "receiptsDir": rustright_state::receipts_dir(Path::new(&config.broker.external_root.path)),
            "endpoint": endpoint,
            "runtimeVersion": self.runtime.version,
        })
    }

    async fn dispatch(self: Arc<Self>, request: Value, emit: Emitter, disconnect: Disconnect) {
        let runtime_value = serde_json::to_value(&self.runtime).unwrap_or(Value::Null);
        Self::emit_value(&emit, json!({ "type": "HANDSHAKE", "runtime": runtime_value, "capabilities": self.capabilities }));
        if let Err(error) = self.assert_envelope(&request) {
            Self::emit_value(&emit, reject_event(&error.message, None));
            return;
        }
        if self.stopping.load(Ordering::SeqCst) {
            // Retryable: the client waits out the restart and asks again (it never resubmits what it was given an id for).
            Self::emit_value(&emit, reject_event("runtime cutover drain is pending: RustRight broker is stopping", Some("RK_CUTOVER_DRAIN_PENDING")));
            return;
        }
        let is_probe = request.get("type").and_then(Value::as_str) == Some("STATUS") && request.get("id").and_then(Value::as_str) == Some("runtime-health-probe");
        // The fence is a file read and a process probe: off the async workers.
        let pending = {
            let inner = self.clone();
            tokio::task::spawn_blocking(move || inner.activation_pending()).await.unwrap_or_else(|error| Err(coded("RK_ACTIVATION_FENCE_INVALID", format!("activation fence cannot be read: {error}"))))
        };
        match pending {
            Ok(true) if is_probe => {
                Self::emit_value(&emit, json!({ "type": "STATUS", "id": "runtime-health-probe", "state": "ACTIVATION_PENDING", "runtime": self.runtime, "roots": self.answering_roots() }));
                return;
            }
            Ok(true) => {
                Self::emit_value(&emit, reject_event("runtime activation is pending", Some("RK_ACTIVATION_PENDING")));
                return;
            }
            Ok(false) => {}
            Err(error) => {
                Self::emit_value(&emit, reject_event(&error.message, error.code.map(|c| c.as_str())));
                return;
            }
        }
        if is_probe {
            // `state` says the broker answers (the installer waits on it). `admission` says whether it takes work, and why not.
            Self::emit_value(
                &emit,
                json!({ "type": "STATUS", "id": "runtime-health-probe", "state": "READY", "runtime": self.runtime, "roots": self.answering_roots(), "admission": admission_json(self.admission_block()) }),
            );
            return;
        }
        // A cutover holds admitted work rather than refusing it (#102): the request is journaled and queued like any
        // other, and nothing new starts until the fence is gone (see `pass_gate`).
        if is_root_admission(&request) && self.hold_active() {
            self.log(json!({ "type": "ADMISSION_HELD", "reason": "cutover-fence" }));
        }
        // Evidence class is validated from the raw payload in `normalize`, so an unknown
        // value gets its typed code instead of failing the whole typed parse.
        let parsed: BrokerRequest = match serde_json::from_value(without_evidence_class(&request)) {
            Ok(parsed) => parsed,
            Err(_) => {
                Self::emit_value(&emit, reject_event("registered broker job operation is required", None));
                return;
            }
        };
        let outcome: RkResult<()> = match parsed {
            // Read-only: the plan retention would apply. Toolchains now; the generation plan joins it here.
            BrokerRequest::PrunePlan(_) => {
                let pass = self.clone();
                let toolchains = tokio::task::spawn_blocking(move || pass.toolchain_retention(true)).await.unwrap_or_else(|error| json!({ "error": error.to_string() }));
                Self::emit_value(&emit, json!({ "type": "PRUNE_PLAN", "dryRun": true, "plan": { "toolchains": toolchains, "dataRoot": self.config.broker.external_root.path } }));
                Ok(())
            }
            BrokerRequest::DrainStatus(_) => {
                let mut in_flight = self.drain_in_flight();
                let admitting = self.admitting.load(Ordering::SeqCst);
                let (running, resident) = self.running_summaries();
                let non_idempotent = running.iter().filter(|summary| summary["idempotency"] == "non-idempotent").count();
                // Disk ownership & admissions are part of the stop proof, including terminal unreaped trees.
                // An unreadable census refuses the status; it can never manufacture an idle answer.
                let counting = self.clone();
                match tokio::task::spawn_blocking(move || {
                    let uncertain = journal_impl::uncertain_admission_ids(&counting)?;
                    let persisted = journal_impl::drain_census(&counting)?;
                    Ok::<_, RkError>((uncertain, persisted))
                })
                .await
                {
                    Ok(Ok((uncertain, persisted))) => {
                        let mut ids: std::collections::HashSet<String> = in_flight.iter().filter_map(|row| row["id"].as_str().map(str::to_owned)).collect();
                        for row in &persisted {
                            if row["id"].as_str().is_none_or(|id| ids.insert(id.to_owned())) {
                                in_flight.push(row.clone());
                            }
                        }
                        Self::emit_value(
                            &emit,
                            json!({
                                "type": "DRAIN_STATUS",
                                "open": in_flight.len() + admitting,
                                "running": running.len().max(persisted.len()),
                                "admitting": admitting,
                                "uncertainAdmissions": uncertain,
                                "admissionsReconciled": self.admissions_reconciled.load(Ordering::SeqCst),
                                "queued": self.queued_roots(),
                                "resident": resident,
                                "held": self.hold_active(),
                                "nonIdempotentRunning": non_idempotent,
                                "inFlight": in_flight,
                                "persistedOwnership": persisted,
                            }),
                        );
                        Ok(())
                    }
                    Ok(Err(error)) => Err(error),
                    Err(error) => Err(RkError::new(format!("drain ownership census failed: {error}"))),
                }
            }
            BrokerRequest::SnapshotStatus(query) => {
                let pass = self.clone();
                let failure = snapshot_idle::unknown(&query, "snapshot status worker failed");
                let response = tokio::task::spawn_blocking(move || pass.snapshot_status(&query)).await.unwrap_or(failure);
                Self::emit_value(&emit, response);
                Ok(())
            }
            BrokerRequest::StorageGc(gc) => self.storage_gc(gc.is_dry_run(), gc.is_lead(), &emit).await,
            // Answered by the front gate before a request reaches the job service (it touches no job); one that arrives here was not.
            BrokerRequest::PauseAdmission(_) | BrokerRequest::ResumeAdmission(_) => Err(RkError::new("admission control is answered by the broker front gate, not the job service")),
            BrokerRequest::Shutdown(_) => Err(RkError::new("SHUTDOWN is answered by the broker front gate, not the job service")),
            BrokerRequest::List(_) => {
                let queue = self.queue_index();
                let recent = self.recent(&queue);
                Self::emit_value(&emit, json!({ "type": "LIST", "broker": self.broker_status(), "owners": self.owner_summary(), "inFlight": self.in_flight_with(&queue), "recent": recent }));
                Ok(())
            }
            BrokerRequest::Submit(submit) => {
                let rustright_protocol::ManagedAgentJob::ManagedAgent(agent) = submit.job;
                let raw_job = request.get("job").cloned().unwrap_or(Value::Null);
                match supplied_request_id(&request) {
                    Ok(supplied) => self.submit_and_watch(&agent, &raw_job, supplied, &emit, &disconnect, false).await,
                    Err(error) => Err(error),
                }
            }
            BrokerRequest::ManagedAgent(agent) => match supplied_request_id(&request) {
                Ok(supplied) => self.submit_and_watch(&agent, &request, supplied, &emit, &disconnect, true).await,
                Err(error) => Err(error),
            },
            BrokerRequest::Watch(job) => match self.resolve_job_id(&job.id) {
                Ok(id) => self.watch_attached(&id, &emit, &disconnect, None).await.map(|_| ()),
                Err(error) => Err(error),
            },
            BrokerRequest::Status(job) => self.resolve_job_id(&job.id).and_then(|id| self.status(&id, &emit)),
            BrokerRequest::Promote(promote) => self.promote(&promote, &emit),
            BrokerRequest::QuietAcquire(acquire) => self.quiet_acquire(&acquire, &emit, &disconnect).await,
            BrokerRequest::QuietRelease(release) => self.quiet_release(&release.id, &emit),
            BrokerRequest::QuietStatus(_) => self.quiet_status(&emit),
            BrokerRequest::Cancel(mut cancel) => match self.resolve_job_id(&cancel.id) {
                Ok(id) => {
                    cancel.id = id;
                    // B01: the typed request has no caller field; an optional `requester` object beside it is read from the raw request.
                    self.cancel_by(&cancel, caller_from_wire(request.get("requester")), &emit).await
                }
                Err(error) => Err(error),
            },
        };
        if let Err(error) = outcome {
            Self::emit_value(&emit, reject_event(&error.message, error.code.map(|c| c.as_str())));
        }
    }

    /// An adapter's environment: cleared, then the broker's injections (its own PATH and locale, HOME, the job
    /// markers, a per-job TMPDIR on the data volume), then only the request keys the adapter registers. No
    /// Cargo or Rust variables reach it.
    fn adapter_environment(&self, id: &str, spec: &rustright_policy::adapter::AdapterSpec, runtime: &[(String, String)], request: &[(String, String)]) -> RkResult<BTreeMap<String, String>> {
        let mut environment: BTreeMap<String, String> = runtime
            .iter()
            .filter(|(key, _)| {
                let upper = key.to_ascii_uppercase();
                // The broker's own `RUSTRIGHT_*` names (job id, socket, parent capability) pass: a compile adapter's child
                // needs them to make its nested requests. Every other Cargo or Rust variable stays out.
                let rust = upper.starts_with("RUST") && !upper.starts_with("RUSTRIGHT_");
                !(upper.starts_with("CARGO") || rust || upper == "DYLD_FALLBACK_LIBRARY_PATH" || upper == "SCCACHE_DIR")
            })
            .cloned()
            .collect();
        if spec.lane == "TEST" {
            environment.insert(UNDER_TEST_MARKER.into(), "1".into());
        } else {
            environment.remove(UNDER_TEST_MARKER);
        }
        let temp = self.state.paths().job_temp.join(job_temp_name(id));
        std::fs::create_dir_all(&temp).map_err(|e| RkError::new(format!("job temp {}: {e}", temp.display())))?;
        let temp = temp.to_string_lossy().into_owned();
        for key in ["TMPDIR", "TMP", "TEMP"] {
            environment.insert(key.into(), temp.clone());
        }
        for (key, value) in request {
            // Never overrides an injection or a loader variable, whatever the registry lists.
            if rustright_policy::adapter::is_reserved_env_key(key) || environment.contains_key(key) {
                return Err(coded(rustright_policy::adapter::RK_ADAPTER_ENV_DENIED, format!("environment key {key:?} is broker-controlled")));
            }
            if !spec.env.iter().any(|allowed| allowed == key) {
                return Err(coded(rustright_policy::adapter::RK_ADAPTER_ENV_DENIED, format!("environment key {key:?} is not registered for this adapter")));
            }
            environment.insert(key.clone(), value.clone());
        }
        Ok(environment)
    }

    async fn record_termination_signal(&self, signal: &str, detail: Value) {
        if !matches!(signal, "SIGINT" | "SIGTERM") {
            return;
        }
        let mut active: Vec<String> = self
            .table()
            .jobs
            .values()
            .filter_map(|job| {
                let job = lock(job);
                job.is_live().then(|| job.id.clone())
            })
            .collect();
        active.sort();
        let mut event = json!({ "type": "BROKER_TERMINATION_SIGNAL", "signal": signal, "activeRequestIds": active });
        if let (Some(target), Some(extra)) = (event.as_object_mut(), detail.as_object()) {
            for (key, value) in extra {
                target.entry(key.clone()).or_insert_with(|| value.clone());
            }
        }
        self.log(event);
        let _ = self.logger.flush();
    }

    fn log_shutdown_phase(&self, phase: &str, started: std::time::Instant) {
        self.log(json!({ "type": "SHUTDOWN_PHASE", "phase": phase, "ms": started.elapsed().as_millis() as u64 }));
    }

    /// Refuse new work, cancel every owned job, then stop this broker's cache gateway.
    async fn shutdown(self: &Arc<Self>) {
        if self.stopping.swap(true, Ordering::SeqCst) {
            return;
        }
        // A quiet lease ends with the broker: its gate comes down so the jobs being stopped are not held by it.
        self.quiet_shutdown();
        let phase_started = std::time::Instant::now();
        self.stop_jobs().await;
        self.log_shutdown_phase("jobs", phase_started);
        let phase_started = std::time::Instant::now();
        // Closing the cache stops its gateway child. Bounded: a wedged cache must not hold shutdown.
        if let Err(wait) = self.cache.call_always(CACHE_CLOSE_WAIT, |cache| cache.close()).await {
            self.log(json!({ "type": "CACHE_CLOSE_SKIPPED", "reason": format!("{wait:?}") }));
        }
        self.log_shutdown_phase("cache-close", phase_started);
        self.log(json!({ "type": "BROKER_STOPPED" }));
        let _ = self.logger.flush();
        self.logger.close();
    }
}

/// Longest shutdown waits for cancelled jobs to finish before leaving them to the exit-time process kill.
const JOB_DRAIN_DEADLINE: Duration = Duration::from_secs(10);

/// A registry token travels only as `credentialStdin`, and only to a capability
/// that pipes it. The token itself is never echoed in the refusal.
pub(crate) fn validate_credential_stdin(pipes_credential: bool, credential: Option<&str>) -> RkResult<()> {
    if pipes_credential {
        let valid = credential.is_some_and(|value| !value.trim().is_empty() && value.encode_utf16().count() <= 8192 && !value.contains(['\0', '\r', '\n']));
        if !valid {
            return Err(coded("RK_CREDENTIAL_REQUIRED", "cargo login needs the registry token on stdin: run `rustright cargo login` and paste it at the prompt, or pipe it in"));
        }
    } else if credential.is_some() {
        return Err(coded("RK_CREDENTIAL_UNEXPECTED", "credentialStdin is accepted only for cargo login"));
    }
    Ok(())
}

pub(crate) fn redact_credential_argv(shim: &str, argv: &[String]) -> Vec<String> {
    if shim != "cargo" {
        return argv.to_vec();
    }
    let masked: Vec<String> = match argv.iter().position(|value| value == "login") {
        None => argv.to_vec(),
        Some(login) => {
            let mut out = argv[..=login].to_vec();
            out.extend(argv[login + 1..].iter().map(|value| if value.starts_with('-') && !value.starts_with("--token") { value.clone() } else { "<redacted>".to_owned() }));
            out
        }
    };
    masked
        .iter()
        .enumerate()
        .map(|(index, value)| {
            if value.starts_with("--token=") {
                "--token=<redacted>".to_owned()
            } else if index > 0 && masked[index - 1] == "--token" {
                "<redacted>".to_owned()
            } else {
                value.clone()
            }
        })
        .collect()
}

/// The environment variable that carries the broker endpoint.
const BROKER_ENDPOINT_KEY: &str = "RUSTRIGHT_BUILD_BROKER_SOCKET";

/// The cancel reason of a job that waited QUEUED past `limits.queueDeadlineMs` (BR7, rustright#212).
const QUEUE_DEADLINE_REASON: &str = "queue-deadline";

/// The longest parent chain a nested request may name (rustright#190). The broker itself names the root as every descendant's parent (chain length 1); the
/// bound only refuses a request naming a deeper chain or a cycle, so a descendant is never admitted without its snapshot ancestor's containment and listing.
pub(super) const MAX_NESTING_DEPTH: usize = 64;

/// Walks a nested request's parent chain from `start` (the named parent, examined first) to the first job `inspect` reports as the one sought, examining at most
/// `MAX_NESTING_DEPTH` jobs: `start` and up to `MAX_NESTING_DEPTH - 1` ancestors (rustright#190). `inspect` gives (sought, the job's parent id). Admission's
/// containment (`snapshot_ancestor`) and the signed child listing (`nested_ledger_root`) both walk through here, so they stop at the same job within the same bound.
/// `Ok(None)`: a root is reached and none was sought. `Err` (fail closed): the chain is longer than the bound or loops back on itself, or it names a job `lookup`
/// does not know.
pub(super) fn walk_parent_chain<T>(start: T, inspect: impl Fn(&T) -> (bool, Option<String>), lookup: impl Fn(&str) -> Option<T>) -> Result<Option<T>, String> {
    let mut current = start;
    for _ in 0..MAX_NESTING_DEPTH {
        let (sought, above) = inspect(&current);
        if sought {
            return Ok(Some(current));
        }
        let Some(above) = above else { return Ok(None) };
        current = lookup(&above).ok_or_else(|| format!("nested parent chain names an unknown request {above}"))?;
    }
    Err(format!("nested parent chain is longer than {MAX_NESTING_DEPTH} requests"))
}

/// The most nested children one snapshot-bound adapter root lists in its signed receipt (rustright#190); a child past it is refused, never left out.
const MAX_NESTED_CHILDREN: usize = 8192;

/// How long one wait for a root's compile token lasts before it checks for a cancel.
/// A pooled root refused because the host's compile-token pool failed (interface item 21): it never runs without its token.
const RK_COMPILE_TOKEN_UNAVAILABLE: &str = "RK_COMPILE_TOKEN_UNAVAILABLE";

/// How often the compile-token throttle reads the host's memory (interface item 21).
const TOKEN_THROTTLE_TICK: Duration = Duration::from_secs(1);

/// Start of the cancel reason of a build a newer run of the same app superseded (`SUPERSEDED`): `superseded by run <run> (job <id>)`.
const SUPERSEDED_PREFIX: &str = "superseded by run ";

/// Internal cancel reason of a cutover drain that cancels live work (`DRAIN`).
const DRAIN_REASON: &str = "cutover-drain";

/// The typed `cancelReason` of an internal cancel reason: `USER`, `CLIENT_DISCONNECT`, `DRAIN`,
/// `DEADLINE`, `WATCHDOG` (stall and lock-wait watchdogs), `SHUTDOWN`, plus `CACHE_UNAVAILABLE`
/// for the one other path. A delegated child's `parent-X` reason has the typed reason of `X`.
pub(super) fn cancel_kind_for(reason: &str) -> &'static str {
    match reason {
        "explicit-cancel" => "USER",
        "client-disconnected" => "CLIENT_DISCONNECT",
        _ if reason.starts_with(SUPERSEDED_PREFIX) => "SUPERSEDED",
        DRAIN_REASON => "DRAIN",
        "admission-closed" => "ADMISSION_CLOSED",
        "deadline" | "class-deadline" | "read-only-deadline" | "test-run-cap" | QUEUE_DEADLINE_REASON => "DEADLINE",
        "stalled" | "lock-wait-timeout" => "WATCHDOG",
        "broker-shutdown" => "SHUTDOWN",
        "sccache-unavailable" => "CACHE_UNAVAILABLE",
        // B01: the two reasons the broker raises that used to fall to UNKNOWN. `parent-exited` is matched before the `parent-` prefix, which would
        // otherwise read it as a child of a reason named `exited`.
        "gate-owner-lost" => "GATE_OWNER_LOST",
        "parent-exited" => "PARENT_EXITED",
        _ => match reason.strip_prefix("parent-") {
            Some(inner) => cancel_kind_for(inner),
            None => "UNKNOWN",
        },
    }
}

/// Why a [`closure_step`] ended without a result.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum ClosureStop {
    Cancelled,
    Deadline,
    Failed,
}

/// The variables libuv's `uv_spawn` copies from the parent on Windows when the child environment
/// omits them (`required_vars` in libuv `src/win/process.c`). The broker passes exactly these.
const LIBUV_WINDOWS_REQUIRED: [&str; 11] = ["HOMEDRIVE", "HOMEPATH", "LOGONSERVER", "PATH", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERDOMAIN", "USERNAME", "USERPROFILE", "WINDIR"];

/// The signed `descendants` claim. `tree-contained` only when the tree was confirmed reaped and nothing of
/// the job is known alive: on macOS a clean marker scan on every attempt; on Windows the job object, which
/// the reap closes. Elsewhere, or when a scan failed, it is `unverified`; a known survivor makes it
/// `escaped`, with the rows.
/// `admission` in `health.json` and the health probe: `{open: true}`, or `{open: false, reason}` while new work is refused.
pub(crate) fn admission_json(block: Option<String>) -> Value {
    match block {
        Some(reason) => json!({ "open": false, "reason": reason }),
        None => json!({ "open": true }),
    }
}

pub(super) fn descendants_claim(scan: SurvivorScan, survivors: &[Value], reaped: bool) -> Value {
    if scan == SurvivorScan::Escaped {
        return json!({ "status": "escaped", "reason": "processes carrying the job's marker outlived it", "survivors": survivors });
    }
    if scan == SurvivorScan::Stopped {
        // Still an escape for the signed claim: the tree was not contained. `stopped` says the broker ended every one of them.
        return json!({ "status": "escaped", "reason": "processes carrying the job's marker outlived it; the broker stopped every one", "stopped": true, "survivors": survivors });
    }
    if !reaped {
        return json!({ "status": "unverified", "reason": "the job's process tree was not confirmed reaped" });
    }
    match scan {
        SurvivorScan::Failed => json!({ "status": "unverified", "reason": "the survivor scan was incomplete" }),
        SurvivorScan::NotRun => json!({ "status": "unverified", "reason": "no survivor scan ran" }),
        SurvivorScan::Clean if cfg!(any(target_os = "macos", windows)) => json!({ "status": "tree-contained" }),
        SurvivorScan::Clean => json!({ "status": "unverified", "reason": "this platform cannot scan for survivors" }),
        SurvivorScan::Escaped | SurvivorScan::Stopped => unreachable!("handled above"),
    }
}

/// The retryable refusal for a workspace whose restart recovery another thread is still running when the bounded wait ends (GB-78): nothing is admitted
/// on it, and it is neither an admission failure nor a completed recovery.
const RK_RECOVERY_PENDING: &str = "RK_RECOVERY_PENDING";

/// The incremental directory census's state (GB-40): where the next pass resumes, and what the last whole pass found.
#[derive(Default)]
struct CensusState {
    /// The last top-level name measured by an unfinished pass; the next step resumes after it.
    cursor: Option<String>,
    /// Classes and unregistered entries measured so far by the unfinished pass.
    partial: Option<rustright_service::leftovers::Census>,
    /// When the last whole pass finished (the broker's clock), and its summary event.
    last_finished_ms: Option<u64>,
    last: Option<Value>,
    /// Another step is running.
    running: bool,
}

/// How many top-level entries of the managed root one census step measures (GB-40).
const CENSUS_STEP_ENTRIES: usize = 500;
/// The most one census step may run.
const CENSUS_STEP_DEADLINE: Duration = Duration::from_secs(60);

/// The maintenance pass's in-flight claim (GB-39): it is taken when a pass starts and released when the pass's own future ends, by whatever
/// way (normal tail, early return, panic, abort), never when a waiter gave up. A second pass that finds it taken answers BUSY and mutates nothing.
struct GcFlight(Arc<Inner>);

impl GcFlight {
    /// `None` when a pass is already in flight.
    fn claim(inner: &Arc<Inner>) -> Option<Self> {
        (!inner.gc_in_flight.swap(true, Ordering::SeqCst)).then(|| Self(inner.clone()))
    }
}

impl Drop for GcFlight {
    fn drop(&mut self) {
        self.0.gc_in_flight.store(false, Ordering::SeqCst);
    }
}

/// How often, and for how long, a terminal write that failed is retried.
const RECEIPT_RETRY_EVERY: Duration = Duration::from_secs(5);
const RECEIPT_RETRY_FOR: Duration = Duration::from_secs(60 * 60);

/// Exit code of a job the stall watchdog stopped (as `timeout(1)` uses), distinct from the tool's own codes.
const STALL_EXIT_CODE: i32 = 124;
/// A job that has waited on a file lock this long is ended with `RK_LOCK_WAIT_TIMEOUT`; shorter waits are not stalls.
const LOCK_WAIT_LIMIT_MS: u64 = 60 * 60_000;
/// Reason a job ended after waiting on a file lock for [`LOCK_WAIT_LIMIT_MS`].
const RK_LOCK_WAIT_TIMEOUT: &str = "RK_LOCK_WAIT_TIMEOUT";

enum LockSignal {
    Waiting(&'static str),
    Resumed,
    None,
}

/// What the last pre-admission budget pass did, for the next compile roots inside [`BUDGET_PASS_WINDOW_MS`].
#[derive(Clone)]
struct BudgetVerdict {
    at_ms: u64,
    /// The other workspaces' measured bytes after the pass, the number the verdict was reached on.
    others: u64,
    /// The pass's `STORAGE_LOW` record, which a root that takes this verdict carries in its receipt.
    storage: Value,
}

impl BudgetVerdict {
    /// Whether a root that now sees `others` bytes in the other workspaces may take this verdict: it is inside the
    /// window, and the pass was made on at least as much as the root sees (more than that was never made room for).
    fn covers(&self, now_ms: u64, cap: Option<u64>, others: u64) -> bool {
        now_ms.saturating_sub(self.at_ms) < BUDGET_PASS_WINDOW_MS && (cap.is_none() || others <= self.others)
    }
}

#[cfg(test)]
mod cancel_kind_tests {
    use super::{cancel_kind_for, provenance_for, source_wire};

    #[test]
    fn every_reason_the_broker_raises_has_its_own_cancel_kind_and_provenance() {
        for (reason, kind, provenance) in [
            ("explicit-cancel", "USER", "USER_CANCEL"),
            ("client-disconnected", "CLIENT_DISCONNECT", "CLIENT_DISCONNECT"),
            ("broker-shutdown", "SHUTDOWN", "BROKER_SHUTDOWN"),
            ("stalled", "WATCHDOG", "STALL_WATCHDOG"),
            ("lock-wait-timeout", "WATCHDOG", "STALL_WATCHDOG"),
            ("deadline", "DEADLINE", "DEADLINE"),
            ("class-deadline", "DEADLINE", "DEADLINE"),
            ("read-only-deadline", "DEADLINE", "DEADLINE"),
            ("queue-deadline", "DEADLINE", "DEADLINE"),
            ("test-run-cap", "DEADLINE", "DEADLINE"),
            ("sccache-unavailable", "CACHE_UNAVAILABLE", "CACHE_UNAVAILABLE"),
            ("gate-owner-lost", "GATE_OWNER_LOST", "GATE_OWNER_LOST"),
            ("parent-exited", "PARENT_EXITED", "PARENT_EXITED"),
            ("admission-closed", "ADMISSION_CLOSED", "ADMISSION_CLOSED"),
        ] {
            assert_eq!(cancel_kind_for(reason), kind, "{reason}");
            assert_eq!(provenance_for(reason), provenance, "{reason}");
        }
        // A delegated child's `parent-X` takes X's kind, and a provenance of its parent's cancel.
        assert_eq!(cancel_kind_for("parent-explicit-cancel"), "USER");
        assert_eq!(cancel_kind_for("parent-gate-owner-lost"), "GATE_OWNER_LOST");
        assert_eq!(provenance_for("parent-explicit-cancel"), "PARENT_CANCEL");
        // Only a string no code path raises is UNKNOWN.
        assert_eq!(cancel_kind_for("never-raised"), "UNKNOWN");
        assert_eq!(provenance_for("never-raised"), "UNKNOWN");
    }

    #[test]
    fn every_client_source_has_its_own_wire_name() {
        use rustright_protocol::CancellationSource as C;
        assert_eq!(source_wire(C::UserCancel), "USER_CANCEL");
        assert_eq!(source_wire(C::OperatorCancel), "OPERATOR_CANCEL");
        assert_eq!(source_wire(C::ClientSignal), "CLIENT_SIGNAL");
        assert_eq!(source_wire(C::ParentCancel), "PARENT_CANCEL");
        assert_eq!(source_wire(C::StorageFloor), "STORAGE_FLOOR");
        assert_eq!(source_wire(C::ContainmentFailure), "CONTAINMENT_FAILURE");
    }
}

#[cfg(test)]
mod job_temp_name_tests {
    use super::job_temp_name;

    #[test]
    fn an_adapter_jobs_temp_folder_is_named_by_the_first_thirteen_characters_of_its_id() {
        let id = "6dca9fa9-a6b8-4888-9e0c-e8077dd7cdb0";
        assert_eq!(job_temp_name(id), "6dca9fa9-a6b8");
        assert_eq!(job_temp_name("job-1"), "job-1");
        assert_eq!(job_temp_name(""), "");
        // The Mac's job temp root is 38 characters: with this name, 53 of a Unix socket path's 104 bytes are left under it, where the full id left 30.
        assert_eq!("/Volumes/D/.rightkit-managed/tmp/jobs/".len() + job_temp_name(id).len(), 51);
    }
}

#[cfg(test)]
mod receipt_shows_no_process_tests {
    use super::receipt_shows_no_process;
    use serde_json::json;

    #[test]
    fn a_claim_is_settled_only_by_a_receipt_that_shows_no_process_ever_existed() {
        // The two receipts that kept the fixture's snapshot busy on the Mac from 30 October to 17 November: failed at the snapshot bind, before a spawn.
        let failed_before_spawn = json!({"state": "FAILED", "reason": "RK_CHECK_ERROR", "exitCode": 125, "terminalAt": "2026-10-30T14:13:58.995Z", "processOwnership": null, "reap": null});
        assert!(receipt_shows_no_process(&failed_before_spawn));
        assert!(receipt_shows_no_process(&json!({"state": "REJECTED"})));
        let mut with_null_start = failed_before_spawn.clone();
        with_null_start["startedAt"] = json!(null);
        assert!(receipt_shows_no_process(&with_null_start));
        // A process existed: an owner is recorded, whatever the reap says.
        let mut owned = failed_before_spawn.clone();
        owned["processOwnership"] = json!({"pid": 4242});
        assert!(!receipt_shows_no_process(&owned));
        let mut started = failed_before_spawn.clone();
        started["startedAt"] = json!("2026-10-30T14:13:57.000Z");
        assert!(!receipt_shows_no_process(&started));
        let mut pending = failed_before_spawn.clone();
        pending["reap"] = json!({"status": "REAP_PENDING", "reaped": false});
        assert!(!receipt_shows_no_process(&pending));
        // A receipt that says nothing about a process (a forced terminal receipt lacks both fields), and one that is not terminal.
        assert!(!receipt_shows_no_process(&json!({"state": "FAILED", "exitCode": 125, "terminalAt": "2026-10-30T14:13:58.995Z", "forced": true})));
        let mut not_terminal = failed_before_spawn.clone();
        not_terminal.as_object_mut().unwrap().remove("terminalAt");
        assert!(!receipt_shows_no_process(&not_terminal));
    }
}
