//! Build-time write confinement (replaces RightKit's build-helper trace, rightkit#1450). A confined tree, its build scripts and proc
//! macros included, may write only inside the roots it is given; the kernel refuses every other write, so a build that tries fails
//! at the write instead of being traced and judged afterwards.
//!
//! macOS: the program runs under `/usr/bin/sandbox-exec` with a Seatbelt profile that denies `file-write*` outside the roots. The
//! profile is applied before the program's exec and is inherited by everything it starts.
//!
//! Windows: the child's primary token is lowered to Low integrity while it is still suspended, and each root carries an inheritable
//! Low mandatory label. A Low process cannot write to an object labelled Medium, which every unlabelled file is (the user profile,
//! `C:\`, the checkout), nor to `HKCU`. Every process the child starts inherits the Low token.

use std::io;
use std::path::{Path, PathBuf};

/// The Seatbelt launcher. It applies the profile and execs the program in the same process.
#[cfg(target_os = "macos")]
pub const SANDBOX_EXEC: &str = "/usr/bin/sandbox-exec";

/// Device nodes every build writes to (null output, the terminal, descriptor aliases, the dtrace helper `dyld` opens).
const DEVICE_WRITES: &[&str] = &["/dev/null", "/dev/zero", "/dev/tty", "/dev/dtracehelper", "/dev/stdout", "/dev/stderr"];

/// Each root resolved for confinement: created when missing, then canonicalised, because Seatbelt matches real paths
/// (`/var` is `/private/var`) and a Windows label goes on the directory itself. Duplicates and roots inside another root are dropped.
pub fn prepare_roots(roots: &[PathBuf]) -> io::Result<Vec<PathBuf>> {
    let mut resolved = Vec::new();
    for root in roots {
        if !root.is_absolute() {
            return Err(io::Error::new(io::ErrorKind::InvalidInput, format!("write root {} is not absolute", root.display())));
        }
        std::fs::create_dir_all(root)?;
        resolved.push(dunce_canonical(root)?);
    }
    resolved.sort();
    resolved.dedup();
    let covered: Vec<PathBuf> = resolved.iter().filter(|root| resolved.iter().any(|other| other != *root && root.starts_with(other))).cloned().collect();
    resolved.retain(|root| !covered.contains(root));
    Ok(resolved)
}

/// `canonicalize` without the Windows `\\?\` prefix, which neither a label nor a log line needs.
fn dunce_canonical(path: &Path) -> io::Result<PathBuf> {
    let real = std::fs::canonicalize(path)?;
    #[cfg(windows)]
    {
        let text = real.to_string_lossy();
        if let Some(rest) = text.strip_prefix(r"\\?\") {
            if !rest.starts_with("UNC\\") {
                return Ok(PathBuf::from(rest));
            }
        }
    }
    Ok(real)
}

/// The Seatbelt profile that allows everything except file writes outside `roots` (already prepared) and the null and terminal devices.
pub fn seatbelt_profile(roots: &[PathBuf]) -> String {
    let quote = |text: &str| format!("\"{}\"", text.replace('\\', "\\\\").replace('"', "\\\""));
    let mut profile = String::from("(version 1)\n(allow default)\n(deny file-write*)\n");
    for root in roots {
        profile.push_str(&format!("(allow file-write* (subpath {}))\n", quote(&root.to_string_lossy())));
    }
    for device in DEVICE_WRITES {
        profile.push_str(&format!("(allow file-write* (literal {}))\n", quote(device)));
    }
    profile.push_str("(allow file-write* (regex #\"^/dev/fd/[0-9]+$\") (regex #\"^/dev/ttys[0-9]+$\"))\n");
    profile
}

/// The launcher argv that runs `program args` under [`seatbelt_profile`]: `sandbox-exec -p <profile> <program> <args...>`.
#[cfg(target_os = "macos")]
pub fn seatbelt_argv(roots: &[PathBuf], program: &str, args: &[String]) -> (String, Vec<String>) {
    let mut argv = vec!["-p".to_owned(), seatbelt_profile(roots), program.to_owned()];
    argv.extend(args.iter().cloned());
    (SANDBOX_EXEC.to_owned(), argv)
}

/// The SDDL of an inheritable Low no-write-up mandatory label.
#[cfg(windows)]
const LOW_LABEL_SDDL: &str = "S:(ML;OICI;NW;;;LW)";

/// Gives `dir` an inheritable Low mandatory label, so a Low-integrity process may write inside it. A directory that already
/// carries one (set here earlier, or inherited from a labelled parent) is left as it is. Setting the label propagates it to what
/// the directory already holds, so files written before confinement stay writable.
#[cfg(windows)]
pub fn label_low_integrity(dir: &Path) -> io::Result<()> {
    use std::os::windows::ffi::OsStrExt;
    use windows_sys::Win32::Foundation::{LocalFree, ERROR_SUCCESS};
    use windows_sys::Win32::Security::Authorization::{ConvertSecurityDescriptorToStringSecurityDescriptorW, GetNamedSecurityInfoW, SDDL_REVISION_1, SE_FILE_OBJECT};
    use windows_sys::Win32::Security::{LABEL_SECURITY_INFORMATION, PSECURITY_DESCRIPTOR};

    let wide: Vec<u16> = dir.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
    // SAFETY: documented Win32 calls; every out-pointer is a local, and each LocalAlloc'd result is freed once.
    unsafe {
        let mut current: PSECURITY_DESCRIPTOR = std::ptr::null_mut();
        let status =
            GetNamedSecurityInfoW(wide.as_ptr(), SE_FILE_OBJECT, LABEL_SECURITY_INFORMATION, std::ptr::null_mut(), std::ptr::null_mut(), std::ptr::null_mut(), std::ptr::null_mut(), &mut current);
        if status != ERROR_SUCCESS {
            return Err(io::Error::from_raw_os_error(status as i32));
        }
        let mut text: *mut u16 = std::ptr::null_mut();
        let converted = ConvertSecurityDescriptorToStringSecurityDescriptorW(current, SDDL_REVISION_1, LABEL_SECURITY_INFORMATION, &mut text, std::ptr::null_mut());
        LocalFree(current as _);
        if converted == 0 {
            return Err(io::Error::last_os_error());
        }
        let sddl = String::from_utf16_lossy(std::slice::from_raw_parts(text, (0..).take_while(|&i| *text.add(i) != 0).count()));
        LocalFree(text as _);
        if has_low_label(&sddl) {
            return Ok(());
        }
    }
    set_label(dir, LOW_LABEL_SDDL)
}

/// Sets `dir`'s mandatory label to the one `label_sddl` (`S:(ML;...)`) names, propagating it to what the directory holds.
#[cfg(windows)]
fn set_label(dir: &Path, label_sddl: &str) -> io::Result<()> {
    use std::os::windows::ffi::OsStrExt;
    use windows_sys::Win32::Foundation::{LocalFree, ERROR_SUCCESS};
    use windows_sys::Win32::Security::Authorization::{ConvertStringSecurityDescriptorToSecurityDescriptorW, SetNamedSecurityInfoW, SDDL_REVISION_1, SE_FILE_OBJECT};
    use windows_sys::Win32::Security::{GetSecurityDescriptorSacl, ACL, LABEL_SECURITY_INFORMATION, PSECURITY_DESCRIPTOR};

    let wide: Vec<u16> = dir.as_os_str().encode_wide().chain(std::iter::once(0)).collect();
    // SAFETY: documented Win32 calls; every out-pointer is a local, and the LocalAlloc'd descriptor is freed once.
    unsafe {
        let label: Vec<u16> = label_sddl.encode_utf16().chain(std::iter::once(0)).collect();
        let mut descriptor: PSECURITY_DESCRIPTOR = std::ptr::null_mut();
        if ConvertStringSecurityDescriptorToSecurityDescriptorW(label.as_ptr(), SDDL_REVISION_1, &mut descriptor, std::ptr::null_mut()) == 0 {
            return Err(io::Error::last_os_error());
        }
        let (mut present, mut defaulted): (i32, i32) = (0, 0);
        let mut sacl: *mut ACL = std::ptr::null_mut();
        let read = GetSecurityDescriptorSacl(descriptor, &mut present, &mut sacl, &mut defaulted);
        let status = if read == 0 {
            io::Error::last_os_error().raw_os_error().unwrap_or(1) as u32
        } else {
            SetNamedSecurityInfoW(wide.as_ptr() as _, SE_FILE_OBJECT, LABEL_SECURITY_INFORMATION, std::ptr::null_mut(), std::ptr::null_mut(), std::ptr::null(), sacl)
        };
        LocalFree(descriptor as _);
        if status != ERROR_SUCCESS {
            return Err(io::Error::from_raw_os_error(status as i32));
        }
        Ok(())
    }
}

/// Whether a label SDDL (`S:(ML;...)`) grants Low no-write-up to the directory and everything in it, set or inherited.
#[cfg_attr(not(windows), allow(dead_code))]
fn has_low_label(sddl: &str) -> bool {
    sddl.split('(').skip(1).any(|ace| {
        let fields: Vec<&str> = ace.trim_end_matches(')').split(';').collect();
        fields.len() >= 6 && fields[0] == "ML" && fields[1].contains("OI") && fields[1].contains("CI") && fields[2] == "NW" && fields[5] == "LW"
    })
}

/// `SE_GROUP_INTEGRITY` (winnt.h).
#[cfg(windows)]
const SE_GROUP_INTEGRITY: u32 = 0x0000_0020;
/// `SECURITY_MANDATORY_LOW_RID` (winnt.h).
#[cfg(windows)]
const LOW_RID: u32 = 0x0000_1000;

/// Lowers the primary token of `process`, a child created suspended that has run nothing, to Low integrity, then reads the level
/// back: a token that does not report Low is an error, so no child runs unconfined by mistake.
#[cfg(windows)]
pub(crate) fn lower_to_low_integrity(process: windows_sys::Win32::Foundation::HANDLE) -> io::Result<()> {
    use windows_sys::Win32::Foundation::{CloseHandle, LocalFree, HANDLE};
    use windows_sys::Win32::Security::Authorization::ConvertStringSidToSidW;
    use windows_sys::Win32::Security::{
        GetLengthSid, GetSidSubAuthority, GetSidSubAuthorityCount, GetTokenInformation, SetTokenInformation, TokenIntegrityLevel, PSID, SID_AND_ATTRIBUTES, TOKEN_ADJUST_DEFAULT,
        TOKEN_MANDATORY_LABEL, TOKEN_QUERY,
    };
    use windows_sys::Win32::System::Threading::OpenProcessToken;

    struct Closed(HANDLE);
    impl Drop for Closed {
        fn drop(&mut self) {
            // SAFETY: the handle is owned here and closed once.
            unsafe { CloseHandle(self.0) };
        }
    }
    // SAFETY: documented Win32 call sequence; every buffer outlives the call that reads it and the SID is freed once.
    unsafe {
        let mut token: HANDLE = std::ptr::null_mut();
        if OpenProcessToken(process, TOKEN_ADJUST_DEFAULT | TOKEN_QUERY, &mut token) == 0 {
            return Err(io::Error::last_os_error());
        }
        let token = Closed(token);
        let low: Vec<u16> = "S-1-16-4096".encode_utf16().chain(std::iter::once(0)).collect();
        let mut sid: PSID = std::ptr::null_mut();
        if ConvertStringSidToSidW(low.as_ptr(), &mut sid) == 0 {
            return Err(io::Error::last_os_error());
        }
        let label = TOKEN_MANDATORY_LABEL { Label: SID_AND_ATTRIBUTES { Sid: sid, Attributes: SE_GROUP_INTEGRITY } };
        let length = std::mem::size_of::<TOKEN_MANDATORY_LABEL>() as u32 + GetLengthSid(sid);
        let set = SetTokenInformation(token.0, TokenIntegrityLevel, &label as *const _ as *const _, length);
        let set_error = io::Error::last_os_error();
        LocalFree(sid as _);
        if set == 0 {
            return Err(set_error);
        }
        let mut buffer = [0usize; 16];
        let mut returned = 0u32;
        if GetTokenInformation(token.0, TokenIntegrityLevel, buffer.as_mut_ptr().cast(), std::mem::size_of_val(&buffer) as u32, &mut returned) == 0 {
            return Err(io::Error::last_os_error());
        }
        let read = &*(buffer.as_ptr() as *const TOKEN_MANDATORY_LABEL);
        let count = *GetSidSubAuthorityCount(read.Label.Sid);
        let rid = *GetSidSubAuthority(read.Label.Sid, u32::from(count.saturating_sub(1)));
        if rid != LOW_RID {
            return Err(io::Error::other(format!("the child's token reports integrity {rid:#x}, not Low, after lowering")));
        }
        Ok(())
    }
}
