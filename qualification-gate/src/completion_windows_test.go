//go:build windows

package main

import (
	"fmt"
	"os"
	"testing"
)

func TestCompletionWaitsForExactWindowsStep(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	id := newID()
	pid := os.Getpid()
	birth := leaderStart(pid)
	if birth == "" || birth != leaderStart(pid) {
		t.Fatal("no stable creation time for the live step")
	}
	if err := os.MkdirAll(p("runs"), 0755); err != nil {
		t.Fatal(err)
	}
	appendLine(stepsOf(id), fmt.Sprintf("%d win:1", pid))
	if left := ownedSteps(id, false); left != "" {
		t.Fatal("reused pid confused with a live step:", left)
	}
	appendLine(stepsOf(id), fmt.Sprintf("%d %s", pid, birth))
	if left := ownedSteps(id, false); left == "" {
		t.Fatal("live step treated as finished")
	}
}
