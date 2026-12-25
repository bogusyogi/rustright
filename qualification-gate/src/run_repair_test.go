package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestP040: a step whose owner record cannot be written does not start (P040, 26 December 2026).
func TestP040(t *testing.T) {
	isolatedGate(t)
	saved := stepsFile
	t.Cleanup(func() { stepsFile = saved })
	stepsFile = filepath.Join(t.TempDir(), "no-such-folder", "run.steps")
	marker := filepath.Join(t.TempDir(), "started")
	touch := fmt.Sprintf("touch '%s'", marker)
	if runtime.GOOS == "windows" {
		touch = fmt.Sprintf(`echo started > "%s"`, marker)
	}
	code, _, _ := runLogged(touch, false, t.TempDir(), stepEnv(nil), filepath.Join(t.TempDir(), "step.log"), 30)
	if _, err := os.Stat(marker); err == nil || code == 0 {
		t.Fatalf("a step whose owner record could not be written was started (exit %d)", code)
	}
	// The record written before a start has no pid: the next start's reads of the file take it for nothing alive, and do not wait on it.
	t.Run("a pending line with no pid", func(t *testing.T) {
		const id = "0001-pending"
		if err := os.MkdirAll(p("runs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stepsOf(id), []byte("pending\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		done := make(chan string, 1)
		go func() {
			endOrphans(id)
			done <- stepsLeft(id)
		}()
		select {
		case left := <-done:
			if left != "" {
				t.Fatalf("a pending line was taken for a living process: %s", left)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a pending line held up the end of its run for more than 5 s")
		}
	})
}

// TestP134: a command run without a shell that has quotes or semicolons is refused and never reaches a shell (P134, 26 December 2026).
func TestP134(t *testing.T) {
	isolatedGate(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran.txt")
	for _, cmd := range []string{
		`echo "a" > "` + marker + `"`,
		`true; echo ran > "` + marker + `"`,
	} {
		logPath := filepath.Join(dir, "step.log")
		code, _, _ := runLogged(cmd, true, dir, stepEnv(nil), logPath, 30)
		log := readFileP134(logPath)
		if code == 0 || !strings.Contains(log, "not plain words") || exists(marker) {
			t.Errorf("%q: exit %d, marker %v, log %q: a command with quotes or semicolons reached a shell", cmd, code, exists(marker), log)
		}
	}
	if runtime.GOOS != "windows" { // the guard's other side: plain words still run without a shell
		logPath := filepath.Join(dir, "plain.log")
		if code, _, _ := runLogged("echo plain", true, dir, stepEnv(nil), logPath, 30); code != 0 || !strings.Contains(readFileP134(logPath), "plain") {
			t.Errorf("plain words were refused: exit %d", code)
		}
	}
}

func readFileP134(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

// TestP051: a step whose log cannot be opened is not reported as a missing tool (P051, 26 December 2026).
func TestP051(t *testing.T) {
	isolatedGate(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-folder")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, _ := runLogged("echo x", false, dir, stepEnv(nil), filepath.Join(file, "step.log"), 30)
	if code == 0 || toolMissing(code, "") {
		t.Errorf("a log that cannot be opened gave exit %d, which reads as a missing tool", code)
	}
}
