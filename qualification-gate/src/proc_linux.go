//go:build linux

package main

import (
	"os"
	"strconv"
	"syscall"
)

// On Linux the runner is the subreaper of its steps: a process that leaves a
// step's group (a new session, a daemon) is still the runner's child once its
// parent ends, so it is ended with the step and cannot outlive it.
var reaper bool

func ownershipMode() string { return "process group, and the runner as subreaper" }

func becomeReaper() {
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, 36, 1, 0) // PR_SET_CHILD_SUBREAPER
	reaper = errno == 0
}

// endEscapees ends the runner's children outside its own session, until
// there are none: what is left of a step, however it left the step's group.
// The runner's own helper commands (git) share its session and are spared.
func endEscapees() {
	_, self, _ := procStat(os.Getpid())
	for found := reaper && len(self) > 3; found; {
		found = false
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			pid, _ := strconv.Atoi(e.Name())
			if _, f, _ := procStat(pid); pid > 0 && len(f) > 3 && f[1] == strconv.Itoa(os.Getpid()) && f[3] != self[3] && syscall.Kill(pid, syscall.SIGKILL) == nil {
				found = true
				_, _ = syscall.Wait4(pid, nil, 0, nil)
			}
		}
	}
}
