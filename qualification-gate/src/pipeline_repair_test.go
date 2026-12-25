package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// P006: a workspace whose key equals a stored pass, but whose result is missing from the target, is named as a miss with the part that differs.
func TestP006(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	ws := Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "echo built"}}}
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{ws}}
	ws2 := cfg.workspace("app")
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	target := outputsDir(rkey, ws2.ID)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	steps, err := workspacePlan(r.dir, sha, cfg, ws2, "package", true)
	if err != nil {
		t.Fatal(err)
	}
	if report := runSteps(M{"id": "p006", "repo": r.dir, "repo_key": rkey, "commit": sha, "workspace": "app", "deadline": now() + 60},
		steps, false, r.dir, stepEnv(nil), t.TempDir(), ws2, sha, target); len(report) == 0 || report[0]["status"] != "pass" {
		t.Fatalf("the first build did not pass: %v", report)
	}
	// what the planner says on stderr while it plans, with the planner's own inputs
	planned := func() string {
		t.Helper()
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		saved := os.Stderr
		os.Stderr = write
		_, planErr := workspacePlan(r.dir, sha, cfg, ws2, "package", true)
		os.Stderr = saved
		_ = write.Close()
		out, _ := io.ReadAll(read)
		_ = read.Close()
		if planErr != nil {
			t.Fatal(planErr)
		}
		return string(out)
	}
	if out := planned(); strings.Contains(out, "miss:") {
		t.Fatalf("a stored pass with its result in the target was named as a miss: %q", out)
	}
	if err := os.Remove(lastBuiltFile(rkey, ws2.ID)); err != nil {
		t.Fatal(err)
	}
	out := planned()
	if !strings.Contains(out, "miss:") || !strings.Contains(out, "build:1") || !strings.Contains(out, "result") {
		t.Errorf("a stored pass whose result is missing from the target is not named as a miss with the part that differs; stderr was %q", out)
	}
}

// P005: a workspace whose tags cannot be read is refused by the plan, not planned without them. The commit is missing, so the
// file list of the workspace cannot be read, while its build step reads tags.
func TestP005(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true,
		Workspaces: []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "git describe --tags"}}}}}
	const missing = "0123456789abcdef0123456789abcdef01234567"
	if _, err := workspacePlan(r.dir, missing, cfg, cfg.workspace("app"), "package", true); err == nil {
		t.Error("a plan was made for a workspace whose files and tags could not be read")
	}
}
