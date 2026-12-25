package main

import "testing"

// P183 guards what works: a second preflight of one commit with an unchanged tree finds the first one's pass stored, and answers it.
func TestP183(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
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
