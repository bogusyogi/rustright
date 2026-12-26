//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const exeSuffix = ""

func shellCommand(cmd string) *exec.Cmd { return exec.Command("/bin/sh", "-c", cmd) }

func quiet(c *exec.Cmd)     {}
func noConsole(c *exec.Cmd) {}

// Each step leads its own session and process group.
type procTree struct{}

func ownTree(c *exec.Cmd) *procTree {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &procTree{}
}

func (t *procTree) start(c *exec.Cmd) error { return c.Start() }

// The executable name in a Linux stat entry can contain spaces and parentheses.
func procStat(pid int) (string, []string) {
	raw, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	_, tail, _ := strings.Cut(string(raw), " (")
	if i := strings.LastIndex(tail, ") "); i >= 0 {
		return tail[:i], strings.Fields(tail[i+2:])
	}
	return "", nil
}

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

// An alternate shell may create its own session. On cancellation, observe current descendants before the live step leader loses its children. Read only numeric
// identities and system start times, never command strings.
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
	// Pin process handles, then recheck ancestry, start and group. Never extend this to stale runner records or signal a whole foreign group.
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

// giveWay lowers the priority of a step that has started, and of all it starts: ten steps below this process.
func giveWay(c *exec.Cmd) {
	if was, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0); err == nil {
		_ = syscall.Setpriority(syscall.PRIO_PGRP, c.Process.Pid, either(runtime.GOOS == "linux", 20-was, was)+10)
	}
}

func ownsTrees() bool { return true }

// Linux ownership is the start ticks with the boot id, which tells one boot from the next; a clock change moves neither. Where the boot id cannot
// be read, the wall start stays in the identity as before (P043, 26 December 2026).
func leaderStart(pid int) string {
	_, fields := procStat(pid)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", either(runtime.GOOS == "linux", "-q", "-p"), strconv.Itoa(pid))
	cmd.Env, cmd.WaitDelay = append(os.Environ(), "LC_ALL=C"), time.Second // one spelling of the time, whoever asks
	out, _ := cmd.Output()
	if len(out) == 0 && runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "/bin/ps", cmd.Args[1:]...)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		out, _ = cmd.Output()
	}
	wall := strings.TrimSpace(string(out))
	if len(fields) > 19 {
		if boot := bootIDB(); boot != "" {
			return "ticks:" + fields[19] + "@" + boot
		}
		return "ticks:" + fields[19] + "|" + wall
	}
	return wall
}

// bootIDB is the id of this boot of Linux, or "" when it cannot be read (P043, 26 December 2026).
func bootIDB() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func endGroup(pid int) {
	if pid > 1 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// processGoneB is whether the system says a process is gone: signal 0 gives ESRCH. EPERM means it is there, and so does an answer that
// was never given (attack 23).
func processGoneB(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == syscall.ESRCH }

// identityReadableB is whether a process's start can be read: on Unix an empty start is an unanswered question (attack 23).
func identityReadableB() bool { return true }

// signalRunB sends a run's process its signal, and killOwnedB ends a process a run owns; a test replaces them (attack 21, 4; attack 22, 4).
var signalRunB = syscall.Kill

var killOwnedB = func(p *os.Process) error { return p.Kill() }

// stopRun asks a detached run's process to stop: it ends the steps it owns, and then itself. A process that is gone already is no error (attack 21, 4).
// pid 0 and 1 and below are no run's process, and nothing is signalled for them (attack 22, 4).
func stopRun(pid int) error {
	if pid <= 1 {
		return syscall.EINVAL
	}
	if err := signalRunB(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

func onStopRequest(func()) {} // SIGTERM is the request

// killRun ends a detached run's process, the steps it owns in sessions of their own, and what those started.
func killRun(pid int) {
	if pid <= 1 { // pid 0 is our own group, 1 and below are everyone's: no run has either (attack 22, 4)
		return
	}
	for owned := range detached(pid) {
		if p, err := os.FindProcess(owned); err == nil {
			_ = killOwnedB(p)
		}
	}
	if pid > 1 {
		_ = syscall.Kill(pid, syscall.SIGKILL) // one in the foreground is in the group of the shell or script that started it
	}
	endGroup(pid)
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
	last bool // it goes behind everyone who waits, whenever its run came
	f    *os.File
	lockFault
}

func (l *OsLock) acquire() bool {
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		l.note(err)
		return false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EINTR { // another run holds it
			l.note(nil)
		} else { // this disk gives no locks
			l.note(&os.PathError{Op: "lock", Path: l.path, Err: err})
		}
		return false
	}
	l.note(nil)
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
