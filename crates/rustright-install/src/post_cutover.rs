//! `rustright-install post-cutover before|after`: what a cutover must never leave to memory (2026-11-03: the Mac gate pin was rotated 15 minutes late, a
//! cutover ran under live gate runs, and stuck snapshot leases were found one at a time). Port of `tools/install/post-cutover.mjs`, same arguments, same
//! output, same exit statuses.
//!
//! - `before --client <rustright> [--managed-root <dir>] [--allow-owners]` lists what is in flight: the broker's jobs and build owners, and the gates' own
//!   build-ownership records (`<managed root>/build-ownership/<repository key>/owner.json`). A gate takes its record before it syncs its snapshot and removes
//!   it only on a clean release, so a gate syncing, running Class A or between broker jobs has a record and no broker job (audit R07). Exits 3 when any
//!   broker owner or ownership record exists, unless `--allow-owners`: tell those chats first. A record whose gate process is gone is reported as such; it
//!   stays until the next gate proves its children gone, so it is judged by hand. `--managed-root` defaults to the host's.
//! - `after --platform <darwin|win32> --data-root <dir> --control-root <dir> [--apply]` (1) compares `<data root>/pins/broker-<platform>.json` with the install
//!   readback of the broker just installed and, with `--apply`, rotates it (same key, new `brokerDigest`; a pin that names another runtime fails every gate
//!   receipt), and (2) lists every snapshot lease record whose recorded process is gone. Report only: completing one is a decision made with the process list in
//!   hand, never a side effect of an install. Exits 4 when the pin is stale and `--apply` was not given, 5 when stale leases are listed.
//!
//! The Node script called the gate's `enrollBrokerPins` from the installed package, named by `--gate-dir`. The pin record is now written here
//! ([`crate::broker_pins`], byte for byte the gate's record), so `--gate-dir` is still accepted and no longer read.
//!
//! Reads only the install readback, the pin record and the lease directory; writes only the pin record, and only with `--apply`.

use crate::broker_pins::{enroll_broker_pins, EnrollRequest};
use crate::runner::{CommandRunner, SystemRunner};
use crate::tooling::{arg_after, head, js_text, line, Exit};
use rustright_core::{Clock, SystemClock};
use serde_json::Value;
use std::fs;
use std::path::{Path, PathBuf};

const WHO: &str = "post-cutover";
const USAGE: &str =
    "usage: post-cutover before --client <rustright> [--managed-root <dir>] [--allow-owners] | after --platform <darwin|win32> --data-root <dir> --control-root <dir> [--lease-root <dir>] [--gate-dir <dir>] [--apply]";

/// The host's managed root, where the gates keep their build-ownership records.
fn default_managed_root() -> &'static str {
    if cfg!(windows) {
        "D:\\.rightkit-managed"
    } else {
        "/Volumes/D/.rightkit-managed"
    }
}

fn read_json(path: &Path) -> Result<Value, String> {
    let text = fs::read_to_string(path).map_err(|error| format!("cannot read {}: {error}", path.display()))?;
    serde_json::from_str(&text).map_err(|error| format!("{} is not valid JSON: {error}", path.display()))
}

/// A JSON number that is a whole number (`Number.isInteger`).
fn integer(value: &Value) -> Option<i64> {
    value.as_i64().or_else(|| value.as_f64().filter(|number| number.fract() == 0.0 && number.abs() < 9.0e15).map(|number| number as i64))
}

/// Whether the recorded pid names a live process: a positive integer the OS has a process for.
fn live(pid: Option<&Value>, alive: &dyn Fn(i64) -> bool) -> bool {
    pid.and_then(integer).is_some_and(|pid| pid > 0 && alive(pid))
}

fn process_alive(pid: i64) -> bool {
    u64::try_from(pid).is_ok_and(rustright_cli::storage_cli::pid_alive)
}

/// What `rustright list` says is in flight.
#[derive(Debug, Clone, PartialEq)]
pub struct InFlight {
    pub phase: Option<Value>,
    pub jobs: usize,
    pub owners: Vec<Value>,
}

/// Runs `<client> list` and reads the broker's phase, running jobs and build owners.
pub fn in_flight(client: &str, runner: &dyn CommandRunner) -> Result<InFlight, String> {
    let output = runner.run(client, &["list"]).map_err(|error| error.message)?;
    if output.status != 0 {
        return Err(format!("{client} list exited {}: {}", output.status, head(&output.stderr, 200)));
    }
    let listing: Value = serde_json::from_str(&output.stdout).map_err(|error| format!("{client} list printed no JSON: {error}"))?;
    let array = |name: &str| listing.get(name).and_then(Value::as_array).cloned().unwrap_or_default();
    Ok(InFlight { phase: listing.get("broker").and_then(|broker| broker.get("phase")).cloned(), jobs: array("inFlight").len(), owners: array("owners") })
}

/// One gate build-ownership record under the managed root.
#[derive(Debug, Clone, PartialEq)]
pub struct OwnershipRecord {
    pub key: String,
    pub file: PathBuf,
    /// Why the record cannot be read, when it cannot.
    pub unreadable: Option<String>,
    pub pid: Option<Value>,
    pub stage: Option<Value>,
    pub acquired_at: Value,
    pub alive: bool,
}

impl OwnershipRecord {
    fn unreadable(key: &str, file: PathBuf, why: impl ToString) -> Self {
        Self { key: key.to_owned(), file, unreadable: Some(head(&why.to_string(), 120)), pid: None, stage: None, acquired_at: Value::Null, alive: false }
    }
}

/// The gates' build-ownership records under `managed_root`: one per repository whose stage a gate holds (or held without a clean release).
pub fn ownership_records(managed_root: &Path, alive: &dyn Fn(i64) -> bool) -> Vec<OwnershipRecord> {
    let directory = managed_root.join("build-ownership");
    if !directory.exists() {
        return Vec::new();
    }
    // A repository's record is `<key>/owner.json`, so only a folder is a key. The gate also keeps plain files beside them (`last-clean-release.json`); one of
    // those is no record, and reading `<file>/owner.json` fails with "not a directory", which would be reported as a record nobody can read and
    // stop a cutover with nothing running. An entry that cannot be told apart stays a key and is reported below.
    let is_plain_file = |entry: &fs::DirEntry| fs::metadata(entry.path()).is_ok_and(|kind| kind.is_file());
    let mut keys: Vec<String> = match fs::read_dir(&directory) {
        Ok(entries) => entries.filter_map(Result::ok).filter(|entry| !is_plain_file(entry)).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect(),
        Err(error) => return vec![OwnershipRecord::unreadable("*", directory, error)],
    };
    keys.sort();
    let mut records = Vec::new();
    for key in keys {
        let file = directory.join(&key).join("owner.json");
        if let Err(error) = fs::metadata(&file) {
            // No record for this repository; anything else (a directory this account cannot read) is reported, never skipped.
            if error.kind() != std::io::ErrorKind::NotFound {
                records.push(OwnershipRecord::unreadable(&key, file, error));
            }
            continue;
        }
        let record = match read_json(&file) {
            Ok(record) => record,
            Err(error) => {
                records.push(OwnershipRecord::unreadable(&key, file, error));
                continue;
            }
        };
        let Some(object) = record.as_object() else {
            records.push(OwnershipRecord::unreadable(&key, file, "not a JSON object"));
            continue;
        };
        let pid = object.get("pid").cloned();
        let acquired_at = object.get("acquiredAt").filter(|value| !value.is_null()).cloned().unwrap_or(Value::Null);
        let alive = live(pid.as_ref(), alive);
        records.push(OwnershipRecord { key, file, unreadable: None, pid, stage: object.get("stage").cloned(), acquired_at, alive });
    }
    records
}

/// A snapshot lease whose recorded process is gone.
#[derive(Debug, Clone, PartialEq)]
pub struct StaleLease {
    pub record: String,
    pub handle: Option<Value>,
    pub snapshot: Option<Value>,
    pub job: Option<Value>,
    pub pid: Option<Value>,
    pub owner_broker: Value,
}

/// Every snapshot lease record under `<data root>/snapshot-leases` whose recorded process is gone (a lease the broker could not complete).
pub fn stale_leases(data_root: &Path, alive: &dyn Fn(i64) -> bool) -> Result<Vec<StaleLease>, String> {
    let directory = data_root.join("snapshot-leases");
    let mut stale = Vec::new();
    if !directory.exists() {
        return Ok(stale);
    }
    let entries = fs::read_dir(&directory).map_err(|error| format!("cannot read {}: {error}", directory.display()))?;
    let mut names: Vec<String> = entries.filter_map(Result::ok).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
    names.sort();
    for name in names {
        if name == "claims" || name == "completed" {
            continue;
        }
        let record = directory.join(&name);
        // A record another job completes while this runs, or one with no lease yet: not a finding.
        let Ok(lease) = read_json(&record.join("lease.json")) else { continue };
        // Admitted, no process recorded yet: a live admission, not a stale lease.
        let Ok(process) = read_json(&record.join("process.json")) else { continue };
        if live(process.get("pid"), alive) {
            continue;
        }
        let owner_broker = process.get("ownerBroker").and_then(|broker| broker.get("pid")).filter(|value| !value.is_null()).cloned().unwrap_or(Value::Null);
        stale.push(StaleLease {
            record: name,
            handle: lease.get("handle").cloned(),
            snapshot: lease.get("path").cloned(),
            job: lease.get("job").cloned(),
            pid: process.get("pid").cloned(),
            owner_broker,
        });
    }
    Ok(stale)
}

/// The pin record and whether it names the installed broker.
#[derive(Debug, Clone, PartialEq)]
pub struct PinState {
    pub file: PathBuf,
    pub pin: Option<Value>,
    pub current: bool,
}

/// `<data root>/pins/broker-<platform>.json` against the install readback: current when it names the readback's `brokerDigest` and `keyId`.
pub fn pin_state(data_root: &Path, platform: &str, readback: &Value) -> Result<PinState, String> {
    let file = data_root.join("pins").join(format!("broker-{platform}.json"));
    let pin = if file.exists() { Some(read_json(&file)?) } else { None };
    let current = pin.as_ref().is_some_and(|pin| !pin.is_null() && pin.get("brokerDigest") == readback.get("brokerDigest") && pin.get("keyId") == readback.get("keyId"));
    Ok(PinState { file, pin, current })
}

fn before(args: &[String], runner: &dyn CommandRunner, alive: &dyn Fn(i64) -> bool, out: &mut String) -> Result<u8, String> {
    let client = arg_after(args, "--client").ok_or("--client <rustright> is required")?;
    let state = in_flight(client, runner)?;
    line(out, format!("broker {}: {} job(s) in flight, {} build owner(s)", js_text(state.phase.as_ref()), state.jobs, state.owners.len()));
    for owner in &state.owners {
        line(out, format!("  owner {}: {} running, {} queued", js_text(owner.get("checkout")), js_text(owner.get("running")), js_text(owner.get("queued"))));
    }
    let managed_root = arg_after(args, "--managed-root").unwrap_or(default_managed_root());
    let records = ownership_records(Path::new(managed_root), alive);
    line(out, format!("gate build-ownership records under {managed_root}: {}", records.len()));
    for record in &records {
        match &record.unreadable {
            Some(why) => line(out, format!("  {}: unreadable ({why})", record.key)),
            None => {
                let running = if record.alive { "running" } else { "gone (not released cleanly; judge by hand)" };
                line(out, format!("  {}: {} pid {} {running} since {}", record.key, js_text(record.stage.as_ref()), js_text(record.pid.as_ref()), js_text(Some(&record.acquired_at))));
            }
        }
    }
    if (!state.owners.is_empty() || !records.is_empty()) && !args.iter().any(|arg| arg == "--allow-owners") {
        line(out, "A cutover now drains the running jobs and holds new requests, and a gate between broker jobs would meet a restarting broker; tell these chats first, then pass --allow-owners.");
        return Ok(3);
    }
    Ok(0)
}

fn after(args: &[String], alive: &dyn Fn(i64) -> bool, now_ms: u64, out: &mut String) -> Result<u8, String> {
    let (Some(platform), Some(data_root), Some(control_root)) = (arg_after(args, "--platform"), arg_after(args, "--data-root"), arg_after(args, "--control-root")) else {
        return Err("--platform, --data-root and --control-root are required".to_owned());
    };
    let apply = args.iter().any(|arg| arg == "--apply");
    let data_root = Path::new(data_root);
    let readback = read_json(&Path::new(control_root).join("install-readback.json"))?;
    let installed = readback.get("brokerDigest").and_then(Value::as_str);
    let state = pin_state(data_root, platform, &readback)?;
    let verdict = if state.current {
        "already names the installed broker".to_owned()
    } else {
        let named = state.pin.as_ref().and_then(|pin| pin.get("brokerDigest")).and_then(Value::as_str).map_or_else(|| "nothing".to_owned(), |digest| head(digest, 12));
        let installed = installed.ok_or("the install readback names no brokerDigest")?;
        format!("names {named}, installed is {}", head(installed, 12))
    };
    line(out, format!("pin {}: {verdict}", state.file.display()));
    if !state.current {
        if !apply {
            line(out, "  dry run: pass --apply to rotate it");
        } else {
            let text = |name: &str| readback.get(name).and_then(Value::as_str);
            let enrolled = enroll_broker_pins(&EnrollRequest {
                data_root,
                platform,
                host: text("host"),
                key_id: text("keyId"),
                public_key: text("publicKey"),
                broker_digest: text("brokerDigest"),
                rotate: true,
                now_ms,
            })?;
            line(out, format!("  rotated: {}", enrolled.file.display()));
        }
    }
    // The pins are the gate's, under `--data-root` (the gate root once the managed roots are split); the snapshot leases are the broker's,
    // under `--lease-root` when the broker's data has moved to its own root, and under the data root before that.
    let lease_root = arg_after(args, "--lease-root").map(Path::new).unwrap_or(data_root);
    let stale = stale_leases(lease_root, alive)?;
    line(out, format!("stale snapshot leases (recorded process gone): {}", stale.len()));
    for lease in &stale {
        let snapshot = match lease.snapshot.as_ref().and_then(Value::as_str) {
            Some(path) => Path::new(path).file_name().map_or_else(String::new, |name| name.to_string_lossy().into_owned()),
            None => js_text(lease.snapshot.as_ref()),
        };
        line(out, format!("  {} {} snapshot {snapshot} pid {} (broker {})", head(&lease.record, 12), js_text(lease.handle.as_ref()), js_text(lease.pid.as_ref()), js_text(Some(&lease.owner_broker))));
    }
    Ok(if !state.current && !apply {
        4
    } else if !stale.is_empty() {
        5
    } else {
        0
    })
}

/// [`run`] with the child-process runner, the liveness test and the clock supplied.
pub fn run_with(args: &[String], runner: &dyn CommandRunner, alive: &dyn Fn(i64) -> bool, now_ms: u64) -> Exit {
    let mut out = String::new();
    let result = match args.first().map(String::as_str) {
        Some("before") => before(args, runner, alive, &mut out),
        Some("after") => after(args, alive, now_ms, &mut out),
        _ => {
            line(&mut out, USAGE);
            Ok(2)
        }
    };
    match result {
        Ok(code) => Exit::with_code(code, out),
        Err(message) => Exit::failed(WHO, &message, out),
    }
}

/// The `post-cutover` subcommand: `args` are what follows it on the command line.
pub fn run(args: &[String]) -> Exit {
    run_with(args, &SystemRunner, &process_alive, SystemClock.now_ms())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::fsutil::sha256_hex;
    use crate::runner::{CommandOutput, ScriptedRunner};
    use serde_json::json;

    const DEAD: i64 = 4_000_001;
    const LIVE: i64 = 4_000_002;

    fn alive(pid: i64) -> bool {
        pid == LIVE
    }

    fn args(list: &[&str]) -> Vec<String> {
        list.iter().map(|arg| (*arg).to_owned()).collect()
    }

    fn client_listing(listing: &Value) -> ScriptedRunner {
        let text = listing.to_string();
        ScriptedRunner::new(move |_, _| Ok(CommandOutput::stdout(text.clone())))
    }

    fn write(path: &Path, value: &Value) {
        fs::create_dir_all(path.parent().expect("parent")).expect("mkdir");
        fs::write(path, value.to_string()).expect("write");
    }

    fn idle_broker() -> ScriptedRunner {
        client_listing(&json!({"broker": {"phase": "READY"}, "inFlight": [], "owners": []}))
    }

    #[test]
    fn before_with_nothing_in_flight_lists_it_and_exits_clean() {
        let managed = tempfile::tempdir().expect("tempdir");
        let runner = idle_broker();
        let exit = run_with(&args(&["before", "--client", "rustright", "--managed-root", managed.path().to_str().expect("utf-8")]), &runner, &alive, 0);
        assert_eq!(exit.code, 0, "{exit:?}");
        let expected = format!("broker READY: 0 job(s) in flight, 0 build owner(s)\ngate build-ownership records under {}: 0\n", managed.path().display());
        assert_eq!(exit.stdout, expected);
        assert_eq!(runner.calls(), vec![vec!["rustright".to_owned(), "list".to_owned()]]);
    }

    #[test]
    fn before_exits_3_while_a_broker_owner_or_a_gate_record_exists_and_0_with_allow_owners() {
        let managed = tempfile::tempdir().expect("tempdir");
        write(&managed.path().join("build-ownership").join("repo-a").join("owner.json"), &json!({"pid": LIVE, "stage": "sync", "acquiredAt": "2026-11-04T10:00:00.000Z"}));
        write(&managed.path().join("build-ownership").join("repo-b").join("owner.json"), &json!({"pid": DEAD, "stage": "classA"}));
        let listing = json!({"broker": {"phase": "READY"}, "inFlight": [{"id": "j1"}], "owners": [{"checkout": "/work/x", "running": 1, "queued": 2}]});
        let root = managed.path().to_str().expect("utf-8");
        let held = run_with(&args(&["before", "--client", "rustright", "--managed-root", root]), &client_listing(&listing), &alive, 0);
        assert_eq!(held.code, 3, "{held:?}");
        let root_text = managed.path().display();
        let expected = format!(
            "broker READY: 1 job(s) in flight, 1 build owner(s)\n  owner /work/x: 1 running, 2 queued\ngate build-ownership records under {root_text}: 2\n  repo-a: sync pid {LIVE} running since 2026-11-04T10:00:00.000Z\n  repo-b: classA pid {DEAD} gone (not released cleanly; judge by hand) since null\nA cutover now drains the running jobs and holds new requests, and a gate between broker jobs would meet a restarting broker; tell these chats first, then pass --allow-owners.\n"
        );
        assert_eq!(held.stdout, expected);
        let allowed = run_with(&args(&["before", "--client", "rustright", "--managed-root", root, "--allow-owners"]), &client_listing(&listing), &alive, 0);
        assert_eq!(allowed.code, 0);
        assert!(!allowed.stdout.contains("A cutover now drains"), "{}", allowed.stdout);
    }

    #[test]
    fn before_reports_what_it_cannot_read_and_what_is_not_a_record() {
        let managed = tempfile::tempdir().expect("tempdir");
        let owners = managed.path().join("build-ownership");
        fs::create_dir_all(owners.join("empty")).expect("mkdir");
        fs::create_dir_all(owners.join("torn")).expect("mkdir");
        fs::write(owners.join("torn").join("owner.json"), "{ torn").expect("write");
        write(&owners.join("scalar").join("owner.json"), &json!(7));
        // A plain file the gate keeps beside the repository folders is no record (it was reported as an unreadable one, 17 November on the Mac).
        fs::write(owners.join("last-clean-release.json"), "{}").expect("write");
        let records = ownership_records(managed.path(), &alive);
        let keys: Vec<&str> = records.iter().map(|record| record.key.as_str()).collect();
        assert_eq!(keys, vec!["scalar", "torn"], "a repository with no record, and a plain file, are not listed: {records:?}");
        assert!(records.iter().all(|record| record.unreadable.is_some()));
        assert_eq!(records[0].unreadable.as_deref(), Some("not a JSON object"));
        assert!(records[1].unreadable.as_deref().is_some_and(|why| why.len() <= 120), "{records:?}");
    }

    #[test]
    fn before_needs_a_client_and_a_client_that_fails_is_an_error() {
        let missing = run_with(&args(&["before"]), &idle_broker(), &alive, 0);
        assert_eq!((missing.code, missing.stderr.as_str()), (1, "post-cutover: --client <rustright> is required\n"));
        let failing = ScriptedRunner::new(|_, _| Ok(CommandOutput::failed(7, "broker is down")));
        let failed = run_with(&args(&["before", "--client", "rustright"]), &failing, &alive, 0);
        assert_eq!((failed.code, failed.stderr.as_str()), (1, "post-cutover: rustright list exited 7: broker is down\n"));
    }

    fn readback(control_root: &Path, digest: &str) -> (String, String) {
        let public = format!("04{}", "ab".repeat(64));
        let key_id = sha256_hex(&hex::decode(&public).expect("hex"));
        write(&control_root.join("install-readback.json"), &json!({"host": "studio", "keyId": key_id, "publicKey": public, "brokerDigest": digest}));
        (key_id, public)
    }

    fn after_args<'a>(data: &'a Path, control: &'a Path, extra: &[&'a str]) -> Vec<String> {
        let mut list = vec!["after", "--platform", "darwin", "--data-root", data.to_str().expect("utf-8"), "--control-root", control.to_str().expect("utf-8")];
        list.extend_from_slice(extra);
        args(&list)
    }

    #[test]
    fn after_without_apply_reports_a_stale_pin_and_exits_4_then_apply_rotates_it() {
        let data = tempfile::tempdir().expect("tempdir");
        let control = tempfile::tempdir().expect("tempdir");
        let installed = "e".repeat(64);
        let (key_id, public) = readback(control.path(), &installed);
        let pin = data.path().join("pins").join("broker-darwin.json");
        write(&pin, &json!({"schema": "rightkit.broker-pins/1", "platform": "darwin", "host": "studio", "keyId": key_id, "publicKey": public, "brokerDigest": "f".repeat(64)}));
        let runner = ScriptedRunner::succeeding();
        let dry = run_with(&after_args(data.path(), control.path(), &[]), &runner, &alive, 1_762_000_000_123);
        assert_eq!(dry.code, 4, "{dry:?}");
        let expected = format!("pin {}: names ffffffffffff, installed is eeeeeeeeeeee\n  dry run: pass --apply to rotate it\nstale snapshot leases (recorded process gone): 0\n", pin.display());
        assert_eq!(dry.stdout, expected);
        let applied = run_with(&after_args(data.path(), control.path(), &["--apply", "--gate-dir", "ignored"]), &runner, &alive, 1_762_000_000_123);
        assert_eq!(applied.code, 0, "{applied:?}");
        assert!(applied.stdout.contains(&format!("  rotated: {}\n", pin.display())), "{}", applied.stdout);
        let written = fs::read_to_string(&pin).expect("read pin");
        assert!(written.contains(&format!("\"brokerDigest\": \"{installed}\"")) && written.contains("\"rotatedFrom\""), "{written}");
        let again = run_with(&after_args(data.path(), control.path(), &[]), &runner, &alive, 0);
        assert_eq!(again.code, 0, "{again:?}");
        assert!(again.stdout.contains("already names the installed broker"), "{}", again.stdout);
    }

    #[test]
    fn after_names_a_missing_pin_and_enrolls_it_on_apply() {
        let data = tempfile::tempdir().expect("tempdir");
        let control = tempfile::tempdir().expect("tempdir");
        readback(control.path(), &"9".repeat(64));
        let runner = ScriptedRunner::succeeding();
        let dry = run_with(&after_args(data.path(), control.path(), &[]), &runner, &alive, 0);
        assert!(dry.stdout.contains("names nothing, installed is 999999999999"), "{}", dry.stdout);
        let applied = run_with(&after_args(data.path(), control.path(), &["--apply"]), &runner, &alive, 0);
        assert_eq!(applied.code, 0, "{applied:?}");
        assert!(data.path().join("pins").join("broker-darwin.json").exists());
    }

    #[test]
    fn after_with_a_readback_the_gate_would_refuse_fails_and_writes_nothing() {
        let data = tempfile::tempdir().expect("tempdir");
        let control = tempfile::tempdir().expect("tempdir");
        write(&control.path().join("install-readback.json"), &json!({"host": "studio", "keyId": null, "publicKey": null, "brokerDigest": "8".repeat(64)}));
        let exit = run_with(&after_args(data.path(), control.path(), &["--apply"]), &ScriptedRunner::succeeding(), &alive, 0);
        assert_eq!(exit.code, 1, "{exit:?}");
        assert_eq!(exit.stderr, "post-cutover: the enrollment: publicKey is not an uncompressed SEC1 P-256 point in lowercase hex\n");
        assert!(!data.path().join("pins").join("broker-darwin.json").exists());
    }

    #[test]
    fn stale_leases_are_the_records_whose_process_is_gone_and_are_never_completed() {
        let data = tempfile::tempdir().expect("tempdir");
        let control = tempfile::tempdir().expect("tempdir");
        let installed = "7".repeat(64);
        let (key_id, public) = readback(control.path(), &installed);
        write(
            &data.path().join("pins").join("broker-darwin.json"),
            &json!({"schema": "rightkit.broker-pins/1", "platform": "darwin", "host": "studio", "keyId": key_id, "publicKey": public, "brokerDigest": installed}),
        );
        let leases = data.path().join("snapshot-leases");
        write(&leases.join("0123456789abcdef").join("lease.json"), &json!({"handle": "h-1", "path": "/snap/store/abc123", "job": "j-1"}));
        write(&leases.join("0123456789abcdef").join("process.json"), &json!({"pid": DEAD, "ownerBroker": {"pid": 77}}));
        write(&leases.join("live-one").join("lease.json"), &json!({"handle": "h-2", "path": "/snap/store/def"}));
        write(&leases.join("live-one").join("process.json"), &json!({"pid": LIVE}));
        write(&leases.join("admitting").join("lease.json"), &json!({"handle": "h-3", "path": "/snap/store/ghi"}));
        fs::create_dir_all(leases.join("claims")).expect("mkdir");
        fs::create_dir_all(leases.join("completed").join("old")).expect("mkdir");
        let exit = run_with(&after_args(data.path(), control.path(), &[]), &ScriptedRunner::succeeding(), &alive, 0);
        assert_eq!(exit.code, 5, "{exit:?}");
        assert!(exit.stdout.ends_with("stale snapshot leases (recorded process gone): 1\n  0123456789ab h-1 snapshot abc123 pid 4000001 (broker 77)\n"), "{}", exit.stdout);
        assert!(leases.join("0123456789abcdef").join("lease.json").exists(), "a stale lease is reported, never completed");
    }

    #[test]
    fn no_sub_command_or_an_unknown_one_prints_the_usage_and_exits_2() {
        for list in [vec![], vec!["rotate"]] {
            let exit = run_with(&args(&list), &ScriptedRunner::succeeding(), &alive, 0);
            assert_eq!(exit.code, 2);
            assert!(exit.stdout.starts_with("usage: post-cutover before --client"), "{}", exit.stdout);
        }
    }

    #[test]
    fn a_pid_is_alive_only_when_it_is_a_positive_integer_the_os_knows() {
        let seen = |pid: Option<&Value>| live(pid, &|pid| pid == LIVE);
        assert!(seen(Some(&json!(LIVE))));
        assert!(!seen(Some(&json!(DEAD))));
        assert!(!seen(Some(&json!(0))) && !seen(Some(&json!(-5))) && !seen(Some(&json!("12"))) && !seen(Some(&json!(1.5))) && !seen(None));
        assert!(process_alive(i64::from(std::process::id())), "this process is alive");
        assert!(!process_alive(0));
    }
}
