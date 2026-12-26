package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Mutant 89 (cli.go installSelf): a rename that fails over the target is an error, and the staged copy is removed. Only Linux installs an
// unsigned copy (releasedBuild has no signature there), so only there the rename is reached.
func TestMutant89InstallOverAFolderIsAnError(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "gate")
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if refused, err := installSelf(dst); err == nil {
		t.Fatalf("an install over a folder reported success (refused %q)", refused)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a staged copy was left beside the folder: %d entries", len(entries))
	}
}
