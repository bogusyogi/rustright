//! Crate tools_g of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct ToolsG;

/// This crate's own weight.
const OWN: u64 = 1;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    ToolsG::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 1);
        assert_eq!(super::name(), "ToolsG");
    }
}
