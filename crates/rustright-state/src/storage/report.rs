//! Storage usage report.
//! Read-only: nothing here mutates the filesystem.

use super::{entries, io_at, measure_tree, no_symlink_path, read_value, resolve, MeasuredRow};
use rustright_core::RkResult;
use serde::Serialize;
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

#[derive(Debug, Clone, Serialize)]
pub struct Usage {
    pub path: PathBuf,
    pub managed: bool,
    pub app: Option<String>,
    pub category: String,
    pub bytes: u64,
}

#[derive(Debug, Clone, Serialize)]
pub struct Offender {
    #[serde(flatten)]
    pub row: MeasuredRow,
    pub managed: bool,
    pub app: Option<String>,
    pub category: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct ReportError {
    pub path: PathBuf,
    pub error: String,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct Totals {
    #[serde(rename = "managedBytes")]
    pub managed_bytes: u64,
    #[serde(rename = "unmanagedBytes")]
    pub unmanaged_bytes: u64,
    #[serde(rename = "byCategory")]
    pub by_category: BTreeMap<String, u64>,
    #[serde(rename = "byApp")]
    pub by_app: BTreeMap<String, u64>,
}

#[derive(Debug, Clone, Serialize)]
pub struct StorageReport {
    pub usage: Vec<Usage>,
    pub totals: Totals,
    #[serde(rename = "topOffenders")]
    pub top_offenders: Vec<Offender>,
    pub errors: Vec<ReportError>,
}

/// A repository whose top-level entries (except `.git`) are categorised.
#[derive(Debug, Clone)]
pub struct AppDir {
    pub app: String,
    pub path: PathBuf,
}

/// Report category.
pub fn category(name: &str) -> &'static str {
    let lower = name.to_ascii_lowercase();
    if name == ".audit" {
        "qa-audit"
    } else if name == ".cache" {
        "app-cache"
    } else if [".dmg", ".msi", ".exe", ".pkg"].iter().any(|ext| lower.ends_with(ext)) {
        "installers"
    } else if lower.contains("archive") {
        "archives"
    } else if lower.contains("research") {
        "research"
    } else if lower.contains("trash") {
        "workspace-trash"
    } else {
        "repository"
    }
}

/// Whether `path` exists (by `lstat`); a missing path is not an error.
fn present(path: &Path) -> RkResult<bool> {
    match fs::symlink_metadata(path) {
        Ok(_) => Ok(true),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
        Err(e) => Err(io_at(path, e)),
    }
}

struct Collector {
    usage: Vec<Usage>,
    offenders: Vec<Offender>,
    errors: Vec<ReportError>,
}

impl Collector {
    fn scan(&mut self, path: &Path, managed: bool, app: Option<&str>, category: &str) {
        let outcome = (|| -> RkResult<Option<(u64, Vec<MeasuredRow>)>> {
            if !present(path)? {
                return Ok(None);
            }
            no_symlink_path(path)?;
            let mut rows = Some(Vec::new());
            let bytes = measure_tree(path, &mut rows)?;
            Ok(Some((bytes, rows.unwrap_or_default())))
        })();
        match outcome {
            Ok(None) => {}
            Ok(Some((bytes, rows))) => {
                self.usage.push(Usage { path: path.to_path_buf(), managed, app: app.map(str::to_string), category: category.to_string(), bytes });
                for row in rows {
                    self.offenders.push(Offender { row, managed, app: app.map(str::to_string), category: category.to_string() });
                }
            }
            Err(error) => self.errors.push(ReportError { path: path.to_path_buf(), error: error.message }),
        }
    }
}

/// App inferred from the identity's `canonicalRoot`: the last path segment ending in
/// `right` (case-insensitive), or `None`.
fn app_from_identity(path: &Path) -> Option<String> {
    let identity = read_value(&path.join("identity.json")).ok()?;
    let canonical = identity.get("canonicalRoot").and_then(|v| v.as_str()).unwrap_or("");
    canonical.split(['/', '\\']).rev().find(|part| part.to_ascii_lowercase().ends_with("right")).map(str::to_string)
}

/// Storage report.
pub fn storage_report(managed_root: &Path, apps: &[AppDir], external: &[PathBuf]) -> RkResult<StorageReport> {
    let mut collector = Collector { usage: Vec::new(), offenders: Vec::new(), errors: Vec::new() };
    for entry in entries(managed_root)? {
        if !entry.file_type().map(|t| t.is_dir()).unwrap_or(false) {
            continue;
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        let entry_path = managed_root.join(&name);
        if name == "runs" || name == "artifacts" {
            for app in entries(&entry_path)? {
                if app.file_type().map(|t| t.is_dir()).unwrap_or(false) {
                    let app_name = app.file_name().to_string_lossy().into_owned();
                    collector.scan(&entry_path.join(&app_name), true, Some(&app_name), &name);
                }
            }
        } else if name == "rightkit-build-control" || name == "build-control" {
            let broker_root = entry_path;
            for child in entries(&broker_root)? {
                let child_name = child.file_name().to_string_lossy().into_owned();
                let child_path = broker_root.join(&child_name);
                let is_dir = child.file_type().map(|t| t.is_dir()).unwrap_or(false);
                if child_name == "ws" && is_dir {
                    for workspace in entries(&child_path)? {
                        if workspace.file_type().map(|t| t.is_dir()).unwrap_or(false) {
                            let path = child_path.join(workspace.file_name());
                            let app = app_from_identity(&path);
                            collector.scan(&path, true, app.as_deref(), "workspace-build-cache");
                        }
                    }
                } else if child_name == "global" && is_dir {
                    for global in entries(&child_path)? {
                        let path = child_path.join(global.file_name());
                        collector.scan(&path, true, None, &global.file_name().to_string_lossy());
                    }
                } else {
                    collector.scan(&child_path, true, None, &format!("broker-{child_name}"));
                }
            }
        } else {
            collector.scan(&entry_path, true, None, &name);
        }
    }
    for item in apps {
        for entry in entries(&item.path)? {
            let name = entry.file_name().to_string_lossy().into_owned();
            if name != ".git" {
                collector.scan(&item.path.join(&name), false, Some(&item.app), category(&name));
            }
        }
    }
    for path in external {
        let resolved = resolve(path)?;
        let name = resolved.file_name().map(|n| n.to_string_lossy().into_owned()).unwrap_or_default();
        collector.scan(&resolved, false, None, category(&name));
    }

    let mut totals = Totals::default();
    for row in &collector.usage {
        if row.managed {
            totals.managed_bytes += row.bytes;
        } else {
            totals.unmanaged_bytes += row.bytes;
        }
        let key = format!("{}:{}", if row.managed { "managed" } else { "unmanaged" }, row.category);
        *totals.by_category.entry(key).or_insert(0) += row.bytes;
        if let Some(app) = row.app.as_deref().filter(|a| !a.is_empty()) {
            *totals.by_app.entry(app.to_string()).or_insert(0) += row.bytes;
        }
    }
    let mut offenders = collector.offenders;
    offenders.sort_by_key(|a| std::cmp::Reverse(a.row.bytes));
    offenders.truncate(30);
    Ok(StorageReport { usage: collector.usage, totals, top_offenders: offenders, errors: collector.errors })
}
