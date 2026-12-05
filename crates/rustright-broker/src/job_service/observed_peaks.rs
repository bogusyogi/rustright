//! Measured memory per kind of root.
//!
//! Every job's process tree is sampled while it runs; the peak is written to its receipt and folded here, per
//! (workspace key, command class, profile), into an exponentially weighted figure that survives restarts.
//! Admission asks this table what a root will really need: the scheduler's live memory guard then compares the
//! observed figure (plus headroom) with the host's free memory, and uses the one-unit-per-job estimate only
//! for a kind of root it has never measured.

use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Mutex;

/// Weight of the newest observation.
const ALPHA: f64 = 0.3;
const FILE_VERSION: u32 = 1;
/// A figure not refreshed for this long is dropped: the kind of root it measured is gone.
const RETENTION_MS: u64 = 30 * 24 * 60 * 60 * 1000;
/// Most keys kept; the oldest are evicted first.
const MAX_KEYS: usize = 5000;

/// Drops entries older than [`RETENTION_MS`], then the oldest beyond [`MAX_KEYS`].
fn prune(table: &mut BTreeMap<String, Observed>, now_ms: u64) {
    table.retain(|_, entry| now_ms.saturating_sub(entry.updated_at_ms) <= RETENTION_MS);
    if table.len() > MAX_KEYS {
        let mut by_age: Vec<(u64, String)> = table.iter().map(|(key, entry)| (entry.updated_at_ms, key.clone())).collect();
        by_age.sort_unstable();
        for (_, key) in by_age.into_iter().take(table.len() - MAX_KEYS) {
            table.remove(&key);
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Observed {
    /// Exponentially weighted peak, bytes.
    pub weighted_peak_bytes: f64,
    /// Largest peak ever seen, bytes.
    pub max_peak_bytes: u64,
    pub jobs: u64,
    pub updated_at_ms: u64,
}

#[derive(Serialize, Deserialize, Default)]
struct File {
    version: u32,
    peaks: BTreeMap<String, Observed>,
}

/// The table key for a root: its workspace, command class (`BUILD`, `TEST`, `ANALYSIS`) and cache profile.
pub fn peak_key(workspace_key: &str, command_class: &str, profile: &str) -> String {
    format!("{workspace_key}|{command_class}|{profile}")
}

/// Everything that makes one kind of root a different memory population from another (GB-88): the repository workspace, command class and profile
/// (the coarse key's own dimensions), and the target triple, the component and feature selection (`argv_identity`) and the toolchain.
pub struct Cohort<'a> {
    pub workspace_key: &'a str,
    pub command_class: &'a str,
    pub profile: &'a str,
    pub triple: Option<&'a str>,
    /// `argv_identity` of the command line: selected packages, features, `--workspace`, `--exclude`.
    pub selection: &'a str,
    /// The toolchain identity, digested by the caller; empty is unknown.
    pub toolchain: &'a str,
}

/// The versioned exact-cohort key. A key without the `v2|` prefix is a coarse (workspace, class, profile) entry: every older reading, kept as the fallback.
pub fn cohort_key(cohort: &Cohort<'_>) -> String {
    let toolchain = if cohort.toolchain.is_empty() { "unknown" } else { cohort.toolchain };
    format!("v2|{}|{}|{}|{}|{}|{toolchain}", cohort.workspace_key, cohort.command_class, cohort.profile, cohort.triple.unwrap_or("host"), cohort.selection)
}

/// How closely a figure from the table matches the root it was asked for (GB-88): the exact cohort's own, or the coarse series that mixes populations.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Fidelity {
    Exact,
    Coarse,
}

impl Fidelity {
    pub fn wire(self) -> &'static str {
        match self {
            Self::Exact => "exact",
            Self::Coarse => "coarse",
        }
    }
}

pub struct ObservedPeaks {
    path: PathBuf,
    table: Mutex<BTreeMap<String, Observed>>,
    /// Held across snapshot, temp write and rename so publication order equals revision order.
    publication: Mutex<()>,
}

impl ObservedPeaks {
    /// `<control root>/state/observed-peaks.json`.
    pub fn path_in(control_root: &Path) -> PathBuf {
        control_root.join("state").join("observed-peaks.json")
    }

    /// Loads the table. A missing file is an empty table; an unreadable one is also empty (the error is returned
    /// so the caller can log it) because a lost figure only means falling back to the estimate.
    pub fn load(path: PathBuf) -> (Self, Option<String>) {
        let (mut table, problem) = match std::fs::read(&path) {
            Ok(bytes) => match serde_json::from_slice::<File>(&bytes) {
                Ok(file) if file.version == FILE_VERSION => (file.peaks, None),
                Ok(file) => (BTreeMap::new(), Some(format!("observed-peaks version {} is not supported", file.version))),
                Err(error) => (BTreeMap::new(), Some(format!("observed-peaks.json is unreadable: {error}"))),
            },
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => (BTreeMap::new(), None),
            Err(error) => (BTreeMap::new(), Some(format!("observed-peaks.json cannot be read: {error}"))),
        };
        let now_ms = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |elapsed| elapsed.as_millis() as u64);
        prune(&mut table, now_ms);
        (Self { path, table: Mutex::new(table), publication: Mutex::new(()) }, problem)
    }

    fn table(&self) -> std::sync::MutexGuard<'_, BTreeMap<String, Observed>> {
        self.table.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    /// What admission should assume a root of this kind needs, in whole bytes, when one has been recorded:
    /// the highest peak seen, never less than the weighted figure. The weighted peak alone over-commits
    /// memory: on the Mac on 11 October one kind of test averaged 0.5 GiB and peaked at 1.65 GiB.
    pub fn observed(&self, key: &str) -> Option<u64> {
        self.table().get(key).map(|entry| (entry.weighted_peak_bytes.ceil() as u64).max(entry.max_peak_bytes))
    }

    /// What admission assumes for a root: its exact cohort's figure when it has one, else the coarse series' (marked [`Fidelity::Coarse`]: the highest peak of
    /// every population of that workspace, class and profile, conservative by construction and never an exact baseline), else nothing.
    pub fn observed_cohort(&self, exact_key: &str, coarse_key: &str) -> Option<(u64, Fidelity)> {
        self.observed(exact_key).map(|bytes| (bytes, Fidelity::Exact)).or_else(|| self.observed(coarse_key).map(|bytes| (bytes, Fidelity::Coarse)))
    }

    /// Folds one job's measured peak in and persists the table atomically (temp file, then rename).
    pub fn record(&self, key: &str, peak_bytes: u64, now_ms: u64) -> std::io::Result<()> {
        if peak_bytes == 0 {
            return Ok(());
        }
        {
            let mut table = self.table();
            let next = match table.get(key) {
                Some(old) => Observed {
                    weighted_peak_bytes: ALPHA * peak_bytes as f64 + (1.0 - ALPHA) * old.weighted_peak_bytes,
                    max_peak_bytes: old.max_peak_bytes.max(peak_bytes),
                    jobs: old.jobs + 1,
                    updated_at_ms: now_ms,
                },
                None => Observed { weighted_peak_bytes: peak_bytes as f64, max_peak_bytes: peak_bytes, jobs: 1, updated_at_ms: now_ms },
            };
            table.insert(key.to_owned(), next);
            prune(&mut table, now_ms);
        }
        self.persist()
    }

    /// Folds in the peak of a job that failed or was cancelled. It ran for only part of its work, so its peak
    /// is a lower bound: it can raise the highest peak seen, and never moves the weighted figure or the job
    /// count. Without it a kind of root that always dies heavy would never be known to be heavy.
    pub fn record_lower_bound(&self, key: &str, peak_bytes: u64, now_ms: u64) -> std::io::Result<()> {
        if peak_bytes == 0 {
            return Ok(());
        }
        {
            let mut table = self.table();
            let next = match table.get(key) {
                Some(old) if old.max_peak_bytes >= peak_bytes => return Ok(()),
                Some(old) => Observed { max_peak_bytes: peak_bytes, updated_at_ms: now_ms, ..*old },
                None => Observed { weighted_peak_bytes: peak_bytes as f64, max_peak_bytes: peak_bytes, jobs: 0, updated_at_ms: now_ms },
            };
            table.insert(key.to_owned(), next);
            prune(&mut table, now_ms);
        }
        self.persist()
    }

    /// Serializes the current table and publishes it under the publication lock, so a slower writer can never leave an older snapshot over a newer one.
    fn persist(&self) -> std::io::Result<()> {
        super::history_file::publish(&self.publication, &self.path, || {
            let file = File { version: FILE_VERSION, peaks: self.table().clone() };
            let mut bytes = serde_json::to_vec_pretty(&file).map_err(std::io::Error::other)?;
            bytes.push(b'\n');
            Ok(bytes)
        })
    }
}

// Stable scheduler memory-cohort keys; no history or forecasting.
/// The key of a workspace root: a digest, so a file name is bounded and never a path.
pub(super) fn workspace_key(root: &str) -> String {
    use sha2::{Digest, Sha256};
    hex::encode(Sha256::digest(root.as_bytes()))[..24].to_owned()
}

/// What of a cargo command line selects which units exist and how they hash: feature flags and package selection (feature unification, and so the unit
/// hash, depends on both). It keys the duration forecast and the observed peaks.
/// Everything else (`--jobs`, `--message-format`, the subcommand) leaves a unit's fingerprint where it was. Order-insensitive.
pub(super) fn argv_identity(argv: &[String]) -> String {
    use sha2::{Digest, Sha256};
    const VALUED: [&str; 8] = ["--features", "-F", "--package", "-p", "--exclude", "--manifest-path", "--bin", "--example"];
    const FLAGS: [&str; 4] = ["--all-features", "--no-default-features", "--workspace", "--all"];
    let cargo = argv.split(|v| v == "--").next().unwrap_or(argv);
    let mut parts = std::collections::BTreeSet::new();
    let mut at = 0;
    while at < cargo.len() {
        let value = cargo[at].as_str();
        if FLAGS.contains(&value) {
            parts.insert(value.to_owned());
        } else if VALUED.contains(&value) {
            parts.insert(format!("{value}={}", cargo.get(at + 1).map_or("", String::as_str)));
            at += 1;
        } else if let Some((name, _)) = value.split_once('=').filter(|(name, _)| VALUED.contains(name)) {
            parts.insert(value.to_owned());
            let _ = name;
        }
        at += 1;
    }
    let mut digest = Sha256::new();
    for part in &parts {
        digest.update(part.as_bytes());
        digest.update([0]);
    }
    hex::encode(digest.finalize())[..12].to_owned()
}
