package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func workspaceTargetPathFixture(t *testing.T) (stagedConsumerFixture, string) {
	t.Helper()
	f := newStagedConsumerFixture(t)
	repo := filepath.Dir(filepath.Dir(f.scratch))
	key, err := repoKey(repo)
	if err != nil {
		t.Fatal(err)
	}
	return f, outputsDir(key, "consumer")
}

func TestWorkspaceWithAvailableOutputFolderRuns(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(either(existing, "existing", "new"), func(t *testing.T) {
			f, target := workspaceTargetPathFixture(t)
			if existing {
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if got := f.run(); str(got, "status") != "pass" || !isDir(target) || strings.TrimSpace(readText(f.runLog)) != "old-generation" {
				t.Fatalf("legitimate workspace did not run or produce its receipt: %v", got)
			}
		})
	}
}
