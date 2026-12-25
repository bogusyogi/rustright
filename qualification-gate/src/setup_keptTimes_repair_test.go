package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// P206: a folder that a setup step re-creates with the same names keeps its old time. The digest of its names printed the
// addresses of the directory entries, which differ on every read, so no folder time was ever restored.
func TestP206FolderTimeRestored(t *testing.T) {
	cwd := t.TempDir()
	dir := filepath.Join(cwd, "out")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	restore := keptTimes(cwd, []string{"out"})
	// the step makes the folder again, with the same names and contents
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	restore()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Errorf("folder time = %v after the step; want its old time %v restored", info.ModTime(), old)
	}
}
