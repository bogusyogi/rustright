//! Cutover rollback, end to end on the real filesystem: the real staging, swap, fence, journal and swap-back of `rustright_install::activation::activate`
//! (the activation every cutover runs after it stopped the old broker), with only the service control and the probe's verdict supplied by the test.
//!
//! A candidate that fails its health check, or whose started service does not prove its identity, is rolled back: the prior runtime is back at the fixed
//! `runtime` directory, byte for byte; the candidate is parked at `runtime.failed`, never live; the activation fence is gone, so no broker is held down;
//! and the prior runtime is what the service starts again. Nothing here runs a broker process: that is the seam, and it is the same on both hosts.

use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use rustright_install::activation::{activate, fence_state, ActivationRequest, FENCE_COMMITTED};
use rustright_install::fsutil::sha256_hex;
use rustright_install::probe::HealthFailure;
use rustright_install::runtime::{binary_name, read_manifest, verify_bundle, RuntimeManifest, FAILED_DIR, LIVE_DIR, NEXT_DIR, PREVIOUS_DIR, RUNTIME_MANIFEST_FILE};
use rustright_install::service::{ActivationCandidate, ProcessState, RollbackOutcome, Service, ServiceInstance, StopProof};
use rustright_install::watchdog::WATCHDOG_STEM;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Mutex;

const REVISION: &str = "0123456789abcdef0123456789abcdef01234567";

/// The service control of one host. It records every call and, whenever the broker would be started, the content digest of the runtime at the fixed path:
/// the runtime that would serve.
struct RecordingService {
    runtime_root: PathBuf,
    calls: Mutex<Vec<String>>,
    served: Mutex<Vec<String>>,
    /// The started candidate does not prove its identity.
    candidate_fails_probe: AtomicBool,
}

impl RecordingService {
    fn new(runtime_root: &Path) -> Self {
        Self { runtime_root: runtime_root.to_path_buf(), calls: Mutex::new(Vec::new()), served: Mutex::new(Vec::new()), candidate_fails_probe: AtomicBool::new(false) }
    }

    fn record(&self, call: &str) {
        self.calls.lock().expect("calls").push(call.to_owned());
    }

    fn serve(&self) {
        let digest = read_manifest(&self.runtime_root.join(LIVE_DIR)).map(|manifest| manifest.content_digest).unwrap_or_default();
        self.served.lock().expect("served").push(digest);
    }

    fn calls(&self) -> Vec<String> {
        self.calls.lock().expect("calls").clone()
    }

    fn last_served(&self) -> Option<String> {
        self.served.lock().expect("served").last().cloned()
    }
}

impl Service for RecordingService {
    fn domain_available(&self) -> RkResult<bool> {
        Ok(true)
    }
    fn stop(&self) -> RkResult<StopProof> {
        self.record("stop");
        Ok(StopProof { target: "test".to_owned(), listener_open: false })
    }
    fn start(&self) -> RkResult<()> {
        self.record("start");
        self.serve();
        Ok(())
    }
    fn install_definition(&self) -> RkResult<()> {
        self.record("install_definition");
        Ok(())
    }
    fn restart_candidate(&self, candidate: &ActivationCandidate, _timeout_ms: u64) -> RkResult<ServiceInstance> {
        self.record("restart_candidate");
        self.serve();
        Ok(ServiceInstance { pid: i64::from(std::process::id()), runtime_identity: Some(candidate.identity.clone()) })
    }
    fn probe_candidate(&self, _candidate: &ActivationCandidate, restart: &ServiceInstance, _timeout_ms: u64) -> RkResult<ServiceInstance> {
        self.record("probe_candidate");
        if self.candidate_fails_probe.load(Ordering::SeqCst) {
            return Err(RkError::new("the started candidate did not prove its identity"));
        }
        Ok(restart.clone())
    }
    fn process_state(&self, _pid: i64, runtime_dir: &Path) -> RkResult<ProcessState> {
        Ok(ProcessState { alive: true, runtime_path: Some(runtime_dir.to_path_buf()) })
    }
    fn rollback(&self, prior: Option<&str>, _timeout_ms: u64) -> RkResult<RollbackOutcome> {
        self.record(&format!("rollback:{}", prior.unwrap_or("none")));
        self.serve();
        Ok(RollbackOutcome { pid: Some(i64::from(std::process::id())), legacy: false, stopped: false })
    }
}

/// One host's roots and the candidate builds the test stages.
struct Host {
    _temp: tempfile::TempDir,
    control: PathBuf,
    runtime: PathBuf,
    fence: PathBuf,
    config: PathBuf,
    bins: PathBuf,
}

/// Two binaries and their pins: a build identified by its bytes.
struct Build {
    version: &'static str,
    broker: PathBuf,
    broker_sha256: String,
    client: PathBuf,
    client_sha256: String,
    /// The watchdog and its pin; `None` is a build that ships none.
    watchdog: Option<(PathBuf, String)>,
}

impl Host {
    fn new() -> Self {
        let temp = tempfile::tempdir().expect("temp dir");
        let root = temp.path().to_path_buf();
        let (control, runtime, bins) = (root.join("control"), root.join("runtime-root"), root.join("bins"));
        for dir in [&control, &runtime, &bins] {
            std::fs::create_dir_all(dir).expect("create root");
        }
        let (fence, config) = (control.join("activation.json"), control.join("config.json"));
        std::fs::write(&config, b"{}\n").expect("config");
        Self { _temp: temp, control, runtime, fence, config, bins }
    }

    fn build(&self, version: &'static str) -> Build {
        let broker_bytes = format!("broker of build {version}\n").into_bytes();
        let client_bytes = format!("client of build {version}\n").into_bytes();
        let (broker, client) = (self.bins.join(format!("broker-{version}")), self.bins.join(format!("client-{version}")));
        std::fs::write(&broker, &broker_bytes).expect("broker binary");
        std::fs::write(&client, &client_bytes).expect("client binary");
        Build { version, broker, broker_sha256: sha256_hex(&broker_bytes), client, client_sha256: sha256_hex(&client_bytes), watchdog: None }
    }

    /// A build that also ships `rustright-watchdog`.
    fn build_with_watchdog(&self, version: &'static str) -> Build {
        let mut build = self.build(version);
        let bytes = format!("watchdog of build {version}\n").into_bytes();
        let path = self.bins.join(format!("watchdog-{version}"));
        std::fs::write(&path, &bytes).expect("watchdog binary");
        build.watchdog = Some((path, sha256_hex(&bytes)));
        build
    }

    fn request<'a>(&'a self, build: &'a Build) -> ActivationRequest<'a> {
        ActivationRequest {
            control_root: &self.control,
            runtime_root: &self.runtime,
            fence_path: &self.fence,
            config_path: &self.config,
            version: build.version,
            source_revision: REVISION,
            broker_binary: &build.broker,
            broker_bundle: None,
            broker_sha256: &build.broker_sha256,
            client_binary: &build.client,
            client_sha256: &build.client_sha256,
            watchdog_binary: build.watchdog.as_ref().map(|(path, _)| path.as_path()),
            watchdog_sha256: build.watchdog.as_ref().map(|(_, digest)| digest.as_str()),
            source_tree_clean: true,
            platform: Platform::host(),
            timeout_ms: 10_000,
            rollback: None,
            staged: None,
            restore_prior_on_unreaped: false,
            guard: None,
            keep_previous: false,
        }
    }

    fn live(&self) -> PathBuf {
        self.runtime.join(LIVE_DIR)
    }

    /// Installs `build` through a passing activation and returns the manifest that is now live.
    fn install(&self, build: &Build, service: &RecordingService) -> RuntimeManifest {
        let receipt = activate(&self.request(build), service, &|_: &Path| Ok(())).unwrap_or_else(|error| panic!("the first install must commit: {}", error.message));
        assert_eq!(receipt.fence_state, FENCE_COMMITTED);
        let live = read_manifest(&self.live()).expect("the live manifest");
        assert_eq!(live.version, build.version);
        assert_eq!(live, receipt.runtime.manifest);
        live
    }

    /// The prior runtime serves again: it is at the fixed path, intact, and nothing of the candidate is staged, previous or fence-held.
    fn assert_prior_back(&self, prior: &RuntimeManifest, candidate: &Build) {
        let live = self.live();
        assert_eq!(&read_manifest(&live).expect("the live manifest"), prior, "the fixed path holds the prior runtime again");
        verify_bundle(&live, prior).expect("the prior runtime verifies byte for byte against its own manifest");
        assert_eq!(std::fs::read(live.join(&prior.broker_binary.path)).expect("prior broker"), format!("broker of build {}\n", prior.version).into_bytes());
        assert!(!self.runtime.join(NEXT_DIR).exists(), "the staged candidate is gone from {NEXT_DIR}");
        assert!(!self.runtime.join(PREVIOUS_DIR).exists(), "the swap's displaced copy is not left behind");
        let failed = read_manifest(&self.runtime.join(FAILED_DIR)).expect("the failed candidate is kept for inspection");
        assert_eq!(failed.version, candidate.version, "{FAILED_DIR} holds the candidate, not the prior");
        assert_eq!(fence_state(&self.fence).expect("fence readable"), None, "no activation fence is left to hold the broker down");
    }
}

/// A candidate that fails its health check at the fixed path is rolled back before the service ever starts it, and the prior runtime is what the service
/// starts again.
#[test]
fn a_candidate_failing_its_health_check_is_rolled_back_and_the_old_runtime_serves_again() {
    let host = Host::new();
    let service = RecordingService::new(&host.runtime);
    let prior = host.install(&host.build("1.0.0"), &service);
    let calls_before = service.calls().len();

    let candidate = host.build("2.0.0");
    let probed = std::cell::Cell::new(None::<PathBuf>);
    let health = |dir: &Path| -> Result<(), HealthFailure> {
        // The probe runs at the fixed path, where the candidate now is.
        assert_eq!(dir, host.live(), "the candidate is probed from the fixed path");
        assert_eq!(read_manifest(dir).expect("manifest under probe").version, "2.0.0", "the fixed path holds the candidate while it is probed");
        probed.set(Some(dir.to_path_buf()));
        Err(HealthFailure::from(RkError::new("the candidate failed its health check")))
    };
    let error = *activate(&host.request(&candidate), &service, &health).expect_err("a failed health check fails the activation");

    assert!(probed.take().is_some(), "the health check ran");
    assert!(error.message.contains("the candidate failed its health check"), "{}", error.message);
    assert!(error.unreaped.is_none() && error.unreaped_kept_at.is_none(), "a probe that reaped its tree leaves nothing fenced: {error:?}");
    assert!(!error.runtime_restored, "the caller restarts the service, so the activation does not claim a restart: {error:?}");
    host.assert_prior_back(&prior, &candidate);
    assert_eq!(service.calls().len(), calls_before, "a candidate that failed its probe was never installed or started: {:?}", service.calls());

    // What the cutover does next (`restart_after_failure`): the service starts, and what it starts is the prior runtime.
    service.start().expect("start");
    assert_eq!(service.last_served().as_deref(), Some(prior.content_digest.as_str()), "the broker that starts is the prior runtime");
}

/// A candidate that passes its health check but whose started service does not prove its identity is rolled back through the service: the prior runtime
/// is swapped back, the fence is removed and the service is told to roll back to the prior runtime, which is what it then serves.
#[test]
fn a_started_candidate_that_does_not_prove_its_identity_is_rolled_back_through_the_service() {
    let host = Host::new();
    let service = RecordingService::new(&host.runtime);
    let prior = host.install(&host.build("1.0.0"), &service);
    let calls_before = service.calls().len();

    service.candidate_fails_probe.store(true, Ordering::SeqCst);
    let candidate = host.build("2.0.0");
    let error = *activate(&host.request(&candidate), &service, &|_: &Path| Ok(())).expect_err("an unproven service fails the activation");

    assert!(error.runtime_restored, "the service rolled back to the prior runtime: {error:?}");
    assert!(error.message.starts_with("runtime activation rolled back:") && error.message.contains("did not prove its identity"), "{}", error.message);
    let calls = service.calls();
    assert_eq!(
        calls[calls_before..],
        ["install_definition", "restart_candidate", "probe_candidate", "rollback:runtime"],
        "the candidate was started once, found wanting, and the service was rolled back to the prior runtime"
    );
    host.assert_prior_back(&prior, &candidate);
    assert_eq!(service.last_served().as_deref(), Some(prior.content_digest.as_str()), "the rollback starts the prior runtime");
}

/// A build that ships the watchdog stages it beside the broker and the client, pinned in the manifest and covered by the bundle verification.
#[test]
fn a_build_with_a_watchdog_stages_and_pins_it() {
    let host = Host::new();
    let service = RecordingService::new(&host.runtime);
    let build = host.build_with_watchdog("1.0.0");
    let live = host.install(&build, &service);

    let descriptor = live.watchdog_binary.as_ref().expect("the manifest pins the watchdog");
    assert_eq!(descriptor.path, binary_name(WATCHDOG_STEM, Platform::host()));
    assert_eq!(Some(&descriptor.sha256), build.watchdog.as_ref().map(|(_, digest)| digest), "the manifest pins the digest the operator gave");
    assert_eq!(std::fs::read(host.live().join(&descriptor.path)).expect("staged watchdog"), b"watchdog of build 1.0.0\n");
    verify_bundle(&host.live(), &live).expect("the bundle verifies with the watchdog in it");

    // A pin that does not match the file refuses before anything is swapped in.
    let mut wrong = host.build_with_watchdog("2.0.0");
    wrong.watchdog.as_mut().expect("watchdog").1 = "0".repeat(64);
    let error = *activate(&host.request(&wrong), &service, &|_: &Path| Ok(())).expect_err("a watchdog that is not the pinned bytes is refused");
    assert!(error.message.contains("watchdog binary digest mismatch"), "{}", error.message);
    assert_eq!(read_manifest(&host.live()).expect("live manifest").version, "1.0.0", "the live runtime was not touched");
}

/// A manifest without the watchdog entry (staged before the watchdog was pinned) still reads and verifies, and ships none.
#[test]
fn a_manifest_without_the_watchdog_entry_verifies_and_ships_none() {
    let host = Host::new();
    let service = RecordingService::new(&host.runtime);
    let live = host.install(&host.build("1.0.0"), &service);

    assert!(live.watchdog_binary.is_none(), "no watchdog was given, so none is pinned");
    let text = std::fs::read_to_string(host.live().join(RUNTIME_MANIFEST_FILE)).expect("manifest text");
    assert!(!text.contains("watchdog"), "an absent watchdog is not written: {text}");
    assert!(!host.live().join(binary_name(WATCHDOG_STEM, Platform::host())).exists(), "no watchdog file is staged");
    let parsed: RuntimeManifest = serde_json::from_str(&text).expect("a manifest without the entry parses");
    assert_eq!(parsed, live);
    verify_bundle(&host.live(), &parsed).expect("a runtime without a watchdog verifies");
}

/// The watchdog pin and the binary come together: one without the other is refused, never half-staged.
#[test]
fn a_watchdog_binary_without_its_pin_is_refused() {
    let host = Host::new();
    let service = RecordingService::new(&host.runtime);
    let build = host.build_with_watchdog("1.0.0");
    let mut request = host.request(&build);
    request.watchdog_sha256 = None;
    let error = *activate(&request, &service, &|_: &Path| Ok(())).expect_err("a watchdog without its digest pin is refused");
    assert!(error.message.contains("together or not at all"), "{}", error.message);
    assert!(!host.live().exists(), "nothing was installed");
}
