//! One sealed post-job snapshot check, with bounded contained Git probes.
use super::contained::Waitable;
use super::snapshot_paths::is_link;
use sha2::{Digest, Sha256};
use std::collections::{HashMap, VecDeque};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc, Mutex, OnceLock, PoisonError};
use std::time::{Duration, Instant};
const GIT_OUTPUT_BYTES: usize = 64 * 1024 * 1024;
const GIT_TIMEOUT: Duration = Duration::from_secs(60);
const READER_GRACE: Duration = Duration::from_secs(2);
/// Sealed post-job snapshot tree check.
pub(super) fn verify_snapshot(primary: &Path, snapshot: &Path, commit: &str) -> Result<String, String> {
    verify_snapshot_with(&SealedGit::new(primary)?, snapshot, commit)
}

/// [`verify_snapshot`] through a runner the caller already made (a bind makes one for its commit resolution and this check).
///
/// Cost shape (GB-117): the commit's tree is a fact of the commit's objects alone, so with a seeded kept index it is resolved while `git add -A` walks the
/// snapshot, not before it, and a commit named by its full object id is asked once, not twice.
pub(super) fn verify_snapshot_with(sealed: &SealedGit, snapshot: &Path, commit: &str) -> Result<String, String> {
    let resolve_tree = || -> Result<String, String> {
        // A full object id names itself, so it is not resolved against the checkout's refs. One call asks both questions, in order: the id must peel to
        // a commit (a tree or blob id fails here, as before) and the same id's tree is printed. Any other name is resolved first, as before.
        if is_full_object_id(commit) {
            let answer =
                sealed.in_snapshot(snapshot, &["rev-parse", &format!("{commit}^{{commit}}"), &format!("{commit}^{{tree}}")]).map_err(|e| format!("commit {commit} does not resolve to a tree: {e}"))?;
            let mut lines = answer.lines().map(str::trim);
            return match (lines.next(), lines.next(), lines.next()) {
                (Some(resolved), Some(tree), None) if resolved == commit && is_full_object_id(tree) => Ok(tree.to_owned()),
                _ => Err(format!("commit {commit} does not resolve to a commit and a tree: git printed {answer:?}")),
            };
        }
        let resolved =
            { sealed.in_checkout(&["rev-parse", "--verify", "--quiet", &format!("{commit}^{{commit}}")]).map_err(|e| format!("commit {commit} does not resolve to a commit: {e}"))?.trim().to_owned() };
        let expected = sealed.in_snapshot(snapshot, &["rev-parse", "--verify", "--quiet", &format!("{resolved}^{{tree}}")]).map_err(|e| format!("commit {commit} does not resolve to a tree: {e}"))?;
        Ok(expected.trim().to_owned())
    };
    let (expected, actual) = sealed.tree_of(snapshot, &resolve_tree)?;
    if actual != expected {
        return Err(format!("the snapshot at {} is tree {actual}, not tree {expected} of commit {commit}", snapshot.display()));
    }
    Ok(actual)
}

/// A lower-case hexadecimal object id of a SHA-1 (40) or SHA-256 (64) repository: the one form that is its own resolution.
fn is_full_object_id(name: &str) -> bool {
    matches!(name.len(), 40 | 64) && name.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// Attributes that turn every content conversion off: the highest-precedence source, so no checkout or committed
/// attribute can run a filter, change line endings or re-encode while an identity is computed.
const SEALED_ATTRIBUTES: &str = "* -text -ident -filter -working-tree-encoding !eol\n";

/// The sealed git runner for snapshot identity (item 5 D3, Sage's signed decision of 2026-10-29). Checkout
/// configuration, attributes and hooks run code inside a plain `git add -A` and can hide a changed byte or line ending
/// (P3a, P3c); replace refs change what `<sha>^{tree}` names. Here the identity depends on the snapshot's bytes and the
/// commit's objects only:
/// - a private git directory T (mode 0700, outside the checkout and the snapshot, removed on drop) whose objects borrow
///   the checkout's object database through `objects/info/alternates`, with an empty `info/exclude`, an empty `hooks/`
///   and [`SEALED_ATTRIBUTES`] in `info/attributes`; objects `add` and `write-tree` write land in T;
/// - an environment built from nothing ([`SealedGit::environment`]) and a fixed `-c` list ([`SealedGit::flags`]);
/// - the snapshot as the working directory and work tree.
///
/// Only resolving a name to a commit runs against the checkout's git directory (it needs the refs), under the same
/// environment and flags.
pub(super) struct SealedGit {
    dir: PathBuf,
    primary: PathBuf,
}

/// One empty directory, made once per broker process, that every sealed runner reports as `HOME` and `XDG_CONFIG_HOME`. Each runner used to name its
/// own brand-new private directory there, and on macOS the first git call under a new home costs about 90 ms (measured on the Mac: 100 ms with a
/// fresh home per call, 10 ms once the home is reused) and a bind builds several runners, so the per-job cost was mostly this. The home is empty and
/// owner-only, so it still carries no configuration; `None` (it could not be made or checked) keeps the runner's own directory as before.
fn sealed_home() -> Option<&'static Path> {
    static HOME: OnceLock<Option<PathBuf>> = OnceLock::new();
    HOME.get_or_init(|| {
        let dir = std::env::temp_dir().join("rustright-sealed-git-home");
        #[cfg(unix)]
        {
            use std::os::unix::fs::{DirBuilderExt, PermissionsExt};
            let mut builder = std::fs::DirBuilder::new();
            builder.recursive(true).mode(0o700);
            builder.create(&dir).ok()?;
            let meta = std::fs::symlink_metadata(&dir).ok()?;
            if is_link(&meta) || !meta.is_dir() || meta.permissions().mode() & 0o077 != 0 {
                return None;
            }
        }
        #[cfg(not(unix))]
        {
            std::fs::create_dir_all(&dir).ok()?;
            if std::fs::symlink_metadata(&dir).ok().is_none_or(|meta| is_link(&meta) || !meta.is_dir()) {
                return None;
            }
        }
        Some(dir)
    })
    .as_deref()
}

impl SealedGit {
    pub(super) fn new(primary: &Path) -> Result<Self, String> {
        let primary = git_path(primary);
        let dir = std::env::temp_dir().join(format!("rustright-sealed-git-{}", uuid::Uuid::new_v4().simple()));
        #[cfg(unix)]
        let builder = {
            use std::os::unix::fs::DirBuilderExt;
            let mut builder = std::fs::DirBuilder::new();
            builder.mode(0o700);
            builder
        };
        #[cfg(not(unix))]
        let builder = std::fs::DirBuilder::new();
        builder.create(&dir).map_err(|e| format!("the private git directory {} could not be created: {e}", dir.display()))?;
        let sealed = Self { dir: git_path(&dir), primary };
        if std::fs::canonicalize(&sealed.primary).is_ok_and(|root| std::fs::canonicalize(&sealed.dir).is_ok_and(|dir| dir.starts_with(root))) {
            return Err(format!("the private git directory {} is inside the checkout", sealed.dir.display()));
        }
        for sub in ["refs", "info", "hooks", "objects/info"] {
            std::fs::create_dir_all(sealed.dir.join(sub)).map_err(|e| e.to_string())?;
        }
        let write = |name: &str, text: &str| std::fs::write(sealed.dir.join(name), text).map_err(|e| format!("{name}: {e}"));
        write("empty", "")?;
        let (common, object_format) = sealed.checkout_facts()?;
        let config = match object_format.trim() {
            "sha1" => "[core]\n\trepositoryformatversion = 0\n\tbare = false\n",
            "sha256" => "[core]\n\trepositoryformatversion = 1\n\tbare = false\n[extensions]\n\tobjectFormat = sha256\n",
            other => return Err(format!("the checkout's object format {other:?} is not one the sealed runner knows")),
        };
        write("HEAD", "ref: refs/heads/none\n")?;
        write("config", config)?;
        write("info/attributes", SEALED_ATTRIBUTES)?;
        write("info/exclude", "")?;
        write("objects/info/alternates", &format!("{}/objects\n", common.trim()))?;
        Ok(sealed)
    }

    /// The checkout's common git directory and object format. Both are facts of the repository, not of a job, so they are asked of git once per
    /// checkout path for the life of the broker (two git processes per verification before, GB-117). A remembered directory is used only while its
    /// `objects` directory is still there; anything else asks git again, so a moved or replaced checkout is never read through a stale answer.
    fn checkout_facts(&self) -> Result<(String, String), String> {
        static FACTS: OnceLock<Mutex<HashMap<PathBuf, (String, String)>>> = OnceLock::new();
        let table = FACTS.get_or_init(Default::default);
        let known = table.lock().unwrap_or_else(PoisonError::into_inner).get(&self.primary).cloned();
        if let Some((common, format)) = known {
            if Path::new(common.trim()).join("objects").is_dir() {
                return Ok((common, format));
            }
        }
        let common = self.in_checkout(&["rev-parse", "--path-format=absolute", "--git-common-dir"])?;
        let format = self.in_checkout(&["rev-parse", "--show-object-format"])?;
        let mut table = table.lock().unwrap_or_else(PoisonError::into_inner);
        if table.len() > 256 {
            table.clear();
        }
        table.insert(self.primary.clone(), (common.clone(), format.clone()));
        Ok((common, format))
    }

    /// A path as git reads it in a value: forward slashes on every host.
    fn slashed(&self, name: &str) -> String {
        self.dir.join(name).to_string_lossy().replace('\\', "/")
    }

    /// Built from nothing, never inherited: no other `GIT_*` variable (`GIT_EXEC_PATH`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`,
    /// `GIT_CONFIG_PARAMETERS`, `GIT_ATTR_SOURCE`, `GIT_TRACE*`, ...) reaches git.
    fn environment(&self) -> Vec<(String, std::ffi::OsString)> {
        let mut env: Vec<(String, std::ffi::OsString)> = Vec::new();
        let names: &[&str] = if cfg!(windows) { &["PATH", "SystemRoot", "WINDIR", "PATHEXT"] } else { &["PATH"] };
        for name in names {
            if let Some(value) = std::env::var_os(name) {
                env.push(((*name).to_owned(), value));
            }
        }
        let dir = self.dir.clone().into_os_string();
        if cfg!(windows) {
            env.push(("TEMP".into(), dir.clone()));
            env.push(("TMP".into(), dir.clone()));
        }
        let home = sealed_home().map_or_else(|| dir.clone(), |home| home.as_os_str().to_owned());
        env.push(("HOME".into(), home.clone()));
        env.push(("XDG_CONFIG_HOME".into(), home));
        // The same pair every broker job gets (GB-114, rustright_policy::git_seal): no user or system git configuration.
        for (name, value) in rustright_policy::git_seal::git_config_pairs(&self.dir.join("empty")) {
            env.push((name, value.into()));
        }
        for (name, value) in [("LC_ALL", "C"), ("GIT_ATTR_NOSYSTEM", "1"), ("GIT_NO_REPLACE_OBJECTS", "1"), ("GIT_NO_LAZY_FETCH", "1"), ("GIT_TERMINAL_PROMPT", "0"), ("GIT_OPTIONAL_LOCKS", "0")] {
            env.push((name.into(), value.into()));
        }
        env
    }

    /// The `-c` list, in this order. `core.fileMode` is per platform, never read from the checkout.
    fn flags(&self) -> Vec<String> {
        let file_mode = if cfg!(windows) { "false" } else { "true" };
        [
            "core.autocrlf=false".to_owned(),
            "core.safecrlf=false".to_owned(),
            "core.eol=lf".to_owned(),
            format!("core.fileMode={file_mode}"),
            "core.symlinks=true".to_owned(),
            "core.ignoreCase=false".to_owned(),
            "core.precomposeUnicode=false".to_owned(),
            format!("core.attributesFile={}", self.slashed("empty")),
            format!("core.excludesFile={}", self.slashed("empty")),
            format!("core.hooksPath={}", self.slashed("hooks")),
            "core.fsmonitor=false".to_owned(),
            "core.untrackedCache=false".to_owned(),
            "core.splitIndex=false".to_owned(),
            "core.sparseCheckout=false".to_owned(),
            "index.sparse=false".to_owned(),
            "core.useReplaceRefs=false".to_owned(),
        ]
        .into_iter()
        .flat_map(|flag| ["-c".to_owned(), flag])
        .collect()
    }

    /// One git call in the checkout, for what needs its refs: resolving a name, and its object directory and format. The
    /// broker already decided this is the repository to build, so a checkout owned by another user is not a refusal.
    fn in_checkout(&self, args: &[&str]) -> Result<String, String> {
        let mut command = Command::new("git");
        #[cfg(unix)]
        rustright_process::sweep_inherited_fds(&mut command); // rustright#189
        rustright_core::spawn::windowless(&mut command);
        command.env_clear().envs(self.environment()).arg("-c").arg(format!("safe.directory={}", self.primary.display())).args(self.flags()).args(args).current_dir(&self.primary);
        git_answer(&mut command, args, GIT_OUTPUT_BYTES)
    }

    /// One git call on `snapshot` with T as its git directory and T's index.
    fn in_snapshot(&self, snapshot: &Path, args: &[&str]) -> Result<String, String> {
        let work = git_path(snapshot);
        let mut command = Command::new("git");
        #[cfg(unix)]
        rustright_process::sweep_inherited_fds(&mut command); // rustright#189
        rustright_core::spawn::windowless(&mut command);
        command
            .env_clear()
            .envs(self.environment())
            .env("GIT_INDEX_FILE", self.dir.join("index"))
            .env("GIT_DIR", &self.dir)
            .env("GIT_WORK_TREE", &work)
            .args(self.flags())
            .args(args)
            .current_dir(&work);
        git_answer(&mut command, args, GIT_OUTPUT_BYTES)
    }

    /// The tree of `snapshot`'s working files. Fast path (Class A/B inefficiency B2/A3): start from the index this snapshot was last hashed with, so
    /// `add -A` re-hashes only files whose stat changed instead of every file. The copy keeps the kept index's modification time, so Git's racy-entry
    /// check is exactly what it was when that index was written. `add -A` makes the index match the working files whatever it started from, and a result
    /// that differs from `base_tree` is recomputed the original way (`read-tree base_tree`, then `add -A`), so the answer is the original one in every
    /// case; only its cost changes. The kept index is then replaced atomically with the one just written (last writer wins; each is a correct index).
    ///
    /// `resolve_base` names the commit's tree (GB-117). With a kept index it runs on its own thread while `add -A` walks the snapshot, since it reads
    /// only the commit's objects; with none, `read-tree` needs it first, as before. Returns `(base tree, snapshot tree)`; a resolution that failed is
    /// returned before any snapshot answer, and the kept index is replaced only after both are in hand, as before.
    fn tree_of(&self, snapshot: &Path, resolve_base: &(dyn Fn() -> Result<String, String> + Sync)) -> Result<(String, String), String> {
        // One tree computation per snapshot at a time. A new commit's snapshot has no kept index yet, so every job that arrives at once ran its own
        // full `add -A` over the same ~4,700 files (up to 160 s each on the USB volume, measured on the Mac). Held here, the first job writes the kept
        // index and the others start from it and only stat the files. The answer is unchanged; only the repeated work goes.
        let lock = snapshot_tree_lock(snapshot);
        let _one_at_a_time = lock.lock().unwrap_or_else(PoisonError::into_inner);
        let kept = kept_index_path(snapshot);
        let seeded = kept.as_deref().is_some_and(|kept| copy_index_keeping_mtime(kept, &self.dir.join("index")).is_ok());
        let (base_tree, id) = if seeded {
            let (base, first) = std::thread::scope(|scope| {
                let base = scope.spawn(resolve_base);
                let first = self.in_snapshot(snapshot, &["add", "-A"]).and_then(|_| self.write_tree(snapshot));
                (base.join().unwrap_or_else(|_| Err("resolving the commit's tree panicked".to_owned())), first)
            });
            let base = base?;
            let mut id = first?;
            if id != base {
                self.in_snapshot(snapshot, &["read-tree", &base])?;
                self.in_snapshot(snapshot, &["add", "-A"])?;
                id = self.write_tree(snapshot)?;
            }
            (base, id)
        } else {
            let base = resolve_base()?;
            self.in_snapshot(snapshot, &["read-tree", &base])?;
            self.in_snapshot(snapshot, &["add", "-A"])?;
            let id = self.write_tree(snapshot)?;
            (base, id)
        };
        if let Some(kept) = kept {
            let _ = rustright_core::fs::rename_replace(&self.dir.join("index"), &kept);
        }
        Ok((base_tree, id))
    }

    fn write_tree(&self, snapshot: &Path) -> Result<String, String> {
        let id = self.in_snapshot(snapshot, &["write-tree"])?.trim().to_owned();
        if !(40..=64).contains(&id.len()) || !id.bytes().all(|b| b.is_ascii_hexdigit()) {
            return Err(format!("git write-tree printed {id:?}"));
        }
        Ok(id)
    }
}

/// The lock that serialises [`SealedGit::tree_of`] for one snapshot path. Past 4,096 snapshots the table drops only the locks nobody holds
/// or waits for: every holder and waiter keeps a clone of its lock, and clones are only taken under the table's own mutex, so a lock with no
/// clone outside the table cannot gain one while it is dropped. Clearing every entry (as before, audit F08) gave a later caller of a snapshot
/// still being hashed a second lock, so two callers could hash and replace its kept index at once.
fn snapshot_tree_lock(snapshot: &Path) -> Arc<Mutex<()>> {
    static LOCKS: OnceLock<Mutex<HashMap<PathBuf, Arc<Mutex<()>>>>> = OnceLock::new();
    let mut locks = LOCKS.get_or_init(Default::default).lock().unwrap_or_else(PoisonError::into_inner);
    if locks.len() > 4096 {
        locks.retain(|_, lock| Arc::strong_count(lock) > 1);
    }
    Arc::clone(locks.entry(snapshot.to_path_buf()).or_default())
}

/// Where the index a snapshot was last hashed with is kept: an owner-only directory beside the sealed runner's private git directories, one file per
/// snapshot path. `None` when the directory cannot be made; the caller then hashes every file, as before.
fn kept_index_path(snapshot: &Path) -> Option<PathBuf> {
    let dir = std::env::temp_dir().join("rustright-snapshot-index");
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        let mut builder = std::fs::DirBuilder::new();
        builder.recursive(true).mode(0o700);
        builder.create(&dir).ok()?;
    }
    #[cfg(not(unix))]
    std::fs::create_dir_all(&dir).ok()?;
    let key = hex::encode(Sha256::digest(git_path(snapshot).to_string_lossy().as_bytes()));
    Some(dir.join(format!("{}.index", &key[..24])))
}

/// Copies a kept index to `to` with the kept file's modification time, so Git's racy-entry rule judges its entries as it would have in place.
fn copy_index_keeping_mtime(from: &Path, to: &Path) -> std::io::Result<()> {
    let modified = std::fs::metadata(from)?.modified()?;
    std::fs::copy(from, to)?;
    std::fs::OpenOptions::new().write(true).open(to)?.set_modified(modified)
}

impl Drop for SealedGit {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

/// A symbolic link, or on Windows any reparse point (a junction, a mount point): none is ever followed.
fn git_answer(command: &mut Command, args: &[&str], limit: usize) -> Result<String, String> {
    let ran = run_bounded(command, GIT_TIMEOUT, limit.saturating_add(1))?;
    if ran.timed_out {
        return Err(format!("git {} timed out after {} s", args.first().copied().unwrap_or(""), GIT_TIMEOUT.as_secs()));
    }
    if !ran.complete {
        return Err(format!("git {} output could not be read to its end; an incomplete answer is not used", args.first().copied().unwrap_or("")));
    }
    if ran.stdout.len() > limit {
        return Err(format!("git {} printed more than {limit} bytes; its output is not used cut short", args.first().copied().unwrap_or("")));
    }
    if ran.code != Some(0) {
        let first = String::from_utf8_lossy(&ran.stderr).trim().lines().next().unwrap_or("").to_owned();
        return Err(format!("git {} failed: {first}", args.first().copied().unwrap_or("")));
    }
    Ok(String::from_utf8_lossy(&ran.stdout).into_owned())
}

/// A path git can open: Windows' extended-length prefix (`\\?\D:\…`, `\\?\UNC\server\…`, which `canonicalize` returns) is
/// dropped, since git reports such a path as missing. Other paths are returned as they are.
pub(super) fn git_path(path: &Path) -> PathBuf {
    let text = path.to_string_lossy();
    if let Some(unc) = text.strip_prefix(r"\\?\UNC\") {
        return PathBuf::from(format!(r"\\{unc}"));
    }
    match text.strip_prefix(r"\\?\") {
        Some(rest) if rest.as_bytes().get(1) == Some(&b':') => PathBuf::from(rest),
        _ => path.to_path_buf(),
    }
}

pub(super) struct Ran {
    pub code: Option<i32>,
    pub stdout: Vec<u8>,
    pub stderr: Vec<u8>,
    pub timed_out: bool,
    /// Both streams were read without an error to their end, or, once the root was reaped, until nothing more was
    /// pending ([`drain`]); output a caller parses is used only when this holds.
    pub complete: bool,
}

/// How long a reader waits for its pipe at a time while the root still runs.
const READER_POLL: Duration = Duration::from_millis(50);

/// Set once the child can write nothing more: it is reaped (with its whole tree). Dropped on
/// every return, so no reader keeps waiting after its caller left.
struct Gone(Arc<AtomicBool>);

impl Drop for Gone {
    fn drop(&mut self) {
        self.0.store(true, Ordering::SeqCst);
    }
}

/// Reads a stream, keeping the first `max` bytes (reading on, so a chatty child never fills the pipe and stalls). The flag
/// is whether the stream is complete: end of file, or, once `gone` is set, no more data pending. End of file alone cannot
/// be waited for: any process that holds a copy of the write end keeps it away, and on macOS std hands one to every
/// child spawned on another thread between its `pipe()` and `FD_CLOEXEC` (rustright G2, 2026-10-29). The root's own
/// writes are all in the pipe before it is reaped, so a quiet pipe then holds everything it wrote. Output still arriving
/// `grace` after the reader first sees `gone` (a descendant still writing) is incomplete, and so is a read error.
fn drain(stream: &mut dyn Waitable, max: usize, gone: &AtomicBool, grace: Duration) -> (Vec<u8>, bool) {
    let mut kept = Kept::new(max);
    let mut buffer = [0u8; 8192];
    let mut cutoff = None;
    loop {
        // Read the flag before the poll, so data written before the root was reaped is seen by that poll.
        let gone_now = gone.load(Ordering::SeqCst);
        if gone_now && cutoff.is_none() {
            cutoff = Some(Instant::now() + grace);
        }
        match stream.readable_within(if gone_now { Duration::ZERO } else { READER_POLL }) {
            Ok(false) if gone_now => return (kept.finish(), true),
            Ok(false) => continue,
            Ok(true) => {}
            Err(error) if error.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(_) => return (kept.finish(), false),
        }
        if cutoff.is_some_and(|cutoff| Instant::now() >= cutoff) {
            return (kept.finish(), false);
        }
        match stream.read(&mut buffer) {
            Ok(0) => return (kept.finish(), true),
            Ok(read) => kept.push(&buffer[..read]),
            Err(error) if error.kind() == std::io::ErrorKind::Interrupted => {}
            Err(_) => return (kept.finish(), false),
        }
    }
}

/// Most bytes kept from the end of a stream that ran past its cap. The gate prints its machine lines last (`class A
/// bytes ... all=`, `env=`): a run whose output passes the cap (gate 0.6.9: about 118 KB against 64 KiB) must keep them,
/// or every check reads as "named no checked bytes" (Mac, 2026-10-29, receipt e9e6aec4).
const TAIL_BYTES: usize = 16 * 1024;

/// What [`drain`] keeps of one stream: the first `max` bytes and a rolling window of its last bytes ([`TAIL_BYTES`], at
/// most a quarter of `max`).
struct Kept {
    head: Vec<u8>,
    tail: VecDeque<u8>,
    tail_cap: usize,
    total: usize,
    max: usize,
}

impl Kept {
    fn new(max: usize) -> Self {
        Self { head: Vec::new(), tail: VecDeque::new(), tail_cap: TAIL_BYTES.min(max / 4), total: 0, max }
    }

    fn push(&mut self, bytes: &[u8]) {
        self.total = self.total.saturating_add(bytes.len());
        let room = self.max.saturating_sub(self.head.len());
        self.head.extend_from_slice(&bytes[..bytes.len().min(room)]);
        let skip = bytes.len().saturating_sub(self.tail_cap);
        self.tail.extend(&bytes[skip..]);
        let excess = self.tail.len().saturating_sub(self.tail_cap);
        self.tail.drain(..excess);
    }

    /// The whole stream when it fit; else the head up to the cap less the tail, a line naming what was left out, and
    /// the tail. The result is then longer than `max`, so a caller that refuses output over its limit still does.
    fn finish(self) -> Vec<u8> {
        if self.total <= self.max {
            return self.head;
        }
        let head_len = self.max.saturating_sub(self.tail_cap).min(self.head.len());
        let omitted = self.total.saturating_sub(head_len + self.tail.len());
        let mut out = self.head[..head_len].to_vec();
        out.extend_from_slice(format!("\n[... {omitted} bytes omitted ...]\n").as_bytes());
        out.extend(self.tail);
        out
    }
}

/// Where one [`drain`] thread hands over its stream: the bytes kept and whether the stream is complete.
type StreamReader = mpsc::Receiver<(Vec<u8>, bool)>;

/// One [`drain`] thread per stream (stdout, stderr), and the flag the caller sets, through the returned guard, once the
/// root is reaped.
fn start_readers(streams: [Option<Box<dyn Waitable>>; 2], max: usize) -> (Gone, Vec<StreamReader>) {
    let gone = Arc::new(AtomicBool::new(false));
    let readers = streams
        .into_iter()
        .map(|stream| {
            let (sender, receiver) = mpsc::channel();
            let gone = gone.clone();
            std::thread::spawn(move || {
                let _ = sender.send(stream.map(|mut s| drain(&mut *s, max, &gone, READER_GRACE)).unwrap_or((Vec::new(), false)));
            });
            receiver
        })
        .collect();
    (Gone(gone), readers)
}

/// Marks the root gone and takes both streams: `(stdout, stderr, complete)`. A reader cannot block (it reads only what
/// is pending) and stops at its cutoff, so this waits for it; a reader that died gives an incomplete, empty stream.
fn finish_readers(gone: Gone, readers: Vec<StreamReader>) -> (Vec<u8>, Vec<u8>, bool) {
    drop(gone);
    let mut taken = readers.into_iter().map(|receiver| receiver.recv().unwrap_or((Vec::new(), false)));
    let ((stdout, out_ok), (stderr, err_ok)) = (taken.next().unwrap_or((Vec::new(), false)), taken.next().unwrap_or((Vec::new(), false)));
    (stdout, stderr, out_ok && err_ok)
}

/// Runs `command` to completion or to `timeout`, killing its whole process group on the timeout where there is one.
pub(super) fn run_bounded(command: &mut Command, timeout: Duration, max_output: usize) -> Result<Ran, String> {
    command.stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped());
    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        command.process_group(0);
    }
    rustright_core::spawn::windowless(command);
    let mut child = spawn_retrying(command)?;
    let (gone, readers) = start_readers([child.stdout.take().map(|s| Box::new(s) as Box<dyn Waitable>), child.stderr.take().map(|s| Box::new(s) as Box<dyn Waitable>)], max_output);
    let deadline = Instant::now() + timeout;
    let mut timed_out = false;
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break Some(status),
            Ok(None) if Instant::now() >= deadline => {
                timed_out = true;
                kill_group(&mut child);
                break child.wait().ok();
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(10)),
            Err(error) => {
                kill_group(&mut child);
                let _ = child.wait();
                return Err(error.to_string());
            }
        }
    };
    // The root is reaped. A process that only holds a pipe (a descendant that left the group, or a child another thread
    // spawned that was handed the write end) delays nothing; output still flowing past the grace leaves it incomplete.
    let (stdout, stderr, complete) = finish_readers(gone, readers);
    Ok(Ran { code: status.and_then(|s| s.code()), stdout, stderr, timed_out, complete })
}

/// `spawn`, trying again for a moment when the program is "text file busy": another thread's fork may still hold the
/// write handle of a script that was just installed, and the next attempt succeeds.
fn spawn_retrying(command: &mut Command) -> Result<std::process::Child, String> {
    let mut attempts = 0;
    loop {
        match command.spawn() {
            Ok(child) => return Ok(child),
            Err(error) if error.raw_os_error() == Some(26) && attempts < 20 => {
                attempts += 1;
                std::thread::sleep(Duration::from_millis(25));
            }
            Err(error) => return Err(error.to_string()),
        }
    }
}

fn kill_group(child: &mut std::process::Child) {
    #[cfg(unix)]
    {
        // SAFETY: the child was started as its own process group leader (`process_group(0)`), so `-pid` names that group
        // only; a pid that does not fit an i32 is never signalled.
        if let Ok(pid) = i32::try_from(child.id()) {
            unsafe { libc::kill(-pid, libc::SIGKILL) };
        }
    }
    let _ = child.kill();
}

#[cfg(test)]
mod full_object_id_tests {
    use super::is_full_object_id;

    #[test]
    fn only_a_complete_lower_case_object_id_is_its_own_resolution() {
        assert!(is_full_object_id(&"a1".repeat(20)));
        assert!(is_full_object_id(&"0f".repeat(32)));
        // An abbreviation, a name, upper case and a wrong length are all resolved against the checkout as before.
        assert!(!is_full_object_id("a1b2c3d"));
        assert!(!is_full_object_id("main"));
        assert!(!is_full_object_id("HEAD"));
        assert!(!is_full_object_id(&"A1".repeat(20)));
        assert!(!is_full_object_id(&"a1".repeat(21)));
        assert!(!is_full_object_id(&format!("{}g", "a".repeat(39))));
        assert!(!is_full_object_id(""));
    }
}
