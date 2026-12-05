//! Managed storage root.
//!
//! The mode is explicit, so a workstation with an unmounted drive never silently
//! fills a temp directory. In
//! [`StorageMode::Workstation`] a missing volume is a typed refusal, and no temp
//! path is ever returned. [`StorageMode::Ci`] is chosen deliberately by the
//! caller and keeps the temp fallback.

use crate::managed_roots::env_named;
use crate::paths::{is_absolute, join, normalize, Platform};
use rustright_core::{ErrorCode, RkError, RkResult};
use std::collections::BTreeMap;

/// Which host class the managed storage root is resolved for.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum StorageMode {
    /// A developer workstation. The managed volume must be mounted.
    Workstation,
    /// A CI runner, selected explicitly by the caller. A missing volume falls back to
    /// RUNNER_TEMP, then the system temp directory.
    Ci,
}

/// Everything the resolution reads. Injected so tests run without touching the host.
pub struct StorageRootQuery<'a> {
    pub env: &'a BTreeMap<String, String>,
    pub platform: Platform,
    pub mode: StorageMode,
    /// Reports whether a path exists.
    pub exists: &'a dyn Fn(&str) -> bool,
    /// The system temp directory. Used in CI mode only.
    pub system_temp: &'a str,
}

/// Where a resolved managed storage root came from, so a diagnostic can say whether the client asked for it (environment) or
/// the host's own layout supplied it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum StorageRootSource {
    /// `RUSTRIGHT_MANAGED_ROOT` (or its documented legacy alias): the client's own request.
    Configured,
    /// The workstation volume's fixed folder (macOS and Windows).
    WorkstationVolume,
    /// A Linux or other workstation that named no root: the account's own state directory, `<home>/.local/state/rightkit`.
    AccountStateDir,
    /// CI mode: `RUNNER_TEMP`.
    CiRunnerTemp,
    /// CI mode: the system temp directory.
    CiSystemTemp,
}

impl StorageRootSource {
    /// Stable text for reports.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Configured => "configured-env",
            Self::WorkstationVolume => "workstation-volume",
            Self::AccountStateDir => "account-state-dir",
            Self::CiRunnerTemp => "ci-runner-temp",
            Self::CiSystemTemp => "ci-system-temp",
        }
    }
}

/// The canonical and the legacy spelling of the managed-root override. Both set to different values is a conflicting client
/// environment: resolution keeps its documented precedence (canonical first), and diagnostics report the disagreement.
const MANAGED_ROOT_KEYS: (&str, &str) = ("RUSTRIGHT_MANAGED_ROOT", "RIGHTKIT_MANAGED_ROOT");

/// Describes a client environment that names two different managed roots under the canonical and the legacy spelling, or
/// `None` when it does not. Pure: reads only `env`.
pub fn managed_root_env_conflict(env: &BTreeMap<String, String>) -> Option<String> {
    let (canonical, legacy) = (env_value(env, MANAGED_ROOT_KEYS.0)?, env_value(env, MANAGED_ROOT_KEYS.1)?);
    (canonical != legacy).then(|| format!("{} ({canonical}) and {} ({legacy}) name different roots; the canonical spelling wins", MANAGED_ROOT_KEYS.0, MANAGED_ROOT_KEYS.1))
}

fn env_value<'a>(env: &'a BTreeMap<String, String>, key: &str) -> Option<&'a str> {
    env.get(key).map(String::as_str).filter(|value| !value.is_empty())
}

/// Resolves the managed storage root.
///
/// Order: an explicit root wins in both modes: `RUSTRIGHT_MANAGED_ROOT`, and on Linux and other platforms also `RUSTRIGHT_DATA_ROOT` and
/// `RUSTRIGHT_EXTERNAL_ROOT`, tried in the order `resolve_managed_roots` uses (data, managed, external; each with its legacy
/// spelling). Otherwise, on macOS and Windows the workstation root is used when its volume is mounted. If it is not mounted,
/// workstation mode refuses with [`ErrorCode::ExternalRootUnreadable`], and CI
/// mode falls back to RUNNER_TEMP (when it exists) or the system temp directory.
///
/// Linux and other platforms never depend on the Mac volume (`/Volumes/D`): a workstation that names no root gets the same default
/// `resolve_managed_roots` gives it, `<home>/.local/state/rightkit` (`HOME` from `env`; unknown or relative is a typed
/// refusal, never a relative path). CI mode keeps its temp fallback on every platform.
pub fn managed_storage_root(query: &StorageRootQuery<'_>) -> RkResult<String> {
    managed_storage_root_with_source(query).map(|(root, _)| root)
}

/// [`managed_storage_root`] that also says where the root came from ([`StorageRootSource`]). The choice is identical.
pub fn managed_storage_root_with_source(query: &StorageRootQuery<'_>) -> RkResult<(String, StorageRootSource)> {
    let platform = query.platform;
    // Linux and other platforms also honour the data and external root names, in `resolve_managed_roots` order, so one named root gives one answer.
    let named = if platform == Platform::Other {
        env_named(query.env, "DATA_ROOT").or_else(|| env_named(query.env, "MANAGED_ROOT")).or_else(|| env_named(query.env, "EXTERNAL_ROOT"))
    } else {
        env_named(query.env, "MANAGED_ROOT")
    };
    if let Some(root) = named {
        if !is_absolute(platform, root) {
            return Err(RkError::coded(
                ErrorCode::ConfigInvalid,
                "the named managed root (RUSTRIGHT_MANAGED_ROOT, or on Linux RUSTRIGHT_DATA_ROOT / RUSTRIGHT_EXTERNAL_ROOT) must be an absolute path",
            ));
        }
        return Ok((normalize(platform, root), StorageRootSource::Configured));
    }
    // The broker marks test roots (`cargo test`, `nextest`, `bench`) with RUSTRIGHT_UNDER_TEST=1 so resolvers refuse
    // real per-user folders under test: a test that names no fixture root would write into the real one (rustright#116).
    if query.mode == StorageMode::Workstation && env_named(query.env, "UNDER_TEST") == Some("1") {
        return Err(RkError::coded(
            ErrorCode::ConfigInvalid,
            "refusing the real managed storage root under test (RUSTRIGHT_UNDER_TEST=1): set RUSTRIGHT_MANAGED_ROOT to the test's fixture root (forward it with RUSTRIGHT_FORWARD_ENV and buildRules.forwardTestEnv)",
        ));
    }

    if platform == Platform::Other && query.mode == StorageMode::Workstation {
        // No Mac-volume dependence off Mac and Windows (managed-roots.md rule 1): the account's own state directory, as `resolve_managed_roots` defaults it.
        let home = env_value(query.env, "HOME")
            .filter(|home| is_absolute(platform, home))
            .ok_or_else(|| RkError::coded(ErrorCode::ConfigInvalid, "no managed storage root is named and HOME is not an absolute path; set RUSTRIGHT_MANAGED_ROOT (or RUSTRIGHT_DATA_ROOT)"))?;
        return Ok((join(platform, home, &[".local", "state", "rightkit"]), StorageRootSource::AccountStateDir));
    }

    let (volume, folder) = if platform.is_windows() { (r"D:\", ".rightkit-managed") } else { ("/Volumes/D", ".rightkit-managed") };
    if (query.exists)(volume) {
        return Ok((join(platform, volume, &[folder]), StorageRootSource::WorkstationVolume));
    }

    match query.mode {
        StorageMode::Workstation => Err(RkError::coded(
            ErrorCode::ExternalRootUnreadable,
            format!("managed storage volume {volume} is not mounted; refusing to use temporary storage. Mount the volume or set RUSTRIGHT_MANAGED_ROOT"),
        )),
        StorageMode::Ci => {
            let runner_temp = env_value(query.env, "RUNNER_TEMP").filter(|runner_temp| (query.exists)(runner_temp));
            let source = if runner_temp.is_some() { StorageRootSource::CiRunnerTemp } else { StorageRootSource::CiSystemTemp };
            Ok((join(platform, runner_temp.unwrap_or(query.system_temp), &["rightkit-managed"]), source))
        }
    }
}
