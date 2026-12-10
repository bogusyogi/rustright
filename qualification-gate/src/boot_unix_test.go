//go:build !windows

package main

import (
	"os/exec"
	"strconv"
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
			"step_pid": cmd.Process.Pid, "boot": boot, "leader_start": leaderStart(cmd.Process.Pid)})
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

// On the same boot a group number is free again once its group has ended. A
// dead runner's step is ended only while it is still that step: its recorded
// leader, or, once the leader has exited, what the leader left in its group.
// A group that a new process leads under the old number is someone else's.
func TestAGroupNumberReusedOnTheSameBootIsNeverKilled(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	for _, c := range []struct {
		name, script string
		recorded     bool // the leader's start time is the one recorded
		ended        bool
	}{
		{"a new leader under the old number", "sleep 300", false, false},
		{"the recorded leader", "sleep 300", true, true},
		{"what an exited leader left", "sleep 300 & exit 0", false, true},
	} {
		cmd := exec.Command("/bin/sh", "-c", c.script)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid, start := cmd.Process.Pid, leaderStart(cmd.Process.Pid)
		if start == "" {
			t.Fatal("ps gave no start time for a running process")
		}
		started := either(c.recorded, start, "Thu Jan  1 00:00:00 1970")
		if c.script == "sleep 300" {
			go func() { _ = cmd.Wait() }() // reaped once ended, so the group empties
		} else {
			_ = cmd.Wait() // the leader exits; its child keeps the group
		}
		id := "job-" + strconv.Itoa(pid)
		_ = writeJSON(runningFile(id), M{"id": id, "runner_started": true, "started": now() - 60,
			"step_pid": pid, "boot": bootID(), "leader_start": started})
		settle()
		deadline := time.Now().Add(2 * time.Second)
		for groupAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if gone := !groupAlive(pid); gone != c.ended {
			t.Errorf("%s: ended=%v, want %v", c.name, gone, c.ended)
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}
