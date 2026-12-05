//! Deterministic external roots and the local-output name policy.

use crate::error::{PolicyError, PolicyResult};
use crate::paths::{is_absolute, join, normalize, path_escapes_root};
use crate::request::Profile;

// legacy RightKit spelling (`.rightkit-build`): removed by task L-1
pub const FORBIDDEN_OUTPUT_NAMES: [&str; 9] = ["target", ".cargo-target", ".build", "build", "build-output", "CMakeFiles", ".pnpm-store", ".rightkit-build", "DerivedData"];
pub const SKIPPED_DIRECTORY_NAMES: [&str; 6] = [".git", "node_modules", "vendor", "third_party", "deps", "Pods"];
pub const LOCAL_OUTPUT_REASON: &str = "managed-agent payloads must use deterministic external roots";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ExternalRootInput {
    pub external_root: String,
    pub repository_identity: String,
    pub toolchain: String,
    pub target: String,
    /// Defaults to `development`.
    pub build_profile: String,
    /// Defaults to `MANAGED_AGENT`.
    pub policy_profile: Profile,
}

impl ExternalRootInput {
    pub fn new(external_root: &str, repository_identity: &str, toolchain: &str, target: &str) -> Self {
        Self {
            external_root: external_root.into(),
            repository_identity: repository_identity.into(),
            toolchain: toolchain.into(),
            target: target.into(),
            build_profile: "development".into(),
            policy_profile: Profile::ManagedAgent,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ExternalRoots {
    pub namespace: String,
    pub policy_profile: Profile,
    pub build_profile: String,
    pub root: String,
    pub cargo_home: String,
    pub compiler_cache: String,
    pub targets: String,
    pub build: String,
    pub temp: String,
}

/// Deterministic external roots. Target and Cargo profile stay out of the namespace on purpose:
/// Cargo separates them inside one CARGO_TARGET_DIR.
pub fn external_roots(input: &ExternalRootInput) -> PolicyResult<ExternalRoots> {
    if !is_absolute(&input.external_root) {
        return Err(PolicyError::plain("external root must be absolute"));
    }
    if [&input.repository_identity, &input.toolchain, &input.target, &input.build_profile].iter().any(|v| v.is_empty()) {
        return Err(PolicyError::plain("repository identity, toolchain, target, & build profile are required"));
    }
    let leaf = rustright_core::layout::build_leaf(std::path::Path::new(&input.external_root));
    let base = join(&[&normalize(&input.external_root), leaf]);
    let digest = rustright_core::sha256_hex(serde_json::to_string(&(&input.repository_identity, &input.toolchain)).unwrap_or_default().as_bytes());
    let namespace = digest[..16].to_string();
    let global_root = join(&[&base, "global"]);
    let root = join(&[&base, "workspaces", &namespace]);
    let contained = |path: String| -> PolicyResult<String> {
        if path_escapes_root(&base, &path) {
            return Err(PolicyError::plain("external roots must remain contained"));
        }
        Ok(path)
    };
    Ok(ExternalRoots {
        namespace: namespace.clone(),
        policy_profile: input.policy_profile,
        build_profile: input.build_profile.clone(),
        root: contained(root.clone())?,
        cargo_home: contained(join(&[&global_root, "cargo-home"]))?,
        compiler_cache: contained(join(&[&global_root, "compiler-cache"]))?,
        targets: contained(join(&[&root, "targets"]))?,
        build: contained(join(&[&root, "build"]))?,
        temp: contained(join(&[&base, "tmp", &namespace[..16]]))?,
    })
}

/// Whether a workspace-relative `/`-separated path is a forbidden output.
pub fn is_forbidden_output(relative_path: &str) -> bool {
    let segments: Vec<&str> = relative_path.split('/').collect();
    let name = segments[segments.len() - 1];
    if FORBIDDEN_OUTPUT_NAMES.contains(&name) || is_cmake_build_name(name) {
        return true;
    }
    let parent = if segments.len() >= 2 { Some(segments[segments.len() - 2]) } else { None };
    if parent == Some(".cache") && name.to_ascii_lowercase().contains("target") {
        return true;
    }
    parent == Some(".right-release") && name == "cache"
}

/// Whether `name` matches `/^cmake-build-[^/]+$/i`.
pub fn is_cmake_build_name(name: &str) -> bool {
    match name.get(..12) {
        Some(prefix) if prefix.eq_ignore_ascii_case("cmake-build-") => name.len() > 12,
        _ => false,
    }
}

/// Names that must never appear as local payload roots.
pub fn scan_forbidden_local_outputs(names: &[&str]) -> Vec<String> {
    names.iter().filter(|name| FORBIDDEN_OUTPUT_NAMES.contains(name) || is_cmake_build_name(name)).map(|name| name.to_string()).collect()
}
