//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// P007: the second of two workspaces that share a setup folder is answered after the folder's file became unreadable,
// because the request read the folder once, when the first workspace was planned (FAILURES L309).
func TestP007(t *testing.T) {
	cfg, one, two, dir, rkey, sha := setupFixture(t)
	setupOnce(t, cfg, one, dir, rkey, sha)
	for _, ws := range []*Workspace{one, two} {
		answered(t, cfg, ws, dir, rkey, sha)
	}
	if !answered(t, cfg, one, dir, rkey, sha) {
		t.Fatal("the first workspace was not answered before the folder changed")
	}
	file := filepath.Join(dir, "node_modules", "f")
	if err := os.Chmod(file, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(file, 0o644) })
	if !answered(t, cfg, two, dir, rkey, sha) {
		t.Error("the second workspace of the same setup folder was not answered after the folder's file became unreadable: it was read again in the same request")
	}
}
