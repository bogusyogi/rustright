//! Compatibility for durable stop evidence left by pre-reset brokers.
//! Receipt bytes stay immutable; missing evidence never becomes an invented successful reap.

use super::{directory_entries, proof_time_remaining};
#[cfg(any(target_os = "macos", target_os = "windows"))]
use rustright_core::ProcessIdentity;
use rustright_core::{Clock, RkError, RkResult};
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};
#[cfg(target_os = "macos")]
use std::time::Duration;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Completion {
    schema: String,
    path: String,
    handle: String,
    job: Option<String>,
    spawned: Option<bool>,
    refused: Option<String>,
}

pub(super) struct History {
    completions: HashMap<String, Option<Completion>>,
    held: HashSet<String>,
    boot_ms: Option<u64>,
    root: PathBuf,
}

fn read_json(path: &Path) -> RkResult<Value> {
    let meta = std::fs::symlink_metadata(path).map_err(|error| RkError::new(format!("cannot inspect historical ownership {}: {error}", path.display())))?;
    if !meta.is_file() || meta.file_type().is_symlink() {
        return Err(RkError::new(format!("historical ownership is not a regular file: {}", path.display())));
    }
    let bytes = std::fs::read(path).map_err(|error| RkError::new(error.to_string()))?;
    serde_json::from_slice(&bytes).map_err(|error| RkError::new(format!("invalid historical ownership {}: {error}", path.display())))
}

impl History {
    pub(super) fn load(root: &Path, clock: &dyn Clock, deadline: u64) -> RkResult<Self> {
        let mut result = Self { completions: HashMap::new(), held: HashSet::new(), boot_ms: host_boot_ms(), root: root.to_path_buf() };
        let base = rustright_state::build_dir(root);
        for path in directory_entries(&base.join("global/active"), clock, deadline)? {
            if path.extension().is_some_and(|extension| extension == "json") {
                let record = read_json(&path)?;
                let id = record.get("id").and_then(Value::as_str).or_else(|| path.file_stem().and_then(|name| name.to_str()));
                if let Some(id) = id {
                    result.held.insert(id.to_owned());
                }
            }
        }
        // Pins may survive removal from the active index. Read each workspace once, never once per receipt.
        for directory in directory_entries(&base.join("ws"), clock, deadline)? {
            let path = directory.join("state.json");
            if !path.try_exists().map_err(|error| RkError::new(error.to_string()))? {
                continue;
            }
            proof_time_remaining(clock, deadline)?;
            let state = read_json(&path)?;
            if let Some(active) = state.get("active").filter(|value| !value.is_null()) {
                result.hold(active, "id")?;
            }
            for field in ["residents", "pins"] {
                if let Some(rows) = state.get(field) {
                    for row in rows.as_array().ok_or_else(|| RkError::new(format!("invalid historical {field}: {}", path.display())))? {
                        if field == "pins" {
                            if let Some(job) = row.get("jobId").and_then(Value::as_str) {
                                result.held.insert(job.to_owned());
                            } else if row.get("kind").and_then(Value::as_str) == Some("unreapedWriter") {
                                return Err(RkError::new(format!("unassigned unreaped writer pin: {}", path.display())));
                            }
                        } else {
                            result.hold(row, "id")?;
                        }
                    }
                }
            }
        }
        let leases = root.join("snapshot-leases");
        for path in directory_entries(&leases, clock, deadline)? {
            if path.file_name().is_some_and(|name| name == "claims" || name == "completed") {
                continue;
            }
            let lease = path.join("lease.json");
            if lease.try_exists().map_err(|error| RkError::new(error.to_string()))? {
                result.hold(&read_json(&lease)?, "job")?;
            }
        }
        for path in directory_entries(&leases.join("completed"), clock, deadline)? {
            proof_time_remaining(clock, deadline)?;
            let Some(name) = path.file_name().and_then(|name| name.to_str()) else { continue };
            // Atomic-publication temps are not completion records.
            if name.starts_with('.') {
                continue;
            }
            let value = read_json(&path)?;
            let completion: Completion = serde_json::from_value(value).map_err(|error| RkError::new(format!("invalid historical completion {}: {error}", path.display())))?;
            if !valid_completion(&completion, name) {
                return Err(RkError::new(format!("historical completion binding mismatch: {}", path.display())));
            }
            if let Some(job) = &completion.job {
                result.completions.entry(job.clone()).and_modify(|entry| *entry = None).or_insert(Some(completion));
            }
        }
        proof_time_remaining(clock, deadline)?;
        Ok(result)
    }

    fn hold(&mut self, row: &Value, field: &str) -> RkResult<()> {
        let id = row.get(field).and_then(Value::as_str).filter(|id| !id.is_empty()).ok_or_else(|| RkError::new("historical ownership has no job identity"))?;
        self.held.insert(id.to_owned());
        Ok(())
    }

    pub(super) fn prove(&self, path: &Path, bytes: &[u8], metadata: &std::fs::Metadata, receipt: &Value, clock: &dyn Clock, deadline: u64) -> RkResult<Option<&'static str>> {
        proof_time_remaining(clock, deadline)?;
        let Some(id) = receipt.get("id").and_then(Value::as_str) else { return Ok(None) };
        if path.file_stem().and_then(|name| name.to_str()) != Some(id) || self.held.contains(id) || !terminal(receipt) {
            return Ok(None);
        }
        #[cfg(target_os = "windows")]
        let mut windows_receipt = None;
        let proof = if legacy_positive(receipt) {
            Some("legacy recovery verified its owned tree reaped")
        } else if self.completions.get(id).and_then(Option::as_ref).is_some_and(|completion| completion_matches(completion, receipt)) {
            Some("existing durable snapshot completion proves the same job reaped")
        } else {
            #[cfg(target_os = "windows")]
            let prior_boot = {
                windows_receipt = windows_history::prior_boot(path, metadata, bytes, &self.root, receipt, self.boot_ms)?;
                windows_receipt.is_some()
            };
            #[cfg(not(target_os = "windows"))]
            let prior_boot = preboot_file(path, metadata, &self.root, receipt, self.boot_ms)?;
            if prior_boot {
                Some("native receipt inode & terminal event precede current kernel boot")
            } else if current_tree_gone(id, metadata, receipt, clock, deadline)? {
                Some("fresh canonical process-stop proof for recorded execution kind")
            } else {
                None
            }
        };
        #[cfg(target_os = "windows")]
        if let Some(guard) = &windows_receipt {
            guard.verify(path)?;
        }
        #[cfg(target_os = "macos")]
        if proof.is_some() && !recheck_inode(metadata, path, "during stop proof")? {
            return Ok(proof);
        }
        if proof.is_some() {
            match std::fs::read(path) {
                // GB-111: the running broker's retention expired it after the proof was made. The proof came from the bytes already read or
                // from the live process census, and retention never expires a receipt whose reap is open, so it stands.
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(proof),
                Err(error) => return Err(RkError::new(format!("cannot re-read historical receipt {}: {error}", path.display()))),
                Ok(now) if now != bytes => return Err(RkError::new(format!("historical receipt changed during stop proof: {}", path.display()))),
                Ok(_) => {}
            }
        }
        #[cfg(target_os = "windows")]
        if let Some(guard) = &windows_receipt {
            guard.verify(path)?;
        }
        #[cfg(target_os = "macos")]
        if proof.is_some() && !recheck_inode(metadata, path, "during final read")? {
            return Ok(proof);
        }
        proof_time_remaining(clock, deadline)?;
        Ok(proof)
    }
}

fn terminal(receipt: &Value) -> bool {
    matches!(receipt.get("state").and_then(Value::as_str), Some("ABANDONED" | "CANCELLED" | "SUCCEEDED" | "FAILED" | "TIMED_OUT" | "REJECTED" | "INTERRUPTED"))
}

fn legacy_positive(receipt: &Value) -> bool {
    receipt.get("state").and_then(Value::as_str) == Some("ABANDONED")
        && receipt.get("reap") == Some(&serde_json::json!({"reaped":true,"reason":"reaped"}))
        && receipt.get("processOwnership").is_none_or(Value::is_null)
        && receipt.get("startedAt").is_none_or(Value::is_null)
        && receipt.get("recoveredAt").and_then(Value::as_str).and_then(rustright_service::time::parse_iso8601_utc_millis).is_some()
}

fn valid_completion(completion: &Completion, name: &str) -> bool {
    let key = hex::encode(Sha256::digest(serde_json::to_vec(&(&completion.path, &completion.handle)).unwrap_or_default()));
    completion.schema == "rustright.snapshot-reaped.v1" && Path::new(&completion.path).is_absolute() && !completion.handle.is_empty() && key == name
}

fn completion_matches(completion: &Completion, receipt: &Value) -> bool {
    if completion.spawned != Some(true) || completion.refused.is_some() {
        return false;
    }
    if let Some(snapshot) = receipt.pointer("/snapshot/path").and_then(Value::as_str) {
        if snapshot != completion.path {
            return false;
        }
    }
    if let Some(handle) = receipt.pointer("/ownership/handle").and_then(Value::as_str) {
        if handle != completion.handle {
            return false;
        }
    }
    true
}

#[cfg(target_os = "macos")]
fn host_boot_ms() -> Option<u64> {
    #[repr(C)]
    struct Timeval {
        sec: i64,
        usec: i32,
    }
    unsafe extern "C" {
        fn sysctlbyname(name: *const std::ffi::c_char, old: *mut std::ffi::c_void, old_len: *mut usize, new: *mut std::ffi::c_void, new_len: usize) -> i32;
    }
    let mut value = Timeval { sec: 0, usec: 0 };
    let mut size = std::mem::size_of::<Timeval>();
    // SAFETY: kern.boottime writes one timeval into the correctly sized initialized buffer.
    let status = unsafe { sysctlbyname(c"kern.boottime".as_ptr(), (&mut value as *mut Timeval).cast(), &mut size, std::ptr::null_mut(), 0) };
    if status != 0 || size != std::mem::size_of::<Timeval>() || value.sec < 0 || !(0..1_000_000).contains(&value.usec) {
        return None;
    }
    u64::try_from(value.sec).ok()?.checked_mul(1_000)?.checked_add(u64::try_from(value.usec).ok()? / 1_000)
}

#[cfg(target_os = "windows")]
fn host_boot_ms() -> Option<u64> {
    use windows_sys::Wdk::System::SystemInformation::{NtQuerySystemInformation, SystemTimeOfDayInformation};
    // windows-sys 0.59 exposes this 48-byte result as Reserved1. Field layout is
    // also checked against the locally cached ntapi 0.4.3 ntexapi.rs declaration.
    #[repr(C)]
    struct BootTimes {
        boot: i64,
        current: i64,
        _zone_bias: i64,
        _zone_id: u32,
        _reserved: u32,
        _boot_bias: u64,
        _sleep_bias: u64,
    }
    // SAFETY: all fields are integers; the native query receives the exact size
    // and alignment of SYSTEM_TIMEOFDAY_INFORMATION, not a guessed prefix.
    let mut times: BootTimes = unsafe { std::mem::zeroed() };
    let mut returned = 0;
    let size = std::mem::size_of::<BootTimes>() as u32;
    // SAFETY: times and returned are writable buffers of their declared sizes.
    let status = unsafe { NtQuerySystemInformation(SystemTimeOfDayInformation, (&mut times as *mut BootTimes).cast(), size, &mut returned) };
    if status != 0 || returned != size || times.current < times.boot {
        return None;
    }
    u64::try_from(times.boot).ok()?.checked_sub(WINDOWS_EPOCH_TICKS).map(|ticks| ticks / 10_000)
}

#[cfg(not(any(target_os = "macos", target_os = "windows")))]
fn host_boot_ms() -> Option<u64> {
    None
}

#[cfg(target_os = "macos")]
fn preboot_file(path: &Path, before: &std::fs::Metadata, root: &Path, receipt: &Value, boot_ms: Option<u64>) -> RkResult<bool> {
    use std::os::macos::fs::MetadataExt;
    let Some(boot_ms) = boot_ms else { return Ok(false) };
    let Some(event_ms) = ["terminalAt", "recoveredAt"].iter().find_map(|field| receipt.get(*field).and_then(Value::as_str).and_then(rustright_service::time::parse_iso8601_utc_millis)) else {
        return Ok(false);
    };
    if !before.is_file() || before.file_type().is_symlink() {
        return Ok(false);
    }
    let managed = std::fs::symlink_metadata(root).map_err(|error| RkError::new(error.to_string()))?;
    if !managed.is_dir() || managed.file_type().is_symlink() || managed.st_dev() != before.st_dev() || managed.st_uid() != before.st_uid() {
        return Ok(false);
    }
    let times = [(before.st_birthtime(), before.st_birthtime_nsec()), (before.st_ctime(), before.st_ctime_nsec()), (before.st_mtime(), before.st_mtime_nsec())];
    let prior = times.into_iter().all(|(sec, nanos)| before_boot(sec, nanos, boot_ms)) && event_ms < boot_ms;
    let after = std::fs::symlink_metadata(path).map_err(|error| RkError::new(error.to_string()))?;
    Ok(prior && same_inode(before, &after))
}

/// When this host booted, in milliseconds since the epoch, where the platform says (macOS, Windows).
pub(super) fn boot_ms() -> Option<u64> {
    host_boot_ms()
}

/// macOS: whether a receipt's FILE predates the current boot: a plain file on the managed root's volume, owned by its owner, whose birth, change
/// and modification times are all before the boot. A receipt is written once, when its job ends, so such a file records a job that ended before
/// the boot and no process of it can be alive: the proof does not open it. This is the file half of `preboot_file`, which a receipt that is read
/// passes for the same reason; it exists so the proof does not read every receipt ever written under one deadline (the Mac held 147,819
/// receipts, 3.3 GB, on 2026-11-16, the oldest from August).
///
/// The boot time is the wall clock's (`kern.boottime` moves when the clock is set), so a receipt written during this boot reads as older
/// than the boot if the clock is later stepped forward by more than the time between the boot and the receipt. `preboot_file` has the same
/// exposure and no reading of file times can remove it. It cannot hide a tree the running broker still knows: a finished job with an
/// unproven tree stays in that broker's drain list, which the cutover reads first and which no clock touches. What it can skip is a receipt
/// left by an earlier broker of this same boot; that takes a forward clock step, not a time-zone change (zones do not move the clock).
#[cfg(target_os = "macos")]
pub(super) fn file_precedes_boot(file: &std::fs::Metadata, managed: &std::fs::Metadata, boot_ms: Option<u64>) -> bool {
    use std::os::macos::fs::MetadataExt;
    let Some(boot_ms) = boot_ms else { return false };
    if !file.is_file() || file.file_type().is_symlink() || !managed.is_dir() || managed.file_type().is_symlink() || managed.st_dev() != file.st_dev() || managed.st_uid() != file.st_uid() {
        return false;
    }
    [(file.st_birthtime(), file.st_birthtime_nsec()), (file.st_ctime(), file.st_ctime_nsec()), (file.st_mtime(), file.st_mtime_nsec())].into_iter().all(|(sec, nanos)| before_boot(sec, nanos, boot_ms))
}

/// Other hosts open every receipt: Windows proves a prior boot through its own guard (`windows_history`), and Linux runs no broker.
#[cfg(not(target_os = "macos"))]
pub(super) fn file_precedes_boot(_file: &std::fs::Metadata, _managed: &std::fs::Metadata, _boot_ms: Option<u64>) -> bool {
    false
}

/// macOS: whether the proven receipt is still the same file, `Ok(false)` when the running broker's retention has since expired it (GB-111:
/// the proof was made from the bytes already read or from the live process census, so it stands). A different file at the path refuses.
#[cfg(target_os = "macos")]
fn recheck_inode(before: &std::fs::Metadata, path: &Path, when: &str) -> RkResult<bool> {
    match std::fs::symlink_metadata(path) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(false),
        Err(error) => Err(RkError::new(format!("cannot re-read historical receipt {}: {error}", path.display()))),
        Ok(after) if !same_inode(before, &after) => Err(RkError::new(format!("historical receipt inode changed {when}: {}", path.display()))),
        Ok(_) => Ok(true),
    }
}

#[cfg(target_os = "macos")]
fn same_inode(before: &std::fs::Metadata, after: &std::fs::Metadata) -> bool {
    use std::os::macos::fs::MetadataExt;
    after.is_file()
        && !after.file_type().is_symlink()
        && before.st_dev() == after.st_dev()
        && before.st_ino() == after.st_ino()
        && before.st_uid() == after.st_uid()
        && before.st_birthtime() == after.st_birthtime()
        && before.st_birthtime_nsec() == after.st_birthtime_nsec()
        && before.st_ctime() == after.st_ctime()
        && before.st_ctime_nsec() == after.st_ctime_nsec()
        && before.st_mtime() == after.st_mtime()
        && before.st_mtime_nsec() == after.st_mtime_nsec()
        && before.len() == after.len()
}

#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
fn before_boot(sec: i64, nanos: i64, boot_ms: u64) -> bool {
    if sec < 0 || !(0..1_000_000_000).contains(&nanos) {
        return false;
    }
    (sec as u128 * 1_000_000_000 + nanos as u128) < boot_ms as u128 * 1_000_000
}

#[cfg(not(any(target_os = "macos", target_os = "windows")))]
fn preboot_file(_path: &Path, _metadata: &std::fs::Metadata, _root: &Path, _receipt: &Value, _boot_ms: Option<u64>) -> RkResult<bool> {
    Ok(false)
}

#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
const WINDOWS_EPOCH_TICKS: u64 = 116_444_736_000_000_000;

#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
fn windows_preboot_times(times: [i64; 3], event_ms: u64, boot_ms: u64) -> bool {
    let boot = boot_ms as u128 * 10_000 + WINDOWS_EPOCH_TICKS as u128;
    event_ms < boot_ms && times.into_iter().all(|ticks| ticks > WINDOWS_EPOCH_TICKS as i64 && (ticks as u128) < boot)
}

#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
fn windows_receipt_owner_allowed(receipt: &[u8], root: &[u8], current_user: Option<&[u8]>) -> bool {
    let Some(current_user) = current_user.filter(|sid| !sid.is_empty()) else { return false };
    !receipt.is_empty() && !root.is_empty() && (receipt == root || receipt == current_user)
}

/// What `GetFileInformationByHandleEx` says of a file or folder the Windows stop proof holds open (`windows_history`).
#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
#[derive(Clone, PartialEq, Eq, Debug)]
struct NativeIdentity {
    volume: u64,
    id: [u8; 16],
    owner: Vec<u8>,
    /// Creation, change and last-write times.
    times: [i64; 3],
    attributes: u32,
    size: u64,
}

#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
const NATIVE_DIRECTORY: u32 = 0x10;
#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
const NATIVE_REPARSE_POINT: u32 = 0x400;

/// GB-111: what changed between two reads of one held object, `None` when nothing that matters did. A receipt file is compared whole: any
/// write, rename or attribute change of it voids the proof. The managed root folder is compared by what makes it that folder (volume, file
/// id, owner, and whether it is a folder or a link): its times and size change whenever an entry is created or removed in it, which the
/// running broker's maintenance does during a cutover, and they say nothing about which folder it is.
#[cfg_attr(not(target_os = "windows"), allow(dead_code))]
fn native_identity_change(before: &NativeIdentity, after: &NativeIdentity, directory: bool) -> Option<&'static str> {
    let kind = |identity: &NativeIdentity| identity.attributes & (NATIVE_DIRECTORY | NATIVE_REPARSE_POINT);
    if before.volume != after.volume {
        return Some("volume");
    }
    if before.id != after.id {
        return Some("file id");
    }
    if before.owner != after.owner {
        return Some("owner");
    }
    if directory {
        return (kind(before) != kind(after)).then_some("folder or link attribute");
    }
    if before.attributes != after.attributes {
        return Some("attributes");
    }
    if before.size != after.size {
        return Some("size");
    }
    ["creation time", "change time", "last-write time"].into_iter().zip(before.times.iter().zip(after.times.iter())).find_map(|(name, (left, right))| (left != right).then_some(name))
}

#[cfg(target_os = "windows")]
mod windows_history {
    use super::*;
    use std::fs::File;
    use std::io::{self, Read};
    use std::os::windows::ffi::OsStrExt;
    use std::os::windows::fs::MetadataExt;
    use std::os::windows::io::{AsRawHandle, FromRawHandle};
    use windows_sys::Win32::Foundation::{CloseHandle, LocalFree, ERROR_INSUFFICIENT_BUFFER, ERROR_SUCCESS, GENERIC_READ, HANDLE, INVALID_HANDLE_VALUE};
    use windows_sys::Win32::Security::Authorization::{GetSecurityInfo, SE_FILE_OBJECT};
    use windows_sys::Win32::Security::{GetLengthSid, GetTokenInformation, IsValidSid, TokenUser, OWNER_SECURITY_INFORMATION, TOKEN_QUERY, TOKEN_USER};
    use windows_sys::Win32::Storage::FileSystem::{
        CreateFileW, FileBasicInfo, FileIdInfo, FileStandardInfo, GetFileInformationByHandleEx, GetFinalPathNameByHandleW, FILE_ATTRIBUTE_DIRECTORY, FILE_ATTRIBUTE_REPARSE_POINT, FILE_BASIC_INFO,
        FILE_FLAG_BACKUP_SEMANTICS, FILE_FLAG_OPEN_REPARSE_POINT, FILE_ID_INFO, FILE_NAME_NORMALIZED, FILE_READ_ATTRIBUTES, FILE_SHARE_READ, FILE_STANDARD_INFO, OPEN_EXISTING, READ_CONTROL,
        VOLUME_NAME_GUID,
    };
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

    type Identity = super::NativeIdentity;

    // Both handles deny write/delete sharing until the caller's final byte read
    // and native recheck. No historical receipt or process is modified.
    pub(super) struct Guard {
        file: File,
        identity: Identity,
        root: File,
        root_identity: Identity,
    }

    fn error(error: io::Error) -> RkError {
        RkError::new(format!("cannot prove native Windows historical ownership: {error}"))
    }

    fn invalid(message: &'static str) -> io::Error {
        io::Error::new(io::ErrorKind::InvalidData, message)
    }

    fn open(path: &Path, directory: bool) -> io::Result<File> {
        let name: Vec<u16> = path.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
        if name[..name.len() - 1].contains(&0) {
            return Err(invalid("historical path contains a null character"));
        }
        let access = READ_CONTROL | FILE_READ_ATTRIBUTES | if directory { 0 } else { GENERIC_READ };
        // SAFETY: name is terminated; no security/template pointer is supplied.
        // OPEN_REPARSE_POINT exposes the final link itself rather than its target.
        let handle = unsafe { CreateFileW(name.as_ptr(), access, FILE_SHARE_READ, std::ptr::null(), OPEN_EXISTING, FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT, std::ptr::null_mut()) };
        if handle == INVALID_HANDLE_VALUE {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: successful CreateFileW returns a unique handle now owned by File.
        Ok(unsafe { File::from_raw_handle(handle) })
    }

    fn owner(handle: HANDLE) -> io::Result<Vec<u8>> {
        let mut sid = std::ptr::null_mut();
        let mut descriptor = std::ptr::null_mut();
        // SAFETY: the API allocates descriptor and points sid inside it; both
        // remain live until after the validated SID bytes have been copied.
        unsafe {
            let status = GetSecurityInfo(handle, SE_FILE_OBJECT, OWNER_SECURITY_INFORMATION, &mut sid, std::ptr::null_mut(), std::ptr::null_mut(), std::ptr::null_mut(), &mut descriptor);
            let result = if status != ERROR_SUCCESS {
                Err(io::Error::from_raw_os_error(status as i32))
            } else if sid.is_null() || IsValidSid(sid) == 0 {
                Err(invalid("historical file has no valid owner SID"))
            } else {
                Ok(std::slice::from_raw_parts(sid.cast::<u8>(), GetLengthSid(sid) as usize).to_vec())
            };
            if !descriptor.is_null() {
                LocalFree(descriptor);
            }
            result
        }
    }

    fn current_user_sid() -> io::Result<Vec<u8>> {
        let mut token = std::ptr::null_mut();
        // SAFETY: GetCurrentProcess supplies a valid pseudo-handle; token is a
        // writable HANDLE. A successful token is closed on every following path.
        if unsafe { OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) } == 0 {
            return Err(io::Error::last_os_error());
        }
        let result = (|| {
            let mut needed = 0;
            // SAFETY: a null buffer with zero size requests the required length.
            let sized = unsafe { GetTokenInformation(token, TokenUser, std::ptr::null_mut(), 0, &mut needed) };
            let size_error = io::Error::last_os_error();
            if sized != 0 || size_error.raw_os_error() != Some(ERROR_INSUFFICIENT_BUFFER as i32) || needed < std::mem::size_of::<TOKEN_USER>() as u32 {
                return Err(invalid("cannot size current process TokenUser"));
            }
            // usize storage supplies TOKEN_USER's pointer alignment. The token
            // API returns the SID inside this same buffer, not a borrowed token.
            let mut buffer = vec![0usize; (needed as usize).div_ceil(std::mem::size_of::<usize>())];
            let capacity = needed;
            // SAFETY: buffer has at least capacity writable bytes and pointer alignment.
            if unsafe { GetTokenInformation(token, TokenUser, buffer.as_mut_ptr().cast(), capacity, &mut needed) } == 0 {
                return Err(io::Error::last_os_error());
            }
            if needed < std::mem::size_of::<TOKEN_USER>() as u32 || needed > capacity {
                return Err(invalid("current process TokenUser has an invalid size"));
            }
            // SAFETY: a complete, aligned TOKEN_USER was returned successfully.
            let sid = unsafe { (*buffer.as_ptr().cast::<TOKEN_USER>()).User.Sid };
            let start = buffer.as_ptr() as usize;
            let end = start + needed as usize;
            let address = sid as usize;
            if address < start || address.checked_add(8).is_none_or(|limit| limit > end) {
                return Err(invalid("current process TokenUser SID is outside its buffer"));
            }
            // SAFETY: the header check above covers SubAuthorityCount at byte 1.
            let length = 8 + usize::from(unsafe { *sid.cast::<u8>().add(1) }) * 4;
            if address.checked_add(length).is_none_or(|limit| limit > end) {
                return Err(invalid("current process TokenUser SID length is invalid"));
            }
            // SAFETY: the complete SID lies in the live token-information buffer.
            if unsafe { IsValidSid(sid) } == 0 || unsafe { GetLengthSid(sid) } as usize != length {
                return Err(invalid("current process TokenUser SID is invalid"));
            }
            // SAFETY: bounds and validity were checked; copy before dropping buffer.
            Ok(unsafe { std::slice::from_raw_parts(sid.cast::<u8>(), length) }.to_vec())
        })();
        // SAFETY: token was successfully opened above and has one owner here.
        unsafe { CloseHandle(token) };
        result
    }

    fn identity(file: &File, directory: bool) -> io::Result<Identity> {
        let handle = file.as_raw_handle();
        // SAFETY: these native result types consist entirely of integers.
        let (mut basic, mut id, mut standard): (FILE_BASIC_INFO, FILE_ID_INFO, FILE_STANDARD_INFO) = unsafe { std::mem::zeroed() };
        // SAFETY: each information class receives its exact writable result type.
        let ok = unsafe {
            GetFileInformationByHandleEx(handle, FileBasicInfo, (&mut basic as *mut FILE_BASIC_INFO).cast(), std::mem::size_of::<FILE_BASIC_INFO>() as u32) != 0
                && GetFileInformationByHandleEx(handle, FileIdInfo, (&mut id as *mut FILE_ID_INFO).cast(), std::mem::size_of::<FILE_ID_INFO>() as u32) != 0
                && GetFileInformationByHandleEx(handle, FileStandardInfo, (&mut standard as *mut FILE_STANDARD_INFO).cast(), std::mem::size_of::<FILE_STANDARD_INFO>() as u32) != 0
        };
        if !ok {
            return Err(io::Error::last_os_error());
        }
        if basic.FileAttributes & FILE_ATTRIBUTE_REPARSE_POINT != 0
            || (basic.FileAttributes & FILE_ATTRIBUTE_DIRECTORY != 0) != directory
            || (standard.Directory != 0) != directory
            || standard.DeletePending != 0
            || standard.EndOfFile < 0
            || id.FileId.Identifier == [0; 16]
        {
            return Err(invalid("historical path is reparse, deleting, or lacks a stable file identity"));
        }
        Ok(Identity {
            volume: id.VolumeSerialNumber,
            id: id.FileId.Identifier,
            owner: owner(handle)?,
            times: [basic.CreationTime, basic.ChangeTime, basic.LastWriteTime],
            attributes: basic.FileAttributes,
            size: standard.EndOfFile as u64,
        })
    }

    fn local_path(file: &File) -> io::Result<String> {
        let mut name = vec![0u16; 32_768];
        // SAFETY: name is a writable UTF-16 buffer; its capacity is passed exactly.
        let length = unsafe { GetFinalPathNameByHandleW(file.as_raw_handle(), name.as_mut_ptr(), name.len() as u32, FILE_NAME_NORMALIZED | VOLUME_NAME_GUID) } as usize;
        if length == 0 {
            return Err(io::Error::last_os_error());
        }
        if length >= name.len() {
            return Err(invalid("historical path exceeds native path buffer"));
        }
        let name = String::from_utf16(&name[..length]).map_err(|_| invalid("historical path is not valid UTF-16"))?;
        // Volume GUID names are host-local volumes, never UNC/SMB aliases.
        if !name.starts_with(r"\\?\Volume{") {
            return Err(invalid("historical file is not on a host-local volume"));
        }
        Ok(name)
    }

    impl Guard {
        pub(super) fn verify(&self, path: &Path) -> RkResult<()> {
            let current = open(path, false).map_err(error)?;
            let checks = [
                ("the held receipt", identity(&self.file, false).map_err(error)?, &self.identity, false),
                ("the receipt at its path", identity(&current, false).map_err(error)?, &self.identity, false),
                ("the managed root", identity(&self.root, true).map_err(error)?, &self.root_identity, true),
            ];
            for (what, now, then, directory) in checks {
                if let Some(field) = native_identity_change(then, &now, directory) {
                    return Err(RkError::new(format!("historical receipt native identity changed during stop proof ({what}: {field}): {}", path.display())));
                }
            }
            Ok(())
        }
    }

    pub(super) fn prior_boot(path: &Path, before: &std::fs::Metadata, bytes: &[u8], root: &Path, receipt: &Value, boot_ms: Option<u64>) -> RkResult<Option<Guard>> {
        let Some(boot_ms) = boot_ms else { return Ok(None) };
        let Some(event_ms) = ["terminalAt", "recoveredAt"].iter().find_map(|field| receipt.get(*field).and_then(Value::as_str).and_then(rustright_service::time::parse_iso8601_utc_millis)) else {
            return Ok(None);
        };
        if !before.is_file() || before.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT != 0 || event_ms >= boot_ms {
            return Ok(None);
        }
        let relative = path.strip_prefix(root).ok().filter(|relative| relative.components().all(|part| matches!(part, std::path::Component::Normal(_))));
        let Some(relative) = relative.and_then(Path::to_str) else { return Ok(None) };
        let file = open(path, false).map_err(error)?;
        let managed = open(root, true).map_err(error)?;
        let native = identity(&file, false).map_err(error)?;
        let root_native = identity(&managed, true).map_err(error)?;
        let current_user = current_user_sid().map_err(error)?;
        let expected = format!("{}\\{relative}", local_path(&managed).map_err(error)?.trim_end_matches('\\'));
        if native.volume != root_native.volume
            || !windows_receipt_owner_allowed(&native.owner, &root_native.owner, Some(&current_user))
            || !local_path(&file).map_err(error)?.eq_ignore_ascii_case(&expected)
            || native.attributes != before.file_attributes()
            || native.size != before.file_size()
            || u64::try_from(native.times[0]).ok() != Some(before.creation_time())
            || u64::try_from(native.times[2]).ok() != Some(before.last_write_time())
            || !windows_preboot_times(native.times, event_ms, boot_ms)
        {
            return Ok(None);
        }
        let mut actual = Vec::new();
        (&file).read_to_end(&mut actual).map_err(error)?;
        if actual != bytes {
            return Err(RkError::new(format!("historical receipt bytes changed before native proof: {}", path.display())));
        }
        let guard = Guard { file, identity: native, root: managed, root_identity: root_native };
        guard.verify(path)?;
        Ok(Some(guard))
    }

    #[cfg(test)]
    mod tests {
        use super::*;

        #[test]
        fn native_token_user_matches_owner_of_current_users_private_file() {
            let directory = tempfile::tempdir().unwrap();
            let path = directory.path().join("owner-proof.json");
            rustright_core::fs::atomic_write_private(&path, b"{}").unwrap();
            let file = open(&path, false).unwrap();
            let owner = owner(file.as_raw_handle()).unwrap();
            let current_user = current_user_sid().unwrap();
            assert!(!current_user.is_empty());
            assert_eq!(owner, current_user);
        }
    }
}

#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
fn explicitly_non_snapshot(receipt: &Value) -> bool {
    receipt.get("snapshot").is_none()
        && receipt.get("gate").is_none()
        && receipt.get("compilerRequired") == Some(&Value::Bool(false))
        && receipt.pointer("/ownership/status").and_then(Value::as_str) == Some("not-evaluated")
}

#[cfg(target_os = "macos")]
fn current_tree_gone(id: &str, metadata: &std::fs::Metadata, receipt: &Value, clock: &dyn Clock, deadline: u64) -> RkResult<bool> {
    use rustright_process::{IdentityState, LineageAnchors, PersistedTree};
    use std::os::macos::fs::MetadataExt;
    unsafe extern "C" {
        fn getuid() -> u32;
    }
    let Some(owner) = receipt.get("processOwnership") else { return Ok(false) };
    let Ok(identity) = serde_json::from_value::<ProcessIdentity>(owner.clone()) else { return Ok(false) };
    let Some(start) = identity.start_time_ms else { return Ok(false) };
    let Some(rustright_core::NativeIdentity::Macos { boot_identity, .. }) = identity.native else { return Ok(false) };
    // The broker persists its own user's receipt before releasing that user's held job.
    // SAFETY: getuid has no preconditions.
    let uid = unsafe { getuid() };
    if identity.pid == 0
        || start == 0
        || metadata.st_uid() != uid
        || Some(boot_identity) != rustright_process::boot_identity()
        || owner.get("processGroupId").and_then(Value::as_u64) != Some(identity.pid as u64)
    {
        return Ok(false);
    }
    let state = rustright_process::identity_state(&identity);
    if state == IdentityState::Unverifiable {
        return Ok(false);
    }
    proof_time_remaining(clock, deadline)?;
    if state != IdentityState::Reused {
        // Broker jobs lead a new session (the same conversion used by persisted_reaper).
        let tree = PersistedTree { pid: identity.pid, process_group_id: Some(identity.pid), identity, uid: Some(uid), session_id: Some(identity.pid) };
        let grace = Duration::from_millis(deadline.saturating_sub(clock.now_ms()).min(5_000));
        if !rustright_process::reap_persisted(&tree, grace).is_complete() {
            return Ok(false);
        }
    }
    // Match cross-restart recovery: legacy noncompiling, non-snapshot executions
    // omit binding keys and use the ordinary marker scan after a complete reaper report.
    if state != IdentityState::Reused && explicitly_non_snapshot(receipt) {
        let result = rustright_process::marked_survivors("RUSTRIGHT_JOB_ID", id, Some(identity.pid), Some(start), 1).is_ok_and(|rows| rows.is_empty());
        proof_time_remaining(clock, deadline)?;
        return Ok(result);
    }
    let anchors = LineageAnchors { job_roots: vec![(identity.pid, start)], session: Some(identity.pid), process_group: Some(identity.pid), broker_pid: 0, job_coalition: None };
    // No current-broker/coalition anchor is invented for a historical execution.
    let result = rustright_process::marked_survivors_strict("RUSTRIGHT_JOB_ID", id, Some(identity.pid), Some(start), 1, &anchors).is_ok_and(|rows| rows.is_empty());
    proof_time_remaining(clock, deadline)?;
    Ok(result)
}

/// Windows: the recorded root is gone (or its id now names a process started at another time), and no live process
/// descends from it by parent id and start time. A Windows job that ended with its reap pending otherwise blocked every
/// cutover until the next reboot: the running broker resolves the reap in memory and writes nothing the installer can read
/// (bogusyogi/rightkit#1514, Dell 2026-11-25, receipt 6c8f20d0: root pid gone, no process left, cutover refused).
#[cfg(target_os = "windows")]
fn current_tree_gone(_id: &str, _metadata: &std::fs::Metadata, receipt: &Value, clock: &dyn Clock, deadline: u64) -> RkResult<bool> {
    use rustright_process::IdentityState;
    let Some(owner) = receipt.get("processOwnership") else { return Ok(false) };
    let Ok(identity) = serde_json::from_value::<ProcessIdentity>(owner.clone()) else { return Ok(false) };
    let Some(start) = identity.start_time_ms else { return Ok(false) };
    if identity.pid == 0 || start == 0 {
        return Ok(false);
    }
    proof_time_remaining(clock, deadline)?;
    if !matches!(rustright_process::identity_state(&identity), IdentityState::Gone | IdentityState::Reused) {
        return Ok(false);
    }
    let gone = rustright_process::live_descendants(identity.pid, start).is_some_and(|found| found.is_empty());
    proof_time_remaining(clock, deadline)?;
    Ok(gone)
}

#[cfg(not(any(target_os = "macos", target_os = "windows")))]
fn current_tree_gone(_id: &str, _metadata: &std::fs::Metadata, _receipt: &Value, _clock: &dyn Clock, _deadline: u64) -> RkResult<bool> {
    Ok(false)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn native(attributes: u32) -> NativeIdentity {
        NativeIdentity { volume: 7, id: [3; 16], owner: vec![1, 2, 3], times: [10, 20, 30], attributes, size: 4096 }
    }

    #[test]
    fn the_managed_root_is_the_same_folder_when_only_its_times_and_size_moved() {
        let before = native(NATIVE_DIRECTORY);
        // The broker created and removed entries in it: change and write times and the index size moved.
        let after = NativeIdentity { times: [10, 99, 98], size: 8192, attributes: NATIVE_DIRECTORY | 0x20, ..before.clone() };
        assert_eq!(native_identity_change(&before, &after, true), None);
        // Another folder, another owner, or a link put in its place is not the same root.
        assert_eq!(native_identity_change(&before, &NativeIdentity { id: [4; 16], ..before.clone() }, true), Some("file id"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { volume: 8, ..before.clone() }, true), Some("volume"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { owner: vec![9], ..before.clone() }, true), Some("owner"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { attributes: NATIVE_DIRECTORY | NATIVE_REPARSE_POINT, ..before.clone() }, true), Some("folder or link attribute"));
    }

    #[test]
    fn a_receipt_file_is_compared_whole() {
        let before = native(0x20);
        assert_eq!(native_identity_change(&before, &before.clone(), false), None);
        assert_eq!(native_identity_change(&before, &NativeIdentity { times: [10, 21, 30], ..before.clone() }, false), Some("change time"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { times: [10, 20, 31], ..before.clone() }, false), Some("last-write time"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { size: 1, ..before.clone() }, false), Some("size"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { attributes: 0x21, ..before.clone() }, false), Some("attributes"));
        assert_eq!(native_identity_change(&before, &NativeIdentity { id: [0; 16], ..before.clone() }, false), Some("file id"));
    }

    #[test]
    fn legacy_positive_requires_exact_recovery_evidence() {
        let mut receipt = json!({"state":"ABANDONED","recoveredAt":"2026-10-11T00:00:00Z","reap":{"reaped":true,"reason":"reaped"}});
        assert!(legacy_positive(&receipt));
        receipt["reap"]["status"] = json!("REAP_PENDING");
        assert!(!legacy_positive(&receipt));
        receipt["reap"] = json!({"reaped":false,"reason":"reap-pending"});
        assert!(!legacy_positive(&receipt));
    }

    #[test]
    fn completion_needs_canonical_name_and_matching_execution() {
        let directory = tempfile::tempdir().unwrap();
        let snapshot = directory.path().to_string_lossy().into_owned();
        let completion = Completion { schema: "rustright.snapshot-reaped.v1".into(), path: snapshot.clone(), handle: "handle".into(), job: Some("job".into()), spawned: Some(true), refused: None };
        let key = hex::encode(Sha256::digest(serde_json::to_vec(&(&snapshot, "handle")).unwrap()));
        assert!(valid_completion(&completion, &key));
        assert!(!valid_completion(&completion, "wrong"));
        assert!(completion_matches(&completion, &json!({"snapshot":{"path":snapshot},"ownership":{"handle":"handle"}})));
        assert!(!completion_matches(&completion, &json!({"snapshot":{"path":"/different"}})));
        assert!(!completion_matches(&completion, &json!({"ownership":{"handle":"different"}})));
        assert!(serde_json::from_value::<Completion>(json!({"schema":"rustright.snapshot-reaped.v1","path":"/snapshot","handle":"handle","job":"job","spawned":true,"extra":true})).is_err());
    }

    #[test]
    fn only_legacy_noncompiling_unbound_history_uses_ordinary_survivor_scan() {
        // Real legacy cargo-update receipts omit snapshot/gate; they do not write null.
        let receipt = json!({"compilerRequired":false,"ownership":{"status":"not-evaluated"}});
        assert!(explicitly_non_snapshot(&receipt));
        for field in ["snapshot", "gate"] {
            for value in [Value::Null, json!({"path":"/snapshot"})] {
                let mut bound = receipt.clone();
                bound[field] = value;
                assert!(!explicitly_non_snapshot(&bound));
            }
        }
        for value in [Value::Null, json!(true)] {
            let mut unknown = receipt.clone();
            unknown["compilerRequired"] = value;
            assert!(!explicitly_non_snapshot(&unknown));
        }
        for field in ["compilerRequired", "ownership"] {
            let mut unknown = receipt.clone();
            unknown.as_object_mut().unwrap().remove(field);
            assert!(!explicitly_non_snapshot(&unknown));
        }
    }

    #[test]
    fn preboot_boundary_is_strict_and_rejects_unreadable_native_times() {
        assert!(before_boot(1, 999_999_999, 2_000));
        assert!(!before_boot(2, 0, 2_000));
        assert!(!before_boot(3, 0, 2_000));
        assert!(!before_boot(-1, 0, 2_000));
        assert!(!before_boot(1, -1, 2_000));
    }

    #[test]
    fn windows_preboot_needs_creation_change_write_and_event_strictly_before_boot() {
        let old = WINDOWS_EPOCH_TICKS as i64 + 10_000;
        let boundary = WINDOWS_EPOCH_TICKS as i64 + 20_000;
        assert!(windows_preboot_times([old; 3], 1, 2));
        assert!(!windows_preboot_times([old; 3], 2, 2));
        for index in 0..3 {
            for invalid in [-1, 0, WINDOWS_EPOCH_TICKS as i64, boundary, boundary + 1, i64::MAX] {
                let mut times = [old; 3];
                times[index] = invalid;
                assert!(!windows_preboot_times(times, 1, 2));
            }
        }
        // A copied write time cannot hide current-boot birth/change evidence.
        assert!(!windows_preboot_times([boundary, boundary, old], 1, 2));
        assert!(!windows_preboot_times([old; 3], 0, 0));
    }

    #[test]
    fn windows_receipt_owner_must_match_managed_root_or_known_current_user() {
        let root = b"root-sid";
        let user = b"user-sid";
        assert!(windows_receipt_owner_allowed(root, root, Some(user)));
        assert!(windows_receipt_owner_allowed(user, root, Some(user)));
        assert!(!windows_receipt_owner_allowed(b"other-sid", root, Some(user)));
        assert!(!windows_receipt_owner_allowed(b"", root, Some(user)));
        assert!(!windows_receipt_owner_allowed(user, b"", Some(user)));
        assert!(!windows_receipt_owner_allowed(root, root, None));
        assert!(!windows_receipt_owner_allowed(root, root, Some(&[])));
    }

    #[test]
    fn unknown_current_boot_receipt_and_held_recovery_stay_unproved() {
        let directory = tempfile::tempdir().unwrap();
        let path = directory.path().join("job.json");
        let receipt = json!({"id":"job","state":"FAILED","reap":{"status":"REAP_PENDING","reaped":false,"escalated":false}});
        let bytes = serde_json::to_vec(&receipt).unwrap();
        std::fs::write(&path, &bytes).unwrap();
        let metadata = std::fs::metadata(&path).unwrap();
        let clock = rustright_core::SystemClock;
        let deadline = clock.now_ms() + 10_000;
        let mut history = History { completions: HashMap::new(), held: HashSet::new(), boot_ms: None, root: directory.path().to_path_buf() };
        assert_eq!(history.prove(&path, &bytes, &metadata, &receipt, &clock, deadline).unwrap(), None);
        let receipt = json!({"id":"job","state":"ABANDONED","recoveredAt":"2026-10-11T00:00:00Z","reap":{"reaped":true,"reason":"reaped"}});
        let bytes = serde_json::to_vec(&receipt).unwrap();
        std::fs::write(&path, &bytes).unwrap();
        let metadata = std::fs::metadata(&path).unwrap();
        history.held.insert("job".into());
        assert_eq!(history.prove(&path, &bytes, &metadata, &receipt, &clock, deadline).unwrap(), None);
    }
}

#[cfg(all(test, target_os = "macos"))]
mod file_precedes_boot_tests {
    use super::*;

    #[test]
    fn a_plain_receipt_file_older_than_the_boot_is_not_opened_and_anything_else_is() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("receipt.json");
        std::fs::write(&file, b"{}").unwrap();
        let managed = std::fs::symlink_metadata(dir.path()).unwrap();
        let meta = std::fs::symlink_metadata(&file).unwrap();
        let now_ms = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap().as_millis() as u64;
        // The host "booted" an hour after the file was written: the file predates the boot.
        assert!(file_precedes_boot(&meta, &managed, Some(now_ms + 3_600_000)));
        // Booted before the file was written, or the boot time is unknown: the receipt is opened.
        assert!(!file_precedes_boot(&meta, &managed, Some(now_ms - 3_600_000)));
        assert!(!file_precedes_boot(&meta, &managed, None));
        // A link is never trusted by its times, nor is a directory.
        let link = dir.path().join("link.json");
        std::os::unix::fs::symlink(&file, &link).unwrap();
        assert!(!file_precedes_boot(&std::fs::symlink_metadata(&link).unwrap(), &managed, Some(now_ms + 3_600_000)));
        assert!(!file_precedes_boot(&managed, &managed, Some(now_ms + 3_600_000)));
    }
}
