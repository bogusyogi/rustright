//! Stray build output scan for `rustright doctor` (issue #38, `docs/architecture.md` section 15, item 8).
//!
//! The rule is that no repository holds local build output: builds run through the broker, whose target
//! lives under the data root. Nothing detects output that appears anyway (rust-analyzer's own target, a raw
//! Cargo run, a tool that ignores the managed environment). This module finds it, read-only.
//!
//! It looks, for every repository directly under a scan root, at:
//! - `<dir>/target` where `<dir>` is the repository root or a crate directory (a directory with a
//!   `Cargo.toml`) at most two levels below it, and
//! - `<repo>/.cache/cargo-target`.
//!
//! A scan root that is itself a repository is scanned as one. Nothing is read beyond directory listings and
//! file sizes; symbolic links are never followed. Sizes are advisory: the walk stops after
//! [`SIZE_ENTRY_LIMIT`] entries and says so.

use serde_json::{json, Value};
use std::path::{Path, PathBuf};

/// Directory entries the size walk of one stray directory visits before it reports a lower bound.
pub const SIZE_ENTRY_LIMIT: usize = 200_000;
/// How far below a repository root a crate directory (with its own `target`) is looked for.
const CRATE_DEPTH: usize = 2;
/// Directory names never descended into while looking for crate directories.
const SKIPPED: [&str; 4] = [".git", "node_modules", "target", ".cache"];

/// One stray build-output directory.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StrayDir {
    pub path: String,
    /// `target` or `.cache/cargo-target`.
    pub kind: &'static str,
    /// Advisory size; a lower bound when `size_complete` is false.
    pub bytes: u64,
    pub size_complete: bool,
    /// The directory holds rust-analyzer's own output (`rust-analyzer` below it).
    pub rust_analyzer: bool,
}

/// What a scan found.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct StrayReport {
    pub roots: Vec<String>,
    pub repositories: usize,
    pub strays: Vec<StrayDir>,
    /// Roots or directories that could not be read. A failed read never hides the rest of the scan.
    pub errors: Vec<String>,
}

impl StrayReport {
    pub fn total_bytes(&self) -> u64 {
        self.strays.iter().map(|stray| stray.bytes).sum()
    }
}

fn is_repository(dir: &Path) -> bool {
    dir.join(".git").symlink_metadata().is_ok()
}

fn real_dir(path: &Path) -> bool {
    path.symlink_metadata().is_ok_and(|meta| meta.is_dir())
}

/// Sum of file sizes below `dir`, without following symlinks; stops after `limit` entries.
pub fn directory_size(dir: &Path, limit: usize) -> (u64, bool) {
    let (mut bytes, mut seen) = (0u64, 0usize);
    let mut pending = vec![dir.to_path_buf()];
    while let Some(current) = pending.pop() {
        let Ok(entries) = std::fs::read_dir(&current) else { continue };
        for entry in entries.flatten() {
            seen += 1;
            if seen > limit {
                return (bytes, false);
            }
            let Ok(meta) = entry.path().symlink_metadata() else { continue };
            if meta.is_dir() {
                pending.push(entry.path());
            } else if meta.is_file() {
                bytes = bytes.saturating_add(meta.len());
            }
        }
    }
    (bytes, true)
}

fn stray(path: &Path, kind: &'static str, limit: usize) -> StrayDir {
    let (bytes, size_complete) = directory_size(path, limit);
    StrayDir { path: path.display().to_string(), kind, bytes, size_complete, rust_analyzer: path.join("rust-analyzer").is_dir() }
}

/// Crate directories (a `Cargo.toml` beside them) at most `depth` levels below `dir`, `dir` included when it
/// has one. Order is stable: sorted by path.
fn crate_dirs(dir: &Path, depth: usize) -> Vec<PathBuf> {
    let mut found = Vec::new();
    let mut stack = vec![(dir.to_path_buf(), 0usize)];
    while let Some((current, level)) = stack.pop() {
        if current.join("Cargo.toml").is_file() {
            found.push(current.clone());
        }
        if level == depth {
            continue;
        }
        let Ok(entries) = std::fs::read_dir(&current) else { continue };
        for entry in entries.flatten() {
            let name = entry.file_name().to_string_lossy().into_owned();
            if SKIPPED.contains(&name.as_str()) || !real_dir(&entry.path()) {
                continue;
            }
            stack.push((entry.path(), level + 1));
        }
    }
    found.sort();
    found
}

/// Stray output inside one repository.
pub fn scan_repository(repo: &Path, size_limit: usize) -> Vec<StrayDir> {
    let mut found = Vec::new();
    // A `target` counts when its parent is a crate directory, or when it carries Cargo's own markers.
    let marked = |target: &Path| target.join("CACHEDIR.TAG").is_file() || target.join(".rustc_info.json").is_file();
    let mut candidates = crate_dirs(repo, CRATE_DEPTH);
    if !candidates.iter().any(|dir| dir == repo) {
        candidates.insert(0, repo.to_path_buf());
    }
    for dir in candidates {
        let target = dir.join("target");
        if real_dir(&target) && (dir.join("Cargo.toml").is_file() || marked(&target)) {
            found.push(stray(&target, "target", size_limit));
        }
    }
    let cache = repo.join(".cache").join("cargo-target");
    if real_dir(&cache) {
        found.push(stray(&cache, "cache-cargo-target", size_limit));
    }
    found
}

/// Scans every root; a root that is itself a repository is scanned as one, otherwise its child repositories.
pub fn scan_roots(roots: &[String], size_limit: usize) -> StrayReport {
    let mut report = StrayReport::default();
    for root in roots {
        if report.roots.contains(root) {
            continue;
        }
        report.roots.push(root.clone());
        let path = Path::new(root);
        let repositories: Vec<PathBuf> = if is_repository(path) {
            vec![path.to_path_buf()]
        } else {
            match std::fs::read_dir(path) {
                Err(error) => {
                    report.errors.push(format!("{root}: {error}"));
                    continue;
                }
                Ok(entries) => {
                    let mut dirs: Vec<PathBuf> = entries.flatten().map(|entry| entry.path()).filter(|dir| real_dir(dir) && is_repository(dir)).collect();
                    dirs.sort();
                    dirs
                }
            }
        };
        for repository in repositories {
            report.repositories += 1;
            report.strays.extend(scan_repository(&repository, size_limit));
        }
    }
    report
}

fn mib(bytes: u64) -> String {
    format!("{:.1} MiB", bytes as f64 / (1024.0 * 1024.0))
}

/// The text lines for a report; no trailing newline, empty roots and failures spelled out.
pub fn render_lines(report: &StrayReport) -> Vec<String> {
    let mut lines = Vec::new();
    if report.roots.is_empty() {
        lines.push("stray build output: not scanned (no registered repository roots; set buildRules.primaryCheckoutRoots or pass --scan-root DIR)".to_owned());
    } else if report.strays.is_empty() {
        lines.push(format!("stray build output: none in {} repositories under {} roots", report.repositories, report.roots.len()));
    } else {
        lines.push(format!("stray build output: {} directories, {} in {} repositories under {} roots", report.strays.len(), mib(report.total_bytes()), report.repositories, report.roots.len()));
        for item in &report.strays {
            let analyzer = if item.rust_analyzer { ", rust-analyzer output" } else { "" };
            let bound = if item.size_complete { "" } else { " or more" };
            lines.push(format!("  {} ({}, {}{bound}{analyzer})", item.path, item.kind, mib(item.bytes)));
        }
    }
    for error in &report.errors {
        lines.push(format!("  scan error: {error}"));
    }
    lines
}

/// The JSON form of a report.
pub fn render_json(report: &StrayReport) -> Value {
    json!({
        "scanned": !report.roots.is_empty(),
        "roots": report.roots,
        "repositories": report.repositories,
        "totalBytes": report.total_bytes(),
        "directories": report.strays.iter().map(|item| json!({
            "path": item.path,
            "kind": item.kind,
            "bytes": item.bytes,
            "sizeComplete": item.size_complete,
            "rustAnalyzer": item.rust_analyzer,
        })).collect::<Vec<_>>(),
        "errors": report.errors,
    })
}
