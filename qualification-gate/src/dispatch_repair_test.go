//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// P052 (26 December 2026): a failed for-each-ref refuses the dispatch; it does not start CI on the configured ref. The git that fails only for
// for-each-ref is a stand-in on the PATH of this test, and the real git answers everything else.
func TestP052(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on this machine")
	}
	wrapper := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \" $* \" in *\" for-each-ref \"*) echo 'fatal: injected for-each-ref failure' >&2; exit 128;; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := gitProgram
	gitProgram = sync.OnceValue(func() string { return wrapper })
	t.Cleanup(func() { gitProgram = saved })

	repo := t.TempDir()
	must := func(args ...string) string {
		t.Helper()
		out, err := git(repo, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	must("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, ".gate.toml"), []byte("[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	must("add", "-A")
	must("-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-qm", "one")
	sha := strings.TrimSpace(must("rev-parse", "HEAD"))

	wf, ref, err := dispatchWorkflow(repo, sha)
	if err == nil || !strings.Contains(err.Error(), "injected for-each-ref failure") {
		t.Errorf("a failed for-each-ref is accepted: workflow %q, ref %q, error %v", wf, ref, err)
	}
}
