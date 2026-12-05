//! Copied-input / generated-output boundary for attested runs (`docs/contracts/attested-runs.md`).
//!
//! The caller supplies the exact manifest of a copied input root and the approved writable outputs. The
//! broker walks the WHOLE root before spawn (no ignore rules, no skipped directories other than approved
//! outputs inside the root) and refuses the job unless the tree equals the manifest. After the job's tree
//! is confirmed reaped it walks again and reports changed and deleted frozen entries and every persistent
//! addition outside the approved outputs. Two observations, not continuous immutability.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::Read;
use std::path::{Component, Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};

use serde_json::{json, Value};
use sha2::{Digest, Sha256};

use crate::no_follow_walk::{open_pinned, pin_chain, ChainLink, Dir, Entry, Kind, Pinned, Target};

pub use crate::no_follow_walk::RootKind;

/// One manifest entry as the caller declared it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Declared {
    pub kind: String,
    pub sha256: String,
    pub mode: u32,
    pub size: u64,
}

/// A validated boundary specification.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BoundarySpec {
    pub root: PathBuf,
    /// Manifest entries keyed by their `/`-separated relative path.
    pub entries: BTreeMap<String, Declared>,
    /// Approved outputs inside the root, as `/`-separated relative paths. Their contents are not walked.
    pub outputs_inside: Vec<String>,
    /// Approved outputs outside the root, absolute. Nothing about them is observed.
    pub outputs_outside: Vec<PathBuf>,
    /// The root's identity as the first walk found it. Set by the caller after the pre-spawn walk; a later
    /// walk that finds a different root (replaced, or swapped for a link to a copy) is incomplete.
    pub pinned_root: Option<RootIdentity>,
}

/// Which directory a walk actually read: its resolved path and, on Unix, its device and inode.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RootIdentity {
    pub resolved: PathBuf,
    pub device: Option<u64>,
    pub inode: Option<u64>,
}

/// What one walk saw.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Walk {
    pub entries: BTreeMap<String, Declared>,
    pub dirs: BTreeSet<String>,
    /// The root this walk read; `None` only on a default value.
    pub root: Option<RootIdentity>,
}

/// Limits on a walk. Exceeding one makes the walk incomplete, which is never read as equality.
#[derive(Debug, Clone, Copy)]
pub struct WalkBounds {
    pub max_entries: usize,
    pub max_bytes: u64,
}

impl Default for WalkBounds {
    fn default() -> Self {
        Self { max_entries: 1_000_000, max_bytes: 64 * 1024 * 1024 * 1024 }
    }
}

fn relative_ok(path: &str) -> bool {
    !path.is_empty() && !path.contains('\0') && !path.contains('\\') && !path.starts_with('/') && path.split('/').all(|part| !part.is_empty() && part != "." && part != "..")
}

fn under(path: &str, dir: &str) -> bool {
    path == dir || path.starts_with(&format!("{dir}/"))
}

/// Validates the manifest and outputs against the file system. Every refusal is a string for
/// `RK_INPUT_BOUNDARY_SPEC_INVALID`.
pub fn validate_spec(root: &str, entries: &[(String, Declared)], outputs: &[String]) -> Result<BoundarySpec, String> {
    let root_path = PathBuf::from(root);
    if !root_path.is_absolute() {
        return Err("the manifest root must be absolute".into());
    }
    let metadata = fs::symlink_metadata(&root_path).map_err(|e| format!("the manifest root cannot be read: {e}"))?;
    if !metadata.is_dir() || is_link(&metadata) {
        return Err("the manifest root must be a real directory, not a link".into());
    }
    let canonical = fs::canonicalize(&root_path).map_err(|e| format!("the manifest root cannot be resolved: {e}"))?;
    if strip_verbatim(&canonical) != strip_verbatim(&root_path) {
        return Err("the manifest root path passes through a link".into());
    }
    let mut map = BTreeMap::new();
    for (path, declared) in entries {
        if !relative_ok(path) {
            return Err(format!("manifest path {path:?} must be relative, '/'-separated, with no '.' or '..' parts"));
        }
        if !matches!(declared.kind.as_str(), "file" | "symlink" | "directory") {
            return Err(format!("manifest path {path:?} has an unknown kind"));
        }
        if declared.kind == "directory" && (declared.size != 0 || declared.sha256 != rustright_core::sha256_hex(b"")) {
            return Err(format!("manifest directory {path:?} must have zero size and the SHA-256 of empty bytes"));
        }
        if map.insert(path.clone(), declared.clone()).is_some() {
            return Err(format!("manifest path {path:?} is listed twice"));
        }
    }
    // Only explicit directory entries may contain other entries; files and links have no children.
    for path in map.keys() {
        let mut parent = path.as_str();
        while let Some(index) = parent.rfind('/') {
            parent = &parent[..index];
            if map.get(parent).is_some_and(|entry| entry.kind != "directory") {
                return Err(format!("manifest path {path:?} is beneath the entry {parent:?}"));
            }
        }
    }
    let mut inside = Vec::new();
    let mut outside = Vec::new();
    for output in outputs {
        let path = PathBuf::from(output);
        if !path.is_absolute() {
            return Err(format!("output {output:?} must be absolute"));
        }
        if path.components().any(|c| matches!(c, Component::ParentDir | Component::CurDir)) {
            return Err(format!("output {output:?} must not contain '.' or '..'"));
        }
        let resolved = resolve_existing_prefix(&path)?;
        if strip_verbatim(&resolved) != strip_verbatim(&path) {
            return Err(format!("output {output:?} passes through a link"));
        }
        if root_path.starts_with(&path) {
            return Err(format!("output {output:?} equals or contains the manifest root"));
        }
        match path.strip_prefix(&root_path) {
            Ok(relative) => {
                let text = relative.to_string_lossy().replace('\\', "/");
                if map.keys().any(|entry| under(entry, &text)) {
                    return Err(format!("output {output:?} contains a manifest entry"));
                }
                if map.keys().any(|entry| under(&text, entry)) {
                    return Err(format!("output {output:?} is beneath a manifest entry"));
                }
                inside.push(text);
            }
            Err(_) => outside.push(path),
        }
    }
    let all: Vec<&Path> = inside.iter().map(|p| Path::new(p.as_str())).chain(outside.iter().map(PathBuf::as_path)).collect();
    for (i, a) in all.iter().enumerate() {
        for b in all.iter().skip(i + 1) {
            if a.starts_with(b) || b.starts_with(a) {
                return Err(format!("outputs {a:?} and {b:?} overlap"));
            }
        }
    }
    Ok(BoundarySpec { root: root_path, entries: map, outputs_inside: inside, outputs_outside: outside, pinned_root: None })
}

/// Resolves the longest existing prefix of `path` and re-appends the rest, so an output that does not exist
/// yet is still checked for links on the part that does.
fn resolve_existing_prefix(path: &Path) -> Result<PathBuf, String> {
    let mut existing = path.to_path_buf();
    let mut rest = Vec::new();
    while fs::symlink_metadata(&existing).is_err() {
        let Some(name) = existing.file_name().map(|n| n.to_owned()) else { break };
        rest.push(name);
        if !existing.pop() {
            break;
        }
    }
    let mut resolved = fs::canonicalize(&existing).map_err(|e| format!("output {:?} cannot be resolved: {e}", path))?;
    for name in rest.into_iter().rev() {
        resolved.push(name);
    }
    Ok(resolved)
}

fn strip_verbatim(path: &Path) -> PathBuf {
    let text = path.to_string_lossy();
    PathBuf::from(text.strip_prefix(r"\\?\").unwrap_or(&text).to_string())
}

#[cfg(windows)]
fn is_link(metadata: &fs::Metadata) -> bool {
    use std::os::windows::fs::MetadataExt;
    const FILE_ATTRIBUTE_REPARSE_POINT: u32 = 0x400;
    metadata.file_type().is_symlink() || metadata.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT != 0
}

#[cfg(not(windows))]
fn is_link(metadata: &fs::Metadata) -> bool {
    metadata.file_type().is_symlink()
}

/// The root must be a real directory (not a link or reparse point), and, when pinned, the same one.
fn root_identity(spec: &BoundarySpec) -> Result<RootIdentity, String> {
    let metadata = fs::symlink_metadata(&spec.root).map_err(|e| format!("the root {} cannot be read: {e}", spec.root.display()))?;
    if is_link(&metadata) || !metadata.is_dir() {
        return Err(format!("the root {} is not a real directory", spec.root.display()));
    }
    let resolved = fs::canonicalize(&spec.root).map_err(|e| format!("the root {} cannot be resolved: {e}", spec.root.display()))?;
    #[cfg(unix)]
    let (device, inode) = {
        use std::os::unix::fs::MetadataExt;
        (Some(metadata.dev()), Some(metadata.ino()))
    };
    #[cfg(not(unix))]
    let (device, inode) = (None, None);
    let identity = RootIdentity { resolved, device, inode };
    if let Some(pinned) = &spec.pinned_root {
        if pinned != &identity {
            return Err(format!("the root {} was replaced since the pre-spawn walk", spec.root.display()));
        }
    }
    Ok(identity)
}

fn hash_file(file: &mut fs::File, label: &Path, budget: &mut u64) -> Result<(String, u64), String> {
    let mut hasher = Sha256::new();
    let mut buffer = vec![0u8; 1 << 20];
    let mut size = 0u64;
    loop {
        let read = file.read(&mut buffer).map_err(|e| format!("{} cannot be read: {e}", label.display()))?;
        if read == 0 {
            break;
        }
        size += read as u64;
        if size > *budget {
            return Err("the byte bound was exceeded".into());
        }
        hasher.update(&buffer[..read]);
    }
    *budget -= size;
    Ok((hex::encode(hasher.finalize()), size))
}

/// One open directory of a walk and the subdirectories still to enter. At most one frame per level of depth is open.
struct Frame {
    dir: Dir,
    prefix: String,
    pending: Vec<Entry>,
}

struct WalkState {
    seen: Walk,
    budget: u64,
    entry_count: usize,
}

/// Records every child of `dir` and returns the subdirectories to enter. Children are typed, opened and read only
/// through `dir`'s handle, so a swap for a link or another entry is an error, never a read through the link.
fn scan(spec: &BoundarySpec, bounds: WalkBounds, cancel: &AtomicBool, state: &mut WalkState, dir: &Dir, prefix: &str) -> Result<Vec<Entry>, String> {
    let mut pending = Vec::new();
    for entry in dir.entries()? {
        if cancel.load(Ordering::Relaxed) {
            return Err("cancelled".into());
        }
        let relative = if prefix.is_empty() { entry.name.clone() } else { format!("{prefix}/{}", entry.name) };
        if state.entry_count >= bounds.max_entries {
            return Err("the entry bound was exceeded".into());
        }
        state.entry_count += 1;
        match entry.kind {
            Kind::Symlink | Kind::Reparse => {
                let target = dir.read_link(&entry);
                let kind = if entry.kind == Kind::Symlink { "symlink" } else { "reparse" };
                state.seen.entries.insert(relative, Declared { kind: kind.into(), sha256: rustright_core::sha256_hex(target.as_bytes()), mode: entry.mode, size: target.len() as u64 });
            }
            Kind::Dir => {
                state.seen.dirs.insert(relative.clone());
                // Observe declared paths even if their actual kind differs from the manifest.
                if spec.entries.contains_key(&relative) {
                    state.seen.entries.insert(relative.clone(), Declared { kind: "directory".into(), sha256: rustright_core::sha256_hex(b""), mode: entry.mode, size: 0 });
                }
                if !spec.outputs_inside.iter().any(|output| output == &relative) {
                    pending.push(entry);
                }
            }
            Kind::File => {
                let mut file = dir.open_file(&entry).map_err(|e| e.to_string())?;
                let (sha256, size) = hash_file(&mut file, &dir.child_path(&entry), &mut state.budget)?;
                state.seen.entries.insert(relative, Declared { kind: "file".into(), sha256, mode: entry.mode, size });
            }
            Kind::Other => {
                state.seen.entries.insert(relative, Declared { kind: "other".into(), sha256: String::new(), mode: entry.mode, size: 0 });
            }
        }
    }
    Ok(pending)
}

/// Walks the whole root. Approved outputs inside the root are recorded as directories and not entered.
/// `Err` is an incomplete walk: unreadable entry, a bound exceeded, a cancel, or an entry swapped for a link or
/// another entry while it was read (see `no_follow_walk` for the exact per-platform guarantee).
pub fn walk(spec: &BoundarySpec, bounds: WalkBounds, cancel: &AtomicBool) -> Result<Walk, String> {
    let identity = root_identity(spec)?;
    let mut state = WalkState { seen: Walk { root: Some(identity.clone()), ..Walk::default() }, budget: bounds.max_bytes, entry_count: 0 };
    // Opens the resolved root without following a link; the directory actually opened must be the one that was identified.
    let root = Dir::open_root(&identity.resolved).map_err(|e| e.to_string())?;
    if let (Some(device), Some(inode)) = (identity.device, identity.inode) {
        if root.identity() != (device, inode) {
            return Err(format!("the root {} was replaced during the walk", spec.root.display()));
        }
    }
    let pending = scan(spec, bounds, cancel, &mut state, &root, "")?;
    let mut frames = vec![Frame { dir: root, prefix: String::new(), pending }];
    while let Some(frame) = frames.last_mut() {
        let Some(entry) = frame.pending.pop() else {
            frames.pop();
            continue;
        };
        let relative = if frame.prefix.is_empty() { entry.name.clone() } else { format!("{}/{}", frame.prefix, entry.name) };
        let child = frame.dir.open_dir(&entry).map_err(|e| e.to_string())?;
        let pending = scan(spec, bounds, cancel, &mut state, &child, &relative)?;
        frames.push(Frame { dir: child, prefix: relative, pending });
    }
    // A root swapped while it was being read is not the root that was read.
    if root_identity(spec)? != identity {
        return Err(format!("the root {} was replaced during the walk", spec.root.display()));
    }
    Ok(state.seen)
}

/// Limits on hashing the approved outputs. Exceeding one makes the listing unavailable, never partial.
#[derive(Debug, Clone, Copy)]
pub struct OutputBounds {
    pub max_files: usize,
    pub max_bytes: u64,
}

impl Default for OutputBounds {
    fn default() -> Self {
        Self { max_files: 10_000, max_bytes: 8 * 1024 * 1024 * 1024 }
    }
}

/// One regular file a job left in an approved output root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OutputFile {
    /// The declared root exactly as the request spelled it.
    pub root: String,
    /// Relative to the root, `/`-separated. A root that is itself a regular file lists its own name.
    pub path: String,
    pub sha256: String,
    pub size: u64,
}

/// A declared output root as it was at START: its absolute path, the kind of entry, and the identity of every
/// component of that path from the file system root down to the root itself. The path is the declared path: no
/// component of it is a link, so it equals its canonical path.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OutputRootPin {
    /// The declared root exactly as the request spelled it.
    pub declared: String,
    /// The declared path, normalised; every component is a real directory (or, last, a regular file).
    pub path: PathBuf,
    pub kind: RootKind,
    /// Every component of `path` with its identity, outermost first.
    pub chain: Vec<ChainLink>,
}

/// Pins each declared output root before the job starts. The declared path must be absolute with no `.` or `..` and
/// must not pass through a link, junction or reparse point anywhere (a macOS `/var/...` path is refused: declare
/// `/private/var/...`); it is not canonicalised, so the pinned chain IS the declared path. Missing components are
/// created as directories one at a time through held, no-follow parents (never through a link), then everything is
/// pinned. An existing directory or regular file is pinned as it is; a special file is refused. `Err` is for
/// `RK_OUTPUT_ROOT_INVALID`.
pub fn pin_output_roots(declared: &[String]) -> Result<Vec<OutputRootPin>, String> {
    let mut pins = Vec::with_capacity(declared.len());
    for text in declared {
        let given = PathBuf::from(text);
        if !given.is_absolute() {
            return Err(format!("the output root {text} must be absolute"));
        }
        if given.components().any(|c| matches!(c, Component::ParentDir | Component::CurDir)) {
            return Err(format!("the output root {text} must not contain '.' or '..'"));
        }
        let path: PathBuf = given.components().collect();
        let (kind, chain) = pin_chain(&path).map_err(|e| match e.strip_prefix("link at ") {
            Some(component) => format!("output root {text} goes through a link at {component}; declare its real path"),
            None => format!("the output root {text} cannot be pinned: {e}"),
        })?;
        // Windows names that differ from the canonical one without a reparse point (8.3 short names, subst drives) are refused too.
        #[cfg(windows)]
        {
            let canonical = fs::canonicalize(&path).map_err(|e| format!("the output root {text} cannot be resolved: {e}"))?;
            let comparable = |p: &Path| {
                let text = strip_verbatim(p).to_string_lossy().to_lowercase();
                text.strip_prefix("unc\\").map_or(text.clone(), |rest| format!("\\\\{rest}"))
            };
            if comparable(&canonical) != comparable(&path) {
                return Err(format!("output root {text} goes through a link at {}; declare its real path", canonical.display()));
            }
        }
        pins.push(OutputRootPin { declared: text.clone(), path, kind, chain });
    }
    Ok(pins)
}

/// The broker's rule for attested outputs: every pinned root must be fresh at START, a directory with nothing in it
/// (an absent root was just created by `pin_output_roots`). A file root, or a directory that already holds anything, is
/// refused, so what the post-exit walk signs did not exist before the job started. It does not prove which process
/// wrote it: any process of the same user can write into the root while the job runs.
pub fn require_fresh_output_roots(pins: &[OutputRootPin]) -> Result<(), String> {
    for pin in pins {
        // Through the pinned chain, never by path: the handle listed is the pinned root itself (every component's
        // identity compared), so another directory swapped in at the path cannot answer for it.
        let Pinned { target, held: _held } = open_pinned(&pin.path, pin.kind, &pin.chain).map_err(|detail| format!("the output root {} changed while it was pinned ({detail})", pin.declared))?;
        match target {
            Target::File(_) => return Err(format!("the output root {} already exists as a file at START; declare a directory the job fills", pin.declared)),
            Target::Dir(dir) => {
                if !dir.entries().map_err(|e| format!("the output root {} cannot be listed at START: {e}", pin.declared))?.is_empty() {
                    return Err(format!("the output root {} is not empty at START; outputs are signed only when the job starts from an empty root", pin.declared));
                }
            }
        }
    }
    Ok(())
}

/// Hashes every regular file under each pinned output root, sorted by (root, path). Each root is re-opened from the
/// file system root component by component without following a link, and every component must still have the
/// identity pinned at START; any difference (a swapped ancestor or root, a root that is gone) is an `Err`. `Err`
/// makes the whole listing unavailable: that, a link under the root (never followed, never signed as its target),
/// an entry swapped for a link or another entry while it was read, a special file, a non-UTF-8 name, an unreadable
/// entry, a bound exceeded, or a cancel. A partial list is never returned. Every directory and file below the root is
/// opened relative to its already-open parent (see `no_follow_walk`).
pub fn hash_outputs(pins: &[OutputRootPin], bounds: OutputBounds, cancel: &AtomicBool) -> Result<Vec<OutputFile>, String> {
    let mut files: Vec<OutputFile> = Vec::new();
    let mut budget = bounds.max_bytes;
    for pin in pins {
        let declared = pin.declared.as_str();
        let pinned = open_pinned(&pin.path, pin.kind, &pin.chain).map_err(|detail| format!("output root {declared} changed since START ({detail})"))?;
        // The ancestor handles stay open (on Windows, without delete sharing) until this root has been read.
        let Pinned { target, held: _held } = pinned;
        match target {
            Target::File(mut file) => {
                if files.len() >= bounds.max_files {
                    return Err("the output file bound was exceeded".into());
                }
                let name = pin.path.file_name().and_then(|n| n.to_str()).ok_or_else(|| format!("the output root {declared} has no valid UTF-8 name"))?.to_owned();
                let (sha256, size) = hash_file(&mut file, &pin.path, &mut budget)?;
                files.push(OutputFile { root: declared.to_owned(), path: name, sha256, size });
            }
            Target::Dir(top) => {
                let pending = scan_outputs(declared, bounds, cancel, &mut files, &mut budget, &top, "")?;
                let mut frames = vec![Frame { dir: top, prefix: String::new(), pending }];
                while let Some(frame) = frames.last_mut() {
                    let Some(entry) = frame.pending.pop() else {
                        frames.pop();
                        continue;
                    };
                    let relative = if frame.prefix.is_empty() { entry.name.clone() } else { format!("{}/{}", frame.prefix, entry.name) };
                    let child = frame.dir.open_dir(&entry).map_err(|e| e.to_string())?;
                    let pending = scan_outputs(declared, bounds, cancel, &mut files, &mut budget, &child, &relative)?;
                    frames.push(Frame { dir: child, prefix: relative, pending });
                }
            }
        }
    }
    files.sort_by(|a, b| (a.root.as_str(), a.path.as_str()).cmp(&(b.root.as_str(), b.path.as_str())));
    Ok(files)
}

/// Hashes the regular files directly under `dir` and returns its subdirectories to enter.
fn scan_outputs(declared: &str, bounds: OutputBounds, cancel: &AtomicBool, files: &mut Vec<OutputFile>, budget: &mut u64, dir: &Dir, prefix: &str) -> Result<Vec<Entry>, String> {
    let mut pending = Vec::new();
    for entry in dir.entries()? {
        if cancel.load(Ordering::Relaxed) {
            return Err("cancelled".into());
        }
        let relative = if prefix.is_empty() { entry.name.clone() } else { format!("{prefix}/{}", entry.name) };
        let path = dir.child_path(&entry);
        match entry.kind {
            Kind::Symlink | Kind::Reparse => return Err(format!("{} is a link; output links are not signed", path.display())),
            Kind::Dir => pending.push(entry),
            Kind::File => {
                if files.len() >= bounds.max_files {
                    return Err("the output file bound was exceeded".into());
                }
                let mut file = dir.open_file(&entry).map_err(|e| e.to_string())?;
                let (sha256, size) = hash_file(&mut file, &path, budget)?;
                files.push(OutputFile { root: declared.to_owned(), path: relative, sha256, size });
            }
            Kind::Other => return Err(format!("{} is neither a directory nor a regular file", path.display())),
        }
    }
    Ok(pending)
}

/// The signed `outputs` array: `[{ "root", "path", "sha256", "size" }]`.
pub fn outputs_json(files: &[OutputFile]) -> Value {
    Value::Array(files.iter().map(|f| json!({ "root": f.root, "path": f.path, "sha256": f.sha256, "size": f.size })).collect())
}

/// Directories the manifest implies: every ancestor of an entry, and every approved output inside the root
/// together with its ancestors, plus explicitly declared directories.
fn implied_dirs(spec: &BoundarySpec) -> BTreeSet<String> {
    let mut dirs = BTreeSet::new();
    for path in spec.entries.keys().chain(spec.outputs_inside.iter()) {
        let mut current = path.as_str();
        while let Some(index) = current.rfind('/') {
            current = &current[..index];
            dirs.insert(current.to_owned());
        }
    }
    for output in &spec.outputs_inside {
        dirs.insert(output.clone());
    }
    for (path, entry) in &spec.entries {
        if entry.kind == "directory" {
            dirs.insert(path.clone());
        }
    }
    dirs
}

/// The comparison of one walk with the manifest.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Difference {
    pub changed: Vec<String>,
    pub deleted: Vec<String>,
    pub added: Vec<String>,
}

impl Difference {
    pub fn is_empty(&self) -> bool {
        self.changed.is_empty() && self.deleted.is_empty() && self.added.is_empty()
    }
}

/// Compares a walk with the manifest. Frozen entries are always compared, whatever the outputs say;
/// additions count unless they are an approved output (inside-root outputs are not entered by the walk).
pub fn compare(spec: &BoundarySpec, seen: &Walk) -> Difference {
    let mut difference = Difference::default();
    for (path, declared) in &spec.entries {
        match seen.entries.get(path) {
            None => difference.deleted.push(path.clone()),
            Some(observed) if observed != declared => difference.changed.push(path.clone()),
            Some(_) => {}
        }
    }
    let implied = implied_dirs(spec);
    for path in seen.entries.keys() {
        if !spec.entries.contains_key(path) {
            difference.added.push(path.clone());
        }
    }
    for dir in &seen.dirs {
        if !implied.contains(dir) {
            difference.added.push(format!("{dir}/"));
        }
    }
    difference.added.sort();
    difference
}

/// The receipt's `inputBoundary` object.
pub fn boundary_json(status: &str, reason: Option<&str>, difference: &Difference) -> Value {
    let mut value = json!({
        "status": status,
        "changed": difference.changed,
        "deleted": difference.deleted,
        "added": difference.added,
        "unobserved": [
            "paths outside the manifest root",
            "changes reverted before the post-exit walk",
        ],
    });
    if let Some(reason) = reason {
        value["reason"] = json!(reason);
    }
    value
}
