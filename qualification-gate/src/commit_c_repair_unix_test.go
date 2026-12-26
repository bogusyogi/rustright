//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestCommitGitCallsAreFixedC proves asking for ids many times in one process starts a fixed, small number of git processes.
func TestCommitGitCallsAreFixedC(t *testing.T) {
	r := newRepo(t)
	for i := 0; i < 20; i++ {
		r.write(fmt.Sprintf("d%c/f.txt", rune('a'+i)), "x\n")
	}
	sha := r.commit()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := fmt.Sprintf("#!/bin/sh\necho >> '%s'\nexec '%s' \"$@\"\n", calls, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "objects-for-c", r.dir, sha)
	child.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("asking for ids in its own process failed: %v\n%s", err, out)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("the git stand-in was never asked, so the count proves nothing: %v", err)
	}
	if n := strings.Count(string(log), "\n"); n < 1 || n > 5 {
		t.Fatalf("200 asks for ids started %s git processes; it should be a fixed small number", strconv.Itoa(n))
	}
}
