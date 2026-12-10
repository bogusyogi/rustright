//! A cdylib over shell_core, as a Tauri app's library is.

/// The mode shell_core was built in.
pub fn core_mode() -> &'static str {
    shell_core::mode()
}

/// The shell's weight.
pub fn weight() -> u64 {
    shell_core::weight() + l2_a::weight()
}
