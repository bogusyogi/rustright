//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const exeSuffix = ""

func shellCommand(cmd string) *exec.Cmd { return exec.Command("/bin/sh", "-c", cmd) }

// quiet is only needed on Windows (no console windows for helper commands).
func quiet(c *exec.Cmd) {}

// procTree owns a command's whole process tree. On POSIX the command leads
// its own session and process group, so the group can be ended as one.
type procTree struct{}

func ownTree(c *exec.Cmd) *procTree {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &procTree{}
}

func (t *procTree) adopt(c *exec.Cmd) bool { return true }

// procOf is the process that started pid (or 0) and pid's program name.
// Linux has both in /proc; macOS answers through ps.
func procOf(pid int) (int, string) {
	if name, fields, ok := procStat(pid); ok {
		if len(fields) > 1 {
			ppid, _ := strconv.Atoi(fields[1])
			return ppid, name
		}
		return 0, ""
	}
	out, _ := exec.Command("ps", "-o", "ppid=,comm=", "-p", strconv.Itoa(pid)).Output()
	ppid, name, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	n, _ := strconv.Atoi(ppid)
	return n, strings.TrimSpace(name)
}

func (t *procTree) endAll(c *exec.Cmd, finished bool) { endGroup(c.Process.Pid) }

func (t *procTree) close() { endEscapees() }

// procStat is pid's program name and the fields of /proc/<pid>/stat after it
// (state, parent, group, session, ...); ok is false where there is no /proc.
func procStat(pid int) (string, []string, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	head, tail, _ := strings.Cut(string(raw), " (")
	i := strings.LastIndex(tail, ") ")
	if err != nil || i < 0 || head == "" {
		return "", nil, err == nil
	}
	return tail[:i], strings.Fields(tail[i+2:]), true
}

func ownsTrees() bool { return true }

// groupAlive: is anything left in the process group that pid led?
func groupAlive(pid int) bool { return pid > 1 && syscall.Kill(-pid, 0) == nil }

// endGroup ends whatever is left of that process group.
func endGroup(pid int) {
	if pid > 1 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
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
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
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

// bootID names this boot of the machine.
func bootID() string {
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(raw))
	}
	out, _ := exec.Command("sysctl", "-n", "kern.boottime").Output()
	return strings.TrimSpace(string(out))
}
