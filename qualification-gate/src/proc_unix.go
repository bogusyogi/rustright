//go:build !windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// Start a new session behind a private pipe. Exec preserves the recorded PID,
// start time and process group. A dead parent closes the pipe without release.
func (t *procTree) start(c *exec.Cmd, register registerStep) error {
	if register == nil || c.Err != nil {
		return c.Start()
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	defer writer.Close()
	c.ExtraFiles = []*os.File{reader}
	c.Path, c.Args = self, append([]string{"gate:await-owner", c.Path}, c.Args...)
	if err := c.Start(); err != nil {
		return err
	}
	if err = register(c.Process.Pid); err == nil {
		_, err = writer.Write([]byte{1})
	}
	if err != nil {
		writer.Close()
		_ = c.Wait()
	}
	return err
}

func init() {
	if os.Args[0] == "gate:await-owner" && len(os.Args) >= 3 {
		reader := os.NewFile(3, "step start")
		var token [1]byte
		if _, err := reader.Read(token[:]); err != nil || token[0] != 1 {
			os.Exit(127)
		}
		reader.Close()
		fmt.Fprintln(os.Stderr, syscall.Exec(os.Args[1], os.Args[2:], os.Environ()))
		os.Exit(127)
	}
}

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

func leaderGone(pid int) bool { return syscall.Kill(pid, 0) == syscall.ESRCH }
func groupAlive(pid int) bool { return pid > 1 && syscall.Kill(-pid, 0) == nil }

func bootID() string {
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		return strings.TrimSpace(string(raw))
	}
	out, _ := exec.Command("sysctl", "-n", "kern.boottime").Output()
	return strings.TrimSpace(string(out))
}

// Retain the display time but bind Linux ownership to start ticks since boot.
// Even a missing process listing or a clock change must not alter that identity.
func leaderStart(pid int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", either(runtime.GOOS == "linux", "-q", "-p"), strconv.Itoa(pid))
	cmd.WaitDelay = time.Second
	out, _ := cmd.Output()
	if len(out) == 0 && runtime.GOOS == "darwin" {
		out, _ = exec.CommandContext(ctx, "/bin/ps", cmd.Args[1:]...).Output()
	}
	wall := strings.TrimSpace(string(out))
	if _, fields := procStat(pid); len(fields) > 19 {
		return "ticks:" + fields[19] + "|" + wall
	}
	return wall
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
