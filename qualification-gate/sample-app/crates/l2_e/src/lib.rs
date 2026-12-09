//! Crate l2_e of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L2E;

/// This crate's own weight.
const OWN: u64 = 9;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l1_e::weight() + l1_a::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L2E::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 9);
        assert_eq!(super::name(), "L2E");
    }
}
