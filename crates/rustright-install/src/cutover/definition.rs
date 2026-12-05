//! The service definition and agent shims a cutover rewrites, and the service wrapper that runs the rewrite.

use super::*;

/// The service-definition files a cutover may rewrite: the plist on macOS, the launcher and task
/// XML on Windows.
pub(super) fn definition_files(request: &CutoverRequest) -> Vec<PathBuf> {
    if request.platform == Platform::Windows {
        vec![request.control_root.join(crate::task::LAUNCHER_FILE), request.control_root.join(crate::task::TASK_XML_FILE)]
    } else {
        request.plist.iter().cloned().collect()
    }
}

/// Runs after the swap and before the restart: the macOS plist names the Rust broker at the fixed
/// path, and the Rust agent shims replace the Node ones. (Windows writes its launcher and task XML
/// in `Service::install_definition`, which runs right after this.) The path never changes between
/// cutovers, so on a host already on the fixed layout the rewrite is a no-op.
pub(super) fn write_definition_and_shims(request: &CutoverRequest) -> RkResult<()> {
    if request.platform != Platform::Windows {
        if let (Some(plist), Some(current)) = (&request.plist, &request.plist_contents) {
            let broker = live_broker_path(&request.runtime_root, request.platform, request.broker_bundle.is_some()).to_string_lossy().into_owned();
            let path_env = plist_env_path(current).unwrap_or_else(|| DEFAULT_SERVICE_PATH.to_owned());
            let label = request.label.as_deref().unwrap_or_default();
            let next = render_plist(label, &broker, &request.config_path.to_string_lossy(), &path_env);
            if next != *current {
                crate::fsutil::write_atomic(plist, next.as_bytes(), 0o644, request.platform)?;
            }
        }
    }
    shim_plan(request)?.apply(request.platform)
}

/// The agent shim plan of this request: the shims and `rustright` in `agent_bin`, all naming the live runtime at
/// `<runtime_root>/runtime`, with a retired `rightkit` forwarder the previous install recorded removed from it; and,
/// when the data root's `agent-bin` is another directory (the PATH entry other tools share), the `rustright` entry there
/// too, and the removal of a `rightkit` forwarder that carries the install marker. Nothing else in that directory is
/// ever written or removed (`right-ctl` and the rest stay as they are).
pub fn shim_plan(request: &CutoverRequest) -> RkResult<ShimSet> {
    let data_agent_bin = request.data_root.join("agent-bin");
    plan_with_client_entries(request.platform, &request.agent_bin, &request.runtime_root, Some(&data_agent_bin))
}

/// Wraps a service so the definition and shim rewrite runs just before `install_definition`.
pub(super) struct HookedService<'a> {
    pub(super) inner: &'a dyn Service,
    pub(super) before_install: &'a dyn Fn() -> RkResult<()>,
    /// Runs once the started candidate was re-proved and before the activation commits: an error fails the activation, which rolls back.
    pub(super) after_probe: Option<&'a dyn Fn() -> RkResult<()>>,
}

impl Service for HookedService<'_> {
    fn domain_available(&self) -> RkResult<bool> {
        self.inner.domain_available()
    }
    fn stop(&self) -> RkResult<StopProof> {
        self.inner.stop()
    }
    fn start(&self) -> RkResult<()> {
        self.inner.start()
    }
    fn install_definition(&self) -> RkResult<()> {
        (self.before_install)()?;
        self.inner.install_definition()
    }
    fn restart_candidate(&self, candidate: &ActivationCandidate, timeout_ms: u64) -> RkResult<ServiceInstance> {
        self.inner.restart_candidate(candidate, timeout_ms)
    }
    fn probe_candidate(&self, candidate: &ActivationCandidate, restart: &ServiceInstance, timeout_ms: u64) -> RkResult<ServiceInstance> {
        let instance = self.inner.probe_candidate(candidate, restart, timeout_ms)?;
        if let Some(after_probe) = self.after_probe {
            after_probe()?;
        }
        Ok(instance)
    }
    fn process_state(&self, pid: i64, runtime_dir: &Path) -> RkResult<ProcessState> {
        self.inner.process_state(pid, runtime_dir)
    }
    fn rollback(&self, prior: Option<&str>, timeout_ms: u64) -> RkResult<RollbackOutcome> {
        self.inner.rollback(prior, timeout_ms)
    }
}

/// Service entry used by this cutover; activation never selects an alternating entry.
pub fn entry_name(request: &CutoverRequest) -> Option<&str> {
    if request.platform == Platform::Windows {
        request.task_name.as_deref()
    } else {
        request.label.as_deref()
    }
}
