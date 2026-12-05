//! Process and identity capabilities this crate does not own. The broker implements
//! [`NativeHost`]; tests implement it with fakes.

use super::recipe::{Env, Toolchain};
use super::toolchain;
use rustright_core::ProcessIdentity;
use std::path::PathBuf;
use std::time::Duration;

/// Output bytes kept per stream unless a caller asks for more.
pub const DEFAULT_OUTPUT_LIMIT: usize = 1024 * 1024;

/// One tool invocation to run to completion.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RunRequest {
    pub file: PathBuf,
    pub args: Vec<String>,
    /// `None` inherits the broker's working directory.
    pub cwd: Option<PathBuf>,
    /// `None` inherits the broker's environment; `Some` replaces it entirely.
    pub env: Option<Env>,
    /// Upper bound on the run. The host must stop the child when it expires.
    pub timeout: Duration,
    /// Bytes of each output stream the host must keep. A host that cuts output shorter than the
    /// tool produced hands callers truncated data (cargo metadata JSON is several MB).
    pub output_limit: usize,
}

/// Result of a tool run that completed (successfully or not).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Output {
    pub success: bool,
    pub code: Option<i32>,
    pub stdout: String,
    pub stderr: String,
}

/// Capabilities the broker supplies to the native cache.
pub trait NativeHost: Send + Sync {
    /// Run a tool to completion. `None` when it could not start or was stopped at the timeout.
    fn run(&self, request: &RunRequest) -> Option<Output>;

    /// Whether a recorded holder is alive. Diagnostic only: admission is decided by the
    /// operating-system lock, never by this answer.
    fn process_alive(&self, identity: &ProcessIdentity) -> bool;

    /// This process, as recorded in lock holder records. Start time is unknown by default.
    fn current_identity(&self) -> ProcessIdentity {
        ProcessIdentity { pid: std::process::id(), start_time_ms: None, native: None }
    }

    /// Toolchain facts that change OpenSSL's bytes. The default probes through [`NativeHost::run`].
    fn probe_toolchain(&self, environment: &Env) -> Toolchain {
        let program_files = environment.get("ProgramFiles(x86)").cloned().unwrap_or_else(|| r"C:\Program Files (x86)".to_string());
        toolchain::probe_windows(self, environment, &program_files)
    }
}
