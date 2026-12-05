//! Process default DACL for the broker.
//!
//! The grant gives the process token's user SID `FILE_GENERIC_READ |
//! FILE_GENERIC_WRITE` in the token's default DACL, with no inheritance.
//! Objects this process creates afterwards, including the broker's named pipe,
//! take their default security from that DACL. Existing ACEs are kept.
//!
//! Off Windows this is a no-op.

use std::io;

/// Grants this process's user SID read and write access in its default DACL.
/// Call before the broker creates its named pipe.
#[cfg(not(windows))]
pub fn secure_process_default_dacl() -> io::Result<()> {
    Ok(())
}

/// Grants this process's user SID read and write access in its default DACL.
/// Call before the broker creates its named pipe.
#[cfg(windows)]
pub fn secure_process_default_dacl() -> io::Result<()> {
    use windows_sys::Win32::Foundation::{CloseHandle, GetLastError, LocalFree, ERROR_INSUFFICIENT_BUFFER, ERROR_SUCCESS, HANDLE};
    use windows_sys::Win32::Security::Authorization::{SetEntriesInAclW, EXPLICIT_ACCESS_W, GRANT_ACCESS, TRUSTEE_IS_SID, TRUSTEE_IS_USER};
    use windows_sys::Win32::Security::{
        GetTokenInformation, SetTokenInformation, TokenDefaultDacl, TokenUser, ACL, NO_INHERITANCE, TOKEN_ACCESS_MASK, TOKEN_ADJUST_DEFAULT, TOKEN_DEFAULT_DACL, TOKEN_INFORMATION_CLASS, TOKEN_QUERY,
        TOKEN_USER,
    };
    use windows_sys::Win32::Storage::FileSystem::{FILE_GENERIC_READ, FILE_GENERIC_WRITE};
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

    /// Open a token handle for this process. The caller closes it.
    unsafe fn open_process_token(access: TOKEN_ACCESS_MASK) -> io::Result<HANDLE> {
        let mut token: HANDLE = std::ptr::null_mut();
        if OpenProcessToken(GetCurrentProcess(), access, &mut token) == 0 {
            return Err(last_error("OpenProcessToken"));
        }
        Ok(token)
    }

    /// Reads a variable-length token class with the addon's two-call pattern: a size query that must
    /// fail with ERROR_INSUFFICIENT_BUFFER, then the read. The buffer is pointer-aligned because it is
    /// reinterpreted as `TOKEN_USER` or `TOKEN_DEFAULT_DACL`.
    unsafe fn read_token_information(token: HANDLE, class: TOKEN_INFORMATION_CLASS, what: &str) -> io::Result<Vec<usize>> {
        let mut needed: u32 = 0;
        GetTokenInformation(token, class, std::ptr::null_mut(), 0, &mut needed);
        if GetLastError() != ERROR_INSUFFICIENT_BUFFER {
            return Err(last_error(&format!("GetTokenInformation({what} size)")));
        }
        let mut buffer = vec![0usize; (needed as usize).div_ceil(std::mem::size_of::<usize>())];
        let mut returned: u32 = 0;
        if GetTokenInformation(token, class, buffer.as_mut_ptr().cast(), needed, &mut returned) == 0 {
            return Err(last_error(&format!("GetTokenInformation({what})")));
        }
        Ok(buffer)
    }

    /// Mirrors `GrantCurrentUserDefaultDacl` after the token is open. Every buffer and the new ACL are
    /// released on each return path, as the addon does.
    unsafe fn grant_user_default_dacl(token: HANDLE) -> io::Result<()> {
        let user_buffer = read_token_information(token, TokenUser, "TokenUser")?;
        let dacl_buffer = read_token_information(token, TokenDefaultDacl, "TokenDefaultDacl")?;
        let token_user = user_buffer.as_ptr().cast::<TOKEN_USER>();
        let current = dacl_buffer.as_ptr().cast::<TOKEN_DEFAULT_DACL>();

        let mut access: EXPLICIT_ACCESS_W = std::mem::zeroed();
        access.grfAccessPermissions = FILE_GENERIC_READ | FILE_GENERIC_WRITE;
        access.grfAccessMode = GRANT_ACCESS;
        access.grfInheritance = NO_INHERITANCE;
        access.Trustee.TrusteeForm = TRUSTEE_IS_SID;
        access.Trustee.TrusteeType = TRUSTEE_IS_USER;
        // The addon stores the SID pointer in ptstrName, which is a PWSTR by type only.
        access.Trustee.ptstrName = (*token_user).User.Sid.cast();

        let mut updated: *mut ACL = std::ptr::null_mut();
        let acl_error = SetEntriesInAclW(1, &access, (*current).DefaultDacl, &mut updated);
        if acl_error != ERROR_SUCCESS {
            return Err(win32_error("SetEntriesInAclW", acl_error));
        }

        let replacement = TOKEN_DEFAULT_DACL { DefaultDacl: updated };
        let changed = SetTokenInformation(token, TokenDefaultDacl, (&replacement as *const TOKEN_DEFAULT_DACL).cast(), std::mem::size_of::<TOKEN_DEFAULT_DACL>() as u32);
        let change_error = if changed == 0 { Some(GetLastError()) } else { None };
        LocalFree(updated.cast());
        match change_error {
            Some(code) => Err(win32_error("SetTokenInformation(TokenDefaultDacl)", code)),
            None => Ok(()),
        }
    }

    // SAFETY: the token handle is closed on every path, after the grant has finished with the buffers.
    unsafe {
        let token = open_process_token(TOKEN_QUERY | TOKEN_ADJUST_DEFAULT)?;
        let result = grant_user_default_dacl(token);
        CloseHandle(token);
        result
    }
}

/// Message shape: `<what> failed with Win32 error <code>`.
#[cfg(windows)]
fn win32_error(what: &str, code: u32) -> io::Error {
    io::Error::other(format!("{what} failed with Win32 error {code}"))
}

#[cfg(windows)]
fn last_error(what: &str) -> io::Error {
    // SAFETY: GetLastError reads thread-local state and has no preconditions.
    let code = unsafe { windows_sys::Win32::Foundation::GetLastError() };
    win32_error(what, code)
}
