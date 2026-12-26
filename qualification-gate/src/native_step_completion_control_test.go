package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() {
	if os.Getenv("GATE_TEST_NATIVE_COMPLETION_SLEEP") == "child-fixture" {
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
}

// The portable shared waiter reaps a real native child and remains readable
// after its first observer, as required by late-deadline cleanup.
func TestNativeStepCompletionRemainsObservable(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe, "-test.run=^$")
	done, err := detachedDone(c, c.Start())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = c.Process.Kill()
		t.Fatal("native fixture did not finish")
	}
	if c.ProcessState == nil || !c.ProcessState.Success() {
		t.Fatalf("native fixture was not reaped successfully: %v", c.ProcessState)
	}
	select {
	case <-done:
	default:
		t.Fatal("reaping notification is not reusable by deadline cleanup")
	}
}

// This intentionally does not claim to force the scheduler's late-result arm;
// the isolated comparison witness controls that channel-consumption branch.
func TestRunLoggedNativeCompletionAndDeadline(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := stepEnv(nil)
	if code, _, timeout := runLogged("native fixture completes", true, dir, env, filepath.Join(dir, "pass.log"), 10, exe, "-test.run=^$"); code != 0 || timeout {
		t.Fatalf("native completion: exit=%d timeout=%v", code, timeout)
	}
	env = env.with("GATE_TEST_NATIVE_COMPLETION_SLEEP", "child-fixture")
	log := filepath.Join(dir, "timeout.log")
	code, _, timeout := runLogged("native fixture exceeds budget", true, dir, env, log, 0.5, exe, "-test.run=^$")
	if code != 124 || !timeout || !strings.Contains(readText(log), "wall-clock cap") {
		t.Fatalf("native timeout: exit=%d timeout=%v log=%q", code, timeout, readText(log))
	}
}
