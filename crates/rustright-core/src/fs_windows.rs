//! Windows owner-only temp creation (`create_new_owner_only`): a DACL granting full access
//! to the current process token's user only, applied at `CreateFileW`.

use std::fs::File;
use std::io;
use std::os::windows::ffi::OsStrExt;
use std::os::windows::io::FromRawHandle;
use std::path::Path;
use windows_sys::Win32::Foundation::{CloseHandle, LocalFree, GENERIC_READ, GENERIC_WRITE, HANDLE, HLOCAL, INVALID_HANDLE_VALUE};
use windows_sys::Win32::Security::Authorization::{ConvertSidToStringSidW, ConvertStringSecurityDescriptorToSecurityDescriptorW, SDDL_REVISION_1};
use windows_sys::Win32::Security::Authorization::{ConvertStringSidToSidW, GetSecurityInfo, SE_FILE_OBJECT};
use windows_sys::Win32::Security::{
    AclSizeInformation, EqualSid, GetAce, GetAclInformation, GetTokenInformation, TokenUser, ACE_HEADER, ACL, ACL_SIZE_INFORMATION, DACL_SECURITY_INFORMATION, OWNER_SECURITY_INFORMATION, PSID,
    SECURITY_ATTRIBUTES, TOKEN_QUERY, TOKEN_USER,
};
use windows_sys::Win32::Storage::FileSystem::{CreateFileW, CREATE_NEW, FILE_ATTRIBUTE_NORMAL, FILE_SHARE_DELETE, FILE_SHARE_READ, FILE_SHARE_WRITE};
use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

fn wide(path: &Path) -> Vec<u16> {
    path.as_os_str().encode_wide().chain(std::iter::once(0)).collect()
}

fn current_user_sid_string() -> io::Result<Vec<u16>> {
    unsafe {
        let mut token: HANDLE = std::ptr::null_mut();
        if OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) == 0 {
            return Err(io::Error::last_os_error());
        }
        let mut needed: u32 = 0;
        GetTokenInformation(token, TokenUser, std::ptr::null_mut(), 0, &mut needed);
        let mut buffer = vec![0usize; (needed as usize).div_ceil(std::mem::size_of::<usize>())];
        let ok = GetTokenInformation(token, TokenUser, buffer.as_mut_ptr() as *mut _, needed, &mut needed);
        CloseHandle(token);
        if ok == 0 {
            return Err(io::Error::last_os_error());
        }
        let user = &*(buffer.as_ptr() as *const TOKEN_USER);
        let mut sid_string: *mut u16 = std::ptr::null_mut();
        if ConvertSidToStringSidW(user.User.Sid, &mut sid_string) == 0 {
            return Err(io::Error::last_os_error());
        }
        let mut len = 0;
        while *sid_string.add(len) != 0 {
            len += 1;
        }
        let sid = std::slice::from_raw_parts(sid_string, len).to_vec();
        LocalFree(sid_string as HLOCAL);
        Ok(sid)
    }
}

pub(crate) fn create_new_owner_only(path: &Path) -> io::Result<File> {
    let sid = current_user_sid_string()?;
    let sid = String::from_utf16_lossy(&sid);
    let sddl: Vec<u16> = format!("O:{sid}D:P(A;;FA;;;{sid})").encode_utf16().chain(std::iter::once(0)).collect();
    unsafe {
        let mut descriptor: *mut core::ffi::c_void = std::ptr::null_mut();
        if ConvertStringSecurityDescriptorToSecurityDescriptorW(sddl.as_ptr(), SDDL_REVISION_1, &mut descriptor, std::ptr::null_mut()) == 0 {
            return Err(io::Error::last_os_error());
        }
        let attributes = SECURITY_ATTRIBUTES { nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32, lpSecurityDescriptor: descriptor, bInheritHandle: 0 };
        let handle = CreateFileW(
            wide(path).as_ptr(),
            GENERIC_WRITE | GENERIC_READ,
            FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
            &attributes,
            CREATE_NEW,
            FILE_ATTRIBUTE_NORMAL,
            std::ptr::null_mut(),
        );
        LocalFree(descriptor as HLOCAL);
        if handle == INVALID_HANDLE_VALUE {
            return Err(io::Error::last_os_error());
        }
        Ok(File::from_raw_handle(handle as *mut _))
    }
}

/// Checks from the file's own security descriptor that it is owned by the current token's user and that its DACL grants only that user and SYSTEM
/// (an explicit grant to anyone else, or no DACL at all, is refused). Reads with a handle opened for READ_CONTROL only.
pub(crate) fn verify_owner_only(path: &Path) -> io::Result<()> {
    use windows_sys::Win32::Foundation::ERROR_SUCCESS;
    use windows_sys::Win32::Storage::FileSystem::READ_CONTROL;
    use windows_sys::Win32::Storage::FileSystem::{FILE_FLAG_BACKUP_SEMANTICS, OPEN_EXISTING};
    let sid_text = current_user_sid_string()?;
    let mut user_sid: PSID = std::ptr::null_mut();
    let mut system_sid: PSID = std::ptr::null_mut();
    let system_text: Vec<u16> = "S-1-5-18".encode_utf16().chain(std::iter::once(0)).collect();
    let mut sid_z = sid_text.clone();
    sid_z.push(0);
    unsafe {
        if ConvertStringSidToSidW(sid_z.as_ptr(), &mut user_sid) == 0 || ConvertStringSidToSidW(system_text.as_ptr(), &mut system_sid) == 0 {
            let error = io::Error::last_os_error();
            if !user_sid.is_null() {
                LocalFree(user_sid as HLOCAL);
            }
            return Err(error);
        }
        let handle =
            CreateFileW(wide(path).as_ptr(), READ_CONTROL, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, std::ptr::null(), OPEN_EXISTING, FILE_FLAG_BACKUP_SEMANTICS, std::ptr::null_mut());
        let outcome = if handle == INVALID_HANDLE_VALUE {
            Err(io::Error::last_os_error())
        } else {
            let mut owner: PSID = std::ptr::null_mut();
            let mut dacl: *mut ACL = std::ptr::null_mut();
            let mut descriptor: *mut core::ffi::c_void = std::ptr::null_mut();
            let status =
                GetSecurityInfo(handle, SE_FILE_OBJECT, OWNER_SECURITY_INFORMATION | DACL_SECURITY_INFORMATION, &mut owner, std::ptr::null_mut(), &mut dacl, std::ptr::null_mut(), &mut descriptor);
            let result = if status != ERROR_SUCCESS {
                Err(io::Error::from_raw_os_error(status as i32))
            } else if owner.is_null() || EqualSid(owner, user_sid) == 0 {
                Err(io::Error::new(io::ErrorKind::PermissionDenied, format!("{} is not owned by the current user", path.display())))
            } else if dacl.is_null() {
                Err(io::Error::new(io::ErrorKind::PermissionDenied, format!("{} has no DACL (everyone has access)", path.display())))
            } else {
                check_dacl(dacl, user_sid, system_sid, path)
            };
            if !descriptor.is_null() {
                LocalFree(descriptor as HLOCAL);
            }
            CloseHandle(handle);
            result
        };
        LocalFree(user_sid as HLOCAL);
        LocalFree(system_sid as HLOCAL);
        outcome
    }
}

/// Every ACE of `dacl` names `user` or `system`.
unsafe fn check_dacl(dacl: *mut ACL, user: PSID, system: PSID, path: &Path) -> io::Result<()> {
    let mut info: ACL_SIZE_INFORMATION = std::mem::zeroed();
    if GetAclInformation(dacl, &mut info as *mut _ as *mut _, std::mem::size_of::<ACL_SIZE_INFORMATION>() as u32, AclSizeInformation) == 0 {
        return Err(io::Error::last_os_error());
    }
    for index in 0..info.AceCount {
        let mut ace: *mut core::ffi::c_void = std::ptr::null_mut();
        if GetAce(dacl, index, &mut ace) == 0 {
            return Err(io::Error::last_os_error());
        }
        // Every access ACE type starts {header, mask, sid}: the SID follows the 4-byte mask after the 4-byte header.
        let _header = &*(ace as *const ACE_HEADER);
        let sid = (ace as *const u8).add(std::mem::size_of::<ACE_HEADER>() + 4) as PSID;
        if EqualSid(sid, user) == 0 && EqualSid(sid, system) == 0 {
            return Err(io::Error::new(io::ErrorKind::PermissionDenied, format!("{} grants access to an account other than its owner and SYSTEM", path.display())));
        }
    }
    Ok(())
}
