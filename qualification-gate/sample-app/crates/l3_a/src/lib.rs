//! Crate l3_a of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L3A;

/// This crate's own weight.
const OWN: u64 = 6;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l2_a::weight() + l2_b::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L3A::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 6);
        assert_eq!(super::name(), "L3A");
    }
}
