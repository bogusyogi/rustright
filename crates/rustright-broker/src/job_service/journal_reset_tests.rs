//! Focused persisted-state regressions for cancel/restart. Installed process acceptance runs separately.

use super::*;

fn roots() -> (tempfile::TempDir, PathBuf, PathBuf, PathBuf) {
    let dir = tempfile::tempdir().unwrap();
    let journal = dir.path().join("queued");
    let workspaces = dir.path().join("workspaces");
    let active = dir.path().join("active");
    for path in [&journal, &workspaces, &active] {
        std::fs::create_dir(path).unwrap();
    }
    (dir, journal, workspaces, active)
}

#[test]
fn pure_queued_or_started_requests_end_interrupted_after_restart() {
    for started in [false, true] {
        let mut record = JournalRecord::new("build", 1, 10, json!({}));
        record.idempotency = Idempotency::Idempotent;
        record.started = started;
        let receipt = interrupted_receipt(&record, 20);
        assert_eq!(receipt["state"], "INTERRUPTED");
        assert_eq!(receipt["exitCode"], 125);
        assert!(receipt["error"].as_str().unwrap().contains("new id"));
    }
}

#[test]
fn operator_cancellation_survives_persisted_record_roundtrip() {
    let mut record = JournalRecord::new("cancelled", 1, 10, json!({ "brokerCancellation": { "source": "OPERATOR_CANCEL", "reason": "explicit-cancel", "at": "saved" } }));
    record.idempotency = Idempotency::Idempotent;
    let stored = serde_json::to_vec(&record).unwrap();
    let restored = serde_json::from_slice(&stored).unwrap();
    let receipt = interrupted_receipt(&restored, 20);
    assert_eq!(receipt["state"], "CANCELLED");
    assert_eq!(receipt["cancellation"]["source"], "OPERATOR_CANCEL");
    assert_eq!(receipt["cancellation"]["reason"], "explicit-cancel");
}

#[test]
fn unreaped_pin_keeps_drain_open_after_terminal_journal_was_removed() {
    let (_dir, journal, workspaces, active) = roots();
    let workspace = workspaces.join("app");
    std::fs::create_dir(&workspace).unwrap();
    let mut state = rustright_state::State::fresh("now".into());
    state.pins.push(rustright_state::Pin {
        id: "pin".into(),
        kind: "unreapedWriter".into(),
        generation: 1,
        process: json!({"pid": 42}),
        charged_bytes: 0,
        pinned_at: "now".into(),
        job_id: Some("terminal-job".into()),
    });
    std::fs::write(workspace.join("state.json"), serde_json::to_vec(&state).unwrap()).unwrap();
    let rows = persisted_drain_census(&journal, &workspaces, &active).unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0]["id"], "terminal-job");
    assert_eq!(rows[0]["phase"], "UNREAPED_WRITER");
}

#[test]
fn legacy_finishing_journal_remains_visible_to_drain() {
    let (_dir, journal, workspaces, active) = roots();
    let mut record = JournalRecord::new("legacy", 1, 10, json!({}));
    record.finishing_owner = Some(rustright_state::FinishingOwner { process: ProcessIdentity { pid: 42, start_time_ms: Some(10), native: None }, marked_at_ms: 10 });
    std::fs::write(journal.join("legacy.json"), serde_json::to_vec(&record).unwrap()).unwrap();
    let rows = persisted_drain_census(&journal, &workspaces, &active).unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0]["id"], "legacy");
    assert_eq!(rows[0]["finishingOwner"]["process"]["pid"], 42);
}

#[test]
fn unreadable_or_quarantined_journal_cannot_look_drained() {
    let (_dir, journal, workspaces, active) = roots();
    let broken = journal.join("broken.json");
    std::fs::write(&broken, b"{").unwrap();
    assert!(persisted_drain_census(&journal, &workspaces, &active).is_err());
    assert!(broken.exists(), "census must not quarantine or mutate records");
    std::fs::remove_file(broken).unwrap();
    let quarantine = journal.join("quarantine");
    std::fs::create_dir(&quarantine).unwrap();
    std::fs::write(quarantine.join("old.bad-json"), b"{").unwrap();
    assert!(persisted_drain_census(&journal, &workspaces, &active).is_err());
}

#[test]
fn unreadable_workspace_or_missing_active_index_cannot_look_drained() {
    let (_dir, journal, workspaces, active) = roots();
    let workspace = workspaces.join("app");
    std::fs::create_dir(&workspace).unwrap();
    std::fs::write(workspace.join("state.json"), b"{").unwrap();
    assert!(persisted_drain_census(&journal, &workspaces, &active).is_err());
    std::fs::remove_file(workspace.join("state.json")).unwrap();
    std::fs::remove_dir(&active).unwrap();
    assert!(persisted_drain_census(&journal, &workspaces, &active).is_err());
}

#[test]
fn recovered_receipts_have_typed_reap_or_explicit_never_started_fields() {
    let mut record = JournalRecord::new("proof", 1, 10, json!({}));
    let queued = interrupted_receipt(&record, 20);
    assert_eq!(queued["reap"], Value::Null);
    assert_eq!(queued["processOwnership"], Value::Null);
    assert_eq!(queued["startedAt"], Value::Null);
    record.started = true;
    record.process = Some(ProcessIdentity { pid: 42, start_time_ms: Some(10), native: None });
    let ended = interrupted_receipt(&record, 20);
    let proof: ReapReport = serde_json::from_value(ended["reap"].clone()).unwrap();
    assert!(proof.is_complete());
    assert_eq!(ended["processOwnership"]["pid"], 42);
}

#[test]
fn partial_reap_or_missing_execution_fields_cannot_prove_process_death() {
    assert!(!receipt_proves_terminal_tree(&json!({ "reap": { "reaped": true } })));
    assert!(!receipt_proves_terminal_tree(&json!({})));
    assert!(!receipt_proves_terminal_tree(&json!({ "reap": null })));
    assert!(receipt_proves_terminal_tree(&json!({ "reap": null, "processOwnership": null, "startedAt": null })));
    assert!(receipt_proves_terminal_tree(&json!({ "reap": ReapReport::verified(false) })));
}

#[test]
fn readiness_census_is_empty_after_workspace_recovery_clears_stale_writer_state() {
    let (_dir, journal, workspaces, active) = roots();
    let workspace = workspaces.join("app");
    std::fs::create_dir(&workspace).unwrap();
    let mut state = rustright_state::State::fresh("now".into());
    state.active = Some(rustright_state::Active { id: "old-writer".into(), generation: 1, started_at: "before-restart".into(), ownership: None, command: None, resident_at: None });
    let state_path = workspace.join("state.json");
    let index_path = active.join("old-writer.json");
    std::fs::write(&state_path, serde_json::to_vec(&state).unwrap()).unwrap();
    std::fs::write(&index_path, serde_json::to_vec(&json!({ "id": "old-writer", "workspaceKey": "app" })).unwrap()).unwrap();
    assert!(!persisted_drain_census(&journal, &workspaces, &active).unwrap().is_empty());

    // The startup sweep clears both persisted locations before journal readiness is sampled.
    // No root intent or live writer may be added until that sample releases admission.
    state.active = None;
    std::fs::write(&state_path, serde_json::to_vec(&state).unwrap()).unwrap();
    assert!(!persisted_drain_census(&journal, &workspaces, &active).unwrap().is_empty(), "active index still owns work");
    std::fs::remove_file(&index_path).unwrap();
    assert!(persisted_drain_census(&journal, &workspaces, &active).unwrap().is_empty());
}
