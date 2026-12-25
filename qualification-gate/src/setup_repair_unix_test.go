//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// P007 fixtures: two workspaces, one setup folder. The setup writes a file whose content changes on each run.
func setupFixture(t *testing.T) (cfg *Config, one, two *Workspace, dir, rkey, sha string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write(".gitignore", "node_modules/\n") // the setup's own folder is not an edit of the checkout
	r.write("a.txt", "x\n")
	sha = r.commit()
	setup := []Step{{Cmd: `mkdir -p node_modules && date +%s%N > node_modules/f`, Outputs: []string{"node_modules"}}}
	build := []Step{{Cmd: `echo b > "$GATE_TARGET_DIR/b"`}}
	cfg = &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{
		{ID: "one", Dir: ".", Kind: "node", TimeoutS: 60, Setup: setup, Build: build},
		{ID: "two", Dir: ".", Kind: "node", TimeoutS: 60, Setup: setup, Build: build}}}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, cfg.workspace("one"), cfg.workspace("two"), r.dir, rkey, sha
}

// setupOnce runs the folder's setup as a request does, and fails if it does not pass.
func setupOnce(t *testing.T, cfg *Config, ws *Workspace, dir, rkey, sha string) {
	t.Helper()
	if _, ok := setupRun(dir, sha, ws.Setup, dir, setupMarks(rkey, dir, ws.setupOwner()), stepEnv(nil), t.TempDir(),
		func() float64 { return 60 }, ws.setupOwner(), cfg.workspaceContext(ws)); !ok {
		t.Fatal("the setup did not pass")
	}
}

// answered plans the workspace as a runner does, builds it if it is not answered as passed, and reports the answer.
func answered(t *testing.T, cfg *Config, ws *Workspace, dir, rkey, sha string) bool {
	t.Helper()
	steps, err := workspacePlan(dir, sha, cfg, ws, "package", true)
	if err != nil {
		t.Fatal(err)
	}
	var planned planStep
	for _, s := range steps {
		if s.Class == "build" {
			planned = s
		}
	}
	if planned.Name == "" {
		t.Fatal("no build step is planned")
	}
	if planned.Hit {
		return true
	}
	target := outputsDir(rkey, ws.ID)
	_ = os.MkdirAll(target, 0o755)
	env := stepEnv(nil).with("GATE_TARGET_DIR", target)
	_ = runSteps(M{"id": ws.ID, "repo": dir, "repo_key": rkey, "commit": sha, "workspace": ws.ID, "deadline": now() + 60},
		steps, false, dir, env, t.TempDir(), ws, sha, target)
	return false
}

// A control that must hold before and after the fix: once a setup step has changed the folder, the second workspace is
// answered as it is when the request reads the folder anew, as today's code does.
func TestP007Counterpart(t *testing.T) {
	cfg, one, two, dir, rkey, sha := setupFixture(t)
	setupOnce(t, cfg, one, dir, rkey, sha)
	for _, ws := range []*Workspace{one, two} {
		answered(t, cfg, ws, dir, rkey, sha)
	}
	if !answered(t, cfg, one, dir, rkey, sha) || !answered(t, cfg, two, dir, rkey, sha) {
		t.Fatal("an unchanged setup folder and build were not answered")
	}
	if err := os.Remove(filepath.Join(setupMarks(rkey, dir, one.setupOwner()), "1.json")); err != nil {
		t.Fatal(err)
	}
	setupOnce(t, cfg, one, dir, rkey, sha) // the step runs again and writes a new file
	fresh := &Config{repo: dir, sha: sha, probeOnly: true, Workspaces: cfg.Workspaces}
	if got, want := answered(t, cfg, two, dir, rkey, sha), answered(t, fresh, fresh.workspace("two"), dir, rkey, sha); got != want {
		t.Errorf("after a setup step changed the folder, the second workspace was answered %v in this request and %v when read anew", got, want)
	}
}
