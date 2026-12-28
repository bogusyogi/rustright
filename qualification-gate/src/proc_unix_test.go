//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Read priority as the very first operation in the test program. A parent
// changing the group after Start can lose this race on a busy Mac.
func TestPriorityAtProcessStart(t *testing.T) {
	n, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		n = 20 - n
	}
	floor := 19
	if runtime.GOOS == "darwin" {
		floor = 20
	}
	if os.Getenv("GATE_TEST_NICE_FLOOR") == "yes" && n != floor {
		t.Fatalf("expected saturated priority %d, got %d", floor, n)
	}
	const payload = "spaces & $HOME 'quoted' = 結果"
	if want := os.Getenv("EXPECT_TEST_NICE"); want != "" {
		if strconv.Itoa(n) != want || os.Args[len(os.Args)-1] != payload ||
			os.Getenv("DYLD_FALLBACK_LIBRARY_PATH") != os.Getenv("EXPECTED_LIB_DIR") ||
			os.Getenv("gate:test-priority:TEST") != payload || os.Getenv("gate:test-priority:gate:test-priority:TEST") != "" {
			t.Fatalf("unexpected priority (%d, want %s), argument or environment", n, want)
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && n != floor {
		child := exec.Command("/usr/bin/nice", "-n", "40", exe, "-test.run=^"+t.Name()+"$")
		child.Env = append(os.Environ(), "GATE_TEST_NICE_FLOOR=yes")
		if b, err := child.CombinedOutput(); err != nil {
			t.Fatalf("at minimum scheduling priority: %v, %s", err, b)
		}
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		kind, lane string
		want       int
	}{
		{"cargo", "test", min(floor, n+10)}, {"node", "test", min(floor, n+10)},
		{"go", "test", n}, {"cargo", "build", n},
	} {
		lib := filepath.Join(dir, "library path")
		env := stepEnv(nil).with("GATE_LANE", tc.lane, "GATE_KIND", tc.kind,
			"EXPECT_TEST_NICE", strconv.Itoa(tc.want), "DYLD_FALLBACK_LIBRARY_PATH", lib,
			"EXPECTED_LIB_DIR", lib, "gate:test-priority:TEST", payload)
		log := filepath.Join(dir, tc.kind+"-"+tc.lane+".log")
		code, _, late := runLogged("priority test", true, dir, env, log, 20,
			exe, "-test.run=^"+t.Name()+"$", "--", payload)
		if code != 0 || late {
			t.Fatalf("%s %s exit=%d timeout=%v\n%s", tc.kind, tc.lane, code, late, readText(log))
		}
	}
}

// The Dell review, 1.6: what the gate starts inherits a raised limit on open files, not the one the gate found
// (macOS gives 256). Go raises its own and hands the old one on unless the program sets it itself.
func TestWhatTheGateStartsMayOpenManyFiles(t *testing.T) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil || lim.Max < 512 {
		t.Skip("no limit to raise here:", lim, err)
	}
	defer syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 256, Max: lim.Max}); err != nil {
		t.Fatal(err)
	}
	got := raiseFileLimit()
	out, err := exec.Command("sh", "-c", "ulimit -n").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != fmt.Sprint(got) || got < 512 {
		t.Fatalf("a program the gate starts may open %s files; the gate set %d", strings.TrimSpace(string(out)), got)
	}
}

// The child deliberately leads its own session. A file lock distinguishes a
// live worker from a zombie without ever signalling a number from a file.
func TestCancellationEndsAChildInAnotherSession(t *testing.T) {
	const key = "GATE_TEST_DETACHED_DIR"
	if dir := os.Getenv(key); dir != "" {
		if os.Getenv("GATE_TEST_DETACHED_LEAF") == "1" {
			file, err := os.Create(dir + "/lease")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/started", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(dir + "/stop"); err == nil {
					return
				}
			}
			return
		}
		leaf := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		leaf.Env = append(os.Environ(), "GATE_TEST_DETACHED_LEAF=1")
		leaf.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := leaf.Start(); err != nil {
			t.Fatal(err)
		}
		_ = leaf.Wait()
		return
	}
	root := t.TempDir()
	defer os.WriteFile(root+"/stop", nil, 0600)
	other := exec.Command("sleep", "25")
	other.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	owner := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	owner.Env = append(os.Environ(), key+"="+root)
	tree := ownTree(owner)
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Process.Kill(); _ = owner.Wait() }()
	var pid int
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		raw, _ := os.ReadFile(root + "/started")
		if pid, _ = strconv.Atoi(string(raw)); pid > 1 {
			break
		}
	}
	group, err := syscall.Getpgid(pid)
	if err != nil || pid <= 1 || group != pid || group == owner.Process.Pid {
		t.Fatalf("missing alternate session %d, %d, %v", pid, group, err)
	}
	probe, err := os.Open(root + "/lease")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	try := func() error { return syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
	if err := try(); err != syscall.EWOULDBLOCK {
		t.Fatalf("no live child holding its lease: %v", err)
	}
	tree.endAll(owner, false)
	for until := time.Now().Add(2 * time.Second); try() != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("cancelled child still holds its lease outside the step group")
		}
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("unrelated session was signalled: %v", err)
	}
}

// Old gate's toolchain-key tests: the same pin with another compiler behind it is another key, or a pass made by one compiler is reused for the other.
func TestAnotherCompilerUnderTheSamePinIsAnotherKey(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("README.md", "root\n")
	sha := r.commit()
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	key := func(version string) string {
		for _, tool := range []string{"rustc", "cargo"} {
			if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\necho "+tool+" "+version+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		ctx := (&Config{repo: r.dir, sha: sha, probeOnly: true}).contextFor(".", "", true)
		if !strings.Contains(strings.Join(ctx.Toolchain, " "), version) {
			t.Fatalf("the compiler's own answer is not in the context: %v", ctx.Toolchain)
		}
		return cacheKey("build", "x", "cargo build", nil, Extra{Dir: ".", Context: ctx})
	}
	first := key("1.90.0")
	if key("1.90.0") != first || key("1.91.0") == first {
		t.Error("the key does not follow the compiler")
	}
}

// Second reader, 23 December 2026: a dead run whose process still answers, or whose pid is another's by now, left its step running unnamed.
func TestALeftoverIsEndedOnlyWhenItsRunIsProvenDead(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	step := exec.Command("sleep", "60")
	step.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := step.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = step.Wait(); close(ended) }()
	defer func() { _ = step.Process.Kill() }()
	const id = "01-run"
	_ = os.MkdirAll(filepath.Dir(stepsOf(id)), 0o755)
	appendLine(stepsOf(id), fmt.Sprintf("%d %s", step.Process.Pid, leaderStart(step.Process.Pid)))
	record := func(start string) {
		if err := writeJSON(p("running", id+".json"), M{"run_id": id, "folder": "x", "pid": os.Getpid(), "pid_start": start}); err != nil {
			t.Fatal(err)
		}
	}
	record(leaderStart(os.Getpid()))
	liveRuns("running")
	if stepsLeft(id) == "" || !isFile(p("running", id+".json")) {
		t.Error("the step of a run whose process exists was ended, or is not on record any more")
	}
	record("another time")
	liveRuns("running")
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the step of a run whose pid is another process's by now goes on")
	}
	if isFile(p("running", id+".json")) || exists(p("asked", id+".lock")) {
		t.Error("the dead run left a record or a lock file")
	}
}

// Historical fixture identity probe; production uses its native ownership path.
func started(pid int) int64 {
	if _, fields := procStat(pid); len(fields) > 19 {
		n, _ := strconv.ParseInt(fields[19], 10, 64)
		return n
	}
	t, err := time.Parse("Mon Jan _2 15:04:05 2006", leaderStart(pid))
	return either(err == nil, t.Unix(), 0)
}
