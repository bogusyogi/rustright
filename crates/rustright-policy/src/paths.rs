//! Lexical path helpers. Nothing here touches the
//! filesystem; symlinks are never resolved.

use std::ffi::OsStr;
use std::path::{Component, Path, PathBuf};

fn is_separator(c: char) -> bool {
    c == '/' || (cfg!(windows) && c == '\\')
}

/// The last segment, ignoring trailing separators.
pub fn basename(value: &str) -> &str {
    let trimmed = value.trim_end_matches(is_separator);
    match trimmed.rfind(is_separator) {
        Some(index) => &trimmed[index + 1..],
        None => trimmed,
    }
}

/// Whether `value` is absolute on the host platform. On win32 a rooted path with no
/// drive, such as `/etc/passwd` or `\\x`, as absolute. Rust's `Path::is_absolute` does not, so the
/// rooted case is checked explicitly.
pub fn is_absolute(value: &str) -> bool {
    value.starts_with('/') || (cfg!(windows) && value.starts_with('\\')) || Path::new(value).is_absolute()
}

/// Collapses `.`, `..` and repeated separators.
pub fn normalize(value: &str) -> String {
    let mut prefix: Option<PathBuf> = None;
    let mut rooted = false;
    let mut parts: Vec<&OsStr> = Vec::new();
    for component in Path::new(value).components() {
        match component {
            Component::Prefix(p) => prefix = Some(PathBuf::from(p.as_os_str())),
            Component::RootDir => rooted = true,
            Component::CurDir => {}
            Component::ParentDir => match parts.last() {
                Some(last) if *last != OsStr::new("..") => {
                    parts.pop();
                }
                _ if !rooted && prefix.is_none() => parts.push(OsStr::new("..")),
                _ => {}
            },
            Component::Normal(part) => parts.push(part),
        }
    }
    let mut out = PathBuf::new();
    if let Some(p) = prefix {
        out.push(p);
    }
    if rooted {
        out.push(Component::RootDir.as_os_str());
    }
    for part in &parts {
        out.push(part);
    }
    if out.as_os_str().is_empty() {
        return ".".to_string();
    }
    out.to_string_lossy().into_owned()
}

/// Concatenates non-empty segments, then normalizes.
pub fn join(parts: &[&str]) -> String {
    let joined: PathBuf = parts.iter().filter(|part| !part.is_empty()).collect();
    normalize(&joined.to_string_lossy())
}

/// Relative path between two lexically normalized paths. Returns `to`
/// unchanged when the roots differ.
pub fn relative(from: &str, to: &str) -> String {
    let from = normalize(from);
    let to = normalize(to);
    let from_components: Vec<Component> = Path::new(&from).components().collect();
    let to_components: Vec<Component> = Path::new(&to).components().collect();
    let from_root = root_len(&from_components);
    let to_root = root_len(&to_components);
    if from_components[..from_root] != to_components[..to_root] {
        return to;
    }
    let from_tail = normal_tail(&from_components[from_root..]);
    let to_tail = normal_tail(&to_components[to_root..]);
    let common = from_tail.iter().zip(to_tail.iter()).take_while(|(a, b)| a == b).count();
    let mut out = PathBuf::new();
    for _ in common..from_tail.len() {
        out.push("..");
    }
    for part in &to_tail[common..] {
        out.push(part);
    }
    out.to_string_lossy().into_owned()
}

/// True when `candidate` is outside `root`.
pub fn path_escapes_root(root: &str, candidate: &str) -> bool {
    let scoped = relative(root, candidate);
    is_absolute(&scoped) || scoped.split(is_separator).next() == Some("..")
}

/// Ancestor chain for an absolute path, starting
/// with the path itself and ending at the filesystem root.
pub fn ancestors(value: &str) -> Vec<String> {
    Path::new(&normalize(value)).ancestors().map(|p| p.to_string_lossy().into_owned()).filter(|p| !p.is_empty()).collect()
}

fn root_len(components: &[Component]) -> usize {
    components.iter().take_while(|c| matches!(c, Component::Prefix(_) | Component::RootDir)).count()
}

fn normal_tail<'a>(components: &'a [Component<'a>]) -> Vec<&'a OsStr> {
    components
        .iter()
        .filter_map(|c| match c {
            Component::Normal(part) => Some(*part),
            Component::ParentDir => Some(OsStr::new("..")),
            _ => None,
        })
        .collect()
}
