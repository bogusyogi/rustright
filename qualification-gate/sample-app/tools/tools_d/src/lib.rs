//! Crate tools_d of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct ToolsD;

/// This crate's own weight.
const OWN: u64 = 7;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN + tools_b::weight() + tools_c::weight()
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    ToolsD::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= 7);
        assert_eq!(super::name(), "ToolsD");
    }
}
