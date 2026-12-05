//! The library half of the sample program. It uses all three other crates.

use sample_macros::shout;

/// The line the program prints.
pub fn report() -> String {
    let total = sample_core::add(sample_core::fibonacci(10), 45);
    let greeting = if cfg!(feature = "loud") {
        shout!("hello from the macro")
    } else {
        sample_built::GREETING
    };
    format!("{greeting}: {total}")
}

#[cfg(test)]
mod tests {
    #[test]
    fn report_has_the_total() {
        assert!(super::report().ends_with(": 100"));
    }
}
