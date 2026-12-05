//! macOS data-root preflight. TCC attributes removable-volume consent to the launched binary, so
//! the only faithful check is to run the candidate `rustright-broker --probe-data-root` as a
//! throwaway LaunchAgent, exactly as the real service is launched, before the live broker is
//! drained or stopped. A job that does not finish by the deadline means consent is pending.

use crate::fsutil::io_err;
use crate::runner::{run_ok, CommandRunner};
use rustright_core::{Clock, RkError};
use serde_json::Value;
use std::fs;
use std::path::{Path, PathBuf};

/// The probe did not answer before the deadline. The cause is not known: a consent prompt waiting on
/// screen and a slow volume look the same from here.
pub const TIMED_OUT: &str = "DATA_ROOT_PREFLIGHT_TIMED_OUT";
/// Default preflight deadline. A busy external volume has taken over 20 s to answer the probe.
pub const DEFAULT_PREFLIGHT_TIMEOUT_MS: u64 = 120_000;
const POLL_MS: u64 = 250;
const PREFLIGHT_DIR: &str = ".preflight";

/// A failed preflight. `code` is the typed outcome; the live service was never touched.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PreflightError {
    pub code: String,
    pub message: String,
}

impl PreflightError {
    fn plain(error: RkError) -> Self {
        Self { code: "PREFLIGHT_FAILED".to_owned(), message: format!("data-root preflight could not run: {}", error.message) }
    }
}

pub struct PreflightInput<'a> {
    /// The installer's private area; a `.preflight` directory is created inside it.
    pub control_root: &'a Path,
    /// The staged, not-yet-selected `rustright-broker` binary.
    pub broker: &'a Path,
    pub data_root: &'a Path,
    pub uid: u32,
    pub timeout_ms: u64,
    pub runner: &'a dyn CommandRunner,
    pub clock: &'a dyn Clock,
    pub sleep_ms: &'a dyn Fn(u64),
}

/// Where one preflight run keeps its files: `(label, plist, result)`.
pub fn preflight_paths(control_root: &Path, pid: u32) -> (String, PathBuf, PathBuf) {
    let label = format!("dev.rustright.preflight.{pid}");
    let dir = control_root.join(PREFLIGHT_DIR);
    (label.clone(), dir.join(format!("{label}.plist")), dir.join(format!("{label}.result.json")))
}

fn escape(value: &str) -> String {
    value.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;")
}

/// The throwaway job: runs once on `kickstart`, never restarts.
pub fn render_preflight_plist(label: &str, broker: &Path, data_root: &Path, result: &Path) -> String {
    let argument = |text: &str| format!("\t\t<string>{}</string>\n", escape(text));
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n\
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n\
<plist version=\"1.0\">\n<dict>\n\
\t<key>Label</key>\n\t<string>{}</string>\n\
\t<key>ProgramArguments</key>\n\t<array>\n{}{}{}{}{}\t</array>\n\
\t<key>RunAtLoad</key>\n\t<false/>\n\
\t<key>KeepAlive</key>\n\t<false/>\n\
\t<key>ProcessType</key>\n\t<string>Standard</string>\n\
</dict>\n</plist>\n",
        escape(label),
        argument(&broker.to_string_lossy()),
        argument("--probe-data-root"),
        argument(&data_root.to_string_lossy()),
        argument("--probe-result"),
        argument(&result.to_string_lossy()),
    )
}

/// The timeout message. It names both causes, because the installer cannot tell them apart.
pub fn timeout_message(root: &Path, timeout_ms: u64) -> String {
    format!(
        "{TIMED_OUT}: the candidate broker did not finish checking the data root {} within {} s. Either macOS is waiting for consent (answer the prompt on screen, or enable Removable Volumes for rustright-broker in System Settings > Privacy & Security > Files and Folders), or the volume is slow (rerun with a larger --preflight-timeout-ms). The live broker was not touched.",
        root.display(),
        timeout_ms / 1_000
    )
}

fn parse_report(text: &str) -> Option<Value> {
    let value: Value = serde_json::from_str(text.lines().next()?.trim()).ok()?;
    (value.get("type").and_then(Value::as_str) == Some("DATA_ROOT_PROBE")).then_some(value)
}

/// Runs the preflight. Always boots the job out and deletes its files, even on failure.
pub fn run_preflight(input: &PreflightInput<'_>) -> Result<(), PreflightError> {
    let (label, plist, result) = preflight_paths(input.control_root, std::process::id());
    let dir = plist.parent().unwrap_or(input.control_root).to_path_buf();
    fs::create_dir_all(&dir).map_err(|error| PreflightError::plain(io_err(error)))?;
    let _ = fs::remove_file(&result);
    let outcome = launch_and_wait(input, &label, &plist, &result);
    let target = format!("gui/{}/{label}", input.uid);
    let _ = input.runner.run("launchctl", &["bootout", &target]);
    let _ = fs::remove_file(&plist);
    let _ = fs::remove_file(&result);
    let _ = fs::remove_dir(&dir);
    match outcome? {
        None => {
            let message = timeout_message(input.data_root, input.timeout_ms);
            let note = format!(
                "display notification \"The data-root check timed out. If macOS is asking, allow Removable Volumes for rustright-broker, then rerun the cutover.\" with title \"RustRight cutover blocked\" subtitle \"{}\"",
                input.data_root.to_string_lossy().replace(['"', '\\'], "")
            );
            let _ = input.runner.run("/usr/bin/osascript", &["-e", &note]);
            Err(PreflightError { code: TIMED_OUT.to_owned(), message })
        }
        Some(report) if report.get("ok").and_then(Value::as_bool) == Some(true) => Ok(()),
        Some(report) => {
            let code = report.get("code").and_then(Value::as_str).unwrap_or("EXTERNAL_ROOT_UNREADABLE").to_owned();
            let errno = report.get("errno").and_then(Value::as_str).unwrap_or("UNKNOWN");
            Err(PreflightError { message: format!("{code}: the candidate broker cannot use the data root {} (errno {errno}). The live broker was not touched.", input.data_root.display()), code })
        }
    }
}

/// `Ok(Some(report))` when the job finished, `Ok(None)` when the deadline passed first.
fn launch_and_wait(input: &PreflightInput<'_>, label: &str, plist: &Path, result: &Path) -> Result<Option<Value>, PreflightError> {
    let text = render_preflight_plist(label, input.broker, input.data_root, result);
    fs::write(plist, text).map_err(|error| PreflightError::plain(io_err(error)))?;
    let domain = format!("gui/{}", input.uid);
    let target = format!("{domain}/{label}");
    let plist_text = plist.to_string_lossy().into_owned();
    run_ok(input.runner, "launchctl", &["bootstrap", &domain, &plist_text]).map_err(PreflightError::plain)?;
    run_ok(input.runner, "launchctl", &["kickstart", &target]).map_err(PreflightError::plain)?;
    let deadline = input.clock.now_ms().saturating_add(input.timeout_ms);
    loop {
        if let Some(report) = fs::read_to_string(result).ok().as_deref().and_then(parse_report) {
            return Ok(Some(report));
        }
        let now = input.clock.now_ms();
        if now >= deadline {
            return Ok(None);
        }
        (input.sleep_ms)(POLL_MS.min(deadline - now));
    }
}
