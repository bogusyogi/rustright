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

func quiet(c *exec.Cmd) {}

// Each step leads its own session and process group.
type procTree struct{}

func ownTree(c *exec.Cmd) *procTree {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &procTree{}
}

func (t *procTree) adopt(c *exec.Cmd) bool { return true }

// The executable name in a Linux stat entry can contain spaces and parentheses.
func procStat(pid int) (string, []string) {
	raw, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	_, tail, _ := strings.Cut(string(raw), " (")
	if i := strings.LastIndex(tail, ") "); i >= 0 {
		return tail[:i], strings.Fields(tail[i+2:])
	}
	return "", nil
}

// Stand-ins on macOS take one ps snapshot per invocation, not one per ancestor.
func procOf(pid int) (int, string) {
	if name, fields := procStat(pid); len(fields) > 1 {
		ppid, _ := strconv.Atoi(fields[1])
		return ppid, name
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

// A process can only join a group in its own session.
func inSession(root int) bool { return root > 1 && syscall.Getpgrp() == root }

// Bind process numbers to their start times. An unknown start is zero.
func started(pid int) int64 {
	if _, fields := procStat(pid); len(fields) > 19 {
		n, _ := strconv.ParseInt(fields[19], 10, 64)
		return n
	}
	if t, perr := time.Parse("Mon Jan _2 15:04:05 2006", leaderStart(pid)); perr == nil {
		return t.Unix()
	}
	return 0
}

// An alternate shell may create its own session. On cancellation, observe
// current descendants before the live step leader loses its children. Read
// only numeric identities and system start times, never command strings.
func detached(root int) map[int]string {
	ps := exec.Command("/bin/ps", "-A", "-o", "pid=,ppid=,pgid=,lstart=")
	ps.Env = []string{"LC_ALL=C"}
	out, err := ps.Output()
	if err != nil {
		return nil
	}
	rows, owned := map[string][]string{}, map[int]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 8 {
			rows[f[0]] = f
		}
	}
	leader := strconv.Itoa(root)
	for key, row := range rows {
		if row[2] == leader {
			continue
		}
		for cur, hops := row, 0; cur != nil && cur[1] != "1" && hops < len(rows); hops++ {
			if cur[1] == leader {
				if pid, err := strconv.Atoi(key); err == nil && pid > 1 && pid != root {
					owned[pid] = strings.Join(row[1:], " ")
				}
				break
			}
			cur = rows[cur[1]]
		}
	}
	return owned
}

func (t *procTree) endAll(c *exec.Cmd, finished bool) {
	root := c.Process.Pid
	defer endGroup(root)
	if finished || root <= 1 {
		return
	}
	// Pin process handles, then recheck ancestry, start and group. Never
	// extend this to stale runner records or signal a whole foreign group.
	first := detached(root)
	handles := map[int]*os.Process{}
	for pid := range first {
		if p, err := os.FindProcess(pid); err == nil {
			handles[pid] = p
			defer p.Release()
		}
	}
	if len(handles) != 0 {
		for pid, identity := range detached(root) {
			if p := handles[pid]; p != nil && first[pid] == identity && c.Process.Signal(syscall.Signal(0)) == nil {
				_ = p.Kill()
			}
		}
	}
}

func (t *procTree) close() {}

func ownsTrees() bool       { return true }
func ownershipMode() string { return "process group" }

func groupAlive(pid int) bool { return pid > 1 && syscall.Kill(-pid, 0) == nil }

func bootID() string {
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(raw))
	}
	out, _ := exec.Command("sysctl", "-n", "kern.boottime").Output()
	return strings.TrimSpace(string(out))
}

func leaderStart(pid int) string {
	out, _ := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

func endGroup(pid int) {
	if pid > 1 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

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

// Kernel file locks are released on process exit.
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

// Go passes the original limit to children unless explicitly raised. macOS often starts at 256.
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
