package main

import "testing"

// TestSix2CompilerFlagsAfterDashDashC proves the compiler's flags after `--` are refused for rustc, rustdoc and clippy (its lint flags
// stay), and the words after `--` of test and run are the program's, never read.
func TestSix2CompilerFlagsAfterDashDashC(t *testing.T) {
	for _, cmd := range []string{
		"cargo rustc --release --locked -- -C target-cpu=native",
		"cargo rustc --release --locked -- -Z unstable-options",
		"cargo rustc --release --locked -- --cfg feature_x",
		"cargo rustc --release --locked -- -L native=vendor",
		"cargo rustc --release --locked -- -l static=foo",
		"cargo rustdoc --release --locked -- -Z unstable-options",
		"cargo clippy --release --locked --all-targets -- -C target-cpu=native",
	} {
		if why := cargoProblem(cmd, "build"); why == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
	for _, cmd := range []string{
		"cargo clippy --release --locked --all-targets -- -D warnings -W clippy::pedantic -A dead_code -F clippy::unwrap_used",
		"cargo test --release --locked -- -C target-cpu x --cfg y",
		"cargo run --release --locked -- --cfg y -l z",
	} {
		if why := cargoProblem(cmd, "build"); why != "" {
			t.Errorf("%q is refused: %s", cmd, why)
		}
	}
}

// TestSix2CargoFolderFlagC proves `cargo -C DIR` (spaced or attached) and a --manifest-path that leaves the workspace's folder are
// refused, and a manifest inside it, and a plain build, are not.
func TestSix2CargoFolderFlagC(t *testing.T) {
	for _, cmd := range []string{
		"cargo -C dir build --release --locked",
		"cargo -Cdir build --release --locked",
		"cargo build --release --locked --manifest-path ../other/Cargo.toml",
		"cargo build --release --locked --manifest-path=../other/Cargo.toml",
		"cargo build --release --locked --manifest-path /tmp/other/Cargo.toml",
	} {
		if why := cargoProblem(cmd, "build"); why == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
	for _, cmd := range []string{
		"cargo build --release --locked --manifest-path qa-e2e/Cargo.toml",
		"cargo build --release --locked",
	} {
		if why := cargoProblem(cmd, "build"); why != "" {
			t.Errorf("%q is refused: %s", cmd, why)
		}
	}
}
