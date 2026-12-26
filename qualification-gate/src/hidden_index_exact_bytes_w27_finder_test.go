package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Synthetic index-sized input, no real repository or build. Different bytes
// with identical metadata must not answer for a later hidden-entry scan.
func TestHiddenIndexMemoBindsBytesNotFileMetadata(t *testing.T) {
	root, gitDir := t.TempDir(), t.TempDir()
	index := filepath.Join(gitDir, "index")
	if err := os.WriteFile(index, []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FINDER_INDEX_MEMO_FIXTURE", gitDir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	saved := gitProgram
	gitProgram = func() string { return exe }
	t.Cleanup(func() { gitProgram = saved })
	const tree = "fixture-tree"
	read := func(want []string) {
		t.Helper()
		diff, err := folderDiffers(root, tree, now()+20)
		if err != nil || !slices.Equal(diff, want) {
			t.Fatalf("hidden-entry witness: got %v %v, want %v", diff, err, want)
		}
	}
	read(nil)

	swap := filepath.Join(gitDir, "index-swap")
	if err := os.WriteFile(swap, []byte("B"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(swap, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := replaceFile(swap, index); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(index)
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || readText(index) != "B" {
		t.Fatalf("fixture must replace bytes while preserving size/time: %v %v", after, err)
	}
	read([]string{"fixture.input"})
	read([]string{"fixture.input"}) // unchanged B continues to answer faithfully
}
