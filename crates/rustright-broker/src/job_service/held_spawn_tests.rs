//! Real held child + actual journal I/O failure before START release. No process or error is mocked.
//! Unix-only: shell marker is portable across macOS/Linux; Windows needs its own native payload.

use super::*;
use rustright_cache::{CacheConfig, CacheDeps, PathToolVerifier, StdGatewayProbe, ThreadSleeper};
use rustright_core::SystemClock;
use rustright_state::JournalRecord;

const MARKER_SCRIPT: &str = "printf ran > \"$1\"";

struct JournalFault {
    journal: PathBuf,
    saved: PathBuf,
    observed: Mutex<Option<(ProcessIdentity, PathBuf)>>,
}

impl JournalFault {
    fn restore(&self) {
        if let Some((_, path)) = lock(&self.observed).as_ref() {
            if path.is_dir() {
                std::fs::remove_dir(path).expect("remove journal obstruction");
                std::fs::rename(&self.saved, path).expect("restore original durable START record");
            }
        }
    }
}

impl Drop for JournalFault {
    fn drop(&mut self) {
        // Restore original bytes even when an assertion fails; never leave test obstruction behind.
        self.restore();
    }
}

struct FailJournalAfterHeldSpawn(Arc<JournalFault>);

impl ProcessRunner for FailJournalAfterHeldSpawn {
    fn spawn(&self, spec: &SpawnSpec, events: super::super::ports::EventSender) -> RkResult<Box<dyn RunningProcess>> {
        let held = super::super::contained::ContainedRunner.spawn(spec, events)?;
        let id = spec.env.get(JOB_ID_MARKER).expect("production runner receives job marker");
        let path = self.0.journal.join(format!("{id}.json"));
        let before: JournalRecord = serde_json::from_slice(&std::fs::read(&path).expect("read real START journal")).expect("valid START record");
        assert!(before.started, "fault must occur after journal_mark_started");
        assert!(before.process.is_none(), "fault must precede journal_record_process");
        let identity = held.identity();
        assert_eq!(rustright_process::identity_state(&identity), rustright_process::IdentityState::Same);
        std::fs::rename(&path, &self.0.saved).expect("preserve durable START bytes");
        std::fs::create_dir(&path).expect("directory causes real journal read/write failure even as root");
        *lock(&self.0.observed) = Some((identity, path));
        Ok(held)
    }
}

fn registered_tool(id: &str, path: &Path) -> Value {
    let path = std::fs::canonicalize(path).expect("real registered tool");
    json!({"id":id, "path":path, "root":path.parent().unwrap(), "sha256":hex::encode(Sha256::digest(std::fs::read(&path).unwrap()))})
}

fn rust_tool(name: &str) -> PathBuf {
    // The broker pins RUSTC during compilation; ordinary Cargo supplies its own path.
    // Register real sibling binaries without launching runtime PATH broker shims.
    let anchor = option_env!("RUSTC").filter(|path| Path::new(path).is_absolute()).unwrap_or(env!("CARGO"));
    let tool = Path::new(anchor).with_file_name(name);
    assert!(tool.is_absolute() && tool.is_file(), "compiled toolchain is unavailable: {}", tool.display());
    tool
}

pub(super) async fn service(root: &Path, runner: Arc<dyn ProcessRunner>) -> JobService {
    let shell = std::fs::canonicalize("/bin/sh").unwrap();
    let tools = [registered_tool("cargo", &rust_tool("cargo")), registered_tool("rustc", &rust_tool("rustc")), registered_tool("rustdoc", &rust_tool("rustdoc")), registered_tool("shell", &shell)];
    let config = rustright_config::validate_broker_config(&json!({
        "schemaVersion":2,
        // Disposable Linux CI fixtures reside on the system volume.
        "buildRules":{"allowInternalDriveWrites":cfg!(target_os = "linux")},
        "broker":{
            "externalRoot":{"path":root,"volumeId":"held-spawn-test","mounted":true,"writable":true,"internal":false},
            "capacityBytes":1_000_000_000,
            "controlRoot":root,
            "stateFile":root.join("state.json"),
            "receiptsDir":root.join("receipts"),
            "activationFencePath":root.join("activation.json"),
            "tempRoot":root.join("tmp")
        },
        "unixSocket":root.join("broker.sock"),
        "tools":tools,
        "shims":{"cargo":"cargo","rustc":"rustc","rustdoc":"rustdoc"},
        "sccache":{"mode":"disabled"},
        "bounds":{"processGraceMs":100,"gcFreeFloorBytes":0},
        "adapters":{"held-marker":{"tool":"shell","lane":"TEST","positionals":"any","argsPrefix":["-c",MARKER_SCRIPT,"held-marker"]}}
    }))
    .expect("valid production broker configuration");
    std::fs::write(root.join("activation.json"), br#"{"state":"COMMITTED"}"#).unwrap();
    let clock: Arc<dyn Clock> = Arc::new(SystemClock);
    let state = ThinState::open_with_temp(root, Some(root.to_path_buf()), Some(root.join("tmp")), clock.clone()).unwrap();
    let paths = state.paths();
    let logger = ThinLogger::open(paths.logs.join("events.ndjson"), clock.clone()).unwrap();
    let unavailable = UnavailableQueue::default();
    let mut cache_config = CacheConfig::new(root.join("cargo-home"), root.join("compiler-cache"));
    cache_config.enabled = false;
    cache_config.temporary = Some(root.join("tmp"));
    let mut cache = ThinCache::new(
        cache_config,
        CacheDeps {
            launcher: Box::new(super::super::gateway::ContainedGatewayLauncher::new(root.join("gateway.json"))),
            probe: Box::new(StdGatewayProbe),
            verifier: Box::new(PathToolVerifier { path: shell }),
            sleeper: Box::new(ThreadSleeper),
            clock: clock.clone(),
            new_epoch: Box::new(|| uuid::Uuid::new_v4().to_string()),
            emit: Box::new(|_| {}),
            on_unavailable: unavailable.sink(),
        },
    )
    .unwrap();
    cache.start().unwrap();
    let mut deps = JobServiceDeps::new(config, state, cache, unavailable, logger, clock);
    deps.runner = runner;
    JobService::create(deps).await.unwrap()
}

#[tokio::test]
async fn journal_failure_after_real_held_spawn_never_releases_child_and_keeps_durable_ownership() {
    #[cfg(target_os = "macos")]
    let scratch = PathBuf::from("/Volumes/D/scratch");
    #[cfg(not(target_os = "macos"))]
    let scratch = std::env::temp_dir();
    let dir = tempfile::Builder::new().prefix("hs-").tempdir_in(scratch).unwrap();
    let root = std::fs::canonicalize(dir.path()).unwrap();
    // Discover actual managed layout before service creation; both use real ThinState paths.
    let state = ThinState::open_with_temp(&root, Some(root.clone()), Some(root.join("tmp")), Arc::new(SystemClock)).unwrap();
    let fault = Arc::new(JournalFault { journal: state.journal_dir(), saved: root.join("original-start.json"), observed: Mutex::new(None) });
    drop(state);
    let service = service(&root, Arc::new(FailJournalAfterHeldSpawn(fault.clone()))).await;
    assert_eq!(service.inner.state.paths().queued, fault.journal);
    tokio::time::timeout(Duration::from_secs(10), async {
        while !service.inner.journal.recovered.load(Ordering::SeqCst) {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    })
    .await
    .expect("startup ownership reconciliation finishes before submission");
    let marker = root.join("user-code-ran");
    let control = std::process::Command::new("/bin/sh").args(["-c", MARKER_SCRIPT, "held-marker"]).arg(&marker).status().unwrap();
    assert!(control.success());
    assert_eq!(std::fs::read(&marker).unwrap(), b"ran");
    std::fs::remove_file(&marker).unwrap();
    let id = uuid::Uuid::new_v4().to_string();
    let events = Arc::new(Mutex::new(Vec::<Value>::new()));
    let collected = events.clone();
    let emit: Emitter = Arc::new(move |event| {
        lock(&collected).push(event);
        true
    });
    let (_connected, disconnect) = watch::channel(false);
    let request = json!({
        "type":"MANAGED_AGENT", "protocol":rustright_protocol::BUILD_CONTROL_PROTOCOL,
        "runtime":SOURCE_RUNTIME_IDENTITY.clone(), "id":id,
        "shim":"adapter", "adapter":"held-marker",
        "request":{"frontend":"adapter","argv":[marker],"workspace":root,"environment":{}}
    });
    tokio::time::timeout(Duration::from_secs(30), service.dispatch(request, emit, disconnect)).await.expect("terminal response bound");
    let (identity, journal_path) = lock(&fault.observed).clone().unwrap_or_else(|| panic!("real held spawn reached persistence fault; emitted events: {:?}", lock(&events)));
    let result = lock(&events).iter().find(|event| event["type"] == "RESULT").cloned().expect("terminal RESULT");
    assert_eq!(result["status"], "FAILED", "{result}");
    assert_eq!(result["exitCode"], 125, "{result}");
    assert!(!marker.exists(), "user code must never pass START gate");
    assert!(matches!(rustright_process::identity_state(&identity), rustright_process::IdentityState::Gone | rustright_process::IdentityState::Reused));
    let receipt = service.inner.state.receipt(&id).unwrap().expect("durable failure receipt");
    assert_eq!(receipt["state"], "FAILED");
    assert_eq!(receipt["reason"], "RK_JOURNAL_UNAVAILABLE", "{receipt}");
    assert_eq!(receipt["processOwnership"]["pid"], identity.pid);
    let recorded = ThinState::identity_of(Some(&receipt["processOwnership"])).expect("receipt retains actual OS identity");
    assert_eq!(recorded, identity);
    let reap: ReapReport = serde_json::from_value(receipt["reap"].clone()).unwrap();
    assert!(reap.is_complete(), "{reap:?}");
    assert!(journal_path.is_dir(), "fault was actual filesystem obstruction");
    let original: JournalRecord = serde_json::from_slice(&std::fs::read(&fault.saved).unwrap()).unwrap();
    assert_eq!(original.id, id);
    assert!(original.started);
    assert!(original.process.is_none());
    fault.restore();
    assert!(service.inner.state.journal_read(&id).unwrap().is_some(), "original START evidence remains durable");
    service.shutdown().await;
}

// Exercise the production cancellation/finalization methods, not hand-written receipt JSON.
#[tokio::test]
async fn cancellation_between_exit_selection_and_finish_changes_the_terminal_outcome() {
    #[cfg(target_os = "macos")]
    let scratch = PathBuf::from("/Volumes/D/scratch");
    #[cfg(not(target_os = "macos"))]
    let scratch = std::env::temp_dir();
    let dir = tempfile::Builder::new().prefix("cf-").tempdir_in(scratch).unwrap();
    let root = std::fs::canonicalize(dir.path()).unwrap();
    let service = service(&root, Arc::new(super::super::contained::ContainedRunner)).await;
    for selection in ["exit", "already-cancelled-exit", "error", "supervisor", "stalled-exit", "lock-wait-exit"] {
        let id = uuid::Uuid::new_v4().to_string();
        let raw = json!({
            "protocol":rustright_protocol::BUILD_CONTROL_PROTOCOL, "runtime":SOURCE_RUNTIME_IDENTITY.clone(), "id":id,
            "shim":"adapter", "adapter":"held-marker",
            "request":{"frontend":"adapter","argv":[root.join("unused-marker")],"workspace":root,"environment":{}}
        });
        let agent: ManagedAgentRequest = serde_json::from_value(raw.clone()).unwrap();
        let job = Arc::new(Mutex::new(service.inner.normalize(&agent, &raw, &id).unwrap()));
        if selection == "already-cancelled-exit" {
            assert!(service.inner.request_cancel_by(&job, "explicit-cancel", Some("OPERATOR_CANCEL")));
        }
        let (status, reason, exit_code) = match selection {
            "exit" | "already-cancelled-exit" => Inner::exit_outcome(&job, Some(0)),
            "stalled-exit" => Inner::exit_outcome(&job, Some(42)),
            "lock-wait-exit" => Inner::exit_outcome(&job, Some(0)),
            "error" => {
                let (status, reason) = service.inner.classify_error(&job, &RkError::new("execution failed"));
                (status, reason, 125)
            }
            _ => (JobState::Failed, Some("broker-internal-error".into()), 125),
        };
        let cancel_reason = match selection {
            "stalled-exit" => "stalled",
            "lock-wait-exit" => "lock-wait-timeout",
            _ => "explicit-cancel",
        };
        if selection != "already-cancelled-exit" {
            assert!(service.inner.request_cancel_by(&job, cancel_reason, (cancel_reason == "explicit-cancel").then_some("OPERATOR_CANCEL")));
        }
        service.inner.finish(&job, status, Details { exit_code, reason, signal: None, error: None, reap: None }).await;
        let receipt = service.inner.state.receipt(&id).unwrap().expect("real durable receipt");
        assert_eq!(receipt["state"], "CANCELLED", "{selection}: {receipt}");
        assert_eq!(receipt["cancellation"]["source"], if cancel_reason == "explicit-cancel" { "OPERATOR_CANCEL" } else { "STALL_WATCHDOG" });
        assert_eq!(receipt["reason"], if cancel_reason == "lock-wait-timeout" { RK_LOCK_WAIT_TIMEOUT } else { cancel_reason });
        assert!(receipt["lateCancelRequest"].is_null());
        if matches!(selection, "exit" | "already-cancelled-exit") {
            assert_eq!(receipt["exit"], 0, "actual process code survives cancellation");
            assert_eq!(receipt["exitCode"], 0);
        }
        assert_ne!(lock(&job).terminal.as_ref().unwrap()["exitCode"], 0);
        if matches!(selection, "stalled-exit" | "lock-wait-exit") {
            assert_eq!(receipt["exit"], exit_code);
            assert_eq!(receipt["exitCode"], exit_code);
            assert_eq!(lock(&job).terminal.as_ref().unwrap()["exitCode"], STALL_EXIT_CODE);
        }
    }
    service.shutdown().await;
}

#[tokio::test]
async fn cancel_during_real_process_finalization_is_late_evidence_only() {
    #[cfg(target_os = "macos")]
    let scratch = PathBuf::from("/Volumes/D/scratch");
    #[cfg(not(target_os = "macos"))]
    let scratch = std::env::temp_dir();
    let dir = tempfile::Builder::new().prefix("lf-").tempdir_in(scratch).unwrap();
    let root = std::fs::canonicalize(dir.path()).unwrap();
    let service = service(&root, Arc::new(super::super::contained::ContainedRunner)).await;
    tokio::time::timeout(Duration::from_secs(10), async {
        while !service.inner.journal.recovered.load(Ordering::SeqCst) {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    })
    .await
    .unwrap();
    // Exhaust actual finalization capacity to expose the post-exit/pre-receipt interval deterministically.
    let slots = service.inner.finish_slots.acquire_many(service.inner.finish_slots.available_permits() as u32).await.unwrap();
    let id = uuid::Uuid::new_v4().to_string();
    let marker = root.join("real-shell-ran");
    let request = json!({
        "type":"MANAGED_AGENT", "protocol":rustright_protocol::BUILD_CONTROL_PROTOCOL,
        "runtime":SOURCE_RUNTIME_IDENTITY.clone(), "id":id,
        "shim":"adapter", "adapter":"held-marker",
        "request":{"frontend":"adapter","argv":[marker],"workspace":root,"environment":{}}
    });
    let events = Arc::new(Mutex::new(Vec::<Value>::new()));
    let collected = events.clone();
    let emit: Emitter = Arc::new(move |event| {
        lock(&collected).push(event);
        true
    });
    let (_connected, disconnect) = watch::channel(false);
    let dispatched = service.dispatch(request, emit.clone(), disconnect);
    tokio::pin!(dispatched);
    let cancel_in_gap = async {
        let job = tokio::time::timeout(Duration::from_secs(30), async {
            loop {
                if let Some(job) = service.inner.job(&id) {
                    if lock(&job).phase == "FINALIZING" {
                        break job;
                    }
                }
                tokio::time::sleep(Duration::from_millis(5)).await;
            }
        })
        .await
        .expect("real child exits and finalization queues");
        assert_eq!(std::fs::read(&marker).unwrap_or_else(|error| panic!("real child marker unavailable: {error}; emitted events: {:?}", lock(&events))), b"ran");
        let cancel = CancelRequest {
            protocol: rustright_protocol::BUILD_CONTROL_PROTOCOL.into(),
            runtime: SOURCE_RUNTIME_IDENTITY.clone(),
            id: id.clone(),
            source: Some(rustright_protocol::CancellationSource::OperatorCancel),
        };
        service.inner.cancel_by(&cancel, None, &emit).await.unwrap();
        service.inner.cancel_by(&cancel, None, &emit).await.unwrap();
        let replies: Vec<Value> = lock(&events).iter().filter(|event| event["type"] == "CANCEL_REQUESTED").cloned().collect();
        assert_eq!(replies.len(), 2);
        assert!(replies.iter().all(|reply| reply["accepted"] == true));
        assert_eq!(replies[1]["alreadyRequested"], true);
        {
            let live = lock(&job);
            assert!(live.cancel_reason.is_none());
            assert!(live.cancel_provenance.is_none());
            assert!(!*live.cancel_tx.borrow());
            assert!(live.late_cancel.is_some());
        }
        drop(slots);
    };
    tokio::time::timeout(Duration::from_secs(35), async {
        tokio::join!(dispatched, cancel_in_gap);
    })
    .await
    .expect("terminal response");
    let receipt = service.inner.state.receipt(&id).unwrap().expect("real durable receipt");
    assert_eq!(receipt["state"], "SUCCEEDED", "{receipt}");
    assert!(receipt["cancellation"].is_null());
    assert_eq!(receipt["lateCancelRequest"]["source"], "OPERATOR_CANCEL");
    assert!(receipt["lateCancelRequest"]["requestedAt"].is_string());
    assert!(receipt["lateCancelRequest"]["step"].is_string());
    assert!(serde_json::from_value::<ReapReport>(receipt["reap"].clone()).unwrap().is_complete());
    service.shutdown().await;
}
