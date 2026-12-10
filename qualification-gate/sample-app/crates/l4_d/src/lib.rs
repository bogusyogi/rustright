//! Crate l4_d of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L4D;

/// This crate's own weight.
const OWN: u64 = 10;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l3_d::weight() + l3_e::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L4D::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 10);
        assert_eq!(super::name(), "L4D");
    }
}
