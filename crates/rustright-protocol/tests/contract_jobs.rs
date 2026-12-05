//! A contract-test receipt's listed broker jobs are checked as this host's signed jobs of that run, and the launches the gate's own sealed list names
//! are shown by them (GB-103).

use p256::ecdsa::{signature::Signer, Signature, SigningKey};
use rustright_protocol::attestation::{sha256_hex, signed_bytes, TrustPins, PROVENANCE_SCHEMA};
use rustright_protocol::contract_jobs::{job_nonce, parse_signed_launches, verify_contract_jobs, JobsVerified, LaunchCommit, SignedLaunch, JOB_RECEIPTS_FOLDER};
use serde_json::{json, Value};
use std::collections::BTreeMap;

const RUN: &str = "1111111111111111111111111111111111111111111111111111111111111111";
const SEALED: &str = "2222222222222222222222222222222222222222222222222222222222222222";
/// The fixture commit the receipt names, and the commits the test made for its two launches.
const FIXTURE: &str = "ffffffffffffffffffffffffffffffffffffffff";
const CRATE_EDIT: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const MANIFEST_EDIT: &str = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";

fn key(seed: u8) -> SigningKey {
    SigningKey::from_bytes((&[seed; 32]).into()).unwrap()
}

fn pins(key: &SigningKey) -> TrustPins {
    let public = key.verifying_key().to_sec1_point(false);
    TrustPins { public_key: hex::encode(public.as_bytes()), key_id: sha256_hex(public.as_bytes()), host: "contract-host".into(), broker_digest: "a".repeat(64) }
}

/// One broker call of the run: its launch label, call, request id, and what the broker signs about it.
#[derive(Clone)]
struct Call {
    step: &'static str,
    call: String,
    id: &'static str,
    command: &'static str,
    exit: i64,
    status: &'static str,
    commit: &'static str,
}

fn call(step: &'static str, digit: &str, id: &'static str, command: &'static str, exit: i64, commit: &'static str) -> Call {
    Call { step, call: digit.repeat(32), id, command, exit, status: if exit == 0 { "SUCCEEDED" } else { "FAILED" }, commit }
}

/// A broker-signed job receipt for `made`, whose signed request nonce is the one this run, `SEALED`, its step and its call give.
fn signed_job(key: &SigningKey, made: &Call) -> Vec<u8> {
    let pins = pins(key);
    let mut receipt = json!({
        "id": made.id,
        "gate": {"commit": made.commit, "tree": "e".repeat(40), "snapshot": "/managed/snapshots/repo", "classA": "/managed/verdict.json", "snapshotUnchanged": true},
        "testExecutables": null, "testExecutablesReason": "not a test build", "outputDir": "/managed/target", "timingsMs": {"cargo": 12},
        "diagnosticsPath": null, "terminalAt": "2026-11-17T00:00:00Z",
        "status": made.status, "exit": made.exit, "exitCode": made.exit, "signal": null, "reap": {"reaped": true}, "postChecks": null,
        "stage": {"name": made.command}
    });
    let mut payload = json!({
        "keyId": pins.key_id, "host": pins.host, "broker": {"brokerDigest": pins.broker_digest},
        "jobId": made.id, "nonce": job_nonce(RUN, SEALED, made.step, &made.call), "requestDigest": "c".repeat(64), "result": {},
        "br19Evidence": {"stage": receipt["stage"].clone()}
    });
    for name in ["gate", "testExecutables", "testExecutablesReason", "outputDir", "timingsMs", "diagnosticsPath", "terminalAt"] {
        payload[name] = receipt[name].clone();
    }
    for name in ["status", "exit", "exitCode", "signal", "reap", "postChecks"] {
        payload["result"][name] = receipt[name].clone();
    }
    let signature: Signature = key.sign(&signed_bytes(&payload));
    receipt["provenance"] = json!({"schema": PROVENANCE_SCHEMA, "payload": payload, "signature": {"alg": "ES256", "keyId": pins.key_id, "value": hex::encode(signature.to_bytes())}});
    serde_json::to_vec(&receipt).unwrap()
}

/// A contract-test receipt that lists `calls`, with its bundle.
struct Run {
    receipt: Value,
    bundle: BTreeMap<String, Vec<u8>>,
}

fn run_of(key: &SigningKey, calls: &[Call]) -> Run {
    let mut bundle = BTreeMap::new();
    let mut jobs = Vec::new();
    for made in calls {
        let bytes = signed_job(key, made);
        let nonce = job_nonce(RUN, SEALED, made.step, &made.call);
        jobs.push(json!({"step": made.step, "call": made.call, "nonce": nonce, "requestId": made.id, "receiptSha256": sha256_hex(&bytes), "argv": [made.command], "status": "SUCCEEDED"}));
        bundle.insert(made.id.to_owned(), bytes);
    }
    Run { receipt: json!({"runId": RUN, "fixtureCommit": FIXTURE, "jobReceipts": JOB_RECEIPTS_FOLDER, "jobs": jobs}), bundle }
}

/// The calls of a good run: two jobs of the crate-edit launch on the commit made for it, one of the manifest-edit launch on its own, and one job of a
/// step the sealed list does not name, which failed on the fixture commit.
fn good_calls() -> Vec<Call> {
    vec![
        call("S12:crate", "0", "job-one", "clippy", 0, CRATE_EDIT),
        call("S12:crate", "1", "job-two", "test", 0, CRATE_EDIT),
        call("S12:manifest", "2", "job-three", "check", 0, MANIFEST_EDIT),
        call("S05:probe", "3", "job-four", "check", 101, FIXTURE),
    ]
}

fn run(key: &SigningKey) -> Run {
    run_of(key, &good_calls())
}

fn launch(label: &str, commands: &[&str], exit_code: i64, commit: LaunchCommit) -> SignedLaunch {
    SignedLaunch { label: label.to_owned(), commands: commands.iter().map(|word| (*word).to_owned()).collect(), exit_code, commit }
}

/// The sealed list as RightKit ships it: both launches of S12, any compile command, exit 0, a commit made for the launch.
fn sealed_list() -> Vec<SignedLaunch> {
    let commands = ["clippy", "test", "build", "check", "doc"];
    vec![launch("S12:crate", &commands, 0, LaunchCommit::Any), launch("S12:manifest", &commands, 0, LaunchCommit::Any)]
}

fn verify(run: &Run, sealed: &str, launches: &[SignedLaunch], pins: &TrustPins) -> Result<JobsVerified, Vec<String>> {
    verify_contract_jobs(&run.receipt, sealed, launches, pins, &|id| run.bundle.get(id).cloned().ok_or_else(|| format!("no job receipt {id} in the bundle")))
}

fn refused(run: &Run, sealed: &str, launches: &[SignedLaunch], pins: &TrustPins) -> String {
    verify(run, sealed, launches, pins).expect_err("refused").join(" | ")
}

#[test]
fn jobs_signed_by_this_hosts_broker_for_this_run_and_gate_verify() {
    let key = key(7);
    let found = verify(&run(&key), SEALED, &sealed_list(), &pins(&key)).expect("verified");
    assert_eq!(found, JobsVerified { jobs: 4, launches: vec!["S12:crate".to_owned(), "S12:manifest".to_owned()] });
    assert_eq!(job_nonce("r", "s", "t", "c"), sha256_hex(b"r\ns\nt\nc"));
}

#[test]
fn a_job_made_for_another_run_gate_host_broker_or_key_is_refused() {
    let key = key(7);
    let pins = pins(&key);
    // Another gate: the same signed receipts, checked for another sealed digest.
    assert!(refused(&run(&key), &"3".repeat(64), &[], &pins).contains("the listed nonce is not the one this run, gate, step and call give"));
    // Another run: the receipt claims a run id the signed nonces were not made for (the listed nonces are dropped so the signature decides).
    let mut other_run = run(&key);
    other_run.receipt["runId"] = json!("4".repeat(64));
    for job in other_run.receipt["jobs"].as_array_mut().unwrap() {
        job.as_object_mut().unwrap().remove("nonce");
    }
    assert!(refused(&other_run, SEALED, &[], &pins).contains("nonce: the nonce is not the one this invocation sent"));
    // A job listed under another launch than the one it was signed for: the label is in the nonce.
    let mut moved = run(&key);
    moved.receipt["jobs"][3]["step"] = json!("S12:crate");
    moved.receipt["jobs"][3].as_object_mut().unwrap().remove("nonce");
    assert!(refused(&moved, SEALED, &[], &pins).contains("job job-four (S12:crate): nonce: the nonce is not the one this invocation sent"));
    // Another broker build, another host, another key.
    let mut other_broker = pins.clone();
    other_broker.broker_digest = "b".repeat(64);
    assert!(refused(&run(&key), SEALED, &[], &other_broker).contains("runtime: signed by another broker runtime"));
    let mut other_host = pins.clone();
    other_host.host = "elsewhere".into();
    assert!(refused(&run(&key), SEALED, &[], &other_host).contains("host: signed for another host"));
    assert!(refused(&run(&self::key(9)), SEALED, &[], &pins).contains("key: the receipt was not signed by the pinned key"));
}

#[test]
fn a_changed_missing_or_unlisted_bundle_file_is_refused() {
    let key = key(7);
    let pins = pins(&key);
    let mut changed = run(&key);
    changed.bundle.insert("job-one".to_owned(), b"{}".to_vec());
    assert!(refused(&changed, SEALED, &[], &pins).contains("job job-one (S12:crate): the job receipt in the bundle is not the one listed"));
    let mut missing = run(&key);
    missing.bundle.remove("job-two");
    assert!(refused(&missing, SEALED, &[], &pins).contains("no job receipt job-two in the bundle"));
    // A receipt whose job is not a signed receipt at all, listed with its true hash.
    let mut unsigned = run(&key);
    unsigned.bundle.insert("job-one".to_owned(), b"{\"id\":\"job-one\"}".to_vec());
    unsigned.receipt["jobs"][0]["receiptSha256"] = json!(sha256_hex(b"{\"id\":\"job-one\"}"));
    assert!(refused(&unsigned, SEALED, &[], &pins).contains("legacy: the receipt has no provenance envelope"));
}

#[test]
fn a_sealed_launch_needs_a_verified_job_under_its_exact_label() {
    let key = key(7);
    let pins = pins(&key);
    let any = ["clippy", "test", "build", "check", "doc"];
    // The label is matched whole: neither a launch the run did not make, nor the step id two launches share, is shown.
    assert!(refused(&run(&key), SEALED, &[launch("S12:other", &any, 0, LaunchCommit::Any)], &pins).contains("no verified broker job for launch S12:other"));
    assert!(refused(&run(&key), SEALED, &[launch("S12", &any, 0, LaunchCommit::Any)], &pins).contains("no verified broker job for launch S12,"));
    // A job the broker refused before it existed has no request id: it is passed over and cannot stand for its launch.
    let mut refused_job = run(&key);
    refused_job.receipt["jobs"][2]["requestId"] = Value::Null;
    refused_job.receipt["jobs"][2]["receiptSha256"] = Value::Null;
    assert_eq!(verify(&refused_job, SEALED, &sealed_list()[..1], &pins).expect("the other jobs verify").jobs, 3);
    assert!(refused(&refused_job, SEALED, &sealed_list(), &pins).contains("no verified broker job for launch S12:manifest"));
    let mut empty = run(&key);
    empty.receipt["jobs"] = json!([]);
    assert!(refused(&empty, SEALED, &[], &pins).contains("it lists no broker job with a receipt"));
    let mut no_list = run(&key);
    no_list.receipt.as_object_mut().unwrap().remove("jobs");
    assert!(refused(&no_list, SEALED, &[], &pins).contains("it lists no broker jobs"));
}

#[test]
fn a_sealed_launch_is_shown_only_by_its_command_its_exit_code_and_its_commit() {
    let key = key(7);
    let pins = pins(&key);
    let any = ["clippy", "test", "build", "check", "doc"];
    // The command: at least one job of the launch is one of the words, as the broker signed it (not the receipt's own argv).
    assert!(refused(&run(&key), SEALED, &[launch("S12:crate", &["doc"], 0, LaunchCommit::Any)], &pins).contains("launch S12:crate: none of its 2 verified job(s) is one of doc"));
    assert!(verify(&run(&key), SEALED, &[launch("S12:crate", &["test"], 0, LaunchCommit::Any)], &pins).is_ok());
    // The exit code: every job of the launch, so one failed job among passed ones refuses it.
    let mut failed = good_calls();
    failed[1].exit = 101;
    assert!(refused(&run_of(&key, &failed), SEALED, &sealed_list(), &pins).contains("launch S12:crate: job job-two ended with exit code 101, expected 0"));
    assert!(refused(&run(&key), SEALED, &[launch("S05:probe", &any, 0, LaunchCommit::Fixture)], &pins).contains("launch S05:probe: job job-four ended with exit code 101, expected 0"));
    assert!(verify(&run(&key), SEALED, &[launch("S05:probe", &any, 101, LaunchCommit::Fixture)], &pins).is_ok());
    // The status that goes with the exit code: exit code 0 signed as FAILED (a check after the process did not let the result stand) is not a pass,
    // and a timed-out job is not the failure a launch expects.
    let mut overturned = good_calls();
    overturned[0].status = "FAILED";
    assert!(refused(&run_of(&key, &overturned), SEALED, &sealed_list(), &pins).contains("launch S12:crate: job job-one ended as FAILED, expected SUCCEEDED"));
    let mut timed_out = good_calls();
    timed_out[3].status = "TIMED_OUT";
    let probe = [launch("S05:probe", &any, 101, LaunchCommit::Fixture)];
    assert!(refused(&run_of(&key, &timed_out), SEALED, &probe, &pins).contains("launch S05:probe: job job-four ended as TIMED_OUT, expected FAILED"));
    // The commit, `any`: one same commit for the whole launch, and never the fixture commit (a launch on it could be answered from a cache).
    let mut split = good_calls();
    split[1].commit = MANIFEST_EDIT;
    assert!(refused(&run_of(&key, &split), SEALED, &sealed_list(), &pins).contains("launch S12:crate: its jobs do not all name one signed commit"));
    let mut on_fixture = good_calls();
    on_fixture[2].commit = FIXTURE;
    let on_the_fixture = format!("launch S12:manifest: it ran on the fixture commit {FIXTURE}, not on a commit made for it");
    assert!(refused(&run_of(&key, &on_fixture), SEALED, &sealed_list(), &pins).contains(&on_the_fixture));
    let mut no_commit = good_calls();
    no_commit[2].commit = "not a commit";
    assert!(refused(&run_of(&key, &no_commit), SEALED, &sealed_list(), &pins).contains("launch S12:manifest: its jobs do not all name one signed commit"));
    // The commit, `fixture`: the commit the receipt names.
    let off_the_fixture = format!("launch S12:crate: it ran on {CRATE_EDIT}, not on the fixture commit the receipt names");
    assert!(refused(&run(&key), SEALED, &[launch("S12:crate", &any, 0, LaunchCommit::Fixture)], &pins).contains(&off_the_fixture));
    // A receipt that names no fixture commit cannot show either rule.
    let mut unnamed = run(&key);
    unnamed.receipt.as_object_mut().unwrap().remove("fixtureCommit");
    assert!(refused(&unnamed, SEALED, &sealed_list(), &pins).contains("it names no fixture commit"));
    assert_eq!(verify(&unnamed, SEALED, &[], &pins).expect("no launch required").jobs, 4);
}

#[test]
fn the_sealed_list_of_launches_is_read_strictly() {
    let list = json!([
        {"label": "S12:crate", "commands": ["clippy", "test", "build", "check", "doc"], "exitCode": 0, "commit": "any"},
        {"label": "S11:check", "commands": ["check"], "exitCode": 101, "commit": "fixture"}
    ]);
    let commands = ["clippy", "test", "build", "check", "doc"];
    assert_eq!(parse_signed_launches(&list), Some(vec![launch("S12:crate", &commands, 0, LaunchCommit::Any), launch("S11:check", &["check"], 101, LaunchCommit::Fixture)]));
    assert_eq!(parse_signed_launches(&json!([])), Some(Vec::new()));
    let entry = |change: &dyn Fn(&mut Value)| {
        let mut changed = list.clone();
        change(&mut changed[0]);
        parse_signed_launches(&changed)
    };
    assert_eq!(entry(&|launch: &mut Value| launch["label"] = json!("S11:check")), None, "a label named twice");
    assert_eq!(entry(&|launch: &mut Value| launch["label"] = json!("S12\ncrate")), None, "a label that cannot be in a nonce");
    assert_eq!(entry(&|launch: &mut Value| launch["commands"] = json!([])), None, "no command word");
    assert_eq!(entry(&|launch: &mut Value| launch["commands"] = json!(["check", 1])), None, "a command that is not a word");
    assert_eq!(entry(&|launch: &mut Value| launch["exitCode"] = json!("0")), None, "an exit code that is not a number");
    assert_eq!(entry(&|launch: &mut Value| drop(launch.as_object_mut().unwrap().remove("exitCode"))), None, "no exit code");
    assert_eq!(entry(&|launch: &mut Value| launch["commit"] = json!("head")), None, "an unknown commit rule");
    assert_eq!(parse_signed_launches(&json!({"S12:crate": {}})), None, "not a list");
    assert_eq!(parse_signed_launches(&json!(["S12"])), None, "the old list of step ids");
}

#[test]
fn a_receipt_without_a_run_id_or_with_an_ill_formed_entry_is_refused() {
    let key = key(7);
    let pins = pins(&key);
    let mut no_run = run(&key);
    no_run.receipt["runId"] = json!("not a run id");
    assert!(refused(&no_run, SEALED, &[], &pins).contains("it names no run id"));
    let mut elsewhere = run(&key);
    elsewhere.receipt["jobReceipts"] = json!("../other");
    assert!(refused(&elsewhere, SEALED, &[], &pins).contains("does not keep its job receipts in `job-receipts`"));
    for (field, value) in [("requestId", "../outside"), ("requestId", ".."), ("step", "S11\nS12"), ("call", "short")] {
        let mut ill = run(&key);
        ill.receipt["jobs"][0][field] = json!(value);
        assert!(refused(&ill, SEALED, &[], &pins).contains("job 0: its request id, step or call is not well formed"), "{field}");
    }
}
