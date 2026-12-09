//! Crate tools_a of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct ToolsA;

/// This crate's own weight.
const OWN: u64 = 7;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + l2_b::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    ToolsA::describe()
}

/// Whether the crate weighs anything.
///
/// ```
/// assert!(tools_a::positive());
/// ```
pub fn positive() -> bool {
    weight() > 0
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 7);
        assert_eq!(super::name(), "ToolsA");
    }
}
