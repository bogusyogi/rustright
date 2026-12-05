//! The app list (`parity/apps.*.json`) and clean checkouts of each app in a lab.
//!
//! The live repository is only read. [`checkout_app`] clones it with
//! `--shared` into the lab and checks out the live `HEAD` commit. Uncommitted
//! changes in the live repository are not built, because the checkout is a
//! commit, not a working tree. The clone shares objects with the live repository,
//! so the live repository must keep its object store.

use crate::lab::Lab;
use rustright_config::strip_bom;
use rustright_core::{RkError, RkResult};
use serde::{Deserialize, Serialize};
use std::fs;
use std::path::{Component, Path, PathBuf};
use std::process::Command;

/// Schema string of an apps file.
pub const APPS_SCHEMA: &str = "rustright.parity.apps.v1";

/// One Cargo workspace the parity suite builds.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AppSpec {
    /// Short name. It is also the checkout directory name.
    pub name: String,
    /// The live repository, read but never modified.
    pub repo: PathBuf,
    /// Cargo workspace directory, relative to the repository root (`.` for the root).
    pub workspace: String,
    /// Arguments for the real build, for example `["build", "--locked"]`.
    pub args: Vec<String>,
    /// Commit every checkout in one run uses, resolved once at run start so a
    /// commit landing mid-run cannot make two brokers build different trees.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pinned_head: Option<String>,
    /// Untracked build inputs (relative to the repo root) copied from the live
    /// checkout into the lab clone, e.g. prebuilt Tauri sidecars that are
    /// generated and git-ignored. Read-only on the live side.
    #[serde(default, rename = "copyUntracked", skip_serializing_if = "Vec::is_empty")]
    pub copy_untracked: Vec<String>,
}

/// Resolves each app's live HEAD once and pins it for the whole run.
pub fn pin_heads(apps: &mut [AppSpec]) -> RkResult<()> {
    for app in apps.iter_mut() {
        if app.pinned_head.is_none() {
            app.pinned_head = Some(live_head(&app.repo)?);
        }
    }
    Ok(())
}

impl AppSpec {
    /// The Cargo workspace directory inside a checkout made by [`checkout_app`].
    pub fn workspace_in(&self, checkout: &Path) -> PathBuf {
        checkout.join(&self.workspace)
    }
}

#[derive(Deserialize)]
struct AppsFile {
    schema: String,
    apps: Vec<AppSpec>,
}

/// Loads and validates an apps file. Names must be safe path components and
/// workspaces must be relative paths without `..`.
pub fn load_apps(path: &Path) -> RkResult<Vec<AppSpec>> {
    let text = fs::read_to_string(path).map_err(|error| RkError::new(format!("cannot read apps file {}: {error}", path.display())))?;
    let file: AppsFile = serde_json::from_str(strip_bom(&text)).map_err(|error| RkError::new(format!("invalid apps file: {error}")))?;
    if file.schema != APPS_SCHEMA {
        return Err(RkError::new(format!("apps file schema must be {APPS_SCHEMA}")));
    }
    for app in &file.apps {
        validate_app(app)?;
    }
    Ok(file.apps)
}

/// Checks an app's name and workspace. Names must be safe path components.
pub fn validate_app(app: &AppSpec) -> RkResult<()> {
    let name_ok = !app.name.is_empty() && app.name != "." && app.name != ".." && app.name.bytes().all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'_' || byte == b'.');
    if !name_ok {
        return Err(RkError::new(format!("invalid app name: {:?}", app.name)));
    }
    let workspace_ok = Path::new(&app.workspace).components().all(|part| matches!(part, Component::Normal(_) | Component::CurDir));
    if !workspace_ok {
        return Err(RkError::new(format!("app {} has an invalid workspace: {:?}", app.name, app.workspace)));
    }
    Ok(())
}

/// Keeps the apps named in `only`, in their existing order. An empty `only`
/// keeps every app. A name that matches no app is an error.
pub fn select_apps(apps: Vec<AppSpec>, only: &[String]) -> RkResult<Vec<AppSpec>> {
    if only.is_empty() {
        return Ok(apps);
    }
    for wanted in only {
        if !apps.iter().any(|app| &app.name == wanted) {
            return Err(RkError::new(format!("--only names an app that was not found: {wanted}")));
        }
    }
    Ok(apps.into_iter().filter(|app| only.iter().any(|wanted| wanted == &app.name)).collect())
}

/// The commit `HEAD` of the repository at `repo`. Read-only.
pub fn live_head(repo: &Path) -> RkResult<String> {
    let mut command = Command::new("git");
    command.arg("-C").arg(repo).args(["rev-parse", "HEAD"]);
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| RkError::new(format!("cannot run git: {error}")))?;
    if !output.status.success() {
        return Err(RkError::new(format!("git rev-parse failed in {}: {}", repo.display(), String::from_utf8_lossy(&output.stderr).trim())));
    }
    let sha = String::from_utf8_lossy(&output.stdout).trim().to_string();
    let hex = sha.len() >= 40 && sha.len() <= 64 && sha.bytes().all(|byte| byte.is_ascii_hexdigit());
    if !hex {
        return Err(RkError::new(format!("git returned an invalid commit id: {sha:?}")));
    }
    Ok(sha)
}

/// Clones `app.repo` into `<lab>/src/<name>` and checks out the live `HEAD`
/// commit. Returns the checkout root. Use [`AppSpec::workspace_in`] for the
/// Cargo workspace inside it.
///
/// Fails if the checkout directory already exists, so an earlier build is never
/// reused by accident.
pub fn checkout_app(app: &AppSpec, lab: &Lab) -> RkResult<PathBuf> {
    validate_app(app)?;
    let head = match &app.pinned_head {
        Some(head) => head.clone(),
        None => live_head(&app.repo)?,
    };
    fs::create_dir_all(lab.src_dir()).map_err(|error| RkError::new(format!("cannot create {}: {error}", lab.src_dir().display())))?;
    let destination = lab.src_dir().join(&app.name);
    if destination.exists() {
        return Err(RkError::new(format!("checkout already exists: {}", destination.display())));
    }
    let repo = path_str(&app.repo)?;
    let dest = path_str(&destination)?;
    // Byte-exact checkout: a host-level core.autocrlf must not rewrite line endings the commit pins.
    run_git(&["clone", "--shared", "--quiet", "--no-checkout", "-c", "core.autocrlf=false", "-c", "core.eol=lf", repo, dest])?;
    run_git(&["-C", dest, "checkout", "--quiet", head.as_str()])?;
    for relative in &app.copy_untracked {
        if relative.is_empty() || Path::new(relative).is_absolute() || relative.split(['/', '\\']).any(|part| part == "..") {
            return Err(RkError::new(format!("copyUntracked entry must be a relative path inside the repo: {relative:?}")));
        }
        copy_tree(&app.repo.join(relative), &destination.join(relative))?;
    }
    Ok(destination)
}

/// Copies a file or directory tree (no symlink following).
fn copy_tree(from: &Path, to: &Path) -> RkResult<()> {
    let meta = fs::symlink_metadata(from).map_err(|error| RkError::new(format!("cannot read {}: {error}", from.display())))?;
    if meta.is_dir() {
        fs::create_dir_all(to).map_err(|error| RkError::new(format!("cannot create {}: {error}", to.display())))?;
        for entry in fs::read_dir(from).map_err(|error| RkError::new(format!("cannot list {}: {error}", from.display())))? {
            let entry = entry.map_err(|error| RkError::new(error.to_string()))?;
            copy_tree(&entry.path(), &to.join(entry.file_name()))?;
        }
    } else if meta.is_file() {
        if let Some(parent) = to.parent() {
            fs::create_dir_all(parent).map_err(|error| RkError::new(format!("cannot create {}: {error}", parent.display())))?;
        }
        fs::copy(from, to).map_err(|error| RkError::new(format!("cannot copy {}: {error}", from.display())))?;
    }
    Ok(())
}

fn path_str(path: &Path) -> RkResult<&str> {
    path.to_str().ok_or_else(|| RkError::new(format!("path is not valid UTF-8: {}", path.display())))
}

fn run_git(args: &[&str]) -> RkResult<()> {
    let mut command = Command::new("git");
    command.args(args);
    rustright_core::spawn::windowless(&mut command);
    let output = command.output().map_err(|error| RkError::new(format!("cannot run git: {error}")))?;
    if output.status.success() {
        Ok(())
    } else {
        Err(RkError::new(format!("git {} failed: {}", args.first().copied().unwrap_or(""), String::from_utf8_lossy(&output.stderr).trim())))
    }
}
