//! The shipped parity CLI must expose every reset acceptance scenario exactly once.
//! This integration target also makes the gate's test compile link the runnable parity binary.

use std::collections::HashSet;
use std::process::Command;

#[test]
fn the_parity_cli_lists_reset_acceptance_without_starting_a_broker() {
    let output = Command::new(env!("CARGO_BIN_EXE_rustright-parity")).arg("list").env_clear().output().expect("parity CLI starts");
    assert!(output.status.success(), "exit {:?}, stderr {}", output.status.code(), String::from_utf8_lossy(&output.stderr));
    assert!(output.stderr.is_empty(), "list emitted diagnostics: {}", String::from_utf8_lossy(&output.stderr));
    let text = String::from_utf8(output.stdout).expect("scenario ids are UTF-8");
    let ids: Vec<_> = text.lines().collect();
    let unique: HashSet<_> = ids.iter().copied().collect();
    assert_eq!(ids.len(), unique.len(), "a repeated scenario id makes explicit selection ambiguous");
    for id in ["RESET-A", "RESET-W", "RESET-C", "RESET-O"] {
        assert!(unique.contains(id), "reset acceptance cannot select missing scenario {id}");
    }
}
