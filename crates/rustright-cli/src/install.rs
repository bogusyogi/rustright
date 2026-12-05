//! Agent shim installation as a pure plan.
//!
//! [`plan_shim_install`] returns the files to write and the owned links to
//! remove. It performs no I/O. Nothing
//! is installed by this crate.
//!
//! Behaviour:
//! - The wrappers exec the Rust `rustright` binary in `runtime`.
//!   Windows `.exe` shims are copies of that binary.
//! - The `rustright` client wrapper unsets `RUSTRIGHT_MANAGED_AGENT_SHIM`. Without
//!   that, a `cargo` shim's environment would make `rustright` run as a managed
//!   shim.
//! - POSIX single quotes are escaped as `'\''`.
//! - The manifest field `nodePath` keeps its name for compatibility. It now
//!   holds the runner path.

use rustright_config::paths::{self, Platform};
use rustright_core::{RkError, RkResult};
use serde::Serialize;
use std::collections::BTreeSet;

/// Ownership marker written into every wrapper and the install manifest.
pub const INSTALL_MARKER: &str = "rustright.build-control.agent-shims.install.v1";
/// The marker an install written before the rename carries. It is still read, so an upgrade recognises its own files.
pub const LEGACY_INSTALL_MARKER: &str = "rightkit.build-control.agent-shims.install.v1"; // legacy RightKit spelling: removed by task L-1
/// Name of the ownership manifest inside the shim directory (kept: it is part of the `.rightkit-managed` naming family).
pub const INSTALL_MANIFEST: &str = ".rightkit-managed-agent-shims.json";
/// The binary every wrapper executes.
pub const RUNNER: &str = "rustright";
/// The shim names that also get a native `.exe` on Windows.
pub const NATIVE_WINDOWS_SHIMS: [&str; 4] = ["cargo", "rustc", "rustdoc", "rustup"];
/// The guarantee string the manifest carries.
pub const SHIM_GUARANTEE: &str = "Installed Rust/Cargo shims & rustright resolve the fixed runtime directory, submit digest-bound MANAGED_AGENT v2 requests only, & never spawn a real toolchain.";

/// The client entry written beside the shims: `rustright <build command>|list|status|cancel|attach...`.
/// The client's retired name (`rightkit`, #91) is no longer installed: an upgrade removes the forwarder an
/// earlier install recorded in its manifest, like any other obsolete owned link.
const CLIENT_LINK: &str = "rustright";
const MANAGED_TARGET: &str = "rustright-managed-agent";

/// One entry of the `links` array in `shimManifest`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ShimLink {
    pub name: String,
    pub target: String,
}

/// `shimManifest`: the static description of the shim set.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ShimManifest {
    pub schema: &'static str,
    pub install_root: String,
    pub executable: &'static str,
    pub path_precedence: &'static str,
    pub links: Vec<ShimLink>,
    pub guarantee: &'static str,
}

/// The shim manifest for `install_root`.
pub fn shim_manifest(install_root: &str) -> ShimManifest {
    let mut links: Vec<ShimLink> = crate::shims::INSTALLED_MANAGED_SHIMS.iter().map(|name| ShimLink { name: (*name).to_string(), target: MANAGED_TARGET.to_string() }).collect();
    links.push(ShimLink { name: CLIENT_LINK.to_string(), target: CLIENT_LINK.to_string() });
    ShimManifest { schema: "rustright.build-control.agent-shims.v2", install_root: install_root.to_string(), executable: "rustright", path_precedence: "prepend", links, guarantee: SHIM_GUARANTEE }
}

/// The installed manifest.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct InstalledManifest {
    pub schema: &'static str,
    pub install_root: String,
    pub executable: &'static str,
    pub path_precedence: &'static str,
    pub links: Vec<String>,
    pub guarantee: &'static str,
    pub marker: &'static str,
    pub platform: String,
    pub runtime_current: String,
    pub node_path: String,
}

/// One file the caller must produce.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ShimWrite {
    /// Write `contents` to `name` inside the shim directory, with `mode` on POSIX.
    Text { name: String, contents: String, mode: Option<u32> },
    /// Copy the runner binary at `from` to `name`. Windows native launchers.
    CopyRunner { name: String, from: String },
}

/// Everything an installer must do, in order: remove, write, then write the manifest last.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ShimPlan {
    /// Every link name this install owns, including Windows `.cmd` and `.exe` names.
    pub links: Vec<String>,
    /// Owned names from the previous install that are no longer wanted.
    pub removals: Vec<String>,
    pub writes: Vec<ShimWrite>,
    /// The ownership manifest to write last, pretty JSON with a trailing newline.
    pub manifest_json: String,
}

/// Inputs to [`plan_shim_install`]. Paths must be absolute for `platform`.
#[derive(Debug, Clone, Copy)]
pub struct ShimInstallRequest<'a> {
    /// The platform name: `darwin`, `win32`, or `linux` and others.
    pub platform: &'a str,
    /// The agent-only directory the wrappers go into.
    pub directory: &'a str,
    /// The directory that contains the runner binary: the fixed `<control>/runtime` directory, the same
    /// on every platform (no link is traversed, so RedirectionGuard, 448, cannot refuse it). The field name is kept for the manifest key `runtimeCurrent`.
    pub runtime_current: &'a str,
}

/// POSIX single-quote quoting. Embedded `'` becomes `'\''`.
pub fn shell_quote(value: &str) -> String {
    format!("'{}'", value.replace('\'', "'\\''"))
}

/// `ownedLinkNames` on the parsed previous manifest: the marker and every link name must be valid.
fn owned_link_names(text: &str) -> RkResult<Vec<String>> {
    let invalid = || RkError::new("agent shim directory has invalid ownership manifest");
    let value: serde_json::Value = serde_json::from_str(text.strip_prefix('\u{feff}').unwrap_or(text)).map_err(|_| invalid())?;
    let not_owned = || RkError::new("agent shim directory is not an owned RustRight install");
    let marker = value.get("marker").and_then(serde_json::Value::as_str);
    if marker != Some(INSTALL_MARKER) && marker != Some(LEGACY_INSTALL_MARKER) {
        return Err(not_owned());
    }
    let links = value.get("links").and_then(serde_json::Value::as_array).ok_or_else(not_owned)?;
    links
        .iter()
        .map(|link| match link.as_str() {
            Some(name) if !name.is_empty() && !name.contains(['/', '\\']) => Ok(name.to_string()),
            _ => Err(not_owned()),
        })
        .collect()
}

/// Plans an install. `existing` holds the entry names already in the directory. `previous_manifest`
/// is the text of the ownership manifest when one is present, otherwise `None`.
pub fn plan_shim_install(request: &ShimInstallRequest<'_>, existing: &BTreeSet<String>, previous_manifest: Option<&str>) -> RkResult<ShimPlan> {
    let platform = Platform::from_node(request.platform);
    let windows = platform.is_windows();
    if !paths::is_absolute(platform, request.directory) {
        return Err(RkError::new("agent shim directory must be absolute"));
    }
    if !paths::is_absolute(platform, request.runtime_current) {
        return Err(RkError::new("runtime & node path must be absolute"));
    }
    let target = paths::normalize(platform, request.directory);
    let runtime_current = request.runtime_current.to_string();
    let runner_name = if windows { format!("{RUNNER}.exe") } else { RUNNER.to_string() };
    let runner = paths::join(platform, &runtime_current, &[&runner_name]);
    let manifest = shim_manifest(&target);

    let names: Vec<String> = manifest
        .links
        .iter()
        .flat_map(|link| {
            if windows {
                let mut names = vec![format!("{}.cmd", link.name)];
                if NATIVE_WINDOWS_SHIMS.contains(&link.name.as_str()) {
                    names.push(format!("{}.exe", link.name));
                }
                names
            } else {
                vec![link.name.clone()]
            }
        })
        .collect();

    let prior: Vec<String> = if existing.contains(INSTALL_MANIFEST) {
        let text = previous_manifest.ok_or_else(|| RkError::new("agent shim directory has invalid ownership manifest"))?;
        owned_link_names(text)?
    } else {
        Vec::new()
    };

    // Preflight every collision before any removal or write. Foreign entries stay untouched.
    for name in &names {
        if existing.contains(name) && !prior.contains(name) {
            return Err(RkError::new(format!("refusing to overwrite foreign agent shim: {name}")));
        }
    }
    let removals: Vec<String> = prior.iter().filter(|name| !names.contains(name)).cloned().collect();

    let mut writes = Vec::new();
    if windows {
        for link in &manifest.links {
            // legacy RightKit spelling: removed by task L-1 (the client link also clears RIGHTKIT_MANAGED_AGENT_SHIM)
            let identity = if link.name == CLIENT_LINK {
                "set \"RUSTRIGHT_MANAGED_AGENT_SHIM=\"\r\nset \"RIGHTKIT_MANAGED_AGENT_SHIM=\"\r\n".to_string()
            } else {
                "set \"RUSTRIGHT_MANAGED_AGENT_SHIM=%~n0\"\r\n".to_string()
            };
            let contents = format!("@echo off\r\nrem {INSTALL_MARKER}\r\nsetlocal\r\n{identity}\"{runner}\" %*\r\nexit /b %ERRORLEVEL%\r\n");
            writes.push(ShimWrite::Text { name: format!("{}.cmd", link.name), contents, mode: None });
        }
        for name in NATIVE_WINDOWS_SHIMS {
            writes.push(ShimWrite::CopyRunner { name: format!("{name}.exe"), from: runner.clone() });
        }
    } else {
        let default_endpoint = paths::join(platform, &target, &["..", "broker.sock"]);
        let endpoint_line = if request.platform == "darwin" {
            String::new()
        } else {
            format!("if [ -z \"$RUSTRIGHT_BUILD_BROKER_SOCKET\" ]; then export RUSTRIGHT_BUILD_BROKER_SOCKET={}; fi\n", shell_quote(&default_endpoint))
        };
        for link in &manifest.links {
            // legacy RightKit spelling: removed by task L-1 (the client link also unsets RIGHTKIT_MANAGED_AGENT_SHIM)
            let identity = if link.name == CLIENT_LINK {
                "unset RUSTRIGHT_MANAGED_AGENT_SHIM RIGHTKIT_MANAGED_AGENT_SHIM\n".to_string()
            } else {
                format!("export RUSTRIGHT_MANAGED_AGENT_SHIM={}\n", shell_quote(&link.name))
            };
            let contents = format!("#!/bin/sh\n# {INSTALL_MARKER}\n{endpoint_line}{identity}exec {} \"$@\"\n", shell_quote(&runner));
            writes.push(ShimWrite::Text { name: link.name.clone(), contents, mode: Some(0o755) });
        }
    }

    let installed = InstalledManifest {
        schema: manifest.schema,
        install_root: target,
        executable: manifest.executable,
        path_precedence: manifest.path_precedence,
        links: names.clone(),
        guarantee: manifest.guarantee,
        marker: INSTALL_MARKER,
        platform: request.platform.to_string(),
        runtime_current,
        node_path: runner,
    };
    let manifest_json = format!("{}\n", serde_json::to_string_pretty(&installed).map_err(|error| RkError::new(error.to_string()))?);
    Ok(ShimPlan { links: names, removals, writes, manifest_json })
}

/// Validates a PE image for a native launcher. The error is `native Windows launcher bytes must be a PE image`.
pub fn ensure_pe_image(bytes: &[u8]) -> RkResult<()> {
    if bytes.len() < 2 || bytes[0] != 0x4d || bytes[1] != 0x5a {
        return Err(RkError::new("native Windows launcher bytes must be a PE image"));
    }
    Ok(())
}
