#[test]
fn the_crate_works_from_outside() {
    assert!(l1_a::weight() > 0);
    assert!(!l1_a::name().is_empty());
}
