//! Command dispatch for the `rustright` client and the managed-agent shim entry point. One binary serves both.
//! Adrian, 2026-10-17: RustRight is the proper name (#91). The old `rightkit` name is retired: run as
//! `rightkit`, the binary refuses with [`RETIRED_NAME_LINE`] and does nothing else.
//!
//! The retired name is refused first, before a mode is chosen. Mode selection then runs, in order:
//! 0. A `gate-trampoline.json` beside `std::env::current_exe()` selects gate-trampoline mode (rustright#215), whatever
//!    the environment and `argv[0]` say. See [`crate::trampoline`].
//! 1.`RUSTRIGHT_MANAGED_AGENT_SHIM` set (even empty) selects managed-shim mode with that name.
//! 2. `argv[0]` basename in `INSTALLED_MANAGED_SHIMS` selects managed-shim mode.
//! 3. Otherwise the client (`rustright <build command> ...` is canonical).
//!
//! The legacy `RIGHTKIT_MANAGED_AGENT_SHIM` spelling is read only while the current name is unset (`shims::env_var`).
//!
//! Errors print `rustright: CODE: message`
//! (or `rustright managed-agent: ...`) and exit 125 ([`EXIT_FAILURE`]).
//! Output of list/status/attach/cancel is the broker's own JSON line.

use crate::client::{self, error_code_text, Reconnect, ReconnectHooks, WatchHooks};
use crate::credential;
use crate::cutover;
use crate::runtime;
use crate::shims::{self, ManagedRequestInput, INSTALLED_MANAGED_SHIMS};
use crate::signals::{self, CancelWatcher};
use crate::storage_cli;
use rustright_config::managed_roots::RootOptions;
use rustright_config::paths::Platform;
use rustright_core::{RkError, RkResult, SystemClock};
use rustright_protocol::{CancellationSource, ManagedAgentRequest, RuntimeIdentity};
use serde_json::Value;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::io::{self, Write};
use std::path::{Path, PathBuf};

/// Environment variable that selects managed-shim mode.
pub const ENV_MANAGED_AGENT_SHIM: &str = "RUSTRIGHT_MANAGED_AGENT_SHIM";
/// Environment variable that sets the cutover wait budget.
pub const ENV_CUTOVER_WAIT: &str = "RUSTRIGHT_CUTOVER_WAIT_MS";

/// Exit status for a failed command.
pub const EXIT_FAILURE: i32 = 125;

/// Which entry point the binary is acting as.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Mode {
    /// The `rustright` client. The retired `rightkit` `argv[0]` never reaches mode selection ([`run_main`] refuses it
    /// first).
    Client,
    /// A managed shim. The string is the registered shim name.
    Managed(String),
    /// Gate-trampoline mode (rustright#215): run the sidecar's pinned `node module`, never the broker or a toolchain.
    Trampoline(crate::trampoline::Selection),
}

/// `argv[0]` basename without a Windows executable suffix, lowercased.
fn normalized_basename(argv0: &str) -> String {
    let base = shims::basename(argv0).to_lowercase();
    [".exe", ".cmd", ".ps1"].iter().find_map(|suffix| base.strip_suffix(suffix)).unwrap_or(&base).to_string()
}

/// Chooses the entry point from `argv[0]` and the shim environment variable. The retired `rightkit` name is not
/// handled here: [`run_main`] refuses it before it asks for a mode.
pub fn select_mode(argv0: &str, managed_env: Option<&str>, environment: &BTreeMap<String, String>) -> Mode {
    select_mode_with(argv0, managed_env, crate::trampoline::selection(environment))
}

/// [`select_mode`] with the trampoline evidence passed in (what `current_exe()` showed), so the order is testable.
pub fn select_mode_with(argv0: &str, managed_env: Option<&str>, trampoline: Option<crate::trampoline::Selection>) -> Mode {
    // First: only the executable's own directory decides, never `argv[0]`, `PATH` or the environment.
    if let Some(selection) = trampoline {
        return Mode::Trampoline(selection);
    }
    let name = normalized_basename(argv0);
    if let Some(shim) = managed_env {
        return Mode::Managed(shim.to_string());
    }
    if INSTALLED_MANAGED_SHIMS.contains(&name.as_str()) {
        return Mode::Managed(name);
    }
    Mode::Client
}

/// The one line the binary prints, and the only thing it does, when it is run under the retired `rightkit` name.
pub const RETIRED_NAME_LINE: &str = "rightkit: retired name of the RustRight client (#91); run the same command as rustright";

/// True when `argv[0]` is the retired `rightkit` name (any directory, `.exe`/`.cmd`/`.ps1`).
pub fn retired_name(argv0: &str) -> bool {
    normalized_basename(argv0) == "rightkit"
}

/// Runs the binary for `argv0` and `args` (argv without `argv[0]`) and returns the exit status.
pub fn run_main(argv0: &str, args: &[String], environment: &BTreeMap<String, String>) -> i32 {
    if retired_name(argv0) {
        eprint_line(RETIRED_NAME_LINE);
        if reset_submission(&Mode::Client, args) {
            emit_gate_result(environment, &Submitted::default(), Some(&RkError::new(RETIRED_NAME_LINE)));
        }
        return EXIT_FAILURE;
    }
    // legacy RightKit spelling: removed by task L-1 (`env_var` falls back to RIGHTKIT_MANAGED_AGENT_SHIM)
    let mode = select_mode(argv0, shims::env_var(environment, ENV_MANAGED_AGENT_SHIM).map(String::as_str), environment);
    if let Mode::Managed(shim) = &mode {
        if let Some(outcome) = hand_off_from_copied_shim(shim, args) {
            return match outcome {
                Ok(code) => code, // The fixed-path child owns its reset reply.
                Err(error) => {
                    if reset_submission(&mode, args) {
                        emit_gate_result(environment, &Submitted::default(), Some(&error));
                    }
                    EXIT_FAILURE
                }
            };
        }
    }
    let reply_requested = reset_submission(&mode, args);
    let mut submitted = Submitted::default();
    let code = match mode {
        Mode::Client => run_client(argv0, args, environment, &mut submitted),
        Mode::Managed(shim) => run_managed(&shim, argv0, args, environment, &mut submitted),
        Mode::Trampoline(selection) => return crate::trampoline::run(&selection, &args.iter().map(std::ffi::OsString::from).collect::<Vec<_>>()),
    };
    if reply_requested && emit_gate_result(environment, &submitted, submitted.error.as_ref()) && code == 0 {
        EXIT_FAILURE
    } else {
        code
    }
}

/// The runner a copied shim must hand off to, or `None` when this binary is not a copied shim.
///
/// Windows `.exe` shims are copies of the client in the agent shim directory. No runtime
/// manifest sits beside a copy, so it would report the source identity and the broker would
/// refuse it with a digest mismatch. A copy is recognised by the install manifest beside it,
/// which names the runner inside the fixed `runtime` directory.
pub fn copied_shim_runner(exe: &Path, read: &dyn Fn(&Path) -> Option<String>, exists: &dyn Fn(&Path) -> bool) -> Option<PathBuf> {
    let directory = exe.parent()?;
    if exists(&directory.join(runtime::RUNTIME_MANIFEST_FILE)) {
        return None;
    }
    let manifest: Value = serde_json::from_str(&read(&directory.join(crate::install::INSTALL_MANIFEST))?).ok()?;
    let runner = PathBuf::from(manifest.get("nodePath")?.as_str()?);
    if runner == exe || !exists(&runner) {
        return None;
    }
    Some(runner)
}

/// Runs the fixed-path runtime client in place of a copied shim, as the `.cmd` shims do.
fn hand_off_from_copied_shim(shim: &str, args: &[String]) -> Option<RkResult<i32>> {
    let exe = std::env::current_exe().ok()?;
    let runner = copied_shim_runner(&exe, &|path| std::fs::read_to_string(path).ok(), &|path| path.exists())?;
    let mut command = std::process::Command::new(runner);
    command.args(args).env(ENV_MANAGED_AGENT_SHIM, shim);
    rustright_core::spawn::windowless(&mut command);
    let status = command.status();
    Some(status.map_err(|error| RkError::new(format!("cannot start runtime client: {error}"))).map(copied_client_exit))
}

/// A spawned child owns its reply. A signal may arrive after that reply, so the parent
/// keeps its signal exit without manufacturing a second result line.
fn copied_client_exit(status: std::process::ExitStatus) -> i32 {
    #[cfg(unix)]
    {
        use std::os::unix::process::ExitStatusExt;
        status.code().unwrap_or_else(|| status.signal().map_or(EXIT_FAILURE, |signal| 128 + signal))
    }
    #[cfg(not(unix))]
    {
        status.code().unwrap_or(EXIT_FAILURE)
    }
}

fn current_directory() -> RkResult<String> {
    std::env::current_dir().map(|path| path.to_string_lossy().into_owned()).map_err(|error| RkError::new(format!("cannot read working directory: {error}")))
}

/// `loadRuntimeIdentity` for the running binary.
pub(crate) fn load_runtime() -> RkResult<RuntimeIdentity> {
    runtime::load_runtime_identity(&runtime::default_manifest_path()?)
}

/// Client root for endpoint discovery and the cutover fence. The parent of the directory that
/// holds this binary, which is the managed root when the binary lives in the fixed `runtime` directory.
fn client_root() -> Option<PathBuf> {
    let exe = std::env::current_exe().ok()?;
    exe.parent()?.parent().map(Path::to_path_buf)
}

/// Root discovery inputs for this process: the environment and the client root.
pub(crate) fn root_options(environment: &BTreeMap<String, String>) -> RootOptions {
    let mut options = RootOptions::from_process(Platform::host());
    options.env = environment.clone();
    options.client_root = client_root().map(|path| path.to_string_lossy().into_owned());
    // The layout is read again from the environment the client runs with (a named data root changes where the build directory is looked for).
    options.layout = rustright_config::detect_layout(&options, &|path| Path::new(path).is_dir());
    // A Windows host from before the internal-drive layout: the defaults do not describe its installed broker (GB-99).
    rustright_config::managed_roots::with_installed_windows_roots(options, &|path| Path::new(path).is_file())
}

/// Roots a cutover fence may sit under: every control-root candidate, the client root among them.
fn fence_roots(environment: &BTreeMap<String, String>) -> Vec<PathBuf> {
    rustright_config::managed_roots::managed_control_candidates(&root_options(environment)).into_iter().map(PathBuf::from).collect()
}

pub(crate) fn endpoint(environment: &BTreeMap<String, String>) -> RkResult<String> {
    client::broker_endpoint(&root_options(environment), &|path| Path::new(path).exists())
}

/// Writes a STDOUT or STDERR job event to the matching stream.
fn stream_event(event: &Value) {
    let value = if event.get("type").and_then(Value::as_str) == Some("JOB_EVENT") { event.get("event").unwrap_or(&Value::Null) } else { event };
    let data = match value.get("data").and_then(Value::as_str) {
        Some(data) if !data.is_empty() => data,
        _ => return,
    };
    match value.get("type").and_then(Value::as_str) {
        Some("STDOUT") => {
            let mut out = io::stdout().lock();
            let _ = out.write_all(data.as_bytes());
            let _ = out.flush();
        }
        Some("STDERR") => {
            let mut err = io::stderr().lock();
            let _ = err.write_all(data.as_bytes());
            let _ = err.flush();
        }
        _ => {}
    }
}

fn print_line(line: &str) {
    let mut out = io::stdout().lock();
    let _ = out.write_all(line.as_bytes());
    let _ = out.write_all(b"\n");
    let _ = out.flush();
}

fn eprint_line(line: &str) {
    let mut err = io::stderr().lock();
    let _ = err.write_all(line.as_bytes());
    let _ = err.write_all(b"\n");
    let _ = err.flush();
}

/// Exit status a terminal event carries.
fn exit_code_of(event: &Value) -> i32 {
    crate::exit_status::terminal_exit_code(event)
}

/// The runtime identity the broker may be running now: the manifest of the current managed runtime
/// (the fixed `runtime` directory the cutover switches), else this binary's own. `None` when neither reads.
fn current_runtime_identity() -> Option<RuntimeIdentity> {
    let manifest = runtime::runtime_current_binary().parent().map(|directory| directory.join(runtime::RUNTIME_MANIFEST_FILE));
    match manifest {
        Some(path) if path.exists() => runtime::load_runtime_identity(&path).ok(),
        _ => load_runtime().ok(),
    }
}

/// Spawns the signal watcher for one submitted job. On SIGINT or SIGTERM it sends one
/// `CANCEL` with source `CLIENT_SIGNAL` and reports the receipt. A broker that is
/// restarting at that moment is waited for, within the reconnect budget, so the cancel still lands.
fn spawn_cancel_watcher(prefix: &str, endpoint: String, id: String, runtime: RuntimeIdentity, reconnect: Reconnect) -> CancelWatcher {
    let prefix = prefix.to_string();
    CancelWatcher::spawn(move |signal| {
        eprint_line(&format!("{prefix}: {} cancelling request {id}", signals::signal_name(signal)));
        let mut ignore = |_: &Value| {};
        let result = client::cancel_job_patiently(
            &endpoint,
            &id,
            Some(CancellationSource::ClientSignal),
            &reconnect,
            &SystemClock,
            &mut |ms| std::thread::sleep(std::time::Duration::from_millis(ms)),
            &mut || current_runtime_identity().unwrap_or_else(|| runtime.clone()),
            &mut ignore,
        );
        match result {
            Ok(done) => {
                eprint_line(&format!("{prefix}: cancel {}", done.raw));
                // The broker kept the job for the other clients still attached to it (E2E L4-04). Its watch will not end with a
                // result of ours, so this client is done: it leaves with the conventional signal status.
                if done.event.get("detachedOnly").and_then(Value::as_bool) == Some(true) {
                    eprint_line(&format!("{prefix}: request {id} left running for the other clients attached to it"));
                    std::process::exit(128 + signal);
                }
            }
            Err(error) => eprint_line(&format!("{prefix}: cancel failed for {id}: {}", error_code_text(&error))),
        }
    })
}

/// Set to `1` by a caller that resolves the receipt later by id: the client returns at the broker's `EXITED` event.
pub const RETURN_AT_EXIT_ENV: &str = "RUSTRIGHT_RETURN_AT_EXIT";

/// The request id and exit code of a broker `EXITED` job event (process exited, tree gone, receipt still pending).
fn exited_at(event: &Value) -> Option<(String, i32)> {
    if event.get("type").and_then(Value::as_str) != Some("JOB_EVENT") {
        return None;
    }
    let inner = event.get("event")?;
    if inner.get("type").and_then(Value::as_str) != Some("EXITED") {
        return None;
    }
    let id = inner.get("id").or_else(|| event.get("id")).and_then(Value::as_str)?.to_string();
    let code = inner.get("exitCode").and_then(Value::as_i64).and_then(|code| i32::try_from(code).ok())?;
    Some((id, code))
}

#[cfg(test)]
mod exited_at_tests {
    use super::exited_at;
    use serde_json::json;

    #[test]
    fn reads_only_a_job_event_exited_with_an_integer_code() {
        let event = json!({ "type": "JOB_EVENT", "id": "r1", "event": { "type": "EXITED", "id": "r1", "exitCode": 3, "receiptPending": true } });
        assert_eq!(exited_at(&event), Some(("r1".to_string(), 3)));
        assert_eq!(exited_at(&json!({ "type": "JOB_EVENT", "id": "r1", "event": { "type": "TERMINAL", "id": "r1" } })), None);
        assert_eq!(exited_at(&json!({ "type": "EXITED", "id": "r1", "exitCode": 0 })), None);
        assert_eq!(exited_at(&json!({ "type": "JOB_EVENT", "id": "r1", "event": { "type": "EXITED", "id": "r1" } })), None);
    }
}

/// Display historical journal events without promising retired replay behavior.
fn preempted_notice(prefix: &str, event: &Value) -> Option<String> {
    let inner = if event.get("type").and_then(Value::as_str) == Some("JOB_EVENT") { event.get("event")? } else { event };
    if inner.get("type").and_then(Value::as_str) != Some("SUSPENDED") {
        return None;
    }
    let id = event.get("id").and_then(Value::as_str).unwrap_or("?");
    if inner.get("handover").and_then(Value::as_bool) == Some(true) {
        return Some(format!("{prefix}: historical event: request {id} was handed over by an older broker"));
    }
    if inner.get("cancelReason").and_then(Value::as_str) != Some("PREEMPTED_BY_PRIORITY") {
        return None;
    }
    Some(format!("{prefix}: historical event: request {id} was preempted by an older broker"))
}

/// Display a historical `RESUMED` event from an older broker's journal.
fn resumed_notice(prefix: &str, event: &Value) -> Option<String> {
    let inner = if event.get("type").and_then(Value::as_str) == Some("JOB_EVENT") { event.get("event")? } else { event };
    if inner.get("type").and_then(Value::as_str) != Some(rustright_protocol::EVENT_RESUMED) {
        return None;
    }
    let id = inner.get("id").or_else(|| event.get("id")).and_then(Value::as_str).unwrap_or("?");
    let attempt = inner.get("attempt").and_then(Value::as_u64).map(|n| format!(" (run {n})")).unwrap_or_default();
    Some(format!("{prefix}: historical event: request {id} resumed{attempt} under an older broker"))
}

/// The line a client prints when the broker dropped output its bounded queue could not hold (`OUTPUT_TRUNCATED`). The stream it relays
/// then has a hole in it, and so does a machine-readable stdout such as `cargo metadata`'s, while the exit status is still the job's own:
/// without this line nothing says so (E2E L0-05). The whole output is in the file the receipt's `diagnosticsPath` names.
fn truncated_notice(prefix: &str, event: &Value) -> Option<String> {
    // A client that was detached for reading too slowly reconnects and replays from the broker's bounded buffer, and the
    // OUTPUT_TRUNCATED event it never saw is not replayed: the terminal RESULT's receipt still carries the total (E2E L7-04).
    if event.get("type").and_then(Value::as_str) == Some("RESULT") {
        let receipt = event.get("receipt")?;
        let total = receipt.get("outputDroppedBytes").and_then(Value::as_u64).filter(|bytes| *bytes > 0)?;
        let id = event.get("id").and_then(Value::as_str).unwrap_or("?");
        let log = receipt.get("diagnosticsPath").and_then(Value::as_str).map(|path| format!(" ({path})")).unwrap_or_default();
        return Some(format!(
            "{prefix}: warning: {total} bytes of this job's output were dropped on the way to this client (the broker's bounded output queue, or this client reading too slowly); the output above has a hole in it. The whole output is in the job's diagnostics file{log}; `rustright status {id}` has the receipt"
        ));
    }
    let inner = if event.get("type").and_then(Value::as_str) == Some("JOB_EVENT") { event.get("event")? } else { event };
    if inner.get("type").and_then(Value::as_str) != Some("OUTPUT_TRUNCATED") {
        return None;
    }
    let id = inner.get("id").or_else(|| event.get("id")).and_then(Value::as_str).unwrap_or("?");
    let dropped = inner.get("droppedBytes").and_then(Value::as_u64).map(|bytes| format!("at least {bytes} bytes")).unwrap_or_else(|| "some bytes".to_string());
    Some(format!(
        "{prefix}: warning: {dropped} of this job's output were dropped on the way to this client (the broker's bounded output queue); the output above has a hole in it. The event reports the first drop; `rustright status {id}` has the total (outputDroppedBytes) and diagnosticsPath names the file with the whole output"
    ))
}

const PAUSE_ADMISSION_USAGE: &str = "usage: rustright pause-admission [--reason <text>] [--hold | --holder-pid <pid>]";

/// `pause-admission` options. Without a holder the pause lasts until `resume-admission`, as it always has. A wrapper
/// that pauses around its own work names a holder, and the broker lifts the pause once that process is gone, so a
/// crashed wrapper never leaves the host refusing every build (rustright#132): `--hold` names the process that ran
/// this command (the wrapper script or shell), `--holder-pid <pid>` any other (`0`: none).
fn parse_pause_admission(args: &[String]) -> RkResult<client::PauseRequest> {
    let (mut reason, mut holder_pid, mut hold) = (None, None, false);
    let mut rest = args.iter();
    while let Some(arg) = rest.next() {
        match arg.as_str() {
            "--reason" => reason = Some(rest.next().ok_or_else(|| RkError::new(PAUSE_ADMISSION_USAGE))?.clone()),
            "--holder-pid" => holder_pid = Some(rest.next().and_then(|pid| pid.parse::<u32>().ok()).ok_or_else(|| RkError::new(PAUSE_ADMISSION_USAGE))?),
            "--hold" => hold = true,
            _ => return Err(RkError::new(PAUSE_ADMISSION_USAGE)),
        }
    }
    let pid = match (hold, holder_pid) {
        (true, Some(_)) => return Err(RkError::new(PAUSE_ADMISSION_USAGE)),
        (true, None) => Some(rustright_process::parent_pid().ok_or_else(|| RkError::new("--hold: the calling process cannot be found"))?),
        (false, pid) => pid.filter(|pid| *pid > 0),
    };
    Ok(client::PauseRequest { reason, holder: pid.map(rustright_process::process_identity) })
}

/// `RK_REQUEST_ID_FILE`: the request-id file (`RUSTRIGHT_REQUEST_ID_FILE`) could not be written, so the request was
/// cancelled. Fail closed: a build record without a trustworthy id must not exist.
pub const REQUEST_ID_FILE_FAILED: rustright_core::ErrorCode = rustright_core::ErrorCode::new("RK_REQUEST_ID_FILE");

/// The request-id file a caller asked for, if any (`RUSTRIGHT_REQUEST_ID_FILE`; empty is unset).
fn request_id_file(environment: &BTreeMap<String, String>) -> Option<PathBuf> {
    shims::env_var(environment, shims::ENV_REQUEST_ID_FILE).filter(|path| !path.is_empty()).map(PathBuf::from)
}

/// Writes the `rustright.request-ref.v1` pointer atomically: a temporary file beside it, flushed, then renamed over
/// it (`MoveFileExW` with replace-existing on Windows), so a reader sees the old file or the new one, never a part.
/// The parent directory must exist; it is never created.
fn write_request_ref(path: &Path, id: &str, submitted_ms: u64, workspace: &str) -> io::Result<()> {
    let record = serde_json::json!({
        "schema": "rustright.request-ref.v1",
        "requestId": id,
        "submittedAt": rustright_core::iso8601_utc_millis(submitted_ms),
        "workspace": workspace,
    });
    let name = path.file_name().ok_or_else(|| io::Error::new(io::ErrorKind::InvalidInput, "the path names no file"))?;
    let mut temp_name = name.to_os_string();
    temp_name.push(format!(".tmp-{}", client::new_request_id()));
    let temp = path.with_file_name(temp_name);
    let written = (|| {
        let mut file = std::fs::OpenOptions::new().write(true).create_new(true).open(&temp)?;
        file.write_all(format!("{record}\n").as_bytes())?;
        file.sync_all()?;
        drop(file);
        std::fs::rename(&temp, path)
    })();
    if written.is_err() {
        let _ = std::fs::remove_file(&temp);
    }
    written
}

/// While the client holds a request id the job is journaled, so the "rerun on the current runtime" hand-off
/// (which would submit the command again under a new id) must never run: the error loses its code.
fn never_rerun_while_holding(error: RkError, held: Option<&str>) -> RkError {
    match held {
        Some(id) if error.code == Some(cutover::RUNTIME_CHANGED) => RkError::new(format!("{}; request {id} is journaled and was not resubmitted (rustright attach {id})", error.message)),
        _ => error,
    }
}

/// Shared submit-and-watch path for the client and managed entry points. Returns the exit status.
fn submit_and_stream(prefix: &str, message: &ManagedAgentRequest, environment: &BTreeMap<String, String>, submitted: &Submitted) -> RkResult<i32> {
    let explicit_wait = cutover::cutover_wait_override_ms(environment);
    let roots = fence_roots(environment);
    let deadline_roots = roots.clone();
    let in_cutover = move || cutover::cutover_in_progress_under(&roots);
    let fence_deadline = move || cutover::cutover_deadline_under(&deadline_roots);
    let waiting_line = format!("{prefix}: broker runtime update in progress; waiting to submit");
    let endpoint = cutover::endpoint_across_cutover_bounded(
        &SystemClock,
        explicit_wait,
        &fence_deadline,
        &in_cutover,
        &mut |ms| std::thread::sleep(std::time::Duration::from_millis(ms)),
        &mut |_| eprint_line(&waiting_line),
        &mut || endpoint(environment),
    )?;
    let reconnect = Reconnect::from_environment(environment);
    let id_file = request_id_file(environment);
    // Why the request-id file failed and whether the broker confirmed the cancel that followed (Sage C11).
    let id_file_failed: RefCell<Option<(String, bool)>> = RefCell::new(None);
    let mut watcher: Option<CancelWatcher> = None;
    let held: RefCell<Option<String>> = RefCell::new(None);
    let reconnected = Cell::new(false);
    let preempted = Cell::new(false);
    let budget = client::OperationBudget::from_environment(environment);
    let deadline = budget.deadline.map(|limit| std::time::Instant::now() + limit);
    let truncated_said = Cell::new(false);
    // A caller that reads the receipt later by id (the gate's stage close) returns once the process has exited and its tree is gone,
    // instead of waiting for the snapshot check, receipt and persist: the broker finishes those on its own.
    let return_at_exit = environment.get(RETURN_AT_EXIT_ENV).is_some_and(|value| value == "1");
    let outcome = client::submit_and_watch_bounded(
        &endpoint,
        message,
        &SystemClock,
        explicit_wait,
        &fence_deadline,
        &in_cutover,
        WatchHooks {
            on_event: &mut |event| {
                if event.get("type").and_then(Value::as_str) == Some("RESULT") {
                    *submitted.terminal.borrow_mut() = Some(event.clone());
                }
                if let Some(notice) = preempted_notice(prefix, event) {
                    preempted.set(true);
                    eprint_line(&notice);
                }
                if let Some(notice) = resumed_notice(prefix, event) {
                    eprint_line(&notice);
                }
                if let Some(notice) = truncated_notice(prefix, event) {
                    // Once per run: a re-watch replays the job's history, which holds the same event.
                    if !truncated_said.replace(true) {
                        eprint_line(&notice);
                    }
                }
                stream_event(event);
                if return_at_exit {
                    if let Some((id, code)) = exited_at(event) {
                        let _ = std::io::Write::flush(&mut std::io::stdout());
                        eprint_line(&format!("{prefix}: request {id} exited {code}; receipt pending"));
                        if gate_request(environment) {
                            // No receipt yet: the caller reads it by id with `rustright receipt <id>` before it relies on the row.
                            let reply = serde_json::json!({ "requestId": id, "exit": code, "signal": null, "outputDir": null, "receipt": null, "receiptPersisted": false, "receiptPending": true });
                            eprint_line(&format!("rustright-result {reply}"));
                        }
                        std::process::exit(code);
                    }
                }
            },
            on_waiting: &mut |_| eprint_line(&waiting_line),
            on_submitted: &mut |id, _state| {
                *held.borrow_mut() = Some(id.to_string());
                *submitted.request_id.borrow_mut() = Some(id.to_string());
                signals::arm_cancel_signals();
                eprint_line(&format!("{prefix}: request {id}"));
                watcher = Some(spawn_cancel_watcher(prefix, endpoint.clone(), id.to_string(), message.runtime.clone(), reconnect));
                // Once per request: a reconnect watches the same journaled id and never calls this again.
                if let Some(path) = id_file.as_deref() {
                    if let Err(error) = write_request_ref(path, id, rustright_core::Clock::now_ms(&SystemClock), &message.request.workspace) {
                        let reason = format!("{}: {error}", path.display());
                        eprint_line(&format!("{prefix}: request-id file {reason}; cancelling request {id}"));
                        let confirmed = client::cancel_job_patiently(
                            &endpoint,
                            id,
                            Some(CancellationSource::UserCancel),
                            &reconnect,
                            &SystemClock,
                            &mut |ms| std::thread::sleep(std::time::Duration::from_millis(ms)),
                            &mut || current_runtime_identity().unwrap_or_else(|| message.runtime.clone()),
                            &mut |_| {},
                        )
                        .is_ok();
                        *id_file_failed.borrow_mut() = Some((reason, confirmed));
                    }
                }
            },
        },
        &reconnect,
        ReconnectHooks {
            on_reconnecting: &mut |id| {
                reconnected.set(true);
                // Historical replay events already have their own notice.
                if !preempted.replace(false) {
                    eprint_line(&format!("{prefix}: reconnecting to request {id}; no work is resubmitted"));
                }
            },
            reload_runtime: &mut current_runtime_identity,
        },
        deadline,
    );
    // GB-52: the client's own deadline passed. The job is not abandoned and not resubmitted: it is cancelled by id, the terminal state is awaited
    // within the cancel wait, and the error says exactly what was confirmed.
    if let (Err(error), Some(id)) = (&outcome, held.borrow().clone()) {
        if error.code == Some(client::OPERATION_DEADLINE) {
            let result = client::cancel_and_await_terminal(&endpoint, &id, budget.cancel_wait, &SystemClock, &mut |ms| std::thread::sleep(std::time::Duration::from_millis(ms)), &mut || {
                current_runtime_identity().unwrap_or_else(|| message.runtime.clone())
            });
            drop(watcher);
            return Err(RkError::coded(
                client::OPERATION_DEADLINE,
                format!(
                    "operation deadline of {} ms passed; request {id}: cancelConfirmed: {}, terminal state: {}",
                    budget.deadline.map_or(0, |limit| limit.as_millis()),
                    result.cancel_confirmed,
                    result.terminal_state.as_deref().unwrap_or("not observed (ownership stays unknown to this client; rustright attach it)")
                ),
            ));
        }
    }
    // A cancel in flight finishes before the process exits.
    drop(watcher);
    if let Some((reason, confirmed)) = id_file_failed.borrow_mut().take() {
        let id = held.borrow().clone().unwrap_or_default();
        return Err(RkError::coded(
            REQUEST_ID_FILE_FAILED,
            if confirmed {
                format!("request-id file {reason}; request {id}: cancel confirmed (cancelConfirmed: true)")
            } else {
                format!("request-id file {reason}; request {id}: cancel not confirmed; the job may run to completion (cancelConfirmed: false)")
            },
        ));
    }
    let result = outcome.map_err(|error| never_rerun_while_holding(error, held.borrow().as_deref()))?;
    let exit = exit_code_of(&result.event);
    if gate_request(environment) && !shims::reset_observation(&message.shim, &message.request.argv) && exit == 0 && !durable_gate_receipt(&result.event) {
        return Err(RkError::coded(rustright_core::ErrorCode::new("RK_RECEIPT_WRITE_FAILED"), "gate result has no durable receipt"));
    }
    // A cargo test or bench the broker ran compile-only: say so, so exit 0 is never read as a test pass (BROKER-CONTRACT interface item 13).
    if result.event.get("testState").and_then(Value::as_str) == Some("COMPILED_READY_FOR_TESTING") {
        eprint_line(&format!("{prefix}: compiled, ready for testing: the broker never runs tests; run the test binaries outside it (tests not run)"));
    }
    if reconnected.get() {
        // Report the durable outcome found after reconnecting.
        let id = result.event.get("id").and_then(Value::as_str).map(str::to_owned).or_else(|| held.borrow().clone()).unwrap_or_default();
        let status = result.event.get("status").and_then(Value::as_str).unwrap_or("ENDED");
        eprint_line(&format!("{prefix}: request {id} {status} (exit {exit})"));
    }
    if exit != 0 {
        if let Some(error) = result.event.get("error").and_then(Value::as_str) {
            eprint_line(&format!("{prefix}: {error}"));
        } else if !reconnected.get() {
            // E2E L5-01: a request that ends CANCELLED or TIMED_OUT carries no `error`, so the client exited 125 having said nothing
            // about why its build stopped (a `rustright cancel` from another terminal, a deadline, the broker's own stop). The terminal
            // result's receipt names the cause.
            let status = result.event.get("status").and_then(Value::as_str).unwrap_or_default();
            if matches!(status, "CANCELLED" | "TIMED_OUT") {
                let receipt = result.event.get("receipt");
                let field = |name: &str| receipt.and_then(|receipt| receipt.get(name)).and_then(Value::as_str);
                let id = result.event.get("id").and_then(Value::as_str).map(str::to_owned).or_else(|| held.borrow().clone()).unwrap_or_default();
                let why = [field("cancelReason"), field("reason")].into_iter().flatten().collect::<Vec<_>>().join(": ");
                eprint_line(&format!("{prefix}: request {id} {status}{}", if why.is_empty() { String::new() } else { format!(" ({why})") }));
            }
        }
    }
    Ok(exit)
}

/// What a client flow submitted with: the runtime identity the broker refused, and whether a registry token was read from stdin.
#[derive(Default)]
struct Submitted {
    runtime: Option<RuntimeIdentity>,
    credential: bool,
    request_id: RefCell<Option<String>>,
    terminal: RefCell<Option<Value>>,
    error: Option<RkError>,
}

/// Inherited reset markers do not turn observations or control commands into job submissions.
fn reset_submission(mode: &Mode, args: &[String]) -> bool {
    match mode {
        Mode::Client => match args.first().map(String::as_str) {
            Some("cargo") => !shims::reset_observation("cargo", &args[1..]),
            Some("run") => true,
            _ => false,
        },
        Mode::Managed(shim) => shim == "cargo" && !shims::reset_observation(shim, args),
        Mode::Trampoline(_) => false,
    }
}

/// Every root submission uses the reset reply, including an absent-verdict refusal.
/// Delegated compiler children are not separate gate requests. Callers separately
/// exclude observations and control commands through `reset_submission`.
fn gate_request(environment: &BTreeMap<String, String>) -> bool {
    shims::env_var(environment, shims::ENV_PARENT_REQUEST_ID).is_none()
}

fn absolute_reply_path(value: &Value) -> Option<&str> {
    value.as_str().filter(|path| Path::new(path).is_absolute())
}

fn durable_gate_receipt(event: &Value) -> bool {
    event["receiptPersisted"] == true && absolute_reply_path(&event["receiptPath"]).is_some()
}

/// Build the reset reply from observed facts. An executed command keeps its own result even
/// when a broker postcondition fails; the shell exit and receipt evidence still fail closed.
fn gate_result(submitted: &Submitted, error: Option<&RkError>) -> Value {
    let terminal = submitted.terminal.borrow();
    let event = terminal.as_ref().unwrap_or(&Value::Null);
    let receipt = &event["receipt"];
    let rejected = event["status"] == "REJECTED";
    // queueMs is nullable until the broker successfully releases the held process tree.
    let executed = !rejected && receipt["queueMs"].is_number();
    let durable = durable_gate_receipt(event);
    let request_id = submitted.request_id.borrow();
    let mut reply = serde_json::json!({
        "requestId": if rejected && receipt.is_null() { request_id.as_deref() } else { event["id"].as_str().or(request_id.as_deref()) },
        "exit": if executed { receipt["exitCode"].as_i64().and_then(|code| i32::try_from(code).ok()).unwrap_or(EXIT_FAILURE) } else { EXIT_FAILURE },
        "signal": if executed { receipt["signal"].clone() } else { Value::Null },
        "outputDir": if executed { absolute_reply_path(&receipt["outputDir"]) } else { None },
        "receipt": if durable { absolute_reply_path(&event["receiptPath"]) } else { None },
        "receiptPersisted": durable,
    });
    if !executed {
        // A refusal after admission carries its code only in the receipt's `reason` (the broker's `Details::rejected`); without it the gate saw
        // `RK_CLIENT_ERROR` and the real code was lost. A reason that is prose, not a code, is not used.
        let reason_code = receipt["reason"].as_str().filter(|reason| is_refusal_code(reason));
        let code = event["code"].as_str().or_else(|| receipt["code"].as_str()).or(reason_code).or_else(|| error.and_then(|error| error.code.map(|code| code.as_str()))).unwrap_or("RK_CLIENT_ERROR");
        let message = event["error"].as_str().or_else(|| receipt["error"].as_str()).or_else(|| error.map(|error| error.message.as_str())).unwrap_or("gate request ended without an executed command");
        reply["code"] = code.into();
        reply["message"] = message.lines().collect::<Vec<_>>().join(" ").into();
    }
    reply
}

/// Whether `text` is shaped like a refusal code (`RK_...`, `CACHE_ADMISSION_BLOCKED`): capitals, digits and underscores, starting with a capital.
fn is_refusal_code(text: &str) -> bool {
    text.len() >= 4 && text.starts_with(|c: char| c.is_ascii_uppercase()) && text.contains('_') && text.bytes().all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
}

/// One emitter at the outer client boundary covers validation, discovery, transport, refusal
/// and terminal results for root submissions. Returns a failed postcondition.
fn emit_gate_result(environment: &BTreeMap<String, String>, submitted: &Submitted, error: Option<&RkError>) -> bool {
    if !gate_request(environment) {
        return false;
    }
    let reply = gate_result(submitted, error);
    let failed = error.is_some() || reply["receiptPersisted"] != true || reply.get("code").is_some();
    eprint_line(&format!("rustright-result {reply}"));
    failed
}

/// Hands the command to the fixed-path runtime binary after a runtime change (see [`runtime::should_hand_off`]). `None` means no hand-off.
fn rerun_after_runtime_change(argv0: &str, args: &[String], environment: &BTreeMap<String, String>, submitted: &Submitted) -> Option<i32> {
    let entry = std::env::current_exe().ok();
    let target = runtime::runtime_current_binary();
    let target_identity = runtime::target_runtime_identity(&target);
    let handoff = runtime::Handoff {
        entry: entry.as_deref(),
        target: &target,
        own: submitted.runtime.as_ref(),
        target_identity: target_identity.as_ref(),
        rerun_child: shims::env_var(environment, runtime::RERUN_ENV).is_some_and(|value| value == "1"),
        credential_consumed: submitted.credential,
    };
    runtime::rerun_on_current_runtime(&handoff, shims::basename(argv0), args, &runtime::spawn_runtime_current)
}

/// The exit status after `RK_RUNTIME_CHANGED`: the broker never admitted the request, so it ran nowhere. The hand-off's status when
/// there was one; otherwise a visible failure, never 0 (F-43).
fn runtime_changed_exit(prefix: &str, error: &RkError, rerun: Option<i32>) -> i32 {
    match rerun {
        Some(code) => code,
        None => {
            eprint_line(&format!("{prefix}: {}; the request was not run: retry it", error_code_text(error)));
            EXIT_FAILURE
        }
    }
}

fn run_client(argv0: &str, args: &[String], environment: &BTreeMap<String, String>, submitted: &mut Submitted) -> i32 {
    // The gate probes for gate-trampoline mode with this; it needs no broker and no runtime manifest.
    if args.len() == 1 && args[0] == "trampoline-capability" {
        print_line(crate::trampoline::SCHEMA);
        return 0;
    }
    // `storage` reports its own errors as STORAGE_FAILED JSON, so it bypasses the generic error path.
    if args.first().map(String::as_str) == Some("storage") {
        return storage_cli::run_storage(&args[1..], environment);
    }
    // `doctor` is read-only and must work with no usable build or runtime manifest.
    if args.first().map(String::as_str) == Some("doctor") {
        return crate::doctor::run(&args[1..], &root_options(environment), &mut io::stdout().lock(), &mut io::stderr().lock());
    }
    // `deps` and `profiles` are read-only workspace reports: no broker, no runtime manifest (#38).
    if args.first().map(String::as_str) == Some("deps") {
        return crate::deps_report::deps_main(&args[1..]);
    }
    if args.first().map(String::as_str) == Some("profiles") {
        return crate::deps_report::profiles_main(&args[1..]);
    }
    // `queue` shows the broker queue and carries the owner's reorder (#103).
    if args.first().map(String::as_str) == Some("queue") {
        return crate::queue::run(&args[1..], environment, &mut io::stdout().lock(), &mut io::stderr().lock());
    }
    // `quiet` holds the broker's quiet lease for timing-sensitive work: acquire, release, status.
    if args.first().map(String::as_str) == Some("quiet") {
        return crate::quiet::run(&args[1..], environment, &mut io::stdout().lock(), &mut io::stderr().lock());
    }
    if args.first().map(String::as_str) == Some("prune") {
        return crate::prune::run(&args[1..], environment, &mut io::stdout().lock(), &mut io::stderr().lock());
    }
    match client_flow(args, environment, submitted) {
        Ok(code) => code,
        Err(error) if error.code == Some(cutover::RUNTIME_CHANGED) && (!gate_request(environment) || !reset_submission(&Mode::Client, args)) => {
            runtime_changed_exit("rustright", &error, rerun_after_runtime_change(argv0, args, environment, submitted))
        }
        Err(error) => {
            eprint_line(&format!("rustright: {}", error_code_text(&error)));
            submitted.error = Some(error);
            EXIT_FAILURE
        }
    }
}

fn client_flow(args: &[String], environment: &BTreeMap<String, String>, submitted: &mut Submitted) -> RkResult<i32> {
    let first = args.first().map(String::as_str);
    // Offline commands: no broker, no runtime identity.
    if let Some(command @ ("verify-receipt" | "request-digest")) = first {
        let (code, line) = if command == "verify-receipt" { crate::verify::verify_receipt_command(&args[1..])? } else { crate::verify::request_digest_command(&args[1..])? };
        print_line(&line);
        return Ok(code);
    }
    let runtime = load_runtime()?;
    match first {
        Some("list") => {
            if args.len() != 1 {
                return Err(RkError::new("usage: rustright list"));
            }
            let endpoint = endpoint(environment)?;
            let result = client::list_jobs(&endpoint, &runtime, &mut |_| {})?;
            print_line(&result.raw);
            Ok(0)
        }
        Some("resume-admission") => {
            if args.len() != 1 {
                return Err(RkError::new("usage: rustright resume-admission"));
            }
            let endpoint = endpoint(environment)?;
            let result = client::set_admission(&endpoint, None, &runtime, &mut |_| {})?;
            print_line(&result.raw);
            Ok(0)
        }
        Some("pause-admission") => {
            let pause = parse_pause_admission(&args[1..])?;
            let endpoint = endpoint(environment)?;
            let result = client::set_admission(&endpoint, Some(&pause), &runtime, &mut |_| {})?;
            print_line(&result.raw);
            Ok(0)
        }
        Some("receipt") => {
            // The gate's stage close: follow a request that returned at exit (`RUSTRIGHT_RETURN_AT_EXIT`) to its terminal result and print the
            // same `rustright-result` line a submission prints, built from the broker's receipt for that id.
            if args.len() != 2 {
                return Err(RkError::new("usage: rustright receipt <request-id>"));
            }
            let endpoint = endpoint(environment)?;
            let reconnect = Reconnect::from_environment(environment);
            let reached = Cell::new(client::Reached::Nothing);
            let outcome = client::watch_across_restarts(
                &args[1],
                &runtime,
                &SystemClock,
                &reconnect,
                &mut |ms| std::thread::sleep(std::time::Duration::from_millis(ms)),
                &mut |id| eprint_line(&format!("rustright: reconnecting to request {id}; no work is resubmitted")),
                &mut current_runtime_identity,
                &mut |current| {
                    reached.set(client::Reached::Nothing);
                    let outcome = client::watch_job(&endpoint, &args[1], current, &mut |event: &Value| {
                        if event.get("type").and_then(Value::as_str) != Some("HANDSHAKE") {
                            reached.set(client::Reached::Progress);
                        } else if reached.get() == client::Reached::Nothing {
                            reached.set(client::Reached::Handshake);
                        }
                        if event.get("type").and_then(Value::as_str) == Some("RESULT") {
                            *submitted.terminal.borrow_mut() = Some(event.clone());
                        }
                    });
                    (outcome, reached.get())
                },
            );
            *submitted.request_id.borrow_mut() = Some(args[1].clone());
            let error = outcome.err();
            let reply = gate_result(submitted, error.as_ref());
            eprint_line(&format!("rustright-result {reply}"));
            Ok(if error.is_none() && reply["receiptPersisted"] == true && reply.get("code").is_none() { 0 } else { EXIT_FAILURE })
        }
        Some(operation @ ("status" | "attach" | "cancel")) => {
            if args.len() != 2 {
                return Err(RkError::new(format!("usage: rustright {operation} <request-id>")));
            }
            let endpoint = endpoint(environment)?;
            let truncated_said = Cell::new(false);
            let mut stream = |event: &Value| {
                if let Some(notice) = truncated_notice("rustright", event) {
                    if !truncated_said.replace(true) {
                        eprint_line(&notice);
                    }
                }
                stream_event(event);
            };
            let result = match operation {
                "status" => client::status_job(&endpoint, &args[1], &runtime, &mut stream)?,
                "attach" => {
                    // E2E L6-10: follow the job across a broker restart like the submitting client does, instead of ending with "closed before typed job response".
                    let reconnect = Reconnect::from_environment(environment);
                    let reached = Cell::new(client::Reached::Nothing);
                    client::watch_across_restarts(
                        &args[1],
                        &runtime,
                        &SystemClock,
                        &reconnect,
                        &mut |ms| std::thread::sleep(std::time::Duration::from_millis(ms)),
                        &mut |id| eprint_line(&format!("rustright: reconnecting to request {id}; no work is resubmitted")),
                        &mut current_runtime_identity,
                        &mut |current| {
                            reached.set(client::Reached::Nothing);
                            let outcome = client::watch_job(&endpoint, &args[1], current, &mut |event: &Value| {
                                let handshake = event.get("type").and_then(Value::as_str) == Some("HANDSHAKE");
                                if !handshake {
                                    reached.set(client::Reached::Progress);
                                } else if reached.get() == client::Reached::Nothing {
                                    reached.set(client::Reached::Handshake);
                                }
                                stream(event)
                            });
                            (outcome, reached.get())
                        },
                    )?
                }
                _ => client::cancel_job(&endpoint, &args[1], &runtime, None, &mut stream)?,
            };
            print_line(&result.raw);
            Ok(exit_code_of(&result.event))
        }
        _ => {
            let workspace = current_directory()?;
            let message = shims::create_client_request(args, &workspace, environment, &runtime)?;
            submitted.runtime = Some(message.runtime.clone());
            let mut prompt = io::stderr();
            let message = credential::attach_cargo_login_credential(message, &mut || {
                submitted.credential = true;
                credential::read_credential(&mut prompt)
            })?;
            submit_and_stream("rustright", &message, environment, submitted)
        }
    }
}

fn run_managed(shim: &str, argv0: &str, args: &[String], environment: &BTreeMap<String, String>, submitted: &mut Submitted) -> i32 {
    match managed_flow(shim, args, environment, submitted) {
        Ok(code) => code,
        Err(error) if error.code == Some(cutover::RUNTIME_CHANGED) && (!gate_request(environment) || !reset_submission(&Mode::Managed(shim.to_owned()), args)) => {
            runtime_changed_exit("rustright managed-agent", &error, rerun_after_runtime_change(argv0, args, environment, submitted))
        }
        Err(error) => {
            eprint_line(&format!("rustright managed-agent: {}", error_code_text(&error)));
            submitted.error = Some(error);
            EXIT_FAILURE
        }
    }
}

fn managed_flow(shim: &str, args: &[String], environment: &BTreeMap<String, String>, submitted: &mut Submitted) -> RkResult<i32> {
    let runtime = load_runtime()?;
    let workspace = current_directory()?;
    let message = shims::create_managed_agent_request(&ManagedRequestInput { argv0: shim, argv: args, workspace: &workspace, environment, runtime: &runtime })?;
    submitted.runtime = Some(message.runtime.clone());
    let mut prompt = io::stderr();
    let message = credential::attach_cargo_login_credential(message, &mut || {
        submitted.credential = true;
        credential::read_credential(&mut prompt)
    })?;
    submit_and_stream("rustright managed-agent", &message, environment, submitted)
}

#[cfg(test)]
mod reset_result_tests {
    use super::*;
    use serde_json::json;

    fn terminal(event: Value) -> Submitted {
        Submitted { terminal: RefCell::new(Some(event)), ..Submitted::default() }
    }

    fn absolute_path(name: &str) -> String {
        std::env::temp_dir().join(name).to_string_lossy().into_owned()
    }

    #[cfg(unix)]
    #[test]
    fn copied_child_signal_returns_status_without_becoming_parent_emission_error() {
        use std::os::unix::process::ExitStatusExt;
        assert_eq!(copied_client_exit(std::process::ExitStatus::from_raw(9)), 137);
        assert_eq!(copied_client_exit(std::process::ExitStatus::from_raw(17 << 8)), 17);
    }

    #[test]
    fn only_cargo_and_adapter_submissions_select_reset_reply() {
        for command in ["cargo", "run"] {
            // Even malformed requests lacking required arguments need a reset error reply.
            assert!(reset_submission(&Mode::Client, &[command.to_owned()]));
        }
        for command in ["--version", "trampoline-capability", "status", "list", "doctor", "queue", "quiet"] {
            assert!(!reset_submission(&Mode::Client, &[command.to_owned()]));
        }
        for argv in [vec!["--version".to_owned()], vec!["-V".to_owned()], vec!["version".to_owned()], vec!["metadata".to_owned(), "--no-deps".to_owned()]] {
            let mut client_args = vec!["cargo".to_owned()];
            client_args.extend(argv.clone());
            assert!(!reset_submission(&Mode::Client, &client_args));
            assert!(!reset_submission(&Mode::Managed("cargo".to_owned()), &argv));
        }
        assert!(reset_submission(&Mode::Client, &["cargo".to_owned(), "build".to_owned(), "--version".to_owned()]));
        assert!(!reset_submission(&Mode::Managed("rustc".to_owned()), &["--version".to_owned()]));
    }

    #[test]
    fn root_submissions_select_reply_even_without_markers_but_delegated_children_do_not() {
        for marker in [shims::ENV_GATE_COMMIT, shims::ENV_CLASS_A] {
            let mut environment = BTreeMap::from([(marker.to_owned(), String::new())]);
            assert!(gate_request(&environment));
            environment.insert(shims::ENV_PARENT_REQUEST_ID.to_owned(), "parent".to_owned());
            assert!(!gate_request(&environment));
        }
        assert!(gate_request(&BTreeMap::new()));
    }

    #[test]
    fn client_error_before_submission_has_no_invented_execution_or_receipt() {
        let error = RkError::coded(client::BROKER_UNAVAILABLE, "cannot connect\nretry explicitly");
        let reply = gate_result(&Submitted::default(), Some(&error));
        assert_eq!(
            reply,
            json!({
                "requestId": null, "exit": 125, "signal": null, "outputDir": null,
                "receipt": null, "receiptPersisted": false,
                "code": "RK_BROKER_UNAVAILABLE", "message": "cannot connect retry explicitly",
            })
        );
    }

    #[test]
    fn refusal_preserves_broker_code_without_claiming_unadmitted_id() {
        let submitted = terminal(json!({ "type": "RESULT", "id": "not-admitted", "status": "REJECTED", "exitCode": 125,
            "code": "RK_CLASS_A_INVALID", "error": "Class A verdict does not match" }));
        let reply = gate_result(&submitted, Some(&RkError::new("generic client rejection")));
        assert_eq!(reply["code"], "RK_CLASS_A_INVALID");
        assert_eq!(reply["requestId"], Value::Null);
        assert_eq!(reply["message"], "Class A verdict does not match");
        assert_eq!(reply["receiptPersisted"], false);
    }

    #[test]
    fn recorded_refusal_keeps_its_durable_receipt() {
        let path = absolute_path("refused.json");
        let submitted = terminal(json!({ "type": "RESULT", "id": "admitted", "status": "REJECTED", "exitCode": 125,
            "receiptPersisted": true, "receiptPath": path,
            "receipt": { "queueMs": null, "code": "RK_SNAPSHOT_LOCK", "error": "snapshot lock lost" } }));
        let reply = gate_result(&submitted, None);
        assert_eq!(reply["requestId"], "admitted");
        assert_eq!(reply["exit"], 125);
        assert_eq!(reply["outputDir"], Value::Null);
        assert_eq!(reply["receipt"], path);
        assert_eq!(reply["receiptPersisted"], true);
        assert_eq!(reply["code"], "RK_SNAPSHOT_LOCK");
    }

    #[test]
    fn a_refusal_whose_code_is_only_in_the_receipts_reason_keeps_that_code() {
        let path = absolute_path("refused.json");
        let submitted = terminal(json!({ "type": "RESULT", "id": "admitted", "status": "REJECTED", "exitCode": 125,
            "receiptPersisted": true, "receiptPath": path,
            "receipt": { "queueMs": null, "reason": "RK_RECOVERY_PENDING", "error": "job 3b1f1364: reap pending: process-session-enumeration-unavailable" } }));
        let reply = gate_result(&submitted, None);
        assert_eq!(reply["code"], "RK_RECOVERY_PENDING");
        assert_eq!(reply["message"], "job 3b1f1364: reap pending: process-session-enumeration-unavailable");
        // A reason that is a sentence or a lower-case word is not a code: the client's own code stands.
        for reason in ["stalled", "queued request cancelled", "lock-wait-timeout"] {
            let submitted = terminal(json!({ "type": "RESULT", "id": "admitted", "status": "REJECTED", "exitCode": 125, "receipt": { "queueMs": null, "reason": reason } }));
            assert_eq!(gate_result(&submitted, None)["code"], "RK_CLIENT_ERROR", "{reason}");
        }
        assert!(is_refusal_code("CACHE_ADMISSION_BLOCKED") && is_refusal_code("TOOL_CHANGED") && !is_refusal_code("RK") && !is_refusal_code("FAILED"));
    }

    #[test]
    fn executed_command_keeps_actual_exit_and_signal_including_broker_postcondition_failure() {
        for (actual_exit, signal, terminal_exit) in [(0, Value::Null, 125), (17, Value::Null, 17), (125, json!(9), 125)] {
            let path = absolute_path("completed.json");
            let output = absolute_path("target");
            let submitted = terminal(json!({ "type": "RESULT", "id": "ran", "status": "FAILED", "exitCode": terminal_exit,
                "receiptPersisted": true, "receiptPath": path,
                "receipt": { "queueMs": 0, "exitCode": actual_exit, "signal": signal, "outputDir": output } }));
            let reply = gate_result(&submitted, None);
            assert_eq!(reply["exit"], actual_exit);
            assert_eq!(reply["signal"], signal);
            assert_eq!(reply["outputDir"], output);
            assert!(reply.get("code").is_none() && reply.get("message").is_none());
        }
    }

    #[test]
    fn missing_or_relative_receipt_path_never_becomes_durable() {
        for (persisted, path) in [(true, Value::Null), (true, json!("relative.json")), (false, json!(absolute_path("not-persisted.json")))] {
            let submitted = terminal(json!({ "type": "RESULT", "id": "ran", "status": "SUCCEEDED", "exitCode": 0,
                "receiptPersisted": persisted, "receiptPath": path,
                "receipt": { "queueMs": 0, "exitCode": 0, "signal": null, "outputDir": absolute_path("target") } }));
            assert!(!durable_gate_receipt(submitted.terminal.borrow().as_ref().unwrap()));
            let reply = gate_result(&submitted, None);
            assert_eq!(reply["exit"], 0, "command's exit remains distinct from receipt postcondition");
            assert_eq!(reply["receiptPersisted"], false);
            assert_eq!(reply["receipt"], Value::Null);
        }
    }

    #[test]
    fn transport_failure_after_admission_retains_correlation() {
        for (error, code) in
            [(RkError::new("connection closed"), "RK_CLIENT_ERROR"), (RkError::coded(client::OPERATION_DEADLINE, "deadline after SUBMIT, before acknowledgement"), "RK_OPERATION_DEADLINE")]
        {
            let submitted = Submitted { request_id: RefCell::new(Some("owned-request".to_owned())), ..Submitted::default() };
            let reply = gate_result(&submitted, Some(&error));
            assert_eq!(reply["requestId"], "owned-request");
            assert_eq!(reply["exit"], 125);
            assert_eq!(reply["code"], code);
            assert_eq!(reply["receiptPersisted"], false);
        }
    }
}
