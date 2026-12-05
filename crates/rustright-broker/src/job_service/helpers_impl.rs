//! Free helper functions of the job service. A child of `service` so it reaches its private items.

use super::*;

pub(super) fn policy_error(error: rustright_policy::PolicyError) -> RkError {
    match error.node_code {
        Some(code) => RkError::coded(ErrorCode::new(code), error.message),
        None => RkError::new(error.message),
    }
}

/// The OpenSSL record as the receipt and the `NATIVE_OPENSSL` event carry it.
pub(super) fn native_openssl_record(prepared: &NativePrepared) -> Value {
    let status = match prepared.status {
        NativeStatus::Hit => "hit",
        NativeStatus::Miss => "miss",
        NativeStatus::Skipped => "skipped",
    };
    let mut openssl = json!({
        "key": prepared.key,
        "status": status,
        "buildMs": prepared.build_ms,
        "verifyMs": prepared.verify_ms,
        "path": prepared.path.as_ref().map(|path| path.to_string_lossy().into_owned()),
    });
    if let Some(skipped) = &prepared.skipped {
        openssl["skipped"] = json!(skipped);
    }
    if let Some(error) = &prepared.error {
        openssl["error"] = json!(error);
    }
    if let Some(recovered) = &prepared.recovered {
        openssl["recovered"] = json!(recovered);
    }
    if let Some(trigger) = prepared.trigger {
        openssl["trigger"] = json!(trigger);
    }
    json!({ "openssl": openssl })
}

pub(super) fn coded(code: &'static str, message: impl Into<String>) -> RkError {
    RkError::coded(ErrorCode::new(code), message)
}

/// The registered cargo plugin a Class A scan in the gate's exact shape runs: `cargo-deny` for `deny … check`, `cargo-audit` for
/// `audit --db <dir> --no-fetch`; `None` for any other cargo command.
pub(super) fn class_a_scan_plugin(argv: &[String]) -> Option<&'static str> {
    if rustright_policy::command_policy::deny_check_files(argv).is_some() {
        Some("cargo-deny")
    } else if rustright_policy::command_policy::audit_offline_db(argv).is_some() {
        Some("cargo-audit")
    } else {
        None
    }
}

pub(super) fn scheduler_lane(lane: rustright_policy::Lane) -> rustright_scheduler::Lane {
    use rustright_policy::Lane as P;
    use rustright_scheduler::Lane as S;
    match lane {
        P::Control => S::Control,
        P::Analysis => S::Analysis,
        P::WorkspaceWrite => S::WorkspaceWrite,
        P::Build => S::Build,
        P::ToolchainWrite => S::ToolchainWrite,
    }
}

pub(super) fn scheduler_access(access: rustright_policy::WorkspaceAccess) -> Access {
    use rustright_policy::WorkspaceAccess as P;
    match access {
        P::None => Access::None,
        P::Read => Access::Read,
        P::Observe => Access::Observe,
        P::Write => Access::Write,
    }
}

/// Polls a future once and returns its output if it is already ready. Used for scheduler tickets
/// admitted by `try_acquire`, whose permit is delivered before the call returns.
pub(super) fn poll_ready<F: Future>(future: F) -> Option<F::Output> {
    let mut future = std::pin::pin!(future);
    let mut context = std::task::Context::from_waker(std::task::Waker::noop());
    match future.as_mut().poll(&mut context) {
        std::task::Poll::Ready(output) => Some(output),
        std::task::Poll::Pending => None,
    }
}

pub(super) fn iso(ms: u64) -> String {
    iso8601_utc_millis(ms)
}

/// Writes a small JSON state file the way the forecast and peak tables are: a temporary beside it, then a rename.
pub(super) fn write_marker(path: &Path, value: &Value) -> std::io::Result<()> {
    let parent = path.parent().unwrap_or_else(|| Path::new("."));
    std::fs::create_dir_all(parent)?;
    let mut bytes = serde_json::to_vec_pretty(value).map_err(std::io::Error::other)?;
    bytes.push(b'\n');
    rustright_core::fs::atomic_write_private(path, &bytes)
}

/// Compile profile for the cache: `release` for shipping builds, `release-iterate`
/// for the manifest's incremental policy, `development` otherwise. The cohort understands `--release` and
/// `--profile X`; `bench` defaults to `release`.
pub(super) fn cache_profile(shim: &str, argv: &[String]) -> &'static str {
    if shim != "cargo" {
        return "release";
    }
    let cargo_argv = argv.split(|v| v == "--").next().unwrap_or(argv);
    let subcommand = cargo_argv.iter().find(|value| !value.starts_with('-') && !value.starts_with('+'));
    let default = if subcommand.is_some_and(|value| value == "bench") { "release" } else { "development" };
    let cohort = cargo_cohort(&CohortInput { argv: cargo_argv.to_vec(), profile: Some(default.to_owned()), ..Default::default() });
    match cohort.profile.as_str() {
        "release-iterate" => "release-iterate",
        "release" => "release",
        _ => "development",
    }
}

/// BR19 `profile`: the profile the request really builds with. The cache buckets (`development`, `release`, `release-iterate`) keep their names;
/// a custom Cargo profile (`--profile ci`) is named as requested instead of being folded into `development` (GB-11).
pub(super) fn effective_profile(shim: &str, argv: &[String], bucket: &'static str) -> String {
    if shim != "cargo" {
        return bucket.to_owned();
    }
    let cargo_argv = argv.split(|v| v == "--").next().unwrap_or(argv);
    let requested = cargo_argv.iter().enumerate().find_map(|(at, value)| match value.strip_prefix("--profile=") {
        Some(name) => Some(name.to_owned()),
        None => (value == "--profile").then(|| cargo_argv.get(at + 1).cloned()).flatten(),
    });
    match requested.as_deref() {
        Some(name) if !name.is_empty() && !matches!(name, "dev" | "test" | "development" | "release" | "release-iterate" | "bench") => name.to_owned(),
        _ => bucket.to_owned(),
    }
}

/// This host's name, signed into provenance so a receipt cannot be presented as another host's.
pub(super) fn host_name() -> String {
    #[cfg(unix)]
    {
        let mut buffer = [0u8; 256];
        // SAFETY: the buffer is writable for its whole length, and that length is passed.
        if unsafe { libc::gethostname(buffer.as_mut_ptr().cast(), buffer.len()) } == 0 {
            let end = buffer.iter().position(|b| *b == 0).unwrap_or(buffer.len());
            return String::from_utf8_lossy(&buffer[..end]).into_owned();
        }
        String::new()
    }
    #[cfg(not(unix))]
    {
        std::env::var("COMPUTERNAME").unwrap_or_default()
    }
}

/// One recorded rewrite between two argument vectors: what was added and what was removed.
pub(super) fn transformation(kind: &str, reason: &str, before: &[String], after: &[String]) -> Option<Value> {
    if before == after {
        return None;
    }
    let added: Vec<&String> = after.iter().filter(|value| !before.contains(value)).collect();
    let removed: Vec<&String> = before.iter().filter(|value| !after.contains(value)).collect();
    Some(json!({ "kind": kind, "reason": reason, "added": added, "removed": removed, "before": before, "after": after }))
}

/// Replace any caller `--target-dir` (before `--`) with `directory`, placed after the subcommand.
pub(super) fn with_target_dir(argv: &[String], directory: &str) -> Vec<String> {
    let split = argv.iter().position(|a| a == "--").unwrap_or(argv.len());
    let (head, tail) = argv.split_at(split);
    let mut values: Vec<String> = Vec::new();
    let mut index = 0;
    while index < head.len() {
        if head[index] == "--target-dir" {
            index += 2;
            continue;
        }
        if head[index].starts_with("--target-dir=") {
            index += 1;
            continue;
        }
        values.push(head[index].clone());
        index += 1;
    }
    values.push("--target-dir".into());
    values.push(directory.to_owned());
    values.extend(tail.iter().cloned());
    values
}

/// Target triples named by `--target` (`rustright_policy::cross_target::requested_targets`, the contract's rule).
pub(super) fn compilation_targets(shim: &str, argv: &[String]) -> RkResult<Vec<String>> {
    rustright_policy::cross_target::requested_targets(shim, argv).map_err(policy_error)
}

pub(super) fn reject_event(message: &str, code: Option<&str>) -> Value {
    match code {
        Some(code) => json!({ "type": "RESULT", "exitCode": 125, "status": "REJECTED", "error": message, "code": code }),
        None => json!({ "type": "RESULT", "exitCode": 125, "status": "REJECTED", "error": message }),
    }
}

/// Polls `still_open` every 10 ms until it is false (returns true) or `deadline` passes (returns false).
/// Returns at once when nothing is open, so jobs that finish promptly are not delayed.
pub(super) async fn drain_with_deadline(deadline: Duration, mut still_open: impl FnMut() -> bool) -> bool {
    let started = std::time::Instant::now();
    loop {
        if !still_open() {
            return true;
        }
        if started.elapsed() >= deadline {
            return false;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

/// The requester, parent gate run and broker version a QUEUED event carries. The requester is the shim and client that submitted
/// and the gate it named; the parent gate run is the request's own `run` (`RUSTRIGHT_GATE_RUN`), absent when no gate run asked.
pub(super) fn queued_attribution(agent: &ManagedAgentRequest, broker_version: &str) -> (Value, Value, String) {
    let requester = json!({ "shim": agent.shim, "clientDigest": agent.runtime.client_digest });
    (requester, json!(agent.run), broker_version.to_owned())
}

/// The token naming this job's run-unique leaves of a native call's managed state (`NativeLayout::new`): the job id itself when the layout accepts it
/// (1 to 64 of A-Z, a-z, 0-9, `_`, `-`), else a digest of it, so one job always has one token and two jobs never share one.
pub(super) fn native_run_token(id: &str) -> String {
    if !id.is_empty() && id.len() <= 64 && id.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-')) {
        return id.to_owned();
    }
    format!("j{}", &hex::encode(Sha256::digest(id.as_bytes()))[..32])
}

/// Prepares a native call before its spawn (RR-NATIVE `ManagedCall`): creates the directories it names and writes the files it names (Gradle's output init
/// script), every one inside `state` (the job's managed native state, which the caller made and checked). A path that is not under `state`, a directory that
/// resolves outside it, a link, a file that is not a regular file, or a file already there with other content is refused: a managed file is never silently
/// replaced and never followed through a link.
pub(super) fn prepare_native_call(call: &rustright_policy::native_adapters::ManagedCall, state: &Path) -> Result<(), String> {
    use std::io::Write;
    let root = std::fs::canonicalize(state).map_err(|e| format!("the managed state {} cannot be resolved: {e}", state.display()))?;
    let under_state = |path: &Path| -> Result<(), String> {
        if path.starts_with(state) && !path.components().any(|part| matches!(part, std::path::Component::ParentDir)) {
            Ok(())
        } else {
            Err(format!("{} is not inside the managed state {}", path.display(), state.display()))
        }
    };
    let resolves_inside = |path: &Path| -> Result<(), String> {
        match std::fs::canonicalize(path) {
            Ok(real) if real.starts_with(&root) => Ok(()),
            Ok(real) => Err(format!("{} resolves to {}, outside the managed state", path.display(), real.display())),
            Err(e) => Err(format!("{} cannot be resolved: {e}", path.display())),
        }
    };
    for directory in &call.directories {
        under_state(directory)?;
        std::fs::create_dir_all(directory).map_err(|e| format!("{}: {e}", directory.display()))?;
        resolves_inside(directory)?;
    }
    for (path, content) in &call.files {
        under_state(path)?;
        if let Some(parent) = path.parent() {
            std::fs::create_dir_all(parent).map_err(|e| format!("{}: {e}", parent.display()))?;
            resolves_inside(parent)?;
        }
        match std::fs::symlink_metadata(path) {
            Ok(meta) if meta.file_type().is_file() => {
                let existing = std::fs::read(path).map_err(|e| format!("{}: {e}", path.display()))?;
                if existing != content.as_bytes() {
                    return Err(format!("{} already exists with other content", path.display()));
                }
            }
            Ok(_) => return Err(format!("{} is a link or not a regular file", path.display())),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
                // `create_new` never follows a link planted since the check above.
                let mut file = std::fs::OpenOptions::new().write(true).create_new(true).open(path).map_err(|e| format!("{}: {e}", path.display()))?;
                file.write_all(content.as_bytes()).and_then(|()| file.sync_all()).map_err(|e| format!("{}: {e}", path.display()))?;
            }
            Err(error) => return Err(format!("{}: {error}", path.display())),
        }
    }
    Ok(())
}

/// One row of a snapshot-bound adapter root's signed `nestedChildren` (rustright#190): the child as it was admitted or, once it ended, as it ran. The argv is
/// the one the job ran with, redacted as every record redacts it; `cwd` is where it ran; `outputDir` is the nested target its receipt records (`nestedTarget`),
/// `null` for a child with none (a compiler, an adapter). `parentRequestId` is the child's direct parent: the root, or a child for a grandchild.
pub(super) fn nested_child_row(live: &Job, status: &str, exit_code: Value) -> Value {
    json!({
        "requestId": live.id,
        "parentRequestId": live.parent_id,
        "shim": live.shim,
        "argv": redact_credential_argv(&live.shim, &live.invoke_argv),
        "cwd": live.execution_cwd,
        "exitCode": exit_code,
        "status": status,
        "outputDir": live.nested_target,
    })
}

/// A token typed into argv never reaches a rejection record.
/// `testExecutables` rows (#224): each executable's sha256 and size, read in 1 MiB chunks. A file that cannot be read withholds the whole list.
pub(super) fn hash_test_executables(executables: Vec<(String, String, String, String)>) -> Result<Vec<Value>, String> {
    use sha2::{Digest, Sha256};
    use std::io::Read;
    let mut rows = Vec::with_capacity(executables.len());
    let mut buffer = vec![0u8; 1 << 20];
    for (package_id, target, kind, path) in executables {
        let mut file = std::fs::File::open(&path).map_err(|error| format!("test executable {path}: {error}"))?;
        let mut hasher = Sha256::new();
        let mut bytes: u64 = 0;
        loop {
            let read = file.read(&mut buffer).map_err(|error| format!("test executable {path}: {error}"))?;
            if read == 0 {
                break;
            }
            hasher.update(&buffer[..read]);
            bytes += read as u64;
        }
        rows.push(json!({ "package_id": package_id, "target": target, "kind": kind, "path": path, "sha256": hex::encode(hasher.finalize()), "bytes": bytes }));
    }
    Ok(rows)
}

/// Toolchain name and Rustup home when cargo sits in `toolchains/<name>/bin`.
pub(super) fn registered_rustup_context(cargo: &Path) -> (Option<String>, Option<String>) {
    let bin = cargo.parent();
    let toolchain_root = bin.and_then(Path::parent);
    let toolchains_root = toolchain_root.and_then(Path::parent);
    let lower_name = |path: Option<&Path>| path.and_then(Path::file_name).map(|n| n.to_string_lossy().to_ascii_lowercase());
    match (lower_name(bin).as_deref(), lower_name(toolchains_root).as_deref(), toolchain_root, toolchains_root) {
        (Some("bin"), Some("toolchains"), Some(root), Some(toolchains)) => {
            (root.file_name().map(|n| n.to_string_lossy().into_owned()), toolchains.parent().map(|home| home.to_string_lossy().into_owned()))
        }
        _ => (None, None),
    }
}

/// Per-root capability token. Two v4 UUIDs supply 244 bits from the OS random source.
pub(super) fn new_root_token() -> String {
    format!("{}{}", uuid::Uuid::new_v4().simple(), uuid::Uuid::new_v4().simple())
}

/// Copy of a request with `evidenceClass` removed from the managed-agent payload(s).
pub(super) fn without_evidence_class(request: &Value) -> Value {
    let mut copy = request.clone();
    if let Some(object) = copy.as_object_mut() {
        object.remove("evidenceClass");
        if let Some(job) = object.get_mut("job").and_then(Value::as_object_mut) {
            job.remove("evidenceClass");
        }
    }
    copy
}

/// Whether `reason` is one of the deadlines (the broker-wide `jobDeadlineMs`, a class's, or a read-only job's, BR26/BR7).
pub(super) fn is_deadline_reason(reason: &str) -> bool {
    matches!(reason, "deadline" | "class-deadline" | "read-only-deadline" | QUEUE_DEADLINE_REASON)
}

/// E2E L1-09: why the broker stopped a job on its own account, for the stops whose reason otherwise reaches only the receipt. The user's cancel,
/// a disconnect, a preemption, a drain and a shutdown are not here (the caller asked, or the job resumes), and the watchdog stops publish their
/// own notes.
pub(super) fn broker_stop_note(reason: &str) -> Option<&'static str> {
    match reason {
        "deadline" | "class-deadline" | "read-only-deadline" => Some("the job ran past its deadline"),
        QUEUE_DEADLINE_REASON => Some("the job waited in the queue past limits.queueDeadlineMs; the QUEUE_DEADLINE event names what held it"),
        "sccache-unavailable" => Some("the required sccache gateway became unavailable"),
        _ => None,
    }
}

/// Provenance recorded for an internal cancellation reason.
pub(super) fn provenance_for(reason: &str) -> &'static str {
    match reason {
        "explicit-cancel" => "USER_CANCEL",
        "broker-shutdown" => "BROKER_SHUTDOWN",
        "deadline" | "class-deadline" | "read-only-deadline" | "test-run-cap" | QUEUE_DEADLINE_REASON => "DEADLINE",
        "stalled" | "lock-wait-timeout" => "STALL_WATCHDOG",
        "client-disconnected" => "CLIENT_DISCONNECT",
        "gate-owner-lost" => "GATE_OWNER_LOST",
        // B01: the reasons the broker raises that used to read UNKNOWN.
        "sccache-unavailable" => "CACHE_UNAVAILABLE",
        "parent-exited" => "PARENT_EXITED",
        "admission-closed" => "ADMISSION_CLOSED",
        _ if reason.starts_with(SUPERSEDED_PREFIX) => "SUPERSEDED_BY_NEWER_RUN",
        DRAIN_REASON => "CUTOVER_DRAIN",
        _ if reason.starts_with("parent-") => "PARENT_CANCEL",
        _ => "UNKNOWN",
    }
}

/// B01: what the receipt's `cancellation.requester` says when nothing more is known. A broker-raised reason names itself; a client's cancel carries what
/// the wire gave (`client_identity`: `clientDigest`, runtime version, an optional caller pid/identity the client chose to send) merged in by the caller.
pub(super) fn requester_for(reason: &str, explicit_source: Option<&'static str>, detail: Option<String>) -> Value {
    match explicit_source {
        Some(source) => {
            json!({ "kind": "client", "source": source, "detail": detail.unwrap_or_else(|| format!("a client sent CANCEL ({source}); the request carried no caller identity beyond its runtime digest")) })
        }
        None => json!({ "kind": "broker", "reason": reason, "detail": detail.unwrap_or_else(|| broker_detail_for(reason)) }),
    }
}

/// B01: the optional `requester` object a client may add beside a `CANCEL` request (additive; the typed request ignores it). Only short scalar values of a
/// fixed set of keys are kept (`pid`, `identity`, `name`, `tool`, `host`, `parentPid`), so a caller cannot inflate a receipt.
pub(super) fn caller_from_wire(raw: Option<&Value>) -> Option<Value> {
    let object = raw?.as_object()?;
    let mut kept = serde_json::Map::new();
    for key in ["pid", "identity", "name", "tool", "host", "parentPid"] {
        match object.get(key) {
            Some(Value::Number(number)) => {
                kept.insert(key.to_owned(), Value::Number(number.clone()));
            }
            Some(Value::String(text)) => {
                kept.insert(key.to_owned(), Value::String(text.chars().take(200).collect()));
            }
            _ => {}
        }
    }
    (!kept.is_empty()).then_some(Value::Object(kept))
}

/// B01: the requester of a client's `CANCEL`: what the wire already carries (the runtime's client digest and version, the source it named) plus the
/// caller identity the client volunteered, if any, and how many clients were attached to the job.
pub(super) fn client_requester(source: &'static str, runtime: &RuntimeIdentity, caller: Option<Value>, attached_clients: Option<usize>) -> Value {
    let mut requester = requester_for("explicit-cancel", Some(source), None);
    requester["clientDigest"] = json!(runtime.client_digest);
    requester["runtimeVersion"] = json!(runtime.version);
    requester["caller"] = caller.unwrap_or(Value::Null);
    if let Some(attached) = attached_clients {
        requester["attachedClients"] = json!(attached);
    }
    requester
}

/// B01: one sentence on why the broker itself raised `reason`, for a cancel with no more specific observation.
pub(super) fn broker_detail_for(reason: &str) -> String {
    match reason {
        "client-disconnected" => "the last client watching the job disconnected".to_owned(),
        "broker-shutdown" => "the broker is shutting down".to_owned(),
        "stalled" => "the stall watchdog saw no progress within its limit".to_owned(),
        "lock-wait-timeout" => "the job waited on a file lock past the lock-wait limit".to_owned(),
        "deadline" | "class-deadline" | "read-only-deadline" => "the job ran past its deadline".to_owned(),
        QUEUE_DEADLINE_REASON => "the job waited in the queue past limits.queueDeadlineMs".to_owned(),
        "test-run-cap" => "the test run passed its cap".to_owned(),
        "sccache-unavailable" => "the sccache gateway the job requires became unavailable".to_owned(),
        "gate-owner-lost" => "the gate's snapshot lock or its owning process was no longer as admitted".to_owned(),
        "parent-exited" => "the parent job's process exited while this nested job was still running".to_owned(),
        "admission-closed" => "the broker closed admission".to_owned(),
        DRAIN_REASON => "a runtime cutover drain cancelled live work".to_owned(),
        _ if reason.starts_with(SUPERSEDED_PREFIX) => format!("a newer run of the same app replaced it ({reason})"),
        _ => match reason.strip_prefix("parent-") {
            Some(inner) => format!("its parent job was cancelled ({inner})"),
            None => format!("the broker raised an internal cancel reason with no description: {reason}"),
        },
    }
}

/// Constant-time byte comparison; the lengths are compared first.
pub(super) fn constant_time_eq(left: &[u8], right: &[u8]) -> bool {
    left.len() == right.len() && left.iter().zip(right).fold(0u8, |acc, (a, b)| acc | (a ^ b)) == 0
}

pub(super) fn source_wire(source: rustright_protocol::CancellationSource) -> &'static str {
    use rustright_protocol::CancellationSource as C;
    match source {
        C::UserCancel => "USER_CANCEL",
        C::OperatorCancel => "OPERATOR_CANCEL",
        C::ClientSignal => "CLIENT_SIGNAL",
        C::ReleasePriorityCancel => "RELEASE_PRIORITY_CANCEL",
        // B01: every source names itself; UNKNOWN is only a client that sent UNKNOWN.
        C::ParentCancel => "PARENT_CANCEL",
        C::BrokerShutdown => "BROKER_SHUTDOWN",
        C::Deadline => "DEADLINE",
        C::StorageFloor => "STORAGE_FLOOR",
        C::StallWatchdog => "STALL_WATCHDOG",
        C::ContainmentFailure => "CONTAINMENT_FAILURE",
        C::Unknown => "UNKNOWN",
    }
}

/// Current value of a cancellation channel.
pub(super) fn cancel_now_flag(rx: &watch::Receiver<bool>) -> bool {
    *rx.borrow()
}

/// Whether ANSI-stripped output has Cargo's executable-start line (`Running` followed by a quoted target).
pub(super) fn is_resident_marker(output: &str) -> bool {
    strip_ansi(output).lines().any(|line| {
        let Some(after) = line.trim_start().strip_prefix("Running") else {
            return false;
        };
        let quoted = after.trim_start();
        after.len() > quoted.len() && (quoted.starts_with('`') || quoted.starts_with('\''))
    })
}

/// One sample of a running tree's resources and the data volume's free space, read on a blocking thread.
/// The handle goes in and comes back: nothing else touches the process while it is being read.
pub(super) async fn sample_async(mut running: Box<dyn RunningProcess>, free_space: Arc<dyn FreeSpace>, path: String) -> (Box<dyn RunningProcess>, Option<Value>, RkResult<u64>) {
    tokio::task::spawn_blocking(move || {
        let sampled = running.sample_resources();
        let free = free_space.available_bytes(&path);
        (running, sampled, free)
    })
    .await
    .unwrap_or_else(|_| panic!("process sampling task panicked"))
}

/// One fast reading of a running tree's resources (`sampling`), on a blocking thread: the free-space read of [`sample_async`] is left to the steady interval.
pub(super) async fn sample_resources_async(mut running: Box<dyn RunningProcess>) -> (Box<dyn RunningProcess>, Option<Value>) {
    tokio::task::spawn_blocking(move || {
        let sampled = running.sample_resources();
        (running, sampled)
    })
    .await
    .unwrap_or_else(|_| panic!("process sampling task panicked"))
}

pub(super) async fn terminate_async(mut running: Box<dyn RunningProcess>, grace: Duration) -> (Box<dyn RunningProcess>, ReapReport) {
    tokio::task::spawn_blocking(move || {
        let report = running.terminate(grace);
        (running, report)
    })
    .await
    .unwrap_or_else(|_| panic!("process terminate task panicked"))
}

/// Keeps at most the last `limit` bytes of `text`, cutting at a character boundary. A byte offset can fall inside a
/// multi-byte character (box drawing and check marks in compiler output); draining at the raw offset panicked and
/// left the job RUNNING with no process.
pub(super) fn keep_tail(text: &mut String, limit: usize) {
    if text.len() <= limit {
        return;
    }
    let mut cut = text.len() - limit;
    while !text.is_char_boundary(cut) {
        cut += 1;
    }
    text.drain(..cut);
}

/// Runs closure work (hashing, listing) on a blocking thread under a [`Control`]. A cancel or an overdue
/// deadline raises the control's flag, so the walk itself stops, and the wait is abandoned at once; a thread
/// that cannot be interrupted (a read on a dead mount) is left behind rather than awaited.
pub(super) async fn closure_step<T: Send + 'static>(cancel: &mut watch::Receiver<bool>, limit: Duration, work: impl FnOnce(&Control) -> T + Send + 'static) -> Result<T, ClosureStop> {
    let control = Control::bounded(limit);
    let flag = control.cancel_flag();
    let handle = tokio::task::spawn_blocking(move || work(&control));
    tokio::select! {
        done = handle => done.map_err(|_| ClosureStop::Failed),
        _ = wait_for_cancel(cancel) => {
            flag.store(true, Ordering::SeqCst);
            Err(ClosureStop::Cancelled)
        }
        _ = tokio::time::sleep(limit + CLOSURE_GRACE) => {
            flag.store(true, Ordering::SeqCst);
            Err(ClosureStop::Deadline)
        }
    }
}

pub(super) fn exec_cwd_of(job: &Arc<Mutex<Job>>) -> String {
    lock(job).execution_cwd.clone()
}

/// Adds each libuv-required variable that `env` lacks (Windows names are case-insensitive, so an
/// existing `SystemRoot` suppresses `SYSTEMROOT`) and that `lookup` can supply.
pub(super) fn add_libuv_windows_variables(env: &mut BTreeMap<String, String>, lookup: impl Fn(&str) -> Option<String>) {
    for key in LIBUV_WINDOWS_REQUIRED {
        if env.keys().any(|present| present.eq_ignore_ascii_case(key)) {
            continue;
        }
        if let Some(value) = lookup(key) {
            env.insert(key.to_owned(), value);
        }
    }
}

pub(super) fn recovery_wait_refusal(key: &str, ensured: super::super::recovery::Ensured) -> RkResult<()> {
    match ensured {
        super::super::recovery::Ensured::Waiting { waited } => Err(coded(
            RK_RECOVERY_PENDING,
            format!(
                "{RK_RECOVERY_PENDING}: restart recovery of workspace {key} is still running (waited {} ms); it was not admitted, and the request can be retried when recovery ends",
                waited.as_millis()
            ),
        )),
        _ => Ok(()),
    }
}

/// Writes a terminal receipt and, for a root that held its workspace, releases the workspace's active root.
pub(super) fn persist_terminal(state: &ThinState, release_root: Option<&str>, id: &str, receipt: &Value) -> RkResult<()> {
    match release_root {
        Some(root) => state.finish(Path::new(root), id, receipt.clone()).map(|_| ()),
        None => state.write_receipt(id, receipt.clone()).map(|_| ()),
    }
}

/// Reads a chunk of job output: whether its last non-empty line is Cargo waiting for a file lock (and which),
/// or other output that ends a wait.
pub(super) fn cargo_lock_signal(text: &str) -> LockSignal {
    match text.lines().rev().map(str::trim).find(|line| !line.is_empty()) {
        None => LockSignal::None,
        Some(line) if line.starts_with("Blocking waiting for file lock on") => LockSignal::Waiting(if line.contains("package cache") {
            "waiting-on-package-cache-lock"
        } else if line.contains("build directory") || line.contains("artifact directory") {
            "waiting-on-build-directory-lock"
        } else {
            "waiting-on-lock"
        }),
        Some(_) => LockSignal::Resumed,
    }
}

/// Cargo invocations that compile nothing, whatever their target: `package`/`publish` with `--no-verify` (the
/// archive is built from sources without a build) and `package --list`. Their freshness census would only count
/// untouched units (#107).
/// `MAKEFLAGS` with its job count lowered to `jobs`, when it names one above `jobs` (or `-j` with no count, which is unlimited); `None` when it
/// names none (make then runs one job) or one within `jobs`. Reads `-jN`, `-j N`, `--jobs=N`, `--jobs N` and a short cluster such as `-kjN`.
pub(super) fn cap_makeflags_jobs(makeflags: &str, jobs: u32) -> Option<String> {
    let tokens: Vec<&str> = makeflags.split_whitespace().collect();
    let mut out: Vec<String> = Vec::with_capacity(tokens.len() + 1);
    let mut changed = false;
    let mut at = 0;
    while at < tokens.len() {
        let (first, token) = (at, tokens[at]);
        at += 1;
        let (keep, count): (Option<&str>, Option<&str>) = if let Some(value) = token.strip_prefix("--jobs=") {
            (None, Some(value))
        } else if token == "--jobs" {
            (None, tokens.get(at).copied().filter(|next| next.bytes().all(|b| b.is_ascii_digit())).inspect(|_| at += 1))
        } else if token.starts_with('-') && !token.starts_with("--") {
            match token[1..].find('j') {
                Some(position) if token[1..1 + position].bytes().all(|b| b.is_ascii_alphabetic()) => {
                    let rest = &token[2 + position..];
                    let before = &token[..1 + position];
                    if rest.bytes().all(|b| b.is_ascii_digit()) {
                        let next = if rest.is_empty() { tokens.get(at).copied().filter(|next| !next.is_empty() && next.bytes().all(|b| b.is_ascii_digit())).inspect(|_| at += 1) } else { Some(rest) };
                        (Some(before), next)
                    } else {
                        out.push(token.to_owned());
                        continue;
                    }
                }
                _ => {
                    out.push(token.to_owned());
                    continue;
                }
            }
        } else {
            out.push(token.to_owned());
            continue;
        };
        match count.map(|raw| raw.parse::<u32>()) {
            Some(Ok(value)) if value <= jobs => out.push(tokens[first..at].join(" ")),
            _ => {
                changed = true;
                if let Some(before) = keep.filter(|before| before.len() > 1) {
                    out.push(before.to_owned());
                }
                out.push(format!("-j{jobs}"));
            }
        }
    }
    changed.then(|| out.join(" "))
}

/// A domain-separated digest of each forwarded test variable, keyed by name: what receipts and the coalescing key
/// record instead of the value (rustright#116). The name is part of the hash, so equal values under two names differ.
pub(super) fn test_env_digests(environment: &BTreeMap<String, String>) -> BTreeMap<String, String> {
    environment
        .iter()
        .map(|(name, value)| {
            let mut bytes = b"rustright-test-env-v1\0".to_vec();
            bytes.extend_from_slice(name.as_bytes());
            bytes.push(0);
            bytes.extend_from_slice(value.as_bytes());
            (name.clone(), rustright_protocol::attestation::sha256_hex(&bytes))
        })
        .collect()
}

/// `buildRules.primaryCheckoutRoots` as listed and as real paths, without duplicates: a workspace's identity is a
/// real path, while a checkout's cwd may keep an alias spelling (a junction on Windows), so a root listed by either
/// spelling of a moved tree (`/Volumes/D/claude` -> `/Volumes/E/claude`) matches both, and the second-checkout check
/// compares checkouts by real path ([`rustright_policy::build_rules::same_checkout`]).
/// The primary checkout of each `owner/name` repository under `roots`, as canonical paths, once each. `roots` lists
/// both spellings of a root, so one checkout can be found twice. An entry with no checkout there pins nothing.
pub(super) fn warm_pinned_roots(entries: &[String], roots: &[PathBuf]) -> Vec<PathBuf> {
    let mut pinned: Vec<PathBuf> = Vec::new();
    for entry in entries {
        let Some(checkout) = rustright_policy::build_rules::primary_checkout_of(&entry.to_ascii_lowercase(), roots) else { continue };
        let checkout = rustright_core::canonicalize(&checkout).unwrap_or(checkout);
        if !pinned.contains(&checkout) {
            pinned.push(checkout);
        }
    }
    pinned
}

pub(super) fn canonical_primary_roots(roots: &[String]) -> Vec<std::path::PathBuf> {
    let mut out: Vec<std::path::PathBuf> = Vec::new();
    for root in roots {
        let path = std::path::PathBuf::from(root);
        let real = rustright_core::canonicalize(&path).ok();
        for candidate in std::iter::once(path).chain(real) {
            if !out.contains(&candidate) {
                out.push(candidate);
            }
        }
    }
    out
}

/// A read-only observation admitted from a non-primary checkout (rustright#138) reads the checkout it was submitted
/// from: a `--manifest-path` (the shim rewrites it absolute and submits its directory as the workspace) must name a
/// manifest inside the request's workspace. One that points elsewhere, or that cannot be resolved, is refused as
/// `RK_NOT_PRIMARY_CHECKOUT` rather than admitted on the strength of a different tree's identity.
pub(super) fn observation_stays_in_workspace(workspace: &str, argv: &[String]) -> RkResult<()> {
    let Some(manifest) = rustright_policy::build_rules::manifest_path_argument(argv) else { return Ok(()) };
    let refused = || {
        coded(
            rustright_policy::build_rules::RK_NOT_PRIMARY_CHECKOUT,
            format!(
                "{}: --manifest-path {manifest} is not inside {workspace}; a read-only observation from a non-primary checkout reads only its own manifest",
                rustright_policy::build_rules::RK_NOT_PRIMARY_CHECKOUT
            ),
        )
    };
    let manifest = Path::new(manifest);
    let manifest = if manifest.is_absolute() { manifest.to_path_buf() } else { Path::new(workspace).join(manifest) };
    let Ok(root) = rustright_core::canonicalize(Path::new(workspace)) else { return Err(refused()) };
    // The manifest file itself, so neither a symlinked directory nor a `Cargo.toml` that is a symlink leaves the
    // workspace; a manifest that does not exist is refused too.
    match rustright_core::canonicalize(&manifest) {
        Ok(manifest) if manifest.starts_with(&root) => Ok(()),
        _ => Err(refused()),
    }
}

// Keep the strict scan's failure or detached-child evidence; an ordinary scan may omit
// unreadable environments and cannot certify admission-child clearance.
pub(super) fn select_survivor_scan<T>(strict: bool, strict_scan: impl FnOnce() -> T, ordinary_scan: impl FnOnce() -> T) -> T {
    if strict {
        strict_scan()
    } else {
        ordinary_scan()
    }
}

/// Completes the receipt's `postChecks` (`rustright.post-checks.v1`) with the later checks and the one verdict over all of them: `inputClosure` (the
/// re-digest of the snapshot: `verified`, `inputs-mutated`, `unverified`, or `not-applicable` when the job had no snapshot or no repository root), `inputBoundary` (an
/// attested root's post-exit walk: `intact`, `violated`, `unverified`, `unrequested`, or `not-applicable` when the receipt is not attested), and
/// `verified`, true only when the checks ran, none failed, the closure is `verified` or not applicable and the boundary is `intact`, `unrequested` or
/// not applicable. Called before signing with the boundary verdict, so the signed object is final; a receipt with no `postChecks` is left alone.
pub(super) fn complete_post_checks(receipt: &mut Value, boundary: Option<&Value>) {
    // A job with no repository root (a version probe, a tool outside any checkout) has no closure to verify: that is not applicable, not unverified
    // (Dell, 2026-11-04: `cargo --version` signed `verified: false` for it). Only that reason maps; every other `unverified` stays one.
    let closure = match (receipt.pointer("/inputClosure/status").and_then(Value::as_str), receipt.pointer("/inputClosure/reason").and_then(Value::as_str)) {
        (None, _) | (Some("unverified"), Some("no repository root")) => "not-applicable".to_owned(),
        (Some(status), _) => status.to_owned(),
    };
    let boundary = boundary.and_then(|boundary| boundary.get("status")).and_then(Value::as_str).unwrap_or("not-applicable").to_owned();
    let Some(checks) = receipt.get_mut("postChecks").and_then(Value::as_object_mut) else { return };
    let ran = checks.get("ran").and_then(Value::as_bool) == Some(true);
    let none_failed = checks.get("failed").and_then(Value::as_array).is_some_and(Vec::is_empty);
    let verified = rustright_protocol::attestation::post_checks_verified(ran, none_failed, &closure, &boundary);
    checks.insert("inputClosure".to_owned(), json!(closure));
    checks.insert("inputBoundary".to_owned(), json!(boundary));
    checks.insert("verified".to_owned(), json!(verified));
}

#[cfg(test)]
mod requester_tests {
    use super::{caller_from_wire, client_requester, requester_for};
    use rustright_protocol::RuntimeIdentity;
    use serde_json::json;

    #[test]
    fn a_broker_raised_cancel_names_why_and_a_client_cancel_names_what_the_wire_gave() {
        let broker = requester_for("gate-owner-lost", None, Some("lock file missing".to_owned()));
        assert_eq!(broker["kind"], "broker");
        assert_eq!(broker["reason"], "gate-owner-lost");
        assert_eq!(broker["detail"], "lock file missing");
        // With no observation, the reason's own description stands in; it is never empty.
        assert!(!requester_for("parent-exited", None, None)["detail"].as_str().unwrap().is_empty());
        assert!(requester_for("never-raised", None, None)["detail"].as_str().unwrap().contains("never-raised"));

        let digest = "a".repeat(64);
        let runtime = RuntimeIdentity::new(rustright_protocol::RUNTIME_MANIFEST_SCHEMA, "1.2.3", &digest, &"b".repeat(64)).unwrap();
        let client = client_requester("USER_CANCEL", &runtime, Some(json!({ "pid": 4242 })), Some(2));
        assert_eq!(client["kind"], "client");
        assert_eq!(client["source"], "USER_CANCEL");
        assert_eq!(client["clientDigest"], digest);
        assert_eq!(client["caller"]["pid"], 4242);
        assert_eq!(client["attachedClients"], 2);
    }

    #[test]
    fn only_a_short_known_caller_record_is_kept_from_the_wire() {
        let wire = json!({ "pid": 77, "name": "rustright", "identity": "x".repeat(500), "nested": { "a": 1 }, "extra": "dropped", "tool": ["array"] });
        let kept = caller_from_wire(Some(&wire)).unwrap();
        assert_eq!(kept["pid"], 77);
        assert_eq!(kept["name"], "rustright");
        assert_eq!(kept["identity"].as_str().unwrap().len(), 200);
        assert!(kept.get("nested").is_none() && kept.get("extra").is_none() && kept.get("tool").is_none());
        assert!(caller_from_wire(None).is_none());
        assert!(caller_from_wire(Some(&json!("text"))).is_none());
        assert!(caller_from_wire(Some(&json!({ "unknown": 1 }))).is_none());
    }
}
