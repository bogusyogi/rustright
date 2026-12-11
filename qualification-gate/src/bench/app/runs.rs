#[test]
fn the_program_prints_a_number() {
    let out = std::process::Command::new(env!("CARGO_BIN_EXE_cli")).output().unwrap();
    assert!(out.status.success());
    let text = String::from_utf8(out.stdout).unwrap();
    assert!(text.trim().parse::<usize>().unwrap() > 0, "{text}");
}
