//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSix1OwnerRecordRefusalIsNotAMissingTool: a step whose owner record cannot be written fails as a failure, not as a missing program (six1, 2).
func TestSix1OwnerRecordRefusalIsNotAMissingTool(t *testing.T) {
	leaveFolder(t)
	closed := t.TempDir()
	stepsFile = filepath.Join(closed, "run.steps")
	if err := os.Chmod(closed, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	logPath := filepath.Join(t.TempDir(), "step.log")
	code, _, _, _ := runLoggedEnded("true", false, t.TempDir(), Env{}, logPath, 30)
	raw, _ := os.ReadFile(logPath)
	if code != exitFailed || toolMissing(code, string(raw)) {
		t.Errorf("a step whose owner record cannot be written exits %d: want %d, and not a missing program", code, exitFailed)
	}
}
