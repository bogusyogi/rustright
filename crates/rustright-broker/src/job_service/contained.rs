//! Production [`ProcessRunner`]: spawns through `rustright_process::ContainedProcess`
//! (process group on Unix, Job Object on Windows) and streams output then exit.

use super::ports::{EventSender, ProcessEvent, ProcessRunner, RunningProcess, SpawnSpec, StreamKind, SPAWN_FAILED, SPAWN_HELD_REAPED, SPAWN_MAY_HAVE_RUN};
use rustright_core::{ErrorCode, ProcessIdentity, RkError, RkResult};
use rustright_process::{ContainedProcess, OwnedCommand, ReapReport, StartGate, StdinMode};
use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, PoisonError};
use std::thread;
use std::time::Duration;

const WAIT_SLICE: Duration = Duration::from_millis(50);
/// When the root exits, the grace its remaining tree gets between TERM and KILL, and then how long output may keep draining. Once the
/// tree is stopped the pipes close and buffered output is read in milliseconds; only a descendant the stop missed runs out this bound,
/// after which `Exited` is delivered with `stdio_held_open`.
pub const STDIO_DRAIN: Duration = Duration::from_secs(2);

/// Counts one of a spawn's helper threads in `live`: counted before the thread exists, released when its closure drops.
struct Counted(Arc<AtomicUsize>);

impl Drop for Counted {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::SeqCst);
    }
}

#[derive(Debug, Default, Clone, Copy)]
pub struct ContainedRunner;

/// How often a reader re-checks its stop flag while the pipe is quiet.
const READER_POLL: Duration = Duration::from_millis(100);

impl ProcessRunner for ContainedRunner {
    fn spawn(&self, spec: &SpawnSpec, events: EventSender) -> RkResult<Box<dyn RunningProcess>> {
        spawn_contained(spec, events, STDIO_DRAIN, Arc::new(AtomicUsize::new(0)))
    }
}

/// `live` counts this spawn's reader threads, so a test can see that none outlive the job.
///
/// Every `Err` below carries what is known about the process: `RK_SPAWN_FAILED` when the OS created none,
/// `RK_SPAWN_HELD_REAPED` when a held (never started) tree was created and is confirmed gone, `RK_SPAWN_MAY_HAVE_RUN` otherwise.
fn spawn_contained(spec: &SpawnSpec, events: EventSender, drain: Duration, live: Arc<AtomicUsize>) -> RkResult<Box<dyn RunningProcess>> {
    {
        let stop = Arc::new(AtomicBool::new(false));
        let mut command = OwnedCommand::new(&spec.program);
        command.command_mut().args(&spec.args).current_dir(&spec.cwd).env_clear().envs(&spec.env);
        // The compile-token pool's pipe (interface item 21): kept open in the child, every other descriptor above stdio is swept.
        #[cfg(unix)]
        if !spec.inherit_fds.is_empty() {
            command.inherit_handles_only(spec.inherit_fds.iter().copied());
        }
        let stdin_mode = if spec.stdin.is_some() { StdinMode::Piped } else { StdinMode::Null };
        // Held at the START gate: the job service releases the tree once its ownership is persisted.
        let (mut process, gate) = ContainedProcess::spawn_gated_classified(command, stdin_mode).map_err(|failure| {
            let code = if !failure.process_created() {
                SPAWN_FAILED
            } else if failure.never_ran() {
                SPAWN_HELD_REAPED
            } else {
                SPAWN_MAY_HAVE_RUN
            };
            RkError::coded(ErrorCode::new(code), format!("{}: {}", spec.program, failure.io_error()))
        })?;
        // GB-35: the input is not written here. The tree is held at its START gate and cannot read, so a write larger than the pipe would
        // block this thread before ownership is persisted and the gate released. It is kept and written by a tracked, cancellable writer that
        // starts when `release` opens the gate (`StdinWriter`); a gate dropped unreleased closes the pipe with the held child never running.
        let pending_stdin = match (&spec.stdin, process.child_mut().take_stdin()) {
            (Some(text), Some(pipe)) => Some((pipe, text.clone().into_bytes())),
            _ => None,
        };
        // Every job runs at normal priority (Adrian, 2026-11-25: "nothing should drop to below normal"). A warm analysis was lowered to
        // below-normal; on a hybrid Intel host Windows then ran it on the efficiency cores, which other work kept busy, and each process
        // of the job took seconds to start (a 61x slower `clippy-driver -vV`, measured on the Dell).
        let identity = process.identity();
        let stdout = process.child_mut().take_stdout();
        let stderr = process.child_mut().take_stderr();
        // The tree is held and has run nothing. A failure from here on stops it, and the code says whether that is confirmed.
        let stdout_reader = match stdout.map(|pipe| pump(pipe, StreamKind::Stdout, events.clone(), stop.clone(), live.clone())).transpose() {
            Ok(reader) => reader,
            Err(error) => return Err(refuse_held(&mut process, &stop, &spec.program, "output reader", &error)),
        };
        let stderr_reader = match stderr.map(|pipe| pump(pipe, StreamKind::Stderr, events.clone(), stop.clone(), live.clone())).transpose() {
            Ok(reader) => reader,
            Err(error) => return Err(refuse_held(&mut process, &stop, &spec.program, "error reader", &error)),
        };
        let readers = [stdout_reader, stderr_reader];
        let process = Arc::new(Mutex::new(process));
        let waited = Arc::clone(&process);
        let waiter_stop = stop.clone();
        let waiter = thread::Builder::new().name("rustright-exit-waiter".into()).spawn(move || {
            // Poll without holding the lock while waiting: a waiter that sleeps
            // inside the lock and re-takes it at once starves `terminate` on an
            // unfair mutex, so a cancel would only land after the build finished.
            let status = loop {
                let polled = waited.lock().unwrap_or_else(PoisonError::into_inner).child_mut().try_wait();
                match polled {
                    Ok(Some(status)) => break Some(status),
                    Ok(None) => thread::sleep(WAIT_SLICE),
                    Err(_) => break None,
                }
            };
            // The root has exited: what is left of its tree is stopped first (TERM, then KILL after `drain`), which closes the pipes it held,
            // and then output drains to EOF. Output is still delivered before exit; the drain bound only covers a
            // descendant the stop missed. The report is kept, so the service's own stop after `Exited` returns it.
            if status.is_some() {
                let _ = waited.lock().unwrap_or_else(PoisonError::into_inner).terminate(drain);
            }
            let stdio_held_open = !drain_within(readers, drain, &waiter_stop);
            let (code, signal) = match status {
                Some(status) => (status.code(), exit_signal(&status)),
                None => (None, None),
            };
            let _ = events.send(ProcessEvent::Exited { code, signal, stdio_held_open });
        });
        if let Err(error) = waiter {
            // Nothing watches this tree's exit: stop the held tree rather than hand out one that cannot be reaped.
            let mut held = process.lock().unwrap_or_else(PoisonError::into_inner);
            return Err(refuse_held(&mut held, &stop, &spec.program, "exit waiter", &error));
        }
        Ok(Box::new(ContainedHandle { process, identity, gate: Some(gate), pending_stdin, writer: None, live }))
    }
}

/// Stops a tree that is held at its gate (it has run nothing) after a failure to wire it up. `RK_SPAWN_HELD_REAPED` only when
/// its death is confirmed; otherwise `RK_SPAWN_MAY_HAVE_RUN`, so the caller keeps whatever it holds for the tree.
fn refuse_held(process: &mut ContainedProcess, stop: &AtomicBool, program: &str, what: &str, error: &std::io::Error) -> RkError {
    stop.store(true, Ordering::SeqCst);
    let reaped = process.terminate(Duration::ZERO).reaped;
    let code = if reaped { SPAWN_HELD_REAPED } else { SPAWN_MAY_HAVE_RUN };
    RkError::coded(ErrorCode::new(code), format!("{program}: {what} could not start: {error}"))
}

/// Waits for every reader to reach EOF within `limit`. Readers still going after it are told to stop
/// and given a moment to close their end of the pipe, so a descendant that keeps the pipes open
/// (CodeRight incident 2026-10-06) cannot leave a reader thread and two descriptors behind per job.
/// Returns `false` when the limit passed with output still open.
fn drain_within(readers: [Option<thread::JoinHandle<()>>; 2], limit: Duration, stop: &AtomicBool) -> bool {
    let deadline = std::time::Instant::now() + limit;
    let mut pending: Vec<thread::JoinHandle<()>> = readers.into_iter().flatten().collect();
    let mut drained = true;
    while !pending.is_empty() {
        pending.retain(|reader| !reader.is_finished());
        if pending.is_empty() {
            break;
        }
        if std::time::Instant::now() >= deadline {
            drained = false;
            break;
        }
        thread::sleep(Duration::from_millis(20));
    }
    if !drained {
        stop.store(true, Ordering::SeqCst);
        let grace = std::time::Instant::now() + READER_POLL * 10;
        while pending.iter().any(|reader| !reader.is_finished()) && std::time::Instant::now() < grace {
            thread::sleep(Duration::from_millis(20));
        }
    }
    for reader in pending {
        if reader.is_finished() {
            let _ = reader.join();
        }
    }
    drained
}

/// A pipe a reader can wait on without parking in `read` forever.
pub(super) trait Waitable: Read + Send + 'static {
    /// `Ok(true)` when a read will not block (data, EOF or a broken pipe); `Ok(false)` after `timeout` of quiet.
    fn readable_within(&self, timeout: Duration) -> std::io::Result<bool>;
}

#[cfg(unix)]
impl<T: Read + std::os::fd::AsRawFd + Send + 'static> Waitable for T {
    fn readable_within(&self, timeout: Duration) -> std::io::Result<bool> {
        let mut poll = libc::pollfd { fd: self.as_raw_fd(), events: libc::POLLIN, revents: 0 };
        // SAFETY: one valid pollfd and a matching count; the descriptor outlives the call.
        let ready = unsafe { libc::poll(&mut poll, 1, i32::try_from(timeout.as_millis()).unwrap_or(i32::MAX)) };
        match ready {
            0 => Ok(false),
            n if n > 0 => Ok(true),
            _ => {
                let error = std::io::Error::last_os_error();
                if error.kind() == std::io::ErrorKind::Interrupted {
                    Ok(false)
                } else {
                    Err(error)
                }
            }
        }
    }
}

#[cfg(windows)]
impl<T: Read + std::os::windows::io::AsRawHandle + Send + 'static> Waitable for T {
    fn readable_within(&self, timeout: Duration) -> std::io::Result<bool> {
        use windows_sys::Win32::System::Pipes::PeekNamedPipe;
        let deadline = std::time::Instant::now() + timeout;
        loop {
            let mut available: u32 = 0;
            // SAFETY: the handle is a live pipe handle owned by `self`; only the available-bytes out-pointer is used.
            let ok = unsafe { PeekNamedPipe(self.as_raw_handle() as _, std::ptr::null_mut(), 0, std::ptr::null_mut(), &mut available, std::ptr::null_mut()) };
            // A failed peek means the write end is gone: the next read reports EOF or the error.
            if ok == 0 || available > 0 {
                return Ok(true);
            }
            if std::time::Instant::now() >= deadline {
                return Ok(false);
            }
            thread::sleep(Duration::from_millis(10));
        }
    }
}

fn pump(mut pipe: impl Waitable, kind: StreamKind, events: EventSender, stop: Arc<AtomicBool>, live: Arc<AtomicUsize>) -> std::io::Result<thread::JoinHandle<()>> {
    live.fetch_add(1, Ordering::SeqCst);
    // Counted before the thread exists and released by the closure's drop: a thread that cannot start drops the closure unrun.
    let counted = Counted(live);
    thread::Builder::new().name("rustright-output-reader".into()).spawn(move || {
        let _counted = counted;
        let mut buffer = vec![0u8; 64 * 1024];
        loop {
            if stop.load(Ordering::SeqCst) {
                break;
            }
            match pipe.readable_within(READER_POLL) {
                Ok(false) => continue,
                Ok(true) => {}
                Err(_) => break,
            }
            match pipe.read(&mut buffer) {
                Ok(0) | Err(_) => break,
                Ok(n) => {
                    if events.send(ProcessEvent::Output(kind, buffer[..n].to_vec())).is_err() {
                        break;
                    }
                }
            }
        }
    })
}

#[cfg(unix)]
fn exit_signal(status: &std::process::ExitStatus) -> Option<i32> {
    use std::os::unix::process::ExitStatusExt;
    status.signal()
}

#[cfg(not(unix))]
fn exit_signal(_status: &std::process::ExitStatus) -> Option<i32> {
    None
}

/// The thread that feeds a job's standard input after its START gate opened. It is counted in the spawn's `live` threads, told to stop by
/// `terminate` (and by the handle dropping), and joined within a bound after the tree is gone, so no writer, and no secret it holds, outlives the job.
struct StdinWriter {
    stop: Arc<AtomicBool>,
    thread: Option<thread::JoinHandle<()>>,
}

/// Longest `terminate` waits for the writer to finish once the tree is killed.
const WRITER_JOIN: Duration = Duration::from_secs(2);

impl StdinWriter {
    fn start(pipe: std::process::ChildStdin, bytes: Vec<u8>, live: Arc<AtomicUsize>) -> std::io::Result<StdinWriter> {
        live.fetch_add(1, Ordering::SeqCst);
        let counted = Counted(live);
        let stop = Arc::new(AtomicBool::new(false));
        let flag = stop.clone();
        let thread = thread::Builder::new().name("rustright-stdin-writer".into()).spawn(move || {
            let _counted = counted;
            write_input(pipe, &bytes, &flag);
        })?;
        Ok(StdinWriter { stop, thread: Some(thread) })
    }

    /// Stops the writer and waits for it, bounded. The tree is already killed, which breaks the pipe a blocked write waits on; on Windows a
    /// write still parked is cancelled explicitly. Returns whether the thread finished.
    fn finish(&mut self) -> bool {
        self.stop.store(true, Ordering::SeqCst);
        let Some(thread) = self.thread.take() else { return true };
        let deadline = std::time::Instant::now() + WRITER_JOIN;
        #[cfg(windows)]
        let mut cancelled = false;
        while !thread.is_finished() && std::time::Instant::now() < deadline {
            #[cfg(windows)]
            if !cancelled {
                use std::os::windows::io::AsRawHandle;
                // SAFETY: the handle belongs to the live writer thread this struct owns; CancelSynchronousIo only completes its pending synchronous I/O.
                unsafe { windows_sys::Win32::System::IO::CancelSynchronousIo(thread.as_raw_handle() as _) };
                cancelled = true;
            }
            thread::sleep(Duration::from_millis(10));
        }
        if thread.is_finished() {
            let _ = thread.join();
            true
        } else {
            self.thread = Some(thread);
            false
        }
    }
}

impl Drop for StdinWriter {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::SeqCst);
    }
}

/// Writes `bytes` to the child's standard input and closes it. A failed write (the tool exited or closed its input) ends quietly: the tool reports
/// its own failure. On Unix the pipe is non-blocking and the loop checks `stop` between polls, so a child that never reads is cancellable; on
/// Windows the write blocks and the tree's termination (or `CancelSynchronousIo`) ends it.
fn write_input(mut pipe: std::process::ChildStdin, bytes: &[u8], stop: &AtomicBool) {
    #[cfg(unix)]
    {
        use std::os::fd::AsRawFd;
        let fd = pipe.as_raw_fd();
        // SAFETY: fcntl on a descriptor this function owns, with flags read from the same descriptor.
        unsafe {
            let flags = libc::fcntl(fd, libc::F_GETFL);
            if flags < 0 || libc::fcntl(fd, libc::F_SETFL, flags | libc::O_NONBLOCK) < 0 {
                return;
            }
        }
        let mut written = 0;
        while written < bytes.len() {
            if stop.load(Ordering::SeqCst) {
                return;
            }
            match pipe.write(&bytes[written..]) {
                Ok(0) => return,
                Ok(n) => written += n,
                Err(error) if error.kind() == std::io::ErrorKind::WouldBlock => {
                    let mut poll = libc::pollfd { fd, events: libc::POLLOUT, revents: 0 };
                    // SAFETY: one valid pollfd and a matching count; the descriptor outlives the call.
                    unsafe { libc::poll(&mut poll, 1, i32::try_from(READER_POLL.as_millis()).unwrap_or(100)) };
                }
                Err(error) if error.kind() == std::io::ErrorKind::Interrupted => {}
                Err(_) => return,
            }
        }
    }
    #[cfg(not(unix))]
    {
        let _ = stop;
        let _ = pipe.write_all(bytes);
    }
}

struct ContainedHandle {
    process: Arc<Mutex<ContainedProcess>>,
    identity: ProcessIdentity,
    /// The input and the pipe it goes to, held until `release` opens the gate (GB-35).
    pending_stdin: Option<(std::process::ChildStdin, Vec<u8>)>,
    writer: Option<StdinWriter>,
    live: Arc<AtomicUsize>,
    /// Taken by `release`. Unix: dropped unreleased, the child exits 125. Windows: the child is created suspended; `release`
    /// resumes it and a gate dropped unreleased terminates it. Either way the program never runs.
    gate: Option<StartGate>,
}

impl RunningProcess for ContainedHandle {
    fn identity(&self) -> ProcessIdentity {
        self.identity
    }

    fn release(&mut self) -> RkResult<()> {
        let Some(gate) = self.gate.take() else {
            return Ok(());
        };
        match gate.release() {
            Ok(()) => {
                // Ownership is persisted and the tree runs: now the input may flow, from a thread the job tracks.
                if let Some((pipe, bytes)) = self.pending_stdin.take() {
                    match StdinWriter::start(pipe, bytes, self.live.clone()) {
                        Ok(writer) => self.writer = Some(writer),
                        Err(error) => {
                            // No writer means the tool would wait on input that never comes: stop it rather than leave it hung.
                            self.terminate(Duration::ZERO);
                            return Err(RkError::coded(ErrorCode::new("RK_STDIN_WRITER_FAILED"), format!("standard input writer could not start: {error}")));
                        }
                    }
                }
                Ok(())
            }
            Err(error) => {
                // Windows: a failed resume leaves the child suspended and the gate terminates it as it drops; make the
                // kill and the reap explicit so a failed start never leaves a tree behind. The caller gets the error.
                #[cfg(windows)]
                {
                    self.terminate(Duration::ZERO);
                }
                Err(RkError::coded(ErrorCode::new("RK_START_GATE_FAILED"), format!("start gate release failed: {error}")))
            }
        }
    }

    fn terminate(&mut self, grace: Duration) -> ReapReport {
        // The writer is told to stop first so it never feeds a tree that is going away; it is joined once the tree is gone.
        if let Some(writer) = &self.writer {
            writer.stop.store(true, Ordering::SeqCst);
        }
        let report = self.process.lock().unwrap_or_else(PoisonError::into_inner).terminate(grace);
        if let Some(writer) = &mut self.writer {
            if writer.finish() {
                self.writer = None;
            }
        }
        report
    }

    #[cfg(windows)]
    fn job(&self) -> Option<rustright_process::JobHandle> {
        self.process.lock().unwrap_or_else(PoisonError::into_inner).child_mut().job().and_then(|job| job.try_clone().ok())
    }

    fn sample_resources(&mut self) -> Option<serde_json::Value> {
        Some(self.process.lock().unwrap_or_else(PoisonError::into_inner).sample_resources())
    }

    fn root_exited(&mut self) -> bool {
        matches!(self.process.lock().unwrap_or_else(PoisonError::into_inner).child_mut().try_wait(), Ok(Some(_)))
    }
}
