//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The runner, here a copy of the test binary, runs one step and exits.
func init() {
	if dir := os.Getenv("GATE_TEST_REAPER"); dir != "" {
		becomeReaper()
		helper := exec.Command("sleep", "30") // the runner's own, as git is
		_ = helper.Start()
		code, _, _ := runLogged("setsid sh -c 'sleep 3; echo late > late.txt' & sleep 1; echo began > began.txt", false, dir, stepEnv(nil), filepath.Join(dir, "step.log"), 30, nil)
		if helper.Process.Signal(syscall.Signal(0)) != nil {
			code = 7 // the runner's own helper was ended with the step
		}
		_ = helper.Process.Kill()
		os.Exit(code)
	}
}

// 9 December 2026. A process that left its step's process group (setsid, a daemon)
// was not ended with the step and outlived it. Now the runner is its steps'
// subreaper and ends its children outside its own session.
func TestAProcessThatLeavesItsStepsGroupEndsWithTheStep(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	dir := t.TempDir()
	c := exec.Command(os.Args[0], "-test.run=^$")
	c.Env = append(os.Environ(), "GATE_TEST_REAPER="+dir)
	if out, err := c.CombinedOutput(); err != nil || !exists(filepath.Join(dir, "began.txt")) {
		t.Fatalf("the step did not run: %v %s", err, out)
	}
	time.Sleep(5 * time.Second) // what the escaped process needs to get to the end
	if exists(filepath.Join(dir, "late.txt")) {
		t.Fatal("a process that left the step's group outlived the step")
	}
}
