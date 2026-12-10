//! Crate l1_a of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L1A;

/// This crate's own weight.
const OWN: u64 = 4;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + codegen::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L1A::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 4);
        assert_eq!(super::name(), "L1A");
    }
}
