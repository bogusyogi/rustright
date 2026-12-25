package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// P006: a workspace whose key equals a stored pass, but whose result is missing from the target, is named as a miss with the part that differs.
func TestP006(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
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

// P009 guard: the plan of the checks is the same whether it is kept in the request or made again by a new one, before and
// after a check stores its pass.
func TestP009PlanIsTheSameWhenKept(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	fresh := func() *Config {
		return &Config{repo: r.dir, sha: sha, probeOnly: true,
			Workspaces: []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60}},
			Checks:     []Check{{ID: "c", Workspace: "app", Cmd: "true", Reads: []string{"."}}}}
	}
	summary := func(plan []*planItem) string {
		out := ""
		for _, item := range plan {
			out += fmt.Sprint(item.check.ID, " ", item.key, " ", item.hit, " ", item.inputs, "\n")
		}
		return out
	}
	kept := fresh()
	before, err := planChecks(r.dir, sha, kept, []string{"app"}, false)
	if err != nil {
		t.Fatal(err)
	}
	again, err := planChecks(r.dir, sha, kept, []string{"app"}, false)
	if err != nil || summary(again) != summary(before) {
		t.Errorf("the plan kept in the request differs from the plan made first: %q and %q", summary(before), summary(again))
	}
	if other, err := planChecks(r.dir, sha, fresh(), []string{"app"}, false); err != nil || summary(other) != summary(before) {
		t.Errorf("a new request makes another plan: %q and %q", summary(before), summary(other))
	}
	if _, err := classARun(r.dir, sha, kept, []string{"app"}, false, "k", t.TempDir(), now()+120); err != nil {
		t.Fatal(err)
	}
	after, err := planChecks(r.dir, sha, kept, []string{"app"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(after[0].hit); got != "true" {
		t.Errorf("after the check stored its pass, the kept plan still says %s", got)
	}
	if other, err := planChecks(r.dir, sha, fresh(), []string{"app"}, false); err != nil || summary(other) != summary(after) {
		t.Errorf("after a run, the kept plan and a new request answer differently: %q and %q", summary(after), summary(other))
	}
}
