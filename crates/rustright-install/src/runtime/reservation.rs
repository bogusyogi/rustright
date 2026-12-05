//! Runtime-owned mutation (RR-IDENTITY / CUTOVER allocation): the per-runtime reservation and its absolute deadline.

use super::*;

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// Runtime-owned mutation (RR-IDENTITY / CUTOVER allocation): one per-runtime reservation, generation-bound fence writes, typed outcomes.
//
// Every writer of `runtime.next`, the unreaped marker (`runtime.next.unreaped.json`), the park journal and the parked tree goes through a
// [`RuntimeReservation`]. A reservation is a generation-numbered record created exclusively (a hard link, which never replaces); generation N+1 can be
// created by exactly one process, so concurrent reclaimers of a dead holder never both win and the winner's record is never removed by a loser. A live
// holder (PID alive with the recorded start identity, or an identity that cannot be read) is never reclaimed, whatever its deadline: only a holder whose
// PID is gone or was reused is. Each write re-reads the record under the reservation and refuses when the generation or token changed.
// Limit: the exclusivity is by record, not by an OS advisory lock (no lock primitive is available to this crate); the record check before each rename
// and write narrows, but cannot close, the window in which a holder that was reclaimed while it stalled could still act. Reclaiming needs the holder to be
// provably dead, which keeps that window to a process that died and came back with the same PID and start time (not possible).
// ---------------------------------------------------------------------------------------------------------------------------------------------------

/// Reservation record file prefix: `runtime.reservation.<generation, 20 digits>.json` beside the runtime directories.
pub const RESERVATION_PREFIX: &str = "runtime.reservation.";
const RESERVATION_SUFFIX: &str = ".json";
/// Typed code: the runtime is reserved by a live (or unreadable) holder.
pub const RUNTIME_RESERVED_CODE: &str = "RUNTIME_RESERVED";
/// Typed code: this holder's reservation was replaced or removed; nothing further may be written under it.
pub const RUNTIME_RESERVATION_LOST_CODE: &str = "RUNTIME_RESERVATION_LOST";
/// Typed code: the absolute deadline of the mutation expired before the phase finished.
pub const RUNTIME_DEADLINE_CODE: &str = "RUNTIME_DEADLINE_EXPIRED";
/// The park journal: typed progress of park/restore across its rename, sync and journal boundaries.
pub const PARK_PROGRESS_FILE: &str = "runtime.park-progress.json";
/// Default total and per-phase budget of a standalone `stage`.
pub const DEFAULT_STAGE_TOTAL_MS: u64 = 600_000;
pub const DEFAULT_STAGE_PHASE_MS: u64 = 300_000;

fn coded(code: &'static str, message: String) -> RkError {
    RkError::coded(ErrorCode::new(code), message)
}

/// The phases of one runtime mutation, each with its own budget inside one shared total deadline.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum RuntimePhase {
    Stage,
    Probe,
    Park,
    Restore,
    Clear,
}

/// The shared total deadline (absolute, Unix ms) and the budget one phase may spend of what is left.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RuntimeDeadline {
    pub absolute_ms: u64,
    pub phase_budget_ms: u64,
}

impl RuntimeDeadline {
    pub fn new(now_ms: u64, total_ms: u64, phase_budget_ms: u64) -> Self {
        Self { absolute_ms: now_ms.saturating_add(total_ms), phase_budget_ms }
    }

    pub fn remaining_ms(&self, now_ms: u64) -> u64 {
        self.absolute_ms.saturating_sub(now_ms)
    }

    /// What one phase may still spend: its own budget, never more than the total that is left.
    pub fn phase_ms(&self, now_ms: u64) -> u64 {
        self.remaining_ms(now_ms).min(self.phase_budget_ms)
    }

    /// Refuses once the total deadline has passed.
    pub fn check(&self, now_ms: u64, phase: RuntimePhase) -> RkResult<()> {
        if now_ms >= self.absolute_ms {
            return Err(coded(RUNTIME_DEADLINE_CODE, format!("the runtime mutation deadline passed before the {phase:?} phase could proceed; nothing further was changed")));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
struct ReservationRecord {
    generation: u64,
    token_digest: String,
    owner: ProcessIdentity,
    phase: RuntimePhase,
    acquired_ms: u64,
    deadline_ms: u64,
}

impl ReservationRecord {
    /// Only a holder whose PID is gone or was reused may be reclaimed. A live holder is kept past its deadline, and an identity that cannot be
    /// compared keeps the reservation: reuse cannot be ruled out.
    fn reclaimable(&self) -> bool {
        matches!(identity_state(&self.owner), IdentityState::Gone | IdentityState::Reused)
    }
}

enum Holder {
    Vanished,
    Unreadable(String),
    Record(ReservationRecord),
}

fn reservation_path(root: &Path, generation: u64) -> PathBuf {
    root.join(format!("{RESERVATION_PREFIX}{generation:020}{RESERVATION_SUFFIX}"))
}

/// The generations of every reservation record, ascending. A name that carries the prefix but is not a record name fences (it is reported, not skipped).
fn list_reservations(root: &Path) -> RkResult<Vec<u64>> {
    let entries = match fs::read_dir(root) {
        Ok(entries) => entries,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(error) => return Err(io_error(error)),
    };
    let mut generations = Vec::new();
    for entry in entries {
        let name = entry.map_err(io_error)?.file_name().to_string_lossy().into_owned();
        if let Some(rest) = name.strip_prefix(RESERVATION_PREFIX) {
            let digits = rest.strip_suffix(RESERVATION_SUFFIX).unwrap_or("");
            match digits.parse::<u64>() {
                Ok(generation) if digits.len() == 20 => generations.push(generation),
                _ => return Err(coded(RUNTIME_RESERVED_CODE, format!("{name} is not a reservation record name; the runtime stays reserved until it is examined"))),
            }
        }
    }
    generations.sort_unstable();
    Ok(generations)
}

fn read_holder(root: &Path, generation: u64) -> Holder {
    match fs::read(reservation_path(root, generation)) {
        Ok(bytes) => match serde_json::from_slice::<ReservationRecord>(&bytes) {
            Ok(record) if record.generation == generation => Holder::Record(record),
            Ok(_) => Holder::Unreadable("its generation does not match its file name".to_owned()),
            Err(error) => Holder::Unreadable(error.to_string()),
        },
        Err(error) if error.kind() == io::ErrorKind::NotFound => Holder::Vanished,
        Err(error) => Holder::Unreadable(error.to_string()),
    }
}

/// The exclusive right to mutate one runtime root (`runtime`, `runtime.next`, the unreaped marker, the park journal and the parked tree).
#[derive(Debug)]
pub struct RuntimeReservation {
    runtime_root: PathBuf,
    pub(super) platform: Platform,
    generation: u64,
    token_digest: String,
    deadline: RuntimeDeadline,
    released: bool,
}

impl RuntimeReservation {
    /// Takes the reservation, or refuses with [`RUNTIME_RESERVED_CODE`] when a live or unreadable holder has it. A dead holder (PID gone or reused) is
    /// reclaimed by creating the next generation; of several concurrent reclaimers exactly one creates it and the others see it as a live holder.
    pub fn acquire(runtime_root: &Path, platform: Platform, clock: &dyn Clock, deadline: RuntimeDeadline, phase: RuntimePhase) -> RkResult<Self> {
        fs::create_dir_all(runtime_root).map_err(io_error)?;
        deadline.check(clock.now_ms(), phase)?;
        let token_digest = sha256_hex(random_token().as_bytes());
        for _ in 0..8 {
            let generations = list_reservations(runtime_root)?;
            let highest = generations.last().copied();
            if let Some(generation) = highest {
                match read_holder(runtime_root, generation) {
                    // Released between the listing and the read: list again.
                    Holder::Vanished => continue,
                    Holder::Unreadable(why) => {
                        return Err(coded(
                            RUNTIME_RESERVED_CODE,
                            format!("the reservation record {} is unreadable ({why}); the runtime stays reserved until it is examined", reservation_path(runtime_root, generation).display()),
                        ));
                    }
                    Holder::Record(record) if !record.reclaimable() => {
                        let late = if clock.now_ms() >= record.deadline_ms { " (past its deadline, but its owner is still live or cannot be ruled out, so it is kept)" } else { "" };
                        return Err(coded(
                            RUNTIME_RESERVED_CODE,
                            format!(
                                "the runtime under {} is reserved by process {} for the {:?} phase, generation {}{late}",
                                runtime_root.display(),
                                record.owner.pid,
                                record.phase,
                                record.generation
                            ),
                        ));
                    }
                    Holder::Record(_) => {}
                }
            }
            // The next generation also exceeds any marker's, so marker ordering never regresses after the records are gone.
            let next = highest.unwrap_or(0).max(marker_generation(runtime_root)).saturating_add(1);
            let record = ReservationRecord {
                generation: next,
                token_digest: token_digest.clone(),
                owner: process_identity(std::process::id()),
                phase,
                acquired_ms: clock.now_ms(),
                deadline_ms: deadline.absolute_ms,
            };
            let mut bytes = serde_json::to_vec(&record).map_err(|error| RkError::new(error.to_string()))?;
            bytes.push(b'\n');
            match rustright_core::fs::publish_new_private(&reservation_path(runtime_root, next), &bytes) {
                Ok(()) => {
                    // The winner removes the dead records below it; a loser never reaches here.
                    for older in generations {
                        let _ = fs::remove_file(reservation_path(runtime_root, older));
                    }
                    return Ok(Self { runtime_root: runtime_root.to_path_buf(), platform, generation: next, token_digest, deadline, released: false });
                }
                // Another reclaimer created this generation first: evaluate it as the holder it now is.
                Err(error) if error.kind() == io::ErrorKind::AlreadyExists => continue,
                Err(error) => return Err(io_error(error)),
            }
        }
        Err(coded(RUNTIME_RESERVED_CODE, format!("the reservation of {} stayed contended; try again", runtime_root.display())))
    }

    pub fn runtime_root(&self) -> &Path {
        &self.runtime_root
    }

    pub fn generation(&self) -> u64 {
        self.generation
    }

    pub fn token_digest(&self) -> &str {
        &self.token_digest
    }

    pub fn deadline(&self) -> RuntimeDeadline {
        self.deadline
    }

    /// Re-reads the record under the reservation: the deadline has not passed, this is still the highest generation, and the token digest is ours.
    pub fn ensure_current(&self, clock: &dyn Clock, phase: RuntimePhase) -> RkResult<()> {
        self.deadline.check(clock.now_ms(), phase)?;
        let lost = |why: &str| {
            coded(RUNTIME_RESERVATION_LOST_CODE, format!("the reservation of {} (generation {}) is no longer held: {why}; nothing further is written", self.runtime_root.display(), self.generation))
        };
        if list_reservations(&self.runtime_root)?.last() != Some(&self.generation) {
            return Err(lost("a newer generation or no record exists"));
        }
        match read_holder(&self.runtime_root, self.generation) {
            Holder::Record(record) if record.token_digest == self.token_digest => Ok(()),
            Holder::Record(_) => Err(lost("its token changed")),
            Holder::Vanished => Err(lost("its record is gone")),
            Holder::Unreadable(why) => Err(lost(&format!("its record is unreadable: {why}"))),
        }
    }

    /// Records the phase the holder is in (the persisted phase transition), after re-checking the reservation.
    pub fn enter(&self, clock: &dyn Clock, phase: RuntimePhase) -> RkResult<()> {
        self.ensure_current(clock, phase).map_err(|mut error| {
            error.message = format!("validate reservation: {}", error.message);
            error
        })?;
        let Holder::Record(mut record) = read_holder(&self.runtime_root, self.generation) else { return Err(RkError::new("the reservation record cannot be read")) };
        if record.phase == phase {
            return Ok(());
        }
        record.phase = phase;
        let mut bytes = serde_json::to_vec(&record).map_err(|error| RkError::new(error.to_string()))?;
        bytes.push(b'\n');
        rustright_core::fs::atomic_write_private(&reservation_path(&self.runtime_root, self.generation), &bytes).map_err(|error| RkError::new(format!("write reservation phase: {error}")))
    }

    /// Releases the reservation. Only this holder's own record is removed; a record with another token is left and reported.
    pub fn release(mut self) -> RkResult<()> {
        self.release_inner()
    }

    fn release_inner(&mut self) -> RkResult<()> {
        if self.released {
            return Ok(());
        }
        self.released = true;
        match read_holder(&self.runtime_root, self.generation) {
            Holder::Vanished => Ok(()),
            Holder::Record(record) if record.token_digest == self.token_digest => {
                fs::remove_file(reservation_path(&self.runtime_root, self.generation)).map_err(io_error)?;
                sync_directory(&self.runtime_root, self.platform)
            }
            _ => Err(coded(RUNTIME_RESERVATION_LOST_CODE, format!("generation {} of {} belongs to another holder and was left in place", self.generation, self.runtime_root.display()))),
        }
    }
}

impl Drop for RuntimeReservation {
    fn drop(&mut self) {
        let _ = self.release_inner();
    }
}

#[cfg(all(test, windows))]
mod tests {
    use super::*;
    use std::os::windows::fs::OpenOptionsExt;

    #[test]
    fn unchanged_phase_does_not_replace_reservation_but_a_transition_does() {
        let root = tempfile::tempdir().expect("runtime root");
        let clock = SystemClock;
        let deadline = RuntimeDeadline::new(clock.now_ms(), 60_000, 60_000);
        let reservation = RuntimeReservation::acquire(root.path(), Platform::Windows, &clock, deadline, RuntimePhase::Stage).expect("reserve");
        let path = reservation_path(root.path(), reservation.generation());
        // Hold a real Windows handle that allows reading but denies replacement.
        let held = fs::OpenOptions::new().read(true).share_mode(0x1 | 0x2).open(&path).expect("hold record");
        reservation.enter(&clock, RuntimePhase::Stage).expect("same phase needs no replacement");
        assert!(reservation.enter(&clock, RuntimePhase::Probe).is_err(), "a changed phase must still be persisted");
        drop(held);
        reservation.enter(&clock, RuntimePhase::Probe).expect("persist changed phase");
        assert!(matches!(read_holder(root.path(), reservation.generation()), Holder::Record(record) if record.phase == RuntimePhase::Probe));
    }
}
