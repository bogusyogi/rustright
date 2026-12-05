//! Plain functions with unit tests. Every other crate in the sample depends on this one.

/// Adds two numbers.
pub fn add(left: u64, right: u64) -> u64 {
    left + right
}

/// Returns the n-th Fibonacci number, counting from zero.
pub fn fibonacci(n: u32) -> u64 {
    let (mut previous, mut current) = (0u64, 1u64);
    for _ in 0..n {
        (previous, current) = (current, previous + current);
    }
    previous
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn adds() {
        assert_eq!(add(2, 3), 5);
    }

    #[test]
    fn fibonacci_of_ten_is_fifty_five() {
        assert_eq!(fibonacci(10), 55);
    }
}
