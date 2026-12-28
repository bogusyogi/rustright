package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestIndependentPackageBarriers(t *testing.T) {
	r := &stageRun{cfg: &Config{Parallel: true}}
	goWS := func(name string) *Workspace {
		return &Workspace{ID: name, Dir: name, Kind: "go", Build: []Step{{Cmd: "go build ./..."}}}
	}
	a, b, c := goWS("a"), goWS("b"), goWS("c")
	if width := r.packageWidth([]*Workspace{a, b, c}, 2); width != 2 {
		t.Fatalf("two available workers produced width %d", width)
	}
	for name, w := range map[string]*Workspace{
		"child":         goWS("A/inside"),
		"shared":        {ID: "also-a", Kind: "go", Dir: "a"},
		"input":         {ID: "other", Kind: "go", Dir: "other", Inputs: []WorkspaceInput{{Workspace: "a"}}},
		"reads":         {ID: "other", Kind: "go", Dir: "other", Reads: []string{"a/dist"}},
		"reads in step": {ID: "other", Kind: "go", Dir: "other", Tests: []Step{{Cmd: "go test ./...", Reads: []string{"a"}}}},
		"shared setup":  {ID: "other", Kind: "node", Dir: "other", Setup: []Step{{Cmd: "pnpm --filter other^... run build"}}},
		"needs cargo":   {ID: "other", Kind: "node", Dir: "other", Build: []Step{{Cmd: "cargo build --locked"}}},
		"app":           {ID: "desktop", Kind: "cargo", Dir: "desktop"},
	} {
		if width := r.packageWidth([]*Workspace{a, w, c}, 4); width != 1 {
			t.Errorf("%s was not a barrier, width %d", name, width)
		}
	}
}

func TestIndependentPackagesRespectVersionRanges(t *testing.T) {
	r := newRepo(t)
	r.write("a/package.json", `{"name":"@example/producer","version":"1.0.0"}`)
	r.write("b/package.json", `{"name":"@example/consumer","dependencies":{"@example/producer":"^1.0.0"}}`)
	r.write("c/package.json", `{"name":"@example/other","devDependencies":{"vitest":"4.0.0"}}`)
	parts := []Workspace{}
	for _, id := range []string{"a", "b", "c"} {
		parts = append(parts, Workspace{ID: id, Dir: id, Kind: "node", Build: []Step{{Cmd: "pnpm run build"}}})
	}
	run := &stageRun{repo: r.dir, sha: r.commit(), cfg: &Config{Workspaces: parts, Parallel: true}}
	if run.packageWidth([]*Workspace{&parts[0], &parts[1]}, 4) != 1 {
		t.Error("a consumer raced its semver-linked producer")
	}
	if run.packageWidth([]*Workspace{&parts[0], &parts[2]}, 4) != 2 {
		t.Error("an external dependency serialized unrelated work")
	}
}

func TestIndependentCargoPackagesDoNotOwnTheRepositoryWhileTesting(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	a := &Workspace{ID: "left", Kind: "cargo", Dir: ".", Build: []Step{{Cmd: "cargo build -p left --locked --release"}}}
	b := &Workspace{ID: "right", Kind: "cargo", Dir: ".", Build: []Step{{Cmd: "cargo build -p right --locked --release"}}}
	node := &Workspace{ID: "web", Kind: "node", Dir: "packages/web"}
	r := &stageRun{rkey: "r", cfg: &Config{Parallel: true}}
	paths := func(w ...*Workspace) []string {
		return r.buildLockPaths(w)
	}
	disjoint := func(x, y []string) bool {
		return !slices.ContainsFunc(x, func(s string) bool { return slices.Contains(y, s) })
	}
	if !disjoint(paths(a), paths(b)) || !disjoint(paths(a), paths(node)) {
		t.Fatal("independent packages would block each other even after the compile lane was released")
	}
	if disjoint(paths(a), paths(a, b)) || !slices.IsSorted(paths(b, a)) || !slices.Equal(paths(a, b), paths(b, a)) {
		t.Fatal("mixed requests need deterministic exclusion of each shared workspace")
	}
	r.cfg.Parallel = false
	if disjoint(paths(a), paths(b)) || disjoint(paths(a), paths(node)) || filepath.Base(paths(a)[0]) != "stage.lock" {
		t.Fatal("ordinary app builds lost their original stage lock")
	}
}

func TestIndependentNodeRunnerInBuild(t *testing.T) {
	r := newRepo(t)
	r.write("pkg/package.json", `{"name":"@example/pkg","scripts":{"test":"node --test *.test.cjs","build":"tsc"}}`)
	w := Workspace{ID: "pkg", Dir: "pkg", Kind: "node", Tests: []Step{{Cmd: "pnpm run test"}}}
	run := &stageRun{repo: r.dir, sha: r.commit(), cfg: &Config{Workspaces: []Workspace{w}, Parallel: true}}
	if !run.exclusiveNodeTests(&w) {
		t.Fatal("uncapped package test did not get the whole test turn")
	}
	for _, cmd := range []string{"pnpm run test", "npm test", "pnpm test", "pnpm run test -- --reporter=tap"} {
		w.Build = []Step{{Cmd: cmd}}
		if run.separatePackage(&w) {
			t.Errorf("uncapped runner in a build was allowed to overlap: %s", cmd)
		}
	}
	w.Build = []Step{{Cmd: "pnpm run build"}}
	if !run.separatePackage(&w) {
		t.Fatal("the independent compilation was serialized")
	}
}

// The receipt belongs to the environment that ran the step. A later
// observation can only establish whether another request may reuse it.
func TestSelectedReceiptBindsExecutedContext(t *testing.T) {
	const key = "GATE_SELECTED_CONTEXT_FIXTURE"
	ws := &Workspace{Kind: "node", ID: "client", Dir: "client"}
	cfg := &Config{Workspaces: []Workspace{*ws}, Env: []string{key}}
	t.Setenv(key, "at-execution")
	issued := digestOf(cfg.workspaceContext(ws))
	t.Setenv(key, "at-persistence")
	r := &stageRun{cfg: cfg}
	latest := r.receiptContext(ws)
	if latest == issued || latest == "" {
		t.Fatal("the environment change did not affect the context")
	}
	for _, tc := range []struct {
		state string
		proof string
		want  string
	}{
		{"pass", issued, issued}, {"fail", issued, issued}, {"pass", "", latest},
	} {
		result := M{"status": tc.state}
		if tc.proof != "" {
			result["toolchain"] = tc.proof
		}
		b := r.buildDoc([]*Workspace{ws}, map[string]M{ws.ID: result})
		a := b["workspaces"].(M)[ws.ID].(M)
		if got := str(a, "context_digest"); got != tc.want {
			t.Errorf("%s receipt context = %q, want %q", tc.state, got, tc.want)
		}
		if a["status"] != tc.state {
			t.Errorf("context changed the verdict: %v", a)
		}
	}
	if r.receiptContext(ws) != latest {
		t.Fatal("a prior execution changed donor eligibility")
	}
}
