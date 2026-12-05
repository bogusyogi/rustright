//! Managed toolchain identity and target-std inventory.
//! Process execution is injected so the policy stays pure and testable.

use std::path::Path;

use crate::error::{PolicyError, PolicyResult, RK_TARGET_INVENTORY_UNAVAILABLE, RK_TARGET_STD_UNAVAILABLE, RK_TOOLCHAIN_IDENTITY_MISMATCH, RK_TOOLCHAIN_IDENTITY_UNAVAILABLE};

/// Split `<major>.<minor>.<patch>-<host>` (`\d+\.\d+\.\d+-.+`).
fn split_version(value: &str) -> Option<(&str, &str)> {
    let dash = value.find('-')?;
    let (version, host) = (&value[..dash], &value[dash + 1..]);
    if host.is_empty() {
        return None;
    }
    let parts: Vec<&str> = version.split('.').collect();
    let numeric = parts.len() == 3 && parts.iter().all(|p| !p.is_empty() && p.bytes().all(|b| b.is_ascii_digit()));
    if numeric {
        Some((version, host))
    } else {
        None
    }
}

/// Strips a namespace-only `stable-` prefix.
pub fn rustup_toolchain_selector(pinned_toolchain: &str) -> PolicyResult<String> {
    if pinned_toolchain.is_empty() {
        return Err(PolicyError::plain("pinned broker toolchain is required"));
    }
    if let Some(rest) = pinned_toolchain.strip_prefix("stable-") {
        if split_version(rest).is_some() {
            return Ok(rest.to_string());
        }
    }
    Ok(pinned_toolchain.to_string())
}

/// The `release:` / `host:` capture from `rustc -vV` output.
fn labelled_line(text: &str, label: &str) -> Option<String> {
    text.lines().find_map(|line| {
        let line = line.strip_suffix('\r').unwrap_or(line);
        let rest = line.strip_prefix(label)?.trim_start();
        if rest.is_empty() {
            None
        } else {
            Some(rest.to_string())
        }
    })
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CompilerIdentity {
    pub release: Option<String>,
    pub host: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TargetStdEvidence {
    pub target: String,
    pub pinned_toolchain: String,
    pub toolchain: String,
    pub rustup_home: String,
    pub compiler: CompilerIdentity,
    pub available: bool,
}

pub struct TargetStdRequest<'a> {
    pub rustup_path: &'a Path,
    pub rustup_home: &'a str,
    pub pinned_toolchain: &'a str,
    pub target: &'a str,
}

/// Inspect the managed target-std inventory for a request.
/// `run` executes `rustup` with arguments and `RUSTUP_HOME`; it returns stdout or an error message.
pub fn inspect_managed_target_std(request: &TargetStdRequest, run: impl Fn(&Path, &[&str], &str) -> Result<String, String>) -> PolicyResult<TargetStdEvidence> {
    if request.rustup_path.as_os_str().is_empty() || request.rustup_home.is_empty() || request.pinned_toolchain.is_empty() || request.target.is_empty() {
        return Err(PolicyError::plain("rustup path, managed Rustup home, pinned toolchain, & target are required"));
    }
    let toolchain = rustup_toolchain_selector(request.pinned_toolchain)?;
    let compiler_text = run(request.rustup_path, &["run", &toolchain, "rustc", "-vV"], request.rustup_home)
        .map_err(|_| PolicyError::coded(RK_TOOLCHAIN_IDENTITY_UNAVAILABLE, format!("managed pinned compiler identity is unavailable: {toolchain}")))?;
    let compiler_text = compiler_text.trim().to_string();
    let release = labelled_line(&compiler_text, "release:");
    let host = labelled_line(&compiler_text, "host:");
    if let Some((expected_release, expected_host)) = split_version(&toolchain) {
        if release.as_deref() != Some(expected_release) || host.as_deref() != Some(expected_host) {
            return Err(PolicyError::coded(RK_TOOLCHAIN_IDENTITY_MISMATCH, format!("managed pinned compiler identity mismatch: {toolchain}")));
        }
    }
    let inventory = run(request.rustup_path, &["target", "list", "--installed", "--toolchain", &toolchain], request.rustup_home)
        .map_err(|_| PolicyError::coded(RK_TARGET_INVENTORY_UNAVAILABLE, format!("managed target inventory is unavailable: {toolchain}")))?;
    let available = inventory.split(['\n', '\r']).map(str::trim).any(|installed| !installed.is_empty() && installed == request.target);
    Ok(TargetStdEvidence {
        target: request.target.to_string(),
        pinned_toolchain: request.pinned_toolchain.to_string(),
        toolchain,
        rustup_home: request.rustup_home.to_string(),
        compiler: CompilerIdentity { release, host },
        available,
    })
}

/// Require the managed target-std evidence to be available.
pub fn require_managed_target_std(evidence: &TargetStdEvidence) -> PolicyResult<&TargetStdEvidence> {
    if !evidence.available {
        return Err(PolicyError::coded(RK_TARGET_STD_UNAVAILABLE, format!("managed Rust target std is unavailable: {} ({})", evidence.target, evidence.toolchain)));
    }
    Ok(evidence)
}
