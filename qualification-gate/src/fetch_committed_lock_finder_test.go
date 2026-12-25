package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Fetch may run against the checkout only if it uses the committed lock.
// An ignored lock is invisible to ordinary Git status, but Cargo can read it.
func TestFetchDoesNotUseIgnoredUncommittedCargoLock(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	fakeBin := t.TempDir()
	calls := filepath.Join(t.TempDir(), "cargo-calls")
	writeFakeTool(t, fakeBin, "cargo",
		"echo called >> \""+calls+"\"\nexit 0\n",
		"echo called>>\""+calls+"\"\r\nexit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo := initFetchRepo(t, map[string]string{
		".gate.toml": "[workspace.app]\ndir = \".\"\nb = [\"cargo build --locked\"]\n",
		".gitignore": "Cargo.lock\n",
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n",
		"Cargo.lock": "version = 4\n",
	})
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("check-ignore", "-q", "Cargo.lock")
	if code, reply := captureFetchJSON(t, repo); code == exitOK || readText(calls) != "" {
		t.Errorf("ignored uncommitted lock should refuse before Cargo starts: exit=%d reply=%v calls=%q", code, reply, readText(calls))
	}
	_ = os.Remove(calls)
	run("add", "-f", "Cargo.lock")
	run("commit", "-qm", "commit the same lock bytes")
	if code, reply := captureFetchJSON(t, repo); code != exitOK || strings.Count(readText(calls), "called") != 1 {
		t.Errorf("control with the exact same lock now committed must fetch once: exit=%d reply=%v calls=%q", code, reply, readText(calls))
	}
}
