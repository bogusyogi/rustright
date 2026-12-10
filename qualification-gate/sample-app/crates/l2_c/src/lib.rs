//! Crate l2_c of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct L2C;

/// This crate's own weight.
const OWN: u64 = 7;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l1_c::weight() + l1_d::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    L2C::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 7);
        assert_eq!(super::name(), "L2C");
    }
}

#[cfg(test)]
mod with_a_test_only_dependency {
    #[test]
    fn uses_l1_e() {
        assert!(l1_e::weight() > 0);
    }
}
