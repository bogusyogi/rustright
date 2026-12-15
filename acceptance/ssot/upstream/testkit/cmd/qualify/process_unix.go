//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Cancellation can address only this command's newly created process group.
// A gate job deliberately detaching into its own session is owned by its rig;
// its records are retained if a test panic prevents normal fixture cleanup.
func ownCommand(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		if c.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return c.Process.Kill()
		}
		return err
	}
	c.WaitDelay = 5 * time.Second
}
