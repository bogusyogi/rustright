//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
)

// The table macOS answers from: one ps for every process, read once. It names
// this process's parent as the system does. Run on Linux too, where ps is the
// same command.
func TestThePsTableNamesAProcesssParent(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps here")
	}
	row, ok := psTable()[os.Getpid()]
	if !ok || row[0] != strconv.Itoa(os.Getppid()) || row[1] == "" {
		t.Fatalf("the table says %v for this process; its parent is %d", row, os.Getppid())
	}
}

// A step's command leads a session of its own: whatever runs in that session is
// in the step's tree, and a root that is not this process's session is not
// taken for it on that ground.
func TestAStepsSessionIsItsTree(t *testing.T) {
	sid := syscall.Getpgrp()
	if !inTree(sid) {
		t.Fatal("a process in the step's session was not taken as in its tree")
	}
	if inSession(sid + 1000000) {
		t.Fatal("another session was taken for this process's")
	}
}

// From the review of 9c854ca on the Dell, 11 December 2026 (finding 1.2b). A dead runner's record names the
// process group its step ran in. A number is given out again, after a restart and within one boot: a group is
// ended only if it was recorded on this boot and is still led by the process that started then.
func TestADeadRunnersGroupIsEndedOnlyWhileItIsStillTheGatesOwn(t *testing.T) {
	c := exec.Command("sleep", "30") // stands for someone else's process that now has the number
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() }()
	pid := float64(c.Process.Pid)
	own := M{"step_pid": pid, "boot": bootID(), "leader_start": leaderStart(c.Process.Pid)}
	if bootID() == "" || own["leader_start"] == "" {
		t.Fatalf("this machine gives no boot name or no start time: %q %q", bootID(), own["leader_start"])
	}
	if got := stepGroup(own); got != c.Process.Pid {
		t.Fatalf("a group recorded on this boot and led by the same process is the gate's own: got %d", got)
	}
	for what, state := range map[string]M{
		"recorded on another boot":          {"step_pid": pid, "boot": "another-boot", "leader_start": own["leader_start"]},
		"led by a process started later":    {"step_pid": pid, "boot": bootID(), "leader_start": "Thu Jan  1 00:00:00 1970"},
		"recorded by a gate before the fix": {"step_pid": pid},
		"with no process recorded":          {"boot": bootID()},
	} {
		if got := stepGroup(state); got != 0 {
			t.Fatalf("a group %s would have been ended: %d", what, got)
		}
	}
}
