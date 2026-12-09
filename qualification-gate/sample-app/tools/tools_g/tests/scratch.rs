#[test]
fn writes_its_scratch_file_where_cargo_says() {
    let dir = std::path::Path::new(env!("CARGO_TARGET_TMPDIR"));
    std::fs::write(dir.join("tools_g-scratch.txt"), "scratch").expect("write");
    assert_eq!(tools_g::weight(), 1);
}
