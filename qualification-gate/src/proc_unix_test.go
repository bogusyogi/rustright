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
