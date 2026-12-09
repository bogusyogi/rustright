//! Crate l2_b of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L2B;

/// This crate's own weight.
const OWN: u64 = 6;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l1_b::weight() + l1_c::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L2B::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 6);
        assert_eq!(super::name(), "L2B");
    }
}
