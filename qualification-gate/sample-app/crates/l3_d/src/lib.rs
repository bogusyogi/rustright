//! Crate l3_d of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L3D;

/// This crate's own weight.
const OWN: u64 = 9;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l2_d::weight() + l2_e::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L3D::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 9);
        assert_eq!(super::name(), "L3D");
    }
}
