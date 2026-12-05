//! Broker configuration.
//!
//! Validation runs on `serde_json::Value`, so each error names the offending
//! field exactly. The validated result is the typed
//! [`BrokerConfig`], whose serde shape uses the same camelCase names as
//! `config.json`.

use crate::host_sizing::{compiler_cache_host_clamp, target_cache_host_clamp, HOST_DERIVED_BOUNDS, RETIRED_HOST_BOUNDS};
use crate::paths::{is_absolute, is_windows_path, normalize, relative, Platform};
use rustright_core::{ErrorCode, RkError, RkResult};
use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use std::collections::{BTreeMap, HashSet};
use std::path::Path;

type Obj = Map<String, Value>;

/// Stands in for an absent key so that `field()` can return a reference.
static NULL: Value = Value::Null;

const MAX_SAFE_INTEGER: i64 = 9_007_199_254_740_991;
const DEFAULT_SCCACHE_MAX_SIZE_BYTES: u64 = 20 * 1024 * 1024 * 1024;
const DEFAULT_OUTPUT_BUFFER_BYTES: u64 = 8 * 1024 * 1024;
const DEFAULT_OUTPUT_HEAD_TAIL_BYTES: u64 = 16 * 1024;
/// Default `bounds.budgetAdmissionWaitMs`: ten minutes, the most a root waits for the storage-budget pass that decides its admission (GB-39).
pub const DEFAULT_BUDGET_ADMISSION_WAIT_MS: u64 = 600_000;

/// Default `bounds.gcIntervalMs`: the GC runs on its own every 15 minutes, not only after a job or a request.
pub const DEFAULT_GC_INTERVAL_MS: u64 = 900_000;
const DEFAULT_STALL_QUIET_MS: u64 = 900_000;
const DEFAULT_STALL_KILL_MS: u64 = 2_700_000;
/// `bounds.testRunCapMs`: how long a `cargo test` root's test run may last after its compile (ADR-0002); 0 is off.
/// Shipped on at 10 minutes (Adrian, 24 Oct 2026, foundation plan 0.1): a test run inside the broker holds the build
/// slot, and anything longer (an E2E or journey suite) runs outside the broker under the repository's own test runner. A host
/// that must keep a long suite inside the broker for now sets a larger value, lists its repositories in
/// `buildRules.testRunCapRepos` without that one, or sets 0.
const DEFAULT_TEST_RUN_CAP_MS: u64 = 600_000;
/// Default `buildRules.testRunCapRepos`: every repository. An explicit list, `[]` included, replaces it; `!owner/name`
/// removes one repository from a `*`.
pub const DEFAULT_TEST_RUN_CAP_REPOS: &[&str] = &["*"];
/// Default `limits.readOnlyDeadlineMs`: a read-only job, sub-jobs included, is cancelled after five minutes (BR26).
pub const DEFAULT_READ_ONLY_DEADLINE_MS: u64 = 300_000;
/// The compile classes (`compile_class` in `rustright_policy`). Their `limits.classDeadlineMs` default is 0: off.
pub const DEFAULT_COMPILE_CLASSES: &[&str] = &["ANALYSIS", "BUILD", "TEST"];
/// Default `limits.compileNoticeMs`: a compile running this long gets a notice (30 minutes).
pub const DEFAULT_COMPILE_NOTICE_MS: u64 = 1_800_000;
/// Default `limits.compileWarnMs`: a compile running this long gets a warning (60 minutes).
pub const DEFAULT_COMPILE_WARN_MS: u64 = 3_600_000;
/// Default `limits.compileLastWarnMs`: a compile running this long gets its last warning (90 minutes).
pub const DEFAULT_COMPILE_LAST_WARN_MS: u64 = 5_400_000;
/// Default `limits.compileKillMs`: a compile running this long is killed (2 hours).
pub const DEFAULT_COMPILE_KILL_MS: u64 = 7_200_000;
/// Default `limits.queueDeadlineMs`: a job still queued two hours after admission ends TIMED_OUT, naming what held it (BR7,
/// rustright#212). Longer than the stall kill (45 minutes), so a wedged holder is stopped first and the queue moves.
pub const DEFAULT_QUEUE_DEADLINE_MS: u64 = 7_200_000;

const TOP_LEVEL_KEYS: &[&str] = &[
    "schemaVersion",
    "broker",
    "unixSocket",
    "windowsPipe",
    "tools",
    "shims",
    "defaults",
    // Deprecated: accepted and ignored so an old config still loads.
    "outputPolicy",
    "bounds",
    "sccache",
    "externalCommands",
    "indexRefreshRetry",
    "coalesceIdenticalRequests",
    "adapters",
    "buildRules",
    "retention",
    "buildBudget",
    "scheduler",
    "consume",
    "admission",
    "limits",
];
/// `wsCapBytes` is deprecated: it is accepted and range-checked so an old `retention` object still loads, but
/// nothing reads it. `idleDays` and `primaryIdleDays` are the GC's stale windows (see [`Retention`]).
const RETENTION_KEYS: &[&str] = &["sccacheCapBytes", "pruneToolchains", "wsCapBytes", "idleDays", "primaryIdleDays", "receiptMaxAgeMs", "receiptKeepNewest"];
/// Default `retention.sccacheCapBytes`: 40 GB.
pub const DEFAULT_SCCACHE_CAP_BYTES: u64 = 40_000_000_000;
/// The parts of `buildBudget`, in the order `doctor` reports them.
pub const BUILD_BUDGET_PARTS: [&str; 6] = ["targets", "sccache", "cargoHome", "toolchains", "trash", "slack"];
/// Default `buildBudget` parts, decimal bytes. They sum to 250 GB.
pub const DEFAULT_BUDGET_TARGETS_BYTES: u64 = 160_000_000_000;
pub const DEFAULT_BUDGET_SCCACHE_BYTES: u64 = 55_000_000_000;
pub const DEFAULT_BUDGET_CARGO_HOME_BYTES: u64 = 10_000_000_000;
pub const DEFAULT_BUDGET_TOOLCHAINS_BYTES: u64 = 10_000_000_000;
pub const DEFAULT_BUDGET_TRASH_BYTES: u64 = 5_000_000_000;
pub const DEFAULT_BUDGET_SLACK_BYTES: u64 = 10_000_000_000;
/// Default `retention.idleDays`: a non-primary workspace target unused this long is stale.
pub const DEFAULT_IDLE_DAYS: u64 = 1;
/// Default `retention.primaryIdleDays`: a primary checkout's target is given longer, as it is the one a developer returns to.
pub const DEFAULT_PRIMARY_IDLE_DAYS: u64 = 14;
/// Default `retention.receiptMaxAgeMs`: a receipt older than 30 days is expired, past the newest `receiptKeepNewest`.
pub const DEFAULT_RECEIPT_MAX_AGE_MS: u64 = 30 * 86_400_000;
/// Default `retention.receiptKeepNewest`: the newest receipts kept whatever their age.
pub const DEFAULT_RECEIPT_KEEP_NEWEST: u64 = 2000;
const SCHEDULER_KEYS: &[&str] = &["priorityRepositories", "priorityTiers", "preemptWaitMs", "lockWaitReturnAfterMs", "lockWaitLendMaxUnits"];
/// Default tier 1 of `scheduler.priorityTiers`: RustRight itself (its repository moved, so both owners).
pub const DEFAULT_PRIORITY_REPOSITORIES: &[&str] = &["orthic-labs/rustright", "bogusyogi/rustright"];
/// Default `scheduler.preemptWaitMs`: a tier-1 job waits this long for the running lower-tier job nearest completion
/// before it cancels lower-tier work.
pub const DEFAULT_PREEMPT_WAIT_MS: u64 = 120_000;
/// Default `scheduler.lockWaitReturnAfterMs` (ADR-0002): a root blocked on a Cargo lock this long lends its units back.
pub const DEFAULT_LOCK_WAIT_RETURN_AFTER_MS: u64 = 20_000;
/// Most tiers `scheduler.priorityTiers` may name: tier 1 admits as FIRST and may preempt, tier 2 as SECOND.
pub const MAX_PRIORITY_TIERS: usize = 2;
/// `devProfileOnly` and `incrementalOff` are deprecated: accepted and ignored so an old `buildRules` object still loads.
const BUILD_RULES_KEYS: &[&str] = &[
    "oneBuildPerRepository",
    "devProfileOnly",
    "allowedProfiles",
    "primaryCheckoutRoots",
    "forwardTestEnv",
    "allowInternalDriveWrites",
    "holdDeletions",
    "stopSurvivors",
    "incrementalOff",
    "pipelineEnforced",
    "testRunCapRepos",
    "warmRepositories",
];
const ADMISSION_KEYS: &[&str] = &["trustedEntry"];
const TRUSTED_ENTRY_KEYS: &[&str] = &["path", "sha256"];
const LIMITS_KEYS: &[&str] = &["readOnlyDeadlineMs", "classDeadlineMs", "queueDeadlineMs", "compileNoticeMs", "compileWarnMs", "compileLastWarnMs", "compileKillMs"];
const BROKER_KEYS: &[&str] = &["externalRoot", "capacityBytes", "stateFile", "receiptsDir", "activationFencePath", "controlRoot", "tempRoot", "gateRoot"];
const EXTERNAL_ROOT_KEYS: &[&str] = &["path", "volumeId", "mounted", "writable", "internal"];
const TOOL_KEYS: &[&str] = &["id", "path", "root", "sha256"];
const SHIM_NAMES: &[&str] = &["cargo", "rustc", "rustdoc", "rustup", "pnpm", "npm", "swift", "swiftc", "cmake", "make", "cc", "c++", "clang", "gcc"];
const DEFAULT_KEYS: &[&str] = &[
    "repositoryIdentity",
    "toolchain",
    "targetTriple",
    "targetTriples",
    "buildProfile",
    "rustcToolId",
    "rustdocToolId",
    "sccacheToolId",
    "cacheMode",
    "cargoBuildJobs",
    "crossCcDir",
    "windowsLinker",
];
const EXTERNAL_COMMAND_KEYS: &[&str] = &["shim", "command", "toolId", "lane", "digest"];
const SCCACHE_KEYS: &[&str] = &[
    "mode",
    "clientSide",
    "lifecycleOwner",
    "requireOwnershipProof",
    "expectedVersion",
    "maxSizeBytes",
    "basedirs",
    "basedirsEnabled",
    "log",
    "gatewayPort",
    "healthLeaseMs",
    "recoveryTimeoutMs",
    "statsIntervalMs",
];
/// Keys accepted in `bounds`. Stall bounds are included.
const BOUND_KEYS: &[&str] = &[
    "heartbeatIntervalMs",
    "processGraceMs",
    "freeFloorBytes",
    "jobDeadlineMs",
    "stallQuietMs",
    "stallKillMs",
    "testRunCapMs",
    "outputBufferBytes",
    "outputHeadBytes",
    "outputTailBytes",
    "controlConcurrency",
    "analysisConcurrency",
    "buildConcurrency",
    "compileTokens",
    "handoverNoForecastNearMs",
    "workspaceWriteConcurrency",
    "targetCacheCapBytes",
    "workspaceDiscoveryTtlMs",
    "workspaceDiscoveryTimeoutMs",
    "compileBudgetUnits",
    "buildCostUnits",
    "gcFreeFloorBytes",
    "gcGraceMs",
    "gcIntervalMs",
    "budgetAdmissionWaitMs",
    "tempSweepOlderThanMs",
    "incrementalTrim",
    "tempRoot",
];

/// `buildRules`: one build per repository, primary checkouts only. Each is off unless set, except the test run cap (`testRunCapRepos`), which covers every repository unless a
/// host lists others (foundation plan 0.1).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BuildRules {
    pub one_build_per_repository: bool,
    /// Development profiles the pipeline rule admits; empty means dev, test and release-iterate.
    pub allowed_profiles: Vec<String>,
    /// When non-empty, a root Cargo job must run in a primary checkout directly under one of these.
    pub primary_checkout_roots: Vec<String>,
    /// `owner/name` repositories (or `*`) converted to the M24 pipeline (rustright#119): a raw release build,
    /// `cargo publish` or `cargo tauri build` arriving as a root request is refused with `RK_PIPELINE_REQUIRED`.
    /// Switched on per app after its conversion, never fleet-wide by default.
    #[serde(default)]
    pub pipeline_enforced: Vec<String>,
    /// `owner/name` repositories (or `*`) whose `cargo test` roots get the `bounds.testRunCapMs` cap (ADR-0002).
    /// Absent: `["*"]`, every repository. An explicit list replaces that, `[]` caps none, and `!owner/name` takes one
    /// repository out of a `*` while its long runs are still inside the broker.
    #[serde(default = "default_test_run_cap_repos")]
    pub test_run_cap_repos: Vec<String>,
    /// `owner/name` repositories (lower-cased, never `*`) whose primary checkout's warm target the GC keeps while the
    /// build budget is met. `None` (key absent) leaves the pins to the broker's default, the scheduler's priority
    /// repositories; `Some` of an empty list pins nothing.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub warm_repositories: Option<Vec<String>>,
    /// Per repository (`owner/name`, or `*` for all), the environment variable names a client may forward to
    /// a `cargo test` (`RUSTRIGHT_FORWARD_ENV`), beside the repository's own declared list.
    #[serde(default)]
    pub forward_test_env: BTreeMap<String, Vec<String>>,
    /// Lets a job write to the internal drive. Off unless set.
    #[serde(default)]
    pub allow_internal_drive_writes: bool,
    /// Adrian, 17 Oct 2026: no automatic deletions. Every GC pass, scheduled or requested, runs as a dry run and
    /// only reports what it would reclaim, until the host owner approves deleting.
    #[serde(default)]
    pub hold_deletions: bool,
    /// Issue #42: at the end of a root job, stop processes still carrying that job's marker that started after the
    /// job did (SIGTERM, a short grace, then SIGKILL). Off unless set: survivors are only reported.
    #[serde(default)]
    pub stop_survivors: bool,
}

fn default_test_run_cap_repos() -> Vec<String> {
    DEFAULT_TEST_RUN_CAP_REPOS.iter().map(|r| (*r).to_owned()).collect()
}

impl Default for BuildRules {
    fn default() -> Self {
        Self {
            one_build_per_repository: false,
            allowed_profiles: Vec::new(),
            primary_checkout_roots: Vec::new(),
            pipeline_enforced: Vec::new(),
            test_run_cap_repos: default_test_run_cap_repos(),
            warm_repositories: None,
            forward_test_env: BTreeMap::new(),
            allow_internal_drive_writes: false,
            hold_deletions: false,
            stop_survivors: false,
        }
    }
}

/// `admission` (target 1): what the broker admits a compile against. Admission executes nothing: the request must name the
/// host's trusted entry by path and sha256, and the snapshot carrier and tree binds are checked. Host config only: a file
/// in the repository cannot change it.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct Admission {
    /// The host's trusted entry, pinned by path and digest. Unset: the broker has no entry to match a request against.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub trusted_entry: Option<TrustedEntry>,
}

/// `admission.trustedEntry`: an absolute path and the sha256 of the file's bytes.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TrustedEntry {
    /// Absolute path of the entry file.
    pub path: String,
    /// 64 lowercase hex characters: the digest of the entry file's bytes.
    pub sha256: String,
}

/// `limits` (BR26, BR7): hard deadlines a host sets, in milliseconds. A deadline of 0 is off.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", default)]
pub struct Limits {
    /// A read-only job's deadline, sub-jobs included: past it the job is cancelled with its reason.
    pub read_only_deadline_ms: u64,
    /// The deadline of each job class (`BUILD`, `TEST`, `ANALYSIS`, ...). A class the config does not name has none.
    pub class_deadline_ms: BTreeMap<String, u64>,
    /// How long an admitted job may wait QUEUED, from admission: past it the job ends TIMED_OUT with the holders blocking it (BR7).
    pub queue_deadline_ms: u64,
    /// How long a compile-class job (see [`DEFAULT_COMPILE_CLASSES`]) runs before the broker notifies its client. 0 is off.
    pub compile_notice_ms: u64,
    /// How long a compile-class job runs before the broker warns its client. 0 is off.
    pub compile_warn_ms: u64,
    /// How long a compile-class job runs before the broker gives its last warning. 0 is off.
    pub compile_last_warn_ms: u64,
    /// How long a compile-class job runs before the broker kills it, unless `classDeadlineMs` names its class. 0 is off.
    pub compile_kill_ms: u64,
}

impl Default for Limits {
    fn default() -> Self {
        Self {
            read_only_deadline_ms: DEFAULT_READ_ONLY_DEADLINE_MS,
            class_deadline_ms: DEFAULT_COMPILE_CLASSES.iter().map(|class| ((*class).to_owned(), 0)).collect(),
            queue_deadline_ms: DEFAULT_QUEUE_DEADLINE_MS,
            compile_notice_ms: DEFAULT_COMPILE_NOTICE_MS,
            compile_warn_ms: DEFAULT_COMPILE_WARN_MS,
            compile_last_warn_ms: DEFAULT_COMPILE_LAST_WARN_MS,
            compile_kill_ms: DEFAULT_COMPILE_KILL_MS,
        }
    }
}

impl Limits {
    /// The read-only job deadline in milliseconds; 0 is off.
    pub fn read_only_deadline_ms(&self) -> u64 {
        self.read_only_deadline_ms
    }

    /// The deadline of one job class in milliseconds. A class the config does not name, like 0, is off.
    pub fn class_deadline_ms(&self, class: &str) -> u64 {
        self.class_deadline_ms.get(class).copied().unwrap_or(0)
    }

    /// The queue deadline in milliseconds; 0 is off.
    pub fn queue_deadline_ms(&self) -> u64 {
        self.queue_deadline_ms
    }

    /// Run time after which a compile-class job gets a notice, in milliseconds; 0 is off.
    pub fn compile_notice_ms(&self) -> u64 {
        self.compile_notice_ms
    }

    /// Run time after which a compile-class job gets a warning, in milliseconds; 0 is off.
    pub fn compile_warn_ms(&self) -> u64 {
        self.compile_warn_ms
    }

    /// Run time after which a compile-class job gets its last warning, in milliseconds; 0 is off.
    pub fn compile_last_warn_ms(&self) -> u64 {
        self.compile_last_warn_ms
    }

    /// Run time after which a compile-class job is killed, in milliseconds; 0 is off. A class that
    /// `classDeadlineMs` names with a non-zero value uses that instead (see [`Limits::class_kill_ms`]).
    pub fn compile_kill_ms(&self) -> u64 {
        self.compile_kill_ms
    }

    /// The kill deadline of one job class in milliseconds: its `classDeadlineMs` when that is non-zero, else
    /// `compileKillMs` for a compile class, else 0 (off).
    pub fn class_kill_ms(&self, class: &str) -> u64 {
        match self.class_deadline_ms(class) {
            0 if DEFAULT_COMPILE_CLASSES.contains(&class) => self.compile_kill_ms,
            ms => ms,
        }
    }
}

/// Keys the broker no longer reads (BR3). The cutover removes each one from the live config and records its old value in
/// the cutover receipt and the event log. Paths are dotted from the config root. Apply [`RENAMED_KEYS`] first: the last
/// entry removes the `buildRules.checkAdmission` object that holds the trusted gate.
pub const REMOVED_KEYS: &[&str] = &[
    "buildRules.routeToCi",
    // The right-git CI-only repository rule is gone (RightKit tooling): nothing reads these.
    "buildRules.refuseCiOnlyRepositories",
    "buildRules.ciOnlyExempt",
    "buildRules.ciOnlyLocalCommands",
    "buildRules.concurrentRoots",
    "buildRules.reclaimBuildTargets",
    "buildRules.checkAdmission.compileInPlace",
    "buildRules.checkAdmission.mode",
    "buildRules.checkAdmission.timeoutMs",
    "buildRules.checkAdmission.repositories",
    "buildRules.checkAdmission",
];

/// Keys the broker renamed (BR3), as `(old path, new path)`. The cutover moves the value. The old object held `path`,
/// `sha256`, `treeSha256` and `treeManifest`; the new one keeps only `path` and `sha256`.
pub const RENAMED_KEYS: &[(&str, &str)] = &[("buildRules.checkAdmission.trustedGate", "admission.trustedEntry")];

/// `scheduler`: admission settings.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SchedulerSection {
    /// Ordered tiers of `owner/name` repositories (lowercase; matched case-insensitively). Tier 1 (index 0) admits as
    /// FIRST and may preempt; tier 2 (index 1) admits as SECOND, ahead of every untiered job, and never preempts.
    pub priority_tiers: Vec<Vec<String>>,
    /// How long a tier-1 job that cannot get a permit waits for the nearest-to-finish running lower-tier job before
    /// cancelling lower-tier work. `0` never waits.
    pub preempt_wait_ms: u64,
    /// ADR-0002: how long a root waits on a Cargo lock before it lends its units back to admission. `0` never lends.
    #[serde(default = "default_lock_wait_return_after_ms")]
    pub lock_wait_return_after_ms: u64,
    /// ADR-0002, Sage C1: the most units all lock-waiting roots may lend together, so admission charges
    /// `used − min(lent, this)` and a mass resume peaks at the budget plus this. Off by default: a config that omits
    /// the key gets `0`, and only an explicit non-zero value turns lending on.
    #[serde(default)]
    pub lock_wait_lend_max_units: u64,
}

fn default_lock_wait_return_after_ms() -> u64 {
    DEFAULT_LOCK_WAIT_RETURN_AFTER_MS
}

impl SchedulerSection {
    /// Priority tier of an `owner/name` origin: `Some(1)` or `Some(2)`, `None` for an untiered repository.
    pub fn tier_of(&self, origin: Option<&str>) -> Option<u8> {
        let origin = origin?;
        self.priority_tiers.iter().position(|tier| tier.iter().any(|repo| repo.eq_ignore_ascii_case(origin))).map(|index| index as u8 + 1)
    }
}

/// The default `scheduler.lockWaitLendMaxUnits`: `0`, lending off, whatever `bounds` size. Only an explicit key turns
/// lending on.
fn default_lock_wait_lend_max_units(_bounds: &Bounds) -> u64 {
    0
}

/// `Default` is the section of a config that states nothing: lending is off (see `default_lock_wait_lend_max_units`).
impl Default for SchedulerSection {
    fn default() -> Self {
        let own = |list: &[&str]| list.iter().map(|r| (*r).to_owned()).collect::<Vec<_>>();
        Self {
            // RustRight itself is tier 1 by default. Every other tier is the host's to set (`scheduler.priorityTiers`).
            priority_tiers: vec![own(DEFAULT_PRIORITY_REPOSITORIES)],
            preempt_wait_ms: DEFAULT_PREEMPT_WAIT_MS,
            lock_wait_return_after_ms: DEFAULT_LOCK_WAIT_RETURN_AFTER_MS,
            lock_wait_lend_max_units: 0,
        }
    }
}

/// `retention` (#94): automatic reclamation settings. Everything here has a default, so omitting it is valid.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Retention {
    /// Compiler-cache ceiling handed to sccache as `SCCACHE_CACHE_SIZE`; an explicit `sccache.maxSizeBytes` wins.
    pub sccache_cap_bytes: u64,
    /// Remove registered-toolchain directories that no primary checkout or default pins, when the toolchain
    /// store is RustRight-owned. Otherwise they are only reported.
    pub prune_toolchains: bool,
    /// Days a non-primary workspace's target may sit unused before the GC treats it as stale.
    #[serde(default = "default_idle_days")]
    pub idle_days: u64,
    /// Days a primary checkout's target may sit unused before the GC treats it as stale.
    #[serde(default = "default_primary_idle_days")]
    pub primary_idle_days: u64,
    /// A receipt older than this many milliseconds is expired, unless it is among the newest `receipt_keep_newest`.
    #[serde(default = "default_receipt_max_age_ms")]
    pub receipt_max_age_ms: u64,
    /// The newest receipts kept whatever their age.
    #[serde(default = "default_receipt_keep_newest")]
    pub receipt_keep_newest: u64,
}

fn default_idle_days() -> u64 {
    DEFAULT_IDLE_DAYS
}

fn default_primary_idle_days() -> u64 {
    DEFAULT_PRIMARY_IDLE_DAYS
}

fn default_receipt_max_age_ms() -> u64 {
    DEFAULT_RECEIPT_MAX_AGE_MS
}

fn default_receipt_keep_newest() -> u64 {
    DEFAULT_RECEIPT_KEEP_NEWEST
}

impl Default for Retention {
    fn default() -> Self {
        Self {
            sccache_cap_bytes: DEFAULT_SCCACHE_CAP_BYTES,
            prune_toolchains: false,
            idle_days: DEFAULT_IDLE_DAYS,
            primary_idle_days: DEFAULT_PRIMARY_IDLE_DAYS,
            receipt_max_age_ms: DEFAULT_RECEIPT_MAX_AGE_MS,
            receipt_keep_newest: DEFAULT_RECEIPT_KEEP_NEWEST,
        }
    }
}

/// `buildBudget`: one budget for everything a host keeps on disk for builds, in six parts. A part left out takes its
/// default, and a config with no `buildBudget` at all has no budget (no target cap is derived).
///
/// Enforced today: `targets` is the GC's cap on build targets, with `trash` charged inside it rather than added to
/// it, and `sccache` is the compiler-cache ceiling. `slack` is the margin below the cap at which the admission check
/// starts a GC pass (it never refuses a root by itself) and must stay below `targets`. `cargoHome` and `toolchains` are reported only; nothing
/// caps them yet.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BuildBudget {
    /// Build-target generations, trash included.
    pub targets: u64,
    /// The compiler cache.
    pub sccache: u64,
    pub cargo_home: u64,
    pub toolchains: u64,
    pub trash: u64,
    pub slack: u64,
}

impl Default for BuildBudget {
    fn default() -> Self {
        Self {
            targets: DEFAULT_BUDGET_TARGETS_BYTES,
            sccache: DEFAULT_BUDGET_SCCACHE_BYTES,
            cargo_home: DEFAULT_BUDGET_CARGO_HOME_BYTES,
            toolchains: DEFAULT_BUDGET_TOOLCHAINS_BYTES,
            trash: DEFAULT_BUDGET_TRASH_BYTES,
            slack: DEFAULT_BUDGET_SLACK_BYTES,
        }
    }
}

impl BuildBudget {
    /// The budget bootstrap writes for a volume: the defaults, with `targets` and `sccache` held to the volume's host
    /// clamps so a small disk is not promised the full default, and `slack` to a tenth of `targets`.
    pub fn for_volume(volume_bytes: u64) -> Self {
        let defaults = Self::default();
        let targets = defaults.targets.min(target_cache_host_clamp(volume_bytes));
        Self {
            targets,
            sccache: defaults.sccache.min(compiler_cache_host_clamp(volume_bytes)),
            // A tenth of the targets at most, so a small volume is never written a slack the validation refuses.
            slack: defaults.slack.min(targets / 10),
            ..defaults
        }
    }

    /// Sum of the six parts.
    pub fn total(&self) -> u64 {
        self.parts().iter().map(|(_, bytes)| bytes).sum()
    }

    /// Each part under its `config.json` name, in [`BUILD_BUDGET_PARTS`] order.
    pub fn parts(&self) -> [(&'static str, u64); 6] {
        [("targets", self.targets), ("sccache", self.sccache), ("cargoHome", self.cargo_home), ("toolchains", self.toolchains), ("trash", self.trash), ("slack", self.slack)]
    }
}

/// The validated broker configuration. Field names serialize as in `config.json`.
/// Optional settings are `None` when the file omitted them, so a missing
/// `targetCacheCapBytes` means no size ceiling.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BrokerConfig {
    pub schema_version: u32,
    pub broker: BrokerSection,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub unix_socket: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub windows_pipe: Option<String>,
    #[serde(default)]
    pub tools: Vec<Tool>,
    #[serde(default)]
    pub shims: BTreeMap<String, String>,
    #[serde(default)]
    pub defaults: Defaults,
    pub bounds: Bounds,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub external_commands: Option<Vec<ExternalCommand>>,
    pub sccache: Sccache,
    pub index_refresh_retry: bool,
    /// Off by default: identical-request coalescing is opt-in.
    pub coalesce_identical_requests: bool,
    /// Broker-registered adapters by id (`docs/contracts/attested-runs.md`). Kept as JSON here; the broker
    /// parses and checks each entry with `rustright_policy::adapter`. Each entry's `tool` is checked here
    /// against the tool registry.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub adapters: BTreeMap<String, Value>,
    /// Host build rules (rightkit#97). Every rule is off unless set.
    #[serde(default)]
    pub build_rules: BuildRules,
    /// Automatic retention settings (#94).
    #[serde(default)]
    pub retention: Retention,
    /// The build budget. `None` (no `buildBudget` key): no budget, so `bounds.targetCacheCapBytes` is whatever the file
    /// says, if anything. With a budget, that bound is derived from `targets` when the file gives none.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub build_budget: Option<BuildBudget>,
    /// Scheduler admission settings.
    #[serde(default)]
    pub scheduler: SchedulerSection,
    /// Legion native consume enrollment (rustright#119, rightkit#799). Absent: no job is enrolled.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub consume: Option<ConsumeSection>,
    /// What the broker admits a compile against (target 1). Absent: no trusted entry is set.
    #[serde(default)]
    pub admission: Admission,
    /// Hard deadlines per job class (BR26, BR7). Absent: the defaults.
    #[serde(default)]
    pub limits: Limits,
}

/// The two native operations RustRight owns in `legion-native-consume-v1`.
pub const CONSUME_OPERATIONS: [&str; 2] = ["Build", "Dequeue"];
/// Most a whole consume transaction may take: Legion caps an adapter at 600 s; the broker allows a little more.
pub const MAX_CONSUME_TIMEOUT_SECONDS: u64 = 660;

/// Legion native consume: an enrolled repository's root jobs start only after `legion authority freeze broker`
/// consumes them at actual start, through RustRight's own adapters. Ordinary repositories are unchanged.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ConsumeSection {
    /// Absolute path of the installed Legion CLI.
    pub legion: String,
    pub enrollments: Vec<ConsumeEnrollment>,
    /// Deadline for one transaction, in seconds (1 to [`MAX_CONSUME_TIMEOUT_SECONDS`]).
    #[serde(default = "default_consume_timeout")]
    pub timeout_seconds: u64,
}

fn default_consume_timeout() -> u64 {
    MAX_CONSUME_TIMEOUT_SECONDS
}

/// One Legion freeze enrollment as RustRight sees it. Each value must equal Legion's protected enrollment.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ConsumeEnrollment {
    /// Legion enrollment `id`.
    pub freeze_id: String,
    /// The GitHub `owner/name` of the repository whose jobs are enrolled (lower-cased).
    pub origin: String,
    /// Legion's `repository` value, reported as `PreparedEffect.repository`.
    pub repository: String,
    /// `Build` (compiling root jobs) and/or `Dequeue` (every other root job).
    pub operations: Vec<String>,
    /// The adapter `endpoint` and `destination` Legion enrolled, echoed in the prepared effect.
    pub endpoint: String,
    pub destination: String,
}

impl ConsumeSection {
    /// The enrollment covering `origin`, if any.
    pub fn enrollment_for(&self, origin: Option<&str>) -> Option<&ConsumeEnrollment> {
        let origin = origin?;
        self.enrollments.iter().find(|e| e.origin.eq_ignore_ascii_case(origin))
    }

    /// The enrollment covering a checkout by its `origin` or, whatever `origin` says, by where it sits under a
    /// primary root (`<root>/<name>`): editing `origin` never takes an enrolled checkout out of consume.
    pub fn enrollment_for_checkout(&self, origin: Option<&str>, toplevel: Option<&Path>, roots: &[std::path::PathBuf]) -> Option<&ConsumeEnrollment> {
        self.enrollment_for(origin).or_else(|| toplevel.and_then(|t| self.enrollments.iter().find(|e| rustright_policy::build_rules::names_checkout(&e.origin, t, roots))))
    }
}

impl ConsumeEnrollment {
    /// The operation a root job consumes, if this enrollment covers it: `Build` for a compiling job when
    /// enrolled, else `Dequeue` when enrolled.
    pub fn operation_for(&self, compiles: bool) -> Option<&'static str> {
        let has = |op: &str| self.operations.iter().any(|o| o == op);
        if compiles && has("Build") {
            Some("Build")
        } else if has("Dequeue") {
            Some("Dequeue")
        } else {
            None
        }
    }
}

fn validate_consume(value: &Value) -> RkResult<ConsumeSection> {
    let mut section: ConsumeSection = serde_json::from_value(value.clone()).map_err(|e| err(format!("invalid consume section: {e}")))?;
    let text = |v: &str| !v.is_empty() && v.len() <= 1024 && !v.chars().any(char::is_control);
    if !Path::new(&section.legion).is_absolute() {
        return Err(err("consume.legion must be an absolute path"));
    }
    if !(1..=MAX_CONSUME_TIMEOUT_SECONDS).contains(&section.timeout_seconds) {
        return Err(err(format!("consume.timeoutSeconds must be 1 to {MAX_CONSUME_TIMEOUT_SECONDS}")));
    }
    for enrollment in &mut section.enrollments {
        enrollment.origin = enrollment.origin.trim().to_ascii_lowercase();
        let origin_ok = matches!(enrollment.origin.split_once('/'), Some((o, n)) if !o.is_empty() && !n.is_empty() && !n.contains('/'));
        let operations_ok = !enrollment.operations.is_empty()
            && enrollment.operations.iter().all(|op| CONSUME_OPERATIONS.contains(&op.as_str()))
            && enrollment.operations.iter().enumerate().all(|(i, op)| !enrollment.operations[..i].contains(op));
        if !origin_ok || !operations_ok || ![&enrollment.freeze_id, &enrollment.repository, &enrollment.endpoint, &enrollment.destination].iter().all(|v| text(v)) {
            return Err(err("each consume.enrollments entry needs freezeId, owner/name origin, repository, endpoint, destination and distinct Build/Dequeue operations"));
        }
    }
    for (i, enrollment) in section.enrollments.iter().enumerate() {
        if section.enrollments[..i].iter().any(|e| e.origin == enrollment.origin) {
            return Err(err(format!("consume.enrollments names {} twice", enrollment.origin)));
        }
    }
    Ok(section)
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct BrokerSection {
    pub external_root: ExternalRoot,
    pub capacity_bytes: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub control_root: Option<String>,
    pub state_file: String,
    pub receipts_dir: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub activation_fence_path: Option<String>,
    /// Per-job temporary root (TMPDIR, sccache gateway socket). Absolute, and free to sit on a
    /// different volume than the data root. `None` selects `<data root parent>/tmp`, on the data root's volume: a default on the
    /// system volume would be refused by the internal-drive rule (`RK_INTERNAL_DRIVE_REFUSED`, 2026-11-06).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub temp_root: Option<String>,
    /// The gate root (managed-roots contract): the RightKit-owned root that holds the gate's repository snapshots
    /// (`<gateRoot>/snapshots`), pinned gate installs and pins. Absolute, on the volume of the snapshots it names. `None` (a config written
    /// before the managed-roots migration) means the gate shares the data root: read it through [`BrokerSection::gate_root`].
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub gate_root: Option<String>,
}

impl BrokerSection {
    /// The root that holds `snapshots`: `broker.gateRoot` when the config names one, else `broker.externalRoot.path` (the single-root layout
    /// that every config had before the managed-roots migration).
    pub fn gate_root(&self) -> &str {
        self.gate_root.as_deref().unwrap_or(&self.external_root.path)
    }

    /// The temporary root for this host: the configured one, else `None` (the state layer's `<data root parent>/tmp`).
    pub fn effective_temp_root(&self, _options: &crate::managed_roots::RootOptions) -> Option<String> {
        self.temp_root.clone()
    }
}

/// `sun_path` holds 104 bytes on macOS and 108 on Linux; keep margin for the terminator and a longer socket name.
pub const GATEWAY_SOCKET_NAME: &str = "sccache-gateway.sock";
const MAX_GATEWAY_SOCKET_BYTES: usize = 100;

fn check_gateway_socket_fits(temp_root: &str) -> RkResult<()> {
    let length = temp_root.len() + 1 + GATEWAY_SOCKET_NAME.len();
    if length >= MAX_GATEWAY_SOCKET_BYTES {
        return Err(err(format!("broker.tempRoot is too long: the sccache gateway socket path would be {length} bytes, not under {MAX_GATEWAY_SOCKET_BYTES}")));
    }
    Ok(())
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ExternalRoot {
    pub path: String,
    pub volume_id: String,
    pub mounted: bool,
    pub writable: bool,
    pub internal: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Tool {
    pub id: String,
    pub path: String,
    pub root: String,
    /// Lowercase hex SHA-256.
    pub sha256: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Defaults {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub repository_identity: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub toolchain: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub target_triple: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub target_triples: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub build_profile: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rustc_tool_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rustdoc_tool_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sccache_tool_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cache_mode: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cargo_build_jobs: Option<u64>,
    /// Windows: the linker the broker hands a Cargo root for the host's MSVC target. `rust-lld` points `CARGO_TARGET_<host>_LINKER` at the
    /// toolchain's own `rust-lld.exe`; `link` or absent leaves MSVC's `link.exe`. Ignored on other hosts.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub windows_linker: Option<String>,
    /// The cross C toolchain the broker hands a cross-target check (rustright: cross-target clippy): `cc-<triple>`, `cxx-<triple>` and `ar-<triple>`
    /// (`.cmd` on Windows) for each `rustright_policy::cross_target::CROSS_TARGETS` triple, the zig wrappers RightKit `scripts/ci/provision-zig.mjs` writes. Absolute.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cross_cc_dir: Option<String>,
}

/// Default and floor for `bounds.workspaceDiscoveryTimeoutMs`. Discovery runs before admission, so a busy host slows
/// the `cargo locate-project` child itself; 30 s was too tight under load (Orthic-Labs/rustright#4).
pub const WORKSPACE_DISCOVERY_TIMEOUT_MS: u64 = 120_000;

/// `bounds.incrementalTrim` (ADR-0003 slice 1): whether the GC pass trims superseded and abandoned rustc incremental
/// sessions inside a live target. `on` is the default; `dry-run` plans and reports without moving anything, `off`
/// leaves every session alone.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
pub enum IncrementalTrim {
    #[serde(rename = "off")]
    Off,
    #[serde(rename = "dry-run")]
    DryRun,
    #[default]
    #[serde(rename = "on")]
    On,
}

/// Broker bounds. Every field is optional in the file. The two stall bounds
/// are always present after validation (15 and 45 minutes by default).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Bounds {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub heartbeat_interval_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub process_grace_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub free_floor_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub job_deadline_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub stall_quiet_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub stall_kill_ms: Option<u64>,
    /// A `cargo test` root's run cap, from Cargo's `Finished` line: past it the tree is killed (`RK_TEST_RUN_CAP`)
    /// and its build slot freed. 0 turns it off.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub test_run_cap_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub output_buffer_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub output_head_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub output_tail_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub control_concurrency: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub analysis_concurrency: Option<u64>,
    /// Accepted; no longer limits throughput (interface item 21): the build lane admits up to the compile-token pool.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub build_concurrency: Option<u64>,
    /// The host's compile-token pool (interface item 21). `None` means 80% of the logical CPUs.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub compile_tokens: Option<u64>,
    /// How long a running job with no forecast must have run before a cutover leaves it to finish on the old broker (interface item 22). `None` means
    /// the decided five minutes; the key exists so an end-to-end test of the judgement does not wait that long. The other thresholds are fixed.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub handover_no_forecast_near_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub workspace_write_concurrency: Option<u64>,
    /// The cap on build targets, the explicit `bounds.targetCacheCapBytes` or else `buildBudget.targets` held to
    /// `broker.capacityBytes`. `None` means no size ceiling (no explicit value and no budget). An explicit zero is
    /// rejected.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub target_cache_cap_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub workspace_discovery_ttl_ms: Option<u64>,
    /// `None` means [`WORKSPACE_DISCOVERY_TIMEOUT_MS`]; a cutover refuses a smaller value.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub workspace_discovery_timeout_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub compile_budget_units: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub build_cost_units: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gc_free_floor_bytes: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gc_grace_ms: Option<u64>,
    /// How often the broker runs a GC pass on its own, at least a minute. Always present after validation
    /// ([`DEFAULT_GC_INTERVAL_MS`] when the file omits it).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub gc_interval_ms: Option<u64>,
    /// The longest a root waits for the storage-budget pass that decides its admission (default [`DEFAULT_BUDGET_ADMISSION_WAIT_MS`], at least a second).
    /// Past it the root proceeds without waiting further and the pass keeps running in its own task (GB-39).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub budget_admission_wait_ms: Option<u64>,
    /// Age after which an unused entry in a job temp root may be swept (default 2 hours).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub temp_sweep_older_than_ms: Option<u64>,
    /// `None` means [`IncrementalTrim::On`].
    #[serde(skip_serializing_if = "Option::is_none")]
    pub incremental_trim: Option<IncrementalTrim>,
}

impl Bounds {
    /// Bounds holding only the defaults an omitted `bounds` section yields: the stall bounds, the test-run cap
    /// and the GC interval.
    pub fn with_stall_defaults() -> Self {
        Self {
            stall_quiet_ms: Some(DEFAULT_STALL_QUIET_MS),
            stall_kill_ms: Some(DEFAULT_STALL_KILL_MS),
            test_run_cap_ms: Some(DEFAULT_TEST_RUN_CAP_MS),
            gc_interval_ms: Some(DEFAULT_GC_INTERVAL_MS),
            ..Self::default()
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ExternalCommand {
    /// Always `cargo`; validation rejects anything else.
    pub shim: String,
    pub command: String,
    pub tool_id: String,
    pub lane: String,
    /// Lowercase hex SHA-256.
    pub digest: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Sccache {
    pub mode: String,
    pub client_side: bool,
    pub lifecycle_owner: Option<String>,
    pub require_ownership_proof: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub expected_version: Option<String>,
    pub max_size_bytes: u64,
    pub gateway_port: u16,
    pub health_lease_ms: u64,
    pub recovery_timeout_ms: u64,
    pub stats_interval_ms: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub basedirs: Option<Vec<String>>,
    /// `SCCACHE_BASEDIRS` is set for compile jobs. Absent key: true; an explicit `false` turns it off.
    pub basedirs_enabled: bool,
    /// `sccache.log`: the gateway's `SCCACHE_LOG` filter (for example `sccache::compiler::rust=debug`). Absent: the broker's inherited value, else `warn`.
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub log: Option<String>,
}

// ---------------------------------------------------------------------------
// Value helpers. A missing key and `null` are distinct: `null` is a present value.
// `??` treats both as missing, so `nullish` covers that case.
// ---------------------------------------------------------------------------

fn err(message: impl Into<String>) -> RkError {
    RkError::coded(ErrorCode::ConfigInvalid, message)
}

fn object<'a>(value: &'a Value, label: &str) -> RkResult<&'a Obj> {
    value.as_object().ok_or_else(|| err(format!("{label} must be an object")))
}

fn only(obj: &Obj, allowed: &[&str], label: &str) -> RkResult<()> {
    match obj.keys().find(|key| !allowed.contains(&key.as_str())) {
        Some(key) => Err(err(format!("unknown {label} key: {key}"))),
        None => Ok(()),
    }
}

/// Whether the dotted path from the config root names a key present in the config.
fn has_dotted_key(config: &Obj, path: &str) -> bool {
    let mut parts = path.split('.');
    let Some(first) = parts.next() else { return false };
    let mut current = match config.get(first) {
        Some(value) => value,
        None => return false,
    };
    for part in parts {
        current = match current.as_object().and_then(|object| object.get(part)) {
            Some(value) => value,
            None => return false,
        };
    }
    true
}

/// BR3: refuses a config that still carries a key this release removed ([`REMOVED_KEYS`]) or renamed ([`RENAMED_KEYS`]),
/// with one error that names every such key and the command that migrates them. It runs before the generic
/// unknown-key check, so the operator does not meet the keys one at a time.
fn refuse_retired_keys(config: &Obj) -> RkResult<()> {
    let mut found: Vec<String> = Vec::new();
    for (old, new) in RENAMED_KEYS {
        if has_dotted_key(config, old) {
            found.push(format!("{old} (renamed to {new})"));
        }
    }
    for key in REMOVED_KEYS {
        if has_dotted_key(config, key) {
            found.push(format!("{key} (removed)"));
        }
    }
    if found.is_empty() {
        return Ok(());
    }
    Err(err(format!(
        "broker config carries keys this release removed or renamed: {}. Run the installer cutover to migrate them: rustright-install cutover --platform darwin|win32 --config <this config> --external-root P --source-checkout P --agent-bin P --apply",
        found.join(", ")
    )))
}

fn field<'a>(obj: &'a Obj, key: &str) -> &'a Value {
    obj.get(key).unwrap_or(&NULL)
}

fn nullish<'a>(obj: &'a Obj, key: &str) -> Option<&'a Value> {
    obj.get(key).filter(|value| !value.is_null())
}

/// The safe integer a JSON value holds, if any. Accepts `2.0`.
fn safe_integer(value: &Value) -> Option<i64> {
    let number = value.as_number()?;
    if let Some(int) = number.as_i64() {
        return (-MAX_SAFE_INTEGER..=MAX_SAFE_INTEGER).contains(&int).then_some(int);
    }
    let float = number.as_f64()?;
    (float.fract() == 0.0 && float.abs() <= MAX_SAFE_INTEGER as f64).then_some(float as i64)
}

fn nonnegative(value: &Value, label: &str, minimum: i64) -> RkResult<u64> {
    match safe_integer(value) {
        Some(n) if n >= minimum => Ok(n as u64),
        _ => Err(err(format!("{label} must be a safe integer >= {minimum}"))),
    }
}

fn nullish_u64(obj: &Obj, key: &str, default: u64, label: &str, minimum: i64) -> RkResult<u64> {
    match nullish(obj, key) {
        Some(value) => nonnegative(value, label, minimum),
        None => Ok(default),
    }
}

fn nullish_bool(obj: &Obj, key: &str, label: &str) -> RkResult<bool> {
    nullish_bool_or(obj, key, label, false)
}

/// Like [`nullish_bool`] with the value an absent or `null` key takes.
fn nullish_bool_or(obj: &Obj, key: &str, label: &str, default: bool) -> RkResult<bool> {
    match nullish(obj, key) {
        Some(value) => value.as_bool().ok_or_else(|| err(format!("{label} must be boolean"))),
        None => Ok(default),
    }
}

/// `sccache.log`: an `env_logger`-style filter, one token of printable ASCII.
fn sccache_log_filter(obj: &Obj) -> RkResult<Option<String>> {
    match nullish(obj, "log") {
        None => Ok(None),
        Some(value) => match value.as_str() {
            Some(text) if !text.is_empty() && text.len() <= 256 && text.bytes().all(|b| b.is_ascii_graphic()) => Ok(Some(text.to_string())),
            _ => Err(err("sccache.log must be a non-empty string of at most 256 printable characters without spaces")),
        },
    }
}

fn required_bool(value: &Value, label: &str) -> RkResult<bool> {
    value.as_bool().ok_or_else(|| err(format!("{label} must be boolean")))
}

fn required_string(value: &Value, label: &str, pattern: Option<fn(&str) -> bool>) -> RkResult<String> {
    match value.as_str() {
        Some(text) if !text.is_empty() && pattern.is_none_or(|matches| matches(text)) => Ok(text.to_string()),
        _ => Err(err(format!("{label} is invalid"))),
    }
}

fn one_of(value: &Value, allowed: &[&str], message: &str) -> RkResult<String> {
    value.as_str().filter(|text| allowed.contains(text)).map(str::to_string).ok_or_else(|| err(message))
}

// ---------------------------------------------------------------------------
// Pattern checks. Hand-written checks stand in for regular expressions.
// ---------------------------------------------------------------------------

/// `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
fn is_safe_token(text: &str) -> bool {
    let bytes = text.as_bytes();
    (1..=128).contains(&bytes.len()) && bytes[0].is_ascii_alphanumeric() && bytes[1..].iter().all(|c| c.is_ascii_alphanumeric() || matches!(c, b'.' | b'_' | b'-'))
}

/// `^[a-f0-9]{64}$` (case-insensitive)
fn is_hex_256(text: &str) -> bool {
    text.len() == 64 && text.bytes().all(|c| c.is_ascii_hexdigit())
}

/// `^[a-z][a-z0-9-]*$`
fn is_external_command(text: &str) -> bool {
    let bytes = text.as_bytes();
    !bytes.is_empty() && bytes[0].is_ascii_lowercase() && bytes[1..].iter().all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || *c == b'-')
}

/// `^\d+\.\d+\.\d+$`
fn is_semver(text: &str) -> bool {
    let parts: Vec<&str> = text.split('.').collect();
    parts.len() == 3 && parts.iter().all(|p| !p.is_empty() && p.bytes().all(|c| c.is_ascii_digit()))
}

/// `^\\\\\.\\pipe\\[^\\/]+$` (the `pipe` segment is case-insensitive)
fn is_named_pipe(text: &str) -> bool {
    let Some(rest) = text.strip_prefix(r"\\.\") else {
        return false;
    };
    let Some(name) = rest.get(5..).filter(|_| rest.get(..5).is_some_and(|p| p.eq_ignore_ascii_case(r"pipe\"))) else {
        return false;
    };
    !name.is_empty() && !name.contains(['\\', '/'])
}

// ---------------------------------------------------------------------------
// Path checks: `absolute`, `inside` and `relativeSourcePath`.
// ---------------------------------------------------------------------------

fn host_is_absolute(text: &str) -> bool {
    is_absolute(Platform::host(), text)
}

fn absolute(value: &Value, label: &str) -> RkResult<String> {
    let text = value.as_str().filter(|text| !text.is_empty() && (host_is_absolute(text) || is_windows_path(text))).ok_or_else(|| err(format!("{label} must be an absolute path")))?;
    let platform = if is_windows_path(text) { Platform::Windows } else { Platform::Other };
    Ok(normalize(platform, text))
}

fn inside(root: &str, candidate: &str, label: &str) -> RkResult<String> {
    let root_windows = is_windows_path(root);
    let candidate_windows = is_windows_path(candidate);
    if root_windows != candidate_windows {
        let syntax = if root_windows { "Windows" } else { "POSIX" };
        return Err(err(format!("{label} must use {syntax} path syntax")));
    }
    let platform = if root_windows { Platform::Windows } else { Platform::Other };
    let result = relative(platform, root, candidate);
    let sep = platform.separator();
    let escapes = result.is_empty() || result == "." || result == ".." || result.starts_with(&format!("..{sep}")) || is_absolute(platform, &result);
    if escapes {
        Err(err(format!("{label} must remain below broker.externalRoot.path")))
    } else {
        Ok(candidate.to_string())
    }
}

// ---------------------------------------------------------------------------
// Sections
// ---------------------------------------------------------------------------

fn validate_tools(value: &Value) -> RkResult<Vec<Tool>> {
    let entries = value.as_array().ok_or_else(|| err("tools must be an array"))?;
    let mut seen = HashSet::new();
    let mut tools = Vec::with_capacity(entries.len());
    for (index, entry) in entries.iter().enumerate() {
        let label = format!("tools[{index}]");
        let tool = object(entry, &label)?;
        only(tool, TOOL_KEYS, &label)?;
        let id = required_string(field(tool, "id"), &format!("{label}.id"), Some(is_safe_token))?;
        if !seen.insert(id.clone()) {
            return Err(err(format!("duplicate tool id: {id}")));
        }
        let root = absolute(field(tool, "root"), &format!("{label}.root"))?;
        let path = inside(&root, &absolute(field(tool, "path"), &format!("{label}.path"))?, &format!("{label}.path"))?;
        let sha256 = field(tool, "sha256").as_str().filter(|digest| is_hex_256(digest)).ok_or_else(|| err(format!("{label}.sha256 must be a SHA-256 digest")))?;
        tools.push(Tool { id, path, root, sha256: sha256.to_ascii_lowercase() });
    }
    Ok(tools)
}

fn reference_tool(value: &Value, label: &str, ids: &HashSet<String>) -> RkResult<String> {
    let id = required_string(value, label, Some(is_safe_token))?;
    if !ids.contains(&id) {
        return Err(err(format!("{label} must reference a registered tool")));
    }
    Ok(id)
}

fn validate_shims(value: &Value, ids: &HashSet<String>) -> RkResult<BTreeMap<String, String>> {
    let shims = object(value, "shims")?;
    only(shims, SHIM_NAMES, "shims")?;
    shims.iter().map(|(shim, tool)| Ok((shim.clone(), reference_tool(tool, &format!("shims.{shim}"), ids)?))).collect()
}

fn optional_token(obj: &Obj, key: &str) -> RkResult<Option<String>> {
    obj.get(key).map(|value| required_string(value, &format!("defaults.{key}"), Some(is_safe_token))).transpose()
}

fn optional_tool_ref(obj: &Obj, key: &str, ids: &HashSet<String>) -> RkResult<Option<String>> {
    obj.get(key).map(|value| reference_tool(value, &format!("defaults.{key}"), ids)).transpose()
}

fn validate_defaults(value: &Value, ids: &HashSet<String>) -> RkResult<Defaults> {
    let defaults = object(value, "defaults")?;
    only(defaults, DEFAULT_KEYS, "defaults")?;
    let mut out = Defaults {
        repository_identity: optional_token(defaults, "repositoryIdentity")?,
        toolchain: optional_token(defaults, "toolchain")?,
        target_triple: optional_token(defaults, "targetTriple")?,
        build_profile: optional_token(defaults, "buildProfile")?,
        ..Defaults::default()
    };
    if let Some(list) = defaults.get("targetTriples") {
        let items = list.as_array().filter(|items| (1..=8).contains(&items.len())).ok_or_else(|| err("defaults.targetTriples must contain 1-8 target triples"))?;
        let mut triples = Vec::with_capacity(items.len());
        for (index, item) in items.iter().enumerate() {
            triples.push(required_string(item, &format!("defaults.targetTriples[{index}]"), Some(is_safe_token))?);
        }
        let unique: HashSet<&String> = triples.iter().collect();
        if unique.len() != triples.len() {
            return Err(err("defaults.targetTriples must be unique"));
        }
        if let Some(triple) = &out.target_triple {
            if !triples.contains(triple) {
                return Err(err("defaults.targetTriples must include defaults.targetTriple"));
            }
        }
        out.target_triples = Some(triples);
    }
    out.rustc_tool_id = optional_tool_ref(defaults, "rustcToolId", ids)?;
    out.rustdoc_tool_id = optional_tool_ref(defaults, "rustdocToolId", ids)?;
    out.sccache_tool_id = optional_tool_ref(defaults, "sccacheToolId", ids)?;
    if let Some(mode) = defaults.get("cacheMode") {
        out.cache_mode = Some(one_of(mode, &["disabled", "managed"], "defaults.cacheMode must be disabled or managed")?);
    }
    if let Some(linker) = defaults.get("windowsLinker") {
        out.windows_linker = Some(one_of(linker, &["link", "rust-lld"], "defaults.windowsLinker must be link or rust-lld")?);
    }
    if let Some(jobs) = defaults.get("cargoBuildJobs") {
        out.cargo_build_jobs = Some(nonnegative(jobs, "defaults.cargoBuildJobs", 1)?);
    }
    if let Some(dir) = defaults.get("crossCcDir") {
        if dir.as_str().is_some_and(|text| text.split(['/', '\\']).any(|segment| segment == "..")) {
            return Err(err("defaults.crossCcDir must not contain `..`"));
        }
        out.cross_cc_dir = Some(absolute(dir, "defaults.crossCcDir")?);
    }
    Ok(out)
}

/// Minimum accepted value for each bound. `targetCacheCapBytes` is 1 because an explicit zero is rejected.
fn bound_minimum(key: &str) -> i64 {
    match key {
        "workspaceDiscoveryTtlMs" => 0,
        "outputBufferBytes" => 1024,
        "targetCacheCapBytes"
        | "heartbeatIntervalMs"
        | "processGraceMs"
        | "controlConcurrency"
        | "analysisConcurrency"
        | "buildConcurrency"
        | "compileTokens"
        | "workspaceWriteConcurrency"
        | "workspaceDiscoveryTimeoutMs"
        | "compileBudgetUnits"
        | "buildCostUnits" => 1,
        "tempSweepOlderThanMs" | "gcIntervalMs" => 60_000,
        "budgetAdmissionWaitMs" => 1_000,
        _ => 0,
    }
}

fn validate_bounds(value: &Value, capacity: u64) -> RkResult<Bounds> {
    let bounds = object(value, "bounds")?;
    only(bounds, BOUND_KEYS, "bounds")?;
    let mut normalized = Map::new();
    normalized.insert("stallQuietMs".to_string(), json!(DEFAULT_STALL_QUIET_MS));
    normalized.insert("stallKillMs".to_string(), json!(DEFAULT_STALL_KILL_MS));
    normalized.insert("testRunCapMs".to_string(), json!(DEFAULT_TEST_RUN_CAP_MS));
    normalized.insert("gcIntervalMs".to_string(), json!(DEFAULT_GC_INTERVAL_MS));
    for key in BOUND_KEYS {
        if let Some(raw) = bounds.get(*key) {
            if *key == "incrementalTrim" {
                let mode = one_of(raw, &["off", "dry-run", "on"], "bounds.incrementalTrim must be off, dry-run or on")?;
                normalized.insert((*key).to_string(), json!(mode));
                continue;
            }
            let number = nonnegative(raw, &format!("bounds.{key}"), bound_minimum(key))?;
            normalized.insert((*key).to_string(), json!(number));
        }
    }
    let parsed: Bounds = serde_json::from_value(Value::Object(normalized)).map_err(|e| err(e.to_string()))?;

    if parsed.target_cache_cap_bytes.is_some_and(|cap| cap > capacity) {
        return Err(err("bounds.targetCacheCapBytes cannot exceed broker.capacityBytes"));
    }
    if let Some(cost) = parsed.build_cost_units {
        if parsed.compile_budget_units.is_none_or(|budget| cost > budget) {
            return Err(err("bounds.buildCostUnits requires compileBudgetUnits and cannot exceed it"));
        }
    }
    let output_buffer = parsed.output_buffer_bytes.unwrap_or(DEFAULT_OUTPUT_BUFFER_BYTES);
    let durable_output = parsed.output_head_bytes.unwrap_or(DEFAULT_OUTPUT_HEAD_TAIL_BYTES) + parsed.output_tail_bytes.unwrap_or(DEFAULT_OUTPUT_HEAD_TAIL_BYTES);
    if durable_output > output_buffer {
        return Err(err("bounds.outputHeadBytes + bounds.outputTailBytes cannot exceed bounds.outputBufferBytes"));
    }
    Ok(parsed)
}

fn validate_external_commands(value: &Value, ids: &HashSet<String>) -> RkResult<Vec<ExternalCommand>> {
    let entries = value.as_array().ok_or_else(|| err("externalCommands must be an array"))?;
    let mut seen = HashSet::new();
    let mut commands = Vec::with_capacity(entries.len());
    for (index, entry) in entries.iter().enumerate() {
        let label = format!("externalCommands[{index}]");
        let item = object(entry, &label)?;
        only(item, EXTERNAL_COMMAND_KEYS, &label)?;
        // The command registry owns the name rule; config only checks the shape.
        let command = field(item, "command").as_str();
        let valid = field(item, "shim").as_str() == Some("cargo")
            && command.is_some_and(is_external_command)
            && matches!(field(item, "lane").as_str(), Some("CONTROL" | "ANALYSIS" | "BUILD" | "WORKSPACE_WRITE"));
        let (Some(command), true) = (command, valid) else {
            return Err(err("invalid external command registration"));
        };
        let tool_id = reference_tool(field(item, "toolId"), &format!("{label}.toolId"), ids)?;
        let digest = field(item, "digest").as_str().filter(|digest| is_hex_256(digest)).ok_or_else(|| err(format!("{label}.digest must be a SHA-256 digest")))?;
        let key = format!("cargo:{command}");
        if !seen.insert(key.clone()) {
            return Err(err(format!("duplicate external command: {key}")));
        }
        commands.push(ExternalCommand {
            shim: "cargo".to_string(),
            command: command.to_string(),
            tool_id,
            lane: field(item, "lane").as_str().unwrap_or_default().to_string(),
            digest: digest.to_ascii_lowercase(),
        });
    }
    Ok(commands)
}

fn validate_sccache(value: &Value, defaults: &Defaults) -> RkResult<Sccache> {
    let sccache = object(value, "sccache")?;
    only(sccache, SCCACHE_KEYS, "sccache")?;
    let mode = match nullish(sccache, "mode") {
        None => "disabled".to_string(),
        Some(value) => one_of(value, &["disabled", "managed"], "sccache.mode must be disabled or managed")?,
    };
    let lifecycle_owner = match nullish(sccache, "lifecycleOwner") {
        None => None,
        Some(value) => Some(one_of(value, &["broker"], "sccache.lifecycleOwner must be broker or null")?),
    };
    let require_ownership_proof = nullish_bool(sccache, "requireOwnershipProof", "sccache.requireOwnershipProof")?;
    let client_side = nullish_bool(sccache, "clientSide", "sccache.clientSide")?;
    let expected_version = match nullish(sccache, "expectedVersion") {
        None => None,
        Some(value) => Some(value.as_str().filter(|version| is_semver(version)).ok_or_else(|| err("sccache.expectedVersion must be an exact semantic version"))?.to_string()),
    };
    let basedirs = match sccache.get("basedirs") {
        None => None,
        Some(value) => {
            let items =
                value.as_array().filter(|items| items.iter().all(|item| item.as_str().is_some_and(host_is_absolute))).ok_or_else(|| err("sccache.basedirs must be an array of absolute paths"))?;
            if items.is_empty() {
                return Err(err("sccache.basedirs must be non-empty when present"));
            }
            Some(items.iter().filter_map(|item| item.as_str().map(str::to_string)).collect())
        }
    };
    // Default true: a gate job compiles from a per-commit snapshot path, and without base directories sccache's key includes that path.
    let basedirs_enabled = nullish_bool_or(sccache, "basedirsEnabled", "sccache.basedirsEnabled", true)?;
    let log = sccache_log_filter(sccache)?;

    let managed = mode == "managed";
    if managed && (defaults.sccache_tool_id.is_none() || defaults.cache_mode.as_deref() != Some("managed")) {
        return Err(err("managed sccache requires a registered tool"));
    }
    if managed && (lifecycle_owner.as_deref() != Some("broker") || !require_ownership_proof) {
        return Err(err("managed sccache requires broker lifecycle ownership proof"));
    }
    if managed && expected_version.is_none() {
        return Err(err("managed sccache requires exact expectedVersion"));
    }
    if !managed && (client_side || lifecycle_owner.is_some() || require_ownership_proof || expected_version.is_some() || defaults.cache_mode.as_deref() == Some("managed")) {
        return Err(err("disabled sccache cannot carry managed ownership settings"));
    }

    let max_size_bytes = match nullish(sccache, "maxSizeBytes") {
        None => DEFAULT_SCCACHE_MAX_SIZE_BYTES,
        Some(value) => match safe_integer(value) {
            Some(n) if n >= 1 => n as u64,
            _ => return Err(err("sccache.maxSizeBytes must be a positive safe integer")),
        },
    };
    let gateway_port = nullish_u64(sccache, "gatewayPort", 4_227, "sccache.gatewayPort", 1)?;
    if gateway_port > 65_535 {
        return Err(err("sccache.gatewayPort must be <= 65535"));
    }
    Ok(Sccache {
        mode,
        client_side,
        lifecycle_owner,
        require_ownership_proof,
        expected_version,
        max_size_bytes,
        gateway_port: gateway_port as u16,
        health_lease_ms: nullish_u64(sccache, "healthLeaseMs", 10_000, "sccache.healthLeaseMs", 1)?,
        recovery_timeout_ms: nullish_u64(sccache, "recoveryTimeoutMs", 10_000, "sccache.recoveryTimeoutMs", 1)?,
        stats_interval_ms: nullish_u64(sccache, "statsIntervalMs", 60_000, "sccache.statsIntervalMs", 1)?,
        basedirs,
        basedirs_enabled,
        log,
    })
}

/// Validates a parsed `config.json` and returns the normalized typed config.
///
/// Error messages name the offending field.
/// Every failure is an [`RkError`] with [`ErrorCode::ConfigInvalid`].
pub fn validate_broker_config(value: &Value) -> RkResult<BrokerConfig> {
    let empty_object = Value::Object(Map::new());
    let empty_array = Value::Array(Vec::new());

    // Legacy: the first control-plane migration wrote nodePath. The plist owns the node
    // path now, so accept and drop it.
    let mut config = object(value, "broker config")?.clone();
    config.remove("nodePath");
    refuse_retired_keys(&config)?;
    only(&config, TOP_LEVEL_KEYS, "broker config")?;

    if let Some(version) = nullish(&config, "schemaVersion") {
        if safe_integer(version) != Some(2) {
            return Err(err("schemaVersion must be 2"));
        }
    }

    let broker = object(field(&config, "broker"), "broker")?;
    only(broker, BROKER_KEYS, "broker")?;
    let external = object(field(broker, "externalRoot"), "broker.externalRoot")?;
    only(external, EXTERNAL_ROOT_KEYS, "broker.externalRoot")?;
    let root_path = absolute(field(external, "path"), "broker.externalRoot.path")?;
    let control_root = match broker.get("controlRoot") {
        None => root_path.clone(),
        Some(value) => absolute(value, "broker.controlRoot")?,
    };
    let capacity_bytes = nonnegative(field(broker, "capacityBytes"), "broker.capacityBytes", 1)?;
    let external_root = ExternalRoot {
        path: root_path.clone(),
        volume_id: required_string(field(external, "volumeId"), "broker.externalRoot.volumeId", None)?,
        mounted: required_bool(field(external, "mounted"), "broker.externalRoot.mounted")?,
        writable: required_bool(field(external, "writable"), "broker.externalRoot.writable")?,
        internal: required_bool(field(external, "internal"), "broker.externalRoot.internal")?,
    };
    let state_file = inside(&control_root, &absolute(field(broker, "stateFile"), "broker.stateFile")?, "broker.stateFile")?;
    let receipts_dir = inside(&root_path, &absolute(field(broker, "receiptsDir"), "broker.receiptsDir")?, "broker.receiptsDir")?;
    let activation_fence_path = match broker.get("activationFencePath") {
        None => None,
        Some(value) => Some(inside(&control_root, &absolute(value, "broker.activationFencePath")?, "broker.activationFencePath")?),
    };
    if activation_fence_path.is_none() {
        return Err(err("broker.activationFencePath is required by schemaVersion 2"));
    }
    let temp_root = match broker.get("tempRoot") {
        None => None,
        Some(value) => Some(absolute(value, "broker.tempRoot")?),
    };
    let gate_root = match broker.get("gateRoot") {
        None => None,
        Some(value) => Some(absolute(value, "broker.gateRoot")?),
    };
    let broker_section =
        BrokerSection { temp_root, external_root, capacity_bytes, control_root: broker.get("controlRoot").map(|_| control_root.clone()), state_file, receipts_dir, activation_fence_path, gate_root };

    // Every Unix host binds the sccache gateway to `<temp root>/sccache-gateway.sock`, and `sun_path` is 104 bytes on macOS and 108 on
    // Linux. A temp root that does not fit used to be caught on macOS only; on Linux the broker started, then the gateway died at its
    // first compile with an opaque `sccache-gateway-exited` (E2E L0-02). Where no temp root is configured and the platform has no default,
    // the state layer uses `<data root>/tmp`, so that is the one checked.
    if Platform::host() != Platform::Windows {
        let options = crate::managed_roots::RootOptions::from_process(Platform::host());
        let temp_root = broker_section.effective_temp_root(&options).unwrap_or_else(|| std::path::Path::new(&root_path).join("tmp").to_string_lossy().into_owned());
        check_gateway_socket_fits(&temp_root)?;
    }

    let index_refresh_retry = match config.get("indexRefreshRetry") {
        None => true,
        Some(value) => required_bool(value, "indexRefreshRetry")?,
    };
    let coalesce_identical_requests = match config.get("coalesceIdenticalRequests") {
        None => false,
        Some(value) => required_bool(value, "coalesceIdenticalRequests")?,
    };

    let has_unix = config.contains_key("unixSocket");
    let has_pipe = config.contains_key("windowsPipe");
    if !has_unix && !has_pipe {
        return Err(err("unixSocket or windowsPipe is required"));
    }
    let unix_socket = if has_unix { Some(inside(&control_root, &absolute(field(&config, "unixSocket"), "unixSocket")?, "unixSocket")?) } else { None };
    let windows_pipe = if has_pipe {
        let pipe = field(&config, "windowsPipe").as_str().filter(|pipe| is_named_pipe(pipe)).ok_or_else(|| err("windowsPipe must be a named pipe path"))?;
        Some(pipe.to_string())
    } else {
        None
    };

    let tools = validate_tools(nullish(&config, "tools").unwrap_or(&empty_array))?;
    let tool_ids: HashSet<String> = tools.iter().map(|tool| tool.id.clone()).collect();
    let shims = validate_shims(nullish(&config, "shims").unwrap_or(&empty_object), &tool_ids)?;
    let defaults = validate_defaults(nullish(&config, "defaults").unwrap_or(&empty_object), &tool_ids)?;
    let bounds = validate_bounds(config.get("bounds").unwrap_or(&empty_object), capacity_bytes)?;
    let external_commands = config.get("externalCommands").map(|value| validate_external_commands(value, &tool_ids)).transpose()?;
    let sccache = validate_sccache(config.get("sccache").unwrap_or(&empty_object), &defaults)?;
    let mut adapters = BTreeMap::new();
    if let Some(value) = nullish(&config, "adapters") {
        let entries = value.as_object().ok_or_else(|| err("adapters must be an object"))?;
        for (id, entry) in entries {
            let tool = entry.get("tool").and_then(Value::as_str).ok_or_else(|| err(format!("adapters.{id}.tool is required")))?;
            if !tool_ids.contains(tool) {
                return Err(err(format!("adapters.{id}.tool must name a registered tool")));
            }
            adapters.insert(id.clone(), entry.clone());
        }
    }

    let build_rules = match nullish(&config, "buildRules") {
        None => BuildRules::default(),
        Some(value) => validate_build_rules(value)?,
    };

    let retention = match nullish(&config, "retention") {
        None => Retention::default(),
        Some(value) => validate_retention(value)?,
    };
    let scheduler = validate_scheduler(nullish(&config, "scheduler"), &bounds)?;
    let consume = nullish(&config, "consume").map(validate_consume).transpose()?;
    let admission = match nullish(&config, "admission") {
        None => Admission::default(),
        Some(value) => validate_admission(value)?,
    };
    let limits = match nullish(&config, "limits") {
        None => Limits::default(),
        Some(value) => validate_limits(value)?,
    };
    let build_budget = nullish(&config, "buildBudget").map(validate_build_budget).transpose()?;
    let mut bounds = bounds;
    // The budget's `targets` is the cap unless the operator set the bound; it is held to the capacity, never refused.
    if bounds.target_cache_cap_bytes.is_none() {
        bounds.target_cache_cap_bytes = build_budget.map(|budget| budget.targets.min(capacity_bytes));
    }
    let mut sccache = sccache;
    // The compiler-cache ceiling: an `sccache.maxSizeBytes` the operator wrote, else a `retention.sccacheCapBytes` they
    // wrote, else the budget's `sccache`, else the retention default.
    let written = |section: &str, key: &str| config.get(section).and_then(Value::as_object).is_some_and(|section| nullish(section, key).is_some());
    if !written("sccache", "maxSizeBytes") {
        sccache.max_size_bytes = match build_budget {
            Some(budget) if !written("retention", "sccacheCapBytes") => budget.sccache,
            _ => retention.sccache_cap_bytes,
        };
    }

    Ok(BrokerConfig {
        schema_version: 2,
        broker: broker_section,
        unix_socket,
        windows_pipe,
        tools,
        shims,
        defaults,
        bounds,
        external_commands,
        sccache,
        index_refresh_retry,
        coalesce_identical_requests,
        adapters,
        build_rules,
        retention,
        build_budget,
        scheduler,
        consume,
        admission,
        limits,
    })
}

fn validate_build_budget(value: &Value) -> RkResult<BuildBudget> {
    let section = object(value, "buildBudget")?;
    only(section, &BUILD_BUDGET_PARTS, "buildBudget")?;
    let defaults = BuildBudget::default();
    // `targets` and `sccache` become caps, so zero is refused as it is for their own keys; the rest may be zero.
    let budget = BuildBudget {
        targets: nullish_u64(section, "targets", defaults.targets, "buildBudget.targets", 1)?,
        sccache: nullish_u64(section, "sccache", defaults.sccache, "buildBudget.sccache", 1)?,
        cargo_home: nullish_u64(section, "cargoHome", defaults.cargo_home, "buildBudget.cargoHome", 0)?,
        toolchains: nullish_u64(section, "toolchains", defaults.toolchains, "buildBudget.toolchains", 0)?,
        trash: nullish_u64(section, "trash", defaults.trash, "buildBudget.trash", 0)?,
        slack: nullish_u64(section, "slack", defaults.slack, "buildBudget.slack", 0)?,
    };
    // The admission check triggers on the other workspaces plus `slack`, so a slack as large as the cap would run a pass
    // for every root and could never be met.
    if budget.slack >= budget.targets {
        return Err(err(format!(
            "buildBudget.slack ({}) must be smaller than buildBudget.targets ({}); a part left out takes its default, so lower slack when targets is set below it",
            budget.slack, budget.targets
        )));
    }
    Ok(budget)
}

fn validate_retention(value: &Value) -> RkResult<Retention> {
    let section = object(value, "retention")?;
    only(section, RETENTION_KEYS, "retention")?;
    // Deprecated and ignored, but still range-checked so an invalid old value is not silently accepted.
    if let Some(value) = nullish(section, "wsCapBytes") {
        nonnegative(value, "retention.wsCapBytes", 1)?;
    }
    let defaults = Retention::default();
    Ok(Retention {
        sccache_cap_bytes: nullish_u64(section, "sccacheCapBytes", defaults.sccache_cap_bytes, "retention.sccacheCapBytes", 1)?,
        prune_toolchains: match nullish(section, "pruneToolchains") {
            None => defaults.prune_toolchains,
            Some(value) => required_bool(value, "retention.pruneToolchains")?,
        },
        idle_days: nullish_u64(section, "idleDays", defaults.idle_days, "retention.idleDays", 1)?,
        primary_idle_days: nullish_u64(section, "primaryIdleDays", defaults.primary_idle_days, "retention.primaryIdleDays", 1)?,
        receipt_max_age_ms: nullish_u64(section, "receiptMaxAgeMs", defaults.receipt_max_age_ms, "retention.receiptMaxAgeMs", 1)?,
        receipt_keep_newest: nullish_u64(section, "receiptKeepNewest", defaults.receipt_keep_newest, "retention.receiptKeepNewest", 1)?,
    })
}

/// A JSON array of `owner/name` repositories, trimmed, lower-cased and de-duplicated in order. The scheduler's tiers
/// and the GC's warm pins share it, so the two lists agree on what spelling names a repository.
fn repository_list(raw: &Value, label: &str) -> RkResult<Vec<String>> {
    let bad = || err(format!("{label} must be an array of owner/name strings"));
    let mut out = Vec::new();
    for item in raw.as_array().ok_or_else(bad)? {
        let repo = item.as_str().ok_or_else(bad)?.trim().to_ascii_lowercase();
        match repo.split_once('/') {
            Some((owner, name)) if !owner.is_empty() && !name.is_empty() && !name.contains('/') => {
                if !out.contains(&repo) {
                    out.push(repo);
                }
            }
            _ => return Err(bad()),
        }
    }
    Ok(out)
}

fn validate_scheduler(value: Option<&Value>, bounds: &Bounds) -> RkResult<SchedulerSection> {
    let defaults = SchedulerSection { lock_wait_lend_max_units: default_lock_wait_lend_max_units(bounds), ..SchedulerSection::default() };
    let Some(value) = value else {
        return Ok(defaults);
    };
    let section = object(value, "scheduler")?;
    only(section, SCHEDULER_KEYS, "scheduler")?;
    let mut tiers: Option<Vec<Vec<String>>> = None;
    if let Some(raw) = nullish(section, "priorityTiers") {
        let bad = || err("scheduler.priorityTiers must be an array of arrays of owner/name strings");
        let items = raw.as_array().ok_or_else(bad)?;
        if items.len() > MAX_PRIORITY_TIERS {
            return Err(err(format!("scheduler.priorityTiers names at most {MAX_PRIORITY_TIERS} tiers (tier 1 preempts, tier 2 jumps the queue)")));
        }
        let mut list = Vec::new();
        for item in items {
            list.push(repository_list(item, "scheduler.priorityTiers").map_err(|_| bad())?);
        }
        tiers = Some(list);
    }
    // `priorityRepositories` is the pre-tier key: it is tier 1. Beside `priorityTiers` it adds to tier 1.
    if let Some(raw) = nullish(section, "priorityRepositories") {
        let legacy = repository_list(raw, "scheduler.priorityRepositories")?;
        match tiers.as_mut() {
            None => tiers = Some(if legacy.is_empty() { Vec::new() } else { vec![legacy] }),
            Some(list) => {
                if list.is_empty() {
                    list.push(Vec::new());
                }
                for repo in legacy {
                    if !list[0].contains(&repo) {
                        list[0].push(repo);
                    }
                }
            }
        }
    }
    // A repository in two tiers keeps only its first (highest) one.
    let mut seen: Vec<String> = Vec::new();
    let mut priority_tiers = tiers.unwrap_or(defaults.priority_tiers);
    for tier in &mut priority_tiers {
        tier.retain(|repo| {
            let fresh = !seen.contains(repo);
            if fresh {
                seen.push(repo.clone());
            }
            fresh
        });
    }
    let preempt_wait_ms = nullish_u64(section, "preemptWaitMs", defaults.preempt_wait_ms, "scheduler.preemptWaitMs", 0)?;
    let lock_wait_return_after_ms = nullish_u64(section, "lockWaitReturnAfterMs", defaults.lock_wait_return_after_ms, "scheduler.lockWaitReturnAfterMs", 0)?;
    let lock_wait_lend_max_units = nullish_u64(section, "lockWaitLendMaxUnits", defaults.lock_wait_lend_max_units, "scheduler.lockWaitLendMaxUnits", 0)?;
    Ok(SchedulerSection { priority_tiers, preempt_wait_ms, lock_wait_return_after_ms, lock_wait_lend_max_units })
}

fn validate_build_rules(value: &Value) -> RkResult<BuildRules> {
    let rules = object(value, "buildRules")?;
    only(rules, BUILD_RULES_KEYS, "buildRules")?;
    let flag = |key: &str| -> RkResult<bool> {
        match rules.get(key) {
            None => Ok(false),
            Some(value) => required_bool(value, &format!("buildRules.{key}")),
        }
    };
    let strings = |key: &str| -> RkResult<Vec<String>> {
        match rules.get(key) {
            None => Ok(Vec::new()),
            Some(Value::Array(items)) => items.iter().map(|item| item.as_str().map(str::to_owned).ok_or_else(|| err(format!("buildRules.{key} must be an array of strings")))).collect(),
            Some(_) => Err(err(format!("buildRules.{key} must be an array of strings"))),
        }
    };
    let primary_checkout_roots = strings("primaryCheckoutRoots")?;
    if let Some(root) = primary_checkout_roots.iter().find(|root| !host_is_absolute(root)) {
        return Err(err(format!("buildRules.primaryCheckoutRoots must be absolute: {root}")));
    }
    let forward_test_env = match rules.get("forwardTestEnv") {
        None => BTreeMap::new(),
        Some(Value::Object(map)) => {
            let mut out = BTreeMap::new();
            for (repository, names) in map {
                let list = names
                    .as_array()
                    .and_then(|items| items.iter().map(|i| i.as_str().map(str::to_owned)).collect::<Option<Vec<_>>>())
                    .ok_or_else(|| err(format!("buildRules.forwardTestEnv.{repository} must be an array of strings")))?;
                if let Some(reason) = list.iter().find_map(|name| rustright_policy::test_env::forbidden_forward_name(name)) {
                    return Err(err(format!("buildRules.forwardTestEnv.{repository}: {reason}")));
                }
                out.insert(repository.clone(), list);
            }
            out
        }
        Some(_) => return Err(err("buildRules.forwardTestEnv must be an object")),
    };
    // `*` would pin every repository, which leaves the GC nothing to evict and defeats the budget.
    let warm_repositories = match rules.get("warmRepositories") {
        None => None,
        Some(raw) => {
            let names_star = raw.as_array().is_some_and(|items| items.iter().any(|item| item.as_str().is_some_and(|text| text.trim() == "*")));
            if names_star {
                return Err(err("buildRules.warmRepositories cannot name `*`: pinning every repository defeats the build budget; list owner/name repositories"));
            }
            Some(repository_list(raw, "buildRules.warmRepositories")?)
        }
    };
    Ok(BuildRules {
        one_build_per_repository: flag("oneBuildPerRepository")?,
        allowed_profiles: strings("allowedProfiles")?,
        primary_checkout_roots,
        pipeline_enforced: strings("pipelineEnforced")?,
        // Absent: every repository. Present, even `[]`: exactly what the host wrote.
        test_run_cap_repos: if rules.contains_key("testRunCapRepos") { strings("testRunCapRepos")? } else { default_test_run_cap_repos() },
        warm_repositories,
        forward_test_env,
        allow_internal_drive_writes: flag("allowInternalDriveWrites")?,
        hold_deletions: flag("holdDeletions")?,
        stop_survivors: flag("stopSurvivors")?,
    })
}

fn validate_admission(value: &Value) -> RkResult<Admission> {
    let section = object(value, "admission")?;
    only(section, ADMISSION_KEYS, "admission")?;
    let trusted_entry = match nullish(section, "trustedEntry") {
        None => None,
        Some(raw) => Some(validate_trusted_entry(raw)?),
    };
    Ok(Admission { trusted_entry })
}

fn validate_trusted_entry(value: &Value) -> RkResult<TrustedEntry> {
    let label = "admission.trustedEntry";
    let section = object(value, label)?;
    only(section, TRUSTED_ENTRY_KEYS, label)?;
    let text = |key: &str| section.get(key).and_then(Value::as_str).ok_or_else(|| err(format!("{label}.{key} must be a string")));
    let path = text("path")?;
    let windows_drive = path.len() >= 3 && path.as_bytes()[0].is_ascii_alphabetic() && path.as_bytes()[1] == b':' && matches!(path.as_bytes()[2], b'\\' | b'/');
    if path.trim().is_empty() || path != path.trim() || !(Path::new(path).is_absolute() || windows_drive) {
        return Err(err(format!("{label}.path must be a non-empty absolute path")));
    }
    let sha256 = text("sha256")?;
    if sha256.len() != 64 || !sha256.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)) {
        return Err(err(format!("{label}.sha256 must be 64 lowercase hex characters")));
    }
    Ok(TrustedEntry { path: path.to_owned(), sha256: sha256.to_owned() })
}

fn validate_limits(value: &Value) -> RkResult<Limits> {
    let section = object(value, "limits")?;
    only(section, LIMITS_KEYS, "limits")?;
    let defaults = Limits::default();
    let read_only_deadline_ms = nullish_u64(section, "readOnlyDeadlineMs", defaults.read_only_deadline_ms, "limits.readOnlyDeadlineMs", 0)?;
    let class_deadline_ms = match nullish(section, "classDeadlineMs") {
        None => defaults.class_deadline_ms,
        Some(raw) => {
            let classes = raw.as_object().ok_or_else(|| err("limits.classDeadlineMs must be an object of class names to milliseconds"))?;
            let mut out = BTreeMap::new();
            for (class, ms) in classes {
                if !is_job_class(class) {
                    return Err(err(format!("limits.classDeadlineMs.{class}: a class name is upper-case letters and underscores")));
                }
                out.insert(class.clone(), nonnegative(ms, &format!("limits.classDeadlineMs.{class}"), 0)?);
            }
            out
        }
    };
    let queue_deadline_ms = nullish_u64(section, "queueDeadlineMs", defaults.queue_deadline_ms, "limits.queueDeadlineMs", 0)?;
    let compile_notice_ms = nullish_u64(section, "compileNoticeMs", defaults.compile_notice_ms, "limits.compileNoticeMs", 0)?;
    let compile_warn_ms = nullish_u64(section, "compileWarnMs", defaults.compile_warn_ms, "limits.compileWarnMs", 0)?;
    let compile_last_warn_ms = nullish_u64(section, "compileLastWarnMs", defaults.compile_last_warn_ms, "limits.compileLastWarnMs", 0)?;
    let compile_kill_ms = nullish_u64(section, "compileKillMs", defaults.compile_kill_ms, "limits.compileKillMs", 0)?;
    // The steps that are on must rise: notice, then warning, then last warning, then the kill.
    let steps = [("compileNoticeMs", compile_notice_ms), ("compileWarnMs", compile_warn_ms), ("compileLastWarnMs", compile_last_warn_ms), ("compileKillMs", compile_kill_ms)];
    let mut previous: Option<(&str, u64)> = None;
    for (name, ms) in steps.into_iter().filter(|(_, ms)| *ms > 0) {
        if let Some((before, before_ms)) = previous.filter(|(_, before_ms)| ms <= *before_ms) {
            return Err(err(format!("limits.{name} ({ms}) must be greater than limits.{before} ({before_ms})")));
        }
        previous = Some((name, ms));
    }
    Ok(Limits { read_only_deadline_ms, class_deadline_ms, queue_deadline_ms, compile_notice_ms, compile_warn_ms, compile_last_warn_ms, compile_kill_ms })
}

/// `^[A-Z][A-Z_]{0,31}$`: a job class name, spelled as `compile_class` and the lanes spell them.
fn is_job_class(text: &str) -> bool {
    let bytes = text.as_bytes();
    (1..=32).contains(&bytes.len()) && bytes[0].is_ascii_uppercase() && bytes[1..].iter().all(|c| c.is_ascii_uppercase() || *c == b'_')
}

/// Removes a UTF-8 byte-order mark. Windows editors write one by default, and
/// `serde_json` would otherwise fail on it with an opaque message.
pub fn strip_bom(text: &str) -> &str {
    text.strip_prefix('\u{feff}').unwrap_or(text)
}

/// Reads and validates a broker config file. Read and parse failures are
/// reported as `invalid broker config: ...`.
pub fn load_broker_config(path: &Path) -> RkResult<BrokerConfig> {
    if path.as_os_str().is_empty() {
        return Err(err("config path is required"));
    }
    let bytes = std::fs::read(path).map_err(|e| err(format!("invalid broker config: {e}")))?;
    let text = String::from_utf8_lossy(&bytes);
    let parsed: Value = serde_json::from_str(strip_bom(&text)).map_err(|e| err(format!("invalid broker config: {e}")))?;
    validate_broker_config(&parsed)
}

/// Top-level sections bootstrap does not generate, or generates only as an empty placeholder (`externalCommands: []`).
/// They are the operator's alone, so a forced bootstrap copies each one from the previous config whole. Every other
/// top-level key is either generated (`schemaVersion`, `broker`, `unixSocket`, `windowsPipe`, `tools`, `shims`,
/// `defaults`, `outputPolicy`, `sccache`, `bounds`, `buildBudget`) and follows the rules in
/// [`preserve_operator_tuned_config`].
const OPERATOR_SECTIONS: &[&str] = &["externalCommands", "indexRefreshRetry", "coalesceIdenticalRequests", "adapters", "buildRules", "retention", "scheduler", "consume", "admission", "limits"];

/// Carries operator-tuned values from `previous` into a regenerated `next` config: `buildBudget`,
/// `broker.tempRoot`, `bounds`, a smaller legacy `sccache.maxSizeBytes`, and every section in `OPERATOR_SECTIONS`
/// (`externalCommands`, `indexRefreshRetry`, `coalesceIdenticalRequests`, `adapters`, `buildRules`,
/// `retention`, `scheduler`, `consume`, `admission` and `limits`) whole. A host keeps its adapters, build rules and warm pins across
/// `bootstrap --force`; only the keys bootstrap generates (tools, shims, defaults, roots, sockets, host-derived
/// bounds) are regenerated.
///
/// Returns the names of the preserved settings. `next` is mutated in place.
/// Host-derived bounds always come from the regenerated config. A previous
/// sccache size is kept only when it is smaller than the generated ceiling,
/// and a previous `buildBudget` is the operator's and replaces the generated one.
/// A carried section must still validate beside the regenerated config; one that no longer does is left out and is
/// not listed, as an invalid `bounds` is.
///
/// LEGACY, lenient: this silently leaves out a carried value that does not validate, which BR3 forbids for an install.
/// No installer path calls it; bootstrap and the cutover use [`carry_operator_config`], which refuses with the key path,
/// and [`authorize_config_change_in`], which judges the result. It stays exported for callers outside this workspace.
pub fn preserve_operator_tuned_config(next: &mut Value, previous: &Value) -> Vec<String> {
    let mut preserved = Vec::new();
    let prev = match previous.as_object() {
        Some(prev) if next.is_object() => prev,
        _ => return preserved,
    };
    let Some(next_obj) = next.as_object_mut() else {
        return preserved;
    };

    let previous_max = prev.get("sccache").and_then(|s| s.get("maxSizeBytes")).and_then(safe_integer).filter(|n| *n >= 1);
    if let (Some(previous_max), Some(sccache)) = (previous_max, next_obj.get_mut("sccache").and_then(Value::as_object_mut)) {
        let generated_is_larger = sccache.get("maxSizeBytes").and_then(safe_integer).is_some_and(|g| previous_max < g);
        if generated_is_larger {
            sccache.insert("maxSizeBytes".to_string(), json!(previous_max));
            preserved.push("sccache.maxSizeBytes".to_string());
        }
    }

    // The build budget is the operator's to tune, so a valid previous block replaces the generated one whole. Of the
    // legacy caps only an `sccache.maxSizeBytes` smaller than the budget's `sccache` is carried into it, which keeps a
    // host's tighter compiler cache; a previous `targetCacheCapBytes` never is (see RETIRED_HOST_BOUNDS below).
    if let Some(previous_budget) = prev.get("buildBudget").filter(|budget| validate_build_budget(budget).is_ok()) {
        next_obj.insert("buildBudget".to_string(), previous_budget.clone());
        preserved.push("buildBudget".to_string());
    }
    let next_budget_sccache = next_obj.get("buildBudget").and_then(|budget| validate_build_budget(budget).ok()).map(|budget| budget.sccache);
    if let (Some(previous_max), Some(budget_sccache)) = (previous_max, next_budget_sccache) {
        if (previous_max as u64) < budget_sccache {
            if let Some(budget) = next_obj.get_mut("buildBudget").and_then(Value::as_object_mut) {
                budget.insert("sccache".to_string(), json!(previous_max));
                preserved.push("buildBudget.sccache".to_string());
            }
        }
    }

    // An operator-chosen temp root survives regeneration (bootstrap writes the host default).
    if let Some(temp_root) = prev.get("broker").and_then(|b| b.get("tempRoot")).filter(|v| v.is_string()) {
        if let Some(broker) = next_obj.get_mut("broker").and_then(Value::as_object_mut) {
            if broker.get("tempRoot") != Some(temp_root) {
                broker.insert("tempRoot".to_string(), temp_root.clone());
                preserved.push("broker.tempRoot".to_string());
            }
        }
    }

    if let Some(prev_bounds) = prev.get("bounds").and_then(Value::as_object) {
        let generated = next_obj.get("bounds").cloned();
        let generated_obj = generated.as_ref().and_then(Value::as_object);
        let mut merged = prev_bounds.clone();
        // Host-derived bounds are regenerated from the host, never carried forward; retired ones are dropped.
        for key in HOST_DERIVED_BOUNDS.into_iter().chain(RETIRED_HOST_BOUNDS) {
            if stated_host_limit_survives(&format!("bounds.{key}"), merged.get(key).and_then(safe_integer), generated_obj.and_then(|g| g.get(key)).and_then(safe_integer)) {
                continue;
            }
            match generated_obj.and_then(|g| g.get(key)) {
                Some(value) => {
                    merged.insert(key.to_string(), value.clone());
                }
                None => {
                    merged.remove(key);
                }
            }
        }
        next_obj.insert("bounds".to_string(), Value::Object(merged));
        let candidate = Value::Object(next_obj.clone());
        if validate_broker_config(&candidate).is_ok() {
            preserved.push("bounds".to_string());
        } else {
            match generated {
                Some(original) => {
                    next_obj.insert("bounds".to_string(), original);
                }
                None => {
                    next_obj.remove("bounds");
                }
            }
        }
    }

    // Last, so each section is checked against the final bounds and tools (`scheduler` and `adapters` read them).
    for key in OPERATOR_SECTIONS {
        let Some(section) = prev.get(*key) else {
            continue;
        };
        let generated = next_obj.get(*key).cloned();
        if generated.as_ref() == Some(section) {
            continue;
        }
        next_obj.insert((*key).to_string(), section.clone());
        if validate_broker_config(&Value::Object(next_obj.clone())).is_ok() {
            preserved.push((*key).to_string());
        } else {
            match generated {
                Some(original) => {
                    next_obj.insert((*key).to_string(), original);
                }
                None => {
                    next_obj.remove(*key);
                }
            }
        }
    }
    preserved
}

/// The paths bootstrap generates from the roots it is run with but an operator may have placed elsewhere (BR3: the
/// `externalRoot`, the control root, the state file, the receipts directory, the activation fence and the broker socket).
/// They validate against each other (`stateFile` and `unixSocket` lie inside the control root, `receiptsDir` inside the
/// external root), so they are carried as one group or not at all.
const OPERATOR_PLACEMENT_PATHS: &[&str] = &["broker.externalRoot", "broker.controlRoot", "broker.gateRoot", "broker.stateFile", "broker.receiptsDir", "broker.activationFencePath", "unixSocket"];

/// Operator-tunable values bootstrap generates as constants. Each is carried on its own when the previous config states it.
const OPERATOR_TUNED_PATHS: &[&str] = &["windowsPipe", "outputPolicy", "sccache.gatewayPort", "sccache.healthLeaseMs", "sccache.recoveryTimeoutMs", "sccache.statsIntervalMs"];

/// The keys that make up the cache-mode decision. They are carried from the previous config as one group (a path the
/// previous config does not state is removed from the candidate), so the mode, the client side, the lifecycle owner, the
/// ownership proof, the expected version and the tool id never disagree with each other.
const OPERATOR_CACHE_PATHS: &[&str] =
    &["defaults.cacheMode", "defaults.sccacheToolId", "sccache.mode", "sccache.clientSide", "sccache.lifecycleOwner", "sccache.requireOwnershipProof", "sccache.expectedVersion"];

/// Generated key paths whose entries, once the live config states them, are the operator's: an entry the live config
/// lacks may be added (a shim for a new tool), but a stated entry is never changed or dropped without a named migration.
const GENERATED_UNLESS_STATED: &[&str] = &["shims"];

/// Host-derived limits whose stated value is a ceiling. A stated value LOWER than the host-derived one is the operator's
/// choice and survives bootstrap and an upgrade; a higher one is regenerated down to what the host can carry, and that
/// change is in the diff. A candidate that raises a stated lower value (or drops it) is an unnamed change.
const HOST_LIMIT_CAPS: &[&str] = &["bounds.compileBudgetUnits", "bounds.buildCostUnits", "bounds.buildConcurrency", "defaults.cargoBuildJobs"];

/// Host-derived limits whose stated value is a floor. A stated floor is the operator's whichever side of the derived one
/// it lies on (a raised floor is more protection, a lowered one is a stated choice); a candidate that changes it is unnamed.
const HOST_LIMIT_FLOORS: &[&str] = &["bounds.gcFreeFloorBytes"];

/// Whether a host-derived limit the previous config states survives regeneration: a ceiling stated below the host-derived
/// one, a floor stated at all (and not equal, which changes nothing).
fn stated_host_limit_survives(path: &str, stated: Option<i64>, derived: Option<i64>) -> bool {
    match (stated, derived) {
        (Some(stated), Some(derived)) => (HOST_LIMIT_CAPS.contains(&path) && stated < derived) || (HOST_LIMIT_FLOORS.contains(&path) && stated != derived),
        (Some(_), None) => HOST_LIMIT_FLOORS.contains(&path),
        _ => false,
    }
}

/// Whether a candidate change to a host-derived limit overrides what the live config states.
fn host_limit_overridden(path: &str, old: Option<&Value>, new: Option<&Value>) -> bool {
    if HOST_LIMIT_CAPS.contains(&path) {
        return match (old.and_then(Value::as_i64), new.and_then(Value::as_i64)) {
            (Some(old), Some(new)) => new > old,
            (Some(_), None) => true,
            _ => false,
        };
    }
    HOST_LIMIT_FLOORS.contains(&path) && old.is_some() && new != old
}

fn value_at<'a>(root: &'a Value, path: &str) -> Option<&'a Value> {
    path.split('.').try_fold(root, |current, part| current.as_object()?.get(part))
}

/// Sets (`Some`) or removes (`None`) the value at a dotted path, creating objects on the way. A parent that is not an
/// object is replaced, which only happens for a config the validator refuses anyway.
fn set_at(root: &mut Value, path: &str, value: Option<Value>) {
    let parts: Vec<&str> = path.split('.').collect();
    let (last, parents) = parts.split_last().expect("a path has a part");
    let mut current = root;
    for part in parents {
        if !current.is_object() {
            *current = json!({});
        }
        let object = current.as_object_mut().expect("object");
        if !object.contains_key(*part) {
            if value.is_none() {
                return;
            }
            object.insert((*part).to_string(), json!({}));
        }
        current = object.get_mut(*part).expect("present");
    }
    if let Some(object) = current.as_object_mut() {
        match value {
            Some(value) => {
                object.insert((*last).to_string(), value);
            }
            None => {
                object.remove(*last);
            }
        }
    }
}

/// Applies the edits to `next` together and keeps them only if the whole config still validates. On failure `next` is as
/// it was and the validator's message is returned for the caller to name beside the key paths. An edit that changes
/// nothing is not an edit: returns `Ok(false)`.
fn try_edits(next: &mut Value, edits: &[(&str, Option<Value>)]) -> Result<bool, String> {
    let before: Vec<Option<Value>> = edits.iter().map(|(path, _)| value_at(next, path).cloned()).collect();
    if edits.iter().zip(&before).all(|((_, value), old)| value == old) {
        return Ok(false);
    }
    for (path, value) in edits {
        set_at(next, path, value.clone());
    }
    match validate_broker_config(next) {
        Ok(_) => Ok(true),
        Err(error) => {
            for ((path, _), old) in edits.iter().zip(before) {
                set_at(next, path, old);
            }
            Err(error.message)
        }
    }
}

/// BR3: carries every operator-set value from `previous` into the regenerated `next` and never resets one silently.
///
/// Carried, beyond what [`preserve_operator_tuned_config`] keeps: the placement paths (`OPERATOR_PLACEMENT_PATHS`) and
/// the tunables in `OPERATOR_TUNED_PATHS`; the stated `defaults` toolchain, target triples and build profile; the cache
/// mode as one group (`OPERATOR_CACHE_PATHS`); the shim targets the operator mapped; and a previous
/// `sccache.maxSizeBytes` larger than the generated one, not only a smaller one.
/// What bootstrap regenerates from the host stays regenerated (see [`KEY_OWNERSHIP`]): tools, new shims, tool ids, job count, host-derived bounds, the retired
/// `bounds.targetCacheCapBytes`. A stated `workspaceDiscoveryTimeoutMs` (2 s, 10 s) and a stated 150 GiB `sccache.maxSizeBytes`
/// are kept like any other stated value; host-derived ceilings the operator stated lower, and floors, are kept as well.
///
/// A previous value that is present but does not survive validation beside the regenerated config is refused: the error
/// names each key path and the validator's reason, and `next` is left partly merged for the caller to discard. A previous
/// config from before a rename or removal must go through the key migration first (`config_keys::migrated_value`).
/// A `previous` that is not an object carries nothing.
///
/// Returns the names of the carried settings.
pub fn carry_operator_config(next: &mut Value, previous: &Value) -> RkResult<Vec<String>> {
    let mut preserved = Vec::new();
    let mut refused: Vec<String> = Vec::new();
    let Some(prev) = previous.as_object() else {
        return Ok(preserved);
    };
    if !next.is_object() {
        return Ok(preserved);
    }
    fn carry(next: &mut Value, preserved: &mut Vec<String>, refused: &mut Vec<String>, name: &str, edits: &[(&str, Option<Value>)]) {
        match try_edits(next, edits) {
            Ok(true) => preserved.push(name.to_string()),
            Ok(false) => {}
            Err(message) => refused.push(format!("{name} ({message})")),
        }
    }

    // Placement: roots, state, receipts, fence and broker socket stay where the operator put them. Only the paths the
    // previous config states are carried; one it does not state keeps the generated value, which the validator then
    // checks against the carried ones (a mismatch refuses with the key path, never resets the operator's roots).
    let placement: Vec<(&str, Option<Value>)> =
        OPERATOR_PLACEMENT_PATHS.iter().filter_map(|path| value_at(previous, path).filter(|value| !value.is_null()).map(|value| (*path, Some(value.clone())))).collect();
    if !placement.is_empty() {
        carry(next, &mut preserved, &mut refused, "broker.placement", &placement);
    }
    for path in OPERATOR_TUNED_PATHS.iter().copied() {
        if let Some(value) = value_at(previous, path).filter(|value| !value.is_null()) {
            carry(next, &mut preserved, &mut refused, path, &[(path, Some(value.clone()))]);
        }
    }

    // Operator defaults: the toolchain, the target triples and the build profile survive as stated. The tool ids and the
    // job count follow the discovered tools and the host, so they stay regenerated (KEY_OWNERSHIP).
    let default_targets: Vec<(&str, Option<Value>)> =
        ["defaults.targetTriple", "defaults.targetTriples"].iter().filter_map(|path| value_at(previous, path).filter(|value| !value.is_null()).map(|value| (*path, Some(value.clone())))).collect();
    if !default_targets.is_empty() {
        carry(next, &mut preserved, &mut refused, "defaults.targets", &default_targets);
    }
    for path in ["defaults.toolchain", "defaults.buildProfile"] {
        if let Some(value) = value_at(previous, path).filter(|value| !value.is_null()) {
            carry(next, &mut preserved, &mut refused, path, &[(path, Some(value.clone()))]);
        }
    }

    // A job count the operator stated below the host-derived one survives; a higher one is regenerated down to the host.
    if let (Some(stated), Some(derived)) = (value_at(previous, "defaults.cargoBuildJobs").and_then(safe_integer), value_at(next, "defaults.cargoBuildJobs").and_then(safe_integer)) {
        if stated < derived {
            carry(next, &mut preserved, &mut refused, "defaults.cargoBuildJobs", &[("defaults.cargoBuildJobs", Some(json!(stated)))]);
        }
    }

    // The cache mode is one decision spread over several keys, so the previous config's whole group is carried or none of
    // it: a stated `disabled` is not turned to `managed` just because a supported sccache is now installed (a value equal
    // to the generated one proves nothing about who set it). The group must validate beside the regenerated tools.
    if ["defaults.cacheMode", "sccache.mode"].iter().any(|path| value_at(previous, path).is_some_and(|value| !value.is_null())) {
        let cache: Vec<(&str, Option<Value>)> = OPERATOR_CACHE_PATHS.iter().map(|path| (*path, value_at(previous, path).cloned())).collect();
        carry(next, &mut preserved, &mut refused, "defaults.cacheMode", &cache);
    }

    // Shim targets the operator mapped survive for every tool the regenerated config still has; a shim for a new tool is
    // the generated one.
    if let (Some(prev_shims), Some(next_shims)) = (value_at(previous, "shims").and_then(Value::as_object), value_at(next, "shims").and_then(Value::as_object).cloned()) {
        let paths: Vec<(String, Value)> =
            prev_shims.iter().filter(|(id, value)| next_shims.contains_key(*id) && next_shims.get(*id) != Some(*value)).map(|(id, value)| (format!("shims.{id}"), value.clone())).collect();
        let edits: Vec<(&str, Option<Value>)> = paths.iter().map(|(path, value)| (path.as_str(), Some(value.clone()))).collect();
        if !edits.is_empty() {
            carry(next, &mut preserved, &mut refused, "shims", &edits);
        }
    }

    // The build budget is the operator's, whole.
    if let Some(budget) = prev.get("buildBudget").filter(|budget| !budget.is_null()) {
        match validate_build_budget(budget) {
            Ok(_) => carry(next, &mut preserved, &mut refused, "buildBudget", &[("buildBudget", Some(budget.clone()))]),
            Err(error) => refused.push(format!("buildBudget ({})", error.message)),
        }
    }

    // The legacy compiler-cache cap, larger or smaller than the generated one. With a budget the cap lives in its `sccache`.
    match prev.get("sccache").and_then(|s| s.get("maxSizeBytes")).filter(|value| !value.is_null()) {
        None => {}
        Some(raw) => match safe_integer(raw).filter(|n| *n >= 1) {
            None => refused.push("sccache.maxSizeBytes (must be a positive safe integer)".to_string()),
            Some(cap) => {
                if next.get("sccache").and_then(|s| s.get("maxSizeBytes")).is_some() || next.get("buildBudget").is_none() {
                    carry(next, &mut preserved, &mut refused, "sccache.maxSizeBytes", &[("sccache.maxSizeBytes", Some(json!(cap)))]);
                } else {
                    carry(next, &mut preserved, &mut refused, "buildBudget.sccache", &[("buildBudget.sccache", Some(json!(cap)))]);
                }
            }
        },
    }

    // An operator-chosen temp root survives regeneration (bootstrap writes the host default).
    if let Some(temp_root) = prev.get("broker").and_then(|b| b.get("tempRoot")).filter(|value| !value.is_null()) {
        if temp_root.is_string() {
            carry(next, &mut preserved, &mut refused, "broker.tempRoot", &[("broker.tempRoot", Some(temp_root.clone()))]);
        } else {
            refused.push("broker.tempRoot (must be a string)".to_string());
        }
    }

    // Bounds: operator tuning is carried; the host-derived ones come from the host and the retired ones are dropped.
    if let Some(prev_bounds) = prev.get("bounds").filter(|bounds| !bounds.is_null()) {
        match prev_bounds.as_object() {
            None => refused.push("bounds (must be an object)".to_string()),
            Some(prev_bounds) => {
                let generated = next.get("bounds").cloned();
                let generated_obj = generated.as_ref().and_then(Value::as_object);
                let mut merged = prev_bounds.clone();
                // A stated `workspaceDiscoveryTimeoutMs` of 2 s or 10 s is kept like any other stated value: it equals an old
                // default, which proves nothing about who set it. Only a release naming that key changes it (the cutover's
                // floor check then refuses a value below the broker's known-bad bound, naming the key).
                for key in HOST_DERIVED_BOUNDS.into_iter().chain(RETIRED_HOST_BOUNDS) {
                    let generated_value = generated_obj.and_then(|g| g.get(key));
                    // An operator-lowered host limit survives: a ceiling stated below the host-derived one, a floor stated at all.
                    let stated_path = format!("bounds.{key}");
                    if stated_host_limit_survives(&stated_path, merged.get(key).and_then(safe_integer), generated_value.and_then(safe_integer)) {
                        continue;
                    }
                    match generated_value {
                        Some(value) => {
                            merged.insert(key.to_string(), value.clone());
                        }
                        None => {
                            merged.remove(key);
                        }
                    }
                }
                carry(next, &mut preserved, &mut refused, "bounds", &[("bounds", Some(Value::Object(merged)))]);
            }
        }
    }

    // Last, so each section is checked against the final bounds and tools (`scheduler` and `adapters` read them).
    for key in OPERATOR_SECTIONS.iter().copied() {
        if let Some(section) = prev.get(key) {
            carry(next, &mut preserved, &mut refused, key, &[(key, Some(section.clone()))]);
        }
    }

    if refused.is_empty() {
        return Ok(preserved);
    }
    Err(err(format!(
        "operator configuration does not survive the upgrade and will not be reset silently: {}; correct or remove each key in the live config, then run bootstrap again",
        refused.join("; ")
    )))
}

/// Named migrations beyond [`REMOVED_KEYS`] and [`RENAMED_KEYS`]: key paths (or key-path prefixes) a release changes on
/// purpose. Empty until a release names one; a change names its key here and in its change notes.
pub const NAMED_MIGRATIONS: &[&str] = &[];

/// The fields a renamed object keeps when it moves, by old path: the new object holds only these (`treeSha256` and
/// `treeManifest` are dropped from the trusted gate; the validator refuses unknown fields). A rename not listed here moves
/// its whole value.
pub const RENAMED_KEY_FIELDS: &[(&str, &[&str])] = &[("buildRules.checkAdmission.trustedGate", &["path", "sha256"])];

/// One key (or subtree) this release adds that the previous release did not state, with what the previous release did
/// when it was absent. The candidate config never authorizes its own additions: an addition passes only when it is listed
/// here, the value the candidate states equals `new_value`, and `new_value` equals `old_effective` (the value the previous
/// release acted on while the key was absent). A key whose effective value changes is not an addition: name it in
/// [`NAMED_MIGRATIONS`], with its change note.
#[derive(Debug, Clone, Copy)]
pub struct ReleaseAddition {
    /// Dotted key path (or subtree prefix) from the config root.
    pub path: &'static str,
    /// JSON of the value the previous release effectively used while the key was absent.
    pub old_effective: &'static str,
    /// JSON of the value this release writes, or the subtree the candidate must hold at `path`.
    pub new_value: &'static str,
    /// Why the addition is safe; copied into the change record.
    pub reason: &'static str,
}

/// The additions this release permits. Empty until a release lists one; a listed entry must keep `old_effective` equal to
/// `new_value` or the addition is refused as a behavior change.
pub const RELEASE_ADDITIONS: &[ReleaseAddition] = &[];

/// Who owns a key path across a bootstrap or an upgrade.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum KeyOwner {
    /// The operator's. A stated value survives; any change needs a named migration.
    Operator,
    /// Regenerated from the host on every bootstrap; a change is expected and is recorded with its reason.
    Generated,
    /// Bootstrap writes its default when the live config does not state the key. A stated value is the operator's: it
    /// survives, and changing it needs a named migration.
    GeneratedOnAbsent,
}

/// One row of [`KEY_OWNERSHIP`].
#[derive(Debug, Clone, Copy)]
pub struct KeyOwnership {
    pub path: &'static str,
    pub owner: KeyOwner,
    pub reason: &'static str,
}

/// Ownership per key path; the longest matching path wins and an unlisted path is the operator's. `tools`, `shims`,
/// `defaults` and `sccache.mode` are listed as generated, each with the reason bootstrap rewrites it: they come from what
/// the host has installed, and [`assert_no_tool_loss`] refuses a regeneration that drops a tool. Every change to one is
/// recorded in the semantic diff, never silent.
pub const KEY_OWNERSHIP: &[KeyOwnership] = &[
    KeyOwnership { path: "tools", owner: KeyOwner::Generated, reason: "tool ids, paths and hashes are discovered from the host PATH on each bootstrap; a dropped tool is refused separately" },
    KeyOwnership {
        path: "shims",
        owner: KeyOwner::Generated,
        reason: "the shim table follows the discovered tools; an entry the live config states is carried and never changed unnamed (GENERATED_UNLESS_STATED)",
    },
    KeyOwnership {
        path: "defaults",
        owner: KeyOwner::GeneratedOnAbsent,
        reason: "toolchain, target triples, build profile and cache mode: an operator's stated value survives (a value equal to the generated one is not proof nobody set it)",
    },
    KeyOwnership { path: "defaults.rustcToolId", owner: KeyOwner::Generated, reason: "follows the discovered tools" },
    KeyOwnership { path: "defaults.rustdocToolId", owner: KeyOwner::Generated, reason: "follows the discovered tools" },
    KeyOwnership {
        path: "defaults.cargoBuildJobs",
        owner: KeyOwner::Generated,
        reason: "derived from the host CPUs and memory; a stated value below the derived one is the operator's and survives (HOST_LIMIT_CAPS)",
    },
    KeyOwnership {
        path: "sccache.mode",
        owner: KeyOwner::GeneratedOnAbsent,
        reason: "the cache mode is carried from the live config as one group; the generated one applies only when the live config states none",
    },
    KeyOwnership { path: "sccache.clientSide", owner: KeyOwner::GeneratedOnAbsent, reason: "follows sccache.mode" },
    KeyOwnership { path: "sccache.lifecycleOwner", owner: KeyOwner::GeneratedOnAbsent, reason: "follows sccache.mode" },
    KeyOwnership { path: "sccache.requireOwnershipProof", owner: KeyOwner::GeneratedOnAbsent, reason: "follows sccache.mode" },
    KeyOwnership { path: "sccache.expectedVersion", owner: KeyOwner::GeneratedOnAbsent, reason: "the sccache version the cache mode was set with" },
    KeyOwnership {
        path: "bounds.compileBudgetUnits",
        owner: KeyOwner::Generated,
        reason: "derived from the host CPUs and memory; a stated value below the derived one is the operator's and survives (HOST_LIMIT_CAPS)",
    },
    KeyOwnership {
        path: "bounds.buildCostUnits",
        owner: KeyOwner::Generated,
        reason: "derived from the host CPUs and memory; a stated value below the derived one is the operator's and survives (HOST_LIMIT_CAPS)",
    },
    KeyOwnership {
        path: "bounds.buildConcurrency",
        owner: KeyOwner::Generated,
        reason: "derived from the host CPUs and memory; a stated value below the derived one is the operator's and survives (HOST_LIMIT_CAPS)",
    },
    KeyOwnership { path: "bounds.gcFreeFloorBytes", owner: KeyOwner::Generated, reason: "derived from the managed volume size; a stated floor is the operator's and survives (HOST_LIMIT_FLOORS)" },
    KeyOwnership { path: "bounds.targetCacheCapBytes", owner: KeyOwner::Generated, reason: "retired: the target cap is buildBudget.targets now" },
    KeyOwnership { path: "broker.capacityBytes", owner: KeyOwner::Generated, reason: "the managed volume's capacity" },
    KeyOwnership { path: "schemaVersion", owner: KeyOwner::GeneratedOnAbsent, reason: "the schema this release writes" },
    KeyOwnership { path: "broker", owner: KeyOwner::GeneratedOnAbsent, reason: "roots, state file, receipts directory, fence path and temp root come from the bootstrap roots" },
    KeyOwnership { path: "unixSocket", owner: KeyOwner::GeneratedOnAbsent, reason: "the broker socket under the control root" },
    KeyOwnership { path: "windowsPipe", owner: KeyOwner::GeneratedOnAbsent, reason: "the broker pipe name" },
    KeyOwnership { path: "outputPolicy", owner: KeyOwner::GeneratedOnAbsent, reason: "the output policy default" },
    KeyOwnership { path: "externalCommands", owner: KeyOwner::GeneratedOnAbsent, reason: "an empty command list is the default" },
    KeyOwnership { path: "sccache", owner: KeyOwner::GeneratedOnAbsent, reason: "gateway port, lease and timing defaults" },
    KeyOwnership { path: "sccache.maxSizeBytes", owner: KeyOwner::Operator, reason: "an operator's compiler-cache cap" },
    KeyOwnership { path: "bounds", owner: KeyOwner::GeneratedOnAbsent, reason: "concurrency, buffer and timeout defaults" },
    KeyOwnership { path: "buildBudget", owner: KeyOwner::GeneratedOnAbsent, reason: "the volume-sized build budget default" },
];

/// The owner and reason of a key path (longest match; unlisted is the operator's).
pub fn key_owner(path: &str) -> (KeyOwner, &'static str) {
    KEY_OWNERSHIP
        .iter()
        .filter(|row| path_covers(row.path, path))
        .max_by_key(|row| row.path.len())
        .map(|row| (row.owner, row.reason))
        .unwrap_or((KeyOwner::Operator, "operator-owned: not generated by bootstrap"))
}

/// Legacy keys whose value moves to a new path during regeneration, as `(from, to, reason)`. The move passes only when it
/// preserves the value and the destination did not already hold a different one.
pub const LEGACY_MOVES: &[(&str, &str, &str)] = &[("sccache.maxSizeBytes", "buildBudget.sccache", "the legacy compiler-cache cap becomes the build budget's sccache part")];

fn path_covers(entry: &str, path: &str) -> bool {
    path == entry || path.strip_prefix(entry).is_some_and(|rest| rest.starts_with('.'))
}

/// Every leaf of a config as `dotted.path -> value`. Objects are descended; arrays and scalars are leaves, and an empty
/// object is a leaf too, so an emptied section shows as a change.
pub fn config_key_paths(config: &Value) -> BTreeMap<String, Value> {
    fn walk(prefix: &str, value: &Value, out: &mut BTreeMap<String, Value>) {
        match value.as_object() {
            Some(object) if !object.is_empty() => {
                for (key, child) in object {
                    let path = if prefix.is_empty() { key.clone() } else { format!("{prefix}.{key}") };
                    walk(&path, child, out);
                }
            }
            _ => {
                out.insert(prefix.to_string(), value.clone());
            }
        }
    }
    let mut out = BTreeMap::new();
    walk("", config, &mut out);
    out
}

/// Every key path whose value differs between `old` and `new` (added, removed or changed), sorted.
pub fn changed_key_paths(old: &Value, new: &Value) -> Vec<String> {
    let (old, new) = (config_key_paths(old), config_key_paths(new));
    let mut paths: Vec<&String> = old.keys().chain(new.keys()).collect();
    paths.sort();
    paths.dedup();
    paths.into_iter().filter(|path| old.get(*path) != new.get(*path)).cloned().collect()
}

/// Where a config change is judged. The installer's candidate is never allowed to authorize its own additions; bootstrap
/// additionally lets a key its own generator writes (ownership [`KeyOwner::GeneratedOnAbsent`]) appear when the live config
/// did not state it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ChangeContext {
    Installer,
    Bootstrap,
}

/// One semantic change: the key path, the value before and after (`None` is absent) and the reason it is allowed. The
/// installer writes these into the receipt and the rollback journal.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ConfigDiffEntry {
    pub key_path: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub old: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub new: Option<Value>,
    pub reason: String,
}

/// A change no migration, release addition, retired default or ownership row authorizes.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct UnnamedChange {
    pub key_path: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub old: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub new: Option<Value>,
    pub why: String,
}

impl UnnamedChange {
    /// One line for an error message.
    pub fn describe(&self) -> String {
        let show = |value: &Option<Value>| value.as_ref().map_or_else(|| "absent".to_string(), Value::to_string);
        format!("{} ({}; {} -> {})", self.key_path, self.why, show(&self.old), show(&self.new))
    }
}

/// What [`authorize_config_change`] allowed: every semantic change with its reason, sorted by key path.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Authorized {
    pub diff: Vec<ConfigDiffEntry>,
}

struct AppliedRename {
    from: &'static str,
    to: &'static str,
    raw: Value,
    kept: Value,
}

/// The old config with each renamed key moved to its new name: the value-preserving canonical form the candidate is
/// compared against. The destination is never exempt: a config that already holds the new key keeps its value there and
/// must match the candidate. A config that holds both names with different values is a conflict and is refused.
fn canonicalize_renames(old: &Value) -> Result<(Value, Vec<AppliedRename>), Vec<UnnamedChange>> {
    let mut canon = old.clone();
    let mut applied = Vec::new();
    let mut conflicts = Vec::new();
    for &(from, to) in RENAMED_KEYS {
        let Some(raw) = value_at(&canon, from).cloned() else { continue };
        let kept = match (RENAMED_KEY_FIELDS.iter().find(|(path, _)| *path == from), raw.as_object()) {
            (Some((_, fields)), Some(object)) => Value::Object(object.iter().filter(|(key, _)| fields.contains(&key.as_str())).map(|(k, v)| (k.clone(), v.clone())).collect()),
            _ => raw.clone(),
        };
        match value_at(&canon, to).cloned() {
            Some(existing) if existing != kept => {
                conflicts.push(UnnamedChange {
                    key_path: to.to_string(),
                    old: Some(existing),
                    new: Some(kept),
                    why: format!("the config states both {from} and {to} with different values; keep one"),
                });
                continue;
            }
            Some(_) => {}
            None => set_at(&mut canon, to, Some(kept.clone())),
        }
        set_at(&mut canon, from, None);
        applied.push(AppliedRename { from, to, raw, kept });
    }
    if conflicts.is_empty() {
        Ok((canon, applied))
    } else {
        Err(conflicts)
    }
}

/// An empty section a migration may leave behind: `path` is, or holds, a removed or renamed key.
fn left_by_migration(path: &str) -> bool {
    REMOVED_KEYS.iter().copied().chain(RENAMED_KEYS.iter().map(|(from, _)| *from)).any(|key| path_covers(path, key))
}

fn authorize_with(old: &Value, new: &Value, named: &[&str], context: ChangeContext, additions: &[ReleaseAddition]) -> Result<Authorized, Vec<UnnamedChange>> {
    let (canon, renames) = canonicalize_renames(old)?;
    let old_leaves = config_key_paths(&canon);
    let new_leaves = config_key_paths(new);
    let related = |path: &str| old_leaves.keys().any(|leaf| path_covers(leaf, path) || path_covers(path, leaf));

    let mut diff: Vec<ConfigDiffEntry> = Vec::new();
    for rename in &renames {
        if value_at(new, rename.to) == Some(&rename.kept) {
            diff.push(ConfigDiffEntry {
                key_path: rename.to.to_string(),
                old: Some(rename.raw.clone()),
                new: Some(rename.kept.clone()),
                reason: format!("renamed from {}; value preserved", rename.from),
            });
        }
    }
    let moves: Vec<(&str, &str, &str)> = LEGACY_MOVES
        .iter()
        .copied()
        .filter(|(from, to, _)| match value_at(&canon, from).filter(|v| !v.is_null()) {
            Some(value) => value_at(new, from).is_none() && value_at(new, to) == Some(value) && value_at(&canon, to).is_none_or(|held| held == value),
            None => false,
        })
        .collect();
    for (from, to, reason) in &moves {
        let value = value_at(&canon, from).cloned();
        diff.push(ConfigDiffEntry { key_path: (*to).to_string(), old: value.clone(), new: value, reason: format!("moved from {from}: {reason}") });
    }

    let mut unnamed = Vec::new();
    for path in changed_key_paths(&canon, new) {
        let (old_value, new_value) = (old_leaves.get(&path), new_leaves.get(&path));
        let authorize = |reason: String| ConfigDiffEntry { key_path: path.clone(), old: old_value.cloned(), new: new_value.cloned(), reason };

        let reason = if new_value.is_none() && REMOVED_KEYS.iter().any(|key| path_covers(key, &path)) {
            Some("removed by this release (REMOVED_KEYS)".to_string())
        } else if NAMED_MIGRATIONS.iter().chain(named).any(|entry| path_covers(entry, &path)) {
            Some("named migration".to_string())
        } else if moves.iter().any(|(from, to, _)| path_covers(from, &path) || path_covers(to, &path)) {
            Some("legacy key moved with its value (see the move entry)".to_string())
        } else if let Some(row) = additions.iter().find(|row| {
            path_covers(row.path, &path)
                && !related(row.path)
                && serde_json::from_str::<Value>(row.new_value)
                    .ok()
                    .as_ref()
                    .is_some_and(|expected| value_at(new, row.path) == Some(expected) && serde_json::from_str::<Value>(row.old_effective).ok().as_ref() == Some(expected))
        }) {
            Some(format!("release addition {}: {}", row.path, row.reason))
        } else if ((new_value == Some(&json!({})) && old_value.is_none()) || (old_value == Some(&json!({})) && new_value.is_none())) && left_by_migration(&path) {
            Some("section left empty by migrated keys".to_string())
        } else {
            match key_owner(&path) {
                // A stated entry under a table the tools generate is the operator's: only an added entry is generated.
                // A stated host limit lower than the host-derived one is the operator's: raising or dropping it is unnamed.
                (KeyOwner::Generated, _) if host_limit_overridden(&path, old_value, new_value) => None,
                (KeyOwner::Generated, _) if old_value.is_some() && GENERATED_UNLESS_STATED.iter().any(|entry| path_covers(entry, &path)) => None,
                (KeyOwner::Generated, why) => Some(format!("generated by bootstrap: {why}")),
                (KeyOwner::GeneratedOnAbsent, why) if context == ChangeContext::Bootstrap && old_value.is_none() && !related(&path) => {
                    Some(format!("bootstrap default for a key the live config does not state: {why}"))
                }
                _ => None,
            }
        };
        match reason {
            Some(reason) => diff.push(authorize(reason)),
            None => {
                let (owner, owner_why) = key_owner(&path);
                let what = match (old_value, new_value) {
                    (None, _) => "added",
                    (_, None) => "removed",
                    _ => "changed",
                };
                unnamed.push(UnnamedChange {
                    key_path: path.clone(),
                    old: old_value.cloned(),
                    new: new_value.cloned(),
                    why: format!("{what}; no migration, release addition or retired default names it ({owner:?}: {owner_why})"),
                });
            }
        }
    }
    if !unnamed.is_empty() {
        return Err(unnamed);
    }
    diff.sort_by(|a, b| a.key_path.cmp(&b.key_path));
    Ok(Authorized { diff })
}

/// The one authorization gate for a config change (BR3). `old` is the installed config as the running broker reads it
/// (before any migration); `new` is the candidate the new broker would read. The old config is first migrated to its
/// canonical form (renamed keys moved, value-preserving; a config naming both the old and the new key with different values
/// is refused), then compared with the candidate. A change passes only when a release migration names it:
/// [`REMOVED_KEYS`], a rename, [`NAMED_MIGRATIONS`], a listed [`RELEASE_ADDITIONS`] entry whose effective value is
/// unchanged, a [`LEGACY_MOVES`] move, or a key [`KEY_OWNERSHIP`] declares generated. The
/// candidate never authorizes itself: an unlisted addition, a renamed destination that was not there before, or a changed
/// operator value is returned as an [`UnnamedChange`]. On success the [`Authorized`] diff is the record the installer writes.
pub fn authorize_config_change(old: &Value, new: &Value) -> Result<Authorized, Vec<UnnamedChange>> {
    authorize_with(old, new, &[], ChangeContext::Installer, RELEASE_ADDITIONS)
}

/// [`authorize_config_change`] for a given [`ChangeContext`], with extra `named` key paths (prefixes) the caller's change names.
pub fn authorize_config_change_in(old: &Value, new: &Value, named: &[&str], context: ChangeContext) -> Result<Authorized, Vec<UnnamedChange>> {
    authorize_with(old, new, named, context, RELEASE_ADDITIONS)
}

/// BR3: the changed key paths between the installed config and the one an upgrade would run that no migration names, as
/// [`authorize_config_change_in`] judges them for the installer. An empty result is the only one that lets the upgrade
/// proceed. A config that names a renamed key twice with different values returns the destination path.
pub fn unnamed_config_changes(old: &Value, new: &Value, named: &[&str]) -> Vec<String> {
    match authorize_with(old, new, named, ChangeContext::Installer, RELEASE_ADDITIONS) {
        Ok(_) => Vec::new(),
        Err(changes) => {
            let mut paths: Vec<String> = changes.into_iter().map(|change| change.key_path).collect();
            paths.sort();
            paths
        }
    }
}

fn tool_ids(config: &Value) -> Vec<String> {
    config.get("tools").and_then(Value::as_array).map(|tools| tools.iter().filter_map(|t| t.get("id").and_then(Value::as_str).map(str::to_string)).collect()).unwrap_or_default()
}

/// Refuses a regenerated config that drops tools the working config has. Tool
/// discovery reads PATH, so a bootstrap from a shell without `~/.cargo/bin`
/// once lost cargo and sccache and the broker could not start.
pub fn assert_no_tool_loss(next: &Value, previous: &Value) -> RkResult<()> {
    let kept = tool_ids(next);
    let lost: Vec<String> = tool_ids(previous).into_iter().filter(|id| !kept.contains(id)).collect();
    if lost.is_empty() {
        return Ok(());
    }
    Err(err(format!("regenerated config would drop tools: {}; run bootstrap from a shell whose PATH exposes them (or remove them from the existing config deliberately)", lost.join(", "))))
}

#[cfg(test)]
mod sccache_cache_key_tests {
    use super::*;

    fn section(value: Value) -> Obj {
        value.as_object().expect("object").clone()
    }

    #[test]
    fn basedirs_enabled_defaults_to_true_and_an_explicit_false_turns_it_off() {
        let absent = section(json!({}));
        assert!(nullish_bool_or(&absent, "basedirsEnabled", "sccache.basedirsEnabled", true).unwrap());
        let null = section(json!({ "basedirsEnabled": null }));
        assert!(nullish_bool_or(&null, "basedirsEnabled", "sccache.basedirsEnabled", true).unwrap());
        let off = section(json!({ "basedirsEnabled": false }));
        assert!(!nullish_bool_or(&off, "basedirsEnabled", "sccache.basedirsEnabled", true).unwrap());
        let on = section(json!({ "basedirsEnabled": true }));
        assert!(nullish_bool_or(&on, "basedirsEnabled", "sccache.basedirsEnabled", true).unwrap());
        let bad = section(json!({ "basedirsEnabled": "yes" }));
        assert!(nullish_bool_or(&bad, "basedirsEnabled", "sccache.basedirsEnabled", true).is_err());
        // Every other flag still defaults to false.
        assert!(!nullish_bool(&absent, "clientSide", "sccache.clientSide").unwrap());
    }

    #[test]
    fn validated_sccache_section_defaults_basedirs_on_and_carries_log() {
        let defaults = Defaults::default();
        let plain = validate_sccache(&json!({}), &defaults).unwrap();
        assert!(plain.basedirs_enabled);
        assert_eq!(plain.log, None);
        let off = validate_sccache(&json!({ "basedirsEnabled": false, "log": "sccache::compiler::rust=debug" }), &defaults).unwrap();
        assert!(!off.basedirs_enabled);
        assert_eq!(off.log.as_deref(), Some("sccache::compiler::rust=debug"));
    }

    #[test]
    fn sccache_log_is_one_printable_token() {
        assert_eq!(sccache_log_filter(&section(json!({}))).unwrap(), None);
        assert_eq!(sccache_log_filter(&section(json!({ "log": null }))).unwrap(), None);
        assert_eq!(sccache_log_filter(&section(json!({ "log": "warn" }))).unwrap().as_deref(), Some("warn"));
        for bad in [json!(""), json!("a b"), json!(7), json!("x".repeat(257)), json!("tab\t")] {
            assert!(sccache_log_filter(&section(json!({ "log": bad }))).is_err());
        }
    }
}
