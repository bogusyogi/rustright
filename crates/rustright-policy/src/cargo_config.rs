//! Ancestor `.cargo/config` screening: workspace Cargo configuration is rejected and each parsed configuration is validated.
//!
//! The rule is a denylist: aliases, `env`, redirecting `build.*` keys, and
//! uncontrolled target flags are refused; every other key (for example
//! `net.git-fetch-with-cli`) is admitted.

use std::fs;
use std::io;
use std::path::Path;

use toml::Table;

use crate::error::{PolicyError, PolicyResult, RK_CARGO_CONFIG_INVALID, RK_CARGO_CONFIG_UNSUPPORTED};
use crate::paths::{ancestors, is_absolute, join};

pub const DEFAULT_MAX_BYTES: u64 = 64 * 1024;
const FORBIDDEN_BUILD_KEYS: [&str; 9] = ["target", "target-dir", "build-dir", "rustc", "rustdoc", "rustc-wrapper", "rustc-workspace-wrapper", "rustflags", "rustdocflags"];

/// Whether `value` matches `/^link-arg=[A-Za-z0-9_.-]+\.lib$/i`.
fn is_import_library_flag(value: &str) -> bool {
    let Some(body) = crate::gitconfig::strip_prefix_ci(value, "link-arg=") else {
        return false;
    };
    let Some(stem) = body.len().checked_sub(4).and_then(|end| body.get(..end)) else {
        return false;
    };
    let suffix = &body[body.len() - 4..];
    !stem.is_empty() && suffix.eq_ignore_ascii_case(".lib") && stem.chars().all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '.' || c == '-')
}

/// Pairs of `-C` and `link-arg=<name>.lib`.
fn safe_import_library_flags(value: &toml::Value) -> bool {
    let Some(items) = value.as_array() else {
        return false;
    };
    if items.is_empty() || items.len() % 2 != 0 {
        return false;
    }
    items.chunks(2).all(|pair| pair[0].as_str() == Some("-C") && pair[1].as_str().is_some_and(is_import_library_flag))
}

fn unsupported(message: String) -> PolicyError {
    PolicyError::coded(RK_CARGO_CONFIG_UNSUPPORTED, message)
}

/// Validate a parsed TOML Cargo configuration table.
pub fn validate_cargo_configuration(table: &Table, path: &str) -> PolicyResult<()> {
    if table.contains_key("alias") {
        return Err(unsupported(format!("managed Cargo configuration cannot define aliases: {path}")));
    }
    if table.contains_key("env") {
        return Err(unsupported(format!("managed Cargo configuration cannot inject environment variables: {path}")));
    }
    if let Some(build) = table.get("build").and_then(toml::Value::as_table) {
        for key in build.keys() {
            if FORBIDDEN_BUILD_KEYS.contains(&key.to_ascii_lowercase().as_str()) {
                return Err(unsupported(format!("managed Cargo configuration cannot set build.{key}: {path}")));
            }
        }
    }
    if let Some(targets) = table.get("target").and_then(toml::Value::as_table) {
        for (target, value) in targets {
            let Some(entry) = value.as_table() else {
                continue;
            };
            let bad_rustdoc = entry.contains_key("rustdocflags");
            let bad_rustflags = entry.get("rustflags").is_some_and(|flags| !safe_import_library_flags(flags));
            if bad_rustdoc || bad_rustflags {
                return Err(unsupported(format!("managed Cargo configuration cannot set uncontrolled target flags for {target}: {path}")));
            }
        }
    }
    Ok(())
}

/// Every ancestor's `.cargo/config` and
/// `.cargo/config.toml` must be a bounded regular file that parses and validates.
pub fn reject_workspace_cargo_configuration(workspace: &str, max_bytes: u64) -> PolicyResult<()> {
    if !is_absolute(workspace) {
        return Err(PolicyError::plain("absolute directory is required"));
    }
    for directory in ancestors(workspace) {
        for name in ["config", "config.toml"] {
            let candidate = join(&[&directory, ".cargo", name]);
            let metadata = match fs::symlink_metadata(Path::new(&candidate)) {
                Ok(metadata) => metadata,
                Err(error) if error.kind() == io::ErrorKind::NotFound => continue,
                Err(error) => return Err(PolicyError::plain(error.to_string())),
            };
            if !metadata.is_file() || metadata.file_type().is_symlink() || metadata.len() > max_bytes {
                return Err(PolicyError::plain(format!("managed Cargo configuration is not an admissible bounded file: {candidate}")));
            }
            let text = fs::read_to_string(&candidate).map_err(|e| PolicyError::plain(e.to_string()))?;
            let parsed: Table =
                toml::from_str(&text).map_err(|error| PolicyError::coded(RK_CARGO_CONFIG_INVALID, format!("managed Cargo configuration is invalid TOML: {candidate}: {}", error.message())))?;
            validate_cargo_configuration(&parsed, &candidate)?;
        }
    }
    Ok(())
}
