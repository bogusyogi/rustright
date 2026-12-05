//! Local unsigned-installer development grant.
//! A grant needs an exact repository, Windows, the native MSVC target and a short
//! list of approved commands. Anything malformed or foreign grants nothing.

use std::fs;
use std::path::Path;

use serde_json::Value;

use crate::gitconfig::{github_url_capture, is_origin_section, resolve_in};
use crate::paths::{is_absolute, join, relative};

pub const LOCAL_DEVELOPMENT_FILE: &str = ".rustright-local-development.json";
// legacy RightKit spelling: removed by task L-1
const LEGACY_LOCAL_DEVELOPMENT_FILE: &str = ".rightkit-local-development.json";
const ALLOWED_REPOSITORIES: [&str; 2] = ["Orthic-Labs/Membrane", "Orthic-Labs/legion"];
const WINDOWS_TARGET: &str = "x86_64-pc-windows-msvc";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LocalDevelopmentPolicy {
    pub repository: String,
}

/// The local development policy for `root` on `platform`, if any.
pub fn local_development_policy(root: Option<&str>, platform: &str) -> Option<LocalDevelopmentPolicy> {
    let root = root.filter(|r| !r.is_empty())?;
    if platform != "win32" {
        return None;
    }
    read_grant(root).ok().flatten()
}

/// The grant file's text: the RustRight spelling when that file exists (whatever it holds), else the legacy RightKit spelling.
fn grant_text(root: &str) -> Result<String, ()> {
    match fs::read_to_string(join(&[root, LOCAL_DEVELOPMENT_FILE])) {
        Ok(text) => Ok(text),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => fs::read_to_string(join(&[root, LEGACY_LOCAL_DEVELOPMENT_FILE])).map_err(|_| ()),
        Err(_) => Err(()),
    }
}

fn read_grant(root: &str) -> Result<Option<LocalDevelopmentPolicy>, ()> {
    let text = grant_text(root)?;
    let value: Value = serde_json::from_str(&text).map_err(|_| ())?;
    let Value::Object(policy) = value else {
        return Ok(None);
    };
    if policy.len() != 4 {
        return Ok(None);
    }
    let Some(repository) = policy.get("repository").and_then(Value::as_str) else {
        return Ok(None);
    };
    if !ALLOWED_REPOSITORIES.contains(&repository) {
        return Ok(None);
    }
    let schema_ok = policy.get("schemaVersion").and_then(Value::as_f64) == Some(1.0);
    let platform_ok = policy.get("platform").and_then(Value::as_str) == Some("win32");
    let purpose_ok = policy.get("purpose").and_then(Value::as_str) == Some("unsigned-installer");
    if !(schema_ok && platform_ok && purpose_ok) {
        return Ok(None);
    }
    let git_entry = join(&[root, ".git"]);
    let mut git_dir = git_entry.clone();
    if !fs::metadata(&git_entry).map_err(|_| ())?.is_dir() {
        let pointer_text = fs::read_to_string(&git_entry).map_err(|_| ())?;
        let pointer = pointer_text.lines().filter_map(|line| line.strip_prefix("gitdir:")).map(str::trim).find(|value| !value.is_empty()).ok_or(())?;
        git_dir = resolve_in(root, pointer);
    }
    let commondir = join(&[&git_dir, "commondir"]);
    if Path::new(&commondir).exists() {
        let common = fs::read_to_string(&commondir).map_err(|_| ())?;
        git_dir = resolve_in(&git_dir, common.trim());
    }
    let config = fs::read_to_string(join(&[&git_dir, "config"])).map_err(|_| ())?;
    let mut origin = false;
    for raw in config.lines() {
        let line = raw.trim();
        if line.starts_with('[') {
            origin = is_origin_section(line);
            continue;
        }
        if let Some(capture) = github_url_capture(line) {
            if origin && capture.eq_ignore_ascii_case(repository) {
                return Ok(Some(LocalDevelopmentPolicy { repository: repository.to_string() }));
            }
        }
    }
    Ok(None)
}

/// Inputs to the local-development Cargo permission check.
#[derive(Debug, Clone, Copy)]
pub struct LocalCargoRequest<'a> {
    pub root: Option<&'a str>,
    pub workspace: &'a str,
    pub operation: &'a str,
    pub argv: &'a [String],
    pub nested: bool,
    pub platform: &'a str,
}

/// Whether the local development grant allows this Cargo request.
pub fn local_development_cargo_allowed(request: &LocalCargoRequest) -> bool {
    let Some(policy) = local_development_policy(request.root, request.platform) else {
        return false;
    };
    let argv = request.argv;
    let targets: Vec<Option<&str>> =
        argv.iter().enumerate().filter_map(|(index, arg)| if arg == "--target" { Some(argv.get(index + 1).map(String::as_str)) } else { arg.strip_prefix("--target=").map(Some) }).collect();
    if targets.iter().any(|target| *target != Some(WINDOWS_TARGET)) {
        return false;
    }
    let all_in = |list: &[&str]| argv.iter().all(|arg| list.contains(&arg.as_str()));
    match request.operation {
        "rustup" => return argv.len() == 2 && argv[0] == "target" && argv[1] == "list",
        "rustc" | "rustdoc" => return request.nested || (all_in(&["-vV", "-V", "--version", "--verbose"]) && !argv.is_empty()),
        "cargo" => {}
        _ => return false,
    }
    if argv.len() == 1 && (argv[0] == "-V" || argv[0] == "--version") {
        return true;
    }
    let args: &[String] = if argv.first().map(String::as_str) == Some("--") { &argv[1..] } else { argv };
    let command = args.first().map(String::as_str).unwrap_or("");
    let dependency_maintenance = ["outdated", "upgrade"].contains(&command) || (command == "update" && request.nested);
    let allowed_command = ["check", "build", "test", "metadata", "outdated", "upgrade"].contains(&command) || (command == "update" && request.nested);
    if !allowed_command {
        return false;
    }
    if !dependency_maintenance && command != "metadata" && targets.len() != 1 {
        return false;
    }
    let manifest_arg: Option<&str> = match args.iter().position(|arg| arg == "--manifest-path") {
        Some(index) => args.get(index + 1).map(String::as_str),
        None => args.iter().find_map(|arg| arg.strip_prefix("--manifest-path=")),
    };
    let Ok(manifest) = rustright_core::canonicalize(resolve_in(request.workspace, manifest_arg.unwrap_or("Cargo.toml"))) else {
        return false;
    };
    let Some(root) = request.root else {
        return false;
    };
    let Ok(real_root) = rustright_core::canonicalize(root) else {
        return false;
    };
    let path = relative(&real_root.to_string_lossy(), &manifest.to_string_lossy()).replace('\\', "/");
    let manifests: &[&str] =
        if policy.repository == "Orthic-Labs/legion" { &["engine/Cargo.toml"] } else { &["engine/Cargo.toml", "apps/membrane-tray-windows/Cargo.toml", "apps/membrane-hub/src-tauri/Cargo.toml"] };
    !(is_absolute(&path) || !manifests.contains(&path.as_str()))
}
