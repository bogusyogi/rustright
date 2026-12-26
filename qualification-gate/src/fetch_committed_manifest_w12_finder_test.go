package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchDoesNotUseIgnoredUncommittedCargoManifest(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "cargo-calls")
	writeFakeTool(t, bin, "cargo",
		"echo called >> \""+calls+"\"\nexit 0\n",
		"echo called>>\""+calls+"\"\r\nexit /b 0\r\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	repo := initFetchRepo(t, map[string]string{
		".gate.toml": "[workspace.app]\ndir = \".\"\nb = [\"cargo build --locked\"]\n",
		".gitignore": "Cargo.toml\n",
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n",
		"Cargo.lock": "version = 4\n",
	})
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("check-ignore", "-q", "Cargo.toml")
	git("cat-file", "-e", "HEAD:Cargo.lock")
	if code, reply := captureFetchJSON(t, repo, "--workspace", "app"); code == exitOK || readText(calls) != "" {
		t.Errorf("ignored manifest with a committed lock must not launch Cargo: exit=%d calls=%q reply=%v", code, readText(calls), reply)
	}
	_ = os.Remove(calls)
	git("add", "-f", "Cargo.toml")
	git("commit", "-qm", "admit the same manifest bytes")
	if code, reply := captureFetchJSON(t, repo, "--workspace", "app"); code != exitOK || strings.Count(readText(calls), "called") != 1 {
		t.Errorf("same manifest now committed must invoke Cargo once: exit=%d calls=%q reply=%v", code, readText(calls), reply)
	}
}
