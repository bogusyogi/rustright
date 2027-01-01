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

// Lower priority in the child, before even a short test can run. Carry its
// environment past the signed launcher's loader without exposing it in argv.
const priorityChild = "gate:test-priority"

func giveWay(c *exec.Cmd) {
	c.Args = append([]string{priorityChild, c.Path}, c.Args...)
	c.Path, c.Err = os.Executable()
	for i := range c.Env {
		c.Env[i] = priorityChild + ":" + c.Env[i]
	}
}

func init() {
	if len(os.Args) < 3 || os.Args[0] != priorityChild {
		return
	}
	runtime.LockOSThread() // Linux nice values are per thread. Exec on this same thread.
	was, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	if err == nil {
		err = syscall.Setpriority(syscall.PRIO_PROCESS, 0, either(runtime.GOOS == "linux", min(19, 20-was+10), min(20, was+10)))
	}
	if err == nil {
		env := os.Environ()
		for i := range env {
			env[i] = strings.TrimPrefix(env[i], priorityChild+":")
		}
		err = syscall.Exec(os.Args[1], os.Args[2:], env)
	}
	_, _ = os.Stderr.WriteString("gate: could not start lower-priority test: " + err.Error() + "\n")
	os.Exit(127)
}

func ownsTrees() bool { return true }

// Retain the display time but bind Linux ownership to start ticks since boot.
// Even a missing process listing or a clock change must not alter that identity.
func leaderStart(pid int, limits ...time.Time) string {
	budget := 3 * time.Second
	if len(limits) > 0 {
		budget = min(budget, time.Until(limits[0]))
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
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

// stopRun asks a detached run's process to stop: it ends the steps it owns, and then itself.
func stopRun(pid int) { _ = syscall.Kill(pid, syscall.SIGTERM) }

func onStopRequest(func()) {} // SIGTERM is the request

// killRun ends a detached run's process, the steps it owns in sessions of their own, and what those started.
func killRun(pid int) {
	for owned := range detached(pid) {
		if p, err := os.FindProcess(owned); err == nil {
			_ = p.Kill()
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
	return detachedDone(c, c.Start())
}

type lockHandle = *os.File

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
	l.handle = f
	return true
}

func closeLock(h lockHandle) { _ = h.Close() }

// Keep the lock through cleanup; SameFile detects prior substitution, not concurrent external rename.
func (l *OsLock) discardTicket() {
	defer l.release()
	opened, a := l.handle.Stat()
	named, b := os.Lstat(l.path)
	if a == nil && b == nil && os.SameFile(opened, named) {
		_ = os.Remove(l.path)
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

// ucomm is the executable name, never the command with its arguments.
func launchers() map[int]launcherInfo {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pid=,ppid=,ucomm=")
	cmd.Env = []string{"LC_ALL=C"}
	out, _ := cmd.Output()
	table := map[int]launcherInfo{}
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 {
			id, _ := strconv.Atoi(fields[0])
			parent, _ := strconv.Atoi(fields[1])
			table[id] = launcherInfo{parent, filepath.Base(fields[2])}
		}
	}
	return table
}
