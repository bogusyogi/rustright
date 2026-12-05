//! Input-closure snapshot and re-digest.
//!
//! A pre-spawn snapshot digests the git-listed closure plus authenticated extra
//! digests. A completion re-digest that differs yields `inputs-mutated`; such a
//! receipt can never be promoted to evidence. This compares two points
//! in time, so an A -> B -> A change inside the window is not detected.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::Read;
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use rustright_core::RkError;
use sha2::{Digest, Sha256};

use crate::error::{PolicyError, PolicyResult, RK_INPUTS_MUTATED, RK_INPUTS_UNVERIFIED, RK_INPUT_PATH_INVALID};
use crate::paths::{is_absolute, normalize};

pub const INPUTS_MUTATED: &str = "inputs-mutated";
pub const INPUTS_VERIFIED: &str = "verified";
pub const INPUTS_UNVERIFIED: &str = "unverified";
const MAX_GIT_OUTPUT: usize = 64 * 1024 * 1024;
const REASON_LIMIT: usize = 500;

/// Validate and normalise one closure path.
pub fn normalize_closure_path(path: &str) -> PolicyResult<String> {
    if path.is_empty() || path.contains('\0') || is_absolute(path) {
        return Err(PolicyError::coded(RK_INPUT_PATH_INVALID, format!("closure path is invalid: {}", serde_json::to_string(path).unwrap_or_default())));
    }
    let clean = normalize(path).replace('\\', "/");
    if clean == ".." || clean.starts_with("../") || clean == ".git" || clean.starts_with(".git/") {
        return Err(PolicyError::coded(RK_INPUT_PATH_INVALID, format!("closure path is outside the input closure: {path}")));
    }
    Ok(clean)
}

/// Error channel for injected git calls; the message is what the verdict records.
pub type RkResultString = Result<String, RkError>;

/// Tracked plus untracked-but-not-ignored files, sorted.
/// `exec` runs `git -C root ls-files ...` and returns stdout; injectable for tests.
pub fn git_listed_closure(root: &str, exec: impl Fn(&str, &[&str]) -> RkResultString) -> PolicyResult<Vec<String>> {
    let stdout = exec("git", &["-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard"]).map_err(|e| PolicyError::plain(e.message))?;
    let mut paths = stdout.split('\0').filter(|p| !p.is_empty()).map(normalize_closure_path).collect::<PolicyResult<Vec<_>>>()?;
    paths.sort();
    Ok(paths)
}

/// Cancellation and a wall-clock deadline for closure work. Hashing and listing check it between
/// files and between read chunks, so an abandoned or overdue snapshot stops instead of running on.
#[derive(Debug, Clone)]
pub struct Control {
    cancel: Arc<AtomicBool>,
    deadline: Option<Instant>,
}

impl Control {
    /// No cancellation source and no deadline.
    pub fn none() -> Self {
        Self { cancel: Arc::new(AtomicBool::new(false)), deadline: None }
    }

    /// Stops once `limit` has elapsed.
    pub fn bounded(limit: Duration) -> Self {
        Self { cancel: Arc::new(AtomicBool::new(false)), deadline: Some(Instant::now() + limit) }
    }

    /// Also stops when `cancel` is set.
    pub fn with_cancel(mut self, cancel: Arc<AtomicBool>) -> Self {
        self.cancel = cancel;
        self
    }

    pub fn cancel_flag(&self) -> Arc<AtomicBool> {
        self.cancel.clone()
    }

    fn check(&self) -> PolicyResult<()> {
        if self.cancel.load(Ordering::Relaxed) {
            return Err(PolicyError::plain("cancelled"));
        }
        if self.deadline.is_some_and(|deadline| Instant::now() >= deadline) {
            return Err(PolicyError::plain("deadline exceeded"));
        }
        Ok(())
    }
}

/// Hard bounds for a closure the broker has to discover by walking the filesystem. Beyond either the
/// closure is recorded `unverified: too-large` instead of walking (and hashing) without end.
#[derive(Debug, Clone, Copy)]
pub struct Limits {
    pub max_files: usize,
    pub max_bytes: u64,
}

impl Default for Limits {
    fn default() -> Self {
        Self { max_files: 100_000, max_bytes: 4 * 1024 * 1024 * 1024 }
    }
}

/// Files hashed at once.
pub const HASH_PARALLELISM: usize = 8;
/// Wall-clock bound on a `git ls-files` listing.
pub const GIT_TIMEOUT: Duration = Duration::from_secs(120);
/// Directory names the filesystem fallback never enters: build output, dependencies and VCS data.
const SKIPPED_DIRECTORIES: [&str; 3] = [".git", "target", "node_modules"];

/// One cheap `.gitignore` rule: a literal name, or a literal suffix (`*.log`). Negations, character
/// classes and every other glob are not interpreted; a rule that is not understood is dropped, which
/// only ever widens the closure.
struct IgnoreRule {
    pattern: String,
    anchored: bool,
    dir_only: bool,
    suffix: bool,
}

fn parse_gitignore(text: &str) -> Vec<IgnoreRule> {
    text.lines()
        .filter_map(|line| {
            let line = line.trim();
            if line.is_empty() || line.starts_with('#') || line.starts_with('!') {
                return None;
            }
            let dir_only = line.ends_with('/');
            let mut pattern = line.trim_end_matches('/');
            let mut anchored = false;
            if let Some(rest) = pattern.strip_prefix('/') {
                anchored = true;
                pattern = rest;
            }
            if pattern.contains('/') {
                anchored = true;
            }
            let glob = |text: &str| text.contains(['*', '?', '[', '\\']);
            let suffix = pattern.starts_with('*') && !glob(&pattern[1..]);
            if pattern.is_empty() || (glob(pattern) && !suffix) || (suffix && anchored) {
                return None;
            }
            Some(IgnoreRule { pattern: if suffix { pattern[1..].to_owned() } else { pattern.to_owned() }, anchored, dir_only, suffix })
        })
        .collect()
}

fn is_ignored(rules: &[IgnoreRule], relative: &str, is_dir: bool) -> bool {
    let name = relative.rsplit('/').next().unwrap_or(relative);
    rules.iter().any(|rule| {
        if rule.dir_only && !is_dir {
            return false;
        }
        match (rule.suffix, rule.anchored) {
            (true, _) => name.ends_with(&rule.pattern),
            (false, true) => relative == rule.pattern,
            (false, false) => name == rule.pattern,
        }
    })
}

fn too_large(what: &str) -> PolicyError {
    PolicyError::plain(format!("too-large: {what}"))
}

/// A materialized snapshot or export carries no `.git`. Its closure is the directory
/// content itself: every file under `root` except `.git`, `target`, `node_modules` and anything a
/// top-level `.gitignore` names, symlinked directories not followed.
/// The walk has a hard file-count and byte budget: beyond it the
/// closure is `too-large` (recorded unverified) rather than a walk of the whole disk.
pub fn filesystem_listed_closure(root: &str) -> PolicyResult<Vec<String>> {
    filesystem_listed_closure_bounded(root, &Limits::default(), &Control::none())
}

/// See [`filesystem_listed_closure`].
pub fn filesystem_listed_closure_bounded(root: &str, limits: &Limits, control: &Control) -> PolicyResult<Vec<String>> {
    let base = Path::new(root);
    let rules = fs::read_to_string(base.join(".gitignore")).map(|text| parse_gitignore(&text)).unwrap_or_default();
    let mut raw: Vec<String> = Vec::new();
    let mut bytes: u64 = 0;
    let mut seen: usize = 0;
    let mut pending = vec![base.to_path_buf()];
    while let Some(dir) = pending.pop() {
        let entries = fs::read_dir(&dir).map_err(|e| PolicyError::plain(format!("cannot list workspace {root}: {e}")))?;
        for entry in entries {
            let entry = entry.map_err(|e| PolicyError::plain(format!("cannot list workspace {root}: {e}")))?;
            seen += 1;
            if seen % 256 == 0 {
                control.check()?;
            }
            let kind = entry.file_type().map_err(|e| PolicyError::plain(format!("cannot list workspace {root}: {e}")))?;
            let path = entry.path();
            let Ok(relative) = path.strip_prefix(base) else { continue };
            let relative = relative.to_string_lossy().replace('\\', "/");
            if kind.is_dir() {
                let name = entry.file_name();
                if SKIPPED_DIRECTORIES.iter().any(|skipped| name == *skipped) || is_ignored(&rules, &relative, true) {
                    continue;
                }
                pending.push(path);
            } else {
                if is_ignored(&rules, &relative, false) {
                    continue;
                }
                if raw.len() >= limits.max_files {
                    return Err(too_large(&format!("more than {} files", limits.max_files)));
                }
                bytes = bytes.saturating_add(entry.metadata().map(|m| m.len()).unwrap_or(0));
                if bytes > limits.max_bytes {
                    return Err(too_large(&format!("more than {} bytes", limits.max_bytes)));
                }
                raw.push(relative);
            }
        }
    }
    control.check()?;
    let mut paths = raw.iter().map(|p| normalize_closure_path(p)).collect::<PolicyResult<Vec<_>>>()?;
    paths.sort();
    Ok(paths)
}

/// Git-visible closure when `root` is a git checkout, otherwise the filesystem closure.
/// A workspace without `.git` never shells out to git.
pub fn workspace_listed_closure(root: &str, exec: impl Fn(&str, &[&str]) -> RkResultString) -> PolicyResult<Vec<String>> {
    workspace_listed_closure_with(root, exec, &Limits::default(), &Control::none())
}

/// See [`workspace_listed_closure`]; `limits` and `control` bound the filesystem fallback.
pub fn workspace_listed_closure_with(root: &str, exec: impl Fn(&str, &[&str]) -> RkResultString, limits: &Limits, control: &Control) -> PolicyResult<Vec<String>> {
    control.check()?;
    if Path::new(root).join(".git").exists() {
        git_listed_closure(root, exec)
    } else {
        filesystem_listed_closure_bounded(root, limits, control)
    }
}

/// Production `git` runner: a 64 MiB output cap and a [`GIT_TIMEOUT`] wall clock.
pub fn system_git_exec(command: &str, args: &[&str]) -> RkResultString {
    git_exec_with_timeout(command, args, GIT_TIMEOUT)
}

/// Runs `command` and returns stdout. The child is killed when `timeout` elapses, so a wedged git
/// (a stale lock, a dead network mount) cannot hold a job in PREPARING.
pub fn git_exec_with_timeout(command: &str, args: &[&str], timeout: Duration) -> RkResultString {
    let mut git = Command::new(command);
    git.args(args).stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::null());
    rustright_core::spawn::windowless(&mut git);
    let mut child = git.spawn().map_err(|e| RkError::new(e.to_string()))?;
    let stdout = child.stdout.take();
    let reader = std::thread::spawn(move || {
        let mut buffer = Vec::new();
        if let Some(stdout) = stdout {
            let _ = stdout.take(MAX_GIT_OUTPUT as u64 + 1).read_to_end(&mut buffer);
        }
        buffer
    });
    let deadline = Instant::now() + timeout;
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break status,
            Ok(None) if Instant::now() >= deadline => {
                let _ = child.kill();
                let _ = child.wait();
                // The reader ends when every holder of the pipe is gone; a grandchild may still hold it, so it is not awaited.
                drop(reader);
                return Err(RkError::new(format!("{command} timed out after {}s", timeout.as_secs_f32())));
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(10)),
            Err(error) => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(RkError::new(error.to_string()));
            }
        }
    };
    let stdout = reader.join().unwrap_or_default();
    if !status.success() {
        return Err(RkError::new(format!("{command} exited with {status}")));
    }
    if stdout.len() > MAX_GIT_OUTPUT {
        return Err(RkError::new("stdout maxBuffer length exceeded"));
    }
    String::from_utf8(stdout).map_err(|e| RkError::new(e.to_string()))
}

/// Content digest, link-target digest, `MISSING`, or `special:<mode>`.
fn hash_entry(root: &Path, relative: &str, control: &Control) -> PolicyResult<(String, bool)> {
    hash_entry_io(root, relative, control).map_err(|error| match error {
        HashStop::Control(error) => error,
        HashStop::Io(error) => PolicyError::plain(error.to_string()),
    })
}

enum HashStop {
    Io(std::io::Error),
    Control(PolicyError),
}

impl From<std::io::Error> for HashStop {
    fn from(error: std::io::Error) -> Self {
        Self::Io(error)
    }
}

/// The entry's digest, and whether it came from the digest cache (no read).
fn hash_entry_io(root: &Path, relative: &str, control: &Control) -> Result<(String, bool), HashStop> {
    let absolute = root.join(relative);
    let info = match fs::symlink_metadata(&absolute) {
        Ok(info) => info,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(("MISSING".into(), false)),
        Err(error) => return Err(error.into()),
    };
    if info.file_type().is_symlink() {
        let target = fs::read_link(&absolute)?;
        return Ok((format!("link:{}", rustright_core::sha256_hex(target.as_os_str().to_string_lossy().as_bytes())), false));
    }
    if !info.is_file() {
        return Ok((format!("special:{}", special_mode(&info)), false));
    }
    let key = digest_cache::key(&absolute, &info);
    if let Some(digest) = key.as_ref().and_then(|key| digest_cache::lookup(&absolute, key)) {
        return Ok((digest, true));
    }
    // Taken before the read: a write that lands while the file is being read leaves a ctime at or after this,
    // and the entry is then never trusted (git's "racily clean" rule).
    let read_started = std::time::SystemTime::now();
    let mut hasher = Sha256::new();
    let mut file = fs::File::open(&absolute)?;
    let mut buffer = vec![0u8; 1024 * 1024];
    loop {
        control.check().map_err(HashStop::Control)?;
        let read = file.read(&mut buffer)?;
        if read == 0 {
            break;
        }
        hasher.update(&buffer[..read]);
    }
    let digest = hex::encode(hasher.finalize());
    if let Some(key) = key {
        digest_cache::store(absolute, key, read_started, &digest);
    }
    Ok((digest, false))
}

/// Digests of unchanged files, reused across snapshots in this process (#108): the input closure of a large
/// checkout was read and hashed in full twice per job (112 MiB for RightKit; 92 s on a busy USB volume).
///
/// A cached digest is used only when the file's size, mtime, ctime, inode and device all equal those seen when it
/// was hashed, and when both its mtime and ctime are at least [`RACY_MARGIN`] older than the moment that read
/// began. ctime cannot be set by a user tool, so any content write moves it, including one that restores the
/// mtime. Anything else (a stat error, a missing field, a racy entry) hashes the file as before, so the closure stays fail-closed.
///
/// Windows has no cache: every file is hashed. NTFS's `ChangeTime` can be set by any process that may write the file's attributes,
/// so it proves nothing against a build script that forges it, and the write confinement that would stop such a script is not enforced
/// on Windows (`d2d9e82b`; audit F04, 2026-11-03). A key returns again when that confinement does (ADR 0004).
mod digest_cache {
    use std::collections::HashMap;
    use std::fs::Metadata;
    use std::path::{Path, PathBuf};
    use std::sync::{Mutex, OnceLock};
    use std::time::{Duration, SystemTime, UNIX_EPOCH};

    /// Timestamps within this of the read are treated as possibly written during it.
    const RACY_MARGIN: Duration = Duration::from_secs(2);
    /// Entries kept before the cache starts over (a bound on memory, not on correctness).
    const MAX_ENTRIES: usize = 500_000;

    // Built only on Unix: off Unix `key` is always `None` (see above), so the type is named but never made.
    #[cfg_attr(not(unix), allow(dead_code))]
    #[derive(Clone, PartialEq, Eq)]
    pub(super) struct Key {
        len: u64,
        mtime_ns: i128,
        ctime_ns: i128,
        ino: u64,
        dev: u64,
    }

    struct Entry {
        key: Key,
        read_started_ns: i128,
        digest: String,
    }

    fn cache() -> &'static Mutex<HashMap<PathBuf, Entry>> {
        static CACHE: OnceLock<Mutex<HashMap<PathBuf, Entry>>> = OnceLock::new();
        CACHE.get_or_init(|| Mutex::new(HashMap::new()))
    }

    #[cfg(unix)]
    fn key_of(info: &Metadata) -> Option<Key> {
        use std::os::unix::fs::MetadataExt;
        let ns = |secs: i64, nanos: i64| i128::from(secs) * 1_000_000_000 + i128::from(nanos);
        Some(Key { len: info.len(), mtime_ns: ns(info.mtime(), info.mtime_nsec()), ctime_ns: ns(info.ctime(), info.ctime_nsec()), ino: info.ino(), dev: info.dev() })
    }

    #[cfg(unix)]
    pub(super) fn key(_path: &Path, info: &Metadata) -> Option<Key> {
        key_of(info)
    }

    #[cfg(not(unix))]
    pub(super) fn key(_path: &Path, _info: &Metadata) -> Option<Key> {
        None
    }

    fn ns_of(time: SystemTime) -> i128 {
        match time.duration_since(UNIX_EPOCH) {
            Ok(after) => after.as_nanos() as i128,
            Err(before) => -(before.duration().as_nanos() as i128),
        }
    }

    pub(super) fn lookup(path: &Path, key: &Key) -> Option<String> {
        let cache = cache().lock().unwrap_or_else(|p| p.into_inner());
        let entry = cache.get(path)?;
        let settled = entry.read_started_ns - RACY_MARGIN.as_nanos() as i128;
        (entry.key == *key && key.mtime_ns < settled && key.ctime_ns < settled).then(|| entry.digest.clone())
    }

    pub(super) fn store(path: PathBuf, key: Key, read_started: SystemTime, digest: &str) {
        let mut cache = cache().lock().unwrap_or_else(|p| p.into_inner());
        if cache.len() >= MAX_ENTRIES {
            cache.clear();
        }
        cache.insert(path, Entry { key, read_started_ns: ns_of(read_started), digest: digest.to_owned() });
    }
}

#[cfg(unix)]
fn special_mode(info: &fs::Metadata) -> u32 {
    use std::os::unix::fs::MetadataExt;
    info.mode()
}

#[cfg(not(unix))]
fn special_mode(_info: &fs::Metadata) -> u32 {
    0
}

/// Where one snapshot's time went: listing the closure, then digesting it (`hashed` files read, `cached` reused).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DigestStats {
    pub list_ms: u64,
    pub digest_ms: u64,
    pub hashed: usize,
    pub cached: usize,
}

/// A digested closure. `files` and `extras` are sorted maps so the digest is order-independent.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Digested {
    pub digest: String,
    pub files: BTreeMap<String, String>,
    pub extras: BTreeMap<String, String>,
    pub count: usize,
    /// Timings and cache use of the snapshot that produced it (not part of the digest).
    pub stats: DigestStats,
}

/// Digest an input closure.
pub fn digest_input_closure(root: &str, paths: &[String], extra_digests: &BTreeMap<String, String>) -> PolicyResult<Digested> {
    digest_input_closure_with(root, paths, extra_digests, &Control::none())
}

/// [`digest_input_closure`] with [`HASH_PARALLELISM`] files hashed at once, stopping when `control` says so.
pub fn digest_input_closure_with(root: &str, paths: &[String], extra_digests: &BTreeMap<String, String>, control: &Control) -> PolicyResult<Digested> {
    let sorted: BTreeSet<String> = paths.iter().map(|p| normalize_closure_path(p)).collect::<PolicyResult<_>>()?;
    let ordered: Vec<&String> = sorted.iter().collect();
    let next = AtomicUsize::new(0);
    let failed = AtomicBool::new(false);
    let cached = AtomicUsize::new(0);
    let started = Instant::now();
    let hashed: Mutex<Vec<(usize, String)>> = Mutex::new(Vec::with_capacity(ordered.len()));
    let failure: Mutex<Option<PolicyError>> = Mutex::new(None);
    let base = Path::new(root);
    std::thread::scope(|scope| {
        for _ in 0..HASH_PARALLELISM.min(ordered.len()).max(1) {
            scope.spawn(|| loop {
                if failed.load(Ordering::Relaxed) {
                    break;
                }
                let index = next.fetch_add(1, Ordering::Relaxed);
                let Some(path) = ordered.get(index) else { break };
                match hash_entry(base, path, control) {
                    Ok((entry, from_cache)) => {
                        if from_cache {
                            cached.fetch_add(1, Ordering::Relaxed);
                        }
                        hashed.lock().unwrap_or_else(|p| p.into_inner()).push((index, entry));
                    }
                    Err(error) => {
                        failed.store(true, Ordering::Relaxed);
                        failure.lock().unwrap_or_else(|p| p.into_inner()).get_or_insert(error);
                        break;
                    }
                }
            });
        }
    });
    if let Some(error) = failure.into_inner().unwrap_or_else(|p| p.into_inner()) {
        return Err(error);
    }
    let mut files = BTreeMap::new();
    for (index, entry) in hashed.into_inner().unwrap_or_else(|p| p.into_inner()) {
        files.insert(ordered[index].clone(), entry);
    }
    let extras: BTreeMap<String, String> = extra_digests.clone();
    #[derive(serde::Serialize)]
    struct Canonical<'a> {
        files: &'a BTreeMap<String, String>,
        extras: &'a BTreeMap<String, String>,
    }
    let canonical = serde_json::to_string(&Canonical { files: &files, extras: &extras }).unwrap_or_default();
    let cached = cached.into_inner();
    let stats = DigestStats { list_ms: 0, digest_ms: started.elapsed().as_millis() as u64, hashed: sorted.len() - cached, cached };
    Ok(Digested { digest: rustright_core::sha256_hex(canonical.as_bytes()), count: sorted.len(), files, extras, stats })
}

/// Differences between two input snapshots.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SnapshotDiff {
    pub ok: bool,
    pub changed: Vec<String>,
    pub added: Vec<String>,
    pub removed: Vec<String>,
    pub extras_changed: Vec<String>,
}

/// Exact differences, so the receipt names what moved.
pub fn diff_input_snapshots(before: &Digested, after: &Digested) -> SnapshotDiff {
    let mut changed = Vec::new();
    let mut removed = Vec::new();
    for (path, hash) in &before.files {
        match after.files.get(path) {
            None => removed.push(path.clone()),
            Some(current) if current != hash => changed.push(path.clone()),
            Some(_) => {}
        }
    }
    let added: Vec<String> = after.files.keys().filter(|path| !before.files.contains_key(*path)).cloned().collect();
    let keys: BTreeSet<&String> = before.extras.keys().chain(after.extras.keys()).collect();
    let extras_changed: Vec<String> = keys.into_iter().filter(|key| before.extras.get(*key) != after.extras.get(*key)).cloned().collect();
    changed.sort();
    removed.sort();
    SnapshotDiff { ok: changed.is_empty() && added.is_empty() && removed.is_empty() && extras_changed.is_empty(), changed, added, removed, extras_changed }
}

/// Pre-spawn snapshot or an unverified descriptor.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Snapshot {
    Verified { root: String, digested: Digested },
    Unverified { root: String, reason: String },
}

/// Completion verdict attached to a receipt.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct InputClosureVerdict {
    pub status: &'static str,
    pub reason: Option<String>,
    pub pre_digest: Option<String>,
    pub post_digest: Option<String>,
    pub changed: Vec<String>,
    pub added: Vec<String>,
    pub removed: Vec<String>,
    pub extras_changed: Vec<String>,
    /// Where the pre-spawn snapshot's and the completion re-digest's time went (#108).
    pub pre_stats: Option<DigestStats>,
    pub post_stats: Option<DigestStats>,
}

impl InputClosureVerdict {
    pub fn unverified(reason: impl Into<String>) -> Self {
        Self {
            status: INPUTS_UNVERIFIED,
            reason: Some(reason.into()),
            pre_digest: None,
            post_digest: None,
            changed: vec![],
            added: vec![],
            removed: vec![],
            extras_changed: vec![],
            pre_stats: None,
            post_stats: None,
        }
    }
}

fn truncate_reason(message: &str) -> String {
    message.chars().take(REASON_LIMIT).collect()
}

/// Guard for an input closure. `list` and `extras` are injected collaborators; `list` receives the
/// [`Control`] so a listing that walks the filesystem stops with the job.
pub struct InputClosureGuard<L, E> {
    list: L,
    extras: E,
}

impl<L, E> InputClosureGuard<L, E>
where
    L: Fn(&str, &Control) -> PolicyResult<Vec<String>>,
    E: Fn(&str) -> PolicyResult<BTreeMap<String, String>>,
{
    pub fn new(list: L, extras: E) -> Self {
        Self { list, extras }
    }

    /// Never errors; an unreadable closure becomes `Unverified`.
    pub fn snapshot(&self, root: &str) -> Snapshot {
        self.snapshot_with(root, &Control::none())
    }

    /// [`Self::snapshot`] that stops when `control` does; the stop is recorded as `Unverified`.
    pub fn snapshot_with(&self, root: &str, control: &Control) -> Snapshot {
        let result = (|| -> PolicyResult<Digested> {
            let listing = Instant::now();
            let paths = (self.list)(root, control)?;
            let extras = (self.extras)(root)?;
            let list_ms = listing.elapsed().as_millis() as u64;
            let mut digested = digest_input_closure_with(root, &paths, &extras, control)?;
            digested.stats.list_ms = list_ms;
            Ok(digested)
        })();
        match result {
            Ok(digested) => Snapshot::Verified { root: root.to_string(), digested },
            Err(error) => Snapshot::Unverified { root: root.to_string(), reason: truncate_reason(&error.message) },
        }
    }

    /// `inputs-mutated` whenever the closure moved by completion.
    pub fn verify(&self, snapshot: Option<&Snapshot>) -> InputClosureVerdict {
        self.verify_with(snapshot, &Control::none())
    }

    /// [`Self::verify`] that stops when `control` does; a stop is `Unverified`, never `Verified`.
    pub fn verify_with(&self, snapshot: Option<&Snapshot>, control: &Control) -> InputClosureVerdict {
        let Some(Snapshot::Verified { root, digested: before }) = snapshot else {
            let reason = match snapshot {
                Some(Snapshot::Unverified { reason, .. }) => reason.clone(),
                _ => "no pre-spawn snapshot".into(),
            };
            return InputClosureVerdict::unverified(reason);
        };
        let after = match self.snapshot_with(root, control) {
            Snapshot::Verified { digested, .. } => digested,
            Snapshot::Unverified { reason, .. } => return InputClosureVerdict::unverified(reason),
        };
        let diff = diff_input_snapshots(before, &after);
        InputClosureVerdict {
            status: if diff.ok { INPUTS_VERIFIED } else { INPUTS_MUTATED },
            reason: None,
            pre_digest: Some(before.digest.clone()),
            post_digest: Some(after.digest.clone()),
            changed: diff.changed,
            added: diff.added,
            removed: diff.removed,
            extras_changed: diff.extras_changed,
            pre_stats: Some(before.stats.clone()),
            post_stats: Some(after.stats.clone()),
        }
    }
}

/// A missing verdict is recorded as unverified and never masquerades as verified.
pub fn record_input_closure(verdict: Option<InputClosureVerdict>) -> InputClosureVerdict {
    verdict.unwrap_or_else(|| InputClosureVerdict::unverified("no verdict"))
}

/// Only a verified closure may become evidence.
pub fn assert_promotable_receipt(receipt_id: &str, verdict: Option<&InputClosureVerdict>) -> PolicyResult<()> {
    match verdict.map(|v| v.status) {
        Some(INPUTS_VERIFIED) => Ok(()),
        Some(INPUTS_MUTATED) => Err(PolicyError::coded(RK_INPUTS_MUTATED, format!("receipt {receipt_id} is inputs-mutated and cannot be promoted to evidence"))),
        other => Err(PolicyError::coded(RK_INPUTS_UNVERIFIED, format!("receipt {receipt_id} has no verified input closure ({})", other.unwrap_or("absent")))),
    }
}
