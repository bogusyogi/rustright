//go:build !windows

package main

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// A dead runner's step is ended by its process group number only on the
// boot that recorded it: after a restart the number may be anyone's.
func TestAGroupNumberFromAnotherBootIsNeverKilled(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	for _, boot := range []string{"an earlier boot", bootID()} {
		cmd := exec.Command("sleep", "300")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = cmd.Wait(); close(ended) }()
		id := "job-" + boot[:2]
		_ = writeJSON(runningFile(id), M{"id": id, "runner_started": true, "started": now() - 60,
			"step_pid": cmd.Process.Pid, "boot": boot})
		settle()
		select {
		case <-ended:
			if boot != bootID() {
				t.Fatal("a process group recorded on another boot was killed")
			}
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			if boot == bootID() {
				t.Fatal("what a dead runner left running on this boot was not ended")
			}
		}
	}
}
