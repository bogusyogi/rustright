//! Managed storage: retention, run lifecycle, volume Trash and storage report, plus
//! the ownership and Xcode storage functions that the `storage` CLI calls.
//!
//! Safety model (architecture §6): canonical containment, symlink refusal on every
//! ancestor, revalidation of owner metadata immediately before mutation, rename to
//! same-volume Trash, and never claiming renamed bytes as freed.
//!
//! Structural notes:
//! - Owner metadata is kept as `serde_json::Value` (so loose checks apply as written),
//!   and serialized keys are sorted rather than insertion-ordered.
//! - Process liveness and the current uid are supplied through [`Ctx`]. This crate
//!   has no `libc`; the CLI provides a `kill(pid, 0)` probe and `getuid`.
//! - `managedStorageRoot` is not computed here; the root is a parameter. It lives in
//!   `rustright-config`.

pub mod ownership;
pub mod report;
pub mod run;
pub mod trash;
pub mod unowned;
pub mod xcode;

use rustright_core::{RkError, RkResult};
use serde::Serialize;
use serde_json::Value;
use std::fs;
use std::io::{self, ErrorKind, Write};
use std::path::{Component, Path, PathBuf};

pub const RUN_KEEP: usize = 5;
pub const ARTIFACT_KEEP: usize = 3;
pub const DEVICE_KEEP: usize = 2;
pub const RUN_MIN_AGE_MS: f64 = 86_400_000.0;
pub const RUN_CAP_BYTES: u64 = 20_000_000_000;
pub const DEVICE_RECENT_MS: f64 = 30.0 * 86_400_000.0;
pub const OWNERSHIP_THRESHOLD_BYTES: u64 = 5_000_000_000;
const MAX_SAFE_INTEGER: f64 = 9_007_199_254_740_991.0;

/// Injected environment: time, process liveness, current uid and the canonical
/// system temp directory.
pub struct Ctx<'a> {
    pub now: f64,
    /// `pidAlive` without the guard: the caller answers for pids >= 1 only.
    pub alive: &'a dyn Fn(u64) -> bool,
    /// The current uid. `None` skips uid checks, as on Windows.
    pub uid: Option<u32>,
    pub temp_dir: PathBuf,
    /// When set, owner liveness compares process start times (see [`owner_pid_alive`]) instead of
    /// trusting a bare PID. Windows recycles PIDs aggressively, so its CLI always supplies this.
    /// `None` keeps the bare-PID rule (`alive` alone).
    pub owner_probe: Option<&'a dyn Fn(u64) -> OwnerProbe>,
}

/// What a platform probe saw at an owner PID.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OwnerProbe {
    /// No process holds the PID.
    Absent,
    /// A process holds the PID. `start_ms` is its creation time (Unix ms) when readable.
    Present { start_ms: Option<u64> },
}

/// Slack between a process starting and its owner record being stamped, and between clocks.
pub const OWNER_START_SLACK_MS: f64 = 5_000.0;

/// Whether the process at an owner PID is still the owner. Pure decision, no OS calls.
///
/// A PID that is absent is dead. A PID whose creation time is later than the record
/// (`recorded_at_ms`, plus slack) belongs to a process that started after the record was
/// written, so the PID was recycled and the owner is dead. Anything unprovable (no creation
/// time, no record time) counts as alive: wrongly retaining data is safe, wrongly freeing is not.
pub fn owner_pid_alive(probe: OwnerProbe, recorded_at_ms: Option<f64>) -> bool {
    match probe {
        OwnerProbe::Absent => false,
        OwnerProbe::Present { start_ms: None } => true,
        OwnerProbe::Present { start_ms: Some(start) } => match recorded_at_ms.filter(|at| at.is_finite() && *at > 0.0) {
            Some(recorded) => (start as f64) <= recorded + OWNER_START_SLACK_MS,
            None => true,
        },
    }
}

impl Ctx<'_> {
    /// Liveness of `pid` as an owner whose record was written at `recorded_at_ms`.
    pub(crate) fn owner_pid_live(&self, pid: u64, recorded_at_ms: Option<f64>) -> bool {
        if pid < 1 {
            return false;
        }
        match self.owner_probe {
            Some(probe) => owner_pid_alive(probe(pid), recorded_at_ms),
            None => (self.alive)(pid),
        }
    }
}

pub(crate) fn err(message: impl Into<String>) -> RkError {
    RkError::new(message)
}

pub(crate) fn io_at(path: &Path, e: io::Error) -> RkError {
    RkError::new(format!("{}: {e}", path.display()))
}

fn is_not_found(e: &io::Error) -> bool {
    e.kind() == ErrorKind::NotFound
}

/// Safe key: `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,199}$`, and not `..`.
pub fn safe_key(value: &str) -> RkResult<&str> {
    let bytes = value.as_bytes();
    let ok = !bytes.is_empty() && bytes.len() <= 200 && bytes[0].is_ascii_alphanumeric() && bytes.iter().all(|c| c.is_ascii_alphanumeric() || matches!(c, b'.' | b'_' | b'-')) && value != "..";
    if ok {
        Ok(value)
    } else {
        Err(err("unsafe storage identifier"))
    }
}

/// Lexical absolute form: relative paths join the cwd, `.` and
/// `..` are folded. Does not touch the filesystem.
pub fn resolve(path: &Path) -> RkResult<PathBuf> {
    let joined = if path.is_absolute() { path.to_path_buf() } else { std::env::current_dir().map_err(|e| io_at(path, e))?.join(path) };
    let mut out = PathBuf::new();
    for component in joined.components() {
        match component {
            Component::ParentDir => {
                out.pop();
            }
            Component::CurDir => {}
            other => out.push(other.as_os_str()),
        }
    }
    Ok(out)
}

/// Containment check: lexical containment; equal paths count as inside.
pub fn inside(path: &Path, root: &Path) -> bool {
    match (resolve(path), resolve(root)) {
        (Ok(p), Ok(r)) => p.starts_with(r),
        _ => false,
    }
}

/// Trusted system aliases, darwin only.
fn trusted_alias(path: &Path) -> Option<&'static str> {
    if !cfg!(target_os = "macos") {
        return None;
    }
    match path.to_str()? {
        "/tmp" => Some("/private/tmp"),
        "/var" => Some("/private/var"),
        "/etc" => Some("/private/etc"),
        _ => None,
    }
}

static MANAGED_ROOT_ALIAS: std::sync::OnceLock<(PathBuf, PathBuf)> = std::sync::OnceLock::new();

/// Trusts the configured managed root itself as a symlink (an operator alias such as
/// `/Volumes/D/.rightkit-managed -> /Volumes/E/.rightkit-managed`) when it resolves to `real`. Only that exact
/// path is trusted; links below it, and in every other ancestor, are still refused. Only the first call counts.
pub fn trust_managed_root_alias(alias: PathBuf, real: PathBuf) {
    let _ = MANAGED_ROOT_ALIAS.set((alias, real));
}

fn managed_root_alias_ok(path: &Path) -> bool {
    MANAGED_ROOT_ALIAS.get().is_some_and(|(alias, real)| alias == path && fs::canonicalize(path).ok().as_deref() == Some(real.as_path()))
}

/// No-symlink check: every existing ancestor, including the path itself,
/// must not be a symlink unless it is a trusted system alias whose canonical
/// target matches exactly, or the configured managed root's own alias.
pub fn no_symlink_path(path: &Path) -> RkResult<PathBuf> {
    let absolute = resolve(path)?;
    let mut cursor = absolute.clone();
    loop {
        match fs::symlink_metadata(&cursor) {
            Ok(meta) if meta.file_type().is_symlink() && managed_root_alias_ok(&cursor) => {}
            Ok(meta) if meta.file_type().is_symlink() => {
                let refused = || err(format!("symlink storage path refused: {}", cursor.display()));
                let target = trusted_alias(&cursor).ok_or_else(refused)?;
                let canonical = fs::canonicalize(&cursor).ok();
                if canonical.as_deref() != Some(Path::new(target)) {
                    return Err(refused());
                }
            }
            Ok(_) => {}
            Err(e) if is_not_found(&e) => {}
            Err(e) => return Err(io_at(&cursor, e)),
        }
        match cursor.parent() {
            Some(parent) if parent != cursor => cursor = parent.to_path_buf(),
            _ => break,
        }
    }
    Ok(absolute)
}

/// Directory read with ENOENT mapped to an empty list.
pub(crate) fn entries(path: &Path) -> RkResult<Vec<fs::DirEntry>> {
    match fs::read_dir(path) {
        // Name-sorted so report ordering is deterministic.
        Ok(iter) => {
            let mut entries = iter.collect::<io::Result<Vec<_>>>().map_err(|e| io_at(path, e))?;
            entries.sort_by_key(fs::DirEntry::file_name);
            Ok(entries)
        }
        Err(e) if is_not_found(&e) => Ok(Vec::new()),
        Err(e) => Err(io_at(path, e)),
    }
}

/// JSON read: read and parse; any failure is an error.
pub(crate) fn read_value(path: &Path) -> RkResult<Value> {
    let text = fs::read_to_string(path).map_err(|e| io_at(path, e))?;
    serde_json::from_str(&text).map_err(|e| err(format!("invalid JSON at {}: {e}", path.display())))
}

#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct MeasuredRow {
    pub path: PathBuf,
    pub bytes: u64,
    #[serde(rename = "type")]
    pub kind: &'static str,
}

fn measure_io(path: &Path, rows: &mut Option<Vec<MeasuredRow>>) -> io::Result<u64> {
    let meta = fs::symlink_metadata(path)?;
    if meta.file_type().is_symlink() {
        return Ok(0);
    }
    if !meta.is_dir() {
        if let Some(rows) = rows.as_mut() {
            rows.push(MeasuredRow { path: path.to_path_buf(), bytes: meta.len(), kind: "file" });
        }
        return Ok(meta.len());
    }
    let mut bytes = 0u64;
    for entry in fs::read_dir(path)? {
        let child = entry?.path();
        match measure_io(&child, rows) {
            Ok(child_bytes) => bytes += child_bytes,
            Err(e) if is_not_found(&e) => {}
            Err(e) => return Err(e),
        }
    }
    if let Some(rows) = rows.as_mut() {
        rows.push(MeasuredRow { path: path.to_path_buf(), bytes, kind: "directory" });
    }
    Ok(bytes)
}

/// Tree measurement. Symlinks count as 0 and are never followed. A missing
/// top-level path is an error; vanished children count as 0.
pub fn measure_tree(path: &Path, rows: &mut Option<Vec<MeasuredRow>>) -> RkResult<u64> {
    measure_io(path, rows).map_err(|e| io_at(path, e))
}

/// Storage lock: a `.retention-lock` directory with an owner file.
/// A second holder fails with "storage retention busy".
pub fn with_storage_lock<T>(ctx: &Ctx, parent: &Path, body: impl FnOnce() -> RkResult<T>) -> RkResult<T> {
    let parent = no_symlink_path(parent)?;
    fs::create_dir_all(&parent).map_err(|e| io_at(&parent, e))?;
    let lock = parent.join(".retention-lock");
    match fs::create_dir(&lock) {
        Ok(()) => {}
        Err(e) if e.kind() == ErrorKind::AlreadyExists => {
            return Err(err(format!("storage retention busy: {}", lock.display())));
        }
        Err(e) => return Err(io_at(&lock, e)),
    }
    let result = (|| {
        let owner = serde_json::json!({ "pid": std::process::id(), "createdAt": ctx.now });
        let mut file = fs::OpenOptions::new().write(true).create_new(true).open(lock.join("owner.json")).map_err(|e| io_at(&lock, e))?;
        file.write_all(owner.to_string().as_bytes()).map_err(|e| io_at(&lock, e))?;
        body()
    })();
    match fs::remove_dir_all(&lock) {
        Ok(()) => result,
        Err(e) if is_not_found(&e) => result,
        Err(e) => result.and(Err(io_at(&lock, e))),
    }
}

/// `Number.isSafeInteger` on a JSON value.
fn safe_int(value: Option<&Value>) -> Option<f64> {
    let n = value?.as_f64()?;
    (n.fract() == 0.0 && n.abs() <= MAX_SAFE_INTEGER).then_some(n)
}

fn num(value: Option<&Value>) -> Option<f64> {
    value?.as_f64().filter(|n| n.is_finite())
}

/// Owner metadata validity.
pub fn valid_meta(meta: &Value, kind: Kind, app: &str, key: &str) -> bool {
    let key_field = match kind {
        Kind::Runs => "runId",
        Kind::Artifacts => "version",
    };
    meta.get("schemaVersion").and_then(Value::as_f64) == Some(1.0)
        && meta.get("app").and_then(Value::as_str) == Some(app)
        && meta.get(key_field).and_then(Value::as_str) == Some(key)
        && num(meta.get("createdAt")).is_some_and(|t| t > 0.0)
        && safe_int(meta.get("ownerPid")).is_some_and(|pid| pid >= 0.0)
        && num(meta.get("leaseUntil")).is_some_and(|lease| lease >= 0.0)
}

/// Owner liveness: a live pid (pids below 1 are never alive) or an unexpired lease.
pub fn owner_alive(ctx: &Ctx, meta: &Value) -> bool {
    let recorded_at = num(meta.get("createdAt"));
    let pid_live = safe_int(meta.get("ownerPid")).is_some_and(|pid| pid >= 1.0 && ctx.owner_pid_live(pid as u64, recorded_at));
    pid_live || num(meta.get("leaseUntil")).is_some_and(|lease| lease > ctx.now)
}

/// Pid liveness for an owner pid read from a JSON value (legacy owner files).
pub(crate) fn pid_alive(ctx: &Ctx, pid: u64, recorded_at_ms: Option<f64>) -> bool {
    ctx.owner_pid_live(pid, recorded_at_ms)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Kind {
    Runs,
    Artifacts,
}

impl Kind {
    pub fn dir(self) -> &'static str {
        match self {
            Kind::Runs => "runs",
            Kind::Artifacts => "artifacts",
        }
    }

    pub fn owner_file(self) -> &'static str {
        match self {
            Kind::Runs => ".rightkit-run.json",
            Kind::Artifacts => ".rightkit-artifact.json",
        }
    }
}

/// Retention knobs. `None` means the default for the kind.
#[derive(Debug, Clone, Default)]
pub struct Policy {
    pub keep: Option<usize>,
    pub min_age_ms: Option<f64>,
    pub cap_bytes: Option<u64>,
}

#[derive(Debug, Clone, Serialize)]
pub struct RemoveRow {
    pub path: PathBuf,
    pub bytes: u64,
    pub reason: &'static str,
    pub meta: Value,
}

#[derive(Debug, Clone, Serialize)]
pub struct RetainRow {
    pub path: PathBuf,
    pub bytes: u64,
    pub reason: &'static str,
}

#[derive(Debug, Clone, Serialize)]
pub struct SkipRow {
    pub path: PathBuf,
    pub bytes: u64,
    pub reason: &'static str,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct RetentionPlan {
    pub kind: Kind,
    pub app: String,
    pub root: PathBuf,
    pub remove: Vec<RemoveRow>,
    pub retain: Vec<RetainRow>,
    pub skipped: Vec<SkipRow>,
    pub remaining_bytes: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub publication_state: Option<&'static str>,
    pub over_cap_bytes: u64,
}

struct Known {
    path: PathBuf,
    bytes: u64,
    meta: Value,
}

fn name_of(path: &Path) -> String {
    path.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default()
}

/// Retention plan. Pure with respect to mutation: it only reads.
pub fn retention_plan(ctx: &Ctx, managed_root: &Path, app: &str, kind: Kind, policy: &Policy) -> RkResult<RetentionPlan> {
    safe_key(app)?;
    let root = no_symlink_path(&managed_root.join(kind.dir()).join(app))?;
    let published = match kind {
        Kind::Runs => None,
        Kind::Artifacts => read_published(&root),
    };

    let mut known: Vec<Known> = Vec::new();
    let mut skipped: Vec<SkipRow> = Vec::new();
    let mut unknown_bytes = 0u64;
    for entry in entries(&root)? {
        let name = name_of(&entry.path());
        let is_dir = entry.file_type().map(|t| t.is_dir()).unwrap_or(false);
        if !is_dir || name.starts_with('.') {
            continue;
        }
        let path = root.join(&name);
        let meta = match safe_key(&name) {
            Ok(_) => read_value(&path.join(kind.owner_file())).ok(),
            Err(_) => None,
        };
        let Some(meta) = meta else {
            let bytes = measure_tree(&path, &mut None)?;
            unknown_bytes += bytes;
            skipped.push(SkipRow { path, bytes, reason: "unknown-or-malformed-owner" });
            continue;
        };
        if !valid_meta(&meta, kind, app, &name) {
            let bytes = measure_tree(&path, &mut None)?;
            unknown_bytes += bytes;
            skipped.push(SkipRow { path, bytes, reason: "invalid-owner-metadata" });
            continue;
        }
        let bytes = measure_tree(&path, &mut None)?;
        known.push(Known { path, bytes, meta });
    }

    let date = |meta: &Value| match kind {
        Kind::Artifacts => num(meta.get("completedAt")).or_else(|| num(meta.get("createdAt"))).unwrap_or(0.0),
        Kind::Runs => num(meta.get("createdAt")).unwrap_or(0.0),
    };
    known.sort_by(|a, b| date(&b.meta).partial_cmp(&date(&a.meta)).unwrap_or(std::cmp::Ordering::Equal).then_with(|| b.path.cmp(&a.path)));

    let keep = policy.keep.unwrap_or(match kind {
        Kind::Runs => RUN_KEEP,
        Kind::Artifacts => ARTIFACT_KEEP,
    });
    let min_age_ms = policy.min_age_ms.unwrap_or(RUN_MIN_AGE_MS);
    let cap_bytes = policy.cap_bytes.unwrap_or(RUN_CAP_BYTES);
    if !min_age_ms.is_finite() || min_age_ms < 0.0 || cap_bytes < 1 {
        return Err(err("invalid retention policy"));
    }

    let mut remaining = unknown_bytes + known.iter().map(|row| row.bytes).sum::<u64>();

    // Artifact index counts completed artifacts newest-first; incomplete ones never
    // consume a newest slot.
    let mut artifact_index = 0usize;
    let indexed: Vec<(usize, &Known)> = known
        .iter()
        .enumerate()
        .map(|(position, row)| {
            let index = match kind {
                Kind::Runs => position,
                Kind::Artifacts if num(row.meta.get("completedAt")).is_some() => {
                    let index = artifact_index;
                    artifact_index += 1;
                    index
                }
                Kind::Artifacts => usize::MAX,
            };
            (index, row)
        })
        .collect();

    let mut remove = Vec::new();
    let mut retain = Vec::new();
    for (index, row) in indexed.into_iter().rev() {
        let version = row.meta.get("version").and_then(Value::as_str).unwrap_or("");
        let reason = if owner_alive(ctx, &row.meta) {
            Some("live-owner-or-lease")
        } else if kind == Kind::Artifacts && num(row.meta.get("completedAt")).is_none() {
            Some("incomplete-artifact")
        } else if kind == Kind::Artifacts && published.is_none() {
            Some("publication-state-unknown")
        } else if kind == Kind::Artifacts && published.as_ref().is_some_and(|v| v.iter().any(|p| p == version)) {
            Some("published")
        } else if kind == Kind::Runs && ctx.now - date(&row.meta) < min_age_ms {
            Some("younger-than-minimum")
        } else if index < keep && (kind == Kind::Artifacts || remaining <= cap_bytes) {
            Some("newest")
        } else {
            None
        };
        match reason {
            Some(reason) => retain.push(RetainRow { path: row.path.clone(), bytes: row.bytes, reason }),
            None => {
                remaining -= row.bytes;
                let reason = if index >= keep { "retention-count" } else { "app-byte-budget" };
                remove.push(RemoveRow { path: row.path.clone(), bytes: row.bytes, reason, meta: row.meta.clone() });
            }
        }
    }

    Ok(RetentionPlan {
        kind,
        app: app.to_string(),
        root,
        remove,
        retain,
        skipped,
        remaining_bytes: remaining,
        publication_state: match kind {
            Kind::Artifacts => Some(if published.is_none() { "unknown" } else { "known" }),
            Kind::Runs => None,
        },
        over_cap_bytes: match kind {
            Kind::Runs => remaining.saturating_sub(cap_bytes),
            Kind::Artifacts => 0,
        },
    })
}

/// `published.json` versions, or `None` when missing or malformed (unknown).
fn read_published(root: &Path) -> Option<Vec<String>> {
    let value = read_value(&root.join("published.json")).ok()?;
    let versions = value.get("versions")?.as_array()?;
    versions.iter().map(|v| v.as_str().map(str::to_string)).collect()
}

#[derive(Debug, Clone, Serialize)]
pub struct PruneOutcome {
    #[serde(flatten)]
    pub plan: RetentionPlan,
    pub applied: Vec<PathBuf>,
}

/// Managed prune. Dry run returns the plan; apply re-reads each owner
/// marker under the retention lock and refuses if it changed or is now live.
pub fn prune_managed(ctx: &Ctx, managed_root: &Path, app: &str, kind: Kind, policy: &Policy, apply: bool) -> RkResult<PruneOutcome> {
    if !apply {
        let plan = retention_plan(ctx, managed_root, app, kind, policy)?;
        return Ok(PruneOutcome { plan, applied: Vec::new() });
    }
    let parent = managed_root.join(kind.dir()).join(safe_key(app)?);
    with_storage_lock(ctx, &parent, || {
        let plan = retention_plan(ctx, managed_root, app, kind, policy)?;
        let mut applied = Vec::new();
        for row in &plan.remove {
            no_symlink_path(&row.path)?;
            let marker = row.path.join(kind.owner_file());
            let meta = read_value(&marker)?;
            if meta != row.meta || owner_alive(ctx, &meta) {
                return Err(err(format!("retention owner changed: {}", row.path.display())));
            }
            if kind == Kind::Runs {
                run::remove_qa_app_root(ctx, &row.path, &meta)?;
            }
            let tomb = parent.join(format!(".pruning-{}", unique_suffix()));
            fs::rename(&row.path, &tomb).map_err(|e| io_at(&row.path, e))?;
            fs::remove_dir_all(&tomb).map_err(|e| io_at(&tomb, e))?;
            applied.push(row.path.clone());
        }
        Ok(PruneOutcome { plan, applied })
    })
}

/// Collision-resistant suffix for temp and Trash names. Pid, counter and nanos
/// avoid a crate dependency; the names are only used inside directories this
/// module already owns.
pub(crate) fn unique_suffix() -> String {
    use std::sync::atomic::{AtomicU64, Ordering};
    static COUNTER: AtomicU64 = AtomicU64::new(0);
    let nanos = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_nanos()).unwrap_or(0);
    format!("{}-{}-{nanos}", std::process::id(), COUNTER.fetch_add(1, Ordering::Relaxed))
}
