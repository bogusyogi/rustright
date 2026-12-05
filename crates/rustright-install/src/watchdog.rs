//! The broker watchdog's service definition: a second LaunchAgent (macOS) or scheduled task (Windows) that runs one
//! `rustright-watchdog` pass every [`WATCHDOG_INTERVAL_SECS`] seconds. The watchdog's own 300 s restart cooldown spaces out restarts.
//!
//! Lifecycle, driven by the cutover command:
//! - Before a cutover stops anything, a registered watchdog is paused (`pause`), so it cannot restart the broker the cutover is replacing. The
//!   watchdog itself reads the lifecycle log only for the broker's `HEARTBEAT` and knows nothing of the cutover fence.
//! - After `COMMITTED`, `install` writes the definition from the installed runtime and registers it again. A failed or rolled-back cutover calls
//!   `resume`, which registers it again only when a definition was registered before.
//! - The first pass runs after a delay (macOS: no `RunAtLoad`, so `StartInterval` fires first after 60 s; Windows: the trigger starts
//!   [`WATCHDOG_START_DELAY_SECS`] after registration), because the broker logs its first `HEARTBEAT` 30 s after it starts and the watchdog treats a
//!   missing recent heartbeat as a wedge.
//! - Uninstall removes it (`uninstall::plan_uninstall`).
//!
//! The executable is `<runtime>/rustright-watchdog[.exe]`, inside the live runtime directory. A runtime that does not carry it gets no watchdog and the
//! install says so; nothing that cannot start is ever registered.

use crate::fsutil::write_atomic;
use crate::launchd::{render_watchdog_plist, watchdog_label, watchdog_plist_path, LaunchdTarget, WatchdogPlist};
use crate::readback::READBACK_FILE;
use crate::runner::{run_ok, CommandRunner};
use crate::runtime::{binary_name, LIVE_DIR, RUNTIME_MANIFEST_FILE};
use crate::task::{render_watchdog_launcher_vbs, render_watchdog_task_definition, task_definition_bytes, watchdog_task_name, WatchdogTaskArgs, WSCRIPT_PATH};
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use rustright_service::time::iso8601_utc_millis;
use serde_json::{json, Value};
use std::fs;
use std::path::{Path, PathBuf};

/// Executable stem of the watchdog, beside the broker in the runtime directory.
pub const WATCHDOG_STEM: &str = "rustright-watchdog";
/// Seconds between two watchdog passes, on both hosts.
pub const WATCHDOG_INTERVAL_SECS: u32 = 60;
/// Seconds after registration before the Windows trigger's first pass (longer than the broker's 30 s heartbeat period).
pub const WATCHDOG_START_DELAY_SECS: u64 = 120;
/// The watchdog's cooldown record, in the control root.
pub const WATCHDOG_STATE_FILE: &str = "watchdog-cooldown.json";
/// The hidden-window launcher of the watchdog task, in the control root.
pub const WATCHDOG_LAUNCHER_FILE: &str = "watchdog-launch.vbs";
/// The rendered watchdog task definition, in the control root.
pub const WATCHDOG_TASK_XML_FILE: &str = "rustright-watchdog-task.xml";

/// What [`WatchdogControl::install`] did.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum WatchdogInstall {
    Registered,
    /// Nothing was registered, for this reason.
    Skipped(String),
}

/// The watchdog's service control for one platform. Every effect goes through the runner.
pub trait WatchdogControl {
    /// The LaunchAgent label or scheduled task name.
    fn name(&self) -> String;
    /// The executable the definition runs.
    fn executable(&self) -> PathBuf;
    /// Whether the service manager knows the watchdog.
    fn is_registered(&self, runner: &dyn CommandRunner) -> bool;
    /// Stops a registered watchdog and keeps it from running until [`WatchdogControl::install`] or [`WatchdogControl::resume`]. Does nothing when none is registered.
    fn pause(&self, runner: &dyn CommandRunner) -> RkResult<()>;
    /// Writes the definition and registers it, or, when the executable is absent, removes any definition and says so.
    fn install(&self, runner: &dyn CommandRunner, now_ms: u64) -> RkResult<WatchdogInstall>;
    /// Registers the watchdog again after a cutover that did not commit, only when a definition exists on disk.
    fn resume(&self, runner: &dyn CommandRunner, now_ms: u64) -> RkResult<WatchdogInstall>;
    /// Unloads the watchdog and deletes its definition files. A watchdog that is not there is not an error.
    fn remove(&self, runner: &dyn CommandRunner) -> RkResult<()>;
}

fn missing_executable(path: &Path) -> WatchdogInstall {
    WatchdogInstall::Skipped(format!("{} is not in the installed runtime", path.display()))
}

fn remove_file_if_present(path: &Path) -> RkResult<()> {
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(RkError::new(format!("cannot remove {}: {error}", path.display()))),
    }
}

/// The macOS watchdog: a LaunchAgent next to the broker's.
#[derive(Debug, Clone)]
pub struct LaunchdWatchdog {
    /// The watchdog's own label, plist and domain.
    pub target: LaunchdTarget,
    /// The broker's label, which the watchdog kickstarts.
    pub broker_label: String,
    pub executable: PathBuf,
    /// The broker's socket.
    pub endpoint: String,
    pub lifecycle: PathBuf,
    pub state: PathBuf,
    /// The broker's log directory.
    pub logs: PathBuf,
}

impl LaunchdWatchdog {
    /// The watchdog beside the broker `broker_label` whose plist is `broker_plist`, running from the live directory of `runtime_root`.
    pub fn new(broker_label: &str, uid: Option<u32>, broker_plist: &Path, runtime_root: &Path, control_root: &Path, endpoint: &str) -> RkResult<Self> {
        let label = watchdog_label(broker_label);
        let target = LaunchdTarget::new(&label, uid, &watchdog_plist_path(broker_plist, &label))?;
        let logs = control_root.join("logs");
        Ok(Self {
            target,
            broker_label: broker_label.to_owned(),
            executable: runtime_root.join(LIVE_DIR).join(binary_name(WATCHDOG_STEM, Platform::Darwin)),
            endpoint: endpoint.to_owned(),
            lifecycle: logs.join("lifecycle.ndjson"),
            state: control_root.join(WATCHDOG_STATE_FILE),
            logs,
        })
    }

    /// The plist this watchdog is registered from.
    pub fn plist(&self) -> String {
        render_watchdog_plist(&WatchdogPlist {
            label: &self.target.label,
            broker_label: &self.broker_label,
            uid: self.target.uid,
            executable: &self.executable.to_string_lossy(),
            endpoint: &self.endpoint,
            lifecycle: &self.lifecycle.to_string_lossy(),
            state: &self.state.to_string_lossy(),
            logs: &self.logs.to_string_lossy(),
        })
    }

    fn plist_text(&self) -> String {
        self.target.plist.to_string_lossy().into_owned()
    }
}

impl WatchdogControl for LaunchdWatchdog {
    fn name(&self) -> String {
        self.target.label.clone()
    }

    fn executable(&self) -> PathBuf {
        self.executable.clone()
    }

    fn is_registered(&self, runner: &dyn CommandRunner) -> bool {
        runner.run("launchctl", &["print", &self.target.target()]).is_ok_and(|output| output.status == 0)
    }

    fn pause(&self, runner: &dyn CommandRunner) -> RkResult<()> {
        if !self.is_registered(runner) {
            return Ok(());
        }
        let target = self.target.target();
        let domain = self.target.domain();
        let plist = self.plist_text();
        run_ok(runner, "launchctl", &["disable", &target])?;
        // Unloading ends a pass that is running; a job that is already unloaded fails harmlessly.
        let _ = runner.run("launchctl", &["bootout", &domain, &plist]);
        Ok(())
    }

    fn install(&self, runner: &dyn CommandRunner, _now_ms: u64) -> RkResult<WatchdogInstall> {
        if !self.executable.is_file() {
            self.remove(runner)?;
            return Ok(missing_executable(&self.executable));
        }
        write_atomic(&self.target.plist, self.plist().as_bytes(), 0o644, Platform::Darwin)?;
        let target = self.target.target();
        let domain = self.target.domain();
        let plist = self.plist_text();
        run_ok(runner, "launchctl", &["enable", &target])?;
        // Loaded again from the file just written, so a changed plist takes effect. Not loaded yet fails harmlessly.
        let _ = runner.run("launchctl", &["bootout", &domain, &plist]);
        run_ok(runner, "launchctl", &["bootstrap", &domain, &plist])?;
        Ok(WatchdogInstall::Registered)
    }

    fn resume(&self, runner: &dyn CommandRunner, now_ms: u64) -> RkResult<WatchdogInstall> {
        if !self.target.plist.is_file() {
            return Ok(WatchdogInstall::Skipped("none was registered".to_owned()));
        }
        self.install(runner, now_ms)
    }

    fn remove(&self, runner: &dyn CommandRunner) -> RkResult<()> {
        // Unloading an unloaded job fails harmlessly; the file is what must go.
        let _ = runner.run("launchctl", &["bootout", &self.target.domain(), &self.plist_text()]);
        remove_file_if_present(&self.target.plist)
    }
}

/// The Windows watchdog: a scheduled task that runs the watchdog through a hidden-window WSH launcher once a minute.
#[derive(Debug, Clone)]
pub struct TaskWatchdog {
    pub task_name: String,
    /// The broker's task, which the watchdog restarts.
    pub broker_task: String,
    pub executable: PathBuf,
    /// The broker's named pipe.
    pub endpoint: String,
    pub lifecycle: PathBuf,
    pub state: PathBuf,
    /// `<runtime>\runtime-manifest.json`, which the watchdog reads for the graceful `SHUTDOWN`.
    pub runtime_manifest: PathBuf,
    /// The control root: the launcher and the task XML live here.
    pub control_root: PathBuf,
    pub author: String,
    pub user_id: String,
}

impl TaskWatchdog {
    pub fn new(broker_task: &str, runtime_root: &Path, control_root: &Path, endpoint: &str, author: &str, user_id: &str) -> Self {
        let live = runtime_root.join(LIVE_DIR);
        Self {
            task_name: watchdog_task_name(broker_task),
            broker_task: broker_task.to_owned(),
            executable: live.join(binary_name(WATCHDOG_STEM, Platform::Windows)),
            endpoint: endpoint.to_owned(),
            lifecycle: control_root.join("logs").join("lifecycle.ndjson"),
            state: control_root.join(WATCHDOG_STATE_FILE),
            runtime_manifest: live.join(RUNTIME_MANIFEST_FILE),
            control_root: control_root.to_path_buf(),
            author: author.to_owned(),
            user_id: user_id.to_owned(),
        }
    }

    pub fn launcher_path(&self) -> PathBuf {
        self.control_root.join(WATCHDOG_LAUNCHER_FILE)
    }

    pub fn task_xml_path(&self) -> PathBuf {
        self.control_root.join(WATCHDOG_TASK_XML_FILE)
    }

    /// The launcher the task runs.
    pub fn launcher(&self) -> String {
        render_watchdog_launcher_vbs(
            &self.executable.to_string_lossy(),
            &WatchdogTaskArgs {
                endpoint: &self.endpoint,
                lifecycle: &self.lifecycle.to_string_lossy(),
                state: &self.state.to_string_lossy(),
                task: &self.broker_task,
                runtime_manifest: &self.runtime_manifest.to_string_lossy(),
            },
        )
    }

    /// The task definition, whose trigger first fires at `now_ms` plus [`WATCHDOG_START_DELAY_SECS`].
    pub fn task_xml(&self, now_ms: u64) -> String {
        render_watchdog_task_definition(&self.author, &self.user_id, &self.launcher_path().to_string_lossy(), WSCRIPT_PATH, &start_boundary(now_ms))
    }
}

/// `YYYY-MM-DDTHH:MM:SSZ` for the trigger's first pass: `now_ms` plus the start delay, whole seconds, UTC.
pub fn start_boundary(now_ms: u64) -> String {
    let text = iso8601_utc_millis(now_ms.saturating_add(WATCHDOG_START_DELAY_SECS * 1000));
    format!("{}Z", &text[..19])
}

impl WatchdogControl for TaskWatchdog {
    fn name(&self) -> String {
        self.task_name.clone()
    }

    fn executable(&self) -> PathBuf {
        self.executable.clone()
    }

    fn is_registered(&self, runner: &dyn CommandRunner) -> bool {
        runner.run("schtasks", &["/Query", "/TN", &self.task_name]).is_ok_and(|output| output.status == 0)
    }

    fn pause(&self, runner: &dyn CommandRunner) -> RkResult<()> {
        if !self.is_registered(runner) {
            return Ok(());
        }
        // Ending the task ends a pass that is running; disabling keeps the next one from starting.
        let _ = runner.run("schtasks", &["/End", "/TN", &self.task_name]);
        run_ok(runner, "schtasks", &["/Change", "/TN", &self.task_name, "/DISABLE"]).map(|_| ())
    }

    fn install(&self, runner: &dyn CommandRunner, now_ms: u64) -> RkResult<WatchdogInstall> {
        if !self.executable.is_file() {
            self.remove(runner)?;
            return Ok(missing_executable(&self.executable));
        }
        write_atomic(&self.launcher_path(), self.launcher().as_bytes(), 0o644, Platform::Windows)?;
        let xml = self.task_xml_path();
        write_atomic(&xml, &task_definition_bytes(&self.task_xml(now_ms)), 0o644, Platform::Windows)?;
        // `/F` replaces the task, and the definition's `Enabled` re-enables one that a cutover paused; the new start boundary delays the first pass.
        run_ok(runner, "schtasks", &["/Create", "/TN", &self.task_name, "/XML", &xml.to_string_lossy(), "/F"])?;
        Ok(WatchdogInstall::Registered)
    }

    fn resume(&self, runner: &dyn CommandRunner, now_ms: u64) -> RkResult<WatchdogInstall> {
        if !self.task_xml_path().is_file() {
            return Ok(WatchdogInstall::Skipped("none was registered".to_owned()));
        }
        self.install(runner, now_ms)
    }

    fn remove(&self, runner: &dyn CommandRunner) -> RkResult<()> {
        if self.is_registered(runner) {
            let _ = runner.run("schtasks", &["/End", "/TN", &self.task_name]);
            run_ok(runner, "schtasks", &["/Delete", "/TN", &self.task_name, "/F"])?;
        }
        remove_file_if_present(&self.launcher_path())?;
        remove_file_if_present(&self.task_xml_path())
    }
}

/// The readback's `watchdog` record: whether the service manager knows the watchdog, and what it runs.
pub fn readback_record(watchdog: &dyn WatchdogControl, runner: &dyn CommandRunner) -> Value {
    json!({
        "registered": watchdog.is_registered(runner),
        "name": watchdog.name(),
        "executable": watchdog.executable().to_string_lossy(),
        "intervalSecs": WATCHDOG_INTERVAL_SECS,
    })
}

/// Adds `watchdog` to the install readback in `control_root` (the file a committed cutover wrote), keeping every other field. A control root with no
/// readback has nothing to add it to.
pub fn record_in_readback(control_root: &Path, record: &Value) -> RkResult<()> {
    let path = control_root.join(READBACK_FILE);
    let text = match fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(RkError::new(format!("install readback {}: {error}", path.display()))),
    };
    let mut body: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("install readback {} is not valid JSON: {error}", path.display())))?;
    let Some(object) = body.as_object_mut() else {
        return Err(RkError::new(format!("install readback {} is not a JSON object", path.display())));
    };
    object.insert("watchdog".to_owned(), record.clone());
    let out = format!("{}\n", serde_json::to_string_pretty(&body).map_err(|error| RkError::new(error.to_string()))?);
    rustright_core::fs::atomic_write_private(&path, out.as_bytes()).map_err(|error| RkError::new(format!("cannot write {}: {error}", path.display())))
}

/// What the cutover command does for the watchdog once the cutover has ended. `committed`: the broker was replaced, so the watchdog is installed from the
/// new runtime and the readback records it. Otherwise it is resumed as it was. The returned note is for the command's output, `None` when there is nothing
/// to say. Never fails the cutover, whose outcome is already decided.
pub fn finish_cutover(watchdog: &dyn WatchdogControl, runner: &dyn CommandRunner, control_root: &Path, committed: bool, now_ms: u64) -> Option<String> {
    let outcome = if committed { watchdog.install(runner, now_ms) } else { watchdog.resume(runner, now_ms) };
    let note = match outcome {
        Ok(WatchdogInstall::Registered) => Some(format!("{} registered (one pass every {WATCHDOG_INTERVAL_SECS} s)", watchdog.name())),
        Ok(WatchdogInstall::Skipped(reason)) if committed => Some(format!("{} not registered: {reason}", watchdog.name())),
        Ok(WatchdogInstall::Skipped(_)) => None,
        Err(error) => Some(format!("{} NOT registered: {}", watchdog.name(), error.message)),
    };
    if committed {
        if let Err(error) = record_in_readback(control_root, &readback_record(watchdog, runner)) {
            return Some(format!("{}; the install readback was not updated: {}", note.unwrap_or_default(), error.message));
        }
    }
    note
}
