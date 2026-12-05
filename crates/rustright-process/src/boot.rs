//! A stable identity of the current boot (audit GB-55): two readings are equal exactly when no reboot lies between them. A process recorded under one boot
//! is gone under any other, so a recovery that finds a different boot proves every recorded tree dead without a scan.

/// `text` as a 64-bit FNV-1a number: a boot identity that stays `Copy` in the records that hold it. It names a boot, it authenticates nothing.
pub fn boot_identity_of(text: &str) -> u64 {
    text.bytes().fold(0xcbf2_9ce4_8422_2325_u64, |hash, byte| (hash ^ u64::from(byte)).wrapping_mul(0x0100_0000_01b3))
}

/// The identity of the boot this process runs in, or `None` when the platform names none that can be trusted. Linux reads the kernel's boot id and macOS
/// the boot time (`kern.boottime`); a Windows host reads none: there a recorded owner's process identity carries its start time, which a reboot always
/// changes, so the owning broker's identity already is the boot proof (the Job Object dies with the machine).
pub fn boot_identity() -> Option<u64> {
    #[cfg(target_os = "linux")]
    {
        let id = std::fs::read_to_string("/proc/sys/kernel/random/boot_id").ok()?;
        let id = id.trim();
        (!id.is_empty()).then(|| boot_identity_of(id))
    }
    #[cfg(target_os = "macos")]
    {
        let mut boot = libc::timeval { tv_sec: 0, tv_usec: 0 };
        let mut length = std::mem::size_of::<libc::timeval>();
        // SAFETY: `sysctlbyname` writes at most `length` bytes into `boot`, a timeval, for the name `kern.boottime`.
        let status = unsafe { libc::sysctlbyname(c"kern.boottime".as_ptr(), (&mut boot as *mut libc::timeval).cast(), &mut length, std::ptr::null_mut(), 0) };
        (status == 0 && boot.tv_sec != 0).then(|| boot_identity_of(&format!("{}.{}", boot.tv_sec, boot.tv_usec)))
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos")))]
    {
        None
    }
}
