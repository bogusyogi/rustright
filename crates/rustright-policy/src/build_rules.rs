//! Host build rules (Adrian, 16 Oct 2026, rightkit#97): one build per app per host, run from the app's
//! primary checkout; dev profile only; no worktrees; public CI-only repositories build on CI, not here.
//! Each rule is switched on by the host config (`buildRules`); with none set, nothing here refuses.

use std::path::{Path, PathBuf};

use crate::gitconfig::{is_origin_section, is_ws, strip_prefix_ci};

pub const RK_REPOSITORY_BUSY: &str = "RK_REPOSITORY_BUSY";
/// A newer run's build was refused because an older run of the same app is still building (`sameAppBuilds: "refuse-newer"`).
pub const RK_APP_BUILD_IN_PROGRESS: &str = "RK_APP_BUILD_IN_PROGRESS";
/// The repository's `.rustright.json` could not be read as a same-app build policy.
pub const RK_SAME_APP_POLICY_INVALID: &str = "RK_SAME_APP_POLICY_INVALID";
pub const RK_PROFILE_NOT_DEV: &str = "RK_PROFILE_NOT_DEV";
pub const RK_NOT_PRIMARY_CHECKOUT: &str = "RK_NOT_PRIMARY_CHECKOUT";
pub const RK_CI_ONLY_REPOSITORY: &str = "RK_CI_ONLY_REPOSITORY";
pub const RK_PIPELINE_REQUIRED: &str = "RK_PIPELINE_REQUIRED";
/// A request that would run tests inside the broker with no compile-only form (`test --doc`, `nextest run`): tests compile in the broker and run outside it ([`test_run_refusal`]).
pub const RK_TESTS_RUN_OUTSIDE_BROKER: &str = "RK_TESTS_RUN_OUTSIDE_BROKER";
/// The check in front of the compile (`buildRules.checkAdmission`) found the tree red.
pub const RK_CHECK_FAILED: &str = "RK_CHECK_FAILED";
/// The check could not give a verdict (it would not start, timed out or was killed), so an enforcing broker does not guess.
pub const RK_CHECK_ERROR: &str = "RK_CHECK_ERROR";

/// The Cargo subcommand in `argv`: the first argument that is not `+toolchain` or a flag.
pub fn cargo_subcommand(argv: &[String]) -> Option<&str> {
    argv.iter().map(String::as_str).take_while(|arg| *arg != "--").find(|arg| !arg.starts_with('+') && !arg.starts_with('-'))
}

/// Flags `cargo metadata` and `cargo tree` take with no value, read by [`observation_only_cargo`] from the arguments before `--`.
const OBSERVATION_FLAGS: [&str; 10] = ["--locked", "--frozen", "--offline", "--quiet", "-q", "--verbose", "-v", "-vv", "--all-features", "--no-default-features"];
/// The same with a value (`--flag value` or `--flag=value`), shared by both commands.
const OBSERVATION_VALUE_FLAGS: [&str; 5] = ["--manifest-path", "--features", "-F", "--color", "--charset"];
/// `cargo metadata` only: without a value, and with one.
const METADATA_FLAGS: [&str; 1] = ["--no-deps"];
const METADATA_VALUE_FLAGS: [&str; 2] = ["--format-version", "--filter-platform"];
/// `cargo tree` only: without a value, and with one.
const TREE_FLAGS: [&str; 5] = ["--workspace", "--all-targets", "--no-dedupe", "--duplicates", "-d"];
const TREE_VALUE_FLAGS: [&str; 13] = ["-p", "--package", "--exclude", "-e", "--edges", "-i", "--invert", "--prefix", "--prune", "--depth", "-f", "--format", "--target"];

/// The `--manifest-path` value among the arguments before `--` (`--manifest-path X` or `--manifest-path=X`), if any.
/// The broker confines it to the request's workspace before it admits an observation (rustright#138).
pub fn manifest_path_argument(argv: &[String]) -> Option<&str> {
    let args: Vec<&str> = argv.iter().map(String::as_str).take_while(|arg| *arg != "--").collect();
    args.iter().enumerate().find_map(|(index, arg)| {
        if let Some(value) = arg.strip_prefix("--manifest-path=") {
            return Some(value);
        }
        if *arg == "--manifest-path" {
            return args.get(index + 1).copied();
        }
        None
    })
}

/// `cargo package` only (rightkit#1216), exactly these and none of the shared flags above: `package --list` compiles nothing,
/// it resolves the manifest and prints the files a published crate would carry. `--allow-dirty` is what Cargo demands of an
/// uncommitted tree; `-p`/`--package` names the one crate.
const PACKAGE_FLAGS: [&str; 3] = ["--list", "--locked", "--allow-dirty"];
const PACKAGE_VALUE_FLAGS: [&str; 2] = ["-p", "--package"];

/// Whether `argv` is one of the read-only Cargo observations a non-primary checkout (a scratch export, a git worktree, a
/// second clone, a directory outside any repository) may run (rustright#138): `metadata --no-deps`, `metadata` with
/// `--locked` or `--frozen`, `tree` with `--locked` or `--frozen`, and `package -p <crate> --list --locked` (with
/// `--allow-dirty` if it likes; no other flag, no second `-p`, no positional, no `-p=<crate>` form). Nothing else is: not `fetch`, `search`, `config`, the
/// external analysers, nor any compiling command, and not an unlocked `metadata` or `tree`, which may rewrite `Cargo.lock`.
///
/// Parsed strictly, and anything ambiguous is `false`: only flags before `--` count, and `--` itself refuses (neither
/// command takes pass-through arguments, so a `--locked` after it would not be one); a `+toolchain`, `-Z`, `-C`, `--config`
/// or any flag not listed here (the overrides that could run code or change what resolves) refuses; exactly one positional
/// token is allowed and it must be the subcommand; a flag with a value must carry a non-empty one that is not itself a flag;
/// and the subcommand must be the one [`cargo_subcommand`] finds, so `--manifest-path X metadata` (whose first
/// non-flag token that function reads as `X`) is refused rather than guessed. Cargo's built-in `metadata` and `tree`
/// cannot be redefined by an alias or an external `cargo-*` binary.
pub fn observation_only_cargo(argv: &[String]) -> bool {
    if argv.iter().any(|arg| arg == "--") || argv.iter().any(|arg| arg.starts_with('+')) {
        return false;
    }
    let Some(subcommand) = cargo_subcommand(argv).filter(|s| matches!(*s, "metadata" | "tree" | "package")) else { return false };
    let metadata = subcommand == "metadata";
    let package = subcommand == "package";
    let is_flag = |set: &[&str], arg: &str| set.contains(&arg);
    let (mut seen_subcommand, mut no_deps, mut locked, mut list) = (false, false, false, false);
    // `package` names exactly one crate: `-p` or `--package`, once.
    let mut packages = 0;
    // One `--manifest-path` at most: the broker confines the one `manifest_path_argument` returns, so a second one
    // (which Cargo might take instead) is never admitted (Oracle, rustright#138).
    let mut manifest_paths = 0;
    let mut index = 0;
    while index < argv.len() {
        let arg = argv[index].as_str();
        index += 1;
        if !arg.starts_with('-') {
            // The one positional token: the subcommand itself. Anything else (a package, a second command) is refused.
            if seen_subcommand || arg != subcommand {
                return false;
            }
            seen_subcommand = true;
            continue;
        }
        let (name, inline) = match arg.split_once('=') {
            Some((name, value)) if name.starts_with("--") => (name, Some(value)),
            _ => (arg, None),
        };
        let takes_value = if package {
            is_flag(&PACKAGE_VALUE_FLAGS, name)
        } else {
            is_flag(&OBSERVATION_VALUE_FLAGS, name) || if metadata { is_flag(&METADATA_VALUE_FLAGS, name) } else { is_flag(&TREE_VALUE_FLAGS, name) }
        };
        if takes_value {
            let value = match inline {
                Some(value) => value,
                None => {
                    let Some(next) = argv.get(index) else { return false };
                    index += 1;
                    next.as_str()
                }
            };
            if value.is_empty() || value.starts_with('-') {
                return false;
            }
            if name == "--manifest-path" {
                manifest_paths += 1;
                if manifest_paths > 1 {
                    return false;
                }
            }
            if package {
                packages += 1;
                if packages > 1 {
                    return false;
                }
            }
            continue;
        }
        let plain = if package { is_flag(&PACKAGE_FLAGS, name) } else { is_flag(&OBSERVATION_FLAGS, name) || if metadata { is_flag(&METADATA_FLAGS, name) } else { is_flag(&TREE_FLAGS, name) } };
        if !plain || inline.is_some() {
            return false;
        }
        match name {
            "--no-deps" => no_deps = true,
            "--locked" | "--frozen" => locked = true,
            "--list" => list = true,
            _ => {}
        }
    }
    if package {
        // `package` without `--list` builds; without `--locked` it may rewrite `Cargo.lock`.
        return seen_subcommand && list && locked && packages == 1;
    }
    seen_subcommand && if metadata { no_deps || locked } else { locked }
}

/// Profiles a development host builds when `buildRules.allowedProfiles` names none: Cargo's dev and test,
/// and `release-iterate`, the incremental profile `right-release dev` builds with.
pub const DEFAULT_ALLOWED_PROFILES: [&str; 3] = ["dev", "test", "release-iterate"];

/// Why `argv` would run tests inside the broker in a way that has no compile-only form, if it would. Tests compile in the broker and run outside it (Adrian,
/// 2026-10-23/24, rustright#135/#145; 2026-11-02: "There is only one command and that is cargo test and that is no run by default"). `cargo test` and
/// `cargo bench` are made compile-only by the broker itself (`cargo_argv::compile_only_test_argv`), never by a caller's flag. What cannot be made
/// compile-only is refused: `cargo test --doc` (doctests are compiled and run by rustdoc in one step; Cargo refuses `--no-run` with `--doc`) and
/// `cargo nextest run` (a test runner).
pub fn test_run_refusal(argv: &[String]) -> Option<String> {
    let at = crate::command_policy::command_index(argv)?;
    let end = argv.iter().skip(at + 1).position(|arg| arg == "--").map_or(argv.len(), |offset| at + 1 + offset);
    let own = &argv[at + 1..end];
    match crate::cargo_argv::canonical_cargo_command(&argv[at]) {
        "test" if own.iter().any(|arg| arg == "--doc") => Some("cargo test --doc compiles and runs doctests in one step and has no compile-only form".to_owned()),
        "nextest" if own.first().is_some_and(|arg| arg == "run") => Some("cargo nextest run is a test runner".to_owned()),
        _ => None,
    }
}

/// Why `argv` would build a shipping profile, if it would: `--release`/`-r`, or `--profile` naming one not in
/// `allowed` (empty means [`DEFAULT_ALLOWED_PROFILES`]). `bench` and `install` build release-like profiles.
/// `cargo package` and `cargo publish` (the publish verify path) are exempt.
pub fn non_dev_profile(argv: &[String], allowed: &[String]) -> Option<String> {
    let permitted = |profile: &str| if allowed.is_empty() { DEFAULT_ALLOWED_PROFILES.contains(&profile) } else { allowed.iter().any(|p| p == profile) };
    let subcommand = cargo_subcommand(argv)?;
    if matches!(subcommand, "package" | "publish") {
        return None;
    }
    if matches!(subcommand, "bench" | "install") {
        return Some(format!("cargo {subcommand} builds with a release-like profile"));
    }
    let args: Vec<&str> = argv.iter().map(String::as_str).take_while(|arg| *arg != "--").collect();
    for (index, arg) in args.iter().enumerate() {
        if *arg == "--release" || *arg == "-r" {
            return Some(format!("{arg} builds the release profile"));
        }
        let profile = if *arg == "--profile" { args.get(index + 1).copied() } else { arg.strip_prefix("--profile=") };
        if let Some(profile) = profile {
            if !permitted(profile) {
                return Some(format!("--profile {profile} is a shipping profile"));
            }
        }
    }
    None
}

/// Why `argv` is a pipeline effect that only the official pipeline may start (M24, rustright#119), if
/// it is: `cargo publish` other than `--dry-run`, or `cargo tauri build`. Analysis
/// (`check`, `clippy`, `test`, `metadata`, `outdated`), `package` and owner maintenance such as `login` are not.
pub fn pipeline_effect(argv: &[String], allowed: &[String]) -> Option<String> {
    let subcommand = cargo_subcommand(argv)?;
    let args: Vec<&str> = argv.iter().map(String::as_str).take_while(|arg| *arg != "--").collect();
    match subcommand {
        "publish" if !args.contains(&"--dry-run") && !args.contains(&"-n") => Some("cargo publish uploads a crate".into()),
        "tauri" if args.iter().skip_while(|arg| **arg != "tauri").nth(1) == Some(&"build") => Some("cargo tauri build bundles a release".into()),
        // Every broker build is release (one output, Adrian 2026-11-03), so a profile is no pipeline effect; `allowed` is kept for the old callers.
        _ => {
            let _ = allowed;
            None
        }
    }
}

/// Whether `origin` (`owner/name`, any case) is listed in `repositories`, or `*` lists every repository.
pub fn listed(origin: Option<&str>, repositories: &[String]) -> bool {
    repositories.iter().any(|r| r == "*") || exempt(origin, repositories)
}

/// [`listed`] for a list a host writes to take one repository out of a `*`: an entry `!owner/name` excludes that
/// repository whatever else lists it. Used by the lists that ship on (`testRunCapRepos`, `checkAdmission.repositories`).
pub fn listed_unless_excluded(origin: Option<&str>, repositories: &[String]) -> bool {
    !excluded(origin, repositories) && listed(origin, repositories)
}

/// Whether `repositories` carries an `!owner/name` entry for `origin`.
pub fn excluded(origin: Option<&str>, repositories: &[String]) -> bool {
    origin.is_some_and(|origin| repositories.iter().any(|r| r.strip_prefix('!').is_some_and(|name| name.eq_ignore_ascii_case(origin))))
}

/// [`listed_repository`] with exclusions, for a policy that must not be escaped by editing `origin`: with primary roots
/// configured, an `!owner/name` entry excludes only the checkout that sits where `owner/name` lives (a checkout whose
/// `origin` was edited to the excluded name stays listed); with none, the exclusion goes by `origin`.
pub fn listed_repository_unless_excluded(repository: Option<&Repository>, roots: &[PathBuf], repositories: &[String]) -> bool {
    let excluded_here = match repository {
        Some(r) if !roots.is_empty() => repositories.iter().filter_map(|entry| entry.strip_prefix('!')).any(|entry| names_checkout(entry, &r.toplevel, roots)),
        other => excluded(other.and_then(|r| r.origin.as_deref()), repositories),
    };
    !excluded_here && listed_repository(repository, roots, repositories)
}

/// Whether `entry` (`owner/name`) names the checkout at `toplevel` by where it is, not by its editable `origin`:
/// a primary checkout is `<primary root>/<name>`.
pub fn names_checkout(entry: &str, toplevel: &Path, roots: &[PathBuf]) -> bool {
    let Some(name) = entry.rsplit('/').next().filter(|n| !n.is_empty() && *n != entry) else { return false };
    let real = std::fs::canonicalize(toplevel).unwrap_or_else(|_| toplevel.to_path_buf());
    real.file_name().is_some_and(|f| f.to_string_lossy().eq_ignore_ascii_case(name)) && real.parent().is_some_and(|parent| roots.iter().any(|root| same_checkout(root, parent)))
}

/// [`listed`] for a policy that must not be escaped by editing `origin` (rustright#119, Oracle 20 Oct): the
/// repository is also listed when its checkout sits where a listed `owner/name` lives under a primary root.
pub fn listed_repository(repository: Option<&Repository>, roots: &[PathBuf], repositories: &[String]) -> bool {
    listed(repository.and_then(|r| r.origin.as_deref()), repositories) || repository.is_some_and(|r| repositories.iter().any(|entry| names_checkout(entry, &r.toplevel, roots)))
}

/// The repository a workspace belongs to.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Repository {
    /// The directory holding `.git` (a directory, or a file for a linked worktree or submodule).
    pub toplevel: PathBuf,
    /// `.git` is a file whose git directory has a `commondir`: a linked worktree, not a primary checkout.
    pub linked_worktree: bool,
    /// `owner/name` from a GitHub `origin`, lower-cased.
    pub origin: Option<String>,
}

impl Repository {
    /// One identity per repository on this host: its GitHub origin, else its top-level path.
    pub fn key(&self) -> String {
        self.origin.clone().unwrap_or_else(|| self.toplevel.to_string_lossy().into_owned())
    }

    /// Whether this is a primary checkout under one of `roots`: not a worktree, and its top level is a root
    /// itself or directly inside one.
    pub fn is_primary_under(&self, roots: &[PathBuf]) -> bool {
        let same = |a: &Path, b: &Path| same_checkout(a, b);
        // The checkout as spelled (a cwd reached through a junction keeps that spelling on Windows) and as its real
        // path, so a root listed by either spelling of a moved tree matches. Roots compare by real path too: a root
        // spelled under a link of its own (macOS /var -> /private/var) is still the directory the checkout sits in.
        let real = rustright_core::canonicalize(&self.toplevel).ok();
        let spellings = std::iter::once(self.toplevel.as_path()).chain(real.as_deref());
        !self.linked_worktree && spellings.flat_map(|top| roots.iter().map(move |root| (top, root))).any(|(top, root)| same(top, root) || top.parent().is_some_and(|parent| same(parent, root)))
    }
}

/// Whether two checkout paths name the same directory: equal as spelled, or equal as real paths.
pub fn same_checkout(a: &Path, b: &Path) -> bool {
    same_path(a, b) || matches!((rustright_core::canonicalize(a), rustright_core::canonicalize(b)), (Ok(x), Ok(y)) if same_path(&x, &y))
}

/// Path equality as the host's file system sees it: case-insensitive on Windows, ignoring a trailing separator.
fn same_path(a: &Path, b: &Path) -> bool {
    let text = |p: &Path| {
        let s = p.to_string_lossy();
        let s = s.trim_end_matches(['/', '\\']);
        if cfg!(windows) {
            s.replace('/', "\\").to_ascii_lowercase()
        } else {
            s.to_owned()
        }
    };
    text(a) == text(b)
}

/// The primary checkout of the repository `origin` (`owner/name`) under `roots`: the directory directly inside a
/// root whose name is the repository's name (any case) and whose `.git` directory names the same origin.
pub fn primary_checkout_of(origin: &str, roots: &[PathBuf]) -> Option<PathBuf> {
    let name = origin.rsplit('/').next()?;
    for root in roots {
        let Ok(entries) = std::fs::read_dir(root) else { continue };
        for entry in entries.flatten() {
            let path = entry.path();
            let matches_name = entry.file_name().to_string_lossy().eq_ignore_ascii_case(name);
            if matches_name && path.join(".git").is_dir() && origin_repository(&path.join(".git").join("config")).as_deref() == Some(origin) {
                return Some(path);
            }
        }
    }
    None
}

/// The repository containing `workspace`, or `None` outside any repository.
pub fn repository_of(workspace: &Path) -> Option<Repository> {
    for directory in workspace.ancestors() {
        let marker = directory.join(".git");
        let Ok(metadata) = std::fs::symlink_metadata(&marker) else { continue };
        let (git_dir, linked_worktree) = if metadata.is_dir() {
            (marker, false)
        } else {
            let text = std::fs::read_to_string(&marker).ok()?;
            let pointer = text.lines().find_map(|line| line.strip_prefix("gitdir:")).map(str::trim).filter(|p| !p.is_empty())?;
            let git_dir = directory.join(pointer);
            let linked = git_dir.join("commondir").exists();
            (git_dir, linked)
        };
        let config_dir = if linked_worktree {
            let common = std::fs::read_to_string(git_dir.join("commondir")).ok()?;
            git_dir.join(common.trim())
        } else {
            git_dir
        };
        let origin = origin_repository(&config_dir.join("config"));
        return Some(Repository { toplevel: directory.to_path_buf(), linked_worktree, origin });
    }
    None
}

fn origin_repository(config: &Path) -> Option<String> {
    let text = std::fs::read_to_string(config).ok()?;
    let mut in_origin = false;
    for raw in text.lines() {
        let line = raw.trim();
        if line.starts_with('[') {
            in_origin = is_origin_section(line);
            continue;
        }
        if !in_origin {
            continue;
        }
        let Some(rest) = strip_prefix_ci(line, "url") else { continue };
        if let Some(value) = rest.trim_start_matches(is_ws).strip_prefix('=') {
            return crate::local_build::github_repository(value.trim()).map(str::to_ascii_lowercase);
        }
    }
    None
}

/// What a repository wants when a build from a newer run arrives while an older run of the same app is still building.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SameAppBuilds {
    /// The older run is cancelled and the newer one proceeds (the default).
    Supersede,
    /// The older run keeps going and the newer request is refused.
    RefuseNewer,
}

/// The repository's same-app policy: `sameAppBuilds` in `<toplevel>/.rustright.json`. An absent file or key means
/// `supersede`; a file that is not a JSON object, or a value other than `supersede` / `refuse-newer`, is an error message.
pub fn same_app_builds(toplevel: &Path) -> Result<SameAppBuilds, String> {
    let path = toplevel.join(".rustright.json");
    let text = match std::fs::read_to_string(&path) {
        Ok(text) => text,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(SameAppBuilds::Supersede),
        Err(error) => return Err(format!("{} cannot be read: {error}", path.display())),
    };
    let value: serde_json::Value = serde_json::from_str(&text).map_err(|error| format!("{} is not valid JSON: {error}", path.display()))?;
    let object = value.as_object().ok_or_else(|| format!("{} must hold a JSON object", path.display()))?;
    match object.get("sameAppBuilds") {
        None => Ok(SameAppBuilds::Supersede),
        Some(serde_json::Value::String(mode)) if mode == "supersede" => Ok(SameAppBuilds::Supersede),
        Some(serde_json::Value::String(mode)) if mode == "refuse-newer" => Ok(SameAppBuilds::RefuseNewer),
        Some(other) => Err(format!("{}: sameAppBuilds must be \"supersede\" or \"refuse-newer\", not {other}", path.display())),
    }
}

/// Whether `origin` (`owner/name`, any case) is in `exempt`.
pub fn exempt(origin: Option<&str>, exempt: &[String]) -> bool {
    origin.is_some_and(|origin| exempt.iter().any(|e| e.eq_ignore_ascii_case(origin)))
}
