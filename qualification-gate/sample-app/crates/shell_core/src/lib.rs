//! The core under the shell. Its "test" feature is for the shell's tests.
use macros::Describe;

/// The core, described.
#[derive(Describe)]
pub struct ShellCore;

/// "test" when built with the test feature, "release" otherwise.
pub fn mode() -> &'static str {
    if cfg!(feature = "test") {
        "test"
    } else {
        "release"
    }
}

/// The core's weight.
pub fn weight() -> u64 {
    ShellCore::describe().len() as u64
}
