//! A crate whose source is partly written by its build script.

include!(concat!(env!("OUT_DIR"), "/generated.rs"));

#[cfg(test)]
mod tests {
    /// Reads `greeting.txt` when the test runs, so a crate left as it was built before the file
    /// changed fails here.
    #[test]
    fn greeting_comes_from_the_build_script() {
        let now = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/greeting.txt"))
            .expect("greeting.txt is beside the manifest");
        assert_eq!(super::GREETING, now.trim());
        assert!(super::GREETING.starts_with("hello"));
    }
}
