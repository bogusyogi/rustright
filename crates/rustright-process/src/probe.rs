//! A bounded, contained, windowless probe runner: one command, its stdout kept up to a cap, one deadline over everything (BR6/BR11; audit GB-64/GB-71).
//!
//! The child runs as an owned tree (a process group on Unix, a Job Object on Windows), so a timeout, an over-cap stream or a descendant that keeps a pipe open
//! stops the whole tree, not only the root. Output is drained continuously on counted threads: reading never stops (a child blocked on a full pipe would never
//! exit), retention is bounded by the cap, and an over-cap stream cancels the probe. One deadline covers the spawn, the wait, the drain and the reap. Drain
//! threads are never joined after the deadline (an EOF-dependent join is what hung before); they are counted until they end ([`residual_drains`]) and they do
//! end, because the tree they read from has been stopped.

use crate::{ContainedProcess, OwnedCommand, StdinMode};
use std::collections::BTreeMap;
use std::io::Read;
use std::path::Path;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

/// How long a drain gets, after the root exited, to reach end of file before a descendant holding the pipe is judged and stopped.
const DRAIN_GRACE: Duration = Duration::from_millis(1_000);
/// How long the tree gets between the stop signal and the kill.
const STOP_GRACE: Duration = Duration::from_millis(500);

/// What a finished probe produced.
#[derive(Debug)]
pub struct ProbeOutput {
    pub code: i32,
    pub stdout: Vec<u8>,
    /// Whether stderr emitted bytes or could not be read; its content is discarded.
    pub stderr_nonempty_or_unreadable: bool,
}

/// Why a probe produced no output. `reaped` says whether the stop of its tree is confirmed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ProbeFailure {
    /// The program could not be started (nothing ran).
    Spawn(String),
    /// The deadline passed; the tree was stopped.
    Timeout { reaped: bool },
    /// Stdout went past the cap; the probe was cancelled and its tree stopped.
    Overflow { reaped: bool },
    /// The root exited but a descendant kept an output pipe open past the grace; the tree was stopped.
    Held { reaped: bool },
    /// Waiting for the root failed.
    Wait(String),
}

static RESIDUAL_DRAINS: AtomicUsize = AtomicUsize::new(0);

#[cfg(test)]
thread_local! { static FORCE_FINAL_DRAIN_ORDER: std::cell::Cell<bool> = const { std::cell::Cell::new(false) }; }

/// Drain threads started and not yet ended: residual work, visible and bounded by the tree's death.
pub fn residual_drains() -> usize {
    RESIDUAL_DRAINS.load(Ordering::SeqCst)
}

struct Drain {
    done: Arc<AtomicBool>,
    overflow: Arc<AtomicBool>,
    kept: Arc<std::sync::Mutex<Vec<u8>>>,
}

impl Drain {
    fn start(stream: Option<impl Read + Send + 'static>, cap: usize) -> Self {
        let drain = Self { done: Arc::new(AtomicBool::new(stream.is_none())), overflow: Arc::new(AtomicBool::new(false)), kept: Arc::new(std::sync::Mutex::new(Vec::new())) };
        if let Some(mut stream) = stream {
            let (done, overflow, kept) = (drain.done.clone(), drain.overflow.clone(), drain.kept.clone());
            RESIDUAL_DRAINS.fetch_add(1, Ordering::SeqCst);
            std::thread::spawn(move || {
                let mut chunk = [0u8; 8192];
                loop {
                    match stream.read(&mut chunk) {
                        Ok(0) => break,
                        Err(error) if error.kind() == std::io::ErrorKind::Interrupted => continue,
                        Err(_) => {
                            overflow.store(true, Ordering::SeqCst);
                            break;
                        }
                        Ok(count) => {
                            let mut kept = kept.lock().unwrap_or_else(|p| p.into_inner());
                            let room = cap.saturating_sub(kept.len());
                            kept.extend_from_slice(&chunk[..count.min(room)]);
                            if count > room {
                                overflow.store(true, Ordering::SeqCst);
                            }
                        }
                    }
                }
                done.store(true, Ordering::SeqCst);
                RESIDUAL_DRAINS.fetch_sub(1, Ordering::SeqCst);
            });
        }
        drain
    }

    fn bytes(&self) -> Vec<u8> {
        self.kept.lock().unwrap_or_else(|p| p.into_inner()).clone()
    }
}

/// Runs `program args` contained and bounded. `environment` replaces the whole environment when given (`env_clear`), else the caller's is inherited.
/// Stdout is kept up to `stdout_cap` bytes; stderr is drained and dropped.
pub fn run_probe(program: &str, args: &[&str], environment: Option<&BTreeMap<String, String>>, cwd: Option<&Path>, timeout: Duration, stdout_cap: usize) -> Result<ProbeOutput, ProbeFailure> {
    let deadline = Instant::now() + timeout;
    let mut command = OwnedCommand::new(program);
    command.command_mut().args(args);
    if let Some(environment) = environment {
        command.command_mut().env_clear().envs(environment);
    }
    if let Some(dir) = cwd {
        command.command_mut().current_dir(dir);
    }
    let mut process = ContainedProcess::spawn(command, StdinMode::Null).map_err(|e| ProbeFailure::Spawn(e.to_string()))?;
    let out = Drain::start(process.child_mut().take_stdout(), stdout_cap);
    let err = Drain::start(process.child_mut().take_stderr(), 0);
    let stop = |process: &mut ContainedProcess| -> bool { process.terminate(STOP_GRACE).reaped };
    let status = loop {
        #[cfg(test)]
        let check_early = !FORCE_FINAL_DRAIN_ORDER.with(std::cell::Cell::get);
        #[cfg(not(test))]
        let check_early = true;
        if check_early && out.overflow.load(Ordering::SeqCst) {
            return Err(ProbeFailure::Overflow { reaped: stop(&mut process) });
        }
        match process.child_mut().try_wait() {
            Ok(Some(status)) => break status,
            Ok(None) if Instant::now() >= deadline => return Err(ProbeFailure::Timeout { reaped: stop(&mut process) }),
            Ok(None) => std::thread::sleep(Duration::from_millis(10)),
            Err(e) => {
                stop(&mut process);
                return Err(ProbeFailure::Wait(e.to_string()));
            }
        }
    };
    // Arrange the rare final-drain ordering deterministically in the regression test.
    #[cfg(test)]
    if FORCE_FINAL_DRAIN_ORDER.with(std::cell::Cell::get) {
        while !(out.done.load(Ordering::SeqCst) && err.done.load(Ordering::SeqCst)) {
            assert!(Instant::now() < deadline, "drain threads did not finish");
            std::thread::sleep(Duration::from_millis(1));
        }
    }
    // The root exited. Its pipes close when the whole tree has let go of them: wait for that within the deadline and a short grace, never longer.
    let drained_by = deadline.min(Instant::now() + DRAIN_GRACE);
    while !(out.done.load(Ordering::SeqCst) && err.done.load(Ordering::SeqCst)) {
        if out.overflow.load(Ordering::SeqCst) {
            return Err(ProbeFailure::Overflow { reaped: stop(&mut process) });
        }
        if Instant::now() >= drained_by {
            return Err(ProbeFailure::Held { reaped: stop(&mut process) });
        }
        std::thread::sleep(Duration::from_millis(5));
    }
    if out.overflow.load(Ordering::SeqCst) {
        return Err(ProbeFailure::Overflow { reaped: stop(&mut process) });
    }
    Ok(ProbeOutput { code: status.code().unwrap_or(-1), stdout: out.bytes(), stderr_nonempty_or_unreadable: err.overflow.load(Ordering::SeqCst) })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[cfg(unix)]
    #[test]
    fn detects_fast_output_overflow_and_stderr() {
        let timeout = Duration::from_secs(10);
        let overflow = run_probe("/bin/sh", &["-c", "printf 123456"], None, None, timeout, 2);
        assert!(matches!(overflow, Err(ProbeFailure::Overflow { .. })));
        let output = run_probe("/bin/sh", &["-c", "printf warning >&2"], None, None, timeout, 32).unwrap();
        assert_eq!(output.code, 0);
        assert!(output.stderr_nonempty_or_unreadable);
    }

    #[test]
    fn completed_drains_still_report_overflow() {
        FORCE_FINAL_DRAIN_ORDER.with(|flag| flag.set(true));
        #[cfg(windows)]
        let result = run_probe("cmd.exe", &["/C", "echo 123456"], None, None, Duration::from_secs(10), 2);
        #[cfg(unix)]
        let result = run_probe("/bin/sh", &["-c", "printf 123456"], None, None, Duration::from_secs(10), 2);
        FORCE_FINAL_DRAIN_ORDER.with(|flag| flag.set(false));
        assert!(matches!(result, Err(ProbeFailure::Overflow { .. })), "completed drains must not hide overflow: {result:?}");
    }
}
