package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkSelectedBuildScriptBlob(t *testing.T, missing bool) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("build.rs", "// unique fixture "+r.dir+" calls git describe")
	sha := r.commit()
	r.git("tag", "fixture-local-tag", sha)
	if missing {
		// Remove one loose object only from the synthetic repository, without
		// reading/warming the blob. The committed inventory stays available.
		blob := r.git("rev-parse", sha+":build.rs")
		if err := os.Remove(filepath.Join(r.dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
			t.Fatal(err)
		}
	}
	ws := Workspace{ID: "fixture", Kind: "node", Dir: ".", Reads: []string{"."}, Build: []Step{{Cmd: "echo build"}}}
	cfg := &Config{Workspaces: []Workspace{ws}}
	steps, err := workspacePlan(r.dir, sha, cfg, &ws, "build", false)
	if missing {
		if err == nil || len(steps) != 0 || !strings.Contains(err.Error(), "for build.rs") {
			t.Fatalf("unreadable selected build script yielded an admitted plan: %v (%v)", steps, err)
		}
		return
	}
	if err != nil || len(steps) != 1 || steps[0].Extra.Tags == "" {
		t.Fatalf("intact selected script must provide tag evidence: %v (%v)", steps, err)
	}
}

func TestReadableSelectedBuildScriptContributesTagEvidence(t *testing.T) {
	checkSelectedBuildScriptBlob(t, false)
}
