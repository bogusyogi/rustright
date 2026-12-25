package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestP265 a HOME that is not the account's home still runs and says, in one line, where its passes and runs are kept; a hosted runner says nothing (P265, 26 December 2026).
func TestP265(t *testing.T) {
	t.Setenv("GATE_HOME", "")
	t.Setenv("GITHUB_ACTIONS", "")
	profile := either(runtime.GOOS == "windows", "USERPROFILE", "HOME")
	stderrOf := func(t *testing.T) (int, string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "stderr")
		f, err := os.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		saved := os.Stderr
		os.Stderr = f
		code := cliMain([]string{"version"})
		os.Stderr = saved
		_ = f.Close()
		raw, _ := os.ReadFile(file)
		return code, string(raw)
	}
	t.Run("a HOME elsewhere runs and says where its passes are kept, once", func(t *testing.T) {
		t.Setenv(profile, t.TempDir())
		code, said := stderrOf(t)
		if code != exitOK || strings.Count(said, "gate: "+profile+" is ") != 1 {
			t.Errorf("exit %d, stderr %q: want exit %d and one line that names %s", code, said, exitOK, profile)
		}
	})
	t.Run("a hosted runner says nothing", func(t *testing.T) {
		t.Setenv("GITHUB_ACTIONS", "true")
		t.Setenv(profile, t.TempDir())
		if code, said := stderrOf(t); code != exitOK || said != "" {
			t.Errorf("exit %d, stderr %q: a hosted runner keeps its behaviour", code, said)
		}
	})
}
