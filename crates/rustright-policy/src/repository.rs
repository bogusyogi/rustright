//! The platform identifier the policy functions take: `win32`, `darwin` or `linux`.

/// Platform identifier: `win32`, `darwin` or `linux`.
pub fn current_platform() -> &'static str {
    if cfg!(windows) {
        "win32"
    } else if cfg!(target_os = "macos") {
        "darwin"
    } else {
        "linux"
    }
}
