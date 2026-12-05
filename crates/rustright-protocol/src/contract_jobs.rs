//! The broker jobs a contract-test receipt lists, checked as this host's own signed jobs of that run (BROKER-CONTRACT GB-103).
//!
//! RightKit's contract-test receipt is a file its author writes: every field in it can be written by hand. The jobs the test sent through the broker are
//! not: each has a receipt the broker signed, and the signed request carries a nonce. The test names that nonce itself (GB-101), derived from its run
//! id, the gate under test and the call, so a verifier that recomputes it knows the signed job was made for that run and that gate, not taken from
//! another. This module is that check, shared by every verifier written in Rust. It reads no file: the caller hands it a reader for the bundle.
//!
//! What it proves: jobs of this run, for this gate, went through the broker whose key and digest the caller trusts, and the launches the gate's own
//! sealed list names really compiled, ended as expected, on the commit they should have. What it does not: the test's own verdict arithmetic, and
//! anything against a process that can read the host key (`docs/contracts/attested-runs.md` section 5).

use crate::attestation::{sha256_hex, verify_receipt, Expected, TrustPins};
use serde_json::Value;

/// The folder beside a contract-test receipt that holds the listed jobs' receipts, one `<request id>.json` each.
pub const JOB_RECEIPTS_FOLDER: &str = "job-receipts";

/// The nonce a contract-test run gives one broker call: lowercase hex of the SHA-256 of the UTF-8 bytes of `run_id`, `sealed`, `step` and `call`
/// joined by line feeds.
pub fn job_nonce(run_id: &str, sealed: &str, step: &str, call: &str) -> String {
    sha256_hex(format!("{run_id}\n{sealed}\n{step}\n{call}").as_bytes())
}

/// Which commit the jobs of a signed launch must name.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LaunchCommit {
    /// The fixture commit the receipt names.
    Fixture,
    /// One same commit for every job of the launch, and not the fixture commit: a commit the test made for that launch.
    Any,
}

/// A launch of the gate inside the contract test that cannot be a cache hit, as the gate's own sealed list names it (`signedLaunches`): its exact
/// label, the command words at least one of its jobs must be, the exit code every one of its jobs must have, and the commit rule. The exit code also
/// fixes the status every job must have ended with ([`SignedLaunch::status`]).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SignedLaunch {
    pub label: String,
    pub commands: Vec<String>,
    pub exit_code: i64,
    pub commit: LaunchCommit,
}

/// The status the broker signs for a job that ran to its own end and passed every check after it (`JobState::wire` in the broker).
pub const STATUS_SUCCEEDED: &str = "SUCCEEDED";
/// The status the broker signs for a job that ended on its own with a failure, or whose result a check after it did not let stand.
pub const STATUS_FAILED: &str = "FAILED";

impl SignedLaunch {
    /// The status every job of the launch must have ended with: `SUCCEEDED` for exit code 0, `FAILED` for any other. An exit code does not say it
    /// alone: the broker signs exit code 0 with `FAILED` when a check after the process did not let the result stand, and a cancelled or timed-out
    /// job (`CANCELLED`, `TIMED_OUT`) is never what a launch expects.
    pub fn status(&self) -> &'static str {
        if self.exit_code == 0 {
            STATUS_SUCCEEDED
        } else {
            STATUS_FAILED
        }
    }
}

/// What the check found: how many listed jobs verified, and the labels of the required launches they showed, in the list's order.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct JobsVerified {
    pub jobs: usize,
    pub launches: Vec<String>,
}

fn lower_hex(text: &str, length: usize) -> bool {
    text.len() == length && text.bytes().all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

/// A launch label: a letter or digit, then up to 63 of letters, digits, `:`, `.`, `_`, `-`. It cannot hold a line feed, so the nonce's parts cannot run together.
fn is_label(text: &str) -> bool {
    let allowed = |byte: u8| byte.is_ascii_alphanumeric() || matches!(byte, b':' | b'.' | b'_' | b'-');
    (1..=64).contains(&text.len()) && text.as_bytes()[0].is_ascii_alphanumeric() && text.bytes().all(allowed)
}

/// A request id that can name a file: 1 to 128 of letters, digits, `.`, `_`, `-`, and not a path of dots.
fn is_request_id(text: &str) -> bool {
    (1..=128).contains(&text.len()) && text.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'_' | b'-')) && text.bytes().any(|byte| byte != b'.')
}

/// The sealed list of signed launches (`contract-nn.json` `signedLaunches`): an array of `{label, commands, exitCode, commit}` with distinct
/// well-formed labels, at least one command word each, an integer exit code, and `commit` `"fixture"` or `"any"`. `None` when it is anything else.
pub fn parse_signed_launches(list: &Value) -> Option<Vec<SignedLaunch>> {
    let mut launches: Vec<SignedLaunch> = Vec::new();
    for entry in list.as_array()? {
        let label = entry["label"].as_str().filter(|label| is_label(label))?;
        let words = entry["commands"].as_array().filter(|words| !words.is_empty())?;
        let commands = words.iter().map(|word| word.as_str().filter(|word| !word.is_empty()).map(str::to_owned)).collect::<Option<Vec<String>>>()?;
        let commit = match entry["commit"].as_str()? {
            "fixture" => LaunchCommit::Fixture,
            "any" => LaunchCommit::Any,
            _ => return None,
        };
        if launches.iter().any(|known| known.label == label) {
            return None;
        }
        launches.push(SignedLaunch { label: label.to_owned(), commands, exit_code: entry["exitCode"].as_i64()?, commit });
    }
    Some(launches)
}

/// A verified job: its launch label and request id, and what the broker signed about it.
struct Job {
    step: String,
    request_id: String,
    command: Option<String>,
    status: Option<String>,
    exit_code: Option<i64>,
    commit: Option<String>,
}

/// One listed job against its bundle file: the file is the listed one, and the broker's signature binds it to this run, gate, step and call. Returns
/// the signed payload.
fn check_job(job: &Value, request_id: &str, run_id: &str, sealed: &str, pins: &TrustPins, read: &dyn Fn(&str) -> Result<Vec<u8>, String>) -> Result<Value, String> {
    let bytes = read(request_id)?;
    if job["receiptSha256"].as_str() != Some(sha256_hex(&bytes).as_str()) {
        return Err("the job receipt in the bundle is not the one listed (sha256 differs)".to_owned());
    }
    let signed: Value = serde_json::from_slice(&bytes).map_err(|error| format!("the job receipt is not JSON ({error})"))?;
    let nonce = job_nonce(run_id, sealed, job["step"].as_str().unwrap_or(""), job["call"].as_str().unwrap_or(""));
    if job["nonce"].as_str().is_some_and(|listed| listed != nonce) {
        return Err("the listed nonce is not the one this run, gate, step and call give".to_owned());
    }
    let request_digest = signed.pointer("/provenance/payload/requestDigest").and_then(Value::as_str).unwrap_or("").to_owned();
    verify_receipt(&signed, pins, &Expected { nonce, request_digest, job_id: request_id.to_owned() }).map_err(|error| format!("{}: {}", error.code, error.message))
}

/// Why the verified `jobs` of one sealed launch do not show it; empty when they do.
fn launch_problems(launch: &SignedLaunch, jobs: &[&Job], fixture_commit: Option<&str>) -> Vec<String> {
    let label = &launch.label;
    if jobs.is_empty() {
        return vec![format!("no verified broker job for launch {label}, which the gate's own list says must have run")];
    }
    let mut problems = Vec::new();
    if !jobs.iter().any(|job| job.command.as_ref().is_some_and(|command| launch.commands.contains(command))) {
        problems.push(format!("launch {label}: none of its {} verified job(s) is one of {}", jobs.len(), launch.commands.join(", ")));
    }
    for job in jobs.iter().filter(|job| job.exit_code != Some(launch.exit_code)) {
        let ended = job.exit_code.map_or_else(|| "no exit code".to_owned(), |code| format!("exit code {code}"));
        problems.push(format!("launch {label}: job {} ended with {ended}, expected {}", job.request_id, launch.exit_code));
    }
    for job in jobs.iter().filter(|job| job.status.as_deref() != Some(launch.status())) {
        let ended = job.status.as_deref().unwrap_or("no status");
        problems.push(format!("launch {label}: job {} ended as {ended}, expected {}", job.request_id, launch.status()));
    }
    let first = jobs[0].commit.as_deref().filter(|commit| lower_hex(commit, 40));
    let one_commit = first.filter(|commit| jobs.iter().all(|job| job.commit.as_deref() == Some(*commit)));
    match (launch.commit, one_commit) {
        (_, None) => problems.push(format!("launch {label}: its jobs do not all name one signed commit")),
        (LaunchCommit::Fixture, Some(commit)) if fixture_commit != Some(commit) => problems.push(format!("launch {label}: it ran on {commit}, not on the fixture commit the receipt names")),
        (LaunchCommit::Any, Some(commit)) if fixture_commit == Some(commit) => problems.push(format!("launch {label}: it ran on the fixture commit {commit}, not on a commit made for it")),
        _ => {}
    }
    problems
}

/// Checks the jobs a contract-test `receipt` lists against `pins` (this host's key, host name and broker digest) for the gate `sealed`.
///
/// Every listed job that has a request id must verify: the bundle file's SHA-256 is the listed one; the broker's signature verifies against the pinned
/// key, host and broker digest; the signed job id is the listed request id; and the signed nonce is [`job_nonce`] of the receipt's run id, `sealed`,
/// and the entry's step and call. An entry without a request id (a job the broker refused before it existed) proves nothing and is passed over. A
/// receipt that lists no verified job at all is refused.
///
/// Each launch in `launches` (the gate's own sealed list) must then be shown by the verified jobs whose step is exactly its label: at least one of
/// them is one of its command words, every one of them ended with its exit code and the status that goes with it, and they all name one signed gate commit, which is the receipt's
/// fixture commit or is not, as the launch says; a receipt that names no fixture commit is refused when any launch is required. `read` returns the
/// bytes of the bundle file for a request id.
///
/// The request digest is taken from the signed payload and not checked on its own: the gate does not record it.
pub fn verify_contract_jobs(receipt: &Value, sealed: &str, launches: &[SignedLaunch], pins: &TrustPins, read: &dyn Fn(&str) -> Result<Vec<u8>, String>) -> Result<JobsVerified, Vec<String>> {
    let run_id = match receipt["runId"].as_str().filter(|run| lower_hex(run, 64)) {
        Some(run) => run,
        None => return Err(vec!["it names no run id (64 lowercase hex), so its broker jobs cannot be tied to it".to_owned()]),
    };
    if receipt["jobReceipts"].as_str() != Some(JOB_RECEIPTS_FOLDER) {
        return Err(vec![format!("it does not keep its job receipts in `{JOB_RECEIPTS_FOLDER}` (jobReceipts is {})", receipt["jobReceipts"])]);
    }
    let Some(listed) = receipt["jobs"].as_array() else {
        return Err(vec!["it lists no broker jobs".to_owned()]);
    };
    let mut problems = Vec::new();
    let mut verified: Vec<Job> = Vec::new();
    for (at, job) in listed.iter().enumerate() {
        let Some(request_id) = job["requestId"].as_str() else { continue };
        let (step, call) = (job["step"].as_str().unwrap_or(""), job["call"].as_str().unwrap_or(""));
        if !is_request_id(request_id) || !is_label(step) || !lower_hex(call, 32) {
            problems.push(format!("job {at}: its request id, step or call is not well formed"));
            continue;
        }
        match check_job(job, request_id, run_id, sealed, pins, read) {
            Ok(payload) => verified.push(Job {
                step: step.to_owned(),
                request_id: request_id.to_owned(),
                command: payload.pointer("/br19Evidence/stage/name").and_then(Value::as_str).map(str::to_owned),
                status: payload.pointer("/result/status").and_then(Value::as_str).map(str::to_owned),
                exit_code: payload.pointer("/result/exitCode").and_then(Value::as_i64),
                commit: payload.pointer("/gate/commit").and_then(Value::as_str).map(str::to_owned),
            }),
            Err(why) => problems.push(format!("job {request_id} ({step}): {why}")),
        }
    }
    if verified.is_empty() && problems.is_empty() {
        problems.push("it lists no broker job with a receipt, so nothing in it is signed".to_owned());
    }
    let fixture_commit = receipt["fixtureCommit"].as_str().filter(|commit| lower_hex(commit, 40));
    if !launches.is_empty() && fixture_commit.is_none() {
        problems.push("it names no fixture commit (40 lowercase hex), so a launch cannot be told from the fixture".to_owned());
    }
    for launch in launches {
        let jobs: Vec<&Job> = verified.iter().filter(|job| job.step == launch.label).collect();
        problems.extend(launch_problems(launch, &jobs, fixture_commit));
    }
    if problems.is_empty() {
        Ok(JobsVerified { jobs: verified.len(), launches: launches.iter().map(|launch| launch.label.clone()).collect() })
    } else {
        Err(problems)
    }
}
