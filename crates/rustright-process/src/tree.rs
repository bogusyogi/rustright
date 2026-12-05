//! Contained process trees: spawn into a process group (Unix) or a kill-on-close
//! Job Object (Windows), terminate with grace, and report `ReapState::Reaped`
//! only after every member is verified gone.
//!
//! Containment is rustright-process's. On Unix the child leads a new session and
//! process group, so its group id equals its pid. On Windows it joins a Job
//! Object before it resumes. No launcher process, START gate or payload exists
//! in the Rust broker.

#[cfg(windows)]
use crate::identity::process_identity;
#[cfg(unix)]
use crate::identity::IdentityState;
#[cfg(unix)]
use crate::unix::{GroupOps, Member, NativeTarget, Os, SIGKILL, SIGTERM};
#[cfg(unix)]
use crate::UnixContainment;
use crate::{OwnedChild, OwnedCommand, SpawnFailure};
#[cfg(windows)]
use crate::{ReapOutcome, TerminationOptions};
use rustright_core::{ProcessIdentity, ReapState};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
#[cfg(unix)]
use std::cell::{Cell, RefCell};
#[cfg(unix)]
use std::collections::HashSet;
#[cfg(unix)]
use std::ffi::{CString, OsStr};
use std::io;
#[cfg(unix)]
use std::io::Write;
#[cfg(unix)]
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd, RawFd};
#[cfg(unix)]
use std::os::unix::ffi::OsStrExt;
#[cfg(unix)]
use std::path::Path;
use std::process::{ExitStatus, Stdio};
use std::time::Duration;
#[cfg(unix)]
use std::time::Instant;

#[cfg(unix)]
const POLL: Duration = Duration::from_millis(5);

/// A census that fails to read (a process that could not be read mid-listing, a listing that timed out) is retried before the stop gives up on
/// it: one failed read says nothing about the tree, and a job that finished cleanly must not be left unproven by it (rustright#241). The
/// reads are tried at most this many times in all, waiting `CENSUS_BACKOFF` times the number of reads made so far between them.
#[cfg(unix)]
const CENSUS_ATTEMPTS: u32 = 4;
#[cfg(unix)]
const CENSUS_BACKOFF: Duration = Duration::from_millis(100);

/// Windows has no graceful stage: terminating the job is the only stop. It is an
/// escalation only when the root was still running and had to be forced; sweeping
/// the job after the root exited on its own is routine cleanup.
#[cfg_attr(not(windows), allow(dead_code))]
pub(crate) fn windows_reap_escalated(root_was_live: bool) -> bool {
    root_was_live
}

/// Outcome of terminating a tree. `status` is `REAPED` only after verified death.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ReapReport {
    pub status: ReapState,
    pub reaped: bool,
    pub escalated: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reason: Option<String>,
}

/// The typed reading of a [`ReapReport`], for callers that gate a destructive step (delete or replace a staged runtime, clear a
/// fence) on a proof of the whole owned tree. Only [`TreeProof::Complete`] permits that step.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TreeProof {
    /// Every owned process (the recorded group, the recorded session and their live lineage) was verified gone after the stop. A
    /// descendant that left the session is the callers' marker scan's to find; what that scan cannot see is the residual BR11 accepts.
    Complete,
    /// An owned process was observed still running after the stop. Ownership must be kept.
    Survivors,
    /// The proof could not be made: enumeration unavailable or partial, ownership ambiguous, or the recorded identity not trustworthy.
    /// Never read as empty. Ownership must be kept.
    Unknown,
}

/// A reason that names processes of the tree seen alive (as opposed to evidence that could not be gathered).
const SURVIVOR_REASONS: [&str; 2] = ["process-group-still-live", "process-still-live"];

impl ReapReport {
    /// The typed proof this report amounts to.
    pub fn proof(&self) -> TreeProof {
        match self.status {
            ReapState::Reaped if self.reaped => TreeProof::Complete,
            _ if self.reason.as_deref().is_some_and(|reason| SURVIVOR_REASONS.contains(&reason)) => TreeProof::Survivors,
            _ => TreeProof::Unknown,
        }
    }

    /// True only on a complete owned-tree proof.
    pub fn is_complete(&self) -> bool {
        self.proof() == TreeProof::Complete
    }

    /// True when an owned process was seen still running.
    pub fn has_survivors(&self) -> bool {
        self.proof() == TreeProof::Survivors
    }

    /// True when the proof could not be made (the state stays UNKNOWN and recovery must be retained).
    pub fn is_unknown(&self) -> bool {
        self.proof() == TreeProof::Unknown
    }

    /// Every member verified gone.
    pub fn verified(escalated: bool) -> Self {
        Self { status: ReapState::Reaped, reaped: true, escalated, reason: None }
    }

    /// Death could not be proven. Ownership must be kept.
    pub fn pending(reason: &str, escalated: bool) -> Self {
        Self { status: ReapState::ReapPending, reaped: false, escalated, reason: Some(reason.to_owned()) }
    }
}

/// What a tree needs to be reaped after its broker is gone. Persisted before
/// work starts; a PID alone is never enough to signal it later.
///
/// `identity` carries the root's kernel identity when its owner could read one at spawn (`ProcessIdentity::native`, macOS): a restarted
/// owner then requires it of the process at `pid` before it signals anything. Without it (Linux, which has no kernel identity that
/// outlives its owner, and records written before it existed) the root is matched on `pid` and start time, read from the same kernel
/// reference that then signals it; the record is never trusted on its own.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PersistedTree {
    pub pid: u32,
    /// Unix process group (equal to the session leader pid). `None` on Windows.
    pub process_group_id: Option<u32>,
    pub identity: ProcessIdentity,
    pub uid: Option<u32>,
    pub session_id: Option<u32>,
}

/// How the child's stdin is connected.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum StdinMode {
    Null,
    Piped,
}

/// The START gate of a tree spawned with [`ContainedProcess::spawn_gated`].
///
/// The program does not run until [`StartGate::release`] is called. Dropping the
/// gate without releasing it stops the held child, and the program never runs. The
/// broker releases only after the tree's identity and ownership are persisted, so a
/// tree the broker never recorded never runs.
///
/// Unix: the held child is `/bin/sh`, which blocks reading one line from an
/// inherited pipe before it `exec`s the program; a dropped gate closes the pipe and
/// the shell exits 125. Windows: the child is created suspended and assigned to its
/// Job Objects; the gate holds its primary thread, `release` resumes it, and a gate
/// dropped unreleased terminates the job and the child.
#[cfg(unix)]
#[derive(Debug)]
pub struct StartGate {
    writer: OwnedFd,
}

/// Windows: see the Unix documentation for the gate's contract.
#[cfg(windows)]
#[derive(Debug)]
pub struct StartGate {
    /// The suspended primary thread. Taken by a successful resume.
    thread: Option<std::os::windows::io::OwnedHandle>,
    process: crate::ProcessHandle,
    job: Option<crate::JobHandle>,
    released: bool,
}

impl StartGate {
    /// Lets the held program run. Call only after the tree's identity is recorded.
    #[cfg(unix)]
    pub fn release(self) -> io::Result<()> {
        std::fs::File::from(self.writer).write_all(b"\n")
    }

    /// Resumes the held child. A resume that fails leaves the child suspended and this gate unreleased, so dropping it
    /// here terminates the child and its job; the error is returned.
    #[cfg(windows)]
    pub fn release(mut self) -> io::Result<()> {
        let thread = self.thread.take().ok_or_else(|| io::Error::other("start gate has no held thread"))?;
        crate::process_windows::resume_held(&thread)?;
        self.released = true;
        Ok(())
    }
}

#[cfg(windows)]
impl Drop for StartGate {
    fn drop(&mut self) {
        if !self.released {
            // The child was never resumed, so no user code ran and no descendant exists: ending the job and the leader is
            // the whole cleanup. The owner's own drop or terminate confirms the reap.
            let _ = crate::process_windows::terminate(&self.process, self.job.as_ref(), 1, Some(std::time::Instant::now() + Duration::from_secs(2)));
        }
    }
}

/// A spawned, contained process tree owned by this process.
///
/// Dropping it terminates the tree immediately (rustright-process's default for
/// owned children). Use [`ContainedProcess::terminate`] to get a verified outcome.
#[derive(Debug)]
pub struct ContainedProcess {
    child: OwnedChild,
    identity: ProcessIdentity,
    #[cfg(unix)]
    final_reap: Option<ReapReport>,
    #[cfg(target_os = "macos")]
    sampler: crate::macos::TreeSampler,
    final_resources: Option<Value>,
    /// The tree was handed to a successor (`release_to_successor`): dropping or terminating this owner leaves it running.
    released: bool,
}

#[cfg(unix)]
impl Drop for ContainedProcess {
    fn drop(&mut self) {
        if self.released {
            // Handed to a successor broker: the tree is no longer this owner's to stop.
            return;
        }
        // A failed whole-tree proof keeps caller-owned durable fences intact. Drop
        // still stops exact native targets & hands direct-child reaping off if needed.
        let _ = self.terminate_tree(Duration::from_millis(50));
        self.child.release_tree_root_after_drop();
    }
}

/// The first argument of a disclaiming trampoline call: `<trampoline> --disclaim-exec <program> <args>`.
pub const DISCLAIM_EXEC_FLAG: &str = "--disclaim-exec";

static DISCLAIM_TRAMPOLINE: std::sync::OnceLock<std::path::PathBuf> = std::sync::OnceLock::new();

/// Sets the executable that answers [`DISCLAIM_EXEC_FLAG`] (see `macos::exec_disclaimed`). Unset by
/// default; gated spawns then run `/bin/sh` directly. Only the first call has an effect.
pub fn set_disclaim_trampoline(path: std::path::PathBuf) {
    let _ = DISCLAIM_TRAMPOLINE.set(path);
}

#[cfg(unix)]
fn disclaim_trampoline() -> Option<std::path::PathBuf> {
    if cfg!(target_os = "macos") {
        DISCLAIM_TRAMPOLINE.get().cloned()
    } else {
        None
    }
}

impl ContainedProcess {
    /// Spawns `command` contained: a new session and process group on Unix,
    /// a kill-on-close Job Object assigned before resume on Windows.
    /// Stdout and stderr are piped.
    pub fn spawn(command: OwnedCommand, stdin: StdinMode) -> io::Result<Self> {
        Self::spawn_classified(command, stdin).map_err(SpawnFailure::into_io_error)
    }

    /// [`ContainedProcess::spawn`] with the failure classified (see [`SpawnFailure`]).
    pub fn spawn_classified(mut command: OwnedCommand, stdin: StdinMode) -> Result<Self, SpawnFailure> {
        #[cfg(unix)]
        command.unix_containment(UnixContainment::Session);
        let stdin_stdio = match stdin {
            StdinMode::Null => Stdio::null(),
            StdinMode::Piped => Stdio::piped(),
        };
        let target = command.command_mut();
        target.stdin(stdin_stdio);
        target.stdout(Stdio::piped());
        target.stderr(Stdio::piped());
        #[cfg(unix)]
        let mut child = command.spawn_classified(false, false, None)?;
        #[cfg(not(unix))]
        let child = command.spawn_classified(false, false, None)?;
        #[cfg(unix)]
        child.retain_tree_root().map_err(|error| SpawnFailure::created(error, false, true))?;
        let pid = child.id();
        #[cfg(unix)]
        let root = child.with_tree_root(|root| root.tree_root()).map_err(|error| SpawnFailure::created(error, false, true))?;
        // The start time and the kernel identity come from the one process reference the census captured.
        #[cfg(unix)]
        let identity = ProcessIdentity { pid, start_time_ms: Some(root.start_us / 1_000), native: native_identity_of(&root) };
        #[cfg(not(unix))]
        let identity = process_identity(pid);
        Ok(Self {
            child,
            identity,
            #[cfg(unix)]
            final_reap: None,
            #[cfg(target_os = "macos")]
            sampler: crate::macos::TreeSampler::new(pid),
            final_resources: None,
            released: false,
        })
    }

    /// Spawns `command` contained, as [`ContainedProcess::spawn`] does, but holds
    /// the program at a START gate until the returned [`StartGate`] is released.
    /// The tree's identity can be read and persisted before it runs.
    ///
    /// Unix: the program runs through `/bin/sh`, which waits for the gate and
    /// then execs it. This is not a `pre_exec` wait because `Command::spawn`
    /// returns only after exec, so a blocking pre-exec hook would deadlock the
    /// caller. The program, arguments, working directory and explicitly set
    /// environment of `command` are carried over. The environment is always
    /// cleared first, so variables inherited from this process are not passed on.
    pub fn spawn_gated(command: OwnedCommand, stdin: StdinMode) -> io::Result<(Self, StartGate)> {
        Self::spawn_gated_classified(command, stdin).map_err(SpawnFailure::into_io_error)
    }

    /// [`ContainedProcess::spawn_gated`] with the failure classified. The program runs only after the gate is released,
    /// so no failure here may have run it: [`SpawnFailure::never_ran`] reports whether nothing was created or the held
    /// child is confirmed gone.
    #[cfg(unix)]
    pub fn spawn_gated_classified(mut command: OwnedCommand, stdin: StdinMode) -> Result<(Self, StartGate), SpawnFailure> {
        let (program, args, cwd, envs) = {
            let target = command.command_mut();
            (
                target.get_program().to_os_string(),
                target.get_args().map(OsStr::to_os_string).collect::<Vec<_>>(),
                target.get_current_dir().map(Path::to_path_buf),
                target.get_envs().filter_map(|(key, value)| Some((key.to_os_string(), value?.to_os_string()))).collect::<Vec<_>>(),
            )
        };
        ensure_executable(&program)?;
        let (read_end, write_end) = cloexec_pipe()?;
        let gate_fd = read_end.as_raw_fd();
        if gate_fd < 3 {
            return Err(io::Error::other("start gate descriptor collides with stdio").into());
        }
        // macOS: through the disclaiming trampoline when one is set, so the job, not the app that started
        // this process, is responsible for what it does (Local Network and other privacy prompts).
        let trampoline = disclaim_trampoline();
        let mut gated = OwnedCommand::new(trampoline.as_deref().unwrap_or(Path::new("/bin/sh")));
        {
            let shell = gated.command_mut();
            if trampoline.is_some() {
                shell.arg(DISCLAIM_EXEC_FLAG).arg("/bin/sh");
            }
            shell.arg("-c").arg(gate_script(gate_fd)).arg(&program).args(&args).env_clear().envs(envs);
            if let Some(dir) = cwd {
                shell.current_dir(dir);
            }
        }
        // Only the gate's read end and the descriptors the caller named (the compile-token pool's pipe) cross exec. The write end stays
        // close-on-exec, so the child sees end of file as soon as the broker lets go of it.
        let mut inherited = command.take_inherited_handles();
        inherited.push(gate_fd);
        gated.inherit_handles_only(inherited);
        // The child is the gate shell, not the program: a failure after it exists never ran the program.
        let contained = Self::spawn_classified(gated, stdin).map_err(SpawnFailure::held)?;
        drop(read_end);
        Ok((contained, StartGate { writer: write_end }))
    }

    /// Windows: the child is created suspended, assigned to its Job Objects, and returned still suspended. The returned
    /// [`StartGate`] resumes it; a gate dropped without release terminates the job and the child, which never ran.
    #[cfg(windows)]
    pub fn spawn_gated_classified(mut command: OwnedCommand, stdin: StdinMode) -> Result<(Self, StartGate), SpawnFailure> {
        command.hold_suspended();
        // The child is created suspended: a failure after it exists never ran the program.
        let mut contained = Self::spawn_classified(command, stdin).map_err(SpawnFailure::held)?;
        match contained.hold_gate() {
            Ok(gate) => Ok((contained, gate)),
            Err(error) => {
                // The child is suspended and cannot be gated: stop it and say whether its death was confirmed.
                let confirmed = matches!(contained.child.terminate_tree_bounded(Duration::from_secs(5)), Ok(ReapOutcome::Exited(_)));
                Err(SpawnFailure::created(error, confirmed, false))
            }
        }
    }

    /// Windows: the gate over this suspended child.
    #[cfg(windows)]
    fn hold_gate(&mut self) -> io::Result<StartGate> {
        let thread = self.child.child().suspended_thread()?;
        let process = self.child.process_handle()?;
        let job = self.child.job().map(crate::JobHandle::try_clone).transpose()?;
        Ok(StartGate { thread: Some(thread), process, job, released: false })
    }

    pub fn pid(&self) -> u32 {
        self.child.id()
    }

    pub fn identity(&self) -> ProcessIdentity {
        self.identity
    }

    /// The contained root remains unreaped while tree cleanup is pending. Every
    /// wait/try_wait, including handle clones, returns observed cached exit status;
    /// only verified tree cleanup performs the final root reap.
    pub fn child_mut(&mut self) -> &mut OwnedChild {
        &mut self.child
    }

    pub fn wait_timeout(&mut self, timeout: Duration) -> io::Result<Option<ExitStatus>> {
        self.child.wait_timeout(timeout)
    }

    /// Hands the tree to a successor owner (a broker taking over at a cutover, BROKER-CONTRACT interface item 22). From here neither `terminate` nor
    /// dropping this owner stops the tree, and it survives this process's exit: on Windows the Job Object's kill-on-close is switched off (closing the
    /// handle at exit would otherwise kill the tree); on Unix the tree is a session of its own and only this owner's drop stopped it. The successor
    /// reaps it from the persisted record (`reap_persisted`). Output pipes this owner holds close when it exits.
    pub fn release_to_successor(&mut self) -> io::Result<()> {
        self.child.release_to_successor()?;
        self.released = true;
        Ok(())
    }

    /// Takes a tree back after `release_to_successor` (the successor failed and the handover was resumed): kill-on-close and the stop on drop apply again.
    pub fn reclaim_from_successor(&mut self) -> io::Result<()> {
        self.child.reclaim_from_successor()?;
        self.released = false;
        Ok(())
    }

    /// Whether the tree was handed to a successor and not taken back.
    pub fn is_released(&self) -> bool {
        self.released
    }

    /// Record to persist before work starts, so the tree can be reaped after a restart.
    pub fn persisted(&self) -> PersistedTree {
        persisted_for(self.pid(), self.identity)
    }

    /// Signals native targets from a root-protected ownership census. Numeric
    /// group IDs alone never authorize a signal.
    #[cfg(unix)]
    pub fn signal_tree(&mut self, signal: i32) -> io::Result<()> {
        let pgid = self.pid();
        // The child lock is held only to read the anchor. The root is retained, so nothing reaps it and its pid cannot pass to another
        // process while the census runs without the lock.
        let anchor = self.child.with_tree_root(|root| root.tree_root())?;
        let scope = Scope { uid: anchor.uid, session: pgid };
        let ops = AnchoredOs::owner(&Os, anchor);
        let found = survey(&ops, pgid, scope).map_err(io::Error::other)?;
        signal_each(&ops, &found.owned, signal).map_err(io::Error::other)
    }

    /// Terminates the tree: TERM, `grace`, then KILL. `Reaped` only when the
    /// direct child is reaped and no member of the tree remains. Resource
    /// telemetry is captured before the signals and finalised after the reap, once: a later call (the exit waiter stops the tree's
    /// remainder, then the owner stops it again) keeps the first figures, taken while the tree still existed.
    pub fn terminate(&mut self, grace: Duration) -> ReapReport {
        if self.released {
            // Never stops a tree that was handed to a successor; the report keeps the caller's ownership record.
            return ReapReport::pending("released-to-successor", false);
        }
        let first = self.final_resources.is_none();
        if first {
            let _ = self.sample_resources();
        }
        let report = self.terminate_tree(grace);
        if first {
            self.final_resources = Some(self.finish_resources());
        }
        report
    }

    /// Current tree resources (macOS: summed physical footprint and CPU).
    pub fn sample_resources(&mut self) -> Value {
        self.sample_platform()
    }

    /// The snapshot captured by [`ContainedProcess::terminate`], or `UNAVAILABLE`
    /// if the tree was never finalised.
    pub fn final_resources(&self) -> Value {
        self.final_resources.clone().unwrap_or_else(|| json!({"status": "UNAVAILABLE", "reason": "process-resources-final-sample-unavailable"}))
    }

    #[cfg(unix)]
    fn terminate_tree(&mut self, grace: Duration) -> ReapReport {
        if let Some(report) = &self.final_reap {
            return report.clone();
        }
        let pgid = self.pid();
        // The child lock is held only to read the anchor and, at the end, to reap the root. In between the stop polls for the whole grace
        // and must not hold it: the root is retained, so nothing else can reap it and release its pid meanwhile, and a wait, a kill or a
        // drop on another thread keeps its own deadline.
        let report = match self.child.with_tree_root(|root| root.tree_root()) {
            Err(_) => ReapReport::pending("process-tree-root-unverified", false),
            Ok(anchor) => {
                let scope = Scope { uid: anchor.uid, session: pgid };
                let ops = AnchoredOs::owner(&Os, anchor);
                // This owner spawned the tree and holds its root, so the stop is complete when every process of the owned scope is gone. The
                // cross-restart rule for a possible escaped descendant does not apply: an unrelated same-user process that merely started
                // after the root is no evidence about this tree.
                match reap_scoped(&ops, pgid, scope, grace) {
                    Ok(reaped) => match self.child.with_tree_root(|root| root.finish_tree_root()) {
                        Ok(Some(_)) => reaped.report(),
                        _ => ReapReport::pending("launcher-close-unobserved", reaped.escalated),
                    },
                    Err((reason, escalated)) => ReapReport::pending(&reason, escalated),
                }
            }
        };
        if report.is_complete() {
            self.final_reap = Some(report.clone());
        }
        report
    }

    #[cfg(windows)]
    fn terminate_tree(&mut self, grace: Duration) -> ReapReport {
        // TerminateJobObject is immediate and forceful, so there is no graceful
        // stage. The job is still swept after a clean exit; that sweep is not an
        // escalation. Only a root that was still running needed force. The job
        // handle is private to rustright-process, so survivors of an exited root
        // are swept silently and cannot be counted here.
        let root_was_live = !matches!(self.child.try_wait(), Ok(Some(_)));
        let escalated = windows_reap_escalated(root_was_live);
        match self.child.terminate_tree_bounded_with_options(grace, TerminationOptions::default()) {
            Ok(ReapOutcome::Exited(_)) => ReapReport::verified(escalated),
            Ok(ReapOutcome::TimedOut) => ReapReport::pending("process-still-live", true),
            Err(_) => ReapReport::pending("process-termination-failed", true),
        }
    }

    #[cfg(target_os = "macos")]
    fn sample_platform(&mut self) -> Value {
        match self.sampler.sample() {
            Ok(value) => value,
            Err(error) => json!({
                "status": "ERROR",
                "reason": "process-resources-query-failed",
                "error": error.to_string(),
            }),
        }
    }

    /// Windows: the tree's Job Object accounting (CPU of every process that ever ran in it, counts, peak committed memory). A child with no retained job
    /// (a detached or uncontained spawn) reads as unavailable with that reason, never as zero (GB-81).
    #[cfg(windows)]
    fn sample_platform(&mut self) -> Value {
        match self.child.job() {
            Some(job) => crate::resource_telemetry::safe_resource_snapshot(Ok(job.resource_snapshot())),
            None => json!({"status": "UNAVAILABLE", "reason": "process-resources-no-job-object"}),
        }
    }

    #[cfg(not(any(target_os = "macos", windows)))]
    fn sample_platform(&mut self) -> Value {
        json!({"status": "UNAVAILABLE", "reason": "process-resources-platform-unsupported"})
    }

    #[cfg(target_os = "macos")]
    fn finish_resources(&mut self) -> Value {
        self.sampler.finalize()
    }

    #[cfg(not(target_os = "macos"))]
    fn finish_resources(&mut self) -> Value {
        json!({"status": "UNAVAILABLE", "reason": "process-resources-platform-unsupported"})
    }
}

/// Shell gate: block until one line arrives on the inherited descriptor (exit 125
/// on end of file, meaning the broker dropped the gate), close it, then exec the
/// program. `$0` is the program and `$@` its arguments.
#[cfg(unix)]
fn gate_script(fd: RawFd) -> String {
    // dash (`/bin/sh` on Debian and Ubuntu, GitHub's ubuntu runners included) takes one-digit descriptors only in a
    // redirection: `<&12` is "Bad fd number" there and the job never starts. A higher descriptor is read through
    // `/dev/fd` and stays open in the program (dash cannot close it either); it is the read end of the start pipe,
    // whose write end the broker closes once the gate opens.
    if fd <= 9 {
        format!("read -r _rk_start <&{fd} || exit 125; exec {fd}<&-; exec \"$0\" \"$@\"")
    } else {
        format!("read -r _rk_start < /dev/fd/{fd} || exit 125; exec \"$0\" \"$@\"")
    }
}

/// A program path with a slash must already be executable. Failing here keeps a
/// missing program a synchronous spawn error, as with an ungated spawn. Bare names
/// are resolved by the shell after the gate opens.
#[cfg(unix)]
fn ensure_executable(program: &OsStr) -> io::Result<()> {
    if !program.as_bytes().contains(&b'/') {
        return Ok(());
    }
    let path = CString::new(program.as_bytes()).map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "program path contains NUL"))?;
    // SAFETY: `path` is a valid NUL-terminated string that lives across the call.
    if unsafe { libc::access(path.as_ptr(), libc::X_OK) } == 0 {
        Ok(())
    } else {
        Err(io::Error::last_os_error())
    }
}

/// A pipe whose ends are both close-on-exec, so no unrelated child inherits them.
#[cfg(unix)]
fn cloexec_pipe() -> io::Result<(OwnedFd, OwnedFd)> {
    let mut fds: [RawFd; 2] = [-1, -1];
    // SAFETY: `fds` has room for the two descriptors that pipe writes.
    #[cfg(target_os = "linux")]
    let status = unsafe { libc::pipe2(fds.as_mut_ptr(), libc::O_CLOEXEC) };
    #[cfg(not(target_os = "linux"))]
    let status = unsafe { libc::pipe(fds.as_mut_ptr()) };
    if status != 0 {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: pipe returned two fresh descriptors that nothing else owns.
    let read_end = unsafe { OwnedFd::from_raw_fd(fds[0]) };
    let write_end = unsafe { OwnedFd::from_raw_fd(fds[1]) };
    #[cfg(not(target_os = "linux"))]
    for fd in [read_end.as_raw_fd(), write_end.as_raw_fd()] {
        // SAFETY: both descriptors are open and owned by this function.
        if unsafe { libc::fcntl(fd, libc::F_SETFD, libc::FD_CLOEXEC) } != 0 {
            return Err(io::Error::last_os_error());
        }
    }
    Ok((read_end, write_end))
}

#[cfg(unix)]
fn persisted_for(pid: u32, identity: ProcessIdentity) -> PersistedTree {
    // SAFETY: getuid has no preconditions.
    let uid = unsafe { libc::getuid() };
    PersistedTree { pid, process_group_id: Some(pid), identity, uid: Some(uid), session_id: Some(pid) }
}

#[cfg(windows)]
fn persisted_for(pid: u32, identity: ProcessIdentity) -> PersistedTree {
    PersistedTree { pid, process_group_id: None, identity, uid: None, session_id: None }
}

/// Cross-restart reap of a tree this process did not spawn. The recorded
/// identity is verified before anything is signalled, so a reused PID is never
/// touched.
pub fn reap_persisted(record: &PersistedTree, grace: Duration) -> ReapReport {
    reap_persisted_platform(record, grace)
}

/// The kernel identity of a captured root, on the platforms that have one that outlives its owner.
#[cfg(unix)]
fn native_identity_of(root: &Member) -> Option<rustright_core::NativeIdentity> {
    #[cfg(target_os = "macos")]
    {
        let target = root.target.as_ref()?;
        let boot_identity = crate::boot_identity()?;
        Some(rustright_core::NativeIdentity::Macos { boot_identity, unique_id: target.unique_id })
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = root;
        None
    }
}

/// Whether the live process behind `target` is the process `recorded` was read from. A record from another platform never matches.
#[cfg(unix)]
fn native_identity_matches(recorded: &rustright_core::NativeIdentity, target: &NativeTarget) -> bool {
    match recorded {
        #[cfg(target_os = "macos")]
        rustright_core::NativeIdentity::Macos { boot_identity, unique_id } => Some(*boot_identity) == crate::boot_identity() && *unique_id == target.unique_id,
        #[cfg(not(target_os = "macos"))]
        rustright_core::NativeIdentity::Macos { .. } => {
            let _ = target;
            false
        }
    }
}

/// Unix cross-restart reap. The recorded root is captured first and everything after is bound to that capture: the census is anchored
/// on it, every signal goes through a native target captured with the facts it was chosen by, and the identity checks are made on the
/// capture itself, never on a second read of the pid that could name another process. A restarted Linux owner has no descriptor from
/// before the restart, and a record may carry no kernel identity at all, so the recorded start time is always required of the capture;
/// when the record carries a kernel identity (macOS) that is required too.
#[cfg(unix)]
fn reap_persisted_platform(record: &PersistedTree, grace: Duration) -> ReapReport {
    let (uid, session, pgid) = match persisted_scope(record) {
        Ok(scope) => scope,
        Err(report) => return report,
    };
    let root = match Os.member(record.pid) {
        Ok(Some(root)) => root,
        // The root is gone (a crash or a reboot). Its group and session are still surveyed and reaped: a pid is not reused while its group or
        // session exists, so whatever the census finds there is the job's own. Without the root there is no lineage to exclude escapees by
        // (every later session leader of the user would count), so escape exclusion is off here; a descendant that left by `setsid` is
        // found by the callers' job-marker survivor scans, the residual BROKER-CONTRACT BR11 accepts on macOS.
        Ok(None) => {
            return match reap_scoped(&Os, pgid, Scope { uid, session }, grace) {
                Ok(reaped) => reaped.report(),
                Err((reason, escalated)) => ReapReport::pending(&reason, escalated),
            };
        }
        Err(_) => return ReapReport::pending("process-tree-root-unverified", false),
    };
    let Some(target) = &root.target else {
        return ReapReport::pending("process-tree-root-unverified", false);
    };
    if let Some(recorded) = &record.identity.native {
        if !native_identity_matches(recorded, target) {
            return ReapReport::pending("process-tree-native-identity-mismatch", false);
        }
    }
    let leads_its_own_tree = root.session == root.pid && root.pgid == root.pid;
    let matches_record = record.identity.pid == record.pid && record.uid == Some(root.uid) && record.session_id == Some(root.pid) && record.process_group_id == Some(root.pid);
    if !leads_its_own_tree || !matches_record {
        return ReapReport::pending("process-group-ownership-ambiguous", false);
    }
    let started_ms = root.start_us / 1_000;
    let observe = |recorded: &ProcessIdentity| match recorded.start_time_ms {
        Some(start) if start == started_ms => IdentityState::Same,
        Some(_) => IdentityState::Reused,
        None => IdentityState::Unverifiable,
    };
    let ops = AnchoredOs::restarted(&Os, root);
    reap_persisted_with(&ops, record, grace, &observe)
}

#[cfg(windows)]
fn reap_persisted_platform(record: &PersistedTree, grace: Duration) -> ReapReport {
    crate::windows::reap_persisted(record, grace)
}

// ---------------------------------------------------------------------------
// Unix group reaping. Written against `GroupOps` so tests can run against fakes,
// while production uses the real libproc/procfs enumeration.
// ---------------------------------------------------------------------------

/// Ownership scope a persisted group must match exactly.
#[cfg(unix)]
#[derive(Debug, Clone, Copy)]
struct Scope {
    uid: u32,
    session: u32,
}

#[cfg(unix)]
fn enumeration_reason(error: &io::Error) -> &'static str {
    if error.kind() == io::ErrorKind::TimedOut {
        "process-group-enumeration-timeout"
    } else {
        "process-group-enumeration-unavailable"
    }
}

/// A numeric session census is meaningful only while its captured root exists: a pid names a session or a group only while a process holds
/// it, so once the root is gone a listing by that number could name a stranger. Every census is read between two checks that the root is
/// still the captured process, and every signal goes to a native target, never to a number.
#[cfg(unix)]
struct AnchoredOs<'a, O: GroupOps> {
    inner: &'a O,
    root: Member,
    /// A restarted owner is not the root's parent, so init reaps the root the moment this owner's own signal ends it. A live owner holds
    /// the root's exit status and never loses it, so for it a missing root means the anchor was lost.
    restarted: bool,
    /// The processes this owner signalled while the root still anchored the census, by pid and start.
    signalled: RefCell<HashSet<(u32, u64)>>,
    /// Set once a restarted owner finds its root gone after it signalled: the stop it began has ended the root.
    root_gone: Cell<bool>,
}

#[cfg(unix)]
impl<'a, O: GroupOps> AnchoredOs<'a, O> {
    /// The owner that spawned the tree and holds its root.
    fn owner(inner: &'a O, root: Member) -> Self {
        Self { inner, root, restarted: false, signalled: RefCell::new(HashSet::new()), root_gone: Cell::new(false) }
    }

    /// A restarted owner reaping a recorded tree it did not spawn.
    fn restarted(inner: &'a O, root: Member) -> Self {
        Self { inner, root, restarted: true, signalled: RefCell::new(HashSet::new()), root_gone: Cell::new(false) }
    }

    fn verify(&self) -> io::Result<()> {
        let target = self.root.target.as_ref().ok_or_else(|| io::Error::other("process-tree-root-unverified"))?;
        if target.present(self.root.pid)? {
            return Ok(());
        }
        // A root that left on its own, before this owner signalled anything, takes the anchor with it. One that left after this restarted owner
        // signalled is the expected end of the stop: the census goes on, and from then on only a process this owner already signalled under
        // the anchor is signalled again (see `signal_member`).
        if self.restarted && !self.signalled.borrow().is_empty() {
            self.root_gone.set(true);
            return Ok(());
        }
        Err(io::Error::other("process-tree-root-gone"))
    }

    fn census(&self, read: impl FnOnce() -> io::Result<Vec<Member>>) -> io::Result<Vec<Member>> {
        self.verify()?;
        let rows = read()?;
        self.verify()?;
        Ok(rows)
    }
}

#[cfg(unix)]
impl<O: GroupOps> GroupOps for AnchoredOs<'_, O> {
    fn signal_member(&self, member: &Member, signal: i32) -> io::Result<()> {
        let known = (member.pid, member.start_us);
        if self.root_gone.get() {
            if !self.signalled.borrow().contains(&known) {
                // Without the root a numeric listing can no longer tell this process from a stranger that took a recycled session or group
                // id, so it is not signalled. The census that follows still lists it, and the stop is then reported as not complete.
                return Ok(());
            }
        } else {
            self.signalled.borrow_mut().insert(known);
        }
        self.inner.signal_member(member, signal)
    }

    fn members(&self, pgid: u32) -> io::Result<Vec<Member>> {
        self.census(|| self.inner.members(pgid))
    }

    fn session_members(&self, session: u32, uid: u32) -> io::Result<Vec<Member>> {
        self.census(|| self.inner.session_members(session, uid))
    }

    fn user_members(&self, uid: u32) -> io::Result<Vec<Member>> {
        self.census(|| self.inner.user_members(uid))
    }

    fn member(&self, pid: u32) -> io::Result<Option<Member>> {
        self.inner.member(pid)
    }

    fn own_pid(&self) -> u32 {
        self.inner.own_pid()
    }
}

#[cfg(unix)]
fn session_enumeration_reason(error: &io::Error) -> &'static str {
    if error.kind() == io::ErrorKind::TimedOut {
        "process-session-enumeration-timeout"
    } else {
        "process-session-enumeration-unavailable"
    }
}

#[cfg(unix)]
fn user_enumeration_reason(error: &io::Error) -> &'static str {
    if error.kind() == io::ErrorKind::TimedOut {
        "process-user-enumeration-timeout"
    } else {
        "process-user-enumeration-unavailable"
    }
}

/// What one census of the recorded ownership scope found.
#[cfg(unix)]
struct Survey {
    /// Live (non-zombie) processes that are the tree's: the recorded group, the recorded session, and every same-user process whose
    /// parent chain leads to one of those (a descendant that moved group, session or both while its parent still lives is still its
    /// parent's child). Ownership of each is established by session or by birth lineage, never by user id alone.
    owned: Vec<Member>,
}

/// The full recorded ownership scope: every process of the recorded session owned by the recorded uid (a descendant that
/// only moved to a process group of its own is still in the session and is still the tree's), the recorded group, and every
/// same-user process descended from either through live parent links (a descendant that started its own session while its
/// parent still lives). Any row of the group outside the scope makes ownership ambiguous. Each listing is fallible: an
/// unreadable, partial or failed enumeration is an error, never an empty scope. Identity of a member is its session and uid,
/// or its birth lineage: a session id stays reserved while any member lives, and a process cannot join an existing session,
/// so an unrelated process is never in the session scope; the root's recorded identity is checked before this runs. This
/// process is never part of the scope it reaps. Zombies are excluded after the checks.
///
/// A session census alone cannot prove that no descendant left the session: one whose parent has exited is unreachable by any of
/// the above. That descendant is the callers' marker scan's to find (birth lineage and the kernel coalition, `lineage.rs`). The census
/// once also listed every same-user process that leads a session, or whose leader is gone, born after the root, as a possible escape;
/// on macOS that is nearly every process of the account, so no proof was ever complete and a restarted broker stayed closed (GB-105).
/// That rule is removed.
#[cfg(unix)]
fn survey<O: GroupOps>(ops: &O, pgid: u32, scope: Scope) -> Result<Survey, &'static str> {
    let group = ops.members(pgid).map_err(|error| enumeration_reason(&error))?;
    if group.iter().any(|row| row.uid != scope.uid || row.session != scope.session) {
        return Err("process-group-ownership-ambiguous");
    }
    let session = ops.session_members(scope.session, scope.uid).map_err(|error| session_enumeration_reason(&error))?;
    if session.iter().any(|row| row.uid != scope.uid || row.session != scope.session) {
        return Err("process-session-enumeration-inconsistent");
    }
    let user = ops.user_members(scope.uid).map_err(|error| user_enumeration_reason(&error))?;
    let mut owned: std::collections::HashSet<u32> = group.iter().chain(session.iter()).map(|row| row.pid).collect();
    // Grow to a fixed point: each pass adds the children of what is already owned.
    loop {
        let before = owned.len();
        for row in user.iter().filter(|row| row.uid == scope.uid) {
            if owned.contains(&row.ppid) {
                let parent = group.iter().chain(session.iter()).chain(user.iter()).find(|parent| parent.pid == row.ppid).ok_or("process-parent-identity-unverified")?;
                if parent.start_us > row.start_us {
                    continue;
                }
                // A stale numeric PPID cannot attach a replacement's children to
                // a parent that has already left this protected census.
                if let Some(target) = &parent.target {
                    if !target.present(parent.pid).map_err(|_| "process-parent-identity-unverified")? {
                        continue;
                    }
                }
                owned.insert(row.pid);
            }
        }
        if owned.len() == before {
            break;
        }
    }
    if owned.contains(&ops.own_pid()) {
        // Signalling the scope would signal the reaper itself.
        return Err("process-tree-contains-reaper");
    }
    let mut seen = std::collections::HashSet::new();
    let members =
        group.into_iter().chain(session).chain(user.into_iter().filter(|row| row.uid == scope.uid && owned.contains(&row.pid))).filter(|row| seen.insert(row.pid)).filter(|row| !row.zombie).collect();
    Ok(Survey { owned: members })
}

#[cfg(unix)]
fn signal_each<O: GroupOps>(ops: &O, members: &[Member], signal: i32) -> Result<(), &'static str> {
    for member in members {
        if member.start_us == 0 {
            return Err("process-member-identity-unreadable");
        }
        match ops.signal_member(member, signal) {
            Ok(()) => {}
            Err(error) => match error.raw_os_error() {
                Some(libc::ESRCH) => {}
                Some(libc::EPERM) => return Err("process-group-signal-permission-denied"),
                _ if error.to_string() == "process-member-identity-unverified" => return Err("process-member-identity-unverified"),
                _ => return Err("process-group-signal-failed"),
            },
        }
    }
    Ok(())
}

/// Whether `reason` is a failed read of the census (a listing that errored or timed out), as opposed to something the census read and found
/// wrong (an ambiguous or inconsistent scope, a parent that cannot be verified). Only the first kind is worth reading again.
#[cfg(unix)]
fn is_transient_census_failure(reason: &str) -> bool {
    reason.ends_with("-enumeration-timeout") || reason.ends_with("-enumeration-unavailable")
}

/// One census, read again after a short backoff when a listing failed to read. `attempts` keeps the most reads any one census needed (1: none
/// was retried). An answer the census did read is never retried, and a census that still fails after [`CENSUS_ATTEMPTS`] reads is the failure of
/// the last one: a tree is never declared gone from a census that did not succeed.
#[cfg(unix)]
fn survey_retrying<O: GroupOps>(ops: &O, pgid: u32, scope: Scope, attempts: &Cell<u32>) -> Result<Survey, &'static str> {
    let mut reads = 0u32;
    loop {
        reads += 1;
        attempts.set(attempts.get().max(reads));
        match survey(ops, pgid, scope) {
            Err(reason) if reads < CENSUS_ATTEMPTS && is_transient_census_failure(reason) => std::thread::sleep(CENSUS_BACKOFF * reads),
            answer => return answer,
        }
    }
}

/// Polls the census until the owned scope is empty or `timeout` passes; the last census is returned either way.
#[cfg(unix)]
fn survey_until_gone<O: GroupOps>(ops: &O, pgid: u32, scope: Scope, timeout: Duration, attempts: &Cell<u32>) -> Result<Survey, &'static str> {
    let deadline = Instant::now() + timeout;
    loop {
        let found = survey_retrying(ops, pgid, scope, attempts)?;
        if found.owned.is_empty() {
            return Ok(found);
        }
        let now = Instant::now();
        if now >= deadline {
            return Ok(found);
        }
        std::thread::sleep(POLL.min(deadline - now));
    }
}

/// How a scoped reap ends without a complete proof: the reason, and whether the stop had escalated to KILL.
#[cfg(unix)]
type Refusal = (String, bool);

#[cfg(unix)]
fn refuse(reason: &str, escalated: bool) -> Refusal {
    (reason.to_owned(), escalated)
}

/// What a scoped reap that proved the tree gone did: whether it had to escalate to KILL, and the most reads any one census needed.
#[cfg(unix)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Reaped {
    escalated: bool,
    attempts: u32,
}

#[cfg(unix)]
impl Reaped {
    /// The report of a proof made after a census had to be read again: it says so, since the receipt is the only record of it.
    fn report(self) -> ReapReport {
        let mut report = ReapReport::verified(self.escalated);
        if self.attempts > 1 {
            report.reason = Some(format!("census-retried:attempts={}", self.attempts));
        }
        report
    }
}

/// Returns `Ok(Reaped)` when every owned process is verified gone, or `Err((reason, escalated))`. The caller's lock on the root is not needed: the census is anchored on the root itself. A census
/// that fails to read is read again ([`survey_retrying`]); when it never succeeds the reason ends in `:census-attempts=<n>`.
#[cfg(unix)]
fn reap_scoped<O: GroupOps>(ops: &O, pgid: u32, scope: Scope, grace: Duration) -> Result<Reaped, Refusal> {
    let attempts = Cell::new(0u32);
    let refused = |reason: &str, escalated: bool| {
        let reads = attempts.get();
        if reads > 1 && is_transient_census_failure(reason) {
            refuse(&format!("{reason}:census-attempts={reads}"), escalated)
        } else {
            refuse(reason, escalated)
        }
    };
    let done = |escalated: bool| Reaped { escalated, attempts: attempts.get().max(1) };
    let first = survey_retrying(ops, pgid, scope, &attempts).map_err(|reason| refused(reason, false))?;
    if first.owned.is_empty() {
        return Ok(done(false));
    }
    signal_each(ops, &first.owned, SIGTERM).map_err(|reason| refused(reason, false))?;
    let after_term = survey_until_gone(ops, pgid, scope, grace, &attempts).map_err(|reason| refused(reason, false))?;
    if after_term.owned.is_empty() {
        return Ok(done(false));
    }
    signal_each(ops, &after_term.owned, SIGKILL).map_err(|reason| refused(reason, true))?;
    let after_kill = survey_until_gone(ops, pgid, scope, grace, &attempts).map_err(|reason| refused(reason, true))?;
    if after_kill.owned.is_empty() {
        return Ok(done(true));
    }
    Err(refuse("process-group-still-live", true))
}

/// The scope a persisted record names, or the report that says it names none.
#[cfg(unix)]
fn persisted_scope(record: &PersistedTree) -> Result<(u32, u32, u32), ReapReport> {
    let (Some(uid), Some(session)) = (record.uid, record.session_id) else {
        return Err(ReapReport::pending("process-group-scope-missing", false));
    };
    let pgid = record.process_group_id.unwrap_or(record.pid);
    // Pid 0 and 1 are never a job's session or group; a scope built on them would span unrelated processes.
    if pgid < 2 || session < 2 {
        return Err(ReapReport::pending("process-group-scope-missing", false));
    }
    Ok((uid, session, pgid))
}

/// Unix cross-restart reap. The order is scope check, identity check, then
/// enumeration and signalling. A reused identity is refused before any group
/// is read. The report is a complete owned-tree proof ([`ReapReport::is_complete`]) only after every owned process
/// (session, group and live lineage) is verified gone; a failed or partial enumeration or an ambiguous scope is UNKNOWN, never
/// empty success.
///
/// No escape-candidate rule applies (GB-105, removed since): a broker restarted while a job's root was still alive named unrelated
/// processes of the account as possible descendants and stayed closed until restarted again (measured on the Mac on 17 November with
/// `tools/rehearse_crash.py`). A descendant that left the session is found by the callers' marker scan, which uses birth lineage and the
/// kernel coalition (`lineage.rs`); what that scan cannot see is the residual BROKER-CONTRACT BR11 accepts.
#[cfg(unix)]
pub(crate) fn reap_persisted_with<O: GroupOps>(ops: &O, record: &PersistedTree, grace: Duration, observe: &dyn Fn(&ProcessIdentity) -> IdentityState) -> ReapReport {
    let (uid, session, pgid) = match persisted_scope(record) {
        Ok(scope) => scope,
        Err(report) => return report,
    };
    match observe(&record.identity) {
        // A gone root's group and session can still hold members: they are surveyed and reaped below like a live root's. A pid is not
        // reused while its group or session exists, so no member of the job's tree can survive a reused root, and none is scanned for.
        IdentityState::Same | IdentityState::Gone => {}
        IdentityState::Reused => return ReapReport::verified(false),
        IdentityState::Unverifiable => return ReapReport::pending("process-tree-root-unverified", false),
    }
    match reap_scoped(ops, pgid, Scope { uid, session }, grace) {
        Ok(reaped) => reaped.report(),
        Err((reason, escalated)) => ReapReport::pending(&reason, escalated),
    }
}

#[cfg(all(test, unix))]
mod census_retry_tests {
    use super::*;
    use std::sync::atomic::{AtomicU32, Ordering};

    /// A scripted census: the first `fail_session` session listings fail with `kind`, every later one (and every group and user listing)
    /// reads an empty tree. `session_calls` counts the session listings made.
    struct Scripted {
        fail_session: u32,
        kind: io::ErrorKind,
        session_calls: AtomicU32,
        members_calls: AtomicU32,
        ambiguous_group: bool,
    }

    impl Scripted {
        fn new(fail_session: u32, kind: io::ErrorKind) -> Self {
            Self { fail_session, kind, session_calls: AtomicU32::new(0), members_calls: AtomicU32::new(0), ambiguous_group: false }
        }
    }

    impl GroupOps for Scripted {
        fn members(&self, pgid: u32) -> io::Result<Vec<Member>> {
            self.members_calls.fetch_add(1, Ordering::SeqCst);
            if self.ambiguous_group {
                // A group member of another session: ownership is ambiguous, which the census read and found wrong.
                return Ok(vec![Member { pid: pgid + 1, ppid: 1, pgid, session: pgid + 100, uid: 501, zombie: false, start_us: 1, target: None }]);
            }
            Ok(Vec::new())
        }
        fn session_members(&self, _session: u32, _uid: u32) -> io::Result<Vec<Member>> {
            let call = self.session_calls.fetch_add(1, Ordering::SeqCst) + 1;
            if call <= self.fail_session {
                return Err(io::Error::new(self.kind, "scripted listing failure"));
            }
            Ok(Vec::new())
        }
        fn user_members(&self, _uid: u32) -> io::Result<Vec<Member>> {
            Ok(Vec::new())
        }
        fn member(&self, _pid: u32) -> io::Result<Option<Member>> {
            Ok(None)
        }
        fn own_pid(&self) -> u32 {
            u32::MAX - 1
        }
    }

    fn reap(ops: &Scripted) -> Result<Reaped, Refusal> {
        reap_scoped(ops, 4242, Scope { uid: 501, session: 4242 }, Duration::from_millis(10))
    }

    #[test]
    fn a_failed_session_census_is_read_again_and_a_later_success_is_reaped() {
        let ops = Scripted::new(2, io::ErrorKind::Other);
        let reaped = reap(&ops).expect("the third read succeeds and shows the session empty");
        assert_eq!(reaped, Reaped { escalated: false, attempts: 3 });
        assert_eq!(ops.session_calls.load(Ordering::SeqCst), 3);
        let report = reaped.report();
        assert!(report.is_complete());
        assert_eq!(report.reason.as_deref(), Some("census-retried:attempts=3"));
    }

    #[test]
    fn a_census_that_reads_first_time_records_no_retry() {
        let ops = Scripted::new(0, io::ErrorKind::Other);
        let reaped = reap(&ops).unwrap();
        assert_eq!(reaped.attempts, 1);
        assert_eq!(reaped.report(), ReapReport::verified(false));
    }

    #[test]
    fn a_census_that_never_succeeds_is_pending_with_its_attempts_never_gone() {
        let ops = Scripted::new(u32::MAX, io::ErrorKind::Other);
        let (reason, escalated) = reap(&ops).expect_err("no successful census, so no proof");
        assert_eq!(reason, format!("process-session-enumeration-unavailable:census-attempts={CENSUS_ATTEMPTS}"));
        assert!(!escalated);
        assert_eq!(ops.session_calls.load(Ordering::SeqCst), CENSUS_ATTEMPTS);
        let report = ReapReport::pending(&reason, escalated);
        assert!(report.is_unknown() && !report.is_complete());
    }

    #[test]
    fn a_timed_out_census_is_retried_and_keeps_its_timeout_reason() {
        let ops = Scripted::new(u32::MAX, io::ErrorKind::TimedOut);
        let (reason, _) = reap(&ops).expect_err("still timing out");
        assert_eq!(reason, format!("process-session-enumeration-timeout:census-attempts={CENSUS_ATTEMPTS}"));
        assert_eq!(ops.session_calls.load(Ordering::SeqCst), CENSUS_ATTEMPTS);
    }

    /// A restarted owner's census: the tree's own group and session are empty, and the account has one other process that leads a
    /// session of its own and was born after the root (a launchd service, another job's root).
    struct WithStranger;

    impl GroupOps for WithStranger {
        fn members(&self, _pgid: u32) -> io::Result<Vec<Member>> {
            Ok(Vec::new())
        }
        fn session_members(&self, _session: u32, _uid: u32) -> io::Result<Vec<Member>> {
            Ok(Vec::new())
        }
        fn user_members(&self, _uid: u32) -> io::Result<Vec<Member>> {
            Ok(vec![Member { pid: 9000, ppid: 1, pgid: 9000, session: 9000, uid: 501, zombie: false, start_us: 2_000_000_000, target: None }])
        }
        fn member(&self, _pid: u32) -> io::Result<Option<Member>> {
            Ok(None)
        }
        fn own_pid(&self) -> u32 {
            u32::MAX - 1
        }
    }

    #[test]
    fn a_restarted_owner_does_not_take_an_unrelated_later_session_leader_for_the_trees_descendant() {
        let record =
            PersistedTree { pid: 4242, process_group_id: Some(4242), identity: ProcessIdentity { pid: 4242, start_time_ms: Some(1_000_000), native: None }, uid: Some(501), session_id: Some(4242) };
        // An empty owned tree is a complete proof; the later session leader is not the tree's.
        let report = reap_persisted_with(&WithStranger, &record, Duration::from_millis(10), &|_| IdentityState::Same);
        assert!(report.is_complete(), "{report:?}");
        assert_eq!(report, ReapReport::verified(false));
    }

    #[test]
    fn a_census_answer_that_was_read_and_is_wrong_is_never_retried() {
        let mut ops = Scripted::new(0, io::ErrorKind::Other);
        ops.ambiguous_group = true;
        let (reason, _) = reap(&ops).expect_err("ambiguous ownership");
        assert_eq!(reason, "process-group-ownership-ambiguous");
        assert_eq!(ops.members_calls.load(Ordering::SeqCst), 1);
    }
}
