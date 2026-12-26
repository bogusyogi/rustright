//go:build !windows

package main

import (
	"os/exec"
	"testing"
	"time"
)

// six3Killedb starts a real process as a foreground run's child, records it as that run, and kills it: the run ends with no end written.
func six3Killedb(t *testing.T, id string, stop bool) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := writeJSON(p("running", id+".json"), M{"run_id": id, "route": "build", "folder": t.TempDir(), "pid": float64(pid), "pid_start": leaderStart(pid), "started_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if stop {
		noteCancel(id, "the request's owner")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	liveRuns("running")
}

// TestSix3KilledForegroundRunIsUnknown: a foreground run whose process was killed by something other than a stop ends unknown (six3, 1).
func TestSix3KilledForegroundRunIsUnknown(t *testing.T) {
	const id = "six3-killed"
	six3Killedb(t, id, false)
	if state := readJSON(detachFile(id))["state"]; state != "unknown" {
		t.Errorf("a foreground run killed without a stop ends %v, want unknown", state)
	}
}

// TestSix3KilledAfterAStopIsCancelled: the same kill after a stop by name is cancelled: the stop was asked for (six3, 1).
func TestSix3KilledAfterAStopIsCancelled(t *testing.T) {
	const id = "six3-killed-stopped"
	six3Killedb(t, id, true)
	if state := readJSON(detachFile(id))["state"]; state != "cancelled" {
		t.Errorf("a foreground run killed after a stop ends %v, want cancelled", state)
	}
}
