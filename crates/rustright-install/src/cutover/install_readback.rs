//! The install readback taken before the cutover commits (B13, BR3).

use super::*;

/// The control root the installed broker uses: `broker.controlRoot`, else its external root.
pub(super) fn history_control_root(config: &BrokerConfig) -> PathBuf {
    PathBuf::from(config.broker.control_root.clone().unwrap_or_else(|| config.broker.external_root.path.clone()))
}

/// The install readback (B13, BR3), taken BEFORE the cutover commits: once the service runs the candidate (so the shims, the config and the runtime are in
/// place), it re-reads the shims, the config and the runtime identity from disk, compares each with what was intended, then writes the readback record
/// from the on-disk identity and reads that back too. Any difference or failed write is an error, which fails the activation and takes its rollback path;
/// [`InstallReadback::rollback`] then puts the prior readback file back.
pub(super) struct InstallReadback<'a> {
    pub(super) request: &'a CutoverRequest,
    pub(super) shims: &'a ShimSet,
    pub(super) config_bytes: &'a [u8],
    pub(super) manifest: &'a crate::runtime::RuntimeManifest,
    pub(super) control_root: PathBuf,
    pub(super) clock: &'a dyn Clock,
    pub(super) prior: std::cell::RefCell<Option<Option<Vec<u8>>>>,
    pub(super) written: std::cell::RefCell<Option<PathBuf>>,
}

impl InstallReadback<'_> {
    /// `probe_attested`: this is called only from `HookedService::after_probe`, which runs only after
    /// `probe_candidate` proved the started candidate at the fixed path (live PID, runtime identity,
    /// executed runtime path; `cutover::definition.rs` `probe_candidate`, `activation.rs` probe checks).
    /// A failed probe never reaches this call, and the activation rolls back instead.
    pub(super) fn verify_and_write(&self, probe_attested: bool) -> RkResult<()> {
        let live = self.request.runtime_root.join(crate::runtime::LIVE_DIR);
        let on_disk = crate::readback::reread_install(&crate::readback::Intended {
            runtime_dir: &live,
            manifest: self.manifest,
            broker_sha256: &self.request.broker_sha256,
            client_sha256: &self.request.client_sha256,
            watchdog_sha256: self.request.watchdog_sha256.as_deref(),
            shims: self.shims,
            config_path: &self.request.config_path,
            config_bytes: self.config_bytes,
        })?;
        self.prior.borrow_mut().get_or_insert_with(|| crate::readback::capture(&self.control_root));
        let installed = crate::readback::Installed {
            version: &on_disk.version,
            broker_digest: &on_disk.broker_digest,
            content_digest: &on_disk.content_digest,
            broker_sha256: &on_disk.broker_binary.sha256,
            client_sha256: &on_disk.client_binary.sha256,
            entry: on_disk.live_entry.as_deref(),
            attested_probe: probe_attested,
            at_ms: self.clock.now_ms(),
        };
        let path = crate::readback::write_and_verify(&self.control_root, &installed, &crate::readback::signing_host()?)?;
        *self.written.borrow_mut() = Some(path);
        Ok(())
    }

    /// The install failed after the readback was written: the file describes an install that did not happen, so the prior one comes back.
    pub(super) fn rollback(&self) {
        if let Some(prior) = self.prior.borrow_mut().take() {
            crate::readback::restore(&self.control_root, prior.as_deref());
        }
        *self.written.borrow_mut() = None;
    }

    pub(super) fn path(&self) -> Option<PathBuf> {
        self.written.borrow().clone()
    }
}
