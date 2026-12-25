package main

import (
	"os"
	"strings"
	"testing"
)

// TestP210 proves a crate whose plan fails is left out of the joint lint with a word: the build's output names the crate and says it is
// linted by its own command, where before the crate was skipped without a word.
func TestP210(t *testing.T) {
	cfg, err := parseConfig(`{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "core", "dir": "app", `+
		`"b": ["cargo clippy -p core_types --all-targets --no-deps --locked --release -- -D warnings"], `+
		`"setup": [{"cmd": "x", "reads": ["Cargo.lock"]}]}]}`, "plan.json")
	if err != nil {
		t.Fatal(err)
	}
	// a folder that is no git repository: the crate's plan cannot read the commit, so its plan fails
	r := &stageRun{repo: t.TempDir(), sha: "0123456789abcdef0123456789abcdef01234567", cfg: cfg}
	out, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = out
	r.lintTogether("build", []*Workspace{&cfg.Workspaces[0]}, []M{{}})
	os.Stderr = stderr
	_ = out.Close() // Windows removes no open file
	text, _ := os.ReadFile(out.Name())
	if !strings.Contains(string(text), "core_types") {
		t.Fatalf("a crate whose plan failed was left out of the joint lint without a word: stderr %q", string(text))
	}
}
