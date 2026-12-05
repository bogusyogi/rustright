//! Bounded workspace scan for unmanaged output directories. Entry, depth and elapsed-time
//! caps fail closed. The time cap is checked between filesystem operations;
//! a single blocking call cannot be interrupted from synchronous code.

use std::fs;
use std::io;
use std::path::Path;

use rustright_core::{Clock, SystemClock};

use crate::error::{PolicyError, PolicyResult};
use crate::paths::{is_absolute, join, normalize, path_escapes_root};
use crate::roots::{is_forbidden_output, LOCAL_OUTPUT_REASON, SKIPPED_DIRECTORY_NAMES};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum EntryKind {
    Directory,
    File,
    Symlink,
    Other,
}

/// Filesystem seam so tests can force hangs and slow calls.
pub trait ScanFs: Sync {
    fn read_dir(&self, path: &Path) -> io::Result<Vec<String>>;
    fn entry_kind(&self, path: &Path) -> io::Result<EntryKind>;
}

pub struct RealFs;

impl ScanFs for RealFs {
    fn read_dir(&self, path: &Path) -> io::Result<Vec<String>> {
        fs::read_dir(path)?.map(|entry| entry.map(|e| e.file_name().to_string_lossy().into_owned())).collect()
    }

    fn entry_kind(&self, path: &Path) -> io::Result<EntryKind> {
        let file_type = fs::symlink_metadata(path)?.file_type();
        Ok(if file_type.is_symlink() {
            EntryKind::Symlink
        } else if file_type.is_dir() {
            EntryKind::Directory
        } else if file_type.is_file() {
            EntryKind::File
        } else {
            EntryKind::Other
        })
    }
}

static SYSTEM_CLOCK: SystemClock = SystemClock;
static REAL_FS: RealFs = RealFs;

pub struct ScanOptions<'a> {
    pub max_entries: usize,
    pub max_depth: usize,
    pub timeout_ms: u64,
    pub allowed_relative_paths: &'a [String],
    pub clock: &'a dyn Clock,
    pub fs: &'a dyn ScanFs,
}

impl<'a> ScanOptions<'a> {
    /// Defaults: 100 000 entries, depth 32, 30 s, no allowlist.
    pub fn with_defaults() -> ScanOptions<'static> {
        ScanOptions { max_entries: 100_000, max_depth: 32, timeout_ms: 30_000, allowed_relative_paths: &[], clock: &SYSTEM_CLOCK, fs: &REAL_FS }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OutputFinding {
    pub relative_path: String,
    pub path: String,
    pub reason: &'static str,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WorkspaceReceipt {
    pub workspace: String,
    pub entries_scanned: usize,
    pub max_entries: usize,
    pub max_depth: usize,
    pub timeout_ms: u64,
    pub skipped_directory_names: Vec<&'static str>,
    pub findings: Vec<OutputFinding>,
}

fn io_error(error: io::Error) -> PolicyError {
    PolicyError::plain(error.to_string())
}

struct Scanner<'a> {
    allowed: Vec<String>,
    options: &'a ScanOptions<'a>,
    started_ms: u64,
    entries: usize,
    findings: Vec<OutputFinding>,
}

impl Scanner<'_> {
    fn check(&self) -> PolicyResult<()> {
        if self.options.clock.now_ms().saturating_sub(self.started_ms) > self.options.timeout_ms {
            return Err(PolicyError::plain("workspace output scan time cap exceeded"));
        }
        Ok(())
    }

    /// Runs one filesystem operation between two deadline checks.
    fn guarded<T>(&self, operation: impl FnOnce() -> io::Result<T>) -> PolicyResult<T> {
        self.check()?;
        let value = operation().map_err(io_error)?;
        self.check()?;
        Ok(value)
    }

    fn scan(&mut self, directory: &str, parent_relative: &str, depth: usize) -> PolicyResult<()> {
        self.check()?;
        let fs = self.options.fs;
        let names = self.guarded(|| fs.read_dir(Path::new(directory)))?;
        if !parent_relative.is_empty() && names.iter().any(|name| name == ".git") {
            return Ok(());
        }
        for name in names {
            self.check()?;
            if SKIPPED_DIRECTORY_NAMES.contains(&name.as_str()) {
                continue;
            }
            self.entries += 1;
            if self.entries > self.options.max_entries {
                return Err(PolicyError::plain("workspace output scan entry cap exceeded"));
            }
            let path = join(&[directory, &name]);
            let relative_path = if parent_relative.is_empty() { name.clone() } else { format!("{parent_relative}/{name}") };
            let kind = self.guarded(|| fs.entry_kind(Path::new(&path)))?;
            if kind == EntryKind::Symlink {
                continue;
            }
            let is_directory = kind == EntryKind::Directory;
            let forbidden = is_directory && is_forbidden_output(&relative_path);
            if forbidden && !is_allowed(&relative_path, &self.allowed) {
                self.findings.push(OutputFinding { relative_path: relative_path.clone(), path: path.clone(), reason: LOCAL_OUTPUT_REASON });
            }
            if is_directory && !forbidden {
                if depth >= self.options.max_depth {
                    return Err(PolicyError::plain("workspace output scan depth cap exceeded"));
                }
                self.scan(&path, &relative_path, depth + 1)?;
            }
        }
        Ok(())
    }
}

fn is_allowed(relative_path: &str, allowed: &[String]) -> bool {
    allowed.iter().any(|path| relative_path == path || relative_path.strip_prefix(path.as_str()).is_some_and(|rest| rest.starts_with('/')))
}

fn normalized_allowlist(root: &str, allowed: &[String]) -> PolicyResult<Vec<String>> {
    if allowed.iter().any(|path| path.is_empty()) {
        return Err(PolicyError::plain("allowed relative paths must be non-empty strings"));
    }
    allowed
        .iter()
        .map(|path| {
            if is_absolute(path) {
                return Err(PolicyError::plain("allowed relative paths must not be absolute"));
            }
            let candidate = normalize(path);
            if candidate == "." || candidate == ".." || candidate.starts_with("../") || candidate.starts_with("..\\") || path_escapes_root(root, &join(&[root, &candidate])) {
                return Err(PolicyError::plain("allowed relative path escapes workspace"));
            }
            Ok(candidate.replace(std::path::MAIN_SEPARATOR, "/"))
        })
        .collect()
}

/// Scan a workspace and return the receipt of its unmanaged outputs.
pub fn scan_workspace_for_unmanaged_output_receipt(workspace: &str, options: &ScanOptions) -> PolicyResult<WorkspaceReceipt> {
    if !is_absolute(workspace) || options.max_entries < 1 || options.timeout_ms == 0 {
        return Err(PolicyError::plain("absolute workspace & positive entry, depth, and time caps are required"));
    }
    let root = normalize(workspace);
    let started_ms = options.clock.now_ms();
    let mut scanner = Scanner { allowed: Vec::new(), options, started_ms, entries: 0, findings: Vec::new() };
    let fs = options.fs;
    let root_kind = scanner.guarded(|| fs.entry_kind(Path::new(&root)))?;
    if root_kind != EntryKind::Directory {
        return Err(PolicyError::plain("workspace must be a real directory"));
    }
    scanner.allowed = normalized_allowlist(&root, options.allowed_relative_paths)?;
    scanner.scan(&root, "", 0)?;
    let mut findings = scanner.findings;
    findings.sort_by(|a, b| a.relative_path.cmp(&b.relative_path));
    Ok(WorkspaceReceipt {
        workspace: root,
        entries_scanned: scanner.entries,
        max_entries: options.max_entries,
        max_depth: options.max_depth,
        timeout_ms: options.timeout_ms,
        skipped_directory_names: SKIPPED_DIRECTORY_NAMES.to_vec(),
        findings,
    })
}

/// Scan a workspace for unmanaged outputs: relative paths only.
pub fn scan_workspace_for_unmanaged_outputs(workspace: &str, options: &ScanOptions) -> PolicyResult<Vec<String>> {
    Ok(scan_workspace_for_unmanaged_output_receipt(workspace, options)?.findings.into_iter().map(|f| f.relative_path).collect())
}
