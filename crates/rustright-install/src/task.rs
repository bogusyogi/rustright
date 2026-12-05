//! Windows scheduled task: the Task Scheduler XML, the hidden-window WSH launcher, PID
//! selection, the bounded stop that waits for the named pipe to release, and the
//! `Service` implementation. Port of `runtime-cutover-windows.mjs` and the stop and
//! restart parts of `runtime-cutover-windows-cli.mjs`.
//!
//! Task model (unchanged from Node): one current-user task with `InteractiveToken`,
//! `LeastPrivilege`, a logon trigger scoped to that user (`<UserId>`: Windows lets only an administrator register a trigger for any user's logon, so
//! a new entry such as `RustRightBrokerB` was refused with Access is denied; Dell, 2026-11-04) and `RestartOnFailure`. The task runs
//! `wscript.exe //B <launcher>`, and the launcher starts the broker with window style 0, waits for it, and starts it again after a crash.
//! Only the program changes: the broker is `<root>\runtime\rustright-broker.exe`, one fixed path
//! that the launcher and the task name directly (no link, no digest folder; Adrian, 2026-10-17).
//!
//! Every `schtasks`, `powershell` and `taskkill` call goes through the injected runner.

use crate::health::{handshake, Timing};
use crate::runner::{run_ok, CommandRunner};
use crate::runtime::{binary_name, legacy_runtime_dir, read_manifest, BROKER_STEM, LIVE_DIR, RUNTIME_MANIFEST_FILE};
use crate::service::{ActivationCandidate, ProcessState, RollbackOutcome, Service, ServiceInstance, StopProof};
use crate::transport::BrokerTransport;
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use rustright_protocol::{BrokerRequest, EnvelopeRequest, INSTALLED_BROKER_PROTOCOL};
use serde_json::Value;
use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

/// Default scheduled-task name. Node `TASK_NAME` in bootstrap-windows-cli.mjs.
pub const DEFAULT_TASK_NAME: &str = rustright_config::identity::WINDOWS_TASK_NAME;
/// Default WSH host. Node `wscriptPath`.
pub const WSCRIPT_PATH: &str = r"C:\Windows\System32\wscript.exe";
/// File name of the launcher inside the managed root. Node `broker-launch.vbs`.
pub const LAUNCHER_FILE: &str = "broker-launch.vbs";
/// File name of the rendered task definition inside the managed root.
pub const TASK_XML_FILE: &str = "rustright-broker-task.xml";

fn escape_xml(value: &str) -> String {
    value.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;").replace('"', "&quot;")
}

/// The Task Scheduler XML. With a launcher the action runs `wscript.exe //B //NoLogo <launcher>`;
/// without one it runs `broker` directly with `config` as its argument. Node `renderTaskDefinition`.
pub fn render_task_definition(broker: &str, config: &str, author: &str, user_id: &str, launcher: Option<&str>, wscript: &str) -> String {
    let (command, arguments) = match launcher {
        Some(launcher) => (wscript.to_owned(), format!("//B //NoLogo \"{launcher}\"")),
        None => (broker.to_owned(), format!("\"{config}\"")),
    };
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-16\"?>\n\
<Task version=\"1.4\" xmlns=\"http://schemas.microsoft.com/windows/2004/02/mit/task\">\n\
  <RegistrationInfo>\n\
    <Author>{author}</Author>\n\
    <Description>RustRight managed build broker (v2)</Description>\n\
  </RegistrationInfo>\n\
  <Triggers>\n\
    <LogonTrigger>\n\
      <Enabled>true</Enabled>\n\
      <UserId>{user}</UserId>\n\
    </LogonTrigger>\n\
  </Triggers>\n\
  <Principals>\n\
    <Principal id=\"Author\">\n\
      <UserId>{user}</UserId>\n\
      <LogonType>InteractiveToken</LogonType>\n\
      <RunLevel>LeastPrivilege</RunLevel>\n\
    </Principal>\n\
  </Principals>\n\
  <Settings>\n\
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\n\
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>\n\
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>\n\
    <StartWhenAvailable>true</StartWhenAvailable>\n\
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>\n\
    <AllowHardTerminate>true</AllowHardTerminate>\n\
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>\n\
    <Hidden>true</Hidden>\n\
    <Priority>5</Priority>\n\
    <RestartOnFailure>\n\
      <Interval>PT1M</Interval>\n\
      <Count>999</Count>\n\
    </RestartOnFailure>\n\
  </Settings>\n\
  <Actions Context=\"Author\">\n\
    <Exec>\n\
      <Command>{command}</Command>\n\
      <Arguments>{arguments}</Arguments>\n\
    </Exec>\n\
  </Actions>\n\
</Task>\n",
        author = escape_xml(author),
        user = escape_xml(user_id),
        command = escape_xml(&command),
        arguments = escape_xml(&arguments),
    )
}

/// Seconds the launcher waits before it starts a broker that exited with an error again (the task's own `RestartOnFailure` interval).
pub const LAUNCHER_RESTART_SECONDS: u32 = 60;

/// The WSH launcher that runs the broker hidden (window style 0) and keeps it running (F-13). It waits for the broker; a broker that exits with an error
/// (a crash) is started again after [`LAUNCHER_RESTART_SECONDS`], and one that exits 0 ends the launcher with it. This is the Windows counterpart of
/// launchd's `KeepAlive`: it does not rely on Task Scheduler restarting a task whose action returned non-zero. Stopping is unchanged: `schtasks /End`
/// ends the launcher first, then [`stop_managed_task`] waits for the pipe and reaps the broker, so nothing is left to start it again.
pub fn render_launcher_vbs(broker: &str, config: &str) -> String {
    let quote = |value: &str| format!("\"\"{}\"\"", value.replace('"', ""));
    [
        "' RustRight managed broker launcher (generated by runtime cutover).".to_owned(),
        "' Runs the broker hidden (window style 0) in the interactive session:".to_owned(),
        "' a visible console here gets closed by operators, killing the broker,".to_owned(),
        "' while non-interactive principals (S4U) produce a pipe DACL that".to_owned(),
        "' interactive clients cannot open.".to_owned(),
        "' It waits for the broker and starts it again after a crash; a clean exit (0) ends it.".to_owned(),
        "Set shell = CreateObject(\"WScript.Shell\")".to_owned(),
        "Do".to_owned(),
        format!("  rc = shell.Run(\"{} {}\", 0, True)", quote(broker), quote(config)),
        "  If rc = 0 Then Exit Do".to_owned(),
        format!("  WScript.Sleep {}", u64::from(LAUNCHER_RESTART_SECONDS) * 1000),
        "Loop".to_owned(),
        "WScript.Quit rc".to_owned(),
        String::new(),
    ]
    .join("\r\n")
}

/// The name of the watchdog's scheduled task: the broker's task name plus `Watchdog`.
pub fn watchdog_task_name(broker_task: &str) -> String {
    format!("{broker_task}Watchdog")
}

/// The Windows flags of `rustright-watchdog`. `--runtime` is left out: the probe then reads the broker's health without a runtime identity, and the
/// identity the restart needs is read from `runtime_manifest` at restart time, so a cutover never leaves a stale identity in the task.
#[derive(Debug, Clone, Copy)]
pub struct WatchdogTaskArgs<'a> {
    /// The broker's named pipe.
    pub endpoint: &'a str,
    pub lifecycle: &'a str,
    pub state: &'a str,
    /// The broker's scheduled task, which the watchdog restarts.
    pub task: &'a str,
    pub runtime_manifest: &'a str,
}

/// The flags in the order the launcher passes them.
pub fn watchdog_arguments(args: &WatchdogTaskArgs<'_>) -> Vec<(&'static str, String)> {
    vec![
        ("--endpoint", args.endpoint.to_owned()),
        ("--lifecycle", args.lifecycle.to_owned()),
        ("--state", args.state.to_owned()),
        ("--task", args.task.to_owned()),
        ("--runtime-manifest", args.runtime_manifest.to_owned()),
    ]
}

/// The WSH launcher of the watchdog task: it runs one watchdog pass with window style 0, so no console shows, and ends with the pass's exit code. The
/// task's repetition starts the next pass; nothing here loops.
pub fn render_watchdog_launcher_vbs(executable: &str, args: &WatchdogTaskArgs<'_>) -> String {
    let quote = |value: &str| format!("\"\"{}\"\"", value.replace('"', ""));
    let mut command = quote(executable);
    for (flag, value) in watchdog_arguments(args) {
        command.push(' ');
        command.push_str(flag);
        command.push(' ');
        command.push_str(&quote(&value));
    }
    [
        "' RustRight watchdog launcher (generated by runtime cutover).".to_owned(),
        "' Runs one watchdog pass hidden (window style 0) in the interactive session;".to_owned(),
        "' the scheduled task starts the next pass.".to_owned(),
        "Set shell = CreateObject(\"WScript.Shell\")".to_owned(),
        format!("rc = shell.Run(\"{command}\", 0, True)"),
        "WScript.Quit rc".to_owned(),
        String::new(),
    ]
    .join("\r\n")
}

/// The Task Scheduler XML of the watchdog: the broker task's principal (the current user, `InteractiveToken`, `LeastPrivilege`, no stored password), a
/// time trigger that repeats every [`crate::watchdog::WATCHDOG_INTERVAL_SECS`] seconds with no end, and an action that runs
/// `wscript.exe //B //NoLogo <launcher>`, as the broker's task does, so no console window shows. `start_boundary` is when the first pass runs.
pub fn render_watchdog_task_definition(author: &str, user_id: &str, launcher: &str, wscript: &str, start_boundary: &str) -> String {
    let arguments = format!("//B //NoLogo \"{launcher}\"");
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-16\"?>\n\
<Task version=\"1.4\" xmlns=\"http://schemas.microsoft.com/windows/2004/02/mit/task\">\n\
  <RegistrationInfo>\n\
    <Author>{author}</Author>\n\
    <Description>RustRight broker watchdog (one pass every minute)</Description>\n\
  </RegistrationInfo>\n\
  <Triggers>\n\
    <TimeTrigger>\n\
      <Repetition>\n\
        <Interval>PT{minutes}M</Interval>\n\
      </Repetition>\n\
      <StartBoundary>{start}</StartBoundary>\n\
      <Enabled>true</Enabled>\n\
    </TimeTrigger>\n\
  </Triggers>\n\
  <Principals>\n\
    <Principal id=\"Author\">\n\
      <UserId>{user}</UserId>\n\
      <LogonType>InteractiveToken</LogonType>\n\
      <RunLevel>LeastPrivilege</RunLevel>\n\
    </Principal>\n\
  </Principals>\n\
  <Settings>\n\
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\n\
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>\n\
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>\n\
    <StartWhenAvailable>false</StartWhenAvailable>\n\
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>\n\
    <AllowHardTerminate>true</AllowHardTerminate>\n\
    <ExecutionTimeLimit>PT30M</ExecutionTimeLimit>\n\
    <Hidden>true</Hidden>\n\
    <Priority>5</Priority>\n\
    <Enabled>true</Enabled>\n\
  </Settings>\n\
  <Actions Context=\"Author\">\n\
    <Exec>\n\
      <Command>{command}</Command>\n\
      <Arguments>{arguments}</Arguments>\n\
    </Exec>\n\
  </Actions>\n\
</Task>\n",
        minutes = crate::watchdog::WATCHDOG_INTERVAL_SECS / 60,
        start = escape_xml(start_boundary),
        author = escape_xml(author),
        user = escape_xml(user_id),
        command = escape_xml(wscript),
        arguments = escape_xml(&arguments),
    )
}

/// Encodes a task definition the way `schtasks /XML` expects: UTF-16LE with a byte-order mark.
pub fn task_definition_bytes(xml: &str) -> Vec<u8> {
    let mut bytes = vec![0xff, 0xfe];
    for unit in xml.encode_utf16() {
        bytes.extend_from_slice(&unit.to_le_bytes());
    }
    bytes
}

fn executable_basename(value: &str) -> String {
    let name = value.rsplit(['\\', '/']).next().unwrap_or("");
    name.to_ascii_lowercase().strip_suffix(".exe").map(str::to_owned).unwrap_or_else(|| name.to_ascii_lowercase())
}

/// Windows-style normalisation for comparison: `/` becomes `\`, runs collapse, case folds.
fn normalize_windows_path(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    let mut previous_separator = false;
    for ch in value.replace('/', "\\").to_ascii_lowercase().chars() {
        let separator = ch == '\\';
        if separator && previous_separator {
            continue;
        }
        out.push(ch);
        previous_separator = separator;
    }
    out
}

/// Of several `Win32_Process` rows, the ones started last (`Started`, the creation time as a file time). Rows without one, and a single row, are returned
/// as they are.
fn newest_process(rows: Vec<Value>) -> Vec<Value> {
    let newest = rows.iter().filter_map(|row| row.get("Started").and_then(Value::as_i64)).max();
    match newest {
        Some(newest) if rows.len() > 1 => rows.into_iter().filter(|row| row.get("Started").and_then(Value::as_i64) == Some(newest)).collect(),
        _ => rows,
    }
}

/// PowerShell emits no bytes for an empty pipeline; malformed or unexpected output is not proof of absence.
fn process_rows(stdout: &str) -> RkResult<Vec<Value>> {
    let output = stdout.trim().trim_start_matches('\u{feff}');
    if output.is_empty() {
        return Ok(Vec::new());
    }
    let parsed: Value = serde_json::from_str(output).map_err(|error| RkError::new(format!("cannot parse broker process census: {error}")))?;
    let rows = match parsed {
        Value::Array(rows) => rows,
        Value::Object(_) => vec![parsed],
        Value::Null => Vec::new(),
        _ => return Err(RkError::new("broker process census returned an unexpected value")),
    };
    if rows.iter().any(|row| !row.is_object()) {
        return Err(RkError::new("broker process census returned an invalid row"));
    }
    Ok(rows)
}

/// The PID of the process running exactly `program`, from `Win32_Process` rows.
/// Rows are matched on executable basename and normalised path. Node `selectWindowsNodePid`.
pub fn select_program_pid(rows: &[Value], program: &str) -> Option<i64> {
    let expected_name = executable_basename(program);
    let expected_path = normalize_windows_path(program);
    rows.iter().find_map(|row| {
        let name = row.get("Name").and_then(Value::as_str)?;
        let path = row.get("ExecutablePath").and_then(Value::as_str)?;
        (executable_basename(name) == expected_name && normalize_windows_path(path) == expected_path).then(|| row.get("ProcessId").and_then(Value::as_i64)).flatten().filter(|pid| *pid > 0)
    })
}

/// [`select_program_pid`], retried with both sides resolved through `resolve`. This covers an
/// NVM junction on one side and the physical versioned path on the other. Node `selectWindowsNodePidResolved`.
pub fn select_program_pid_resolved(rows: &[Value], program: &str, resolve: &dyn Fn(&str) -> String) -> Option<i64> {
    if let Some(pid) = select_program_pid(rows, program) {
        return Some(pid);
    }
    let physical = resolve(program);
    if let Some(pid) = select_program_pid(rows, &physical) {
        return Some(pid);
    }
    let resolved: Vec<Value> = rows
        .iter()
        .map(|row| match row.get("ExecutablePath").and_then(Value::as_str) {
            Some(path) => {
                let mut copy = row.clone();
                copy["ExecutablePath"] = Value::String(resolve(path));
                copy
            }
            None => row.clone(),
        })
        .collect();
    select_program_pid(&resolved, &physical)
}

/// Canonical path of an existing file, or the input unchanged. Used as the resolver in production.
pub fn resolve_existing_path(value: &str) -> String {
    rustright_core::canonicalize(value).map(|path| path.to_string_lossy().into_owned()).unwrap_or_else(|_| value.to_owned())
}

/// Quotes a value for a single-quoted PowerShell string. Node `quotePowerShell`.
pub fn quote_powershell(value: &str) -> String {
    value.replace('\'', "''")
}

/// The `<Priority>` the broker's task runs at: the normal band (4-6). Task Scheduler's default is 7, which starts the
/// broker BelowNormal with low I/O and memory priority, and every admission check and compile it spawns inherits that.
pub const TASK_PRIORITY: u8 = 5;

/// Ensures the task exists and is enabled. An existing task is re-enabled under its ACL, not re-created, unless its
/// `<Priority>` is not [`TASK_PRIORITY`]: then the cutover rewrites it from `task_xml` (BR14), because `/Change` cannot set
/// the priority and the rewrite needs an elevated shell, as the cutover already does. Node `ensureWindowsTaskRegistered`.
pub fn ensure_task_registered(runner: &dyn CommandRunner, task_name: &str, task_xml: Option<&Path>) -> RkResult<(bool, bool)> {
    let registered = runner.run("schtasks", &["/Query", "/TN", task_name])?.status == 0;
    if registered {
        if let Some(xml) = task_xml {
            let exported = runner.run("schtasks", &["/Query", "/TN", task_name, "/XML"])?;
            // The export may be UTF-16 when decoded as bytes: the NULs are dropped before the element is looked for.
            let priority = exported.stdout.replace('\0', "");
            if exported.status != 0 || !priority.contains(&format!("<Priority>{TASK_PRIORITY}</Priority>")) {
                let xml_text = xml.to_string_lossy().into_owned();
                run_ok(runner, "schtasks", &["/Create", "/TN", task_name, "/XML", &xml_text, "/F"])?;
            }
        }
        run_ok(runner, "schtasks", &["/Change", "/TN", task_name, "/ENABLE"])?;
        return Ok((true, true));
    }
    let xml = task_xml.ok_or_else(|| RkError::new("absolute taskXmlPath is required when the scheduled task is unregistered"))?;
    let xml_text = xml.to_string_lossy().into_owned();
    run_ok(runner, "schtasks", &["/Create", "/TN", task_name, "/XML", &xml_text, "/F"])?;
    Ok((true, false))
}

/// Parameters for [`stop_managed_task`]. The reachability probe and the clock are injected.
pub struct StopParams<'a> {
    pub task_name: &'a str,
    /// Broker config and runtime script, for finding an orphaned broker. Both must be set to reap.
    pub config_path: Option<&'a str>,
    pub broker_script: Option<&'a str>,
    /// A second spelling of the broker path (a legacy `runtime-<digest>` one a migrating host may still run), when it differs.
    pub alt_broker_script: Option<&'a str>,
    pub pipe_release_timeout_ms: u64,
    pub pipe_poll_interval_ms: u64,
    pub orphan_takeover_ms: u64,
}

/// Ends the task, waits for the named pipe to release, reaps an owned orphan if the pipe stays
/// held, and fails closed if it is still reachable at the deadline. Node `stopManagedTask`.
/// `reachable` reports whether the pipe still accepts connections. `now` and `sleep_ms` are injected.
pub fn stop_managed_task(runner: &dyn CommandRunner, params: &StopParams<'_>, reachable: &dyn Fn() -> bool, now: &dyn Fn() -> u64, sleep_ms: &dyn Fn(u64)) -> RkResult<StopProof> {
    let end = || {
        let _ = runner.run("schtasks", &["/End", "/TN", params.task_name]);
    };
    end();
    let _ = runner.run("schtasks", &["/Change", "/TN", params.task_name, "/DISABLE"]);
    let started = now();
    let deadline = started.saturating_add(params.pipe_release_timeout_ms);
    let mut re_ended = false;
    let mut forced = Vec::new();
    loop {
        if !reachable() {
            return Ok(StopProof { target: params.task_name.to_owned(), listener_open: false });
        }
        if now() >= deadline {
            return Err(RkError::new("managed broker listener remains reachable after stop"));
        }
        if !re_ended && now() > deadline.saturating_sub(params.pipe_release_timeout_ms * 2 / 3) {
            end();
            re_ended = true;
        }
        let takeover = params.orphan_takeover_ms.min(params.pipe_release_timeout_ms / 2);
        if forced.is_empty() && now().saturating_sub(started) >= takeover {
            forced = reap_owned_orphans(runner, params)?;
        }
        sleep_ms(params.pipe_poll_interval_ms);
    }
}

/// Kills node processes that run exactly this config and runtime script. Returns their PIDs.
fn reap_owned_orphans(runner: &dyn CommandRunner, params: &StopParams<'_>) -> RkResult<Vec<i64>> {
    let (Some(config), Some(script)) = (params.config_path, params.broker_script) else {
        return Ok(Vec::new());
    };
    let alt = params.alt_broker_script.unwrap_or(script);
    let command = format!(
        // The first cutover stops a Node broker (`node.exe ... broker.mjs <config>`); later
        // ones stop a Rust broker. Either way the process must run exactly this config. A broker started
        // through the legacy `runtime-current` link (by the old VBS launcher) is matched too: ending the
        // task kills only the launcher, so that broker is left running.
        "@(Get-CimInstance Win32_Process | Where-Object {{ $_.CommandLine -like '*{}*' -and (($_.Name -ieq 'rustright-broker.exe' -and ($_.CommandLine -like '*{}*' -or $_.CommandLine -like '*{}*' -or $_.CommandLine -like '*runtime-current*rustright-broker.exe*')) -or ($_.Name -ieq 'node.exe' -and $_.CommandLine -like '*build-control-broker*broker.mjs*')) }} | Select-Object -ExpandProperty ProcessId) | ConvertTo-Json -Compress",
        quote_powershell(config),
        quote_powershell(script),
        quote_powershell(alt)
    );
    let stdout = run_ok(runner, "powershell", &["-NoProfile", "-NonInteractive", "-Command", &command])?;
    let parsed: Value = serde_json::from_str(stdout.trim()).unwrap_or(Value::Array(Vec::new()));
    let items = match parsed {
        Value::Array(items) => items,
        other => vec![other],
    };
    let mut pids = Vec::new();
    for item in items {
        if let Some(pid) = item.as_i64().filter(|pid| *pid > 0) {
            run_ok(runner, "taskkill", &["/PID", &pid.to_string(), "/T", "/F"])?;
            pids.push(pid);
        }
    }
    Ok(pids)
}

/// Polls until `pid` is no longer reported alive, up to `timeout_ms`. True when it exited.
pub fn wait_for_pid_exit(alive: &dyn Fn(i64) -> bool, pid: i64, timeout_ms: u64, poll_ms: u64, now: &dyn Fn() -> u64, sleep_ms: &dyn Fn(u64)) -> bool {
    let deadline = now().saturating_add(timeout_ms);
    loop {
        if !alive(pid) {
            return true;
        }
        if now() >= deadline {
            return false;
        }
        sleep_ms(poll_ms.max(1));
    }
}

/// The Windows service backend. Holds the names and paths the task refers to.
pub struct TaskService<'a> {
    pub task_name: String,
    /// The named pipe, `\\.\pipe\...`.
    pub endpoint: String,
    /// Root holding the launcher and the task XML (the control root). A host not yet cut over still has its
    /// runtime here too. Node `externalRoot`.
    pub root: PathBuf,
    /// The runtime root, holding the fixed `runtime\`, `runtime.next` and `runtime.previous`.
    pub runtime_root: PathBuf,
    /// The config the broker runs with.
    pub config_path: PathBuf,
    pub runner: &'a dyn CommandRunner,
    pub transport: &'a dyn BrokerTransport,
    pub timing: Timing<'a>,
    /// Open v1 request count. A non-zero count refuses the restart. Node `drainProbe`.
    pub drain_open: &'a dyn Fn() -> RkResult<u64>,
    /// Whether the pipe still accepts connections. Node's `netModule` probe.
    pub reachable: &'a dyn Fn(&str) -> bool,
    pub resolve: &'a dyn Fn(&str) -> String,
    pub author: String,
    pub user_id: String,
    pub poll_ms: u64,
    pub stop: StopTiming,
}

/// Upper bound on waiting for a stopped broker PID to exit.
pub const PID_EXIT_TIMEOUT_MS: u64 = 300_000;
/// How long the broker may take to exit after `SHUTDOWN` before `schtasks /End` ends it. It must exceed the broker's longest shutdown, which
/// the macOS `ExitTimeOut` (`launchd::LAUNCHD_EXIT_TIMEOUT_SECS`) is sized to: a stop that cuts it short abandons the jobs the shutdown was
/// still journaling.
pub const SHUTDOWN_EXIT_TIMEOUT_MS: u64 = 180_000;

/// Timing knobs for the stop sequence. Node defaults: 20 s release, 250 ms poll, 5 s takeover.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct StopTiming {
    pub pipe_release_timeout_ms: u64,
    pub pipe_poll_interval_ms: u64,
    pub orphan_takeover_ms: u64,
    /// How long to wait for the stopped broker process itself to exit (it can sit in kernel I/O for minutes).
    pub pid_exit_timeout_ms: u64,
    /// How long to wait for the broker to exit on its own after `SHUTDOWN`, before the stop falls back to `schtasks /End`.
    pub shutdown_exit_timeout_ms: u64,
    /// Whether a stop that finds the pipe still held kills every broker process that runs this config and runtime path (an orphan the task no longer owns).
    /// Off for the other entry of a handover (interface item 22): the old broker, still finishing its jobs, runs the same command line, and is no orphan.
    pub reap_orphans: bool,
}

impl Default for StopTiming {
    fn default() -> Self {
        Self {
            pipe_release_timeout_ms: 20_000,
            pipe_poll_interval_ms: 250,
            orphan_takeover_ms: 5_000,
            pid_exit_timeout_ms: PID_EXIT_TIMEOUT_MS,
            shutdown_exit_timeout_ms: SHUTDOWN_EXIT_TIMEOUT_MS,
            reap_orphans: true,
        }
    }
}

impl TaskService<'_> {
    fn now(&self) -> u64 {
        self.timing.clock.now_ms()
    }

    fn remaining(&self, deadline: u64) -> u64 {
        deadline.saturating_sub(self.now()).max(1)
    }

    fn broker_path(&self, runtime_dir: &Path) -> String {
        runtime_dir.join(binary_name(BROKER_STEM, Platform::Windows)).to_string_lossy().into_owned()
    }

    /// The one fixed broker path: `<runtime_root>\runtime\rustright-broker.exe`.
    fn current_script(&self) -> PathBuf {
        self.runtime_root.join(LIVE_DIR).join(binary_name(BROKER_STEM, Platform::Windows))
    }

    /// The broker a host that has not yet moved to the runtime root still runs: inside the legacy
    /// `runtime-<digest>` directory a leftover `runtime-current` link selects, or in `<root>\runtime` under the
    /// control root. The fixed path when there is neither.
    fn legacy_script(&self) -> PathBuf {
        let exe = binary_name(BROKER_STEM, Platform::Windows);
        if let Some(dir) = legacy_runtime_dir(&self.root) {
            return dir.join(exe);
        }
        let in_control_root = self.root.join(LIVE_DIR);
        if in_control_root != self.runtime_root.join(LIVE_DIR) && in_control_root.is_dir() {
            return in_control_root.join(exe);
        }
        self.current_script()
    }

    /// The live broker PID found from the process table, or `None`. Node `livePid`.
    fn live_pid(&self) -> RkResult<Option<i64>> {
        let script = self.current_script().to_string_lossy().into_owned();
        let config = self.config_path.to_string_lossy().into_owned();
        let concrete = self.legacy_script().to_string_lossy().into_owned();
        // The launcher names the fixed path; a not-yet-migrated host's broker still runs from its legacy directory.
        let command = format!(
            "$ErrorActionPreference = 'Stop'; Get-CimInstance Win32_Process | Where-Object {{ $_.Name -ieq 'rustright-broker.exe' -and $_.CommandLine -like '*{}*' }} | Select-Object ProcessId,Name,ExecutablePath,CommandLine,@{{n='Started';e={{$_.CreationDate.ToFileTimeUtc()}}}} | ConvertTo-Json -Compress",
            quote_powershell(&config)
        );
        let stdout = run_ok(self.runner, "powershell", &["-NoProfile", "-NonInteractive", "-Command", &command])?;
        let rows = process_rows(&stdout)?;
        let brokers: Vec<Value> =
            rows.into_iter().filter(|row| row.get("CommandLine").and_then(Value::as_str).is_some_and(|line| (line.contains(&script) || line.contains(&concrete)) && line.contains(&config))).collect();
        // During a handover (interface item 22) two brokers run the same command line: the old one finishing its jobs and the new one. The service this
        // looks for is the newest.
        let brokers = newest_process(brokers);
        Ok(select_program_pid_resolved(&brokers, &script, self.resolve))
    }

    /// Polls until the task reports a PID other than `previous`. Node `waitForPid`.
    fn wait_for_pid(&self, previous: Option<i64>, deadline: u64, timeout_ms: u64) -> RkResult<i64> {
        let mut last = None;
        while self.now() <= deadline {
            if let Ok(Some(pid)) = self.live_pid() {
                last = Some(pid);
                if Some(pid) != previous {
                    return Ok(pid);
                }
            }
            (self.timing.sleep_ms)(self.poll_ms.min(self.remaining(deadline)));
        }
        let suffix = last.map(|pid| format!(" (PID {pid})")).unwrap_or_default();
        Err(RkError::new(format!("scheduled task did not produce a new live PID within {timeout_ms}ms{suffix}")))
    }

    fn launcher_path(&self) -> PathBuf {
        self.root.join(LAUNCHER_FILE)
    }

    fn task_xml_path(&self) -> PathBuf {
        self.root.join(TASK_XML_FILE)
    }

    /// Asks the running broker to stop itself with `SHUTDOWN` and waits for its process to exit, so it winds down as it does on a SIGTERM
    /// (idempotent jobs are suspended into the journal and re-run on the next broker). `schtasks /End` terminates the process and never gives
    /// the broker that chance. True only when the broker acknowledged and the process exited within `shutdown_exit_timeout_ms`; any other outcome
    /// (unreachable, refused by a broker that predates `SHUTDOWN`, no reply, still alive) leaves the stop to `schtasks /End`.
    fn request_graceful_stop(&self, pid: Option<i64>) -> bool {
        let Some(pid) = pid else { return false };
        if !(self.reachable)(&self.endpoint) {
            return false;
        }
        let live = rustright_service::cutover::live_runtime_dir(&self.runtime_root, &self.root);
        let Ok(identity) = crate::cutover::load_manifest_identity(&live.join(RUNTIME_MANIFEST_FILE)) else { return false };
        let request = BrokerRequest::Shutdown(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: identity.for_installed_broker() });
        let Ok(value) = serde_json::to_value(&request) else { return false };
        let kind = |event: &Value| event.get("type").and_then(Value::as_str).map(str::to_owned);
        let answered = |events: &[Value]| events.iter().any(|event| matches!(kind(event).as_deref(), Some("SHUTTING_DOWN" | "RESULT")));
        let timeout = Duration::from_millis(self.stop.pipe_release_timeout_ms);
        let Ok(events) = self.transport.exchange(&self.endpoint, &value, timeout, &answered) else { return false };
        if !events.iter().any(|event| kind(event).as_deref() == Some("SHUTTING_DOWN")) {
            return false;
        }
        let alive = |pid: i64| self.live_pid().map_or(true, |live| live == Some(pid));
        wait_for_pid_exit(&alive, pid, self.stop.shutdown_exit_timeout_ms, self.stop.pipe_poll_interval_ms, &|| self.now(), self.timing.sleep_ms)
    }

    fn end_task(&self) {
        let _ = self.runner.run("schtasks", &["/End", "/TN", &self.task_name]);
    }

    fn run_task(&self) -> RkResult<()> {
        run_ok(self.runner, "schtasks", &["/Run", "/TN", &self.task_name]).map(|_| ())
    }

    fn prior_manifest_identity(&self, prior: &str) -> Option<rustright_protocol::RuntimeIdentity> {
        // A name under the runtime root, or the absolute path of a legacy runtime still under the control root.
        read_manifest(&self.runtime_root.join(prior)).ok().and_then(|manifest| manifest.identity().ok())
    }
}

impl Service for TaskService<'_> {
    fn domain_available(&self) -> RkResult<bool> {
        Ok(true)
    }

    fn stop(&self) -> RkResult<StopProof> {
        let script = self.current_script().to_string_lossy().into_owned();
        let concrete = self.legacy_script().to_string_lossy().into_owned();
        let config = self.config_path.to_string_lossy().into_owned();
        let old_pid = self.live_pid()?;
        // Graceful first. Whatever the outcome, the stop below still ends the launcher, disables the task and proves the pipe closed.
        let _ = self.request_graceful_stop(old_pid);
        let params = StopParams {
            task_name: &self.task_name,
            config_path: if self.stop.reap_orphans { Some(config.as_str()) } else { None },
            broker_script: Some(&script),
            alt_broker_script: Some(&concrete),
            pipe_release_timeout_ms: self.stop.pipe_release_timeout_ms,
            pipe_poll_interval_ms: self.stop.pipe_poll_interval_ms,
            orphan_takeover_ms: self.stop.orphan_takeover_ms,
        };
        let endpoint = self.endpoint.clone();
        let reachable = move || (self.reachable)(&endpoint);
        let stopped = stop_managed_task(self.runner, &params, &reachable, &|| self.now(), self.timing.sleep_ms);
        let Err(error) = stopped else { return stopped };
        let Some(pid) = old_pid else { return Err(error) };
        // The stopped process can sit in kernel I/O for minutes, holding the pipe. Wait for the
        // old PID to exit before declaring the listener stuck.
        let alive = |pid: i64| self.live_pid().map_or(true, |live| live == Some(pid));
        let exited = wait_for_pid_exit(&alive, pid, self.stop.pid_exit_timeout_ms, self.stop.pipe_poll_interval_ms, &|| self.now(), self.timing.sleep_ms);
        if exited && !reachable() {
            return Ok(StopProof { target: self.task_name.clone(), listener_open: false });
        }
        let state = if exited { "has exited but the listener is still reachable" } else { "is still alive" };
        Err(RkError::new(format!("{}: old broker PID {pid} {state} after {}ms", error.message, self.stop.pid_exit_timeout_ms)))
    }

    fn start(&self) -> RkResult<()> {
        run_ok(self.runner, "schtasks", &["/Change", "/TN", &self.task_name, "/ENABLE"])?;
        self.run_task()
    }

    fn install_definition(&self) -> RkResult<()> {
        let runtime_script = self.current_script().to_string_lossy().into_owned();
        // The launcher and the task name the fixed `runtime\` broker directly: no link a RedirectionGuard
        // caller could refuse (#9), and no per-version path, so the definition is identical across cutovers.
        let launcher_script = runtime_script.clone();
        let config = self.config_path.to_string_lossy().into_owned();
        let launcher = self.launcher_path();
        let launcher_text = launcher.to_string_lossy().into_owned();
        fs::write(&launcher, render_launcher_vbs(&launcher_script, &config)).map_err(|error| RkError::new(error.to_string()))?;
        let xml = render_task_definition(&runtime_script, &config, &self.author, &self.user_id, Some(&launcher_text), WSCRIPT_PATH);
        fs::write(self.task_xml_path(), task_definition_bytes(&xml)).map_err(|error| RkError::new(error.to_string()))
    }

    fn restart_candidate(&self, candidate: &ActivationCandidate, timeout_ms: u64) -> RkResult<ServiceInstance> {
        let open = (self.drain_open)()?;
        if open > 0 {
            return Err(RkError::new(format!("legacy broker has {open} open v1 request(s); cutover refused")));
        }
        let old = self.live_pid()?;
        self.end_task();
        ensure_task_registered(self.runner, &self.task_name, Some(&self.task_xml_path()))?;
        self.run_task()?;
        let deadline = self.now().saturating_add(timeout_ms);
        let pid = self.wait_for_pid(old, deadline, timeout_ms)?;
        let identity = handshake(self.transport, &self.endpoint, &candidate.identity, self.remaining(deadline), true, "windows runtime", &self.timing)?;
        Ok(ServiceInstance { pid, runtime_identity: Some(identity) })
    }

    fn probe_candidate(&self, candidate: &ActivationCandidate, restart: &ServiceInstance, timeout_ms: u64) -> RkResult<ServiceInstance> {
        let deadline = self.now().saturating_add(timeout_ms);
        let identity = handshake(self.transport, &self.endpoint, &candidate.identity, self.remaining(deadline), true, "windows runtime", &self.timing)?;
        let live = self.live_pid()?;
        if live != Some(restart.pid) {
            return Err(RkError::new("scheduled-task broker PID changed during probe"));
        }
        Ok(ServiceInstance { pid: restart.pid, runtime_identity: Some(identity) })
    }

    fn process_state(&self, pid: i64, runtime_dir: &Path) -> RkResult<ProcessState> {
        let not_alive = ProcessState { alive: false, runtime_path: None };
        if !runtime_dir.is_absolute() || self.live_pid()? != Some(pid) {
            return Ok(not_alive);
        }
        let command = format!("Get-CimInstance Win32_Process -Filter \"ProcessId={pid}\" | Select-Object -ExpandProperty CommandLine");
        let stdout = run_ok(self.runner, "powershell", &["-NoProfile", "-NonInteractive", "-Command", &command])?;
        let line = stdout.trim();
        let expected = self.broker_path(runtime_dir);
        let current = self.current_script().to_string_lossy().into_owned();
        let config = self.config_path.to_string_lossy().into_owned();
        let concrete = self.legacy_script().to_string_lossy().into_owned();
        let script_matches = line.contains(&expected) || line.contains(&current) || line.contains(&concrete);
        if !script_matches || !line.contains(&config) {
            return Ok(not_alive);
        }
        Ok(ProcessState { alive: true, runtime_path: Some(runtime_dir.to_path_buf()) })
    }

    fn rollback(&self, prior: Option<&str>, timeout_ms: u64) -> RkResult<RollbackOutcome> {
        let Some(prior) = prior else {
            let registered = self.runner.run("schtasks", &["/Query", "/TN", &self.task_name])?.status == 0;
            if registered {
                run_ok(self.runner, "schtasks", &["/End", "/TN", &self.task_name])?;
            }
            return Ok(RollbackOutcome { pid: None, legacy: false, stopped: true });
        };
        let old = self.live_pid()?;
        self.end_task();
        // The restored task XML (the prior definition, Priority 7 for an older install) is registered before it runs.
        self.reregister_definition()?;
        self.run_task()?;
        let deadline = self.now().saturating_add(timeout_ms);
        let pid = self.wait_for_pid(old, deadline, timeout_ms)?;
        match self.prior_manifest_identity(prior) {
            Some(identity) => {
                handshake(self.transport, &self.endpoint, &identity, self.remaining(deadline), false, "windows runtime", &self.timing)?;
                Ok(RollbackOutcome { pid: Some(pid), legacy: false, stopped: false })
            }
            None => {
                // A legacy runtime has no handshake. Its listener accepting a connection is the proof.
                if !(self.reachable)(&self.endpoint) {
                    return Err(RkError::new("legacy rollback listener timed out"));
                }
                Ok(RollbackOutcome { pid: Some(pid), legacy: true, stopped: false })
            }
        }
    }

    fn reregister_definition(&self) -> RkResult<()> {
        let xml = self.task_xml_path();
        if !xml.is_file() {
            return Ok(());
        }
        let xml_text = xml.to_string_lossy().into_owned();
        run_ok(self.runner, "schtasks", &["/Create", "/TN", &self.task_name, "/XML", &xml_text, "/F"]).map(|_| ())
    }

    fn remove_definition(&self) -> RkResult<()> {
        if self.runner.run("schtasks", &["/Query", "/TN", &self.task_name])?.status != 0 {
            return Ok(());
        }
        run_ok(self.runner, "schtasks", &["/Delete", "/TN", &self.task_name, "/F"]).map(|_| ())
    }
}

/// `restartManagedTask`: re-enables the task and runs it. Node `restartManagedTask`.
pub fn restart_managed_task(runner: &dyn CommandRunner, task_name: &str) -> RkResult<()> {
    run_ok(runner, "schtasks", &["/Change", "/TN", task_name, "/ENABLE"])?;
    run_ok(runner, "schtasks", &["/Run", "/TN", task_name]).map(|_| ())
}

#[cfg(test)]
mod tests {
    use super::{newest_process, process_rows};

    #[test]
    fn malformed_process_census_is_not_an_empty_census() {
        assert!(process_rows("").unwrap().is_empty());
        assert!(process_rows("null").unwrap().is_empty());
        assert_eq!(process_rows(r#"{"ProcessId":42}"#).unwrap().len(), 1);
        assert!(process_rows("not json").is_err());
        assert!(process_rows("123").is_err());
        assert!(process_rows("[null]").is_err());
    }

    #[test]
    fn of_two_brokers_of_one_command_line_the_newest_is_the_service() {
        let rows = vec![serde_json::json!({ "ProcessId": 10, "Started": 100 }), serde_json::json!({ "ProcessId": 20, "Started": 300 }), serde_json::json!({ "ProcessId": 30, "Started": 200 })];
        let newest = newest_process(rows);
        assert_eq!(newest.len(), 1);
        assert_eq!(newest[0]["ProcessId"], 20);
        // Rows that carry no start time, and a single row, are left as they are.
        assert_eq!(newest_process(vec![serde_json::json!({ "ProcessId": 1 }), serde_json::json!({ "ProcessId": 2 })]).len(), 2);
        assert_eq!(newest_process(vec![serde_json::json!({ "ProcessId": 1, "Started": 5 })]).len(), 1);
    }
}
