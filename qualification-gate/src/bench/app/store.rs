
pub fn find(pattern: &str, upto: u64) -> Vec<Core0> {
    let wanted = regex::Regex::new(pattern).expect("a valid pattern");
    (0..upto).map(Core0::make).filter(|c| wanted.is_match(&c.name)).collect()
}

#[cfg(test)]
mod tests {
    #[test]
    fn finds_by_pattern() {
        assert_eq!(super::find("-1[0-9]$", 30).len(), 10);
    }
}
