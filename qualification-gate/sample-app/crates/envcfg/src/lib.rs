//! The flavour the build script found.

/// The flavour, as built.
pub fn flavour() -> &'static str {
    env!("SAMPLE_FLAVOUR_VALUE")
}

/// The flavour's weight.
pub fn weight() -> u64 {
    flavour().len() as u64
}
