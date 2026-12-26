package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// planF plans a workspace the way the runner-less stored answer does (cli.go), and fails the test on a planning error.
func planF(t *testing.T, repo, sha string, cfg *Config, ws *Workspace) []planStep {
	t.Helper()
	steps, err := workspacePlan(repo, sha, cfg, ws, "package", false)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}

// stepF returns the planned step with this name, such as build:1.
func stepF(t *testing.T, steps []planStep, name string) planStep {
	t.Helper()
	for _, s := range steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no planned step %s in %+v", name, steps)
	return planStep{}
}

// setupF makes a repository with one commit and a config holding ws, in a Gate home of its own.
func setupF(t *testing.T, ws Workspace) (*Config, string, string) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	return &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{ws}}, r.dir, sha
}

// storeF records a pass for step as a run does: its outputs are in the target, copied to the store, and the key is cached as passed.
func storeF(t *testing.T, repo string, sha string, ws *Workspace, step planStep, files map[string]string) {
	t.Helper()
	rkey, err := repoKey(repo)
	if err != nil {
		t.Fatal(err)
	}
	target := outputsDir(rkey, ws.ID)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(target, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if problem := copyOutputs(target, step); problem != "" {
		t.Fatal(problem)
	}
	cachePut(step.Key, step.Class, "p152", sha, "job", 1, step.Cmd, step.Inputs, step.Extra)
}

// P152: a build step whose stored output is deleted is not answered as stored (pipeline.go, the outputsStored clause).
func TestP152DeletedBuildOutputIsRun(t *testing.T) {
	cfg, repo, sha := setupF(t, Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "true", Outputs: []string{"out.txt"}}}})
	app := cfg.workspace("app")
	step := stepF(t, planF(t, repo, sha, cfg, app), "build:1")
	storeF(t, repo, sha, app, step, map[string]string{"out.txt": "built"})
	if got := stepF(t, planF(t, repo, sha, cfg, app), "build:1"); !got.Hit || got.Run {
		t.Fatalf("setup: a stored pass with its output intact is not reused: %+v", got)
	}
	if err := os.Remove(p("artifacts", step.Key, "out.txt")); err != nil {
		t.Fatal(err)
	}
	if got := stepF(t, planF(t, repo, sha, cfg, app), "build:1"); got.Hit || !got.Run {
		t.Errorf("a stored pass whose output was deleted is answered as stored: %+v", got)
	}
}

// P152: a test step whose stored output is altered in place is not answered as stored (Savant B1, 13 December: a test's altered output).
func TestP152AlteredTestOutputIsRun(t *testing.T) {
	cfg, repo, sha := setupF(t, Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Tests: []Step{{Cmd: "true", Outputs: []string{"report.txt"}}}})
	app := cfg.workspace("app")
	step := stepF(t, planF(t, repo, sha, cfg, app), "test:1")
	storeF(t, repo, sha, app, step, map[string]string{"report.txt": "passed"})
	if got := stepF(t, planF(t, repo, sha, cfg, app), "test:1"); !got.Hit {
		t.Fatalf("setup: a stored test pass with its output intact is not reused: %+v", got)
	}
	if err := os.WriteFile(p("artifacts", step.Key, "report.txt"), []byte("failed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := stepF(t, planF(t, repo, sha, cfg, app), "test:1"); got.Hit || !got.Run {
		t.Errorf("a test whose stored output was altered is answered as stored: %+v", got)
	}
}

// P152 control: with nothing changed, a build step and a test step with their outputs intact are both answered as stored.
func TestP152IntactOutputsStayAStoredPass(t *testing.T) {
	cfg, repo, sha := setupF(t, Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60,
		Build: []Step{{Cmd: "true", Outputs: []string{"out.txt"}}}, Tests: []Step{{Cmd: "true", Outputs: []string{"report.txt"}}}})
	app := cfg.workspace("app")
	build := stepF(t, planF(t, repo, sha, cfg, app), "build:1")
	test := stepF(t, planF(t, repo, sha, cfg, app), "test:1")
	storeF(t, repo, sha, app, build, map[string]string{"out.txt": "built"})
	storeF(t, repo, sha, app, test, map[string]string{"report.txt": "passed"})
	steps := planF(t, repo, sha, cfg, app)
	for _, name := range []string{"build:1", "test:1"} {
		if got := stepF(t, steps, name); !got.Hit || got.Run {
			t.Errorf("%s with its outputs intact is not a stored pass: %+v", name, got)
		}
	}
}

// P152: an output added to a step's declaration after its pass was stored is not answered as stored: the cache key does not hold the outputs.
func TestP152OutputAddedToDeclarationIsRun(t *testing.T) {
	cfg, repo, sha := setupF(t, Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "true", Outputs: []string{"out.txt"}}}})
	app := cfg.workspace("app")
	step := stepF(t, planF(t, repo, sha, cfg, app), "build:1")
	storeF(t, repo, sha, app, step, map[string]string{"out.txt": "built"})
	if got := stepF(t, planF(t, repo, sha, cfg, app), "build:1"); !got.Hit {
		t.Fatalf("setup: a stored pass is not reused: %+v", got)
	}
	app.Build[0].Outputs = []string{"out.txt", "extra.txt"}
	if got := stepF(t, planF(t, repo, sha, cfg, app), "build:1"); got.Hit || !got.Run {
		t.Errorf("a step with an output nobody stored is answered as stored: %+v", got)
	}
}

// P152: when one of two steps loses its stored output, only that step runs again; the other keeps its stored pass.
func TestP152OnlyTheStepWhoseOutputIsGoneIsRun(t *testing.T) {
	cfg, repo, sha := setupF(t, Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60,
		Build: []Step{{Cmd: "true", Outputs: []string{"a.txt"}}, {Cmd: "echo two", Outputs: []string{"b.txt"}}}})
	app := cfg.workspace("app")
	steps := planF(t, repo, sha, cfg, app)
	first, second := stepF(t, steps, "build:1"), stepF(t, steps, "build:2")
	storeF(t, repo, sha, app, first, map[string]string{"a.txt": "one"})
	storeF(t, repo, sha, app, second, map[string]string{"b.txt": "two"})
	if err := os.Remove(p("artifacts", second.Key, "b.txt")); err != nil {
		t.Fatal(err)
	}
	steps = planF(t, repo, sha, cfg, app)
	if got := stepF(t, steps, "build:1"); !got.Hit || got.Run {
		t.Errorf("the step whose outputs are intact is not a stored pass: %+v", got)
	}
	if got := stepF(t, steps, "build:2"); got.Hit || !got.Run {
		t.Errorf("the step whose stored output is gone is answered as stored: %+v", got)
	}
}

// P173: the test of the lane's limit waits for the limit by polling, not for a fixed 350 ms (units_test.go, TestACompileOfTestsWaitsNoLongerThanItsLimit).
func TestP173LimitTestWaitsByPolling(t *testing.T) {
	src, err := os.ReadFile("units_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "time.Sleep(350 * time.Millisecond)") {
		t.Error("the limit test sleeps a fixed 350 ms instead of waiting for its limit to pass")
	}
}
