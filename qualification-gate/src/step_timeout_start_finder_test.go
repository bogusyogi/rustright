//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStepWallClockIncludesProcessOwnershipRecording(t *testing.T) {
	dir := t.TempDir()
	ps := filepath.Join(dir, "ps")
	marker := filepath.Join(dir, "probe-used")
	t.Setenv("GATE_TEST_SLOW_PS_MARKER", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(ps, []byte("#!/bin/sh\nprintf invoked > \"$GATE_TEST_SLOW_PS_MARKER\"\n/bin/sleep 2\nexec /bin/ps \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := stepsFile
	t.Cleanup(func() { stepsFile = previous })
	stepsFile = ""
	if code, _, over := runLogged("/bin/sleep 1", false, dir, Env{}, filepath.Join(dir, "control.log"), 0.25); code != 124 || !over {
		t.Fatalf("positive timeout control: code=%d over=%v", code, over)
	}
	stepsFile = filepath.Join(dir, "processes")
	log := filepath.Join(dir, "with-ownership.log")
	code, _, over := runLogged("/bin/sleep 1", false, dir, Env{}, log, 0.25)
	if code != 124 || !over || !strings.Contains(readText(log), "wall-clock cap") {
		t.Fatalf("ownership observation changed the step's wall-clock verdict: code=%d over=%v probe=%q log=%q", code, over, readText(marker), readText(log))
	}
}
