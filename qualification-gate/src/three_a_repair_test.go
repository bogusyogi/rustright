package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Round three of the reads repair (26 December 2026). Only steps that name Rust ask for a list; a script of a cargo workspace asks too,
// unless it is a known web tool; "none" keeps no list only for a step that names Rust; a file that cannot be read is an error, never a
// missing file; and a file's sum is remembered for this process by path, size and modification time.

// TestThree1OnlyRustStepsAreAsked (26 December 2026): the rule for a list, by the workspace's kind and the step's text.
func TestThree1OnlyRustStepsAreAsked(t *testing.T) {
	cargo, node := &Workspace{ID: "app", Kind: "cargo"}, &Workspace{ID: "web", Kind: "node"}
	for _, c := range []struct {
		ws   *Workspace
		cmd  string
		want bool
	}{
		{cargo, "pnpm vite build", false}, // a web step of a cargo workspace before the compile: no list
		{cargo, "pnpm exec vite build", false},
		{cargo, "cargo build --release", true},
		{cargo, "pnpm tauri build", true},
		{cargo, "./build.sh", true}, // a script of a cargo workspace may compile Rust: asked, and kept empty when no program was due
		{cargo, "make", true},
		{node, "pnpm tauri build", true},
		{node, "pnpm vite build", false},
		{node, "./build.sh", false},
	} {
		if got := listsReadsA(c.ws, c.cmd); got != c.want {
			t.Errorf("listsReadsA(%s, %q) = %v, want %v", c.ws.Kind, c.cmd, got, c.want)
		}
	}
}

// TestThree2NoneKeepsNoListOnlyForRust (26 December 2026): a step that names Rust and had no dep-info keeps no list, so its pass runs once more;
// a script that names no Rust keeps an empty list, so its pass stands.
func TestThree2NoneKeepsNoListOnlyForRust(t *testing.T) {
	cargo := &Workspace{ID: "app", Kind: "cargo"}
	if keepsListA(cargo, "cargo build --release", "none") {
		t.Error("a Rust step with no dep-info kept a list")
	}
	if !keepsListA(cargo, "./build.sh", "none") {
		t.Error("a script with no dep-info kept no list, so its pass would run for ever")
	}
	if keepsListA(cargo, "pnpm vite build", "listed") {
		t.Error("a web step of a cargo workspace kept a list")
	}
}

// TestThree3UnreadableDepInfoIsAnError (26 December 2026): a dep-info file that cannot be read is an error, so no pass is kept on a list
// that lacks its files. A file that is not there names nothing.
func TestThree3UnreadableDepInfoIsAnError(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	file := filepath.Join(target, "release", "app.d")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(file, 0o644)
	if raw, err := os.ReadFile(file); err == nil {
		t.Skip("the file is readable by this user even without permissions, so the case cannot be shown here: " + string(raw[:0]))
	}
	if _, _, err := depNamesA(repo, sha, file); err == nil {
		t.Error("an unreadable dep-info file gave no error")
	}
	if _, _, err := readsOfA(repo, sha, target); err == nil {
		t.Error("a list was made from an unreadable dep-info file")
	}
}

// TestThree4UnreadableListedFileIsAnError (26 December 2026): a listed file that cannot be read makes the list fail, rather than being left out.
func TestThree4UnreadableListedFileIsAnError(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	file := filepath.Join(repo, "dist", "a.txt")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(file, 0o644)
	if raw, err := os.ReadFile(file); err == nil {
		t.Skip("the file is readable by this user even without permissions, so the case cannot be shown here: " + string(raw[:0]))
	}
	if _, _, err := readsOfA(repo, sha, target); err == nil {
		t.Error("a listed file that cannot be read was left out of the list without an error")
	}
}

// TestThree5MissingFileHasAnEmptySum (26 December 2026): a file that is not there has the empty sum, and no error.
func TestThree5MissingFileHasAnEmptySum(t *testing.T) {
	sum, err := digestA(filepath.Join(t.TempDir(), "absent.txt"))
	if err != nil || sum != "" {
		t.Errorf("a missing file gave %q, %v", sum, err)
	}
}

// TestThree6SumIsRememberedByPathSizeAndTime (26 December 2026): the sum of a file is hashed once for this process. A rewrite that keeps the
// size and the time gives the remembered sum; the test shows the memory by that, so no seam is needed.
func TestThree6SumIsRememberedByPathSizeAndTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")
	writeReadsA(t, path, "aaaa\n")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	first, err := digestA(path)
	if err != nil {
		t.Fatal(err)
	}
	writeReadsA(t, path, "bbbb\n")
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	again, err := digestA(path)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatal("a file with the same size and time was hashed again: the memory is not used")
	}
	writeReadsA(t, path, "cc\n") // a different size: hashed again
	if changed, err := digestA(path); err != nil || changed == first {
		t.Fatalf("a file with another size kept its remembered sum: %v", err)
	}
}

// TestThree7UnreadableListedFileIsChanged (26 December 2026): the planner's check names a listed file it cannot read as changed, so the pass
// does not stand.
func TestThree7UnreadableListedFileIsChanged(t *testing.T) {
	repo, sha, target := readsRepoA(t)
	k := "three7key0123456789"
	recordRustA(t, repo, sha, target, k)
	file := filepath.Join(repo, "dist", "a.txt")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(file, 0o644)
	if raw, err := os.ReadFile(file); err == nil {
		t.Skip("the file is readable by this user even without permissions, so the case cannot be shown here: " + string(raw[:0]))
	}
	if changed, listed := readsDiffA(repo, k); !listed || !slices.Contains(changed, "dist/a.txt") {
		t.Errorf("an unreadable listed file was not named as changed: %v %v", changed, listed)
	}
}
