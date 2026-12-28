package main

import (
	"path/filepath"
	"testing"
)

func TestNativeLauncherWithNoTimeDoesNotStartOrCreateStepLog(t *testing.T) {
	code, timedOut, log := checkNativeLaunchBudget(t, 0)
	if code != 124 || !timedOut || exists(filepath.Dir(log)) {
		t.Fatalf("an exhausted budget reached process preparation: code=%d timeout=%v", code, timedOut)
	}
}
