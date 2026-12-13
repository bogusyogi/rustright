//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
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
// Linux has both in /proc; macOS answers through ps, once for every process: the
// processes that ask (the stand-ins) live for one compile, and a ps for each
// step up the tree cost more than the compile on a small crate.
func procOf(pid int) (int, string) {
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		head, tail, _ := strings.Cut(string(raw), " (")
		if i := strings.LastIndex(tail, ") "); i >= 0 && head != "" {
			if fields := strings.Fields(tail[i+2:]); len(fields) > 1 {
				ppid, _ := strconv.Atoi(fields[1])
				return ppid, tail[:i]
			}
		}
		return 0, ""
	}
	row := psTable()[pid]
	n, _ := strconv.Atoi(row[0])
	return n, row[1]
}

var psTable = sync.OnceValue(func() map[int][2]string {
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=,comm=").Output()
	table := map[int][2]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 3 {
			pid, _ := strconv.Atoi(f[0])
			table[pid] = [2]string{f[1], strings.Join(f[2:], " ")}
		}
	}
	return table
})

// inSession: a step's command starts a session of its own, and leads its process group. A process can move only
// to a group of its own session, and cannot join a session, so a process in that group is in the step's tree.
// One call, where the walk up the tree is a lookup for each step (on macOS, a ps).
func inSession(root int) bool { return root > 1 && syscall.Getpgrp() == root }

// started is when pid began, as the system tells it (Linux: clock ticks since boot; macOS: ps's lstart), or 0: with
// the id, it names one process, never a later one given the same id.
func started(pid int) int64 {
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		if i := strings.LastIndex(string(raw), ") "); i >= 0 {
			if f := strings.Fields(string(raw)[i+2:]); len(f) > 19 {
				n, _ := strconv.ParseInt(f[19], 10, 64)
				return n
			}
		}
		return 0
	}
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if t, perr := time.Parse("Mon Jan _2 15:04:05 2006", strings.TrimSpace(string(out))); err == nil && perr == nil {
		return t.Unix()
	}
	return 0
}

func (t *procTree) endAll(c *exec.Cmd, finished bool) { endGroup(c.Process.Pid) }

func (t *procTree) close() {}

func ownsTrees() bool       { return true }
func ownershipMode() string { return "process group" }

// groupAlive: is anything left in the process group that pid led?
func groupAlive(pid int) bool { return pid > 1 && syscall.Kill(-pid, 0) == nil }

// bootID names this boot of the machine.
func bootID() string {
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(raw))
	}
	out, _ := exec.Command("sysctl", "-n", "kern.boottime").Output()
	return strings.TrimSpace(string(out))
}

// leaderStart is when process pid started, as ps gives it; "" once it has exited.
func leaderStart(pid int) string {
	out, _ := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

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

// raiseFileLimit lifts the limit on open files to what the machine allows (at most 65,536) for the gate and
// everything it starts (the Dell review, 1.6; the old broker did it). Go raises its own limit at start but gives
// the programs it starts the limit it found, on macOS 256, too few for a linker or a wide build. A limit set here
// is the one they inherit.
func raiseFileLimit() uint64 {
	var lim syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim) != nil {
		return 0
	}
	for _, want := range []uint64{min(lim.Max, 65536), min(lim.Max, 10240)} { // macOS refuses more than OPEN_MAX
		if syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: want, Max: lim.Max}) == nil {
			return want
		}
	}
	return lim.Cur
}
