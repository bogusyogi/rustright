//! Stages of `normalize`: the attestation check, the target and the queue priority. A child of `service` so it reaches `Inner`.

use super::*;

impl Inner {
    /// Attested requests (`docs/contracts/attested-runs.md`): refused up front unless they can be honoured.
    pub(super) fn check_attestation_request(&self, agent: &ManagedAgentRequest) -> RkResult<()> {
        if let Some(attestation) = &agent.attestation {
            if agent.execution.is_some() {
                return Err(coded("RK_ATTESTATION_INVALID", "only a root request can be attested"));
            }
            attestation.check_shape().map_err(|message| coded("RK_ATTESTATION_INVALID", message))?;
            // Only shims whose rewrites are recorded as transformations can be attested; root rustc/rustdoc
            // normalisation is not, so they are refused rather than signed with an incomplete record.
            if !matches!(agent.shim.as_str(), "cargo" | "adapter") {
                return Err(coded("RK_ATTESTATION_INVALID", format!("shim {} cannot be attested; use cargo or an adapter", agent.shim)));
            }
            if self.attestation_key.is_none() {
                return Err(coded("RK_ATTESTATION_UNAVAILABLE", "this broker holds no attestation key"));
            }
        }
        Ok(())
    }

    /// The Rust targets a request builds for: its own (several only for `cargo check`/`cargo clippy`), `rustup target add`'s, or the host default.
    /// Each must be registered, and a cross target only checks. Empty when the request has no Rust target (an adapter, a cargo-ndk root).
    pub(super) fn resolve_targets(&self, agent: &ManagedAgentRequest, argv: &[String], adapter_absent: bool, ndk_root_job: bool) -> RkResult<Vec<String>> {
        if ndk_root_job {
            // cargo-ndk pins no single Rust target.
            return Ok(Vec::new());
        }
        let mut targets = compilation_targets(&agent.shim, argv)?;
        if !adapter_absent {
            // An adapter has no Rust target.
            return Ok(Vec::new());
        }
        if targets.is_empty() {
            if let Some(single) = (agent.shim == "rustup" && argv.len() == 3 && argv[0] == "target" && argv[1] == "add").then(|| argv[2].clone()).or_else(|| self.config.defaults.target_triple.clone())
            {
                targets.push(single);
            }
        }
        let allowed = self.config.defaults.target_triples.clone().or_else(|| self.config.defaults.target_triple.clone().map(|t| vec![t])).unwrap_or_default();
        for triple in &targets {
            // The two Android targets of Orthic-Labs/rustright#8 are always registered; every other target is the
            // host's own list.
            if !allowed.contains(triple) && !rustright_policy::ndk::is_android_triple(triple) {
                return Err(coded("RK_TARGET_NOT_REGISTERED", format!("managed Rust target must be registered by broker: {triple}")));
            }
            // Host target only (L12): a target that is not this host's own is refused, whatever the subcommand.
            // No broker receipt may name a non-host target.
            if let Some(native) = self.config.defaults.target_triple.as_deref() {
                if triple != native {
                    return Err(coded("RK_TARGET_NOT_HOST", format!("{triple}: not this host's target ({native}); non-host targets are refused")));
                }
            }
        }
        Ok(targets)
    }

    /// The priority a job queues at: the request's own, then its scheduler tier, then the owner's standing promotion of the repository (#103).
    /// Returns the priority, the repository's origin and the tier.
    pub(super) fn queue_priority(&self, agent: &ManagedAgentRequest, workspace: &str, root: bool) -> (&'static str, Option<String>, Option<u8>) {
        let priority = match agent.priority {
            Some(BuildPriority::Installer) => "INSTALLER",
            Some(BuildPriority::Interactive) => "INTERACTIVE",
            _ => "BATCH",
        };
        // Priority tiers order queued work: tier 1 FIRST, other configured tiers SECOND.
        // Running jobs finish; every admission still waits for resources.
        let origin = rustright_policy::build_rules::repository_of(Path::new(workspace)).and_then(|r| r.origin);
        let tier = self.config.scheduler.tier_of(origin.as_deref());
        let priority = match tier {
            Some(1) => "FIRST",
            Some(_) => "SECOND",
            None => priority,
        };
        // The owner's standing promotion of this repository (#103) moves its root jobs to the top of the queue.
        let promoted = if root { self.repo_promotion(origin.as_deref(), self.now()) } else { None };
        let priority = if promoted.is_some() { "FIRST" } else { priority };
        (priority, origin, tier)
    }
}
