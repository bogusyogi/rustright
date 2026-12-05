//! `NativeOpenSslCache`: builds OpenSSL once per full recipe key
//! under a short root, publishes it immutably and returns target-prefixed variables for
//! `openssl-sys`.
//!
//! Producer exclusion is held by the operating system (`lock.rs`). The wait bound on a
//! caller only limits how long that caller waits. Expiry skips the native cache for the
//! caller and never revokes or steals the producer's lock.

use super::host::{NativeHost, RunRequest, DEFAULT_OUTPUT_LIMIT};
use super::lock::{self, Attempt, ProducerLock};
use super::recipe::{
    derive_key_for, detect_openssl, detect_sqlcipher_candidate, find_overrides, injection_environment, lock_package_source, metadata_needs_system_sqlcipher, parse_cargo_lock_packages,
    parse_metadata_selection, render_helper_crate, sqlcipher_pinned_package, Derived, Detection, Env, Inputs, Package, Selection, Toolchain, Trigger, CRATES_IO_REGISTRY_SOURCE,
    OPENSSL_RECIPE_VERSION, REQUIRED_LIBS,
};
use crate::fsops::io_err as rk_io_err;
use crate::lifecycle::fresh_id;
use crate::time::iso_from_ms;
use rustright_core::{Clock, ProcessIdentity, RkError, RkResult};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};
use std::thread;
use std::time::{Duration, Instant, UNIX_EPOCH};

pub const OPENSSL_OPT_OUT_ENV: &str = "RUSTRIGHT_NATIVE_OPENSSL_CACHE";
/// Legacy spelling of [`OPENSSL_OPT_OUT_ENV`], still read when the new name is unset.
/// Default caller-side bound on waiting for a live producer.
pub const DEFAULT_LOCK_WAIT_MS: u64 = 45 * 60_000;
const LOCK_POLL: Duration = Duration::from_millis(500);
const METADATA_TIMEOUT: Duration = Duration::from_secs(120);
/// `cargo metadata` for a large workspace exceeds 2 MB, so the limit is 256 MiB.
const METADATA_OUTPUT_LIMIT: usize = 256 * 1024 * 1024;
/// Bound on the reason recorded with a skip.
const DETAIL_BYTES: usize = 2048;
const ATTEMPT_DETAIL_BYTES: usize = 1024;
const PRODUCER_TIMEOUT: Duration = Duration::from_secs(90 * 60);

/// Whether a native cache entry was reused, built, or skipped.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Status {
    Hit,
    Miss,
    Skipped,
}

/// Result of [`NativeOpenSslCache::prepare`].
#[derive(Debug, Clone, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Prepared {
    pub status: Status,
    pub key: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub skipped: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub overrides: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub recovered: Option<String>,
    /// Why OpenSSL was provisioned (`Trigger::as_str`); `None` when no trigger was confirmed.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub trigger: Option<&'static str>,
    pub build_ms: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub verify_ms: Option<u64>,
    pub path: Option<PathBuf>,
    pub environment: Env,
}

impl Prepared {
    fn skipped(reason: &str) -> Self {
        Self {
            status: Status::Skipped,
            key: None,
            skipped: Some(reason.to_string()),
            overrides: None,
            error: None,
            recovered: None,
            trigger: None,
            build_ms: None,
            verify_ms: None,
            path: None,
            environment: Env::new(),
        }
    }
}

/// Inputs to one OpenSSL preparation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PrepareRequest {
    pub lock_root: PathBuf,
    pub target_triple: String,
    /// The consuming build's environment. Scanned for user overrides.
    pub environment: Env,
    pub argv: Vec<String>,
    pub cargo_path: PathBuf,
    /// Environment for producer and metadata processes. `None` inherits for metadata and is empty for the producer.
    pub producer_environment: Option<Env>,
}

/// What a sweep of the native root evicted, and the pins it honoured.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct NativeGc {
    pub evicted: Vec<String>,
    pub pinned: Vec<String>,
}

/// Why a preparation could not complete.
enum Failure {
    /// Another live producer holds the lock and the caller's wait bound expired.
    Busy(String),
    Failed(String),
}

/// A finished entry, as seen by `ensure` and `produce`.
struct Entry {
    status: Status,
    path: PathBuf,
    build_ms: u64,
    verify_ms: Option<u64>,
    recovered: Option<String>,
}

/// Everything the producer needs, computed once per preparation.
struct Job {
    derived: Derived,
    source: Package,
    cc_version: Option<String>,
    selection: Selection,
    trigger: Trigger,
    toolchain: Toolchain,
    target: String,
    cargo: PathBuf,
    producer_env: Env,
}

#[derive(Debug, Serialize, Deserialize)]
struct FileRecord {
    size: u64,
    sha256: String,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct Manifest {
    key: String,
    recipe_version: u32,
    expected_header_version: String,
    files: BTreeMap<String, FileRecord>,
}

/// Manifest written beside a published entry.
#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct ManifestOut<'a> {
    schema_version: u32,
    recipe_version: u32,
    key: &'a str,
    key16: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    trigger: Option<&'static str>,
    expected_header_version: &'a str,
    inputs: &'a Inputs,
    #[serde(rename = "opensslSrc")]
    open_ssl_src: &'a Package,
    #[serde(rename = "opensslSysVersion")]
    open_ssl_sys_version: Option<&'a str>,
    toolchain: &'a Toolchain,
    target_triple: &'a str,
    produced_at: String,
    files: &'a BTreeMap<String, FileRecord>,
}

pub struct NativeOpenSslCache {
    root: PathBuf,
    host: Arc<dyn NativeHost>,
    clock: Arc<dyn Clock>,
    environment: Env,
    lock_wait_ms: u64,
    verified: Mutex<HashMap<String, String>>,
    /// What the metadata resolved for these inputs, `Neither` included. Kept too, so a workspace that never uses
    /// `openssl-src` does not run `cargo metadata` (and wait on Cargo's package-cache lock) for every root (rustright, 20 Oct).
    /// Each answer carries the manifests and cargo config it depended on and is dropped when one changes, see `metadata_inputs`.
    resolutions: Mutex<HashMap<String, CachedResolution>>,
    /// The package the sqlcipher trigger builds; the broker's pin unless a test pins a fixture crate.
    sqlcipher_pin: Package,
    toolchains: Mutex<HashMap<String, Toolchain>>,
    /// Producer builds that failed recently, by entry key, with when. A failed build is not started again for the same key for
    /// [`FAILED_BUILD_HOLD`]: the inputs that decide it (source, features, target, toolchain) are the key, so an immediate second attempt fails
    /// the same way and only holds the build lane (Dell, 2026-11-10: 189 of 189 attempts failed, about 36 s each, 1 h 53 min of the one lane).
    /// It is tried again after the hold, because a failure can also come from the host and pass (a full disk, a file in use): held until a
    /// restart, one such failure switched the prebuilt OpenSSL off for every later job with no way back but restarting the broker.
    failed: Mutex<HashMap<String, (String, Instant)>>,
    /// Metadata resolutions that failed recently, by [`metadata_id`]. The answer of a failed resolution is not cached like a successful one
    /// (there is no package list to name its inputs), so every job of a workspace whose lock file is out of date ran the metadata command twice,
    /// offline and online, before it could start: 2.3 to 3.8 s between the permit and the spawn on every compile (Dell, 2026-12-02,
    /// `NATIVE_OPENSSL` `metadata-unavailable` on 8 of 8 compiles of one workspace). A failure is held for [`METADATA_FAILURE_HOLD`] while
    /// the root manifest and the cargo configs it was judged under are unchanged; the answer to a held job is the same recorded skip.
    resolution_failures: Mutex<HashMap<String, FailedResolution>>,
    /// GB-118: superset (`--all-features`) questions that failed offline, by [`metadata_id`], with the root input digests they failed
    /// under. Not asked again until one of those inputs changes; the build's own selection is asked instead, as before.
    superset_failures: Mutex<HashMap<String, Vec<InputDigest>>>,
    /// GB-119: metadata questions running now, by [`metadata_id`]. A second caller of the same question waits for the running one and reads
    /// its answer from `resolutions` / `resolution_failures` instead of running its own `cargo metadata` (the queued job's prefetch and the
    /// same job's call after its permit are the same question). Never held while a flight is waited on or while another map is locked.
    in_flight: Mutex<HashMap<String, Arc<Flight>>>,
}

/// One running metadata question: `done` flips once, when its owner finishes (or unwinds), and wakes every waiter.
struct Flight {
    done: Mutex<bool>,
    finished: Condvar,
}

/// The owner of a [`Flight`]; dropping it (also on a panic) removes the question from the in-flight map and wakes the waiters.
struct FlightOwner<'a> {
    cache: &'a NativeOpenSslCache,
    id: String,
    flight: Arc<Flight>,
}

impl Drop for FlightOwner<'_> {
    fn drop(&mut self) {
        locked(&self.cache.in_flight).remove(&self.id);
        *locked(&self.flight.done) = true;
        self.flight.finished.notify_all();
    }
}

/// The longest a caller waits for another caller's running question: both modes of `cargo metadata` at their own timeout, plus slack.
/// After it the waiter asks for itself.
const FLIGHT_WAIT_BOUND: Duration = Duration::from_secs(2 * METADATA_TIMEOUT.as_secs() + 30);

/// How long a failed metadata resolution is answered from memory. Short, because the inputs that are watched are only the ones that can be
/// listed without the metadata (a member manifest edited to fix the lock file is not among them): the cost of a stale answer is one job
/// that skips the prebuilt OpenSSL (a recorded, fail-open skip), and the next job after the hold resolves again.
pub(crate) const METADATA_FAILURE_HOLD: Duration = Duration::from_secs(30);

/// A failed metadata resolution, when it failed, and the digests of the inputs it was judged under.
struct FailedResolution {
    detail: String,
    at: Instant,
    inputs: Vec<InputDigest>,
}

/// The failure still held for `id` at `now` and how much of the hold is left, or `None` (and the entry is dropped) once the hold has
/// passed or `inputs_unchanged` says an input it was judged under changed.
fn held_resolution_failure(failures: &mut HashMap<String, FailedResolution>, id: &str, now: Instant, inputs_unchanged: impl Fn(&[InputDigest]) -> bool) -> Option<(String, Duration)> {
    let failure = failures.get(id)?;
    let age = now.saturating_duration_since(failure.at);
    if age >= METADATA_FAILURE_HOLD || !inputs_unchanged(&failure.inputs) {
        failures.remove(id);
        return None;
    }
    Some((failure.detail.clone(), METADATA_FAILURE_HOLD - age))
}

/// How long a failed producer build is not started again for the same key. Long enough that a build that cannot pass costs the lane six
/// attempts an hour at most; short enough that a failure the host caused clears without anyone restarting the broker.
pub(crate) const FAILED_BUILD_HOLD: Duration = Duration::from_secs(600);

/// The failure still held for `key` at `now` and how much of the hold is left, or `None` (and the entry is dropped) once the hold has passed.
fn held_failure(failed: &mut HashMap<String, (String, Instant)>, key: &str, now: Instant) -> Option<(String, Duration)> {
    let (message, at) = failed.get(key)?.clone();
    let age = now.saturating_duration_since(at);
    if age >= FAILED_BUILD_HOLD {
        failed.remove(key);
        return None;
    }
    Some((message, FAILED_BUILD_HOLD - age))
}

/// What `cargo metadata` resolved for the consuming build. `OpensslSrc` wins over `SqlcipherSystem`: a resolved
/// `openssl-src` is built from the consumer's own lock, and its OpenSSL also serves a bundled SQLCipher.
#[derive(Debug, Clone)]
enum Resolution {
    OpensslSrc(Selection),
    SqlcipherSystem,
    Neither,
}

fn locked<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

fn text_err(path: &Path, err: io::Error) -> String {
    format!("{}: {err}", path.display())
}

fn short(key16: &str) -> &str {
    &key16[..8]
}

fn tail(text: &str, count: usize) -> String {
    let total = text.chars().count();
    text.chars().skip(total.saturating_sub(count)).collect()
}

fn truncate(text: &str, count: usize) -> String {
    text.chars().take(count).collect()
}

fn code_text(code: Option<i32>) -> String {
    code.map_or_else(|| "null".to_string(), |code| code.to_string())
}

/// Producer environment filter: wrappers, sccache and parent-target variables are removed. On Windows the make variables go too:
/// openssl-src builds with `nmake`, which reads `MAKEFLAGS` and refuses GNU make's spelling (`-j16`, a jobserver) with
/// "NMAKE : fatal error U1065: invalid option '-'", so every producer build failed on the Dell while the broker exported them.
fn is_stripped_env(name: &str) -> bool {
    is_stripped_env_on(name, cfg!(windows))
}

fn is_stripped_env_on(name: &str, windows: bool) -> bool {
    let upper = name.to_ascii_uppercase();
    if windows && matches!(upper.as_str(), "MAKEFLAGS" | "MFLAGS" | "CARGO_MAKEFLAGS" | "MAKELEVEL") {
        return true;
    }
    matches!(upper.as_str(), "RUSTC_WRAPPER" | "RUSTC_WORKSPACE_WRAPPER" | "CARGO_BUILD_RUSTC_WRAPPER" | "CARGO_TARGET_DIR" | "CARGO_BUILD_TARGET_DIR")
        || upper.starts_with("SCCACHE_")
        || upper.starts_with("RUSTRIGHT_PARENT_")
        // legacy RightKit spelling: removed by task L-1
        || upper.starts_with("RIGHTKIT_PARENT_")
}

/// Feature flags that change the selected `openssl-src` features.
fn cargo_feature_flags(argv: &[String]) -> Vec<String> {
    let mut flags = Vec::new();
    let mut features: Vec<String> = Vec::new();
    let mut packages: Vec<String> = Vec::new();
    let mut index = 0;
    while index < argv.len() {
        let arg = argv[index].as_str();
        if arg == "--all-features" || arg == "--no-default-features" {
            flags.push(arg.to_string());
        } else if (arg == "--features" || arg == "-F") && argv.get(index + 1).is_some_and(|next| !next.is_empty()) {
            features.push(argv[index + 1].clone());
            index += 1;
        } else if let Some(list) = arg.strip_prefix("--features=") {
            features.push(list.to_string());
        } else if (arg == "-p" || arg == "--package") && argv.get(index + 1).is_some_and(|next| !next.is_empty()) {
            packages.push(argv[index + 1].clone());
            index += 1;
        } else if let Some(spec) = arg.strip_prefix("--package=") {
            packages.push(spec.to_string());
        }
        index += 1;
    }
    // `cargo metadata` takes no package selection, so a feature the build named for its one `-p` package is asked of
    // the workspace's default members and refused ("none of the selected packages contains this feature"). Named for
    // that package (`pkg/feature`), the question is the build's own.
    let owner = match packages.as_slice() {
        [one] => Some(one.split('@').next().unwrap_or(one).to_string()),
        _ => None,
    };
    for list in features {
        let named: Vec<String> = list
            .split([',', ' '])
            .filter(|feature| !feature.is_empty())
            .map(|feature| match &owner {
                Some(package) if !feature.contains('/') => format!("{package}/{feature}"),
                _ => feature.to_string(),
            })
            .collect();
        if !named.is_empty() {
            flags.push("--features".to_string());
            flags.push(named.join(","));
        }
    }
    flags
}

/// Whether the stderr says `--locked` refused because the lock file is out of date with the manifests.
fn is_lock_file_refusal(stderr: &str) -> bool {
    stderr.contains("cannot update the lock file") && stderr.contains("--locked")
}

/// Identity of one metadata question: the lock, target and feature flags, and the workspace root (another checkout
/// with the same lock is another question). What else the answer depended on is recorded with it, see `CachedResolution`.
fn metadata_id(request: &PrepareRequest, lock_text: &str, flags: &[String]) -> String {
    serde_json::to_string(&(lock_text, &request.target_triple, flags, request.lock_root.to_string_lossy())).unwrap_or_default()
}

/// One file a metadata answer depended on and its content digest (`ABSENT_INPUT` when it did not exist).
type InputDigest = (PathBuf, String);
const ABSENT_INPUT: &str = "absent";

/// A missing file is a state worth recording (a config created later changes the answer); any other failure
/// (unreadable, a directory, a symlink loop) means the input cannot be enumerated.
fn digest_input(path: &Path) -> Result<String, String> {
    match fs::read(path) {
        Ok(bytes) => Ok(rustright_core::sha256_hex(&bytes)),
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(ABSENT_INPUT.to_string()),
        Err(err) => Err(text_err(path, err)),
    }
}

fn inputs_unchanged(inputs: &[InputDigest]) -> bool {
    inputs.iter().all(|(path, digest)| matches!(digest_input(path), Ok(now) if now == *digest))
}

/// The files `cargo metadata` read to answer: every manifest of a package without a `source` (workspace members and
/// path dependencies, wherever they live), the root and workspace `Cargo.toml`, `.cargo/config*` in the root and its
/// ancestors, and `config` / `config.toml` in the cargo home. `None` when any of it cannot be enumerated or read,
/// so the answer is not cached.
fn metadata_inputs(metadata: &Value, request: &PrepareRequest) -> Option<Vec<InputDigest>> {
    let mut paths = BTreeSet::new();
    for package in metadata.get("packages")?.as_array()? {
        if package.get("source").is_none_or(Value::is_null) {
            paths.insert(PathBuf::from(package.get("manifest_path")?.as_str()?));
        }
    }
    if let Some(root) = metadata.get("workspace_root").and_then(Value::as_str) {
        paths.insert(Path::new(root).join("Cargo.toml"));
    }
    add_root_inputs(&mut paths, request)?;
    paths.into_iter().map(|path| digest_input(&path).ok().map(|digest| (path, digest))).collect()
}

/// The inputs that can be listed without the metadata: the root `Cargo.toml`, `.cargo/config*` in the root and its ancestors, and the
/// cargo home's `config` / `config.toml`. `None` when the cargo home is unknown.
fn add_root_inputs(paths: &mut BTreeSet<PathBuf>, request: &PrepareRequest) -> Option<()> {
    paths.insert(request.lock_root.join("Cargo.toml"));
    for dir in request.lock_root.ancestors() {
        for name in [".cargo/config", ".cargo/config.toml"] {
            paths.insert(dir.join(name));
        }
    }
    let home = cargo_home(request.producer_environment.as_ref().unwrap_or(&request.environment))?;
    for name in ["config", "config.toml"] {
        paths.insert(home.join(name));
    }
    Some(())
}

/// The digests a failed resolution is held under; `None` when any of them cannot be read, so the failure is not held.
fn root_input_digests(request: &PrepareRequest) -> Option<Vec<InputDigest>> {
    let mut paths = BTreeSet::new();
    add_root_inputs(&mut paths, request)?;
    paths.into_iter().map(|path| digest_input(&path).ok().map(|digest| (path, digest))).collect()
}

/// A cached metadata answer and the inputs it depended on; reused only while every input digests the same.
struct CachedResolution {
    resolution: Resolution,
    inputs: Vec<InputDigest>,
    /// The workspace members the metadata listed. GB-118: a selection that names a feature of another package is not covered by the
    /// `--all-features` superset, which turns on member features only.
    members: Vec<String>,
}

fn mtime_ms(metadata: &fs::Metadata) -> u64 {
    metadata.modified().ok().and_then(|time| time.duration_since(UNIX_EPOCH).ok()).and_then(|duration| u64::try_from(duration.as_millis()).ok()).unwrap_or(0)
}

fn sha256_file(path: &Path) -> io::Result<String> {
    Ok(rustright_core::sha256_hex(&fs::read(path)?))
}

/// Recursive listing with `/` separators, sorted. Symlinks are neither followed nor listed.
fn list_files(root: &Path) -> io::Result<Vec<String>> {
    fn walk(dir: &Path, base: &Path, out: &mut Vec<String>) -> io::Result<()> {
        for entry in fs::read_dir(dir)? {
            let entry = entry?;
            let path = entry.path();
            let kind = entry.file_type()?;
            if kind.is_dir() {
                walk(&path, base, out)?;
            } else if kind.is_file() {
                let relative = path.strip_prefix(base).map_err(io::Error::other)?;
                let parts: Vec<String> = relative.components().map(|part| part.as_os_str().to_string_lossy().into_owned()).collect();
                out.push(parts.join("/"));
            }
        }
        Ok(())
    }
    let mut out = Vec::new();
    walk(root, root, &mut out)?;
    out.sort();
    Ok(out)
}

fn remove_tree(path: &Path) -> io::Result<()> {
    match fs::remove_dir_all(path) {
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
        other => other,
    }
}

fn is_entry_name(name: &str) -> bool {
    name.len() == 16 && name.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// Opens a directory (or file) so `set_modified` works on it. Windows needs backup semantics for directories.
pub(crate) fn open_for_mtime(path: &Path) -> io::Result<fs::File> {
    #[cfg(windows)]
    {
        use std::os::windows::fs::OpenOptionsExt;
        const FILE_WRITE_ATTRIBUTES: u32 = 0x0100;
        const FILE_FLAG_BACKUP_SEMANTICS: u32 = 0x0200_0000;
        fs::OpenOptions::new().access_mode(FILE_WRITE_ATTRIBUTES).custom_flags(FILE_FLAG_BACKUP_SEMANTICS).open(path)
    }
    #[cfg(not(windows))]
    {
        fs::File::open(path)
    }
}

fn touch(path: &Path, at_ms: u64) {
    let when = UNIX_EPOCH + Duration::from_millis(at_ms);
    let _ = open_for_mtime(path).and_then(|file| file.set_modified(when));
}

impl NativeOpenSslCache {
    /// `root` is a short directory inside the managed root. `environment` supplies the opt-out switch.
    pub fn new(root: impl Into<PathBuf>, host: Arc<dyn NativeHost>, clock: Arc<dyn Clock>, environment: Env) -> RkResult<Self> {
        let root = root.into();
        if root.as_os_str().is_empty() {
            return Err(RkError::new("native cache root is required"));
        }
        Ok(Self {
            root,
            host,
            clock,
            environment,
            lock_wait_ms: DEFAULT_LOCK_WAIT_MS,
            verified: Mutex::new(HashMap::new()),
            resolutions: Mutex::new(HashMap::new()),
            sqlcipher_pin: sqlcipher_pinned_package(),
            toolchains: Mutex::new(HashMap::new()),
            failed: Mutex::new(HashMap::new()),
            resolution_failures: Mutex::new(HashMap::new()),
            superset_failures: Mutex::new(HashMap::new()),
            in_flight: Mutex::new(HashMap::new()),
        })
    }

    /// Bound how long a caller waits for another live producer (default [`DEFAULT_LOCK_WAIT_MS`]).
    pub fn with_lock_wait_ms(mut self, lock_wait_ms: u64) -> Self {
        self.lock_wait_ms = lock_wait_ms;
        self
    }

    pub fn root(&self) -> &Path {
        &self.root
    }

    pub fn entry_path(&self, key16: &str) -> PathBuf {
        self.root.join(key16)
    }

    /// Whether the cache is enabled: on unless the opt-out variable is exactly `0`.
    pub fn enabled(&self) -> bool {
        let opt_out = self.environment.get(OPENSSL_OPT_OUT_ENV);
        opt_out.map(String::as_str) != Some("0")
    }

    fn now(&self) -> u64 {
        self.clock.now_ms()
    }

    /// Resolve everything the consuming `cargo` needs. Never fails: problems become `skipped`.
    /// Returns `None` when the native cache does not apply (no Cargo.lock, no `openssl-src`, or an unsupported target).
    pub fn prepare(&self, request: &PrepareRequest) -> Option<Prepared> {
        self.prepare_waited(request).0
    }

    /// [`Self::prepare`], and how many milliseconds it spent waiting for another caller's running metadata question (GB-119: the
    /// prefetch of the same job), so the receipt can show what the wait cost.
    pub fn prepare_waited(&self, request: &PrepareRequest) -> (Option<Prepared>, u64) {
        let waited = Cell::new(0u64);
        let prepared = self.prepare_counting(request, &waited);
        (prepared, waited.get())
    }

    /// GB-119: answers the metadata question [`Self::prepare`] would ask, ahead of time, and discards the answer: it lands in the cache
    /// (or, failed, in the held failures) that `prepare` reads. Reads the lock and takes the same paths as `prepare` up to its
    /// `self.resolution(..)` calls, then stops: it never builds OpenSSL, never reads or touches the producer, and swallows every error.
    pub fn warm_resolution(&self, request: &PrepareRequest) {
        if !self.enabled() {
            return;
        }
        let Ok(lock_text) = fs::read_to_string(request.lock_root.join("Cargo.lock")) else {
            return;
        };
        let target = request.target_triple.as_str();
        let waited = Cell::new(0u64);
        match detect_openssl(&lock_text, target) {
            Detection::Skipped("no-openssl-src") => {
                if matches!(detect_sqlcipher_candidate(&lock_text, target), Detection::Needed { .. }) {
                    let _ = self.resolution(request, &lock_text, &waited);
                }
            }
            Detection::Skipped(_) => {}
            Detection::Needed { .. } => {
                if find_overrides(&request.environment, target).is_empty() {
                    let _ = self.resolution(request, &lock_text, &waited);
                }
            }
        }
    }

    fn prepare_counting(&self, request: &PrepareRequest, waited: &Cell<u64>) -> Option<Prepared> {
        if !self.enabled() {
            return Some(Prepared::skipped("opt-out"));
        }
        let lock_text = fs::read_to_string(request.lock_root.join("Cargo.lock")).ok()?;
        let target = request.target_triple.as_str();
        // The pinned crate builds with its default features: the consumer's metadata has no `openssl-src` to read.
        let sqlcipher_selection = || Selection { features: Vec::new(), open_ssl_sys_version: None };
        let (source, cc, trigger, selection) = match detect_openssl(&lock_text, target) {
            Detection::Skipped("unsupported-target") => return None,
            // No `openssl-src` in the lock: only a system-OpenSSL sqlcipher `libsqlite3-sys` can still need OpenSSL.
            Detection::Skipped("no-openssl-src") => match detect_sqlcipher_candidate(&lock_text, target) {
                Detection::Needed { cc, .. } => match self.resolution(request, &lock_text, waited) {
                    Ok(Resolution::SqlcipherSystem) => (self.sqlcipher_pin.clone(), cc, Trigger::SqlcipherSystem, sqlcipher_selection()),
                    Ok(_) => return None,
                    Err(detail) => return Some(Prepared { error: Some(tail(&detail, DETAIL_BYTES)), trigger: Some(Trigger::SqlcipherSystem.as_str()), ..Prepared::skipped("metadata-unavailable") }),
                },
                Detection::Skipped(_) => return None,
            },
            Detection::Skipped(reason) => return Some(Prepared::skipped(reason)),
            Detection::Needed { open_ssl_src, cc } => {
                // A user override skips before any metadata runs, so which trigger would have applied is unknown.
                let overrides = find_overrides(&request.environment, target);
                if !overrides.is_empty() {
                    return Some(Prepared { overrides: Some(overrides), ..Prepared::skipped("user-override") });
                }
                // The lock entry may be dormant (an optional dependency no enabled feature reaches): the resolved
                // metadata decides, so a bundled SQLCipher still reaches the pinned fallback.
                match self.resolution(request, &lock_text, waited) {
                    Ok(Resolution::OpensslSrc(selection)) => (open_ssl_src, cc, Trigger::OpensslSrc, selection),
                    Ok(Resolution::SqlcipherSystem) => (self.sqlcipher_pin.clone(), cc, Trigger::SqlcipherSystem, sqlcipher_selection()),
                    Ok(Resolution::Neither) => return Some(Prepared { error: Some("metadata resolved no openssl-src package".to_string()), ..Prepared::skipped("metadata-unavailable") }),
                    Err(detail) => return Some(Prepared { error: Some(tail(&detail, DETAIL_BYTES)), ..Prepared::skipped("metadata-unavailable") }),
                }
            }
        };
        let overrides = find_overrides(&request.environment, target);
        if !overrides.is_empty() {
            return Some(Prepared { overrides: Some(overrides), trigger: Some(trigger.as_str()), ..Prepared::skipped("user-override") });
        }
        let toolchain = self.toolchain(request.producer_environment.as_ref().unwrap_or(&request.environment));
        let cc_version = cc.as_ref().and_then(|package| package.version.clone());
        let derived = derive_key_for(&source, &selection.features, target, &toolchain, cc_version.as_deref(), trigger);
        let job = Job {
            derived,
            source,
            cc_version,
            selection,
            trigger,
            toolchain,
            target: target.to_string(),
            cargo: request.cargo_path.clone(),
            producer_env: request.producer_environment.clone().unwrap_or_default(),
        };
        if let Some((message, wait)) = held_failure(&mut locked(&self.failed), &job.derived.key16, Instant::now()) {
            return Some(Prepared {
                error: Some(truncate(&format!("not retried for another {} s, this build failed {} s ago: {message}", wait.as_secs(), (FAILED_BUILD_HOLD - wait).as_secs()), 500)),
                trigger: Some(trigger.as_str()),
                key: Some(job.derived.key16.clone()),
                ..Prepared::skipped("producer-failed")
            });
        }
        match self.ensure(&job) {
            Ok(entry) => Some(Prepared {
                status: entry.status,
                key: Some(job.derived.key16.clone()),
                skipped: None,
                overrides: None,
                error: None,
                recovered: entry.recovered,
                trigger: Some(trigger.as_str()),
                build_ms: Some(entry.build_ms),
                verify_ms: entry.verify_ms,
                path: Some(entry.path.clone()),
                environment: injection_environment(target, &entry.path.to_string_lossy()),
            }),
            Err(Failure::Busy(message)) => Some(Prepared { error: Some(message), trigger: Some(trigger.as_str()), ..Prepared::skipped("producer-busy") }),
            Err(Failure::Failed(message)) => {
                locked(&self.failed).insert(job.derived.key16.clone(), (truncate(&message, 300), Instant::now()));
                Some(Prepared { error: Some(truncate(&message, 500)), trigger: Some(trigger.as_str()), ..Prepared::skipped("producer-failed") })
            }
        }
    }

    /// Remove unpinned entries beyond `keep_unpinned`, least recently used first. Pinned keys are never evicted.
    pub fn gc(&self, pinned: &BTreeSet<String>, keep_unpinned: usize) -> RkResult<NativeGc> {
        let names: Vec<String> = match fs::read_dir(&self.root) {
            Ok(entries) => entries.flatten().map(|entry| entry.file_name().to_string_lossy().into_owned()).collect(),
            Err(_) => Vec::new(),
        };
        let mut entries = Vec::new();
        for name in names.into_iter().filter(|name| is_entry_name(name)) {
            let path = self.root.join(&name);
            let metadata = fs::metadata(&path).map_err(|e| rk_io_err(&path, e))?;
            entries.push((name, mtime_ms(&metadata)));
        }
        let mut unpinned: Vec<(String, u64)> = entries.into_iter().filter(|(name, _)| !pinned.contains(name)).collect();
        unpinned.sort_by_key(|(_, mtime)| std::cmp::Reverse(*mtime));
        let mut evicted = Vec::new();
        for (name, _) in unpinned.into_iter().skip(keep_unpinned) {
            let path = self.root.join(&name);
            remove_tree(&path).map_err(|e| rk_io_err(&path, e))?;
            locked(&self.verified).remove(&name);
            evicted.push(name);
        }
        Ok(NativeGc { evicted, pinned: pinned.iter().cloned().collect() })
    }

    fn toolchain(&self, environment: &Env) -> Toolchain {
        let cache_key = environment.get("PATH").or_else(|| environment.get("Path")).cloned().unwrap_or_default();
        if let Some(found) = locked(&self.toolchains).get(&cache_key) {
            return found.clone();
        }
        let probed = self.host.probe_toolchain(environment);
        locked(&self.toolchains).insert(cache_key, probed.clone());
        probed
    }

    /// What `cargo metadata` resolves: enabled `openssl-src` features, else a system-OpenSSL sqlcipher `libsqlite3-sys`,
    /// else neither. Decided from the metadata alone. The error names why the metadata was unusable
    /// (exit code, bounded stderr tail, output size), so a skip is never silent.
    /// GB-118: Cargo features are additive, so the graph with every feature on holds every package and feature any
    /// selection of the same lock, target and root can resolve. When that graph resolves neither `openssl-src` nor a
    /// system SQLCipher, no selection can, and one `cargo metadata` answers every feature set of the workspace (Dell,
    /// 2026-12-03, Pulse Tier 1 t5: each clippy row of a workspace with `libsqlite3-sys` ran its own metadata, 1.2 to
    /// 3.8 s between the permit and the spawn, three of them over the 2 s job gap). Any other answer, or a superset
    /// question that fails, falls through to the build's own selection.
    fn resolution(&self, request: &PrepareRequest, lock_text: &str, waited: &Cell<u64>) -> Result<Resolution, String> {
        let flags = cargo_feature_flags(&request.argv);
        let every = vec!["--all-features".to_string()];
        if flags != every && self.superset_resolves_neither(request, lock_text, &every, &flags, waited) {
            return Ok(Resolution::Neither);
        }
        self.resolve_selection(request, lock_text, &flags, false, waited).map(|(resolution, _)| resolution)
    }

    /// Whether the superset question answers `Neither`. It is asked offline only, so it never waits on the network; a failure is not
    /// asked again until a root input changes, so a workspace whose superset cannot resolve offline pays it once, not per job.
    /// A selection that names a feature of a package outside the workspace members is never answered from the superset.
    fn superset_resolves_neither(&self, request: &PrepareRequest, lock_text: &str, every: &[String], flags: &[String], waited: &Cell<u64>) -> bool {
        let id = metadata_id(request, lock_text, every);
        let held = locked(&self.superset_failures).get(&id).cloned();
        if let Some(inputs) = held {
            if inputs_unchanged(&inputs) {
                return false;
            }
            locked(&self.superset_failures).remove(&id);
        }
        match self.resolve_selection(request, lock_text, every, true, waited) {
            Ok((Resolution::Neither, members)) => features_within_members(flags, &members),
            Ok(_) => false,
            Err(_) => {
                if let Some(inputs) = root_input_digests(request) {
                    locked(&self.superset_failures).insert(id, inputs);
                }
                false
            }
        }
    }

    /// What `cargo metadata` resolves for one feature selection, with the workspace member names, cached by [`metadata_id`].
    /// `offline_only` skips the online retry.
    ///
    /// GB-119: one question runs once at a time. A caller that finds the same [`metadata_id`] running waits for it (the time is added to
    /// `waited`) and then asks again, which reads the answer it left (a cached resolution, re-hashed as always, or the held failure).
    fn resolve_selection(&self, request: &PrepareRequest, lock_text: &str, flags: &[String], offline_only: bool, waited: &Cell<u64>) -> Result<(Resolution, Vec<String>), String> {
        let flags = flags.to_vec();
        let id = metadata_id(request, lock_text, &flags);
        if let Some(answer) = self.cached_selection(&id) {
            return Ok(answer);
        }
        loop {
            let registered = {
                let mut running = locked(&self.in_flight);
                match running.get(&id) {
                    Some(flight) => Err(Arc::clone(flight)),
                    None => {
                        let flight = Arc::new(Flight { done: Mutex::new(false), finished: Condvar::new() });
                        running.insert(id.clone(), Arc::clone(&flight));
                        Ok(flight)
                    }
                }
            };
            match registered {
                Ok(flight) => {
                    let _owner = FlightOwner { cache: self, id: id.clone(), flight };
                    return self.resolve_owned(request, &flags, offline_only, &id);
                }
                Err(running) => {
                    let started = Instant::now();
                    let finished = {
                        let done = locked(&running.done);
                        let (done, _) = running.finished.wait_timeout_while(done, FLIGHT_WAIT_BOUND, |done| !*done).unwrap_or_else(PoisonError::into_inner);
                        *done
                    };
                    waited.set(waited.get().saturating_add(u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX)));
                    if !finished {
                        // The running question is not answering: ask for ourselves, as before.
                        return self.resolve_owned(request, &flags, offline_only, &id);
                    }
                }
            }
        }
    }

    /// The cached answer for `id`, when every input it depended on still digests the same. Re-hashed on every reuse: a changed or missing
    /// input means the answer may no longer hold, and the question is asked again (a prefetch's answer stands only while the lock and
    /// manifests the job builds with are the ones it was computed from).
    fn cached_selection(&self, id: &str) -> Option<(Resolution, Vec<String>)> {
        let (resolution, inputs, members) = locked(&self.resolutions).get(id).map(|found| (found.resolution.clone(), found.inputs.clone(), found.members.clone()))?;
        inputs_unchanged(&inputs).then_some((resolution, members))
    }

    /// The question itself, run by the one caller that owns it: a cache re-check (an answer may have landed since the caller looked), the held
    /// failure, then `cargo metadata`.
    fn resolve_owned(&self, request: &PrepareRequest, flags: &[String], offline_only: bool, id: &str) -> Result<(Resolution, Vec<String>), String> {
        let id = id.to_owned();
        let flags = flags.to_vec();
        if let Some(answer) = self.cached_selection(&id) {
            return Ok(answer);
        }
        if let Some((detail, left)) = held_resolution_failure(&mut locked(&self.resolution_failures), &id, Instant::now(), inputs_unchanged) {
            return Err(format!("not retried for another {} s, the same inputs failed {} s ago: {detail}", left.as_secs(), (METADATA_FAILURE_HOLD - left).as_secs()));
        }
        let (metadata, _) = match self.metadata_json(request, &flags, offline_only) {
            Ok(resolved) => resolved,
            Err(detail) => {
                match root_input_digests(request) {
                    Some(inputs) => {
                        locked(&self.resolution_failures).insert(id, FailedResolution { detail: detail.clone(), at: Instant::now(), inputs });
                    }
                    None => {
                        locked(&self.resolution_failures).remove(&id);
                    }
                }
                return Err(detail);
            }
        };
        locked(&self.resolution_failures).remove(&id);
        let found = match parse_metadata_selection(&metadata) {
            Some(selection) => Resolution::OpensslSrc(selection),
            None if metadata_needs_system_sqlcipher(&metadata) => Resolution::SqlcipherSystem,
            None => Resolution::Neither,
        };
        let members = workspace_member_names(&metadata);
        match metadata_inputs(&metadata, request) {
            Some(inputs) => {
                locked(&self.resolutions).insert(id, CachedResolution { resolution: found.clone(), inputs, members: members.clone() });
            }
            // An input that cannot be enumerated or read: answer this call, remember nothing.
            None => {
                locked(&self.resolutions).remove(&id);
            }
        }
        Ok((found, members))
    }

    /// `cargo metadata` for the request, offline first then online. Returns the parsed JSON and the mode that produced it.
    fn metadata_json(&self, request: &PrepareRequest, flags: &[String], offline_only: bool) -> Result<(Value, &'static str), String> {
        let mut attempts = Vec::new();
        let modes: &[bool] = if offline_only { &[true] } else { &[true, false] };
        for &offline in modes {
            let mut args = vec!["metadata", "--format-version", "1", "--locked", "--filter-platform", request.target_triple.as_str()];
            args.extend(offline.then_some("--offline"));
            args.extend(flags.iter().map(String::as_str));
            let run = RunRequest {
                file: request.cargo_path.clone(),
                args: args.into_iter().map(str::to_string).collect(),
                cwd: Some(request.lock_root.clone()),
                env: request.producer_environment.clone(),
                timeout: METADATA_TIMEOUT,
                output_limit: METADATA_OUTPUT_LIMIT,
            };
            let mode = if offline { "offline" } else { "online" };
            let Some(output) = self.host.run(&run) else {
                attempts.push(format!("{mode}: did not start or exceeded {}s", METADATA_TIMEOUT.as_secs()));
                continue;
            };
            if !output.success {
                let code = output.code.map_or_else(|| "no exit code".to_string(), |code| format!("exit {code}"));
                attempts.push(format!("{mode}: {code}: {}", tail(output.stderr.trim(), ATTEMPT_DETAIL_BYTES)));
                // `--locked` refuses a lock file that would change however the packages are found, so the online run would refuse it too.
                if offline && is_lock_file_refusal(&output.stderr) {
                    break;
                }
                continue;
            }
            match serde_json::from_str::<Value>(&output.stdout) {
                Ok(metadata) => return Ok((metadata, mode)),
                Err(error) => {
                    // A host that caps captured output yields cut-off JSON; the size makes that visible.
                    attempts.push(format!("{mode}: unparseable metadata ({} stdout bytes): {error}", output.stdout.len()));
                }
            }
        }
        Err(attempts.join("; "))
    }

    /// Check an entry against its manifest. Full hashing runs once per fingerprint; stat signatures are checked every time.
    fn verify(&self, key16: &str, expected_key: &str, full: bool) -> Result<Manifest, String> {
        let directory = self.entry_path(key16);
        let manifest_path = directory.join("manifest.json");
        let text = fs::read_to_string(&manifest_path).map_err(|e| text_err(&manifest_path, e))?;
        let manifest: Manifest = serde_json::from_str(&text).map_err(|e| e.to_string())?;
        if manifest.key != expected_key || manifest.recipe_version != OPENSSL_RECIPE_VERSION {
            return Err("manifest key or recipe mismatch".to_string());
        }
        let mut signature = Vec::new();
        for (relative, expected) in &manifest.files {
            let path = directory.join(relative);
            let metadata = fs::metadata(&path).map_err(|e| text_err(&path, e))?;
            signature.push(format!("{relative}:{}:{}", metadata.len(), mtime_ms(&metadata)));
            if metadata.len() != expected.size {
                return Err(format!("size mismatch: {relative}"));
            }
        }
        for lib in REQUIRED_LIBS {
            if !manifest.files.contains_key(lib) {
                return Err(format!("missing {lib}"));
            }
        }
        let header = fs::read_to_string(directory.join("include/openssl/opensslv.h")).unwrap_or_default();
        if !header.contains(manifest.expected_header_version.as_str()) {
            return Err("opensslv.h version mismatch".to_string());
        }
        let fingerprint = signature.join("|");
        let memo_hit = locked(&self.verified).get(key16).map(String::as_str) == Some(fingerprint.as_str());
        if full || !memo_hit {
            for (relative, expected) in &manifest.files {
                let path = directory.join(relative);
                let digest = sha256_file(&path).map_err(|e| text_err(&path, e))?;
                if digest != expected.sha256 {
                    return Err(format!("hash mismatch: {relative}"));
                }
            }
            locked(&self.verified).insert(key16.to_string(), fingerprint);
        }
        Ok(manifest)
    }

    fn quarantine(&self, key16: &str, reason: &str) -> Result<(), String> {
        let quarantine_root = self.root.join("q");
        fs::create_dir_all(&quarantine_root).map_err(|e| text_err(&quarantine_root, e))?;
        let entry = self.entry_path(key16);
        let _ = fs::write(entry.join("QUARANTINED"), reason);
        let target = quarantine_root.join(format!("{key16}-{}", self.now()));
        fs::rename(&entry, &target).map_err(|e| text_err(&entry, e))?;
        locked(&self.verified).remove(key16);
        Ok(())
    }

    fn ensure(&self, job: &Job) -> Result<Entry, Failure> {
        let key16 = job.derived.key16.as_str();
        let path = self.entry_path(key16);
        let started = self.now();
        let mut recovered = None;
        if path.exists() {
            match self.verify(key16, &job.derived.key, false) {
                Ok(_) => {
                    touch(&path, self.now());
                    return Ok(Entry { status: Status::Hit, path, build_ms: 0, verify_ms: Some(self.now().saturating_sub(started)), recovered: None });
                }
                Err(message) => {
                    let reason = format!("quarantined: {message}");
                    self.quarantine(key16, &reason).map_err(Failure::Failed)?;
                    recovered = Some(reason);
                }
            }
        }
        let produced = self.produce(job)?;
        Ok(Entry { recovered, ..produced })
    }

    /// Take the producer lock for `key16`, or report that another producer published the entry first.
    /// Waits at most `lock_wait_ms`; expiry is reported as `Busy` and never revokes the holder.
    fn acquire_producer_lock(&self, key16: &str) -> Result<Option<ProducerLock>, Failure> {
        let directory = self.root.join("l");
        fs::create_dir_all(&directory).map_err(|e| Failure::Failed(text_err(&directory, e)))?;
        let lock_path = directory.join(format!("{key16}.lock"));
        let deadline = self.now().saturating_add(self.lock_wait_ms);
        loop {
            match lock::try_acquire(&lock_path).map_err(|e| Failure::Failed(text_err(&lock_path, e)))? {
                Attempt::Acquired(mut guard) => {
                    guard.write_record(&self.holder_record()).map_err(|e| Failure::Failed(text_err(&lock_path, e)))?;
                    return Ok(Some(guard));
                }
                Attempt::Busy => {
                    if self.entry_path(key16).exists() {
                        return Ok(None);
                    }
                    if self.now() >= deadline {
                        return Err(Failure::Busy(self.describe_holder(&lock_path)));
                    }
                    thread::sleep(LOCK_POLL);
                }
            }
        }
    }

    fn holder_record(&self) -> String {
        let identity = self.host.current_identity();
        json!({"pid": identity.pid, "at": self.now(), "startTimeMs": identity.start_time_ms, "token": fresh_id("lock-")}).to_string()
    }

    fn describe_holder(&self, lock_path: &Path) -> String {
        let holder = lock::read_record(lock_path).and_then(|text| serde_json::from_str::<Value>(&text).ok());
        let pid = holder.as_ref().and_then(|record| record.get("pid")).and_then(Value::as_u64).and_then(|pid| u32::try_from(pid).ok());
        match pid {
            Some(pid) => {
                let start_time_ms = holder.as_ref().and_then(|record| record.get("startTimeMs")).and_then(Value::as_u64);
                let alive = self.host.process_alive(&ProcessIdentity { pid, start_time_ms, native: None });
                format!("producer lock held by pid {pid} (alive {alive})")
            }
            None => "producer lock held (holder record unreadable)".to_string(),
        }
    }

    fn produce(&self, job: &Job) -> Result<Entry, Failure> {
        let key16 = job.derived.key16.as_str();
        let path = self.entry_path(key16);
        let _guard = match self.acquire_producer_lock(key16)? {
            Some(guard) => guard,
            None => {
                // Another producer published the entry while this caller waited.
                let started = self.now();
                return match self.verify(key16, &job.derived.key, false) {
                    Ok(_) => Ok(Entry { status: Status::Hit, path, build_ms: 0, verify_ms: Some(self.now().saturating_sub(started)), recovered: None }),
                    Err(_) => Err(Failure::Failed("entry produced by another producer failed verification".to_string())),
                };
            }
        };
        let started = self.now();
        if path.exists() {
            if self.verify(key16, &job.derived.key, false).is_ok() {
                return Ok(Entry { status: Status::Hit, path, build_ms: 0, verify_ms: Some(self.now().saturating_sub(started)), recovered: None });
            }
            // Under the lock a corrupt entry is moved aside, so the publish rename cannot collide with it.
            self.quarantine(key16, "quarantined: superseded under producer lock").map_err(Failure::Failed)?;
        }
        let work = self.root.join("p").join(short(key16));
        let staging = self.root.join("s").join(format!("{}-{}", short(key16), fresh_id("").chars().take(8).collect::<String>()));
        let outcome = self.build(job, &work, &staging, &path);
        // Cleanup happens while the lock is still held: only the current holder ever removes work files.
        let _ = remove_tree(&staging);
        let _ = remove_tree(&work);
        outcome.map_err(Failure::Failed)?;
        Ok(Entry { status: Status::Miss, path, build_ms: self.now().saturating_sub(started), verify_ms: None, recovered: None })
    }

    fn build(&self, job: &Job, work: &Path, staging: &Path, path: &Path) -> Result<(), String> {
        let key16 = job.derived.key16.as_str();
        remove_tree(work).map_err(|e| text_err(work, e))?;
        let helper = work.join("h");
        for dir in [helper.join("src"), work.join("x"), staging.to_path_buf()] {
            fs::create_dir_all(&dir).map_err(|e| text_err(&dir, e))?;
        }
        let version = job.source.version.clone().ok_or_else(|| "openssl-src lacks a version".to_string())?;
        for (name, text) in render_helper_crate(&version, &job.selection.features, job.cc_version.as_deref()) {
            let file = helper.join(name);
            fs::write(&file, text).map_err(|e| text_err(&file, e))?;
        }
        let mut env: Env = job.producer_env.iter().filter(|(name, _)| !is_stripped_env(name)).map(|(name, value)| (name.clone(), value.clone())).collect();
        let scratch = work.join("x").to_string_lossy().into_owned();
        env.insert("CARGO_TARGET_DIR".to_string(), work.join("t").to_string_lossy().into_owned());
        for name in ["TMP", "TEMP", "TMPDIR"] {
            env.insert(name.to_string(), scratch.clone());
        }
        env.insert("RK_OPENSSL_DEST".to_string(), staging.to_string_lossy().into_owned());
        if job.trigger == Trigger::SqlcipherSystem {
            // A private, fresh cargo home owned by this run (removed with `work`): cargo downloads, checks each archive
            // against the lock and extracts here, so a registry source tree already extracted in the shared home is never read.
            env.retain(|name, _| !name.eq_ignore_ascii_case("CARGO_HOME"));
            env.insert("CARGO_HOME".to_string(), work.join("ch").to_string_lossy().into_owned());
        }
        if job.trigger == Trigger::SqlcipherSystem {
            // The consumer's lock does not constrain this crate, so nothing of it builds or runs until its source is proven the pin.
            self.verify_pinned_source(job, &helper, &env, &version)?;
        }
        self.run_producer(job, &helper, &env)?;

        let mut records = BTreeMap::new();
        for relative in list_files(staging).map_err(|e| text_err(staging, e))? {
            let file = staging.join(&relative);
            let size = fs::metadata(&file).map_err(|e| text_err(&file, e))?.len();
            let sha256 = sha256_file(&file).map_err(|e| text_err(&file, e))?;
            records.insert(relative, FileRecord { size, sha256 });
        }
        for lib in REQUIRED_LIBS {
            if !records.contains_key(lib) {
                return Err(format!("producer output lacks {lib}"));
            }
        }
        let expected = version.split('+').nth(1).unwrap_or(version.as_str());
        let header = fs::read_to_string(staging.join("include/openssl/opensslv.h")).unwrap_or_default();
        if !header.contains(expected) {
            return Err(format!("opensslv.h does not report {expected}"));
        }
        let manifest = ManifestOut {
            schema_version: 1,
            recipe_version: OPENSSL_RECIPE_VERSION,
            key: &job.derived.key,
            key16,
            trigger: Some(job.trigger.as_str()),
            expected_header_version: expected,
            inputs: &job.derived.inputs,
            open_ssl_src: &job.source,
            open_ssl_sys_version: job.selection.open_ssl_sys_version.as_deref(),
            toolchain: &job.toolchain,
            target_triple: &job.target,
            produced_at: iso_from_ms(self.now()),
            files: &records,
        };
        let text = serde_json::to_string_pretty(&manifest).map_err(|e| e.to_string())?;
        let manifest_path = staging.join("manifest.json");
        fs::write(&manifest_path, format!("{text}\n")).map_err(|e| text_err(&manifest_path, e))?;
        fs::rename(staging, path).map_err(|e| text_err(path, e))?;
        self.verify(key16, &job.derived.key, true).map(|_| ())
    }

    /// Prove, before any build script runs, that the helper's `openssl-src` is the broker's pin: resolve only (no code runs),
    /// check the lock's source, version and checksum, fetch from that lock, then hash every cached `.crate` against the pin.
    /// A mismatch refuses the build. The build that follows is `--locked`, so it cannot resolve anything else.
    /// `env` carries the run's private `CARGO_HOME`, so the fetch, the hash and the build never touch the shared home.
    fn verify_pinned_source(&self, job: &Job, helper: &Path, env: &Env, version: &str) -> Result<(), String> {
        let pin = job.source.checksum.as_deref().ok_or_else(|| "the openssl-src pin lacks a checksum".to_string())?;
        self.run_cargo(job, helper, env, &["generate-lockfile"], "helper lock resolution")?;
        let lock_file = helper.join("Cargo.lock");
        let lock_text = fs::read_to_string(&lock_file).map_err(|e| text_err(&lock_file, e))?;
        let resolved: Vec<Package> = parse_cargo_lock_packages(&lock_text).into_iter().filter(|p| p.name.as_deref() == Some("openssl-src")).collect();
        if resolved.len() != 1 || resolved[0].version.as_deref() != Some(version) || resolved[0].checksum.as_deref() != Some(pin) {
            return Err(format!("helper resolved openssl-src {resolved:?}, not the pinned {version} {pin}; refused before any build"));
        }
        if lock_package_source(&lock_text, "openssl-src").as_deref() != Some(CRATES_IO_REGISTRY_SOURCE) {
            return Err("helper resolved openssl-src from a source other than crates.io; refused before any build".to_string());
        }
        self.run_cargo(job, helper, env, &["fetch", "--locked", "--target", job.target.as_str()], "helper source fetch")?;
        let home = cargo_home(env).ok_or_else(|| "cannot locate the cargo home that holds the fetched openssl-src".to_string())?;
        verify_cached_crate(&home, &format!("openssl-src-{version}.crate"), pin)
    }

    /// Run the helper crate's build. Tries `--offline` first, then online.
    fn run_producer(&self, job: &Job, cwd: &Path, env: &Env) -> Result<(), String> {
        let mut args = vec!["build", "--quiet", "--target", job.target.as_str()];
        // Sqlcipher trigger: the lock was proven against the pin, so the build may not resolve anything new.
        args.extend((job.trigger == Trigger::SqlcipherSystem).then_some("--locked"));
        self.run_cargo(job, cwd, env, &args, "OpenSSL producer")
    }

    /// Run a cargo subcommand in the helper crate, `--offline` first and then online. `what` names it in the error.
    fn run_cargo(&self, job: &Job, cwd: &Path, env: &Env, base: &[&str], what: &str) -> Result<(), String> {
        let mut last = (None, String::new());
        for offline in [true, false] {
            let mut args = base.to_vec();
            args.extend(offline.then_some("--offline"));
            let request = RunRequest {
                file: job.cargo.clone(),
                args: args.into_iter().map(str::to_string).collect(),
                cwd: Some(cwd.to_path_buf()),
                env: Some(env.clone()),
                timeout: PRODUCER_TIMEOUT,
                output_limit: DEFAULT_OUTPUT_LIMIT,
            };
            match self.host.run(&request) {
                Some(output) if output.success => return Ok(()),
                Some(output) => last = (output.code, format!("{}{}", output.stdout, output.stderr)),
                None => last = (None, "producer could not start or timed out".to_string()),
            }
        }
        Err(format!("{what} failed ({}): {}", code_text(last.0), tail(&last.1, 800)))
    }
}

fn env_value<'a>(env: &'a Env, name: &str) -> Option<&'a str> {
    env.iter().find(|(key, _)| key.eq_ignore_ascii_case(name)).map(|(_, value)| value.as_str()).filter(|value| !value.is_empty())
}

/// The cargo home the producer's cargo uses: `CARGO_HOME`, else `.cargo` under the user profile.
fn cargo_home(env: &Env) -> Option<PathBuf> {
    env_value(env, "CARGO_HOME").map(PathBuf::from).or_else(|| env_value(env, "USERPROFILE").or_else(|| env_value(env, "HOME")).map(|home| Path::new(home).join(".cargo")))
}

/// Every cached copy of `file_name` under `<home>/registry/cache/*` must hash to `expected`, and at least one must exist:
/// the home is this run's private one, so every copy is a fresh download that cargo extracts from itself; it is checked here
/// against the pin independently of the lock before it is built. No copy (a vendored or replaced source) fails closed.
fn verify_cached_crate(home: &Path, file_name: &str, expected: &str) -> Result<(), String> {
    let cache = home.join("registry").join("cache");
    let mut checked = 0;
    let entries = match fs::read_dir(&cache) {
        Ok(entries) => entries.flatten().collect::<Vec<_>>(),
        Err(err) if err.kind() == io::ErrorKind::NotFound => Vec::new(),
        Err(err) => return Err(text_err(&cache, err)),
    };
    for entry in entries {
        let file = entry.path().join(file_name);
        if !file.is_file() {
            continue;
        }
        let digest = sha256_file(&file).map_err(|e| text_err(&file, e))?;
        if digest != expected {
            return Err(format!("cached {} hashes to {digest}, not the pinned {expected}; refused before any build", file.display()));
        }
        checked += 1;
    }
    if checked == 0 {
        return Err(format!("no cached {file_name} under {}; a vendored or replaced source is not accepted; refused before any build", cache.display()));
    }
    Ok(())
}

/// The names of the workspace members in `cargo metadata` output (`workspace_members` ids matched to `packages`).
fn workspace_member_names(metadata: &Value) -> Vec<String> {
    let ids: BTreeSet<&str> = metadata["workspace_members"].as_array().map(|ids| ids.iter().filter_map(Value::as_str).collect()).unwrap_or_default();
    let mut names: Vec<String> = metadata["packages"]
        .as_array()
        .map(|packages| packages.iter().filter(|p| p["id"].as_str().is_some_and(|id| ids.contains(id))).filter_map(|p| p["name"].as_str().map(str::to_string)).collect())
        .unwrap_or_default();
    names.sort();
    names.dedup();
    names
}

/// GB-118: whether every feature a selection names (the output of [`cargo_feature_flags`]) belongs to a workspace member, so the
/// `--all-features` superset covers it. A plain feature applies to the selected members; `pkg/feat` and `pkg?/feat` need `pkg` to be one.
fn features_within_members(flags: &[String], members: &[String]) -> bool {
    let mut specs = Vec::new();
    let mut words = flags.iter();
    while let Some(word) = words.next() {
        if word == "--features" || word == "-F" {
            specs.extend(words.next().map(String::as_str));
        } else if let Some(value) = word.strip_prefix("--features=") {
            specs.push(value);
        }
    }
    specs
        .iter()
        .flat_map(|value| value.split([',', ' ']))
        .filter(|spec| !spec.is_empty())
        .all(|spec| spec.split_once('/').is_none_or(|(package, _)| members.iter().any(|member| member == package.trim_end_matches('?'))))
}

#[cfg(test)]
mod producer_env_tests {
    use super::is_stripped_env_on;

    #[test]
    fn windows_producer_drops_make_variables_nmake_rejects() {
        for name in ["MAKEFLAGS", "MFLAGS", "CARGO_MAKEFLAGS", "MAKELEVEL", "makeflags"] {
            assert!(is_stripped_env_on(name, true), "{name} must not reach nmake");
            assert!(!is_stripped_env_on(name, false), "{name} stays for GNU make off Windows");
        }
        for name in ["RUSTC_WRAPPER", "SCCACHE_DIR", "CARGO_TARGET_DIR", "RUSTRIGHT_PARENT_TARGET"] {
            assert!(is_stripped_env_on(name, true) && is_stripped_env_on(name, false), "{name} is stripped on every host");
        }
        assert!(!is_stripped_env_on("PATH", true));
    }
}

#[cfg(test)]
mod failed_build_hold_tests {
    use super::*;

    #[test]
    fn a_failed_build_is_held_for_the_hold_and_tried_again_after_it() {
        let start = Instant::now();
        let mut failed = HashMap::from([("k".to_string(), ("link failed".to_string(), start))]);
        let (message, left) = held_failure(&mut failed, "k", start + Duration::from_secs(60)).expect("held one minute after the failure");
        assert_eq!((message.as_str(), left), ("link failed", FAILED_BUILD_HOLD - Duration::from_secs(60)));
        assert!(held_failure(&mut failed, "other", start).is_none(), "another key was never held");
        assert!(held_failure(&mut failed, "k", start + FAILED_BUILD_HOLD).is_none(), "the hold has passed: the build is tried again");
        assert!(failed.is_empty(), "the entry is dropped, so the next failure starts a new hold");
    }
}

#[cfg(test)]
mod feature_flag_tests {
    use super::cargo_feature_flags;

    fn flags(argv: &[&str]) -> Vec<String> {
        cargo_feature_flags(&argv.iter().map(|a| (*a).to_string()).collect::<Vec<_>>())
    }

    // 2026-12-02 Pulse sidecar build: `cargo build -p pulse-hub --bin x --features device-link` asked `cargo metadata
    // --features device-link` of the default members, which refused it offline and online (two metadata runs per job).
    #[test]
    fn features_of_a_single_package_build_are_named_for_that_package() {
        assert_eq!(flags(&["build", "-p", "pulse-hub", "--bin", "x", "--features", "device-link"]), ["--features", "pulse-hub/device-link"]);
        assert_eq!(flags(&["build", "--package=pulse-hub@0.2.0", "-F", "a,b"]), ["--features", "pulse-hub/a,pulse-hub/b"]);
        assert_eq!(flags(&["build", "-p", "app", "--features=dep/x,y"]), ["--features", "dep/x,app/y"]);
    }

    #[test]
    fn features_without_one_package_and_feature_switches_are_passed_as_given() {
        assert_eq!(flags(&["build", "--features", "a"]), ["--features", "a"]);
        assert_eq!(flags(&["build", "-p", "a", "-p", "b", "--features", "x"]), ["--features", "x"]);
        assert_eq!(flags(&["build", "-p", "a", "--all-features", "--no-default-features"]), ["--all-features", "--no-default-features"]);
        assert!(flags(&["build", "-p", "a"]).is_empty());
    }
}

#[cfg(test)]
mod metadata_failure_hold_tests {
    use super::*;

    fn failure(at: Instant) -> FailedResolution {
        FailedResolution { detail: "offline: exit 101: cannot update the lock file".to_string(), at, inputs: vec![(PathBuf::from("Cargo.toml"), "d1".to_string())] }
    }

    #[test]
    fn a_failed_resolution_is_held_while_its_inputs_stand_and_resolved_again_after_the_hold() {
        let start = Instant::now();
        let mut failures = HashMap::from([("id".to_string(), failure(start))]);
        let (detail, left) = held_resolution_failure(&mut failures, "id", start + Duration::from_secs(5), |_| true).expect("held five seconds after the failure");
        assert_eq!((detail.as_str(), left), ("offline: exit 101: cannot update the lock file", METADATA_FAILURE_HOLD - Duration::from_secs(5)));
        assert!(held_resolution_failure(&mut failures, "other", start, |_| true).is_none(), "another resolution was never held");
        assert!(held_resolution_failure(&mut failures, "id", start + METADATA_FAILURE_HOLD, |_| true).is_none(), "the hold has passed");
        assert!(failures.is_empty(), "the entry is dropped, so the next failure starts a new hold");
    }

    #[test]
    fn a_changed_input_ends_the_hold_at_once() {
        let start = Instant::now();
        let mut failures = HashMap::from([("id".to_string(), failure(start))]);
        assert!(held_resolution_failure(&mut failures, "id", start + Duration::from_secs(1), |_| false).is_none(), "the root manifest changed: resolve again");
        assert!(failures.is_empty());
    }

    #[test]
    fn only_the_locked_refusal_skips_the_online_run() {
        assert!(is_lock_file_refusal("error: cannot update the lock file C:\\w\\Cargo.lock because --locked was passed to prevent this"));
        assert!(!is_lock_file_refusal("error: failed to download `x`: network unreachable (offline)"));
        assert!(!is_lock_file_refusal("error: cannot update the lock file"));
    }
}
