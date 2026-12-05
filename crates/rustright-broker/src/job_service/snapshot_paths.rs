//! Path-valued Cargo options stay inside snapshot or managed output.
use super::snapshot_tree::git_path;
use std::path::{Path, PathBuf};
const CARGO_PATH_OPTIONS: [(&str, bool); 5] = [("--manifest-path", false), ("--lockfile-path", false), ("--artifact-dir", true), ("--out-dir", true), ("--target-dir", true)];
const ABOUT_PATH_OPTIONS: [(&str, bool); 2] = [("--output-file", true), ("--config", false)];
const ABOUT_SHORT_OPTIONS: [(&str, &str); 3] = [("-o", "--output-file"), ("-m", "--manifest-path"), ("-c", "--config")];
fn inside(path: &Path, root: &Path) -> bool {
    let (mut path, mut root) = (path.components(), root.components());
    loop {
        match (root.next(), path.next()) {
            (None, _) => return true,
            (Some(_), None) => return false,
            (Some(r), Some(p)) => {
                let same = if cfg!(windows) { r.as_os_str().to_string_lossy().eq_ignore_ascii_case(&p.as_os_str().to_string_lossy()) } else { r == p };
                if !same {
                    return false;
                }
            }
        }
    }
}

/// An absolute path made canonical as far as it exists: every existing component is resolved (links followed) before the
/// next is read, so a `..` after a link names the link target's parent. The part that does not exist yet is appended
/// as written; a `..` inside it, or a dangling link, is an error, since neither has a place it can be judged by.
fn resolve_nearest(path: &Path) -> Result<PathBuf, String> {
    use std::path::Component;
    // As in `normalize_lexical`: inside a `\\?\` path Windows treats `..` and `/` as name characters, so drop the prefix first.
    let stripped = git_path(path);
    let path = stripped.as_path();
    if !path.has_root() {
        return Err(format!("{} is not an absolute path", path.display()));
    }
    let mut at = PathBuf::new();
    let mut missing = false;
    for component in path.components() {
        match component {
            Component::Prefix(_) | Component::RootDir => at.push(component.as_os_str()),
            Component::CurDir => {}
            Component::ParentDir => {
                if missing {
                    return Err(format!("{} goes up through a path that does not exist yet", path.display()));
                }
                at.pop();
            }
            Component::Normal(part) => {
                at.push(part);
                if !missing {
                    match std::fs::symlink_metadata(&at) {
                        Ok(_) => at = std::fs::canonicalize(&at).map_err(|e| format!("{} could not be resolved: {e}", at.display()))?,
                        Err(e) if e.kind() == std::io::ErrorKind::NotFound => missing = true,
                        Err(e) => return Err(format!("{}: {e}", at.display())),
                    }
                }
            }
        }
    }
    Ok(at)
}

/// `path` with `.` and `..` folded textually, as cargo folds a path before it opens it: no file system access, so a link on the
/// way is not followed. A prefix (drive, UNC, verbatim) and the root are kept as they are and never popped; a `..` at the root
/// stays at the root. A `..` or `.` that the platform parses as an ordinary name (inside a verbatim `\\?\` path) is folded too,
/// which can only refuse more.
fn normalize_lexical(path: &Path) -> PathBuf {
    use std::path::Component;
    // One spelling for every path and root compared: `canonicalize` returns `\\?\D:\…` on Windows, which never equals `D:\…`
    // component by component (and splits only on `\`), so the extended-length prefix is dropped first.
    let path = git_path(path);
    let mut out = PathBuf::new();
    for component in path.components() {
        match component {
            Component::Prefix(_) | Component::RootDir => {
                out.push(component.as_os_str());
                continue;
            }
            Component::CurDir => continue,
            Component::Normal(part) if part == "." => continue,
            Component::Normal(part) if part != ".." => {
                out.push(part);
                continue;
            }
            // `..`, whether parsed as one or as a name.
            Component::ParentDir | Component::Normal(_) => {}
        }
        match out.components().next_back() {
            Some(Component::Normal(_)) => {
                out.pop();
            }
            Some(Component::ParentDir) | None => out.push(".."),
            Some(_) => {}
        }
    }
    out
}

/// The path-valued cargo options of `argv` (up to `--`, whose rest belongs to the program), in order, each as (option, value):
/// `--opt value` and `--opt=value`, and for `-C` also `-Cvalue` and `-C=value`. An option with no value is an error.
///
/// `cargo about` (an argument `about` before any `--`) is read more strictly, because cargo-about takes `--` arguments as its
/// own and has path options of its own: from there on `--` ends nothing, `-o`/`--output-file`, `-m`/`--manifest-path` and
/// `-c`/`--config` (short forms attached, spaced or after `=`) are path options, and every argument that is not an option
/// (after the subcommand `generate` itself) is a path, since it is the template. Nothing is skipped as "a value that is not a
/// path": an unknown option's value is judged as a path too, which can only refuse more.
fn path_options(argv: &[String]) -> Result<Vec<(&'static str, String)>, String> {
    let mut found = Vec::new();
    let about_at = argv.iter().take_while(|arg| *arg != "--").position(|arg| arg == "about");
    let mut generate_seen = false;
    let mut args = argv.iter().enumerate();
    while let Some((index, arg)) = args.next() {
        let about = about_at.is_some_and(|at| index > at);
        if arg == "--" {
            if about {
                continue;
            }
            break;
        }
        let about_long: &[(&'static str, bool)] = if about { &ABOUT_PATH_OPTIONS } else { &[] };
        let mut matched: Option<(&'static str, Option<String>)> = None;
        for &(name, _) in CARGO_PATH_OPTIONS.iter().chain(about_long) {
            if arg == name {
                matched = Some((name, None));
            } else if let Some(value) = arg.strip_prefix(name).and_then(|rest| rest.strip_prefix('=')) {
                matched = Some((name, Some(value.to_owned())));
            }
        }
        if matched.is_none() && about {
            for (short, name) in ABOUT_SHORT_OPTIONS {
                if arg == short {
                    matched = Some((name, None));
                } else if let Some(rest) = arg.strip_prefix(short) {
                    matched = Some((name, Some(rest.strip_prefix('=').unwrap_or(rest).to_owned())));
                }
            }
            if matched.is_none() && !arg.starts_with('-') {
                if !generate_seen && arg == "generate" {
                    generate_seen = true;
                } else {
                    found.push(("an about argument", arg.clone()));
                }
                continue;
            }
        }
        if matched.is_none() && arg.starts_with("-C") {
            let rest = &arg[2..];
            matched = Some(("-C", (!rest.is_empty()).then(|| rest.strip_prefix('=').unwrap_or(rest).to_owned())));
        }
        if matched.is_none() {
            // `--target` names a platform, or a target spec file when its value is a path (a separator in it, or a `.json` end).
            let target = if arg == "--target" { Some(None) } else { arg.strip_prefix("--target=").map(|value| Some(value.to_owned())) };
            if let Some(value) = target {
                let value = match value {
                    Some(value) => value,
                    None => args.next().map(|(_, value)| value.clone()).ok_or_else(|| "--target has no value".to_owned())?,
                };
                if value.is_empty() {
                    return Err("--target has an empty value".to_owned());
                }
                if value.contains(['/', '\\']) || value.ends_with(".json") {
                    found.push(("--target", value));
                }
                continue;
            }
        }
        if let Some((name, value)) = matched {
            let value = match value {
                Some(value) => value,
                None => args.next().map(|(_, value)| value.clone()).ok_or_else(|| format!("{name} has no value"))?,
            };
            if value.is_empty() {
                return Err(format!("{name} has an empty value"));
            }
            found.push((name, value));
        }
    }
    Ok(found)
}

/// For a grant-minted request: the working directory, moved as START moves it (a path under the live checkout becomes the
/// same path under the snapshot), and every path-valued cargo option (`--manifest-path`, `--lockfile-path`, `--artifact-dir`,
/// `--out-dir`, `-C`, `--target-dir`, a path-like `--target`, as `--opt value` or `--opt=value`) resolve canonically inside
/// `snapshot`, or inside `output_dir` for `--target-dir`, `--artifact-dir` and `--out-dir`. The argument values are judged
/// literally, as the final spawn argv will run (START has already moved what it moves), so a value naming the live checkout
/// is outside the snapshot and refused. A path that does
/// not exist yet is judged by its nearest existing ancestor. A relative option value is read against the working directory,
/// or against `-C` when there is one (cargo applies `-C` first). Runs nothing; reads the file system for canonical paths only.
pub(super) fn contain_paths(live: &Path, snapshot: &Path, output_dir: Option<&Path>, cwd: &Path, argv: &[String]) -> Result<(), String> {
    let live = std::fs::canonicalize(live).unwrap_or_else(|_| live.to_path_buf());
    let snapshot_root = resolve_nearest(snapshot).map_err(|e| format!("the snapshot {e}"))?;
    let output_root = output_dir.map(resolve_nearest).transpose().map_err(|e| format!("the output directory {e}"))?;
    // Idempotent: a path already inside the snapshot or the output directory (a snapshot may itself lie under the live
    // checkout) is left as it is, so a second pass over already-moved paths changes nothing.
    let moved = |text: &str| -> PathBuf {
        let canonical = std::fs::canonicalize(text).ok();
        let path = canonical.as_deref().unwrap_or(Path::new(text));
        if path.is_absolute() && (inside(path, &snapshot_root) || output_root.as_deref().is_some_and(|out| inside(path, out))) {
            return PathBuf::from(text);
        }
        match path.strip_prefix(&live) {
            Ok(rest) if path.is_absolute() => snapshot.join(rest),
            _ => PathBuf::from(text),
        }
    };
    // The lexical roots: the snapshot and output directory as written, and as resolved (a path is spelled either way).
    let snapshot_lexical = normalize_lexical(snapshot);
    let output_lexical = output_dir.map(normalize_lexical);
    let judge = |what: &str, path: &Path, may_output: bool| -> Result<(), String> {
        let resolved = resolve_nearest(path).map_err(|e| format!("{what}: {e}"))?;
        let ends = if may_output { " and the output directory" } else { "" };
        if !(inside(&resolved, &snapshot_root) || (may_output && output_root.as_deref().is_some_and(|out| inside(&resolved, out)))) {
            return Err(format!("{what} {} resolves to {}, outside the snapshot {}{ends}", path.display(), resolved.display(), snapshot_root.display()));
        }
        // Cargo folds `.` and `..` textually before it opens anything, so a `..` after a link names a different place than the
        // resolved view does: the lexical view must be inside as well.
        let lexical = normalize_lexical(path);
        let within = |root: &Path, resolved_root: &Path| inside(&lexical, root) || inside(&lexical, resolved_root);
        if within(&snapshot_lexical, &snapshot_root)
            || (may_output
                && match (output_lexical.as_deref(), output_root.as_deref()) {
                    (Some(lex), Some(res)) => within(lex, res),
                    _ => false,
                })
        {
            return Ok(());
        }
        Err(format!("{what} {} reads as {} once its . and .. are folded, outside the snapshot {}{ends}", path.display(), lexical.display(), snapshot_root.display()))
    };
    let mut base = moved(&cwd.to_string_lossy());
    judge("the working directory", &base, false)?;
    let options = path_options(argv)?;
    // Argument values are judged exactly as they will run: only the working directory is moved (as START moves it), so an
    // absolute value naming the live checkout is outside the snapshot.
    let absolute = |value: &str, base: &Path| if Path::new(value).is_absolute() { PathBuf::from(value) } else { base.join(value) };
    for (_, value) in options.iter().filter(|(name, _)| *name == "-C") {
        let dir = absolute(value, &base);
        judge("-C", &dir, false)?;
        base = dir;
    }
    for (name, value) in options.iter().filter(|(name, _)| *name != "-C") {
        let may_output = CARGO_PATH_OPTIONS.iter().chain(ABOUT_PATH_OPTIONS.iter()).any(|(option, output)| option == name && *output);
        judge(name, &absolute(value, &base), may_output)?;
    }
    Ok(())
}

pub(super) fn is_link(meta: &std::fs::Metadata) -> bool {
    if meta.file_type().is_symlink() {
        return true;
    }
    #[cfg(windows)]
    {
        use std::os::windows::fs::MetadataExt;
        if meta.file_attributes() & 0x400 != 0 {
            return true;
        }
    }
    false
}

pub(super) fn check_adapter_snapshot_ancestors(root: &Path) -> Result<(), String> {
    let root = std::fs::canonicalize(root).map_err(|e| format!("snapshot: {e}"))?;
    for ancestor in root.ancestors().skip(1) {
        for name in ["package.json", "pnpm-workspace.yaml", ".npmrc", ".pnpmfile.cjs", "node_modules"] {
            let found = ancestor.join(name);
            match std::fs::symlink_metadata(&found) {
                Ok(_) => return Err(format!("{} would be found by a JavaScript tool's upward search from the snapshot", found.display())),
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                Err(error) => return Err(format!("{}: {error}", found.display())),
            }
        }
    }
    Ok(())
}
