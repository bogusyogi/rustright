//! Windows side: Low-integrity restricted token, CreateProcessAsUserW, and the write-block self-probe.
//! Written against the `windows` 0.62 API; not compiled by the author (see the report).

use std::ffi::c_void;
use windows::core::{w, PCWSTR, PWSTR};
use windows::Win32::Foundation::{CloseHandle, HANDLE};
use windows::Win32::Security::Authorization::ConvertStringSidToSidW;
use windows::Win32::Security::{
    CreateRestrictedToken, GetLengthSid, SetTokenInformation, TokenIntegrityLevel, DISABLE_MAX_PRIVILEGE, PSID, SID_AND_ATTRIBUTES, TOKEN_ADJUST_DEFAULT, TOKEN_ASSIGN_PRIMARY, TOKEN_DUPLICATE,
    TOKEN_MANDATORY_LABEL, TOKEN_QUERY,
};
use windows::Win32::System::Threading::{
    CreateProcessAsUserW, GetCurrentProcess, GetExitCodeProcess, OpenProcessToken, WaitForSingleObject, CREATE_NO_WINDOW, CREATE_UNICODE_ENVIRONMENT, INFINITE, PROCESS_INFORMATION, STARTUPINFOW,
};

/// `SE_GROUP_INTEGRITY` (winnt.h); the windows crate does not export it.
const SE_GROUP_INTEGRITY: u32 = 0x0000_0020;

/// Exit codes of the hidden `--internal-probe` child.
pub const PROBE_CREATED: u32 = 0;
pub const PROBE_DENIED: u32 = 10;
pub const PROBE_OTHER_ERROR: u32 = 11;

/// A handle closed on drop.
pub struct Owned(pub HANDLE);

impl Drop for Owned {
    fn drop(&mut self) {
        // SAFETY: the handle is owned by this wrapper and closed exactly once.
        unsafe {
            let _ = CloseHandle(self.0);
        }
    }
}

/// A primary token derived from the caller's own: privileges stripped (`DISABLE_MAX_PRIVILEGE`) and the
/// integrity level lowered to Low (S-1-16-4096). No restricting SIDs are added: with them every access check
/// must pass twice and ordinary tooling (named pipes, D: files) would start failing; the Low label alone gives
/// the C: block. Because the token is a restricted version of the caller's own primary token,
/// CreateProcessAsUserW needs no SeAssignPrimaryTokenPrivilege.
pub fn low_integrity_token() -> Result<Owned, String> {
    // SAFETY: documented Win32 call sequence; every buffer outlives the call that reads it.
    unsafe {
        let mut current = HANDLE::default();
        OpenProcessToken(GetCurrentProcess(), TOKEN_DUPLICATE | TOKEN_ASSIGN_PRIMARY | TOKEN_QUERY | TOKEN_ADJUST_DEFAULT, &mut current).map_err(|e| format!("OpenProcessToken failed: {e}"))?;
        let current = Owned(current);

        let mut restricted = HANDLE::default();
        CreateRestrictedToken(current.0, DISABLE_MAX_PRIVILEGE, None, None, None, &mut restricted).map_err(|e| format!("CreateRestrictedToken failed: {e}"))?;
        let restricted = Owned(restricted);

        let mut sid = PSID::default();
        ConvertStringSidToSidW(w!("S-1-16-4096"), &mut sid).map_err(|e| format!("ConvertStringSidToSidW(Low) failed: {e}"))?;
        // `sid` is LocalAlloc'd; this process is short-lived, so it is left for process exit.
        let label = TOKEN_MANDATORY_LABEL { Label: SID_AND_ATTRIBUTES { Sid: sid, Attributes: SE_GROUP_INTEGRITY } };
        let length = std::mem::size_of::<TOKEN_MANDATORY_LABEL>() as u32 + GetLengthSid(sid);
        SetTokenInformation(restricted.0, TokenIntegrityLevel, &label as *const _ as *const c_void, length).map_err(|e| format!("SetTokenInformation(TokenIntegrityLevel=Low) failed: {e}"))?;
        Ok(restricted)
    }
}

/// Starts `command_line` under `token` with `env_block` (UTF-16, double-null terminated), inheriting the
/// console and standard handles. Returns the process handle.
pub fn spawn(token: &Owned, command_line: &str, env_block: &[u16]) -> Result<Owned, String> {
    spawn_no_window(token, command_line, env_block, false)
}

/// Like [`spawn`], with `CREATE_NO_WINDOW` when `no_window` is set.
pub fn spawn_no_window(token: &Owned, command_line: &str, env_block: &[u16], no_window: bool) -> Result<Owned, String> {
    let mut command: Vec<u16> = command_line.encode_utf16().chain(std::iter::once(0)).collect();
    let startup = STARTUPINFOW { cb: std::mem::size_of::<STARTUPINFOW>() as u32, ..Default::default() };
    let mut info = PROCESS_INFORMATION::default();
    let flags = if no_window { CREATE_UNICODE_ENVIRONMENT | CREATE_NO_WINDOW } else { CREATE_UNICODE_ENVIRONMENT };
    // SAFETY: `command` is a writable NUL-terminated buffer (CreateProcess may modify it); `env_block` is a
    // valid Unicode environment block matching CREATE_UNICODE_ENVIRONMENT.
    unsafe {
        CreateProcessAsUserW(Some(token.0), PCWSTR::null(), Some(PWSTR(command.as_mut_ptr())), None, None, true, flags, Some(env_block.as_ptr() as *const c_void), PCWSTR::null(), &startup, &mut info)
            .map_err(|e| format!("CreateProcessAsUserW failed: {e}"))?;
        let _thread = Owned(info.hThread);
        Ok(Owned(info.hProcess))
    }
}

/// Waits for the process and returns its exit code.
pub fn wait(process: &Owned) -> Result<u32, String> {
    // SAFETY: valid process handle.
    unsafe {
        WaitForSingleObject(process.0, INFINITE);
        let mut code = 0u32;
        GetExitCodeProcess(process.0, &mut code).map_err(|e| format!("GetExitCodeProcess failed: {e}"))?;
        Ok(code)
    }
}

/// Convenience: spawn and wait.
pub fn run(token: &Owned, command_line: &str, env_block: &[u16]) -> Result<u32, String> {
    let process = spawn(token, command_line, env_block)?;
    wait(&process)
}

/// Convenience: spawn (optionally windowless) and wait.
pub fn run_no_window(token: &Owned, command_line: &str, env_block: &[u16], no_window: bool) -> Result<u32, String> {
    let process = spawn_no_window(token, command_line, env_block, no_window)?;
    wait(&process)
}

/// Body of the hidden `--internal-probe <path>` child (it runs at Low): try to create `path` exclusively.
pub fn probe_child(path: &str) -> i32 {
    match std::fs::OpenOptions::new().write(true).create_new(true).open(path) {
        Ok(_) => PROBE_CREATED as i32,
        Err(error) if error.kind() == std::io::ErrorKind::PermissionDenied || error.raw_os_error() == Some(5) => PROBE_DENIED as i32,
        Err(error) => {
            eprintln!("probe: {error}");
            PROBE_OTHER_ERROR as i32
        }
    }
}
