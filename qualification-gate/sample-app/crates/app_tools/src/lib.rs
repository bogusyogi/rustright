//! Shared by the two tools.

/// The tools' weight.
pub fn weight() -> u64 {
    l3_a::weight() + l3_e::weight()
}
