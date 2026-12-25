package main

import (
	"strings"
	"testing"
)

// TestP127 proves a Go step that clears the machine's Go caches, sets Go's environment or runs a -toolexec program is P6 in the
// standard, while go test beside the release build is not.
func TestP127(t *testing.T) {
	for _, row := range []struct{ when, step, want string }{
		{"go clean that clears the machine's caches", "go clean -cache", "[P6]"},
		{"go env -w that sets Go's environment", "go env -w GOFLAGS=-mod=mod", "[P6]"},
		{"a -toolexec program", "go test -toolexec ./hook ./...", "[P6]"},
		{"go test beside the release build", "go test ./...", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\nb = ['cargo clippy --workspace --locked --release', 'cargo test --workspace --locked --release --no-run']\n"+
				"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release', '"+row.step+"']\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP122Line proves a line end ends a Cargo command: a debug cargo test on one line is refused even when a release build follows on
// the next, with LF or CRLF, while a backslash-newline still continues the command and a release build alone passes.
func TestP122Line(t *testing.T) {
	for _, row := range []struct{ when, cmd, want string }{
		{"a debug test then a release build on the next line", "cargo test --workspace --locked\ncargo build --release --workspace --locked", "compiles outside the release profile"},
		{"a debug test then a release build on the next CRLF line", "cargo test --workspace --locked\r\ncargo build --release --workspace --locked", "compiles outside the release profile"},
		{"a backslash-newline continues a release clippy", "cargo clippy --workspace \\\n--locked --release", ""},
		{"a release clippy alone", "cargo clippy --workspace --locked --release", ""},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			got := cargoProblem(row.cmd, "build")
			if row.want == "" && got != "" {
				t.Fatalf("%s: cargoProblem = %q, want no problem", row.when, got)
			}
			if row.want != "" && !strings.HasPrefix(got, row.want) {
				t.Fatalf("%s: cargoProblem = %q, want %q", row.when, got, row.want)
			}
		})
	}
}
