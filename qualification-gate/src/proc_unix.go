//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

const exeSuffix = ""

func shellCommand(cmd string) *exec.Cmd { return exec.Command("/bin/sh", "-c", cmd) }

// quiet is only needed on Windows (no console windows for helper commands).
// stopService asks a service this process started to stop, and waits.
func stopService(c *exec.Cmd) {
	_ = c.Process.Signal(os.Interrupt)
	_ = c.Wait()
}

func quiet(c *exec.Cmd) {}

// procTree owns a command's whole process tree. On POSIX the command leads
// its own session and process group, so the group can be ended as one.
type procTree struct{}

func ownTree(c *exec.Cmd) *procTree {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &procTree{}
}

func (t *procTree) adopt(c *exec.Cmd) {}

func (t *procTree) endAll(c *exec.Cmd, finished bool) { endGroup(c.Process.Pid) }

func (t *procTree) close() {}

func ownershipMode() string { return "process group" }

// groupAlive: is anything left in the process group that pid led?
func groupAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil
}

// endGroup ends whatever is left of that process group.
func endGroup(pid int) {
	if pid <= 1 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// spawnDetached starts a process that keeps running if its parent dies.
// The returned channel is closed when it exits.
func spawnDetached(argv []string, env []string) (<-chan struct{}, error) {
	c := exec.Command(argv[0], argv[1:]...)
	c.Env = env
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return nil, err
	}
	gone := make(chan struct{})
	go func() { _ = c.Wait(); close(gone) }()
	return gone, nil
}

// OsLock is an OS lock on a file. The operating system releases it when the
// process dies, so a crash never leaves a stale lock behind and nobody ever
// has to clear one by hand.
type OsLock struct {
	path string
	f    *os.File
}

func (l *OsLock) acquire() bool {
	_ = os.MkdirAll(dirOf(l.path), 0o755)
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return false
	}
	l.f = f
	return true
}

func (l *OsLock) release() {
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}

func stopSignals() []os.Signal { return []os.Signal{os.Interrupt, syscall.SIGTERM} }
