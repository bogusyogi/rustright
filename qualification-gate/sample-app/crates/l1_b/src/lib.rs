//! Crate l1_b of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L1B;

/// This crate's own weight.
const OWN: u64 = 5;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + codegen::weight() + envcfg::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L1B::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 5);
        assert_eq!(super::name(), "L1B");
    }
}
