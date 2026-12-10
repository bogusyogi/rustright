//go:build !windows

package e2e_test

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// pidAlive is false when the process is gone or is only a zombie nobody has reaped yet.
func pidAlive(pid int) bool {
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return false
	}
	if stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		if i := strings.LastIndex(string(stat), ")"); i >= 0 {
			return !strings.HasPrefix(strings.TrimSpace(string(stat)[i+1:]), "Z")
		}
	}
	return true
}

// holdLock takes one of the gate's OS locks the way the gate's own processes do, and returns how to let it go.
func holdLock(path string) (func(), bool) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT, 0o644)
	if err != nil {
		return nil, false
	}
	if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = syscall.Close(fd)
		return nil, false
	}
	return func() { _ = syscall.Close(fd) }, true
}

// openAsAReader opens a file as a program that reads it does, and returns how to close it.
func openAsAReader(path string) (func(), bool) {
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0)
	if err != nil {
		return nil, false
	}
	return func() { _ = syscall.Close(fd) }, true
}

// apart starts a program in a process group of its own, so it and all it starts can be killed together.
func apart(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killAll(c *exec.Cmd) { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
