//! Environment sanitisation: request environment capture and normalisation, delegated-compiler
//! capture, broker environment injection, and the managed Rust/Cargo override checks.
//!
//! Inputs are ordered `(key, value)` pairs because a caller's map can carry keys
//! that differ only by case (`CI` and `ci`), and that duplicate must be detected.

use std::collections::BTreeMap;

use crate::error::{PolicyError, PolicyResult};
use crate::paths::normalize;

pub type Environment = BTreeMap<String, String>;

/// Every override the broker must refuse or match.
pub const MANAGED_RUST_ENVIRONMENT_KEYS: &[&str] = &[
    "CARGO_HOME",
    "CARGO_TARGET_DIR",
    "CARGO_BUILD_TARGET",
    "CARGO_BUILD_TARGET_DIR",
    "CARGO_BUILD_BUILD_DIR",
    "CARGO_BUILD_RUSTC",
    "CARGO_BUILD_RUSTDOC",
    "CARGO_BUILD_RUSTC_WRAPPER",
    "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER",
    "CARGO_BUILD_RUSTFLAGS",
    "CARGO_ENCODED_RUSTFLAGS",
    "CARGO_INSTALL_ROOT",
    "RUSTUP_HOME",
    "RUSTC",
    "RUSTDOC",
    "RUSTFLAGS",
    "RUSTDOCFLAGS",
    "RUSTC_WRAPPER",
    "RUSTC_WORKSPACE_WRAPPER",
];

/// The only keys a client may send. RightKit's gate copies this list into the key it remembers a passed Cargo call under
/// (`packages/release/gate/run-calls.mjs`): a name added here must be added there in the same change, or the gate stops remembering calls.
pub const MANAGED_REQUEST_ENVIRONMENT_KEYS: &[&str] =
    &["CI", "CARGO_TERM_COLOR", "NO_COLOR", "RUST_BACKTRACE", "RUST_LOG", "SOURCE_DATE_EPOCH", "TERM", "TZ", "__CF_USER_TEXT_ENCODING", "IPHONEOS_DEPLOYMENT_TARGET", "ANDROID_NDK_HOME", "NDK_HOME"];

/// The one `RUSTDOCFLAGS` value a request may carry (BROKER-CONTRACT, value-pinned `RUSTDOCFLAGS`).
pub const RUSTDOC_DENY_WARNINGS: &str = "-D warnings";

/// Whether a `RUSTDOCFLAGS` value is the one admitted value for a root Cargo `command`: exactly `-D warnings` (surrounding whitespace
/// trimmed, nothing else), on `doc` or `rustdoc`. `-Dwarnings`, `-D warnings --cfg x`, an empty value and any other subcommand are not.
pub fn is_rustdoc_deny_warnings(command: Option<&str>, value: &str) -> bool {
    matches!(command, Some("doc" | "rustdoc")) && value.trim() == RUSTDOC_DENY_WARNINGS
}

/// Splits the admitted `RUSTDOCFLAGS` entries out of a captured environment: the pairs left, and whether an admitted one was removed. An entry
/// that is not admitted stays in the pairs, where the managed-environment check refuses it as `conflicting RUSTDOCFLAGS`.
pub fn take_rustdoc_deny_warnings(pairs: &[(String, String)], command: Option<&str>) -> (Vec<(String, String)>, bool) {
    let mut admitted = false;
    let kept = pairs
        .iter()
        .filter(|(key, value)| {
            let take = key.eq_ignore_ascii_case("RUSTDOCFLAGS") && is_rustdoc_deny_warnings(command, value);
            admitted |= take;
            !take
        })
        .cloned()
        .collect();
    (kept, admitted)
}

/// Whether an environment key is forbidden in a request. `key` must be upper-cased.
pub fn is_forbidden_request_environment(key: &str) -> bool {
    const PREFIXED_EXACT: &[&str] = &[
        "DYLD_INSERT_LIBRARIES",
        "DYLD_LIBRARY_PATH",
        "DYLD_FALLBACK_LIBRARY_PATH",
        "DYLD_FRAMEWORK_PATH",
        "DYLD_FALLBACK_FRAMEWORK_PATH",
        "LD_PRELOAD",
        "LD_LIBRARY_PATH",
        "LD_AUDIT",
        "LD_DEBUG",
        "NODE_OPTIONS",
        "RUSTC",
        "RUSTC_BOOTSTRAP",
        "RUSTC_FORCE_UNSTABLE",
        "RUSTDOC",
        "RUSTC_WRAPPER",
        "RUSTC_WORKSPACE_WRAPPER",
        "RUSTFLAGS",
        "RUSTDOCFLAGS",
        "CARGO_HOME",
        "CARGO_TARGET_DIR",
        "CARGO_BUILD_TARGET",
        "CARGO_BUILD_TARGET_DIR",
        "CARGO_BUILD_BUILD_DIR",
        "CARGO_BUILD_RUSTC",
        "CARGO_BUILD_RUSTDOC",
        "CARGO_BUILD_RUSTC_WRAPPER",
        "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER",
        "CARGO_BUILD_RUSTFLAGS",
        "CARGO_ENCODED_RUSTFLAGS",
        "CARGO_INSTALL_ROOT",
        "CC",
        "CXX",
        "AR",
        "AS",
        "LD",
        "RANLIB",
        "STRIP",
        "OBJC",
        "OBJCXX",
        "LINK",
        "CL",
        "RC",
        "SWIFTC",
        "SDKROOT",
        "DEVELOPER_DIR",
    ];
    if PREFIXED_EXACT.contains(&key) {
        return true;
    }
    if let Some(rest) = key.strip_prefix("CARGO_TARGET_") {
        if ["_LINKER", "_RUNNER", "_RUSTFLAGS"].iter().any(|suffix| rest.len() > suffix.len() && rest.ends_with(suffix)) {
            return true;
        }
    }
    key.strip_prefix("CMAKE_").is_some_and(|rest| !rest.is_empty())
}

/// Redirect environment checks live in `request`; these are the delegated-compiler classes.
pub fn is_delegated_runtime_environment(key: &str) -> bool {
    const EXACT: &[&str] = &["PATH", "HOME", "USER", "LOGNAME", "SHELL", "PWD", "OLDPWD", "SHLVL", "_", "LANG", "TMPDIR", "TMP", "TEMP", "CARGO_MAKEFLAGS", "MAKEFLAGS", "MFLAGS"];
    // legacy RightKit spelling: removed by task L-1
    EXACT.contains(&key) || ["LC_", "RUSTRIGHT_", "RIGHTKIT_", "SCCACHE_"].iter().any(|prefix| key.strip_prefix(prefix).is_some_and(|rest| !rest.is_empty()))
}

pub fn is_delegated_ambient_environment(key: &str) -> bool {
    key.eq_ignore_ascii_case("__CF_USER_TEXT_ENCODING")
}

/// `N.N` or `N.N.N` where each part is `0` or `[1-9]\d?`.
fn is_apple_deployment_target(value: &str) -> bool {
    let parts: Vec<&str> = value.split('.').collect();
    if !(2..=3).contains(&parts.len()) {
        return false;
    }
    parts.iter().all(|part| *part == "0" || (!part.is_empty() && part.len() <= 2 && (b'1'..=b'9').contains(&part.as_bytes()[0]) && part.bytes().all(|b| b.is_ascii_digit())))
}

fn environment_value(key: &str, value: &str, label: &str) -> PolicyResult<String> {
    if value.contains('\0') {
        return Err(PolicyError::plain(format!("{label} {key} must be a string without NUL")));
    }
    Ok(value.to_string())
}

/// Allowlisted keys only, canonical upper-case keys.
///
/// A request that names an NDK root (`ANDROID_NDK_HOME` or `NDK_HOME`, absolute without `..`) may also carry
/// what cargo-ndk sets for the Android triples: `CARGO_TARGET_<TRIPLE>_LINKER`, `CC_<triple>` and `AR_<triple>`
/// as paths under that root, and `RUSTFLAGS` or `CARGO_ENCODED_RUSTFLAGS` made of linker arguments under it.
/// `CC_` and `AR_` keep the case they were sent in: `cc` looks them up by their lower-case triple.
pub fn normalize_request_environment(pairs: &[(String, String)]) -> PolicyResult<Environment> {
    let ndk_root = crate::ndk::ndk_root_from(pairs)?;
    let mut normalized = Environment::new();
    let mut seen = std::collections::BTreeSet::new();
    for (key, value) in pairs {
        if key.is_empty() {
            return Err(PolicyError::plain("request environment key is required"));
        }
        let canonical = key.to_ascii_uppercase();
        let mut name = canonical.clone();
        if let Some(checked) = crate::ndk::android_entry(key, value, ndk_root.as_deref()) {
            let kind = checked.map_err(|reason| PolicyError::plain(format!("request environment cannot set broker-controlled {canonical}: {reason}")))?;
            if matches!(kind, crate::ndk::AndroidKey::Cc | crate::ndk::AndroidKey::Ar) {
                name = key.clone();
            }
        } else {
            if is_forbidden_request_environment(&canonical) {
                return Err(PolicyError::plain(format!("request environment cannot set broker-controlled {canonical}")));
            }
            if !MANAGED_REQUEST_ENVIRONMENT_KEYS.contains(&canonical.as_str()) {
                return Err(PolicyError::plain(format!("request environment key is not allowlisted: {key}")));
            }
        }
        if !seen.insert(canonical.clone()) {
            return Err(PolicyError::plain(format!("request environment has duplicate key: {canonical}")));
        }
        let selected = environment_value(&canonical, value, "request environment")?;
        if canonical == "IPHONEOS_DEPLOYMENT_TARGET" && !is_apple_deployment_target(&selected) {
            return Err(PolicyError::plain("request environment IPHONEOS_DEPLOYMENT_TARGET must be a dotted numeric Apple deployment target"));
        }
        normalized.insert(name, selected);
    }
    Ok(normalized)
}

/// Silently drops everything but the allowlist. cargo-ndk's Android
/// entries are kept only when the same set names an NDK root.
pub fn capture_managed_request_environment(pairs: &[(String, String)]) -> PolicyResult<Environment> {
    let names_ndk_root = pairs.iter().any(|(key, _)| crate::ndk::is_ndk_root_key(key));
    let selected: Vec<(String, String)> = pairs
        .iter()
        .filter(|(key, _)| MANAGED_REQUEST_ENVIRONMENT_KEYS.contains(&key.to_ascii_uppercase().as_str()) || (names_ndk_root && crate::ndk::android_environment_key(key).is_some()))
        .cloned()
        .collect();
    normalize_request_environment(&selected)
}

/// Drops broker-owned keys silently.
pub fn capture_delegated_compiler_environment(pairs: &[(String, String)]) -> PolicyResult<Environment> {
    let mut normalized = Environment::new();
    for (key, value) in pairs {
        let canonical = key.to_ascii_uppercase();
        if is_delegated_ambient_environment(&canonical)
            || is_delegated_runtime_environment(&canonical)
            || crate::request::is_redirect_environment(&canonical)
            || is_forbidden_request_environment(&canonical)
        {
            continue;
        }
        if normalized.contains_key(&canonical) {
            return Err(PolicyError::plain(format!("compiler environment has duplicate key: {canonical}")));
        }
        normalized.insert(canonical.clone(), environment_value(&canonical, value, "compiler environment")?);
    }
    Ok(normalized)
}

/// Rejects broker-owned keys loudly.
pub fn normalize_delegated_compiler_environment(pairs: &[(String, String)]) -> PolicyResult<Environment> {
    let mut normalized = Environment::new();
    for (key, value) in pairs {
        let canonical = key.to_ascii_uppercase();
        if is_delegated_ambient_environment(&canonical) {
            continue;
        }
        if is_delegated_runtime_environment(&canonical) || crate::request::is_redirect_environment(&canonical) || is_forbidden_request_environment(&canonical) {
            return Err(PolicyError::plain(format!("compiler environment cannot set broker-controlled {canonical}")));
        }
        if normalized.contains_key(&canonical) {
            return Err(PolicyError::plain(format!("compiler environment has duplicate key: {canonical}")));
        }
        normalized.insert(canonical.clone(), environment_value(&canonical, value, "compiler environment")?);
    }
    Ok(normalized)
}

/// Broker-owned runtime values always win.
/// `normalize` is applied to the request side first (e.g. the request or delegated normaliser).
pub fn inject_broker_environment<F>(request: &[(String, String)], runtime: &[(String, String)], normalize: F) -> PolicyResult<Environment>
where
    F: Fn(&[(String, String)]) -> PolicyResult<Environment>,
{
    let mut injected = normalize(request)?;
    let mut runtime_keys = std::collections::BTreeSet::new();
    for (key, value) in runtime {
        if key.is_empty() {
            return Err(PolicyError::plain("runtime environment key is required"));
        }
        let canonical = key.to_ascii_uppercase();
        if !runtime_keys.insert(canonical.clone()) {
            return Err(PolicyError::plain(format!("runtime environment has duplicate key: {canonical}")));
        }
        injected.retain(|existing, _| existing.to_ascii_uppercase() != canonical);
        injected.insert(key.clone(), environment_value(&canonical, value, "runtime environment")?);
    }
    Ok(injected)
}

/// Keeps only the controlled Rust/Cargo keys, original case.
pub fn capture_managed_rust_environment(pairs: &[(String, String)]) -> Environment {
    pairs.iter().filter(|(key, _)| MANAGED_RUST_ENVIRONMENT_KEYS.contains(&key.to_ascii_uppercase().as_str())).map(|(key, value)| (key.clone(), value.clone())).collect()
}

/// Each observed controlled key must match the
/// broker's expected value (path-normalised, key compared case-insensitively).
pub fn validate_managed_rust_environment(observed: &[(String, String)], allowed: &[(String, String)]) -> PolicyResult<Environment> {
    let captured = capture_managed_rust_environment(observed);
    for (key, value) in &captured {
        let upper = key.to_ascii_uppercase();
        let expected = allowed.iter().find(|(candidate, _)| candidate.to_ascii_uppercase() == upper).map(|(_, v)| v);
        let matches = expected.is_some_and(|expected| normalize(expected) == normalize(value));
        if !matches {
            return Err(PolicyError::plain(format!("managed agent request has conflicting {key}")));
        }
    }
    Ok(captured)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_client_cannot_send_tauri_config_the_broker_alone_sets_it_on_cross_checks() {
        // GB-112: refused on a request, dropped by the client's own capture, so no client can switch a host build's helpers off.
        let pairs = vec![("TAURI_CONFIG".to_owned(), r#"{"bundle":{"externalBin":[]}}"#.to_owned())];
        assert!(normalize_request_environment(&pairs).unwrap_err().to_string().contains("not allowlisted"));
        assert!(capture_managed_request_environment(&pairs).unwrap().is_empty());
    }

    #[test]
    fn the_exact_value_is_admitted_on_doc_and_rustdoc() {
        for command in ["doc", "rustdoc"] {
            assert!(is_rustdoc_deny_warnings(Some(command), "-D warnings"), "{command}");
            assert!(is_rustdoc_deny_warnings(Some(command), " -D warnings\n"), "{command}: surrounding whitespace");
        }
    }

    #[test]
    fn other_values_and_subcommands_are_refused() {
        for value in ["-D warnings --cfg x", "-Dwarnings", "", " ", "-D  warnings", "-D warnings -D warnings", "-D warnings;"] {
            assert!(!is_rustdoc_deny_warnings(Some("doc"), value), "{value:?}");
        }
        for command in [None, Some("build"), Some("check"), Some("test"), Some("clippy"), Some("docs")] {
            assert!(!is_rustdoc_deny_warnings(command, "-D warnings"), "{command:?}");
        }
    }

    #[test]
    fn take_removes_only_the_admitted_entry() {
        let pairs = vec![("RUSTDOCFLAGS".to_owned(), "-D warnings".to_owned()), ("RUSTFLAGS".to_owned(), "-D warnings".to_owned())];
        let (kept, admitted) = take_rustdoc_deny_warnings(&pairs, Some("doc"));
        assert!(admitted);
        assert_eq!(kept, vec![("RUSTFLAGS".to_owned(), "-D warnings".to_owned())]);
        let (kept, admitted) = take_rustdoc_deny_warnings(&pairs, Some("build"));
        assert!(!admitted);
        assert_eq!(kept, pairs, "another subcommand leaves the entry for the managed check to refuse");
        let wrong = vec![("rustdocflags".to_owned(), "-D warnings --cfg x".to_owned())];
        let (kept, admitted) = take_rustdoc_deny_warnings(&wrong, Some("rustdoc"));
        assert!(!admitted);
        assert_eq!(kept, wrong);
        let error = validate_managed_rust_environment(&kept, &[]).expect_err("conflicting");
        assert!(error.to_string().contains("conflicting"), "{error}");
    }
}
