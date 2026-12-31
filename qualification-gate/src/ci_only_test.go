package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGateSelfWorkRequiresHostedQualification(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_WORKSPACE", root)
	t.Setenv("RUNNER_ENVIRONMENT", "self-hosted")
	t.Setenv("GITHUB_REPOSITORY", "bogusyogi/rustright")
	t.Setenv("GITHUB_WORKFLOW_REF", "bogusyogi/rustright/.github/workflows/consolidated-gate-qualification.yml@refs/heads/main")
	if err := selfWork(root); err != nil {
		t.Fatal("ordinary app", err)
	}
	src := filepath.Join(root, "qualification-gate", "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module gate\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if selfWork(root) == nil {
		t.Fatal("local replay accepted")
	}
	for _, name := range []string{"cli.go", "stages.go"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("package main\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if selfWork(src) == nil || selfWork(filepath.Dir(src), Workspace{Dir: "src", Kind: "go"}) == nil {
		t.Fatal("relocated replay accepted")
	}
	t.Setenv("RUNNER_ENVIRONMENT", "github-hosted")
	if err := selfWork(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_WORKFLOW_REF", "other")
	if selfWork(root) == nil {
		t.Fatal("unrelated workflow accepted")
	}
}
