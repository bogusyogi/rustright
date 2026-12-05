//! Linux marker scan: live processes of this user whose environment holds the job's `RUSTRIGHT_JOB_ID=<id>` marker,
//! found through `/proc/<pid>/environ`. Same contract as the macOS scan (see `survivors.rs`): reading only, a process
//! that started before the job cannot carry its marker, and an environment that cannot be read for a live process of
//! this user makes the scan incomplete (`Err`), never "found nothing".

use serde_json::{json, Value};
use std::os::unix::fs::MetadataExt;

/// The `/proc/<pid>/stat` fields this scan needs (the fields after the closing parenthesis of the command name).
struct StatRow {
    zombie: bool,
    pgid: u32,
    session: u32,
}

fn stat_row(pid: u32) -> Option<StatRow> {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let close = stat.rfind(')')?;
    let fields: Vec<&str> = stat[close + 1..].split_whitespace().collect();
    // After ')': state, ppid, pgrp, session.
    if fields.len() < 4 {
        return None;
    }
    Some(StatRow { zombie: fields[0] == "Z", pgid: fields[2].parse().ok()?, session: fields[3].parse().ok()? })
}

fn command_line(pid: u32) -> String {
    let raw = std::fs::read(format!("/proc/{pid}/cmdline")).unwrap_or_default();
    let text: Vec<String> = raw.split(|byte| *byte == 0).filter(|part| !part.is_empty()).map(|part| String::from_utf8_lossy(part).into_owned()).collect();
    let joined = text.join(" ");
    if !joined.is_empty() {
        return joined.chars().take(512).collect();
    }
    std::fs::read_to_string(format!("/proc/{pid}/comm")).map(|name| name.trim().to_owned()).unwrap_or_default()
}

fn resident_bytes(pid: u32) -> u64 {
    let pages: u64 = std::fs::read_to_string(format!("/proc/{pid}/statm")).ok().and_then(|text| text.split_whitespace().nth(1).and_then(|field| field.parse().ok())).unwrap_or(0);
    // SAFETY: sysconf takes a constant name and returns a value.
    let page = unsafe { libc::sysconf(libc::_SC_PAGESIZE) };
    pages * u64::try_from(page).unwrap_or(4096)
}

/// How many times a refused `environ` read is repeated, and the pause between tries (E2E-MERGE). A process in the middle of `exec` or of exiting answers
/// `EACCES`/`EPERM`/`EIO` for a moment, and a scan under heavy process churn (a parallel build or test run) hit that often enough to leave a clean job's
/// lease unconfirmed. A process that is still alive and still refused after the last try stays unreadable: the scan is then incomplete, as before.
const ENVIRON_TRIES: u32 = 6;
const ENVIRON_PAUSE: std::time::Duration = std::time::Duration::from_millis(10);

enum Settled {
    Read(Vec<u8>),
    Gone,
    Unreadable(std::io::Error),
}

/// Reads a process's environment, re-checking a refusal: a vanished process (ENOENT, ESRCH, or one that is gone or a zombie when asked again) is `Gone`;
/// a refusal that persists for a live process is `Unreadable`.
fn settle_environ(mut read: impl FnMut() -> std::io::Result<Vec<u8>>, alive: impl Fn() -> bool, tries: u32, pause: std::time::Duration) -> Settled {
    let mut last = std::io::Error::from_raw_os_error(libc::EACCES);
    for attempt in 0..tries.max(1) {
        match read() {
            Ok(environ) => return Settled::Read(environ),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound || error.raw_os_error() == Some(libc::ESRCH) => return Settled::Gone,
            Err(_) if !alive() => return Settled::Gone,
            Err(error) => {
                last = error;
                if attempt + 1 < tries.max(1) {
                    std::thread::sleep(pause);
                }
            }
        }
    }
    Settled::Unreadable(last)
}

pub(crate) fn marked_survivors(marker: &str, job_session: Option<u32>, job_started_ms: Option<u64>, limit: usize) -> Result<Vec<Value>, String> {
    // Process churn on a busy host can leave one scan incomplete; a second, fresh scan almost always is not.
    match scan(marker, job_session, job_started_ms, limit) {
        Ok(found) => Ok(found),
        Err(_) => {
            std::thread::sleep(std::time::Duration::from_millis(50));
            scan(marker, job_session, job_started_ms, limit)
        }
    }
}

fn scan(marker: &str, job_session: Option<u32>, job_started_ms: Option<u64>, limit: usize) -> Result<Vec<Value>, String> {
    // SAFETY: getuid has no preconditions.
    let uid = unsafe { libc::getuid() };
    let own = std::process::id();
    let entries = std::fs::read_dir("/proc").map_err(|error| format!("cannot list /proc: {error}"))?;
    let mut rows = Vec::new();
    let mut unreadable = 0usize;
    let mut detail: Vec<String> = Vec::new();
    for entry in entries.flatten() {
        let Some(pid) = entry.file_name().to_str().and_then(|name| name.parse::<u32>().ok()) else { continue };
        if pid == own {
            continue;
        }
        // Another user's process is never this job's; a process that vanished is not a survivor.
        match std::fs::metadata(format!("/proc/{pid}")) {
            Ok(meta) if meta.uid() == uid => {}
            _ => continue,
        }
        let Some(stat) = stat_row(pid) else { continue };
        // A zombie has no environment and nothing running: it is the parent's to reap, not a survivor.
        if stat.zombie {
            continue;
        }
        // A process that started before the job cannot have inherited its marker.
        if let (Some(since), Some(started)) = (job_started_ms, crate::unix::start_time_ms(pid)) {
            if started < since {
                continue;
            }
        }
        let environ = settle_environ(|| std::fs::read(format!("/proc/{pid}/environ")), || stat_row(pid).is_some_and(|row| !row.zombie), ENVIRON_TRIES, ENVIRON_PAUSE);
        match environ {
            Settled::Read(environ) => {
                if environ.split(|byte| *byte == 0).any(|entry| entry == marker.as_bytes()) && rows.len() < limit {
                    rows.push(json!({
                        "pid": pid,
                        "command": command_line(pid),
                        "memoryBytes": resident_bytes(pid),
                        "processGroupId": stat.pgid,
                        "sessionId": stat.session,
                        "inJobSession": job_session == Some(stat.session),
                    }));
                }
            }
            // Gone between the listing and the read, a zombie by then, or no address space to read (a kernel thread): runs nothing of the job's.
            Settled::Gone => {}
            // Still alive and still unreadable after the retries: the scan cannot vouch for it.
            Settled::Unreadable(error) => {
                unreadable += 1;
                if unreadable <= 3 {
                    detail.push(format!("pid {pid} `{}`: {error}", command_line(pid).chars().take(80).collect::<String>()));
                }
            }
        }
    }
    // A found survivor is a complete answer on its own; an unread environment only matters when nothing was found.
    if rows.is_empty() && unreadable > 0 {
        return Err(format!("{unreadable} live process(es) of this user could not have their environment read ({})", detail.join("; ")));
    }
    Ok(rows)
}
