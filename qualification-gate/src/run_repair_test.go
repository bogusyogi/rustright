package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
