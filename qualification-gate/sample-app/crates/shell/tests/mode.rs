#[test]
fn the_tests_see_the_core_built_with_its_test_feature() {
    assert_eq!(shell::core_mode(), "test");
}
