//go:build !windows

package main

import (
	"os"
	"os/exec"
	"testing"
)

// TestAttack23UnansweredPsIsNotGone: a ps that does not answer in time leaves a living process alive: it is not reported as ended by itself,
// because the system still finds it (attack 23).
func TestAttack23UnansweredPsIsNotGone(t *testing.T) {
	dir := t.TempDir()
	writeFakeTool(t, dir, "ps", "exec sleep 30", "")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if goneB(os.Getpid()) {
		t.Error("a living process is reported as ended by itself because ps did not answer")
	}
}

// TestAttack23SystemSaysGone: a process that has ended and been reaped is reported gone (attack 23).
func TestAttack23SystemSaysGone(t *testing.T) {
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	if !goneB(ended.Process.Pid) {
		t.Error("a process that has ended and been reaped is not reported gone")
	}
}
