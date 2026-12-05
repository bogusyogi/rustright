use crate::{JobAssignmentFailure, JobAssignmentMode, ProcessHandle};
use std::{
    io,
    os::windows::{
        io::{AsHandle, AsRawHandle, FromRawHandle, OwnedHandle},
        process::CommandExt,
    },
    process::Command,
    time::{Duration, Instant},
};
use windows::Win32::{
    Foundation::HANDLE,
    System::{
        Diagnostics::ToolHelp::{CreateToolhelp32Snapshot, Thread32First, Thread32Next, TH32CS_SNAPTHREAD, THREADENTRY32},
        JobObjects::{
            AssignProcessToJobObject, CreateJobObjectW, JobObjectBasicAccountingInformation, JobObjectExtendedLimitInformation, QueryInformationJobObject, SetInformationJobObject, TerminateJobObject,
            JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, JOBOBJECT_EXTENDED_LIMIT_INFORMATION, JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
        },
        Threading::{OpenThread, ResumeThread, TerminateProcess, CREATE_BREAKAWAY_FROM_JOB, CREATE_NO_WINDOW, CREATE_SUSPENDED, THREAD_SUSPEND_RESUME},
    },
};

/// How long one emptiness look waits before the next one.
const EMPTY_POLL_INTERVAL: Duration = Duration::from_millis(10);

/// How long a termination waits for a leader that `TerminateProcess` refused because it is already exiting, when no deadline
/// is given.
const EXITING_LEADER_WAIT: Duration = Duration::from_secs(2);

fn raw(handle: &impl AsHandle) -> HANDLE {
    HANDLE(handle.as_handle().as_raw_handle() as _)
}

pub(crate) fn os_error(error: windows::core::Error) -> io::Error {
    // windows captures GetLastError before cleanup can overwrite it.
    // HRESULT_FROM_WIN32 retains the original error in its low 16 bits.
    let code = error.code().0 as u32;
    if code & 0xffff_0000 == 0x8007_0000 {
        io::Error::from_raw_os_error((code & 0xffff) as i32)
    } else {
        io::Error::other(error)
    }
}

fn own(handle: HANDLE) -> OwnedHandle {
    // Each successful Win32 creation returns one newly owned kernel handle.
    unsafe { OwnedHandle::from_raw_handle(handle.0 as _) }
}

pub(crate) fn configure(command: &mut Command, detached: bool, hidden: bool) {
    let mode = if detached { CREATE_BREAKAWAY_FROM_JOB } else { CREATE_SUSPENDED };
    let flags = if hidden { CREATE_NO_WINDOW | mode } else { mode };
    command.creation_flags(flags.0);
}

/// A kill-on-close Job Object that holds a contained child and its descendants. Closing its last handle kills whatever is
/// still in it. Observed through [`job_object_empty`].
#[derive(Debug)]
pub struct JobHandle(OwnedHandle);

/// The job still held an active process at the deadline, or could not be read: the reap is not confirmed.
#[derive(Debug, Clone, Copy, PartialEq, Eq, thiserror::Error)]
#[error("the job object still held active processes at the deadline, or could not be read")]
pub struct ReapTimeout;

impl JobHandle {
    /// A second handle to the same job, for an observer that outlives the spawning code (a snapshot lease's empty check).
    /// The job's kill-on-close fires only once every handle to it is closed.
    pub fn try_clone(&self) -> io::Result<Self> {
        Ok(Self(self.0.try_clone()?))
    }

    /// A kill-on-close job with no process in it.
    fn create() -> io::Result<Self> {
        let job = Self(own(unsafe { CreateJobObjectW(None, None) }.map_err(os_error)?));
        let mut limits = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
        limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        unsafe { SetInformationJobObject(raw(&job.0), JobObjectExtendedLimitInformation, &limits as *const _ as *const _, std::mem::size_of_val(&limits) as u32) }.map_err(os_error)?;
        Ok(job)
    }

    /// Switches the job's kill-on-close on or off. Off, closing the last handle leaves its processes running (a tree handed to a successor broker).
    pub(crate) fn set_kill_on_close(&self, on: bool) -> io::Result<()> {
        let mut limits = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
        if on {
            limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        }
        unsafe { SetInformationJobObject(raw(&self.0), JobObjectExtendedLimitInformation, &limits as *const _ as *const _, std::mem::size_of_val(&limits) as u32) }.map_err(os_error)
    }

    fn assign(process: &ProcessHandle) -> io::Result<Self> {
        let job = Self::create()?;
        unsafe { AssignProcessToJobObject(raw(&job.0), raw(process)) }.map_err(os_error)?;
        Ok(job)
    }

    /// The job's accounting now: CPU time of every process that ever ran in it (terminated ones included, so it only grows) and its process counts, as the
    /// `UNAVAILABLE`-or-`OK` resource snapshot the broker's stall watchdog reads (GB-81). A query error is `ERROR` with its reason, never a zero.
    pub fn resource_snapshot(&self) -> serde_json::Value {
        let mut accounting = JOBOBJECT_BASIC_ACCOUNTING_INFORMATION::default();
        let queried = unsafe {
            QueryInformationJobObject(
                Some(raw(&self.0)),
                JobObjectBasicAccountingInformation,
                (&mut accounting as *mut JOBOBJECT_BASIC_ACCOUNTING_INFORMATION).cast(),
                std::mem::size_of::<JOBOBJECT_BASIC_ACCOUNTING_INFORMATION>() as u32,
                None,
            )
        };
        match queried {
            Ok(()) => {
                crate::resource_telemetry::job_accounting_json(accounting.TotalUserTime, accounting.TotalKernelTime, accounting.ActiveProcesses, accounting.TotalProcesses, self.peak_committed_bytes())
            }
            Err(error) => serde_json::json!({ "status": "ERROR", "reason": "process-resources-query-failed", "error": os_error(error).to_string() }),
        }
    }

    /// The job's peak committed memory (`JobObjectExtendedLimitInformation.PeakJobMemoryUsed`), or 0 when it cannot be read (the CPU reading stands alone).
    fn peak_committed_bytes(&self) -> u64 {
        let mut limits = JOBOBJECT_EXTENDED_LIMIT_INFORMATION::default();
        let queried = unsafe {
            QueryInformationJobObject(
                Some(raw(&self.0)),
                JobObjectExtendedLimitInformation,
                (&mut limits as *mut JOBOBJECT_EXTENDED_LIMIT_INFORMATION).cast(),
                std::mem::size_of::<JOBOBJECT_EXTENDED_LIMIT_INFORMATION>() as u32,
                None,
            )
        };
        if queried.is_ok() {
            limits.PeakJobMemoryUsed as u64
        } else {
            0
        }
    }

    /// The active process count now (`JobObjectBasicAccountingInformation.ActiveProcesses`). A snapshot for observation only;
    /// a query error is returned, never read as empty.
    fn active_processes(&self) -> io::Result<u32> {
        let mut accounting = JOBOBJECT_BASIC_ACCOUNTING_INFORMATION::default();
        unsafe {
            QueryInformationJobObject(
                Some(raw(&self.0)),
                JobObjectBasicAccountingInformation,
                (&mut accounting as *mut JOBOBJECT_BASIC_ACCOUNTING_INFORMATION).cast(),
                std::mem::size_of::<JOBOBJECT_BASIC_ACCOUNTING_INFORMATION>() as u32,
                None,
            )
        }
        .map_err(os_error)?;
        Ok(accounting.ActiveProcesses)
    }
}

/// Waits, until the absolute `deadline`, for `job` to hold no active process. `Ok(())` only when a look that returned by
/// `deadline` saw none. A job still populated at the deadline, a job seen empty only after it (the last sleep may have overrun
/// it), and a look that failed all return [`ReapTimeout`]: nothing unproven is read as empty.
///
/// Job termination is asynchronous, so a leader's exit alone does not show that its descendants are gone; this is the check
/// for that.
pub fn job_object_empty(job: &JobHandle, deadline: Instant) -> Result<(), ReapTimeout> {
    loop {
        let active = job.active_processes().map_err(|_| ReapTimeout)?;
        let now = Instant::now();
        if active == 0 {
            return if now <= deadline { Ok(()) } else { Err(ReapTimeout) };
        }
        if now >= deadline {
            return Err(ReapTimeout);
        }
        std::thread::sleep(EMPTY_POLL_INTERVAL.min(deadline - now));
    }
}

fn assignment_result(result: io::Result<()>, mode: JobAssignmentMode, stage: &'static str, failures: &mut Vec<JobAssignmentFailure>) -> io::Result<()> {
    match result {
        Ok(()) => Ok(()),
        Err(error) if mode == JobAssignmentMode::BestEffort => {
            failures.push(JobAssignmentFailure { stage, error });
            Ok(())
        }
        Err(error) => Err(error),
    }
}

pub(crate) fn assign_jobs(
    process: &ProcessHandle,
    caller_job: Option<OwnedHandle>,
    mode: JobAssignmentMode,
    owned_job: &mut Option<JobHandle>,
    failures: &mut Vec<JobAssignmentFailure>,
) -> io::Result<()> {
    // Caller job precedes the empty nested job. No user code runs yet.
    if let Some(caller) = caller_job {
        assignment_result(unsafe { AssignProcessToJobObject(raw(&caller), raw(process)) }.map_err(os_error), mode, "caller job assignment", failures)?;
    }
    match JobHandle::assign(process) {
        Ok(job) => *owned_job = Some(job),
        Err(error) => assignment_result(Err(error), mode, "kill-on-close job setup/assignment", failures)?,
    }
    Ok(())
}

/// std closes the primary thread handle after CreateProcessW. The child is
/// still suspended, so its sole initial thread can be reopened safely by ID.
pub(crate) fn resume(pid: u32) -> io::Result<()> {
    let thread = open_primary_thread(pid)?;
    if unsafe { ResumeThread(raw(&thread)) } == u32::MAX {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

/// A handle to the sole initial thread of the suspended child `pid`, with the right to resume it.
pub(crate) fn open_primary_thread(pid: u32) -> io::Result<OwnedHandle> {
    let snapshot = own(unsafe { CreateToolhelp32Snapshot(TH32CS_SNAPTHREAD, 0) }.map_err(os_error)?);
    let mut entry = THREADENTRY32 { dwSize: std::mem::size_of::<THREADENTRY32>() as u32, ..Default::default() };
    unsafe { Thread32First(raw(&snapshot), &mut entry) }.map_err(os_error)?;
    loop {
        if entry.th32OwnerProcessID == pid {
            return Ok(own(unsafe { OpenThread(THREAD_SUSPEND_RESUME, false, entry.th32ThreadID) }.map_err(os_error)?));
        }
        if unsafe { Thread32Next(raw(&snapshot), &mut entry) }.is_err() {
            break;
        }
    }
    Err(io::Error::new(io::ErrorKind::NotFound, "suspended child's primary thread was not found"))
}

/// Resumes the held child's primary thread once. The thread must have been suspended exactly once (by `CREATE_SUSPENDED`):
/// any other previous suspend count means the child had already run, or is still suspended, and is an error.
pub(crate) fn resume_held(thread: &OwnedHandle) -> io::Result<()> {
    match unsafe { ResumeThread(raw(thread)) } {
        u32::MAX => Err(io::Error::last_os_error()),
        1 => Ok(()),
        previous => Err(io::Error::other(format!("held child's primary thread had suspend count {previous}, expected 1"))),
    }
}

/// Terminates the job (when there is one) and the leader. A leader that `TerminateProcess` refuses because it is already
/// exiting is waited for at most [`EXITING_LEADER_WAIT`], and never past `deadline` when there is one, so a bounded
/// termination passes its absolute deadline and this step never outlasts it.
pub(crate) fn terminate(process: &ProcessHandle, job: Option<&JobHandle>, code: u32, deadline: Option<Instant>) -> io::Result<()> {
    // Do not skip the job when its original parent already exited.
    let job_result = match job {
        Some(job) => unsafe { TerminateJobObject(raw(&job.0), code) }.map_err(os_error),
        None => Ok(()),
    };
    // Even on failed assignment, preserve direct-child termination/reap.
    let direct_result = if process.try_wait()?.is_none() {
        match unsafe { TerminateProcess(raw(process), code) } {
            Ok(()) => Ok(()),
            // TerminateProcess fails with ACCESS_DENIED while a process is already exiting
            // (job termination is asynchronous): give that exit a bounded moment to land.
            Err(_) if process.wait_timeout(exiting_leader_wait(deadline))?.is_some() => Ok(()),
            Err(error) => Err(os_error(error)),
        }
    } else {
        Ok(())
    };
    job_result.and(direct_result)
}

/// The wait for an exiting leader: [`EXITING_LEADER_WAIT`], clipped to what is left of `deadline`.
fn exiting_leader_wait(deadline: Option<Instant>) -> Duration {
    deadline.map_or(EXITING_LEADER_WAIT, |deadline| deadline.saturating_duration_since(Instant::now()).min(EXITING_LEADER_WAIT))
}
