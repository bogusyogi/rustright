//! Security attributes for the broker's Windows named pipe (#93, harness-level C: block).
//!
//! Agents run at Low integrity so the kernel refuses their writes to Medium objects (the user profile).
//! A pipe without a mandatory label is Medium, and the default policy (no-write-up) then stops a Low client
//! from opening it for write. The fix is a SACL with a mandatory-label ACE at Low:
//! `S:(ML;;NW;;;LW)` (ML = mandatory label, NW = no-write-up, LW = Low integrity).
//!
//! The DACL is unchanged: it is the process's own default DACL (the token's `TokenDefaultDacl`, which
//! `secure_process_default_dacl` sets first), exactly what a null `SECURITY_ATTRIBUTES` gave before. The
//! label only widens the integrity check; the DACL still decides who may connect. A SACL-only descriptor
//! would have no DACL, which Windows treats as "everyone full control", so the DACL is always set explicitly.

/// The mandatory-label SACL that lets Low-integrity clients connect.
#[cfg(windows)]
pub(crate) const LOW_IL_LABEL_SACL: &str = "S:(ML;;NW;;;LW)";

#[cfg(windows)]
pub(crate) use imp::create_pipe;

#[cfg(windows)]
mod imp {
    use super::LOW_IL_LABEL_SACL;
    use std::ffi::c_void;
    use std::io;
    use tokio::net::windows::named_pipe::{NamedPipeServer, ServerOptions};
    use windows_sys::Win32::Foundation::{CloseHandle, LocalFree, HANDLE};
    use windows_sys::Win32::Security::Authorization::ConvertStringSecurityDescriptorToSecurityDescriptorW;
    use windows_sys::Win32::Security::{
        GetSecurityDescriptorSacl, GetTokenInformation, InitializeSecurityDescriptor, SetSecurityDescriptorDacl, SetSecurityDescriptorSacl, TokenDefaultDacl, ACL, SECURITY_ATTRIBUTES,
        SECURITY_DESCRIPTOR, TOKEN_DEFAULT_DACL, TOKEN_QUERY,
    };
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

    const SDDL_REVISION_1: u32 = 1;
    const SECURITY_DESCRIPTOR_REVISION: u32 = 1;

    /// Owns everything the absolute descriptor points into, so the pointers stay valid until the pipe exists.
    struct Descriptor {
        sd: Box<SECURITY_DESCRIPTOR>,
        // Backing storage that `sd` references.
        _dacl_buffer: Vec<u64>,
        label_sd: *mut c_void,
    }

    impl Drop for Descriptor {
        fn drop(&mut self) {
            if !self.label_sd.is_null() {
                // SAFETY: allocated by ConvertStringSecurityDescriptorToSecurityDescriptorW (LocalAlloc).
                unsafe { LocalFree(self.label_sd) };
            }
        }
    }

    fn last_error(what: &str) -> io::Error {
        io::Error::other(format!("{what}: {}", io::Error::last_os_error()))
    }

    fn build_descriptor() -> io::Result<Descriptor> {
        // SAFETY: plain Win32 calls with buffers sized by the API's own length reports.
        unsafe {
            // 1. The process default DACL, from its own token.
            let mut token: HANDLE = std::ptr::null_mut();
            if OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) == 0 {
                return Err(last_error("OpenProcessToken"));
            }
            let mut needed = 0u32;
            GetTokenInformation(token, TokenDefaultDacl, std::ptr::null_mut(), 0, &mut needed);
            let mut buffer = vec![0u64; (needed as usize).div_ceil(8).max(1)];
            let ok = GetTokenInformation(token, TokenDefaultDacl, buffer.as_mut_ptr().cast(), needed, &mut needed);
            let error = if ok == 0 { Some(last_error("GetTokenInformation(TokenDefaultDacl)")) } else { None };
            CloseHandle(token);
            if let Some(error) = error {
                return Err(error);
            }
            let dacl: *mut ACL = (*buffer.as_ptr().cast::<TOKEN_DEFAULT_DACL>()).DefaultDacl;
            if dacl.is_null() {
                // A null DACL would grant everyone access. Refuse rather than widen the pipe.
                return Err(io::Error::other("process token has no default DACL; refusing to create the broker pipe without one"));
            }

            // 2. The mandatory-label SACL, parsed from SDDL.
            let wide: Vec<u16> = LOW_IL_LABEL_SACL.encode_utf16().chain(std::iter::once(0)).collect();
            let mut label_sd: *mut c_void = std::ptr::null_mut();
            if ConvertStringSecurityDescriptorToSecurityDescriptorW(wide.as_ptr(), SDDL_REVISION_1, &mut label_sd, std::ptr::null_mut()) == 0 {
                return Err(last_error("ConvertStringSecurityDescriptorToSecurityDescriptorW"));
            }
            let mut descriptor = Descriptor { sd: Box::new(std::mem::zeroed()), _dacl_buffer: buffer, label_sd };
            let (mut present, mut defaulted) = (0i32, 0i32);
            let mut sacl: *mut ACL = std::ptr::null_mut();
            if GetSecurityDescriptorSacl(label_sd, &mut present, &mut sacl, &mut defaulted) == 0 || present == 0 || sacl.is_null() {
                return Err(last_error("GetSecurityDescriptorSacl"));
            }

            // 3. One absolute descriptor carrying both.
            let psd = (&mut *descriptor.sd as *mut SECURITY_DESCRIPTOR).cast::<c_void>();
            if InitializeSecurityDescriptor(psd, SECURITY_DESCRIPTOR_REVISION) == 0 {
                return Err(last_error("InitializeSecurityDescriptor"));
            }
            if SetSecurityDescriptorDacl(psd, 1, dacl, 0) == 0 {
                return Err(last_error("SetSecurityDescriptorDacl"));
            }
            if SetSecurityDescriptorSacl(psd, 1, sacl, 0) == 0 {
                return Err(last_error("SetSecurityDescriptorSacl"));
            }
            Ok(descriptor)
        }
    }

    /// Creates one pipe instance carrying the default DACL plus the Low-integrity label. Synchronous and
    /// holds no raw pointer past its return, so callers can stay `Send` across awaits.
    pub(crate) fn create_pipe(name: &str, first_instance: bool) -> io::Result<NamedPipeServer> {
        let mut descriptor = build_descriptor()?;
        let mut attributes =
            SECURITY_ATTRIBUTES { nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32, lpSecurityDescriptor: (&mut *descriptor.sd as *mut SECURITY_DESCRIPTOR).cast(), bInheritHandle: 0 };
        let mut options = ServerOptions::new();
        options.first_pipe_instance(first_instance).reject_remote_clients(true);
        // SAFETY: `attributes` and the descriptor it points to outlive this call; the kernel copies them.
        unsafe { options.create_with_security_attributes_raw(name, (&mut attributes as *mut SECURITY_ATTRIBUTES).cast()) }
    }
}
