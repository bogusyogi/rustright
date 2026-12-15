package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSameRevisionReusableWorkflowHasNativeLimit(t *testing.T) {
	before := commit
	t.Cleanup(func() { commit = before })
	commit = strings.Repeat("1a", 20)
	prefix := "jobs:\n  verify:\n    uses: bogusyogi/rustright/.github/workflows/gate-reusable.yml@"
	if bound, why := workflowBound(prefix + commit); why != "" || bound != 60 {
		t.Fatalf("same engine pin = %d, %s", bound, why)
	}
	for _, bad := range []string{prefix + "main", prefix + strings.Repeat("b", 40), prefix + "another@" + commit,
		strings.Replace(prefix, "bogusyogi/", "other/", 1) + commit, prefix + commit + "\n  other:\n    runs-on: windows-latest"} {
		if _, why := workflowBound(bad); why == "" {
			t.Errorf("granted default time to %q", bad)
		}
	}
	// An arbitrary ref cannot self-authorize by matching an unstamped build.
	commit = "main"
	if _, why := workflowBound(prefix + commit); why == "" {
		t.Error("mutable engine ref")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "gate-reusable.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if bound, why := workflowBound(string(data)); why != "" || bound != 60 {
		t.Fatalf("called workflow = %d, %s", bound, why)
	}
}
