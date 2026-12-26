package main

import (
	"os"
	"strings"
	"testing"
)

// TestA20C2Verbs proves C2 reads a Cargo command the way the step rules read one: a global flag, a +toolchain or a --config
// value before the verb does not hide a compile from C2 (attack20 1). A command in backticks is still read.
func TestA20C2Verbs(t *testing.T) {
	for _, row := range []struct{ when, cmd, want string }{
		{"a flag before the verb", "cargo --quiet build", "[C2]"},
		{"a toolchain before the verb", "cargo +stable test --workspace", "[C2]"},
		{"a --config value before the verb", "cargo --config x build", "[C2]"},
		{"a command in backticks", "echo `cargo build`", "[C2]"},
		{"a version read that compiles nothing", "cargo --version", "[]"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.add(".gate.toml", "\n[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
			r.write(".github/workflows/ci.yml", "name: CI\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n"+
				"      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  a:\n    runs-on: x\n")
			r.write(".github/workflows/lint.yml", "on:\n  push:\njobs:\n  a:\n    steps:\n      - run: "+row.cmd+"\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestA20InstallsBOM proves an npm package.json that starts with a byte order mark is read for its install scripts, as
// discover reads it (attack20 2): a postinstall behind a BOM is H3, not a file that passes.
func TestA20InstallsBOM(t *testing.T) {
	if !stdInstalls("\ufeff{\"scripts\":{\"postinstall\":\"node setup.js\"}}") {
		t.Fatal("a package.json with a byte order mark and a postinstall script: stdInstalls reads no install script")
	}
}

// TestA20PublishRedirect proves a redirection and a backtick end a word, so a publish written against them is refused
// (attack20 3): npm publish>log.txt and a publish in backticks publish.
func TestA20PublishRedirect(t *testing.T) {
	for _, cmd := range []string{"npm publish>log.txt", "echo `npm publish`", "cargo publish<in"} {
		if publishes(cmd) == "" {
			t.Errorf("%q publishes, and publishes reports nothing for it", cmd)
		}
	}
}

// TestA20CargoMessages proves the refusals for a Cargo variable and for a job count name the real reason, 80% of the
// cores that the gate gives Cargo, and the way out (attack20 4); the old text said what is compiled is the release
// profile, which these do not change.
func TestA20CargoMessages(t *testing.T) {
	for _, row := range []struct{ when, cmd string }{
		{"a job count of its own", "cargo build --release -j 8"},
		{"a Cargo variable of its own", "CARGO_BUILD_JOBS=8 cargo build --release"},
	} {
		msg := cargoProblem(row.cmd, "build")
		if msg == "" {
			t.Errorf("%s: %q is not refused", row.when, row.cmd)
			continue
		}
		if !strings.Contains(msg, "80%") {
			t.Errorf("%s: the refusal %q does not name the gate's share of the cores (80%%)", row.when, msg)
		}
		if strings.Contains(msg, "nothing else") {
			t.Errorf("%s: the refusal %q gives the wrong reason: what is compiled is not changed", row.when, msg)
		}
	}
}

// TestA20WorkflowHead proves the consolidated workflow's head comment names the file the gate reads now, .gate.toml, and
// not the retired gate.json (attack20 5).
func TestA20WorkflowHead(t *testing.T) {
	raw, err := os.ReadFile("../../../.github/workflows/consolidated-gate-qualification.yml")
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Join(strings.SplitN(string(raw), "\n", 6)[:5], "\n")
	if strings.Contains(head, "gate.json") || !strings.Contains(head, ".gate.toml") {
		t.Errorf("the head comment names the retired file:\n%s", head)
	}
}
