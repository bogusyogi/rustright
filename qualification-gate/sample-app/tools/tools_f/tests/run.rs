#[test]
fn the_crate_works_from_outside() {
    assert!(tools_d::weight() > 0);
    assert!(!tools_d::name().is_empty());
}
