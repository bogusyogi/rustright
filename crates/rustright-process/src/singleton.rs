//! Thin-broker singleton guard: a `broker-lock` directory holding `owner.json`,
//! taken by `mkdir` and released by rename-then-remove. Stale owners (dead PID,
//! or a PID reused by another process) are rotated aside.
//!
//! `owner.json` holds `identity` as a string (`darwin:<pid>:<lstart>`) and, alongside
//! it, the structured `processIdentity`. An owner without `processIdentity` is judged
//! by the identity string alone.

use crate::identity::{identity_state, node_identity_token, pid_present, process_identity, IdentityState};
use rustright_core::{Clock, ProcessIdentity};
use serde::{Deserialize, Serialize};
use std::collections::hash_map::RandomState;
use std::fmt::Write as _;
use std::fs;
use std::hash::{BuildHasher, Hasher};
use std::io;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};

const LOCK_DIR: &str = "broker-lock";
const OWNER_FILE: &str = "owner.json";
const MAX_ATTEMPTS: usize = 4;
/// How long a lock directory with no readable owner file counts as live: the acquirer creates the directory, then writes the owner.
const OWNER_GRACE: std::time::Duration = std::time::Duration::from_secs(10);
static NONCE_COUNTER: AtomicU64 = AtomicU64::new(0);

/// The recorded owner of the singleton lock.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SingletonOwner {
    pub pid: u32,
    /// String-format identity (`darwin:<pid>:<lstart>`); `None` when unreadable (a present PID is then live).
    pub identity: Option<String>,
    /// Structured identity written by RustRight; may be absent.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub process_identity: Option<ProcessIdentity>,
    pub token: String,
    pub acquired_at: String,
}

#[derive(Debug, thiserror::Error)]
pub enum SingletonError {
    /// Another live broker owns the state root. `owner` is `None` when the
    /// owner file is missing or unreadable.
    #[error("RustRight thin broker is already running")]
    AlreadyRunning { owner: Option<Box<SingletonOwner>> },
    #[error("broker singleton acquisition raced too many times")]
    LockRace,
    #[error("broker singleton ownership changed before release")]
    OwnershipChanged,
    #[error(transparent)]
    Io(#[from] io::Error),
}

impl SingletonError {
    /// Wire code. `None` for plain I/O failures.
    pub fn code(&self) -> Option<&'static str> {
        match self {
            Self::AlreadyRunning { .. } => Some("RK_BROKER_ALREADY_RUNNING"),
            Self::LockRace => Some("RK_BROKER_LOCK_RACE"),
            Self::OwnershipChanged | Self::Io(_) => None,
        }
    }
}

/// A held singleton. Release it explicitly. A dropped guard leaves the lock in
/// place, and the next broker reclaims it once this owner is provably gone.
#[derive(Debug)]
pub struct SingletonGuard {
    lock_path: PathBuf,
    owner: SingletonOwner,
    released: bool,
}

impl SingletonGuard {
    pub fn owner(&self) -> &SingletonOwner {
        &self.owner
    }

    pub fn lock_path(&self) -> &Path {
        &self.lock_path
    }

    /// Releases the lock. `Ok(false)` if already released. Fails with
    /// `OwnershipChanged` when another owner has taken the lock.
    pub fn release(&mut self) -> Result<bool, SingletonError> {
        if self.released {
            return Ok(false);
        }
        let current = read_owner(&self.lock_path.join(OWNER_FILE));
        if current.as_ref().map(|owner| owner.token.as_str()) != Some(self.owner.token.as_str()) {
            return Err(SingletonError::OwnershipChanged);
        }
        let released_path = self.lock_path.with_file_name(format!("{LOCK_DIR}.released.{}", self.owner.token));
        fs::rename(&self.lock_path, &released_path)?;
        self.released = true;
        remove_dir_if_present(&released_path)?;
        Ok(true)
    }
}

/// Takes the singleton under `state_root`, or fails with `AlreadyRunning`.
pub fn acquire_thin_broker_singleton(state_root: &Path, pid: u32, clock: &dyn Clock) -> Result<SingletonGuard, SingletonError> {
    if pid < 1 {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "positive pid is required").into());
    }
    fs::create_dir_all(state_root)?;
    let lock_path = state_root.join(LOCK_DIR);
    let owner_path = lock_path.join(OWNER_FILE);
    let identity = process_identity(pid);
    let node_identity = node_identity_token(pid);
    let token = new_nonce(clock, pid);
    for _ in 0..MAX_ATTEMPTS {
        match fs::create_dir(&lock_path) {
            Ok(()) => {
                let owner = SingletonOwner { pid, identity: node_identity.clone(), process_identity: Some(identity), token: token.clone(), acquired_at: iso_timestamp(clock.now_ms()) };
                match write_owner(&owner_path, &owner) {
                    Ok(()) => return Ok(SingletonGuard { lock_path, owner, released: false }),
                    Err(error) if error.kind() == io::ErrorKind::NotFound => continue,
                    Err(error) => return Err(error.into()),
                }
            }
            Err(error) if error.kind() == io::ErrorKind::AlreadyExists => {}
            Err(error) if error.kind() == io::ErrorKind::NotFound => continue,
            Err(error) => return Err(error.into()),
        }
        let owner = read_owner(&owner_path);
        let live = if owner.is_some() { owner_is_live(owner.as_ref()) } else { lock_is_fresh(&lock_path) };
        if live {
            return Err(SingletonError::AlreadyRunning { owner: owner.map(Box::new) });
        }
        let stale = lock_path.with_file_name(format!("{LOCK_DIR}.stale.{}", new_nonce(clock, pid)));
        match fs::rename(&lock_path, &stale) {
            Ok(()) => remove_dir_if_present(&stale)?,
            Err(error) if matches!(error.kind(), io::ErrorKind::NotFound | io::ErrorKind::AlreadyExists) => {}
            Err(error) => return Err(error.into()),
        }
    }
    Err(SingletonError::LockRace)
}

/// The live owner of the singleton under `state_root`, read without taking, rotating or creating anything; `None` when there is no lock, its
/// owner is gone, unreadable (a fresh lock with no readable owner is not reported here, as there is no owner to return; the acquire still
/// refuses it), or is `except_pid` itself. A start asks this before it announces anything, so a second broker on live roots refuses
/// instead of standing by and overwriting the first one's health file (E2E L6-02).
pub fn thin_broker_singleton_holder(state_root: &Path, except_pid: u32) -> Option<SingletonOwner> {
    let owner = read_owner(&state_root.join(LOCK_DIR).join(OWNER_FILE))?;
    (owner.pid != except_pid && owner_is_live(Some(&owner))).then_some(owner)
}

/// Unreadable, missing or corrupt owner files all read as `None`. The acquire counts that as live only while the lock directory is
/// younger than [`OWNER_GRACE`] (see [`lock_is_fresh`]); after it, as dead.
fn read_owner(path: &Path) -> Option<SingletonOwner> {
    fs::read(path).ok().and_then(|bytes| serde_json::from_slice(&bytes).ok())
}

/// A live owner has a PID that exists and an identity that has not been reused.
/// An unverifiable identity counts as live, because reuse cannot be ruled out.
fn owner_is_live(owner: Option<&SingletonOwner>) -> bool {
    let Some(owner) = owner else {
        return false;
    };
    if !pid_present(owner.pid) {
        return false;
    }
    if let Some(recorded) = &owner.process_identity {
        return matches!(identity_state(recorded), IdentityState::Same | IdentityState::Unverifiable);
    }
    // No structured identity: compare the identity strings.
    // Either spelling of the identity is the same process (a zone change between the write and this read must not read as reuse).
    match &owner.identity {
        Some(recorded) => crate::identity::identity_token_matches(owner.pid, recorded).unwrap_or(true),
        None => true,
    }
}

/// Writes the owner file atomically (owner-only temp beside it, fsync, rename, then the directory on Unix), so a crash never leaves a
/// partial owner file in a lock directory that is already taken.
fn write_owner(path: &Path, owner: &SingletonOwner) -> io::Result<()> {
    let mut body = serde_json::to_vec(owner).map_err(io::Error::other)?;
    body.push(b'\n');
    rustright_core::fs::atomic_write_private(path, &body)
}

/// Whether the lock directory is younger than [`OWNER_GRACE`]: its owner file may be about to appear, so a missing or unreadable one is
/// not yet proof of a dead owner. A lock directory that cannot be stat'ed is not fresh; a modification time in the future counts as fresh.
fn lock_is_fresh(lock_path: &Path) -> bool {
    match fs::metadata(lock_path).and_then(|meta| meta.modified()) {
        Ok(modified) => std::time::SystemTime::now().duration_since(modified).map(|age| age < OWNER_GRACE).unwrap_or(true),
        Err(_) => false,
    }
}

fn remove_dir_if_present(path: &Path) -> io::Result<()> {
    match fs::remove_dir_all(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(error),
    }
}

/// Unique per acquisition. It only needs to differ between calls, so it hashes
/// the clock, PID and a counter under a per-call random seed.
fn new_nonce(clock: &dyn Clock, pid: u32) -> String {
    let mut out = String::with_capacity(32);
    for _ in 0..2 {
        let mut hasher = RandomState::new().build_hasher();
        hasher.write_u64(clock.now_ms());
        hasher.write_u32(pid);
        hasher.write_u64(NONCE_COUNTER.fetch_add(1, Ordering::Relaxed));
        let _ = write!(out, "{:016x}", hasher.finish());
    }
    out
}

/// ISO-8601 UTC with milliseconds.
fn iso_timestamp(ms: u64) -> String {
    let days = (ms / 86_400_000) as i64;
    let rest = ms % 86_400_000;
    let (year, month, day) = civil_from_days(days);
    let hours = rest / 3_600_000;
    let minutes = rest / 60_000 % 60;
    let seconds = rest / 1_000 % 60;
    let millis = rest % 1_000;
    format!("{year:04}-{month:02}-{day:02}T{hours:02}:{minutes:02}:{seconds:02}.{millis:03}Z")
}

/// Days since 1970-01-01 to (year, month, day). Howard Hinnant's algorithm.
fn civil_from_days(days: i64) -> (i64, i64, i64) {
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let day_of_era = z.rem_euclid(146_097);
    let year_of_era = (day_of_era - day_of_era / 1_460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let shifted_month = (5 * day_of_year + 2) / 153;
    let day = day_of_year - (153 * shifted_month + 2) / 5 + 1;
    let month = if shifted_month < 10 { shifted_month + 3 } else { shifted_month - 9 };
    let year = year_of_era + era * 400 + i64::from(month <= 2);
    (year, month, day)
}
