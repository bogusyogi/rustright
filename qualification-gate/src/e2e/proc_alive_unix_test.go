//go:build !windows

package e2e_test

import (
	"os/exec"
	"syscall"
)

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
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
