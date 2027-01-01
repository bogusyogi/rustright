package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func canonicalArtifactWorkspace() Workspace {
	return Workspace{ID: "cross-darwin-arm64", Dir: ".", Kind: "go", Toolchain: "go1.27.5", Build: []Step{{
		Cmd:     `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$GATE_TARGET_DIR/bin/darwin-arm64/" ./cmd/...`,
		Outputs: []string{"bin/darwin-arm64/tool"},
	}}}
}

func TestFrozenArtifactPlanRejectsOtherEffects(t *testing.T) {
	base := canonicalArtifactWorkspace()
	for label, alter := range map[string]func(*Workspace){
		"setup":   func(w *Workspace) { w.Setup = []Step{{Cmd: "go install ./cmd/..."}} },
		"package": func(w *Workspace) { w.Package = []Step{{Cmd: "publish"}} },
		"shell":   func(w *Workspace) { w.Build[0].Cmd += " && publish" },
		"tool wrapper": func(w *Workspace) {
			w.Build[0].Cmd = strings.ReplaceAll(w.Build[0].Cmd, "go build", "go build -toolexec=other")
		},
		"sign":             func(w *Workspace) { w.Build[0].Signs = true },
		"output escape":    func(w *Workspace) { w.Build[0].Outputs = []string{"../tool"} },
		"output collision": func(w *Workspace) { w.Build[0].Outputs = []string{"bin/darwin-arm64/tool", "bin/darwin-arm64/Tool"} },
		"wrong target":     func(w *Workspace) { w.ID = "cross-windows-amd64" },
		"unpinned":         func(w *Workspace) { w.Toolchain = "" },
		"arbitrary named":  func(w *Workspace) { w.ID = "release" },
	} {
		t.Run(label, func(t *testing.T) {
			ws := canonicalArtifactWorkspace()
			alter(&ws)
			if _, _, _, ok := artifactPlan(&ws); ok {
				t.Fatal("admitted unsupported artifact operation")
			}
		})
	}
	// Use an alternative cross target when these source tests run on Apple Silicon.
	if _, _, _, ok := artifactPlan(&base); !ok {
		base.ID = "cross-windows-amd64"
		base.Build[0].Cmd = strings.ReplaceAll(strings.ReplaceAll(base.Build[0].Cmd, "GOOS=darwin GOARCH=arm64", "GOOS=windows GOARCH=amd64"), "darwin-arm64", "windows-amd64")
		base.Build[0].Outputs = []string{"bin/windows-amd64/tool.exe"}
		if _, _, _, ok = artifactPlan(&base); !ok {
			t.Fatal("canonical cross artifact was refused")
		}
	}
}

func TestFrozenArtifactRejectsMissingExactPriorReceipt(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	r := &stageRun{sha: strings.Repeat("a", 40), tree: strings.Repeat("b", 40), rkey: "fixture"}
	target := canonicalArtifactWorkspace()
	proof := Workspace{ID: "root", Dir: ".", Kind: "go", Toolchain: target.Toolchain, Tests: []Step{{Cmd: "go test ./..."}}}
	if _, err := artifactPrior(r, &proof, &target); err == nil {
		t.Fatal("admitted a frozen revision without linked historical qualification")
	}
	// A pass-like unlinked JSON is not an admissible Gate receipt.
	if err := writeJSON(resultFile(r.rkey, r.tree, "build"), M{"status": "pass", "commit": r.sha, "tree": r.tree}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(resultFile(r.rkey, r.tree, "test"), M{"status": "pass", "commit": r.sha, "tree": r.tree}); err != nil {
		t.Fatal(err)
	}
	if _, err := artifactPrior(r, &proof, &target); err == nil {
		t.Fatal("admitted a pass label without linked proof")
	}
}

func TestFrozenArtifactRejectsCommittedLinksAndIgnoredFiles(t *testing.T) {
	repo := newRepo(t)
	repo.write("source.go", "package main\n")
	repo.write(".gitignore", "ignored\n")
	r := &stageRun{repo: repo.dir, sha: repo.commit()}
	if !artifactClean(r) {
		t.Fatal("clean source refused")
	}
	repo.write("ignored", "not in commit\n")
	if artifactClean(r) {
		t.Fatal("ignored input admitted")
	}
	if err := os.Remove(filepath.Join(repo.dir, "ignored")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source.go", filepath.Join(repo.dir, "linked.go")); err != nil {
		t.Skip("symlink unsupported on fixture host")
	}
	r.sha = repo.commit()
	if artifactClean(r) {
		t.Fatal("committed symlink admitted")
	}
}
