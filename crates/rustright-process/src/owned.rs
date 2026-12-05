use crate::process_handle::{lock_child, ProcessHandle};
#[cfg(unix)]
use crate::unix_child::{LeaderState, SignalOutcome, SignalTarget};
use std::{
    ffi::OsStr,
    io,
    num::NonZeroU32,
    process::{ChildStderr, ChildStdin, ChildStdout, Command, ExitStatus},
    sync::{Arc, Mutex, MutexGuard},
    thread,
    time::{Duration, Instant, SystemTime},
};
#[cfg(unix)]
type PlatformChild = crate::unix_child::UnixChild;
#[cfg(windows)]
type PlatformChild = crate::spawn_windows::WindowsChild;

#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub enum JobAssignmentMode {
    #[default]
    Strict,
    BestEffort,
}

#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub enum UnixContainment {
    #[default]
    ProcessGroup,
    Session,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct TerminationOptions {
    /// Send TERM immediately on Unix, then KILL after this tree-wide grace.
    pub grace: Duration,
    /// Passed to TerminateJobObject/TerminateProcess on Windows.
    pub windows_exit_code: u32,
}
impl Default for TerminationOptions {
    fn default() -> Self {
        Self { grace: Duration::ZERO, windows_exit_code: 1 }
    }
}
impl TerminationOptions {
    pub fn with_grace(mut self, grace: Duration) -> Self {
        self.grace = grace;
        self
    }
    pub fn with_windows_exit_code(mut self, code: u32) -> Self {
        self.windows_exit_code = code;
        self
    }
}

/// Every failed assignment in a best-effort Windows spawn is retained.
#[derive(Debug)]
pub struct JobAssignmentFailure {
    pub stage: &'static str,
    pub error: io::Error,
}
impl JobAssignmentFailure {
    pub fn raw_os_error(&self) -> Option<i32> {
        self.error.raw_os_error()
    }
}

/// Borrowed OS handle/fd value; keep it valid until spawn returns.
#[cfg(windows)]
pub type RawHandleOrFd = std::os::windows::io::RawHandle;
#[cfg(unix)]
pub type RawHandleOrFd = std::os::fd::RawFd;
#[cfg(windows)]
type InheritedValue = usize;
#[cfg(unix)]
type InheritedValue = RawHandleOrFd;

#[derive(Debug)]
pub struct OwnedCommand {
    command: Command,
    windows_hidden: bool,
    caller_job: CallerJob,
    job_assignment: JobAssignmentMode,
    unix_containment: UnixContainment,
    kill_on_parent_exit: bool,
    // None preserves the existing unbounded partial-spawn reap.
    partial_spawn_cleanup_timeout: Option<Duration>,
    inherited_handles: Option<Vec<InheritedValue>>,
    #[cfg(windows)]
    windows_spawn_config: Option<crate::WindowsSpawnConfig>,
    #[cfg(windows)]
    windows_spawn_config_auto: bool,
    env_cleared: bool,
    // Windows only: leave the contained child suspended after its jobs are assigned; a START gate resumes it.
    #[cfg(windows)]
    hold_suspended: bool,
    // Windows only: lower the suspended child's token to Low integrity before it runs (`write_confine`).
    #[cfg(windows)]
    low_integrity: bool,
}
#[cfg(windows)]
type CallerJob = Option<std::os::windows::io::OwnedHandle>;
#[cfg(not(windows))]
type CallerJob = Option<std::convert::Infallible>;

impl OwnedCommand {
    pub fn new(program: impl AsRef<OsStr>) -> Self {
        let mut std_command = Command::new(program);
        rustright_core::spawn::windowless(&mut std_command);
        let command = Self::from_command(std_command);
        #[cfg(windows)]
        let command = {
            let mut command = command;
            // Only a fresh Command has known inherited stdio/environment defaults. The
            // config is marked auto, and `command_mut` clears it.
            command.windows_spawn_config = Some(crate::WindowsSpawnConfig::default());
            command.windows_spawn_config_auto = true;
            command
        };
        command
    }
    /// GUI/service children are hidden on Windows by default. A wrapped `Command` may carry
    /// stdio, environment and raw-argument settings this crate cannot read back, so on
    /// Windows an allowlisted spawn (`inherit_handles_only`) from `from_command` requires an
    /// explicit `windows_spawn_config`. The crate never widens what a child inherits by
    /// default.
    pub fn from_command(command: Command) -> Self {
        Self {
            command,
            windows_hidden: true,
            caller_job: None,
            job_assignment: JobAssignmentMode::Strict,
            unix_containment: UnixContainment::ProcessGroup,
            kill_on_parent_exit: false,
            partial_spawn_cleanup_timeout: None,
            inherited_handles: None,
            #[cfg(windows)]
            windows_spawn_config: None,
            #[cfg(windows)]
            windows_spawn_config_auto: false,
            env_cleared: false,
            #[cfg(windows)]
            hold_suspended: false,
            #[cfg(windows)]
            low_integrity: false,
        }
    }
    /// Windows: return the child still suspended, with its jobs assigned, instead of resuming it. Only the START gate
    /// of a gated contained spawn does this.
    #[cfg(windows)]
    pub(crate) fn hold_suspended(&mut self) -> &mut Self {
        self.hold_suspended = true;
        self
    }
    /// Windows: run the child, and everything it starts, at Low integrity, so it can write only where a Low label allows
    /// ([`crate::write_confine`]). The token is lowered while the child is suspended, before it has run; a token that cannot be
    /// lowered fails the spawn. Rejected (`InvalidInput`) for a detached spawn.
    #[cfg(windows)]
    pub fn low_integrity(&mut self) -> &mut Self {
        self.low_integrity = true;
        self
    }
    pub fn command_mut(&mut self) -> &mut Command {
        #[cfg(windows)]
        if self.windows_spawn_config_auto {
            // A mutable std Command can change settings with no stable getter.
            self.windows_spawn_config = None;
        }
        &mut self.command
    }
    /// Inherit only these handles/fds plus configured stdio; values stay caller-owned.
    pub fn inherit_handles_only(&mut self, handles: impl IntoIterator<Item = RawHandleOrFd>) -> &mut Self {
        #[cfg(windows)]
        let handles = handles.into_iter().map(|handle| handle as usize).collect();
        #[cfg(unix)]
        let handles = handles.into_iter().collect();
        self.inherited_handles = Some(handles);
        self
    }
    /// The handles/fds [`Self::inherit_handles_only`] named, taken out of this command (empty when none were named), so a wrapper
    /// that spawns another command in its place can carry them over.
    #[cfg(unix)]
    pub fn take_inherited_handles(&mut self) -> Vec<RawHandleOrFd> {
        self.inherited_handles.take().unwrap_or_default()
    }
    /// Supply opaque stdio/environment/raw-arg settings for native allowlisted spawns.
    /// Required after from_command/command_mut when inherit_handles_only is set.
    /// Ordinary std spawns ignore it; fresh new() Commands have known defaults.
    #[cfg(windows)]
    pub fn windows_spawn_config(&mut self, config: crate::WindowsSpawnConfig) -> &mut Self {
        self.windows_spawn_config = Some(config);
        self.windows_spawn_config_auto = false;
        self
    }
    /// Clear environment, then copy only named variables set in this process.
    pub fn env_allowlist<I, S>(&mut self, keys: I) -> &mut Self
    where
        I: IntoIterator<Item = S>,
        S: AsRef<OsStr>,
    {
        let kept: Vec<_> = keys.into_iter().filter_map(|k| std::env::var_os(k.as_ref()).map(|v| (k.as_ref().to_os_string(), v))).collect();
        self.command.env_clear();
        self.env_cleared = true;
        for (k, v) in kept {
            self.command.env(k, v);
        }
        self
    }
    /// [`Self::env_allowlist`] over [`DEFAULT_ENV_ALLOWLIST`] plus `extra` (a consumer's own
    /// variables, for instance a model-cache location). Call it once: like `env_allowlist` it
    /// starts from an empty environment, so a second call drops what the first kept.
    pub fn env_allowlist_with_defaults<I, S>(&mut self, extra: I) -> &mut Self
    where
        I: IntoIterator<Item = S>,
        S: AsRef<OsStr>,
    {
        let keys: Vec<std::ffi::OsString> = DEFAULT_ENV_ALLOWLIST.iter().map(std::ffi::OsString::from).chain(extra.into_iter().map(|k| k.as_ref().to_os_string())).collect();
        self.env_allowlist(keys)
    }
    /// True once [`Self::env_allowlist`] (or `env_allowlist_with_defaults`) cleared the inherited
    /// environment on this command. A `Command` that was cleared with `env_clear` directly, or
    /// wrapped by `from_command` after it was cleared, reads `false`: the state is not observable
    /// from `std::process::Command`.
    pub fn env_is_cleared(&self) -> bool {
        self.env_cleared
    }
    pub fn env_strip<I, S>(&mut self, keys: I) -> &mut Self
    where
        I: IntoIterator<Item = S>,
        S: AsRef<OsStr>,
    {
        for k in keys {
            self.command.env_remove(k);
        }
        self
    }
    /// Compatibility no-op: hidden is already the default.
    pub fn windows_hide(&mut self) -> &mut Self {
        self.windows_hidden = true;
        self
    }
    /// Duplicate caller job; assign before the empty nested RustRight job.
    #[cfg(windows)]
    pub fn windows_job(&mut self, job: std::os::windows::io::BorrowedHandle<'_>) -> io::Result<&mut Self> {
        self.caller_job = Some(job.try_clone_to_owned()?);
        Ok(self)
    }
    /// Ignored on Unix. BestEffort reports errors on OwnedChild.
    pub fn job_assignment_mode(&mut self, mode: JobAssignmentMode) -> &mut Self {
        self.job_assignment = mode;
        self
    }
    /// Ignored on Windows. Session runs setsid before exec.
    pub fn unix_containment(&mut self, mode: UnixContainment) -> &mut Self {
        self.unix_containment = mode;
        self
    }
    /// Opt-in, off by default. Linux only: the kernel sends `SIGTERM` to the direct child
    /// (`PR_SET_PDEATHSIG`) when the thread that spawned it exits, which includes this
    /// process dying without running cleanup (for example SIGKILL). The signal reaches the
    /// direct child only, never the rest of its group, it can be caught, and there is no
    /// `SIGKILL` escalation. It is keyed to the spawning *thread*, so spawn from a thread
    /// that lives as long as the child.
    ///
    /// Other Unix hosts, macOS included, have no parent-death primitive this crate relies on:
    /// the spawn fails with `ErrorKind::Unsupported` before anything is started, rather than
    /// run the child untied. Windows ignores the option because kill-on-close job objects
    /// already cover parent death. The job (`process_windows.rs`, `JobHandle::create`) sets only
    /// `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`: neither `JOB_OBJECT_LIMIT_BREAKAWAY_OK` nor
    /// `JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK` is set, so a contained process cannot break away
    /// (`CREATE_BREAKAWAY_FROM_JOB` fails for it); only a detached spawn requests it, outside any job.
    /// Rejected (`InvalidInput`) for detached spawns.
    pub fn kill_on_parent_exit(&mut self, enabled: bool) -> &mut Self {
        self.kill_on_parent_exit = enabled;
        self
    }
    /// Bound failed-spawn cleanup. Timed-out children go to a background reaper.
    pub fn partial_spawn_cleanup_timeout(&mut self, timeout: Duration) -> &mut Self {
        self.partial_spawn_cleanup_timeout = Some(timeout);
        self
    }
    pub fn spawn(self) -> io::Result<OwnedChild> {
        self.spawn_inner(false, false, None)
    }
    fn spawn_inner(self, detached: bool, fail_after_spawn: bool, captured_pid: Option<Arc<std::sync::atomic::AtomicU32>>) -> io::Result<OwnedChild> {
        self.spawn_classified(detached, fail_after_spawn, captured_pid).map_err(SpawnFailure::into_io_error)
    }
    /// [`Self::spawn_inner`] with the failure classified: whether an OS process was created, whether its cleanup is
    /// confirmed, and whether user code may have run (see [`SpawnFailure`]).
    pub(crate) fn spawn_classified(mut self, detached: bool, fail_after_spawn: bool, captured_pid: Option<Arc<std::sync::atomic::AtomicU32>>) -> Result<OwnedChild, SpawnFailure> {
        if detached && self.caller_job.is_some() {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "detached launch cannot join a caller job").into());
        }
        if detached && self.kill_on_parent_exit {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "kill_on_parent_exit cannot combine with a detached launch").into());
        }
        #[cfg(windows)]
        if detached && self.low_integrity {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, "a Low-integrity child cannot be detached: it is lowered while suspended").into());
        }
        #[cfg(all(unix, not(target_os = "linux")))]
        if self.kill_on_parent_exit {
            return Err(io::Error::new(io::ErrorKind::Unsupported, "kill_on_parent_exit is supported on Linux only").into());
        }
        #[cfg(unix)]
        {
            use std::os::unix::process::CommandExt;
            let session = detached || self.unix_containment == UnixContainment::Session;
            // macOS (rustright#189): with no allowlist every descriptor above 2 is still swept, so a pipe another thread is
            // creating at this moment cannot leak into this child.
            let inherited = self.inherited_handles.take().or_else(|| cfg!(target_os = "macos").then(Vec::new));
            let inheritance = inherited.map(crate::process_unix::Inheritance::new).transpose()?;
            // The supervisor's pid, read here and compared in the child (see `die_with_parent`).
            #[cfg(target_os = "linux")]
            let supervisor = self
                .kill_on_parent_exit
                // SAFETY: getpid has no preconditions.
                .then(|| unsafe { libc::getpid() });
            // Only async-signal-safe libc calls run between fork and exec.
            unsafe {
                self.command.pre_exec(move || {
                    let result = if session { libc::setsid() } else { libc::setpgid(0, 0) };
                    if result < 0 {
                        return Err(io::Error::last_os_error());
                    }
                    if let Some(inheritance) = &inheritance {
                        inheritance.apply()?;
                    }
                    #[cfg(target_os = "linux")]
                    if let Some(supervisor) = supervisor {
                        crate::process_unix::die_with_parent(supervisor)?;
                    }
                    Ok(())
                });
            }
        }
        #[cfg(windows)]
        crate::process_windows::configure(&mut self.command, detached, self.windows_hidden);
        #[cfg(unix)]
        let _ = (self.windows_hidden, self.job_assignment);
        #[cfg(windows)]
        let _ = (self.unix_containment, self.kill_on_parent_exit);
        let spawned_at = SystemTime::now();
        // Whether the program may have started. Unix starts it at exec; Windows creates the child suspended, so it starts
        // only at the resume below.
        #[cfg_attr(unix, allow(unused_mut))]
        let mut may_have_run = cfg!(unix);
        #[cfg(unix)]
        let child = {
            let mut child = crate::unix_child::UnixChild::new(self.command.spawn()?);
            // A child whose pid cannot be tied to it is stopped here, while the pid is
            // certainly still its own: no later signal could be proven to reach it.
            // The stop is not reported back, so the cleanup stays unconfirmed.
            child.require_identity().map_err(|error| SpawnFailure::created(error, false, may_have_run))?;
            child
        };
        #[cfg(windows)]
        let child: PlatformChild = match self.inherited_handles.as_deref() {
            None => {
                // An ordinary spawn inherits every inheritable handle. Held so it never runs
                // while an allowlisted spawn has private handles raised.
                let _spawning = crate::spawn_windows::spawn_guard();
                self.command.spawn()?.into()
            }
            Some(handles) => {
                let config = self
                    .windows_spawn_config
                    .take()
                    .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "allowlisted Windows spawn requires windows_spawn_config for opaque Command settings"))?;
                crate::spawn_windows::spawn_classified(&self.command, config, handles, detached, self.windows_hidden, self.env_cleared, self.partial_spawn_cleanup_timeout)?
            }
        };
        let pid = child.id();
        if let Some(captured) = captured_pid {
            captured.store(pid, std::sync::atomic::Ordering::SeqCst);
        }
        let child = Arc::new(Mutex::new(child));
        let handle = match ProcessHandle::new(&child, spawned_at) {
            Ok(handle) => handle,
            Err(error) => {
                let confirmed = cleanup_direct(child, self.partial_spawn_cleanup_timeout);
                return Err(SpawnFailure::created(error, confirmed, may_have_run));
            }
        };
        let mut partial = PartialChild {
            child: Some(OwnedChild {
                child,
                handle,
                pid,
                detached,
                terminate_on_drop: !detached,
                drop_reap_timeout: DEFAULT_DROP_REAP_TIMEOUT,
                tree_terminated: false,
                assignment_failures: Vec::new(),
                #[cfg(windows)]
                job: None,
            }),
            timeout: self.partial_spawn_cleanup_timeout,
        };
        // Still suspended: nothing has run, so a failure here never ran the program.
        #[cfg(windows)]
        if self.low_integrity {
            use std::os::windows::io::{AsHandle, AsRawHandle};
            let owned = partial.child.as_ref().expect("partial child is present");
            if let Err(error) = crate::write_confine::lower_to_low_integrity(owned.handle.as_handle().as_raw_handle() as _) {
                let confirmed = partial.abandon();
                return Err(SpawnFailure::created(error, confirmed, false));
            }
        }
        #[cfg(windows)]
        if !detached {
            let owned = partial.child.as_mut().expect("partial child is present");
            if let Err(error) = crate::process_windows::assign_jobs(&owned.handle, self.caller_job.take(), self.job_assignment, &mut owned.job, &mut owned.assignment_failures) {
                let confirmed = partial.abandon();
                return Err(SpawnFailure::created(error, confirmed, may_have_run));
            }
        }
        // A gated spawn returns the child still suspended, jobs assigned; its START gate resumes it.
        #[cfg(windows)]
        if !self.hold_suspended {
            let resumed = partial.child.as_ref().expect("partial child is present").child().resume(detached);
            if let Err(error) = resumed {
                // A failed resume left the thread suspended.
                let confirmed = partial.abandon();
                return Err(SpawnFailure::created(error, confirmed, may_have_run));
            }
            may_have_run = true;
        }
        if fail_after_spawn {
            let confirmed = partial.abandon();
            return Err(SpawnFailure::created(io::Error::other("injected post-spawn wrapping failure"), confirmed, may_have_run));
        }
        Ok(partial.child.take().expect("partial child is present"))
    }
}

/// A spawn that failed, and what is known about any process it created. Spawns that need the distinction (the broker's
/// gated start) read it; every other spawn path returns the plain [`io::Error`].
///
/// [`SpawnFailure::never_ran`] is true only when user code provably never ran: either no OS process was created, or one
/// was created but held (a Windows suspended child, a Unix START-gate shell) and is confirmed gone.
#[derive(Debug)]
pub struct SpawnFailure {
    source: io::Error,
    created: bool,
    cleanup_confirmed: bool,
    may_have_run: bool,
}
impl SpawnFailure {
    /// The OS created no process.
    pub fn never_created(source: io::Error) -> Self {
        Self { source, created: false, cleanup_confirmed: false, may_have_run: false }
    }
    /// A process was created. `cleanup_confirmed`: it was killed and reaped. `may_have_run`: the program may have started.
    pub(crate) fn created(source: io::Error, cleanup_confirmed: bool, may_have_run: bool) -> Self {
        Self { source, created: true, cleanup_confirmed, may_have_run }
    }
    /// The created process was only held at a START gate: the program never started.
    pub(crate) fn held(mut self) -> Self {
        self.may_have_run = false;
        self
    }
    /// An OS process was created before the failure.
    pub fn process_created(&self) -> bool {
        self.created
    }
    /// The created process was killed and reaped (false when none was created).
    pub fn cleanup_confirmed(&self) -> bool {
        self.cleanup_confirmed
    }
    /// The program may have started before the failure.
    pub fn may_have_run(&self) -> bool {
        self.may_have_run
    }
    /// User code provably never ran: nothing was created, or the held process is confirmed gone.
    pub fn never_ran(&self) -> bool {
        !self.may_have_run && (!self.created || self.cleanup_confirmed)
    }
    pub fn io_error(&self) -> &io::Error {
        &self.source
    }
    pub fn into_io_error(self) -> io::Error {
        self.source
    }
}
impl From<io::Error> for SpawnFailure {
    fn from(source: io::Error) -> Self {
        Self::never_created(source)
    }
}
impl std::fmt::Display for SpawnFailure {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        std::fmt::Display::fmt(&self.source, f)
    }
}
impl std::error::Error for SpawnFailure {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        Some(&self.source)
    }
}

/// How long `Drop` waits for a killed leader to be reaped before handing the reap to a
/// background thread.
pub const DEFAULT_DROP_REAP_TIMEOUT: Duration = Duration::from_secs(2);

pub const DEFAULT_ENV_ALLOWLIST: &[&str] = &[
    "PATH",
    "HOME",
    "USER",
    "LOGNAME",
    "LANG",
    "LC_ALL",
    "TMPDIR",
    "TEMP",
    "TMP",
    "SystemRoot",
    "SYSTEMROOT",
    "USERPROFILE",
    "APPDATA",
    "LOCALAPPDATA",
    "ProgramData",
    "COMSPEC",
    "PATHEXT",
    "XDG_DATA_HOME",
    "XDG_RUNTIME_DIR",
];

#[derive(Debug)]
pub struct OwnedChild {
    child: Arc<Mutex<PlatformChild>>,
    handle: ProcessHandle,
    // Captured before any wait can reap the direct child.
    pid: u32,
    detached: bool,
    terminate_on_drop: bool,
    drop_reap_timeout: Duration,
    tree_terminated: bool,
    assignment_failures: Vec<JobAssignmentFailure>,
    #[cfg(windows)]
    job: Option<crate::process_windows::JobHandle>,
}
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ReapOutcome {
    Exited(ExitStatus),
    TimedOut,
}
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum WaitOutcome {
    Exited(ExitStatus),
    Terminated(ExitStatus),
}

impl OwnedChild {
    /// Stops this owner from taking the tree down when it ends (a handover to a successor). Windows: the Job Object's kill-on-close is cleared before
    /// anything else changes, so a failure leaves the owner as it was. Unix: the owner's stop is `ContainedProcess`'s drop, which checks its own flag.
    pub(crate) fn release_to_successor(&mut self) -> io::Result<()> {
        #[cfg(windows)]
        {
            if let Some(job) = &self.job {
                job.set_kill_on_close(false)?;
            }
            self.terminate_on_drop = false;
        }
        Ok(())
    }

    /// Undoes `release_to_successor`.
    pub(crate) fn reclaim_from_successor(&mut self) -> io::Result<()> {
        #[cfg(windows)]
        {
            if let Some(job) = &self.job {
                job.set_kill_on_close(true)?;
            }
            self.terminate_on_drop = true;
        }
        Ok(())
    }

    #[cfg(unix)]
    pub(crate) fn retain_tree_root(&mut self) -> io::Result<()> {
        // Never fall back to ordinary numeric-group Drop if native capture fails.
        self.terminate_on_drop = false;
        let retained = lock_child(&self.child).retain_tree_root();
        if retained.is_err() {
            // Drop's kill is off and the leader is only waited on in the background, so the tree would keep running with no owner. The
            // leader is still this process's own, proven, unreaped child, so the numeric group kill is safe here, as in `PartialChild::abandon`.
            let _ = self.force_kill(1);
            self.reap_in_background();
        }
        retained
    }

    #[cfg(unix)]
    pub(crate) fn with_tree_root<R>(&self, act: impl FnOnce(&mut crate::unix_child::UnixChild) -> R) -> R {
        act(&mut lock_child(&self.child))
    }

    #[cfg(unix)]
    pub(crate) fn release_tree_root_after_drop(&mut self) {
        {
            let mut child = lock_child(&self.child);
            // Exact root stop remains safe when whole-tree proof is UNKNOWN.
            if let Ok(root) = child.tree_root() {
                if let Some(target) = root.target {
                    let _ = target.signal(root.pid, libc::SIGKILL);
                }
            }
            child.release_tree_root();
            drop(child.stdin.take());
        }
        if !matches!(self.handle.wait_timeout(self.drop_reap_timeout), Ok(Some(_))) {
            self.reap_in_background();
        }
    }

    pub fn id(&self) -> u32 {
        self.pid
    }
    /// Borrow child state, including stdio, wait and try_wait. Windows uses a
    /// native view with std pipe types for both spawn paths; Unix uses `UnixChild`, which
    /// has the same members and does not expose the std `Child`. Release this guard
    /// before another accessor or exit reader; it holds the shared reap lock.
    ///
    /// A contained tree retains its root: waits through this guard, the owner or
    /// a handle clone observe cached exit status until final tree cleanup reaps it.
    /// Ordinary Unix children preserve normal reaping waits.
    ///
    /// Unix: a `wait` or `try_wait` through the guard that reaps the leader permanently
    /// ends process-group signalling for this child, exactly like `OwnedChild::wait`.
    ///
    /// Unix: `wait` through the guard holds the shared lock until the child has exited, because
    /// the guard is the lock. A bounded wait on a `ProcessHandle` clone, `kill`,
    /// `terminate_tree` and `Drop` on other threads queue behind it and can exceed their own
    /// deadlines, as with `std::process::Child::wait` through this accessor in 0.3.3. Wait
    /// through `OwnedChild::wait`/`wait_timeout` or a `ProcessHandle` when anything else must
    /// stay live meanwhile. (Windows: `WindowsChild::wait` through the guard blocks in
    /// `WaitForSingleObject` while holding the lock, as in 0.3.3.)
    pub fn child(&self) -> MutexGuard<'_, PlatformChild> {
        lock_child(&self.child)
    }
    /// Runs `act` with the leader's pid while the leader is proven to be this child and
    /// unreaped, holding the shared lock so no reap can fall between the proof and `act`.
    /// Returns `Ok(None)` without calling `act` once the leader has been reaped or its pid no
    /// longer provably names it. For code that must signal by pid (a descendant sweep) and
    /// would otherwise act on a number that may have been recycled. The lock is held for as
    /// long as `act` runs (that is what keeps a reap out), so every other thread's wait,
    /// including a bounded one, is delayed by that long: keep `act` short, and never call back
    /// into this child from it. Windows has no recyclable-pid hazard here and always runs it.
    pub fn while_unreaped<R>(&self, act: impl FnOnce(u32) -> R) -> io::Result<Option<R>> {
        #[cfg(unix)]
        {
            let mut child = lock_child(&self.child);
            if child.leader_state()? == LeaderState::Reaped {
                return Ok(None);
            }
            Ok(Some(act(self.pid)))
        }
        #[cfg(windows)]
        Ok(Some(act(self.pid)))
    }
    pub fn take_stdin(&mut self) -> Option<ChildStdin> {
        self.child().stdin.take()
    }
    pub fn take_stdout(&mut self) -> Option<ChildStdout> {
        self.child().stdout.take()
    }
    pub fn take_stderr(&mut self) -> Option<ChildStderr> {
        self.child().stderr.take()
    }
    pub fn job_assignment_failures(&self) -> &[JobAssignmentFailure] {
        &self.assignment_failures
    }
    /// An independent exit reader. A monitor thread that only needs to learn that the leader
    /// exited should call [`ProcessHandle::wait_exited`], which does not reap; `wait` reaps, and
    /// on Unix that ends the owner's ability to signal descendants that outlive the leader.
    pub fn process_handle(&self) -> io::Result<ProcessHandle> {
        self.handle.try_clone()
    }
    pub fn creation_time(&self) -> Option<SystemTime> {
        self.handle.creation_time()
    }
    #[cfg(windows)]
    pub fn creation_time_ticks(&self) -> Option<u64> {
        self.handle.creation_time_ticks()
    }
    pub fn try_wait(&mut self) -> io::Result<Option<ExitStatus>> {
        // Through the handle so the reap also seals the process group's state.
        self.handle.try_wait()
    }
    // Preserve std Child::wait's stdin-close behavior. ProcessHandle performs
    // native blocking waits & keeps Unix reap results in std's shared cache.
    pub fn wait(&mut self) -> io::Result<ExitStatus> {
        drop(self.child().stdin.take());
        self.handle.wait()
    }
    pub fn wait_timeout(&mut self, timeout: Duration) -> io::Result<Option<ExitStatus>> {
        self.handle.wait_timeout(timeout)
    }
    /// The kill-on-close job this child runs in, observed with [`job_object_empty`](crate::job_object_empty). `None` for a
    /// child with no retained job (a detached or uncontained spawn).
    #[cfg(windows)]
    pub fn job(&self) -> Option<&crate::JobHandle> {
        self.job.as_ref()
    }
    /// Asks the tree to stop, waits up to `grace` for the leader, then forces the tree down.
    ///
    /// Unix: TERM goes to the group while the leader is still unreaped. If the leader exits
    /// within `grace` the result is `Exited`, but descendants that outlived it (or ignored
    /// TERM) are killed before the leader is reaped, while it still pins the group id. If it
    /// does not exit in time the whole group is killed and the result is `Terminated`.
    ///
    /// Windows: if the leader exits within `grace` the result is `Exited` with its status, but
    /// the retained job is terminated first, so descendants that outlived it do not survive.
    pub fn wait_or_kill(&mut self, grace: Duration) -> io::Result<WaitOutcome> {
        #[cfg(unix)]
        {
            if !self.tree_terminated {
                self.signal(libc::SIGTERM)?;
            }
            // Looks without reaping until the leader has exited or the grace has passed.
            if self.handle.wait_exited_timeout(grace)? {
                // Exited, not reaped yet: the zombie still pins the group id, so the
                // stragglers can be killed safely, and only then reaped. (If a handle clone
                // reaped it, the signal is a no-op, the cached status is returned and group
                // signalling is over.)
                self.force_kill(1)?;
                return self.wait().map(WaitOutcome::Exited);
            }
            self.terminate_tree().map(WaitOutcome::Terminated)
        }
        #[cfg(windows)]
        {
            if let Some(status) = self.wait_timeout(grace)? {
                // The leader left, but descendants may still be in the retained job (and hold
                // the pipes). Bring the job down before reporting; the leader's own status,
                // already collected, is what the caller gets.
                self.force_kill(1)?;
                return Ok(WaitOutcome::Exited(status));
            }
            self.terminate_tree().map(WaitOutcome::Terminated)
        }
    }
    /// Immediate forced termination, preserving the existing default.
    /// Windows: the retained job is signalled even after the parent was reaped.
    /// Unix: the group is signalled only while the leader is unreaped (see the type
    /// documentation); once any path has reaped it, only the reap result is returned.
    pub fn terminate_tree(&mut self) -> io::Result<ExitStatus> {
        self.force_kill(1)?;
        self.wait()
    }
    /// Unix: TERM now, tree-wide grace, then KILL, all while the leader is unreaped (an
    /// exited leader stays unreaped until this call reaps it, so descendants still receive
    /// the KILL). If another path already reaped the leader, nothing is signalled.
    /// Windows: immediately terminate retained job with supplied exit code.
    pub fn terminate_tree_with_options(&mut self, options: TerminationOptions) -> io::Result<ExitStatus> {
        self.start_termination(options)?;
        self.wait()
    }
    pub fn terminate_tree_bounded(&mut self, timeout: Duration) -> io::Result<ReapOutcome> {
        self.terminate_tree_bounded_with_options(timeout, TerminationOptions::default())
    }
    /// timeout covers grace plus reap; grace is clipped to timeout.
    ///
    /// One absolute deadline covers grace, kill, root reap and job emptiness: each step waits only for what is left of it,
    /// so a gap between steps never buys a fresh budget.
    ///
    /// Windows: `Exited` is reported only once the retained job holds no active process by that deadline, because
    /// `TerminateJobObject` is asynchronous and the root's exit alone does not show that its descendants are gone. A job not
    /// seen empty in time, or one that cannot be read, is `TimedOut`. A child with no retained job (detached or uncontained)
    /// has no tree to prove, so its leader's exit stands.
    pub fn terminate_tree_bounded_with_options(&mut self, timeout: Duration, mut options: TerminationOptions) -> io::Result<ReapOutcome> {
        let started = Instant::now();
        let deadline = deadline_after(started, timeout);
        options.grace = options.grace.min(timeout);
        self.start_termination_within(options, Some(deadline))?;
        let status = match self.wait_timeout(deadline.saturating_duration_since(Instant::now()))? {
            Some(status) => status,
            None => return Ok(ReapOutcome::TimedOut),
        };
        #[cfg(windows)]
        if self.job.as_ref().is_some_and(|job| crate::job_object_empty(job, deadline).is_err()) {
            return Ok(ReapOutcome::TimedOut);
        }
        Ok(ReapOutcome::Exited(status))
    }
    fn start_termination(&mut self, options: TerminationOptions) -> io::Result<()> {
        self.start_termination_within(options, None)
    }
    /// [`start_termination`](Self::start_termination) inside `deadline`: on Windows the wait for an exiting leader is clipped
    /// to what is left of it.
    fn start_termination_within(&mut self, options: TerminationOptions, deadline: Option<Instant>) -> io::Result<()> {
        #[cfg(unix)]
        if !self.tree_terminated {
            self.signal(libc::SIGTERM)?;
            // Stops waiting as soon as nothing but the exited, unreaped leader is left (or the
            // leader was reaped elsewhere, which ends signalling). The leader is not reaped
            // here: it must keep pinning the group id for the KILL below.
            self.await_tree(options.grace)?;
        }
        self.force_kill_within(options.windows_exit_code, deadline)
    }
    /// Waits, for at most `grace`, until the leader has exited and every other member of its
    /// group has too. The leader is observed without reaping it; then the group is listed
    /// every [`POLL_INTERVAL`](crate::exit_watch::POLL_INTERVAL) (the published 0.3.3 interval)
    /// until nothing but the leader is left. A group that cannot be listed is waited out for
    /// the rest of the grace in one timed sleep. Each listing takes the child lock briefly and
    /// releases it before the thread sleeps. Bounded by `grace` in every case.
    #[cfg(unix)]
    fn await_tree(&self, grace: Duration) -> io::Result<()> {
        use crate::{exit_watch::POLL_INTERVAL, unix_child::Members};
        let Some(deadline) = Instant::now().checked_add(grace) else {
            return Ok(());
        };
        let left = |deadline: Instant| deadline.saturating_duration_since(Instant::now());
        if !self.handle.wait_exited_timeout(left(deadline))? {
            return Ok(()); // the leader outlived the grace
        }
        if self.detached {
            return Ok(()); // a detached child owns only its direct pid
        }
        loop {
            match lock_child(&self.child).group_other_members()? {
                Members::Pids(pids) if pids.is_empty() => return Ok(()),
                Members::Pids(_) => {}
                Members::Unknown => return wait_out(left(deadline)),
            }
            let remaining = left(deadline);
            if remaining.is_zero() {
                return Ok(()); // the grace is over
            }
            thread::sleep(POLL_INTERVAL.min(remaining));
        }
    }
    /// Sends `signal` to the group (or, for a detached child, to the leader alone) while the
    /// leader is unreaped and proven. Takes the child lock for each attempt and releases it
    /// between attempts.
    #[cfg(unix)]
    fn signal(&self, signal: i32) -> io::Result<()> {
        // Detached children only own their direct pid. Under the child's lock, and only while
        // the leader is unreaped, so the id cannot have been recycled.
        let target = if self.detached { SignalTarget::Leader } else { SignalTarget::Group };
        let started = Instant::now();
        loop {
            let (outcome, watch) = {
                let mut child = lock_child(&self.child);
                (child.signal(target, signal)?, child.exit_watch())
            };
            if outcome != SignalOutcome::MidExit {
                return Ok(());
            }
            // macOS refused the group signal while its last members are mid-exit. The group is
            // gone once the exit completes: look again, for a bounded time, without the lock.
            let remaining = MID_EXIT_RETRY.saturating_sub(started.elapsed());
            if remaining.is_zero() {
                return Err(io::Error::from_raw_os_error(libc::EPERM));
            }
            watch.pause(remaining);
        }
    }
    fn force_kill(&mut self, code: u32) -> io::Result<()> {
        self.force_kill_within(code, None)
    }
    /// The kill. Windows: a leader already exiting when `TerminateProcess` refuses it is waited for at most two seconds, and
    /// never past `deadline`. Unix sends KILL and waits for nothing.
    fn force_kill_within(&mut self, code: u32, deadline: Option<Instant>) -> io::Result<()> {
        if self.tree_terminated {
            return Ok(());
        }
        #[cfg(unix)]
        {
            let _ = (code, deadline);
            self.signal(libc::SIGKILL)?;
        }
        #[cfg(windows)]
        crate::process_windows::terminate(&self.handle, self.job.as_ref(), code, deadline)?;
        self.tree_terminated = true;
        Ok(())
    }
}
impl OwnedChild {
    /// How long dropping this child waits for the killed leader to be reaped (default
    /// [`DEFAULT_DROP_REAP_TIMEOUT`]). `Drop` sends the kill at once and never waits longer than
    /// this: a leader that has not been reaped by then (it is in an uninterruptible state, for
    /// instance) is reaped later by a background thread on Unix, and on Windows the process
    /// handle is closed. `Duration::ZERO` means "do not wait". Does not affect
    /// [`terminate_tree`](Self::terminate_tree), which still waits for the reap.
    pub fn set_drop_reap_timeout(&mut self, timeout: Duration) -> &mut Self {
        self.drop_reap_timeout = timeout;
        self
    }
    /// The bound `Drop` applies to the reap.
    pub fn drop_reap_timeout(&self) -> Duration {
        self.drop_reap_timeout
    }
    /// Reaps the leader on a thread of its own, so an unbounded wait never blocks the caller.
    fn reap_in_background(&self) {
        #[cfg(unix)]
        if let Ok(reader) = self.handle.try_clone() {
            let _ = thread::Builder::new().name("rustright-drop-reap".into()).spawn(move || {
                let _ = reader.wait();
            });
        }
    }
}
impl Drop for OwnedChild {
    fn drop(&mut self) {
        if self.terminate_on_drop {
            // Bounded: the kill is sent at once, the reap is awaited for at most
            // `drop_reap_timeout`, and a child that has not been reaped by then is reaped by
            // a background thread. Dropping never waits on a process that will not die.
            if self.force_kill(1).is_ok() {
                drop(self.child().stdin.take());
                if !matches!(self.handle.wait_timeout(self.drop_reap_timeout), Ok(Some(_))) {
                    self.reap_in_background();
                }
            }
        } else if self.detached {
            #[cfg(unix)]
            {
                // Shared launch still needs eventual reaping. Close owner pipes
                // now; the reaper thread makes non-blocking looks and releases the child
                // lock between them, so exit readers and kills are not held behind it.
                {
                    let mut child = self.child();
                    drop(child.stdin.take());
                    drop(child.stdout.take());
                    drop(child.stderr.take());
                }
                if let Ok(reader) = self.handle.try_clone() {
                    let _ = thread::Builder::new().name("rustright-detached-reap".into()).spawn(move || {
                        let _ = reader.wait();
                    });
                }
            }
        }
    }
}

struct PartialChild {
    child: Option<OwnedChild>,
    timeout: Option<Duration>,
}
impl PartialChild {
    /// Kills and reaps the partial child; `true` when its death was confirmed (or there was none).
    fn abandon(&mut self) -> bool {
        let Some(mut child) = self.child.take() else {
            return true;
        };
        // Disable unbounded normal Drop before bounded cleanup.
        child.terminate_on_drop = false;
        let _ = child.force_kill(1);
        cleanup_direct(Arc::clone(&child.child), self.timeout)
    }
}
impl Drop for PartialChild {
    fn drop(&mut self) {
        self.abandon();
    }
}
/// How long a group signal that macOS refused with `EPERM` (the last members are mid-exit) is
/// retried before the refusal is reported.
#[cfg(unix)]
const MID_EXIT_RETRY: Duration = Duration::from_millis(300);

/// The rest of a grace for a group that cannot be listed. There is nothing to look at, so this
/// is one timed sleep, not a loop.
#[cfg(unix)]
fn wait_out(remaining: Duration) -> io::Result<()> {
    thread::sleep(remaining);
    Ok(())
}
/// `start + timeout`, clipped to a century out when `timeout` is too large for an `Instant`.
fn deadline_after(start: Instant, timeout: Duration) -> Instant {
    start.checked_add(timeout).unwrap_or_else(|| start + Duration::from_secs(100 * 365 * 24 * 60 * 60))
}

/// Stops and reaps a child whose spawn failed after the process existed. Every caller passes
/// an `Arc` that nothing but the spawning thread holds (the partial `OwnedChild`, from which no
/// `ProcessHandle` was cloned and which no caller has seen, or a child that was never wrapped),
/// so no other thread can contend for its lock. That is why the two blocking-under-lock waits
/// below, the unbounded one and the `rustright-partial-reap` thread, cannot hold a deadline-
/// bearing caller back; both are what 0.3.3 did with `std::process::Child::wait`.
///
/// Returns whether the child was confirmed reaped.
pub(crate) fn cleanup_direct(child: Arc<Mutex<PlatformChild>>, timeout: Option<Duration>) -> bool {
    let _ = lock_child(&child).kill();
    let Some(timeout) = timeout else {
        // Unbounded by default, as before. Exclusive child: see above.
        return lock_child(&child).wait().is_ok();
    };
    #[cfg(unix)]
    {
        // Non-blocking looks, each under the lock and released at once, until the child is
        // reaped or the timeout passes. A killed child is gone within one hint or interval.
        let watch = lock_child(&child).exit_watch();
        let deadline = Instant::now().checked_add(timeout);
        if matches!(watch.wait_for(deadline, || lock_child(&child).try_wait()), Ok(Some(_))) {
            return true;
        }
    }
    #[cfg(windows)]
    {
        let started = Instant::now();
        loop {
            match lock_child(&child).try_wait() {
                Ok(Some(_)) => return true,
                Err(_) => break,
                Ok(None) => {}
            }
            if started.elapsed() >= timeout {
                break;
            }
            thread::sleep(Duration::from_millis(5).min(timeout.saturating_sub(started.elapsed())));
        }
    }
    // std Child does not reap on Drop. Transfer timed-out children to a waiter. This thread
    // holds the child's lock for the whole wait and is the only holder of the `Arc` (see
    // above), so nothing can queue behind it.
    let _ = thread::Builder::new().name("rustright-partial-reap".into()).spawn(move || {
        let _ = lock_child(&child).wait();
    });
    false
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct AdoptedProcess {
    pid: NonZeroU32,
}
impl AdoptedProcess {
    pub fn new(pid: NonZeroU32) -> Self {
        Self { pid }
    }
    pub fn id(&self) -> u32 {
        self.pid.get()
    }
    pub fn is_running(&self) -> io::Result<bool> {
        process_is_running(self.pid)
    }
}

#[cfg(windows)]
fn process_is_running(pid: NonZeroU32) -> io::Result<bool> {
    use windows::Win32::{
        Foundation::{CloseHandle, ERROR_INVALID_PARAMETER, WAIT_TIMEOUT},
        System::Threading::{OpenProcess, WaitForSingleObject, PROCESS_QUERY_LIMITED_INFORMATION, PROCESS_SYNCHRONIZE},
    };

    let handle = unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION | PROCESS_SYNCHRONIZE, false, pid.get()) };
    let handle = match handle {
        Ok(handle) => handle,
        Err(error) => {
            if error.code() == ERROR_INVALID_PARAMETER.to_hresult() {
                return Ok(false);
            }
            return Err(io::Error::other(error.to_string()));
        }
    };
    let wait = unsafe { WaitForSingleObject(handle, 0) };
    let close = unsafe { CloseHandle(handle) };
    close.map_err(|error| io::Error::other(error.to_string()))?;
    match wait.0 {
        0 => Ok(false),
        value if value == WAIT_TIMEOUT.0 => Ok(true),
        _ => Err(io::Error::last_os_error()),
    }
}

#[cfg(unix)]
fn process_is_running(pid: NonZeroU32) -> io::Result<bool> {
    let pid = i32::try_from(pid.get()).map_err(io::Error::other)?;
    loop {
        // SAFETY: signal 0 performs only existence and permission checks; nothing is sent.
        if unsafe { libc::kill(pid, 0) } == 0 {
            return Ok(true);
        }
        let error = io::Error::last_os_error();
        match error.raw_os_error() {
            Some(libc::EINTR) => continue,
            Some(libc::EPERM) => return Ok(true),
            Some(libc::ESRCH) => return Ok(false),
            _ => return Err(error),
        }
    }
}
