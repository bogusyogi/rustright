package main

import (
	"path/filepath"
	"slices"
	"testing"
)

// A command that can write shared files or perform package staging must
// never be mistaken for Gate's native library recipe.
func TestIndependentLibraryConstraints(t *testing.T) {
	r := &stageRun{rkey: "isolated", cfg: &Config{Parallel: true}}
	native := func() *Workspace {
		return &Workspace{ID: "first-crate", Dir: ".", Build: []Step{{Cmd: "cargo build -p first-crate --locked --release"}}}
	}
	shared := func(w *Workspace) bool {
		return slices.ContainsFunc(r.buildLockPaths([]*Workspace{w}), func(s string) bool { return filepath.Base(s) == "stage.lock" })
	}
	if shared(native()) {
		t.Fatal("native library unnecessarily serialized")
	}
	for name, mutate := range map[string]func(*Workspace){
		"build another package": func(w *Workspace) { w.ID = "other" },
		"checkout subdirectory": func(w *Workspace) { w.Dir = "sub" },
		"shared outputs":        func(w *Workspace) { w.Build[0].Outputs = []string{"shared"} },
		"custom build":          func(w *Workspace) { w.Build[0].Cmd += " --features preview" },
		"multiple builds":       func(w *Workspace) { w.Build = append(w.Build, w.Build[0]) },
		"custom test":           func(w *Workspace) { w.Tests = []Step{{Cmd: "cargo test --all"}} },
		"package":               func(w *Workspace) { w.Package = []Step{{Cmd: "package"}} },
		"setup":                 func(w *Workspace) { w.Setup = []Step{{Cmd: "setup"}} },
		"one pass":              func(w *Workspace) { w.OnePass = true },
		"lint changes":          func(w *Workspace) { w.B = []Step{{Cmd: "cargo clippy"}} },
	} {
		w := native()
		mutate(w)
		if !shared(w) {
			t.Errorf("%s did not retain the shared lock", name)
		}
	}
}

// At revision boundaries the same workspace can change from native to
// custom. Keep its own lock across that change, regardless of scope order.
func TestIndependentCratesAcrossRevisions(t *testing.T) {
	r := &stageRun{rkey: "two-revisions", cfg: &Config{Parallel: true}}
	a := &Workspace{ID: "member", Dir: ".", Build: []Step{{Cmd: "cargo build -p member --locked --release"}}}
	b := &Workspace{ID: "shared-client", Kind: "node", Dir: "ui"}
	before := r.buildLockPaths([]*Workspace{a})
	if len(before) != 1 {
		t.Fatal(before)
	}
	a.Setup = []Step{{Cmd: "custom"}}
	both := r.buildLockPaths([]*Workspace{b, a})
	if !slices.Contains(both, before[0]) || !slices.Equal(both, r.buildLockPaths([]*Workspace{a, b})) || len(both) != 3 || filepath.Base(both[0]) != "stage.lock" {
		t.Fatal(before, both)
	}
	r.cfg.Parallel = false
	a.Setup = nil
	if !slices.Contains(r.buildLockPaths([]*Workspace{a}), before[0]) {
		t.Fatal("changing opt-in dropped the workspace lock")
	}
}
