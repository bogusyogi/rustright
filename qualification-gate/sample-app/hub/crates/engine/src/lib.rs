//! Crate engine of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct Engine;

/// This crate's own weight.
const OWN: u64 = 3;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + protocol::weight() + l2_a::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    Engine::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 3);
        assert_eq!(super::name(), "Engine");
    }
}
