package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// P183 guards what works: a second preflight of one commit with an unchanged tree finds the first one's pass stored, and answers it.
func TestP183(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true,
		Workspaces: []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60}},
		Checks:     []Check{{ID: "c", Workspace: "app", Cmd: "true", Reads: []string{"."}}}}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	stage := func() *stageRun {
		return &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey, cfg: cfg, named: []string{"app"}, asked: []string{"app"}}
	}
	if err := stage().runPreflight(); err != nil {
		t.Fatal(err)
	}
	if !stage().preflightPassed() {
		t.Error("the stored preflight pass of this commit and unchanged tree was not taken by the next preflight")
	}
}

// P183 (the part still open): when a stored preflight pass is not taken, stderr says which condition failed.
// The second start names a workspace the stored pass does not cover, so the pass is not taken.
func TestStoredPreflightSaysWhyNotTaken(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("app/a.txt", "x\n")
	r.write("lib/b.txt", "y\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true,
		Workspaces: []Workspace{{ID: "app", Dir: "app", Kind: "node", TimeoutS: 60}, {ID: "lib", Dir: "lib", Kind: "node", TimeoutS: 60}},
		Checks: []Check{
			{ID: "app-check", Workspace: "app", Cmd: "true", Reads: []string{"app"}},
			{ID: "lib-check", Workspace: "lib", Cmd: "true", Reads: []string{"lib"}}}}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	stage := func(named ...string) *stageRun {
		return &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey, cfg: cfg, named: named, asked: named}
	}
	if ok, err := stage("app").preflightInTurn(true); err != nil || !ok {
		t.Fatalf("the first start: %v %v", ok, err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = write
	_, err = stage("app", "lib").preflightInTurn(false)
	os.Stderr = saved
	_ = write.Close()
	said, _ := io.ReadAll(read)
	_ = read.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(said), "not taken") || !strings.Contains(string(said), "does not name") {
		t.Errorf("the stored pass was not taken, and stderr does not say which condition failed: %q", said)
	}
}
