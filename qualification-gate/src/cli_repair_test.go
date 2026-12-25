//go:build darwin || windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// P099: gate version --install-bin from an unsigned, unpublished binary exits 2, installs nothing, and leaves no temporary file
// (Linux has no signature: see releasedBuild).
func TestP099(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "bin", "gate")
	if code := cliMain([]string{"version", "--install-bin", "--to", dst}); code != exitUsage {
		t.Fatalf("install from an unsigned, unpublished binary: exit %d, want %d", code, exitUsage)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatalf("an unsigned, unpublished binary was installed at %s", dst)
	}
	if left, _ := os.ReadDir(filepath.Dir(dst)); len(left) != 0 {
		t.Fatalf("a refused install left files in %s: %v", filepath.Dir(dst), left)
	}
}
