package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Windows copy has no executable bit: unless the copy's git ignores modes, every 100755 file in the
// commit reads as modified and right-release's clean-tree check refuses the build.
func TestSnapshotGitIgnoresFileModes(t *testing.T) {
	repo, dest := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	sha, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	linkGit(repo, strings.TrimSpace(string(sha)), dest, filepath.Join(repo, ".git", "index"))
	config, _ := os.ReadFile(filepath.Join(dest, ".git", "config"))
	if !strings.Contains(string(config), "\tfilemode = false\n") {
		t.Fatalf("snapshot git config does not ignore file modes:\n%s", config)
	}
}
