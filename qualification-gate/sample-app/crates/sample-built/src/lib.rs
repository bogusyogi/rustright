//! A crate whose source is partly written by its build script.

include!(concat!(env!("OUT_DIR"), "/generated.rs"));

#[cfg(test)]
mod tests {
    #[test]
    fn greeting_comes_from_the_build_script() {
        assert_eq!(super::GREETING, "hello from the build script");
    }
}
