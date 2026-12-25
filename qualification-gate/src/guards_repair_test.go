package main

import "testing"

// P155 (guard, 26 December 2026): a one_pass step's key differs from the same step's key without one_pass, so a stored pass of one
// is never used for the other. Break that turns it red: pipeline.go:158-160, keyedCmd's `either(onePass, "\x00one-pass", "")`
// becomes `""`, so the key ignores the flag.
func TestP155OnePassChangesTheStepKey(t *testing.T) {
	const cmd = "cargo build --release --locked --offline"
	if keyedCmd(cmd, false) == keyedCmd(cmd, true) {
		t.Errorf("a one_pass step has the key of the same step without one_pass: %q", keyedCmd(cmd, true))
	}
}
