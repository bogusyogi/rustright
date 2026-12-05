//! Production [`NativeHost`] for the native OpenSSL cache. Runs tools to completion
//! with a hard timeout, captures bounded output, and answers process questions
//! through `rustright-process`.
//!
//! Limits and known gaps:
//! - On expiry the direct child is killed. Descendants of that child are not reaped
//!   here, so a grandchild can outlive the run. Contained spawning is the job
//!   runner's job, not this host's.
//! - Each stream keeps at most the request's `output_limit` bytes ([`NATIVE_OUTPUT_LIMIT`] by default). Bytes past the cap are
//!   read and discarded, so the child never blocks on a full pipe.
//! - A descendant that outlives the child and holds the pipes can delay the run by at
//!   most [`STREAM_DRAIN`]. After that the missing stream is reported as empty.

use rustright_core::ProcessIdentity;
use rustright_state::native::{NativeHost, Output, RunRequest};
use std::io::Read;
use std::process::{Command, Stdio};
use std::sync::mpsc;
use std::thread;
use std::time::{Duration, Instant};

/// Bytes kept per captured stream.
pub const NATIVE_OUTPUT_LIMIT: usize = 1024 * 1024;
/// Longest a finished child's pipes may stay open before the streams are cut off.
pub const STREAM_DRAIN: Duration = Duration::from_secs(5);
const POLL: Duration = Duration::from_millis(25);

/// Runs native tools as ordinary child processes.
#[derive(Debug, Default, Clone, Copy)]
pub struct ProcessNativeHost;

impl NativeHost for ProcessNativeHost {
    fn run(&self, request: &RunRequest) -> Option<Output> {
        let mut command = Command::new(&request.file);
        #[cfg(unix)]
        rustright_process::sweep_inherited_fds(&mut command); // rustright#189
        command.args(&request.args).stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped());
        rustright_core::spawn::windowless(&mut command);
        if let Some(cwd) = &request.cwd {
            command.current_dir(cwd);
        }
        if let Some(env) = &request.env {
            command.env_clear().envs(env);
        }
        let mut child = command.spawn().ok()?;
        let (tx, rx) = mpsc::channel::<(bool, String)>();
        if let Some(stdout) = child.stdout.take() {
            spawn_capture(stdout, false, tx.clone(), request.output_limit);
        }
        if let Some(stderr) = child.stderr.take() {
            spawn_capture(stderr, true, tx.clone(), request.output_limit);
        }
        drop(tx);

        let deadline = Instant::now() + request.timeout;
        let status = loop {
            match child.try_wait() {
                Ok(Some(status)) => break status,
                Ok(None) if Instant::now() < deadline => thread::sleep(POLL),
                Ok(None) | Err(_) => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return None;
                }
            }
        };

        let (mut stdout, mut stderr) = (String::new(), String::new());
        let drain_until = Instant::now() + STREAM_DRAIN;
        let mut open = 2;
        while open > 0 {
            match rx.recv_timeout(drain_until.saturating_duration_since(Instant::now())) {
                Ok((true, text)) => {
                    stderr = text;
                    open -= 1;
                }
                Ok((false, text)) => {
                    stdout = text;
                    open -= 1;
                }
                Err(_) => break,
            }
        }
        Some(Output { success: status.success(), code: status.code(), stdout, stderr })
    }

    fn process_alive(&self, identity: &ProcessIdentity) -> bool {
        rustright_process::is_same_process(identity)
    }

    fn current_identity(&self) -> ProcessIdentity {
        rustright_process::process_identity(std::process::id())
    }
}

/// Reads one stream to end, keeps the first `limit` bytes (the request's `output_limit`), and sends
/// them as `(is_stderr, text)`. A reader that fails early sends what it has.
fn spawn_capture(mut stream: impl Read + Send + 'static, is_stderr: bool, tx: mpsc::Sender<(bool, String)>, limit: usize) {
    thread::spawn(move || {
        let mut kept = Vec::new();
        let mut chunk = [0_u8; 8192];
        loop {
            match stream.read(&mut chunk) {
                Ok(0) | Err(_) => break,
                Ok(read) => {
                    let room = limit.saturating_sub(kept.len());
                    kept.extend_from_slice(&chunk[..read.min(room)]);
                }
            }
        }
        let _ = tx.send((is_stderr, String::from_utf8_lossy(&kept).into_owned()));
    });
}
