//! Thin build-state store: per-workspace generation, writer/resident lifecycle,
//! recovery, consumer and unreaped-writer pins, GC and adoption. A workspace's build folder never changes
//! (BROKER-CONTRACT §3): nothing here rotates a generation, and disk-budget eviction removes stale units inside
//! the one target (`evict.rs`). Synchronous; the broker calls it
//! through `spawn_blocking`.

mod adoption;
mod evict;
mod fsops;
mod gc;
mod journal;
mod keep_score;
mod lifecycle;
mod model;
mod pins;
mod recover;
mod retention_plan;
mod time;
mod trim;
mod trim_sys;

pub mod native;
pub mod quiet;
pub mod storage;

pub use evict::{Declined, EvictOptions, Evicted, EvictedUnit};
pub use gc::{Deleted, GcOptions, GcReport, IdleCandidate, SkipCounts, TrashFailure, TrashPurge, Unenforceable};
pub use journal::{FinishingOwner, Idempotency, JournalListing, JournalRecord, PriorityOverride, TestRunCapMark, JOURNAL_DIR, JOURNAL_SCHEMA_VERSION};
pub use keep_score::{Keep, KeepRank, KeepScore, FALLBACK_REBUILD_SAVED_MS, MIN_SCORED_BYTES, PROTECT_PERCENT};
pub use lifecycle::Receipt;
pub use model::{Active, Adoption, LastGoodBuild, Leaf, MissingRoot, Pin, State, TrimStatus, RECENT_BUILDS_KEPT};
pub use pins::PinKind;
pub use recover::{RecoverFailure, RecoverMode, RecoverReport, Recovered};
pub use retention_plan::{retention_report, ProtectedTarget, RetentionCandidate, RetentionReport};
pub use trim::{HeldExclusion, TrimOptions, TrimRecovery, TrimReport, TrimWorkspace, TRIM_STARVED_STREAK};

use fsops::{read_json, write_json};
use model::{Identity, IDENTITY_FILE, STATE_FILE};
use rustright_core::{Clock, ProcessIdentity, RkError, RkResult};
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::atomic::AtomicU64;
use std::sync::{Arc, Mutex};

pub const DEFAULT_LEAF: &str = "target";

/// Short leaf for new generations on Windows. `cl.exe` has no long-path support, so every character of
/// the target path counts against the 259 usable `MAX_PATH` characters (vendored OpenSSL objects reach 261 with `target`).
pub const SHORT_LEAF: &str = "t";

/// Leaf new generations receive: [`SHORT_LEAF`] on Windows, [`DEFAULT_LEAF`] elsewhere. Existing
/// generations keep the leaf persisted in `state.json`.
pub const fn platform_default_leaf(windows: bool) -> &'static str {
    if windows {
        SHORT_LEAF
    } else {
        DEFAULT_LEAF
    }
}

/// Subdirectory of the temporary root handed to jobs as TMPDIR/TMP/TEMP.
pub const JOB_TEMP_DIR: &str = "jobs";

/// The checkout that contains `canonical`: the nearest strict ancestor holding a `.git` entry (a directory, or the
/// file of a worktree or submodule). `None` when `canonical` is itself a checkout root or lies in no checkout.
pub fn checkout_root(canonical: &Path) -> Option<PathBuf> {
    if canonical.join(".git").symlink_metadata().is_ok() {
        return None;
    }
    canonical.ancestors().skip(1).find(|dir| dir.join(".git").symlink_metadata().is_ok()).map(Path::to_path_buf)
}

/// The main checkout's counterpart of `canonical` when `canonical` lies in a linked git worktree (a `.git`
/// file whose git directory has a `commondir`): the same relative path under the main worktree, if that
/// directory exists there. `None` for a main checkout, a submodule, a plain directory or a missing
/// counterpart, which then keep their own workspace.
pub fn worktree_family_root(canonical: &Path) -> Option<PathBuf> {
    for directory in canonical.ancestors() {
        let marker = directory.join(".git");
        let Ok(metadata) = std::fs::symlink_metadata(&marker) else { continue };
        if !metadata.is_file() {
            return None;
        }
        let text = std::fs::read_to_string(&marker).ok()?;
        let pointer = text.lines().find_map(|line| line.strip_prefix("gitdir:")).map(str::trim).filter(|p| !p.is_empty())?;
        let git_dir = directory.join(pointer);
        let common = std::fs::read_to_string(git_dir.join("commondir")).ok()?;
        let common_dir = rustright_core::canonicalize(git_dir.join(common.trim())).ok()?;
        if common_dir.file_name()? != ".git" {
            return None;
        }
        let main_top = common_dir.parent()?;
        let counterpart = main_top.join(canonical.strip_prefix(directory).ok()?);
        return rustright_core::canonicalize(&counterpart).ok().filter(|path| path.is_dir() && path != canonical);
    }
    None
}

/// Separates a checkout root from a concurrent-root slot number in a slot root (`slot_root`). NUL cannot occur
/// in a path on any platform, so a slot root never names a real directory and never collides with one.
const SLOT_MARKER: &str = "\u{0}slot";

/// The root naming slot `slot` of `root`'s workspace. Slot 0 is the root itself (today's workspace, its warm
/// target). Slot k > 0 is a workspace of its own (own key, generations, target, active root), so concurrent roots
/// of one checkout each build in their own target while GC, recovery and rotation treat every slot as a workspace.
pub fn slot_root(root: &Path, slot: u32) -> PathBuf {
    if slot == 0 {
        return root.to_path_buf();
    }
    let mut named = root.as_os_str().to_os_string();
    named.push(format!("{SLOT_MARKER}{slot}"));
    PathBuf::from(named)
}

/// Splits a slot root back into its checkout root and slot number (0 for a plain root).
pub fn split_slot(root: &Path) -> (PathBuf, u32) {
    let text = root.to_string_lossy();
    if let Some((base, slot)) = text.rsplit_once(SLOT_MARKER) {
        if let Ok(slot) = slot.parse::<u32>() {
            if slot > 0 {
                return (PathBuf::from(base), slot);
            }
        }
    }
    (root.to_path_buf(), 0)
}

/// Workspace key: first 12 hex chars of SHA-256 over the canonical root.
pub fn workspace_key(canonical_root: &str) -> String {
    rustright_core::sha256_hex(canonical_root.as_bytes())[..12].to_string()
}

/// Generation name: zero-padded three digits.
pub fn generation_name(generation: u32) -> String {
    format!("{generation:03}")
}

/// Layout of one generation directory.
#[derive(Debug, Clone, PartialEq)]
pub struct Layout {
    pub generation: u32,
    pub root: PathBuf,
    pub target: PathBuf,
    pub leaf: String,
    pub leaf_reason: String,
    pub orphan_leaf: Option<PathBuf>,
    pub temp: PathBuf,
}

/// An opened workspace: identity, paths and the persisted state at open time.
#[derive(Debug, Clone)]
pub struct Workspace {
    pub key: String,
    pub canonical_root: String,
    pub directory: PathBuf,
    pub state_path: PathBuf,
    pub state: State,
    pub layout: Layout,
    /// Milliseconds spent on adoption discovery while resolving this workspace (0 when a recorded decision
    /// was reused); receipts carry it as `discoveryMs`.
    pub discovery_ms: u64,
    /// Adoption was undecided and skipped (`workspace_cached`); the root runs on its own key until a
    /// `workspace` call outside any permit decides it.
    pub adoption_pending: bool,
}

pub struct ThinState {
    base: PathBuf,
    control_root: Option<PathBuf>,
    /// `<control root>/<build leaf>`, resolved once when the state opens.
    control_base: Option<PathBuf>,
    /// Configured temporary root. `None` keeps `<data root parent>/tmp`.
    temp_root: Option<PathBuf>,
    clock: Arc<dyn Clock>,
    locks: Mutex<HashMap<String, Arc<Mutex<()>>>>,
    /// Highest admission sequence number issued for the request journal (see `journal.rs`).
    journal_seq: AtomicU64,
    /// Serialises journal file changes (read-modify-write of one record, listing with quarantine).
    journal_lock: Mutex<()>,
    /// Interface item 22: job ids an old broker is still finishing (a handover). Restart recovery leaves their active writer records alone: the
    /// process they name is live and belongs to that broker, so recovery neither reaps it nor clears the workspace's active root.
    finishing_exempt: Mutex<std::collections::HashSet<String>>,
    /// Workspace generations whose unverified toolchain the trim already reported (`trim_unverified_note`).
    trim_unverified: Mutex<std::collections::HashSet<(String, u32)>>,
    /// Consecutive trim passes per workspace generation that left a session with another process and moved nothing
    /// (`trim_locked_note`). In memory: a restart starts the count over.
    trim_locked: Mutex<HashMap<(String, u32), u32>>,
    /// Leaf given to generations created from now on; never applied to a generation that already has one.
    default_leaf: &'static str,
}

#[derive(Debug, Clone)]
pub struct Paths {
    pub base: PathBuf,
    /// Per-job TMPDIR/TMP/TEMP. With a configured short temp root this sits on the data volume
    /// (`<data root>/tmp/jobs`), so builds and tests cannot fill the system disk; with none it is
    /// `<temporary>/jobs`. Kept short enough for Unix socket paths a test binds beneath it.
    pub job_temp: PathBuf,
    pub state: PathBuf,
    pub temporary: PathBuf,
    pub workspaces: PathBuf,
    pub trash: PathBuf,
    pub active: PathBuf,
    pub receipts: PathBuf,
    /// The request journal: one `<id>.json` per accepted root request that has no receipt yet.
    pub queued: PathBuf,
    pub logs: PathBuf,
}

/// The canonical root, key and slot `root` resolves to, before adoption. Pure: it creates nothing, so GC can
/// check that a root still addresses the workspace it found by key.
pub(crate) fn root_identity(root: &Path) -> RkResult<(String, String, u32)> {
    let (root, slot) = split_slot(root);
    let root = root.as_path();
    if !root.is_absolute() {
        return Err(RkError::new("workspace root must be an absolute path"));
    }
    let canonical = rustright_core::canonicalize(root).map_err(|e| fsops::io_err(root, e))?;
    // A linked git worktree (an app chat's scratch lane) shares its main checkout's workspace: one warm target,
    // so a lane recompiles only its own crates, and lanes of one repository take turns on it.
    let canonical = worktree_family_root(&canonical).unwrap_or(canonical);
    // One target per checkout (Adrian, 17 Oct): a sub-manifest (apps/x/src-tauri, hub/src-tauri) builds into
    // its checkout's single target rather than a root of its own.
    let canonical = checkout_root(&canonical).unwrap_or(canonical);
    // A slot workspace is named by its slot root, so its key, identity and directory are its own.
    let canonical_root = slot_root(&canonical, slot).to_string_lossy().into_owned();
    let key = workspace_key(&canonical_root);
    Ok((canonical_root, key, slot))
}

/// The directory the state lives in under an external root (and under a control root): `build-control`, or the legacy
/// `rightkit-build-control` on a root that has not migrated (`rustright_core::layout::build_leaf`).
pub use rustright_core::layout::{build_dir, build_leaf, BUILD_DIR as BASE_LEAF};

/// Where a broker on `external_root` writes job receipts ([`Paths::receipts`]), without opening the state.
pub fn receipts_dir(external_root: &Path) -> PathBuf {
    build_dir(external_root).join("receipts")
}

impl ThinState {
    /// Open (creating directories as needed). `external_root` must be absolute.
    pub fn open(external_root: &Path, control_root: Option<PathBuf>, clock: Arc<dyn Clock>) -> RkResult<Self> {
        Self::open_with_temp(external_root, control_root, None, clock)
    }

    /// Like [`ThinState::open`], with the per-job temporary root on its own volume. Targets,
    /// generations, receipts and the compiler cache stay under `external_root`.
    pub fn open_with_temp(external_root: &Path, control_root: Option<PathBuf>, temp_root: Option<PathBuf>, clock: Arc<dyn Clock>) -> RkResult<Self> {
        if !external_root.is_absolute() {
            return Err(RkError::new("externalRoot must be an absolute path"));
        }
        if temp_root.as_deref().is_some_and(|path| !path.is_absolute()) {
            return Err(RkError::new("tempRoot must be an absolute path"));
        }
        let control_base = control_root.as_deref().map(build_dir);
        let state = Self {
            base: build_dir(external_root),
            control_base,
            control_root,
            temp_root,
            clock,
            locks: Mutex::new(HashMap::new()),
            journal_seq: AtomicU64::new(0),
            journal_lock: Mutex::new(()),
            finishing_exempt: Mutex::new(std::collections::HashSet::new()),
            trim_unverified: Mutex::new(std::collections::HashSet::new()),
            trim_locked: Mutex::new(HashMap::new()),
            default_leaf: platform_default_leaf(cfg!(windows)),
        };
        let paths = state.paths();
        let global = state.base.join("global");
        for dir in [
            &paths.state,
            &paths.temporary,
            &paths.job_temp,
            &paths.workspaces,
            &paths.trash,
            &paths.active,
            &paths.receipts,
            &paths.queued,
            &paths.logs,
            &global,
            &global.join("cargo-home"),
            &global.join("compiler-cache"),
            &global.join("tools"),
        ] {
            std::fs::create_dir_all(dir).map_err(|e| fsops::io_err(dir, e))?;
        }
        if state.temp_root.is_some() {
            ensure_private_temp_root(&paths.temporary)?;
        }
        state.journal_seed_seq();
        Ok(state)
    }

    /// Choose the leaf for generations created after this call (`target` or `t`; anything else is ignored).
    /// Generations that already persisted a leaf are unaffected.
    pub fn with_default_leaf(mut self, leaf: &str) -> Self {
        self.default_leaf = match leaf {
            SHORT_LEAF => SHORT_LEAF,
            _ => DEFAULT_LEAF,
        };
        self
    }

    pub fn default_leaf(&self) -> &'static str {
        self.default_leaf
    }

    pub fn paths(&self) -> Paths {
        let control = self.control_base.clone().unwrap_or_else(|| self.base.clone());
        Paths {
            base: self.base.clone(),
            state: control.join("state"),
            // Same path whether or not a temp root is configured: `<temporary>/jobs` when none is.
            job_temp: self.base.parent().unwrap_or(&self.base).join("tmp").join(JOB_TEMP_DIR),
            temporary: self.temp_root.clone().unwrap_or_else(|| self.base.parent().unwrap_or(&self.base).join("tmp")),
            workspaces: self.base.join("ws"),
            trash: self.base.join("trash"),
            active: self.base.join("global").join("active"),
            receipts: self.base.join("receipts"),
            queued: self.base.join(JOURNAL_DIR),
            logs: match &self.control_root {
                Some(c) => c.join("logs"),
                None => self.base.join("logs"),
            },
        }
    }

    pub(crate) fn now_ms(&self) -> u64 {
        self.clock.now_ms()
    }

    pub(crate) fn timestamp(&self) -> String {
        time::iso_from_ms(self.now_ms())
    }

    /// Serialize state transitions per workspace key. The closure must not call
    /// another method that takes the same key's lock.
    pub(crate) fn transition<T>(&self, key: &str, action: impl FnOnce() -> RkResult<T>) -> RkResult<T> {
        let gate = {
            let mut map = self.locks.lock().unwrap_or_else(|e| e.into_inner());
            map.entry(key.to_string()).or_insert_with(|| Arc::new(Mutex::new(()))).clone()
        };
        let _guard = gate.lock().unwrap_or_else(|e| e.into_inner());
        action()
    }

    /// Resolve a source root to its workspace, following cache-root adoption.
    pub fn workspace(&self, root: &Path) -> RkResult<Workspace> {
        self.resolve_workspace(root, true)
    }

    /// Like `workspace`, but never runs adoption discovery: it uses the recorded decision, and when none is
    /// current keeps the root's own key (`adoption_pending`). Safe to call while a build permit is held.
    pub fn workspace_cached(&self, root: &Path) -> RkResult<Workspace> {
        self.resolve_workspace(root, false)
    }

    /// Observe existing state without creating identities, selecting leaves, discovering
    /// adoption or ensuring directories. Missing state/layout stays unknown.
    pub fn workspace_observed(&self, root: &Path) -> RkResult<Option<Workspace>> {
        let (canonical_root, key, slot) = root_identity(root)?;
        let directory = self.paths().workspaces.join(&key);
        let Some(identity) = read_json::<Identity>(&directory.join(IDENTITY_FILE))? else { return Ok(None) };
        if identity.canonical_root != canonical_root || identity.key != key {
            return Err(RkError::new(format!("workspace identity collision for {canonical_root}")));
        }
        let outcome = if slot == 0 { self.adoption(&key, &canonical_root, &directory, false)? } else { adoption::AdoptionOutcome { target: None, discovery_ms: 0, pending: false } };
        let (key, canonical_root) = outcome.target.unwrap_or((key, canonical_root));
        let directory = self.paths().workspaces.join(&key);
        let state_path = directory.join(STATE_FILE);
        let Some(state) = read_json::<State>(&state_path)? else { return Ok(None) };
        validate_state(&state, &state_path)?;
        if !state.leaves.as_ref().is_some_and(|leaves| leaves.contains_key(&generation_name(state.current_generation))) {
            return Ok(None);
        }
        let layout = self.layout(&directory, state.current_generation, &state)?;
        Ok(Some(Workspace { key, canonical_root, directory, state_path, state, layout, discovery_ms: 0, adoption_pending: outcome.pending }))
    }

    fn resolve_workspace(&self, root: &Path, decide: bool) -> RkResult<Workspace> {
        let (canonical_root, key, slot) = root_identity(root)?;
        let directory = self.paths().workspaces.join(&key);
        std::fs::create_dir_all(&directory).map_err(|e| fsops::io_err(&directory, e))?;
        let identity_path = directory.join(IDENTITY_FILE);
        match read_json::<Identity>(&identity_path)? {
            Some(identity) if identity.canonical_root != canonical_root => {
                return Err(RkError::new(format!("workspace identity collision for {canonical_root}")));
            }
            Some(_) => {}
            None => write_json(&identity_path, &Identity { schema_version: model::SCHEMA_VERSION, key: key.clone(), canonical_root: canonical_root.clone() })?,
        }
        if slot > 0 {
            // A slot is never adopted into, nor adopts, another workspace: it is a second target of its checkout.
            return self.open_workspace(key, canonical_root);
        }
        let outcome = self.adoption(&key, &canonical_root, &directory, decide)?;
        let mut ws = match outcome.target {
            Some((adopted_key, adopted_root)) => self.open_workspace(adopted_key, adopted_root)?,
            None => self.open_workspace(key, canonical_root)?,
        };
        ws.discovery_ms = outcome.discovery_ms;
        ws.adoption_pending = outcome.pending;
        Ok(ws)
    }

    fn open_workspace(&self, key: String, canonical_root: String) -> RkResult<Workspace> {
        let directory = self.paths().workspaces.join(&key);
        let state_path = directory.join(STATE_FILE);
        let mut state = match read_json::<State>(&state_path)? {
            Some(state) => state,
            None => {
                let fresh = State::fresh(self.timestamp());
                write_json(&state_path, &fresh)?;
                fresh
            }
        };
        validate_state(&state, &state_path)?;
        let name = generation_name(state.current_generation);
        let has_leaf = state.leaves.as_ref().is_some_and(|l| l.contains_key(&name));
        if !has_leaf {
            // First sight of this generation: select once from disk, persist, never re-guess.
            let selected = self.select_leaf(&directory, state.current_generation)?;
            state.leaves.get_or_insert_with(Default::default).insert(name.clone(), selected);
            write_json(&state_path, &state)?;
        }
        self.ensure_generation(&directory, state.current_generation, &state)?;
        let layout = self.layout(&directory, state.current_generation, &state)?;
        Ok(Workspace { key, canonical_root, directory, state_path, state, layout, discovery_ms: 0, adoption_pending: false })
    }

    /// Layout for `generation`, using the persisted leaf when present.
    pub(crate) fn layout(&self, directory: &Path, generation: u32, state: &State) -> RkResult<Layout> {
        let root = directory.join("g").join(generation_name(generation));
        let entry = state.leaves.as_ref().and_then(|l| l.get(&generation_name(generation)));
        let (leaf, leaf_reason) = match entry {
            Some(entry) => (entry.leaf.clone(), format!("persisted ({})", entry.reason)),
            None => (DEFAULT_LEAF.to_string(), "default-unpersisted".to_string()),
        };
        let other = if leaf == "target" { "t" } else { "target" };
        let orphan_leaf = if fsops::non_empty_dir(&root.join(other))? { Some(root.join(other)) } else { None };
        Ok(Layout {
            generation,
            target: root.join(&leaf),
            root,
            leaf,
            leaf_reason,
            orphan_leaf,
            // Jobs get their own directory, apart from the temp root that holds the live sccache
            // gateway socket, which a build or test cleaning its TMPDIR must not be able to delete.
            temp: self.paths().job_temp,
        })
    }

    /// Choose the leaf once: the only populated one, else the newer-active one, else `target`.
    fn select_leaf(&self, directory: &Path, generation: u32) -> RkResult<Leaf> {
        let root = directory.join("g").join(generation_name(generation));
        let at = self.timestamp();
        let has_target = fsops::non_empty_dir(&root.join("target"))?;
        let has_t = fsops::non_empty_dir(&root.join("t"))?;
        let make = |leaf: &str, reason: String| Leaf { leaf: leaf.to_string(), reason, selected_at: Some(at.clone()) };
        Ok(match (has_target, has_t) {
            (true, false) => make("target", "only-target-nonempty".into()),
            (false, true) => make("t", "only-t-nonempty".into()),
            (true, true) => {
                let target_ms = fsops::latest_build_activity_ms(&root.join("target"));
                let t_ms = fsops::latest_build_activity_ms(&root.join("t"));
                let leaf = if t_ms > target_ms { "t" } else { "target" };
                make(leaf, format!("both-nonempty-newer-activity:{leaf} (target={target_ms}, t={t_ms})"))
            }
            (false, false) => make(self.default_leaf, format!("neither-exists-default-{}", self.default_leaf)),
        })
    }

    pub(crate) fn ensure_generation(&self, directory: &Path, generation: u32, state: &State) -> RkResult<()> {
        let layout = self.layout(directory, generation, state)?;
        for path in [&layout.target, &layout.temp] {
            std::fs::create_dir_all(path).map_err(|e| fsops::io_err(path, e))?;
        }
        Ok(())
    }

    pub(crate) fn read_state(&self, state_path: &Path) -> RkResult<State> {
        read_json::<State>(state_path)?.ok_or_else(|| RkError::new(format!("missing thin state at {}", state_path.display())))
    }

    pub(crate) fn write_state(&self, state_path: &Path, state: &State) -> RkResult<()> {
        write_json(state_path, state)
    }

    /// Ownership JSON -> process identity. Anything unparseable yields `None`,
    /// which the caller must treat as "death not provable".
    pub fn identity_of(ownership: Option<&serde_json::Value>) -> Option<ProcessIdentity> {
        let value = ownership?;
        let pid = u32::try_from(value.get("pid")?.as_u64()?).ok()?;
        let start_time_ms = value.get("startTimeMs").and_then(|v| v.as_u64());
        // The kernel identity is optional extra evidence: a record without it, or with one this build cannot read, still names the process.
        let native = value.get("native").and_then(|v| serde_json::from_value(v.clone()).ok());
        Some(ProcessIdentity { pid, start_time_ms, native })
    }
}

fn validate_state(state: &State, path: &Path) -> RkResult<()> {
    if state.schema_version != model::SCHEMA_VERSION || state.current_generation < 1 {
        return Err(RkError::new(format!("unsupported thin state at {}", path.display())));
    }
    Ok(())
}

/// A configured temp root may live in a shared directory such as `/tmp`, so it must be a real
/// directory (not a symlink) owned by this user with no group or other access.
#[cfg(unix)]
fn ensure_private_temp_root(path: &Path) -> RkResult<()> {
    use std::os::unix::fs::{MetadataExt, PermissionsExt};
    let meta = std::fs::symlink_metadata(path).map_err(|e| fsops::io_err(path, e))?;
    if !meta.file_type().is_dir() {
        return Err(RkError::new(format!("tempRoot {} must be a directory, not a symlink or file", path.display())));
    }
    // SAFETY: getuid has no preconditions.
    let uid = unsafe { libc::getuid() };
    if meta.uid() != uid {
        return Err(RkError::new(format!("tempRoot {} is owned by uid {}, not this user ({uid})", path.display(), meta.uid())));
    }
    if meta.mode() & 0o077 != 0 {
        std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o700)).map_err(|e| fsops::io_err(path, e))?;
    }
    Ok(())
}

#[cfg(not(unix))]
fn ensure_private_temp_root(_path: &Path) -> RkResult<()> {
    Ok(())
}
