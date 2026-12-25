package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchRejectsChangedLegacyCargoConfig(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{
		".cargo/config": "[net]\noffline = false\n",
	})
	sha, err := gitLine(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if got := manifestsEdited(repo, sha, 0); got != "" {
		t.Fatalf("control: unchanged configuration should pass: %s", got)
	}
	if err = os.WriteFile(filepath.Join(repo, ".cargo", "config"), []byte("[net]\noffline = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := manifestsEdited(repo, sha, 0); !strings.Contains(got, "folder-changed") || !strings.Contains(got, ".cargo/config") {
		t.Fatalf("fetch must refuse legacy Cargo configuration changed on disk before any download, got %q", got)
	}
}
