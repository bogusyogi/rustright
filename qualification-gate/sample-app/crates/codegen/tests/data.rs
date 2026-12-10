#[test]
fn the_data_folder_was_read_when_this_was_built() {
    let greeting =
        std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/data/greeting.txt"))
            .expect("greeting");
    assert_eq!(codegen::GREETING, greeting.trim());
}
