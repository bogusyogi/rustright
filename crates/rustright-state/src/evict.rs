//! Selective eviction inside one app's target (BROKER-CONTRACT §3, Adrian 2026-10-29: "the build folder never
//! changes ... Disk-budget eviction is selective and per app: it removes only the least-recently-used stale
//! artifacts inside that app's target, never the whole target and never units the current commit uses; every
//! eviction is logged with what it removed and why.").
//!
//! Nothing here creates, retires or renames a generation. An eviction works inside the workspace's current
//! generation target and removes whole Cargo *units*: the `.fingerprint/<package>-<hash>` directory, the
//! `build/<package>-<hash>` directory and every `deps/*-<hash>.*` output that shares the unit's hash. The
//! fingerprint goes first, so a unit interrupted half way is simply rebuilt by Cargo (a unit with no fingerprint
//! is dirty), never trusted.
//!
//! # What counts as stale
//!
//! Eviction is smart, not blanket, and per app (Adrian, 2026-10-29). What the app's last good build needs is
//! protected: every unit of a locked package, at a locked version, built by the toolchain that last built the
//! target. The units of the current lockfile and the current toolchain are never evicted, whatever their profile
//! or target. A unit is stale only when one of these proves it:
//!
//! - `package-not-in-lockfile`: its package is not in the lockfile at all;
//! - `version-not-in-lockfile`: its dependency info (`deps/<crate>-<hash>.d`) names a registry source directory
//!   `<package>-<version>` whose version the lockfile does not carry;
//! - `old-toolchain`: its fingerprint records a `rustc` other than the current toolchain's;
//! - `superseded-fingerprint`: a locked unit of the current toolchain that a newer unit has replaced: same
//!   profile directory, package, fingerprint kind, target, profile, path, features, compile kind, rust flags,
//!   config and output kind (linked or metadata only), a different hash, and strictly older.
//!
//! The current toolchain, profile and target are what `LastGoodBuild` records: when a build succeeds the broker
//! writes the `rustc` hash Cargo's fingerprints carry (see [`ThinState::observed_rustc`]), the profile and the
//! target. They are never guessed from the fingerprints on disk. A record without them (a state file from before
//! they were recorded) leaves the current toolchain unknown, and neither toolchain rule applies. Cargo's
//! fingerprint is the only record of a unit's toolchain, so a unit whose fingerprint cannot be read is protected,
//! as is anything the rules cannot read (a path or git dependency, a missing dependency-info file, an
//! unrecognised name). A workspace is not evicted at all while the protected set is unknown: no recorded good
//! build, a good build of another generation, or a missing lockfile. A lockfile changed since that build does
//! not protect anything: stale is judged against the current lockfile.
//!
//! Stale units go least recently used first, by the newest modification time in the unit's fingerprint
//! directory, and the pass stops as soon as the byte goal is met. Every eviction is logged with its reason, per
//! unit (`why`) and per pass.
//!
//! # Exclusion
//!
//! The caller holds the workspace's scheduler Write permit (the broker's GC pass takes it with a non-queueing
//! `try_acquire`). This module also refuses a workspace with an active writer, a resident, or a pin, and
//! re-checks all of that, plus the workspace's `updatedAt` and `lastUsedAt`, under the transition lock that
//! `mark_running` takes before it renames anything.

use crate::fsops::{directory_size, mtime_ms};
use crate::model::{LastGoodBuild, State};
use crate::ThinState;
use rustright_core::RkResult;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::path::{Path, PathBuf};

/// Why a pass offered a workspace, when the caller does not say.
const DEFAULT_REASON: &str = "cache-budget-eviction";
/// Longest prefix of a dependency-info file read; the unit's own crate root is its first prerequisite.
const DEP_INFO_READ_LIMIT: usize = 16 * 1024;
/// Longest prefix of a unit's fingerprint JSON read. A longer one is unreadable, so its unit is protected.
const FINGERPRINT_READ_LIMIT: usize = 256 * 1024;

/// Options for [`ThinState::evict_stale_units`].
#[derive(Debug, Clone, Default)]
pub struct EvictOptions {
    pub reason: Option<String>,
    /// Bytes to free. `None` frees every stale unit (a time-based reason, not a budget).
    pub goal_bytes: Option<u64>,
    pub expected_generation: Option<u32>,
    /// `Some(None)` means "observed as null", `None` means "do not check".
    pub observed_updated_at: Option<Option<String>>,
    pub observed_last_used_at: Option<Option<String>>,
    pub grace_ms: u64,
}

/// One unit an eviction removed (or, in a plan, would remove).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EvictedUnit {
    /// The profile directory below the target, `/`-separated (`debug`, `x86_64-pc-windows-msvc/release`).
    pub profile: String,
    /// The unit's name: `<package>-<hash>`.
    pub unit: String,
    pub package: String,
    /// Why it was stale: `package-not-in-lockfile`, `version-not-in-lockfile`, `old-toolchain` or
    /// `superseded-fingerprint`.
    pub why: &'static str,
    pub bytes: u64,
    /// Newest modification time in the unit's fingerprint directory (milliseconds since the epoch).
    pub last_used_ms: u64,
}

/// What an eviction of one workspace's target removed. The generation is the one the workspace is still in.
#[derive(Debug, Clone, PartialEq)]
pub struct Evicted {
    pub workspace_key: String,
    pub canonical_root: String,
    pub generation: u32,
    /// Bytes removed (planned bytes for a plan).
    pub size_bytes: u64,
    pub reason: String,
    pub units: Vec<EvictedUnit>,
    /// Units left in place because the current lockfile and toolchain own them, or because nothing proved them stale.
    pub protected_units: usize,
    /// Units whose fingerprint could not be moved; they stay whole.
    pub failed_units: usize,
}

/// Why an eviction did nothing, as a stable kebab-case token.
pub type Declined = &'static str;

/// What the transition of an eviction hands back: the units moved, the count that failed to move, and the trash to purge.
type Transitioned = Result<(Vec<Unit>, usize, Vec<PathBuf>), Declined>;

#[derive(Debug, Clone)]
struct Unit {
    profile: String,
    name: String,
    package: String,
    why: &'static str,
    fingerprint: PathBuf,
    build: Option<PathBuf>,
    deps: Vec<PathBuf>,
    last_used_ms: u64,
    bytes: u64,
}

pub(crate) struct Plan {
    /// Stale units, least recently used first.
    stale: Vec<Unit>,
    protected: usize,
}

impl Plan {
    /// Bytes an eviction of every stale unit would free.
    pub(crate) fn reclaimable_bytes(&self) -> u64 {
        self.stale.iter().map(|unit| unit.bytes).sum()
    }

    pub(crate) fn stale_count(&self) -> usize {
        self.stale.len()
    }

    pub(crate) fn protected_count(&self) -> usize {
        self.protected
    }
}

struct Prepared {
    key: String,
    canonical_root: String,
    generation: u32,
    state: State,
    state_path: PathBuf,
    chosen: Vec<Unit>,
    protected: usize,
    reason: String,
}

/// Package name to the versions the lockfile carries, from the `[[package]]` tables of a `Cargo.lock`. Names are
/// normalised (`_` as `-`) so a lookup never misses a package over that spelling.
pub(crate) fn locked_packages(text: &str) -> BTreeMap<String, BTreeSet<String>> {
    fn value(line: &str, key: &str) -> Option<String> {
        let rest = line.strip_prefix(key)?.trim_start().strip_prefix('=')?.trim();
        Some(rest.strip_prefix('"')?.strip_suffix('"')?.to_string())
    }
    fn flush(name: &mut Option<String>, version: &mut Option<String>, out: &mut BTreeMap<String, BTreeSet<String>>) {
        if let Some(name) = name.take() {
            // A package with no version records an empty one, which stands for "any" (see `superseded`).
            out.entry(normalise(&name)).or_default().insert(version.take().unwrap_or_default());
        }
        *version = None;
    }
    let mut out = BTreeMap::new();
    let (mut name, mut version): (Option<String>, Option<String>) = (None, None);
    let mut in_package = false;
    for line in text.lines().map(str::trim) {
        if line == "[[package]]" {
            flush(&mut name, &mut version, &mut out);
            in_package = true;
        } else if line.starts_with('[') {
            flush(&mut name, &mut version, &mut out);
            in_package = false;
        } else if in_package {
            if let Some(found) = value(line, "name") {
                name = Some(found);
            } else if let Some(found) = value(line, "version") {
                version = Some(found);
            }
        }
    }
    flush(&mut name, &mut version, &mut out);
    out
}

fn normalise(package: &str) -> String {
    package.replace('_', "-")
}

fn is_hash(text: &str) -> bool {
    text.len() == 16 && text.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

/// `<package>-<hash>`: the name of a `.fingerprint` or `build` entry.
fn split_unit_name(name: &str) -> Option<(&str, &str)> {
    let (package, hash) = name.rsplit_once('-')?;
    (!package.is_empty() && is_hash(hash)).then_some((package, hash))
}

/// The unit hash of a `deps` output: the last `-<hash>` of the name before its first dot.
fn deps_hash(file_name: &str) -> Option<&str> {
    let stem = file_name.split('.').next()?;
    let (_, hash) = stem.rsplit_once('-')?;
    is_hash(hash).then_some(hash)
}

/// The registry source directory (`<package>-<version>`) a dependency-info file names first, if any.
fn registry_source_dir(dep_info: &str) -> Option<String> {
    let text = dep_info.replace('\\', "/");
    let marker = "registry/src/";
    let rest = &text[text.find(marker)? + marker.len()..];
    let mut parts = rest.split('/');
    let _index = parts.next()?;
    let directory = parts.next()?;
    (!directory.is_empty()).then(|| directory.to_string())
}

/// Whether a registry source directory proves the unit is of a version the lockfile does not carry. `None` when it
/// proves nothing (the directory is not `<package>-<version>`, or the lockfile gave the package no version).
fn superseded(package: &str, versions: &BTreeSet<String>, source_dir: &str) -> Option<bool> {
    if versions.contains("") {
        return None;
    }
    let version = source_dir.strip_prefix(package)?.strip_prefix('-')?;
    version.chars().next().filter(char::is_ascii_digit)?;
    Some(!versions.contains(version))
}

fn real_subdirs(dir: &Path) -> Vec<PathBuf> {
    let Ok(entries) = std::fs::read_dir(dir) else { return Vec::new() };
    let mut out: Vec<PathBuf> = entries.flatten().filter(|entry| entry.file_type().is_ok_and(|kind| kind.is_dir())).map(|entry| entry.path()).collect();
    out.sort();
    out
}

/// The profile directories of a target: `<target>/<profile>` and `<target>/<triple>/<profile>`, each recognised by
/// its `.fingerprint` directory. Returns the directory and its `/`-separated name below the target.
fn profile_dirs(target: &Path) -> Vec<(String, PathBuf)> {
    let is_profile = |dir: &Path| std::fs::symlink_metadata(dir.join(".fingerprint")).is_ok_and(|meta| meta.is_dir());
    let name_of = |dir: &Path| dir.strip_prefix(target).map(|rel| rel.components().map(|c| c.as_os_str().to_string_lossy().into_owned()).collect::<Vec<_>>().join("/")).unwrap_or_default();
    let mut out = Vec::new();
    for first in real_subdirs(target) {
        if is_profile(&first) {
            out.push((name_of(&first), first));
            continue;
        }
        for second in real_subdirs(&first) {
            if is_profile(&second) {
                out.push((name_of(&second), second));
            }
        }
    }
    out
}

/// Every `deps` output that carries a unit hash, by hash. Real files and real directories only (a `.dSYM`
/// bundle is a directory); a link is never followed or touched.
fn deps_by_hash(deps: &Path) -> HashMap<String, Vec<PathBuf>> {
    let mut index: HashMap<String, Vec<PathBuf>> = HashMap::new();
    let Ok(entries) = std::fs::read_dir(deps) else { return index };
    for entry in entries.flatten() {
        let Some(name) = entry.file_name().to_str().map(str::to_owned) else { continue };
        let Some(hash) = deps_hash(&name) else { continue };
        if entry.file_type().is_ok_and(|kind| kind.is_file() || kind.is_dir()) {
            index.entry(hash.to_string()).or_default().push(entry.path());
        }
    }
    for files in index.values_mut() {
        files.sort();
    }
    index
}

fn path_bytes(path: &Path) -> u64 {
    match std::fs::symlink_metadata(path) {
        Ok(meta) if meta.is_dir() => directory_size(path).unwrap_or(0),
        Ok(meta) => meta.len(),
        Err(_) => 0,
    }
}

/// Newest modification time of a unit's fingerprint directory and the files directly in it.
fn last_used_ms(fingerprint: &Path) -> u64 {
    let mut newest = mtime_ms(fingerprint);
    if let Ok(entries) = std::fs::read_dir(fingerprint) {
        for entry in entries.flatten() {
            newest = newest.max(mtime_ms(&entry.path()));
        }
    }
    newest
}

fn read_prefix(path: &Path, limit: usize) -> Option<String> {
    use std::io::Read;
    let mut buffer = Vec::new();
    std::fs::File::open(path).ok()?.take(limit as u64).read_to_end(&mut buffer).ok()?;
    Some(String::from_utf8_lossy(&buffer).into_owned())
}

/// What a unit's fingerprint says about how it was built.
struct Identity {
    /// Cargo's hash of the compiler that built it.
    rustc: u64,
    /// Everything else that makes two units the same build of the same thing: a newer unit with the same group
    /// and a different hash replaces an older one.
    group: String,
}

/// The identity a unit's fingerprint JSON (`<kind>-<name>.json`) records. `None` when there is not exactly one
/// such file, or it cannot be read or lacks `rustc` or `target`.
fn read_identity(fingerprint: &Path, outputs: &[PathBuf]) -> Option<Identity> {
    let mut files: Vec<PathBuf> = std::fs::read_dir(fingerprint).ok()?.flatten().map(|entry| entry.path()).filter(|path| path.extension().is_some_and(|extension| extension == "json")).collect();
    files.sort();
    let [file] = files.as_slice() else { return None };
    let value: serde_json::Value = serde_json::from_str(&read_prefix(file, FINGERPRINT_READ_LIMIT)?).ok()?;
    let rustc = value.get("rustc")?.as_u64()?;
    value.get("target")?;
    let field = |key: &str| value.get(key).map(ToString::to_string).unwrap_or_default();
    // A check build and a full build of one crate differ only in what they write: a metadata-only unit is not
    // replaced by a linked one.
    let linked = outputs.iter().any(|path| !matches!(path.extension().and_then(|extension| extension.to_str()), Some("rmeta" | "d")));
    let kind = file.file_name().map(|name| name.to_string_lossy().into_owned()).unwrap_or_default();
    let group = [kind, field("target"), field("profile"), field("path"), field("features"), field("compile_kind"), field("rustflags"), field("config"), linked.to_string()].join("|");
    Some(Identity { rustc, group })
}

/// One unit as the first look found it.
struct Scanned {
    profile: String,
    name: String,
    package: String,
    fingerprint: PathBuf,
    build: PathBuf,
    outputs: Vec<PathBuf>,
    last_used_ms: u64,
    /// Set when the lockfile alone proves the unit stale.
    why: Option<&'static str>,
    /// Read only for a unit of a locked package at a locked version.
    identity: Option<Identity>,
}

impl Scanned {
    fn into_unit(self, why: &'static str) -> Unit {
        let build = std::fs::symlink_metadata(&self.build).ok().filter(|meta| meta.is_dir()).map(|_| self.build);
        let bytes = path_bytes(&self.fingerprint) + build.as_deref().map_or(0, path_bytes) + self.outputs.iter().map(|path| path_bytes(path)).sum::<u64>();
        Unit { profile: self.profile, name: self.name, package: self.package, why, fingerprint: self.fingerprint, build, deps: self.outputs, last_used_ms: self.last_used_ms, bytes }
    }
}

/// The `rustc` of the most recently used readable unit of a locked package, which is the toolchain a build that
/// just ended left the target with. `None` when no unit is readable or two toolchains tie for the newest. Used
/// only to record a good build; eviction reads the record, never this.
fn newest_rustc(units: &[Scanned]) -> Option<u64> {
    let newest = units.iter().filter(|unit| unit.identity.is_some()).map(|unit| unit.last_used_ms).max()?;
    let mut rustcs = units.iter().filter(|unit| unit.last_used_ms == newest).filter_map(|unit| unit.identity.as_ref()).map(|identity| identity.rustc);
    let first = rustcs.next()?;
    rustcs.all(|rustc| rustc == first).then_some(first)
}

/// Every unit of one target as the first look finds it, and the count of entries too oddly named to be units.
fn scan_target(target: &Path, locked: &BTreeMap<String, BTreeSet<String>>) -> (Vec<Scanned>, usize) {
    let mut units = Vec::new();
    let mut protected = 0usize;
    for (profile, dir) in profile_dirs(target) {
        let deps = deps_by_hash(&dir.join("deps"));
        let Ok(entries) = std::fs::read_dir(dir.join(".fingerprint")) else { continue };
        let mut names: Vec<(String, PathBuf)> =
            entries.flatten().filter(|entry| entry.file_type().is_ok_and(|kind| kind.is_dir())).filter_map(|entry| Some((entry.file_name().to_str()?.to_string(), entry.path()))).collect();
        names.sort();
        for (name, fingerprint) in names {
            let Some((package, hash)) = split_unit_name(&name) else {
                protected += 1;
                continue;
            };
            let outputs = deps.get(hash).cloned().unwrap_or_default();
            let (why, identity) = match locked.get(&normalise(package)) {
                None => (Some("package-not-in-lockfile"), None),
                Some(versions) => {
                    let source = outputs
                        .iter()
                        .find(|path| path.extension().is_some_and(|extension| extension == "d"))
                        .and_then(|path| read_prefix(path, DEP_INFO_READ_LIMIT))
                        .and_then(|text| registry_source_dir(&text));
                    match source.and_then(|directory| superseded(package, versions, &directory)) {
                        Some(true) => (Some("version-not-in-lockfile"), None),
                        _ => (None, read_identity(&fingerprint, &outputs)),
                    }
                }
            };
            units.push(Scanned {
                profile: profile.clone(),
                package: package.to_string(),
                build: dir.join("build").join(&name),
                last_used_ms: last_used_ms(&fingerprint),
                name,
                fingerprint,
                outputs,
                why,
                identity,
            });
        }
    }
    (units, protected)
}

/// Splits one target into stale units (least recently used first) and a count of protected ones. `current` is the
/// `rustc` hash of the toolchain the last good build used; `None` when it is not known, which switches both
/// toolchain rules off.
fn plan_target(target: &Path, locked: &BTreeMap<String, BTreeSet<String>>, current: Option<u64>) -> Plan {
    let (units, mut protected) = scan_target(target, locked);
    // Per profile directory, package and group, when the newest unit of the current toolchain was last used.
    let mut newest: HashMap<(String, String, String), u64> = HashMap::new();
    for unit in &units {
        if let (None, Some(identity), Some(rustc)) = (unit.why, &unit.identity, current) {
            if identity.rustc == rustc {
                let seen = newest.entry((unit.profile.clone(), unit.package.clone(), identity.group.clone())).or_insert(0);
                *seen = (*seen).max(unit.last_used_ms);
            }
        }
    }
    let toolchain_why = |unit: &Scanned| -> Option<&'static str> {
        let (rustc, identity) = (current?, unit.identity.as_ref()?);
        if identity.rustc != rustc {
            return Some("old-toolchain");
        }
        let newest = newest.get(&(unit.profile.clone(), unit.package.clone(), identity.group.clone()))?;
        (unit.last_used_ms < *newest).then_some("superseded-fingerprint")
    };
    let total = units.len();
    let mut stale: Vec<Unit> = units.into_iter().filter_map(|unit| unit.why.or_else(|| toolchain_why(&unit)).map(|why| unit.into_unit(why))).collect();
    protected += total - stale.len();
    stale.sort_by(|a, b| a.last_used_ms.cmp(&b.last_used_ms).then_with(|| a.profile.cmp(&b.profile)).then_with(|| a.name.cmp(&b.name)));
    Plan { stale, protected }
}

impl ThinState {
    /// The `rustc` hash (Cargo's, as its fingerprints carry it, in decimal) of the toolchain that just built
    /// `root`'s current target: the one of the most recently used readable unit of a locked package. `None` when
    /// it cannot be told (no lockfile, no readable unit, two toolchains tie for the newest). The broker records it
    /// in `LastGoodBuild` when a build succeeds. Changes nothing.
    pub fn observed_rustc(&self, root: &Path) -> RkResult<Option<String>> {
        let ws = self.workspace_cached(root)?;
        let state = self.read_state(&ws.state_path)?;
        let Ok(lock_bytes) = std::fs::read(crate::split_slot(Path::new(&ws.canonical_root)).0.join("Cargo.lock")) else { return Ok(None) };
        let locked = locked_packages(&String::from_utf8_lossy(&lock_bytes));
        let layout = self.layout(&ws.directory, state.current_generation, &state)?;
        let (units, _) = scan_target(&layout.target, &locked);
        Ok(newest_rustc(&units).map(|rustc| rustc.to_string()))
    }

    /// Decides, without changing anything, which stale units an eviction of `root`'s target would remove.
    /// `Err(reason)` inside the result says why nothing would be removed. Needs no exclusion.
    pub fn plan_unit_eviction(&self, root: &Path, opts: &EvictOptions) -> RkResult<Result<Evicted, Declined>> {
        Ok(self.prepare_eviction(root, opts)?.map(|prepared| prepared.report(0)))
    }

    /// Removes stale units from `root`'s current target, least recently used first, until `opts.goal_bytes` is
    /// met (all of them when it is `None`). The caller holds the workspace's Write permit. The generation is
    /// never changed and no unit of the last good build's lockfile and current toolchain is touched.
    pub fn evict_stale_units(&self, root: &Path, opts: &EvictOptions) -> RkResult<Result<Evicted, Declined>> {
        let prepared = match self.prepare_eviction(root, opts)? {
            Ok(prepared) => prepared,
            Err(declined) => return Ok(Err(declined)),
        };
        let outcome = self.transition(&prepared.key, || -> RkResult<Transitioned> {
            let now = self.read_state(&prepared.state_path)?;
            let changed = now.current_generation != prepared.generation
                || now.active.is_some()
                || !now.residents.is_empty()
                || now.is_pinned(prepared.generation)
                || now.updated_at != prepared.state.updated_at
                || now.last_used_at != prepared.state.last_used_at;
            if changed {
                return Ok(Err("workspace-changed"));
            }
            let (mut moved, mut failed, mut trash) = (Vec::new(), 0usize, Vec::new());
            for unit in &prepared.chosen {
                let label = format!("{}-unit-{}", prepared.key, unit.name);
                // The fingerprint first: with it gone Cargo treats the unit as dirty. If it cannot be moved the
                // unit stays whole.
                match self.retire_to_trash(&label, &unit.fingerprint) {
                    Ok(path) => trash.push(path),
                    Err(_) => {
                        failed += 1;
                        continue;
                    }
                }
                for path in unit.build.iter().chain(unit.deps.iter()) {
                    if let Ok(moved_to) = self.retire_to_trash(&label, path) {
                        trash.push(moved_to);
                    }
                }
                moved.push(unit.clone());
            }
            if !moved.is_empty() {
                // Eviction is not use: `lastUsedAt` and `updatedAt` keep the workspace's place in the LRU order.
                let mut next = now.clone();
                next.size_dirty = Some(true);
                // The recorded measurement drops by what was removed, so a budget check that reads it right after this pass
                // (a compile's admission) sees the space the pass freed instead of refusing the build on the old figure.
                let removed: u64 = moved.iter().map(|unit: &Unit| unit.bytes).sum();
                if next.last_measured_generation == Some(next.current_generation) {
                    next.last_measured_bytes = next.last_measured_bytes.map(|bytes| bytes.saturating_sub(removed));
                }
                self.write_state(&prepared.state_path, &next)?;
            }
            Ok(Ok((moved, failed, trash)))
        })?;
        let (moved, failed, trash) = match outcome {
            Ok(done) => done,
            Err(declined) => return Ok(Err(declined)),
        };
        // Deleted outside the transition lock; a failure stays in trash for the next pass to purge.
        for path in trash {
            let _ = self.remove_trash_entry(&path);
        }
        if moved.is_empty() {
            return Ok(Err("nothing-moved"));
        }
        let done = Prepared { chosen: moved, ..prepared };
        Ok(Ok(done.report(failed)))
    }

    fn prepare_eviction(&self, root: &Path, opts: &EvictOptions) -> RkResult<Result<Prepared, Declined>> {
        // Never decides adoption: a dry run changes nothing, and the caller may hold a build permit.
        let ws = self.workspace_cached(root)?;
        let state = self.read_state(&ws.state_path)?;
        let generation = state.current_generation;
        if state.active.is_some() || !state.residents.is_empty() {
            return Ok(Err("workspace-in-use"));
        }
        if state.is_pinned(generation) {
            return Ok(Err("generation-pinned"));
        }
        if opts.expected_generation.is_some_and(|expected| expected != generation) {
            return Ok(Err("workspace-changed"));
        }
        if opts.observed_updated_at.as_ref().is_some_and(|observed| observed != &state.updated_at) || opts.observed_last_used_at.as_ref().is_some_and(|observed| observed != &state.last_used_at) {
            return Ok(Err("workspace-changed"));
        }
        let now = crate::time::ms_from_iso(&self.timestamp()).unwrap_or(0);
        let touched = crate::time::ms_or_zero(state.last_used_at.as_deref()).max(crate::time::ms_or_zero(state.updated_at.as_deref()));
        if opts.grace_ms > 0 && touched > 0 && now.saturating_sub(touched) < opts.grace_ms {
            return Ok(Err("within-grace"));
        }
        let layout = self.layout(&ws.directory, generation, &state)?;
        let plan = match plan_current_target(&state, &ws.canonical_root, generation, &layout.target) {
            Ok(plan) => plan,
            Err(declined) => return Ok(Err(declined)),
        };
        if plan.stale.is_empty() {
            return Ok(Err("nothing-stale"));
        }
        let mut chosen = Vec::new();
        let mut freed = 0u64;
        for unit in plan.stale {
            if opts.goal_bytes.is_some_and(|goal| freed >= goal) {
                break;
            }
            freed = freed.saturating_add(unit.bytes);
            chosen.push(unit);
        }
        if chosen.is_empty() {
            return Ok(Err("goal-met"));
        }
        let protected = plan.protected;
        Ok(Ok(Prepared {
            key: ws.key,
            canonical_root: ws.canonical_root,
            generation,
            state,
            state_path: ws.state_path,
            chosen,
            protected,
            reason: opts.reason.clone().unwrap_or_else(|| DEFAULT_REASON.to_string()),
        }))
    }
}

/// The read-only plan of one workspace's current target: the stale units an eviction would remove and the protected ones it keeps. The protected set is
/// the current `Cargo.lock` and the last good build's toolchain; without a good build of this generation, a readable lockfile with
/// packages and an existing target, nothing is known to be stale and the answer is the `Declined` token saying which. One function for the eviction
/// ([`ThinState::prepare_eviction`]) and the retention report, so the two never disagree about what is reclaimable (GB-80). Changes nothing.
pub(crate) fn plan_current_target(state: &crate::model::State, canonical_root: &str, generation: u32, target: &Path) -> Result<Plan, Declined> {
    let Some(last) = state.last_good_build.as_ref().filter(|last| last.generation == generation) else {
        return Err("no-good-build-recorded");
    };
    let lock_path = crate::split_slot(Path::new(canonical_root)).0.join("Cargo.lock");
    let Ok(lock_bytes) = std::fs::read(&lock_path) else { return Err("no-lockfile") };
    // Stale is judged against the current `Cargo.lock`, not the last good build's: a changed lockfile makes
    // the old build's units stale, it does not make the target untrimmable.
    let locked = locked_packages(&String::from_utf8_lossy(&lock_bytes));
    if locked.is_empty() {
        return Err("lockfile-has-no-packages");
    }
    if !std::fs::symlink_metadata(target).is_ok_and(|meta| meta.is_dir()) {
        return Err("target-missing");
    }
    Ok(plan_target(target, &locked, recorded_rustc(last)))
}

/// The `rustc` hash of the toolchain the last good build used, when its record names the toolchain, the profile
/// and the target. A record from before they were recorded, or one whose `rustc` is not a Cargo hash, names none.
fn recorded_rustc(last: &LastGoodBuild) -> Option<u64> {
    last.profile.as_deref().filter(|profile| !profile.is_empty())?;
    last.target.as_deref().filter(|target| !target.is_empty())?;
    last.rustc.as_deref()?.parse().ok()
}

impl Prepared {
    fn report(&self, failed: usize) -> Evicted {
        Evicted {
            workspace_key: self.key.clone(),
            canonical_root: self.canonical_root.clone(),
            generation: self.generation,
            size_bytes: self.chosen.iter().map(|unit| unit.bytes).sum(),
            reason: self.reason.clone(),
            units: self
                .chosen
                .iter()
                .map(|unit| EvictedUnit { profile: unit.profile.clone(), unit: unit.name.clone(), package: unit.package.clone(), why: unit.why, bytes: unit.bytes, last_used_ms: unit.last_used_ms })
                .collect(),
            protected_units: self.protected,
            failed_units: failed,
        }
    }
}
