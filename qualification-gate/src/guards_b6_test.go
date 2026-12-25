package main

import (
	"os"
	"strings"
	"testing"
)

// TestP169 is a guard: an explicit executable output gets the platform suffix, and a data file keeps its name.
func TestP169(t *testing.T) {
	if got := executableOutput("release/host{exe}"); got != "release/host"+exeSuffix {
		t.Errorf("executableOutput(host{exe}) = %q", got)
	}
	if got := executableOutput("release/data"); got != "release/data" {
		t.Errorf("executableOutput(data) = %q", got)
	}
}

// TestP135 is a guard: the repository's root .gitignore ignores the tool folders, so no tool writes them into a commit.
func TestP135(t *testing.T) {
	text, err := os.ReadFile("../../.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, line := range strings.Split(string(text), "\n") {
		lines[strings.TrimSpace(line)] = true
	}
	for _, folder := range []string{"/.legion/", "/node_modules/", "/target/", "dist/"} {
		if !lines[folder] {
			t.Errorf("the root .gitignore does not ignore %s", folder)
		}
	}
}

// TestP160 is a guard: a standard finding is one exact line, and nothing else is named for the same fault.
func TestP160(t *testing.T) {
	r := stdApp(t)
	r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\nsetup = [\"cargo clean\"]\n"+
		"b = [\"cargo clippy --workspace --locked --release\", \"cargo test --workspace --locked --release --no-run\"]\n"+
		"build = [\"cargo build --workspace --locked --release\"]\ntests = [\"cargo test --workspace --locked --release\"]\n")
	got, lines := stdBroken(t, r)
	want := `P6 workspace app: "cargo clean" deletes what the machine has built (cargo clean)`
	if got != "[P6]" || len(lines) != 1 || lines[0] != want {
		t.Fatalf("the standard named %s with lines %q, wanted exactly %q", got, lines, want)
	}
}
