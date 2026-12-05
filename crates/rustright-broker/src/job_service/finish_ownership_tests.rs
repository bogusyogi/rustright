//! Production finish arbitration with real capacity exclusion & durable ThinState receipts.

use super::*;
use std::pin::Pin;
use std::task::Poll;

async fn poll_once<F: Future>(mut future: Pin<&mut F>) -> Poll<F::Output> {
    std::future::poll_fn(|cx| Poll::Ready(future.as_mut().poll(cx))).await
}

fn scratch() -> tempfile::TempDir {
    #[cfg(target_os = "macos")]
    let root = PathBuf::from("/Volumes/D/scratch");
    #[cfg(not(target_os = "macos"))]
    let root = std::env::temp_dir();
    tempfile::Builder::new().prefix("finish-owner-").tempdir_in(root).unwrap()
}

fn job(service: &JobService, root: &Path) -> Arc<Mutex<Job>> {
    let id = uuid::Uuid::new_v4().to_string();
    let raw = json!({
        "protocol":rustright_protocol::BUILD_CONTROL_PROTOCOL, "runtime":SOURCE_RUNTIME_IDENTITY.clone(), "id":id,
        "shim":"adapter", "adapter":"held-marker",
        "request":{"frontend":"adapter","argv":[root.join("unused-marker")],"workspace":root,"environment":{}}
    });
    let request: ManagedAgentRequest = serde_json::from_value(raw.clone()).unwrap();
    Arc::new(Mutex::new(service.inner.normalize(&request, &raw, &id).unwrap()))
}

fn details(exit_code: i32) -> Details {
    Details { exit_code, signal: None, reason: None, error: None, reap: None }
}

fn report(reaped: bool) -> ReapReport {
    ReapReport { status: if reaped { ReapState::Reaped } else { ReapState::ReapPending }, reaped, escalated: false, reason: None }
}

fn assert_single_receipt(service: &JobService, job: &Arc<Mutex<Job>>, exit: i32, state: &str) {
    let live = lock(job);
    let receipt = service.inner.state.receipt(&live.id).unwrap().expect("durable production receipt");
    assert_eq!(receipt["exit"], exit);
    assert_eq!(receipt["exitCode"], exit);
    assert_eq!(receipt["state"], state);
    assert_eq!(live.terminal.as_ref().unwrap()["receipt"], receipt);
    assert_eq!(live.history.iter().filter(|event| event["type"] == "RESULT").count(), 1);
    assert!(live.finish_owner.is_none());
}

#[tokio::test]
async fn one_finisher_preserves_observed_exit_with_normal_phase_already_finalizing() {
    let dir = scratch();
    let root = std::fs::canonicalize(dir.path()).unwrap();
    let service = held_spawn_tests::service(&root, Arc::new(super::super::contained::ContainedRunner)).await;
    for cancelled in [false, true] {
        let job = job(&service, &root);
        {
            lock(&job).phase = "RUNNING";
        }
        if cancelled {
            assert!(service.inner.request_cancel_by(&job, "explicit-cancel", Some("OPERATOR_CANCEL")));
        }
        // run sets this before async reap/cache cleanup & before it calls finish.
        lock(&job).phase = "FINALIZING";
        let slots = service.inner.finish_slots.acquire_many(service.inner.finish_slots.available_permits() as u32).await.unwrap();
        let mut orphan = Box::pin(service.inner.finish_cancelled_orphan(&job, report(true)));
        assert!(poll_once(orphan.as_mut()).await.is_ready(), "stale post-reap watchdog cannot claim normal finalization");
        assert!(lock(&job).finish_owner.is_none());
        let mut actual = Box::pin(service.inner.finish(&job, JobState::Succeeded, details(0)));
        assert!(poll_once(actual.as_mut()).await.is_pending());
        assert!(lock(&job).finish_owner.is_some());
        let mut contender = Box::pin(service.inner.finish(&job, JobState::Failed, details(125)));
        assert!(poll_once(contender.as_mut()).await.is_pending(), "second writer waits for first owner");
        let mut forced = Box::pin(service.inner.force_terminal(&job, "competing supervisor fallback"));
        assert!(poll_once(forced.as_mut()).await.is_pending(), "supervisor fallback shares terminal ownership");
        let mut orphan = Box::pin(service.inner.finish_cancelled_orphan(&job, report(true)));
        assert!(poll_once(orphan.as_mut()).await.is_ready());
        assert!(lock(&job).terminal.is_none());
        drop(slots);
        tokio::time::timeout(Duration::from_secs(10), async {
            tokio::join!(actual, contender, forced);
        })
        .await
        .unwrap();
        assert_single_receipt(&service, &job, 0, if cancelled { "CANCELLED" } else { "SUCCEEDED" });
        assert_eq!(lock(&job).terminal.as_ref().unwrap()["exitCode"], if cancelled { 125 } else { 0 }, "process exit remains 0 while cancellation returns 125");
    }
    service.shutdown().await;
}

#[tokio::test]
async fn dropped_or_panicked_finisher_releases_ownership_for_supervisor() {
    let dir = scratch();
    let root = std::fs::canonicalize(dir.path()).unwrap();
    let service = held_spawn_tests::service(&root, Arc::new(super::super::contained::ContainedRunner)).await;
    for panic_owner in [false, true] {
        let job = job(&service, &root);
        lock(&job).phase = "FINALIZING";
        let slots = service.inner.finish_slots.acquire_many(service.inner.finish_slots.available_permits() as u32).await.unwrap();
        let failure = if panic_owner {
            let (inner, owned) = (service.inner.clone(), job.clone());
            tokio::spawn(async move {
                let mut finishing = Box::pin(inner.finish(&owned, JobState::Succeeded, details(0)));
                assert!(poll_once(finishing.as_mut()).await.is_pending());
                panic!("finalizer panic while waiting for capacity");
            })
            .await
            .unwrap_err()
        } else {
            let mut finishing = Box::pin(service.inner.finish(&job, JobState::Succeeded, details(0)));
            assert!(poll_once(finishing.as_mut()).await.is_pending());
            drop(finishing);
            tokio::spawn(async { panic!("supervised worker failure after dropped finish") }).await.unwrap_err()
        };
        assert!(lock(&job).finish_owner.is_none(), "drop & panic release ownership before supervisor runs");
        drop(slots);
        tokio::time::timeout(Duration::from_secs(10), service.inner.finish_after_failure(&job, failure)).await.unwrap();
        assert_single_receipt(&service, &job, 125, "FAILED");
        // Last-resort fallback must also respect an existing terminal receipt.
        service.inner.force_terminal(&job, "late supervisor fallback").await;
        assert_single_receipt(&service, &job, 125, "FAILED");
    }
    service.shutdown().await;
}

#[tokio::test]
async fn orphan_recovery_requires_reap_proof_and_can_retry_after_drop() {
    let dir = scratch();
    let root = std::fs::canonicalize(dir.path()).unwrap();
    let service = held_spawn_tests::service(&root, Arc::new(super::super::contained::ContainedRunner)).await;
    let job = job(&service, &root);
    lock(&job).phase = "WAITING_ON_LOCK";
    assert!(service.inner.request_cancel_by(&job, "explicit-cancel", Some("OPERATOR_CANCEL")));
    service.inner.finish_cancelled_orphan(&job, report(false)).await;
    assert!(lock(&job).terminal.is_none());
    assert!(lock(&job).finish_owner.is_none());
    assert_eq!(lock(&job).phase, "WAITING_ON_LOCK");
    let slots = service.inner.finish_slots.acquire_many(service.inner.finish_slots.available_permits() as u32).await.unwrap();
    let mut abandoned = Box::pin(service.inner.finish_cancelled_orphan(&job, report(true)));
    assert!(poll_once(abandoned.as_mut()).await.is_pending());
    drop(abandoned);
    assert!(lock(&job).finish_owner.is_none());
    assert_eq!(lock(&job).phase, "WAITING_ON_LOCK", "watchdog has no supervisor, so its recovery stays eligible");
    drop(slots);
    service.inner.finish_cancelled_orphan(&job, report(true)).await;
    assert_single_receipt(&service, &job, 125, "CANCELLED");
    service.shutdown().await;
}
