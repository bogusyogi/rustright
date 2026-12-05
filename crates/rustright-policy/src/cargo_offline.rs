//! Offline-first builds (rustright#104, #92). Cargo holds the package-cache lock in shared mode for a whole build, and a job that
//! must download takes it in exclusive mode, so one fetching job waits behind every running build and every build started after it
//! queues behind the fetch. A job whose lockfile needs nothing the cache does not already hold is run with `CARGO_NET_OFFLINE=true`:
//! Cargo then never asks for the exclusive lock and never waits on other builds.
//!
//! The check is strict, so offline never turns a build that would have fetched into one that fails: every registry package in
//! `Cargo.lock` must come from crates.io and have its `.crate` archive and its locked version in the index cache of crates.io's one
//! cache directory, and no package may come from git (its checkout is not proven present here). Anything else is not offline-ready and
//! the job runs as before: an unreadable lockfile; a package from any other registry (Cargo names a registry's directory by host and a
//! hash of its source this check does not compute, so a directory of the same host proves nothing about which registry filled it,
//! audit R02); more than one crates.io directory; or any source replacement (`replace-with`) or registry protocol setting (`protocol`)
//! in `CARGO_HOME` or a `.cargo/config` of the workspace or its ancestors, which would make Cargo read another directory.

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, OnceLock, PoisonError};
use std::time::{Duration, Instant};

/// The lockfile source of crates.io, the only registry this check trusts. Cargo keeps it under `index.crates.io-<hash>` (the sparse
/// protocol, the default).
const CRATES_IO: &str = "registry+https://github.com/rust-lang/crates.io-index";

/// How long a positive answer for one lockfile is reused (GB-117). Consecutive gate jobs of one snapshot carry the same `Cargo.lock`, and the walk below
/// reads two files per locked package (hundreds of milliseconds on Windows for a large lock, on the path between two jobs). The cache only grows while
/// the broker runs, so a package that was present is present a minute later; the one exception is something outside the broker deleting it, and then
/// Cargo's own offline refusal names the missing package and the job fails, never a different build. The configuration check and the digest of the lock
/// text are made on every call.
const READY_HOLD: Duration = Duration::from_secs(60);

/// The most threads one walk uses: the work is file-system latency, not computation.
const WALK_THREADS: usize = 8;

type ReadyKey = (PathBuf, String);

fn ready_memo() -> &'static Mutex<HashMap<ReadyKey, Instant>> {
    static MEMO: OnceLock<Mutex<HashMap<ReadyKey, Instant>>> = OnceLock::new();
    MEMO.get_or_init(Default::default)
}

/// Whether every package `lockfile` (a `Cargo.lock`) needs is already in `cargo_home`'s registry cache and index cache.
pub fn offline_ready(lockfile: &Path, cargo_home: &Path) -> bool {
    if registry_configured(lockfile, cargo_home) {
        return false;
    }
    let Ok(text) = std::fs::read_to_string(lockfile) else { return false };
    let key: ReadyKey = (cargo_home.to_path_buf(), rustright_core::sha256_hex(text.as_bytes()));
    let now = Instant::now();
    if ready_memo().lock().unwrap_or_else(PoisonError::into_inner).get(&key).is_some_and(|at| now.saturating_duration_since(*at) < READY_HOLD) {
        return true;
    }
    let ready = lock_text_ready(&text, cargo_home);
    if ready {
        let mut memo = ready_memo().lock().unwrap_or_else(PoisonError::into_inner);
        memo.retain(|_, at| now.saturating_duration_since(*at) < READY_HOLD);
        if memo.len() >= 64 {
            memo.clear();
        }
        memo.insert(key, now);
    }
    ready
}

/// The walk: every registry package of `text` has its archive and its index entry. The packages are checked on up to [`WALK_THREADS`] threads; the
/// answer is the same as checking them one after another (all of them present, or one absent one decides).
fn lock_text_ready(text: &str, cargo_home: &Path) -> bool {
    let Ok(lock) = toml::from_str::<toml::Table>(text) else { return false };
    let Some(packages) = lock.get("package").and_then(toml::Value::as_array) else { return false };
    let registry = cargo_home.join("registry");
    let mut directories: HashMap<&str, Option<String>> = HashMap::new();
    // Each registry package as (directory, name, version). A path dependency (a workspace member) needs nothing from the cache; an entry without a
    // name or version, or from a source that is not crates.io, ends the walk at once.
    let mut wanted: Vec<(String, &str, &str)> = Vec::new();
    for package in packages {
        let name = package.get("name").and_then(toml::Value::as_str);
        let version = package.get("version").and_then(toml::Value::as_str);
        let (Some(name), Some(version)) = (name, version) else { return false };
        let Some(source) = package.get("source").and_then(toml::Value::as_str) else { continue };
        match directories.entry(source).or_insert_with(|| registry_directory(&registry, source)) {
            Some(directory) => wanted.push((directory.clone(), name, version)),
            None => return false,
        }
    }
    let present = |(directory, name, version): &(String, &str, &str)| {
        registry.join("cache").join(directory).join(format!("{name}-{version}.crate")).is_file()
            && index_has_version(&registry.join("index").join(directory).join(".cache").join(index_cache_path(name)), version)
    };
    let threads = std::thread::available_parallelism().map_or(1, usize::from).clamp(1, WALK_THREADS).min(wanted.len().max(1));
    if threads <= 1 {
        return wanted.iter().all(present);
    }
    let failed = AtomicBool::new(false);
    let chunk = wanted.len().div_ceil(threads);
    std::thread::scope(|scope| {
        for part in wanted.chunks(chunk) {
            let (failed, present) = (&failed, &present);
            scope.spawn(move || {
                for entry in part {
                    if failed.load(Ordering::Relaxed) {
                        return;
                    }
                    if !present(entry) {
                        failed.store(true, Ordering::Relaxed);
                        return;
                    }
                }
            });
        }
    });
    !failed.load(Ordering::Relaxed)
}

/// Whether any Cargo configuration this build can read replaces a source or sets a registry protocol: `CARGO_HOME/config[.toml]`, or
/// `.cargo/config[.toml]` in the lockfile's directory or any ancestor. Either can send Cargo to a directory other than the one this check
/// reads. A configuration that cannot be read counts as setting them, so the answer never errs towards offline.
fn registry_configured(lockfile: &Path, cargo_home: &Path) -> bool {
    let mut files = vec![cargo_home.join("config.toml"), cargo_home.join("config")];
    for dir in lockfile.parent().into_iter().flat_map(Path::ancestors) {
        files.push(dir.join(".cargo").join("config.toml"));
        files.push(dir.join(".cargo").join("config"));
    }
    files.iter().any(|file| match std::fs::read_to_string(file) {
        Ok(text) => text.contains("replace-with") || text.contains("protocol"),
        Err(error) => error.kind() != std::io::ErrorKind::NotFound,
    })
}

/// The one directory name (`index.crates.io-<hash>`) under both `registry/index` and `registry/cache` that holds crates.io's files, or
/// `None` when `source` is not crates.io, no such directory exists in both, or more than one does (Cargo's hash changed and both
/// remain: which one Cargo reads is not known here, so neither is trusted).
///
/// Only crates.io is answered, and only under `index.crates.io`: the sparse protocol is Cargo's default and a protocol setting is refused
/// earlier (`registry_configured`), so that is the directory Cargo reads. A legacy `github.com-<hash>` git index left from older Cargo
/// is not used: offline Cargo would not read it. Any other registry is `None`: its directory is named by host and a hash of its source
/// this check does not compute, so a directory of the same host proves nothing about which registry filled it (audit R02).
fn registry_directory(registry: &Path, source: &str) -> Option<String> {
    if source != CRATES_IO {
        return None;
    }
    let names = |dir: PathBuf| -> Vec<String> {
        std::fs::read_dir(dir)
            .map(|entries| entries.filter_map(Result::ok).filter(|entry| entry.path().is_dir()).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect())
            .unwrap_or_default()
    };
    let caches = names(registry.join("cache"));
    let mut matching = names(registry.join("index"))
        .into_iter()
        .filter(|name| caches.contains(name))
        .filter(|name| name.rsplit_once('-').is_some_and(|(host, hash)| host == "index.crates.io" && !hash.is_empty() && hash.bytes().all(|b| b.is_ascii_hexdigit())));
    let first = matching.next()?;
    matching.next().is_none().then_some(first)
}

/// Whether the index cache entry at `file` lists `version`. Cargo's entry is a header, then `\0<version>\0<json>` per published version.
fn index_has_version(file: &Path, version: &str) -> bool {
    let Ok(bytes) = std::fs::read(file) else { return false };
    let needle = [b"\0", version.as_bytes(), b"\0"].concat();
    bytes.windows(needle.len()).any(|window| window == needle.as_slice())
}

/// The path of a crate's entry in a registry index (and its `.cache`), as Cargo lays it out: `1/a`, `2/ab`, `3/a/abc`, `ab/cd/abcd...`,
/// all lower-case.
fn index_cache_path(name: &str) -> PathBuf {
    let name = name.to_ascii_lowercase();
    let path = match name.len() {
        1 => format!("1/{name}"),
        2 => format!("2/{name}"),
        3 => format!("3/{}/{name}", &name[..1]),
        _ => format!("{}/{}/{name}", &name[..2], &name[2..4]),
    };
    PathBuf::from(path)
}

#[cfg(test)]
mod tests {
    use super::*;

    const CRATES: &str = "registry+https://github.com/rust-lang/crates.io-index";
    const DIRECTORY: &str = "index.crates.io-1949cf8c6b5b557f";

    fn package(name: &str, version: &str, source: Option<&str>) -> String {
        let source = source.map(|source| format!("source = \"{source}\"\n")).unwrap_or_default();
        format!("\n[[package]]\nname = \"{name}\"\nversion = \"{version}\"\n{source}")
    }

    fn cache_with(home: &Path, crates: &[(&str, &str)]) {
        std::fs::create_dir_all(home.join("registry").join("cache").join(DIRECTORY)).unwrap();
        for (name, version) in crates {
            std::fs::write(home.join("registry").join("cache").join(DIRECTORY).join(format!("{name}-{version}.crate")), b"x").unwrap();
            let entry = home.join("registry").join("index").join(DIRECTORY).join(".cache").join(index_cache_path(name));
            std::fs::create_dir_all(entry.parent().unwrap()).unwrap();
            std::fs::write(entry, [b"\x01\0".as_slice(), version.as_bytes(), b"\0{}"].concat()).unwrap();
        }
    }

    fn lock_in(dir: &Path, packages: &str) -> PathBuf {
        let lockfile = dir.join("work").join("Cargo.lock");
        std::fs::create_dir_all(dir.join("work")).unwrap();
        std::fs::write(&lockfile, format!("version = 3\n{packages}")).unwrap();
        lockfile
    }

    #[test]
    fn a_lock_whose_packages_are_all_cached_is_ready_and_a_missing_one_is_not() {
        let dir = tempfile::tempdir().unwrap();
        let packages = format!("{}{}{}", package("member", "0.1.0", None), package("serde", "1.0.0", Some(CRATES)), package("abcd", "2.0.0", Some(CRATES)));
        let lockfile = lock_in(dir.path(), &packages);
        let partial = dir.path().join("home-partial");
        cache_with(&partial, &[("serde", "1.0.0")]);
        assert!(!offline_ready(&lockfile, &partial), "abcd 2.0.0 is not cached");
        let full = dir.path().join("home-full");
        cache_with(&full, &[("serde", "1.0.0"), ("abcd", "2.0.0")]);
        assert!(offline_ready(&lockfile, &full));
    }

    #[test]
    fn a_wide_walk_finds_the_one_absent_package_among_many() {
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("home-wide");
        let names: Vec<String> = (0..200).map(|n| format!("crate{n:03}")).collect();
        let present: Vec<(&str, &str)> = names.iter().map(|n| (n.as_str(), "1.0.0")).filter(|(n, _)| *n != "crate137").collect();
        cache_with(&home, &present);
        let packages: String = names.iter().map(|name| package(name, "1.0.0", Some(CRATES))).collect();
        let lockfile = lock_in(dir.path(), &packages);
        assert!(!offline_ready(&lockfile, &home));
        cache_with(&home, &[("crate137", "1.0.0")]);
        assert!(offline_ready(&lockfile, &home));
    }

    #[test]
    fn a_positive_answer_is_reused_for_the_same_lock_text_only() {
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("home-memo");
        cache_with(&home, &[("serde", "1.0.0"), ("abcd", "2.0.0")]);
        let packages = format!("{}{}", package("serde", "1.0.0", Some(CRATES)), package("abcd", "2.0.0", Some(CRATES)));
        let lockfile = lock_in(dir.path(), &packages);
        assert!(offline_ready(&lockfile, &home));
        // The remembered answer outlives the files for its hold, so a second `true` proves the walk did not run again.
        std::fs::remove_dir_all(home.join("registry")).unwrap();
        assert!(offline_ready(&lockfile, &home));
        // A different lock text (one more package) is a different question and is walked.
        let changed = format!("{packages}{}", package("extra", "3.0.0", Some(CRATES)));
        let lockfile = lock_in(dir.path(), &changed);
        assert!(!offline_ready(&lockfile, &home));
    }

    #[test]
    fn a_registry_setting_still_refuses_whatever_was_remembered() {
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("home-config");
        cache_with(&home, &[("serde", "1.0.0")]);
        let lockfile = lock_in(dir.path(), &package("serde", "1.0.0", Some(CRATES)));
        assert!(offline_ready(&lockfile, &home));
        std::fs::write(home.join("config.toml"), "[source.crates-io]\nreplace-with = \"mirror\"\n").unwrap();
        assert!(!offline_ready(&lockfile, &home));
    }

    #[test]
    fn a_package_from_another_source_is_never_ready() {
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("home-git");
        cache_with(&home, &[("serde", "1.0.0")]);
        let lockfile = lock_in(dir.path(), &package("g", "0.1.0", Some("git+https://example.invalid/g#abc")));
        assert!(!offline_ready(&lockfile, &home));
    }
}
