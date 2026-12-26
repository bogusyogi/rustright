//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestShellPreservesQuotedCommandAndArguments(t *testing.T) {
	path, err := exec.LookPath("cmd.exe")
	if err != nil {
		t.Fatal(err)
	}
	cmd := shellCommand(fmt.Sprintf(`"%s" /d /c "echo two words"`, path))
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "two words" {
		t.Fatalf("quoted command: %q, %v", out, err)
	}
}

// 6 December 2026. Where no Job Object could be had, a step ran anyway and
// only a step that hit its cap had its tree ended (taskkill); a step that
// finished, or whose runner died, left whatever it had started. Now nothing is
// started that the gate cannot own, and jobs are refused.
func TestWithNoJobObjectNothingIsStartedAndJobsAreRefused(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	real := newJob
	defer func() { newJob = real }()
	newJob = func() (uintptr, bool) { return 0, false }
	dir := t.TempDir()
	logPath := filepath.Join(dir, "step.log")
	code, _, _ := runLogged("echo ran> ran.txt", false, dir, stepEnv(nil), logPath, 30)
	if code != 127 || exists(filepath.Join(dir, "ran.txt")) {
		t.Fatalf("with no Job Object the command was run: exit %d, ran.txt there: %v", code, exists(filepath.Join(dir, "ran.txt")))
	}
	if log := readText(logPath); !strings.Contains(log, "no Job Object") {
		t.Fatalf("the log does not say why nothing ran: %q", log)
	}
	if ownsTrees() {
		t.Fatal("the gate says it owns process trees")
	}
	r := newRepo(t)
	r.write("a.txt", "a\n")
	result := execute(M{"id": "0001-job", "repo": r.dir, "commit": r.commit(), "workspace": "ws", "to": "b"}, dir, func() {})
	if str(result, "status") != "refused" || !strings.Contains(str(result, "reason"), "no-process-ownership") {
		t.Fatalf("a job was not refused: %v", result)
	}
	newJob = real
	if code, _, _ := runLogged("echo ran> ran.txt", false, dir, stepEnv(nil), logPath, 30); code != 0 || !exists(filepath.Join(dir, "ran.txt")) {
		t.Fatalf("with a Job Object the command did not run: exit %d", code)
	}
}

// The other way to be without one: the job is made, and the started command
// cannot be put in it. The command is ended at once, with what it started.
func TestACommandThatCannotBePutInItsJobIsEndedAtOnce(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	real := newJob
	defer func() { newJob = real }()
	newJob = func() (uintptr, bool) { return 0xDEAD0, true } // not a handle of this process
	dir := t.TempDir()
	logPath := filepath.Join(dir, "step.log")
	started := time.Now()
	code, _, _ := runLogged("ping -n 6 127.0.0.1 >nul & echo ran> ran.txt", false, dir, stepEnv(nil), logPath, 30)
	if code != 127 || time.Since(started) > 3*time.Second {
		t.Fatalf("a command outside any job was left to run: exit %d after %v", code, time.Since(started))
	}
	time.Sleep(6 * time.Second) // what it would have needed to get to the end
	if exists(filepath.Join(dir, "ran.txt")) {
		t.Fatal("the command went on running after the gate gave it up")
	}
	if log := readText(logPath); !strings.Contains(log, "could not own this command's process tree") {
		t.Fatalf("the log does not say why it was stopped: %q", log)
	}
}

// Historical L117 walk, retained only as the original Windows PID-reuse fixture.
// Live production ownership is the kernel Job path checked below.
// One snapshot per stand-in invocation. Check the parent birth time live.
func procOf(pid int) (int, string) {
	row, ok := processTable()[pid]
	if !ok {
		return 0, ""
	}
	return olderParent(row.parent, pid), row.name
}

type processRow struct {
	parent int
	name   string
}

var processTable = sync.OnceValue(func() map[int]processRow {
	table := map[int]processRow{}
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return table
	}
	defer syscall.CloseHandle(snap)
	entry := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	for err = syscall.Process32First(snap, &entry); err == nil; err = syscall.Process32Next(snap, &entry) {
		table[int(entry.ProcessID)] = processRow{int(entry.ParentProcessID), syscall.UTF16ToString(entry.ExeFile[:])}
	}
	return table
})

// Discard a reused parent PID.
func olderParent(parent, pid int) int {
	born := started(parent)
	return either(born != 0 && born <= started(pid), parent, 0)
}

// 9 December 2026. The walk up the process tree followed the parent id
// Windows recorded when a process started. That id is given to a new process
// once the parent ends, so a process outside a step could seem to be inside
// it. A parent is now believed only if it still runs and started first.
const windowsJobMemberFixture = "GATE_TEST_WINDOWS_JOB_MEMBER"

func TestAParentIdTakenByALaterProcessIsNotFollowed(t *testing.T) {
	if ready := os.Getenv(windowsJobMemberFixture); ready != "" {
		if err := os.WriteFile(ready, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
			if exists(ready + ".release") {
				return
			}
		}
		t.Fatal("no release for Job membership fixture child")
	}
	if got := olderParent(os.Getppid(), os.Getpid()); got != os.Getppid() {
		t.Fatalf("the real parent was not followed: %d", got)
	}
	if parent, _ := procOf(os.Getpid()); parent != os.Getppid() {
		t.Fatalf("procOf gave parent %d, not %d", parent, os.Getppid())
	}
	later := fixtureCommand("cmd.exe", "/d", "/c", "ping -n 30 127.0.0.1 >nul")
	if err := later.Start(); err != nil {
		t.Fatal(err)
	}
	defer later.Process.Kill()
	if got := olderParent(later.Process.Pid, os.Getpid()); got != 0 {
		t.Fatalf("a process started later was taken for this one's parent: %d", got)
	}
	_ = later.Process.Kill()
	_ = later.Wait()
	if got := olderParent(later.Process.Pid, os.Getpid()); got != 0 {
		t.Fatalf("a parent that has ended was followed: %d", got)
	}
	t.Run("live Job owns only its admitted process", testWindowsJobTerminationLeavesLaterProcessRunning)
}

func testWindowsJobTerminationLeavesLaterProcessRunning(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := func(name string) (*exec.Cmd, string) {
		ready := filepath.Join(t.TempDir(), name)
		c := exec.Command(self, "-test.run=^TestAParentIdTakenByALaterProcessIsNotFollowed$")
		c.Env = append(os.Environ(), windowsJobMemberFixture+"="+ready)
		return c, ready
	}
	awaitReady := func(c *exec.Cmd, ready string) <-chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- c.Wait(); close(done) }()
		t.Cleanup(func() {
			_ = c.Process.Kill()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Errorf("fixture child %s did not end", ready)
			}
		})
		for end := time.Now().Add(10 * time.Second); !exists(ready) && time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		}
		if !exists(ready) {
			t.Fatalf("fixture child %s never reached its ready marker", ready)
		}
		return done
	}

	owned, ownedReady := command("owned")
	tree := ownTree(owned)
	defer tree.close()
	if err := tree.start(owned); err != nil {
		t.Fatal(err)
	}
	ownedDone := awaitReady(owned, ownedReady)

	other, otherReady := command("unrelated")
	quiet(other)
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	otherDone := awaitReady(other, otherReady)

	tree.endAll(owned, false)
	select {
	case err := <-ownedDone:
		if err == nil {
			t.Fatal("owned process did not end due to Job termination")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the active Job termination path left its own process alive")
	}
	select {
	case err := <-otherDone:
		t.Fatalf("Job termination touched an independently launched later process: %v", err)
	default:
	}
	if err := os.WriteFile(otherReady+".release", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-otherDone:
		if err != nil {
			t.Fatalf("unrelated process did not survive long enough to exit normally: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("unrelated process did not respond to its own release")
	}
}

// holdUnreadable opens path with no sharing, as another process holding it
// does, until release closes it.
func holdUnreadable(t *testing.T, path string) (release func()) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = syscall.CloseHandle(h) }
}

// A program the gate starts must never open a window: the runner has no
// console, so a console child started without CREATE_NO_WINDOW gets its own
// (every `rustc -vV` probe did, 11 December).
func TestEveryCommandTheGateOwnsOrQuietsOpensNoWindow(t *testing.T) {
	for name, build := range map[string]func() *exec.Cmd{
		"owned tree": func() *exec.Cmd { c := exec.Command("rustc", "-vV"); ownTree(c); return c },
		"quiet":      func() *exec.Cmd { c := exec.Command("git", "--version"); quiet(c); return c },
		"fixture":    func() *exec.Cmd { return fixtureCommand("git", "--version") },
		"shell":      func() *exec.Cmd { return shellCommand("echo hi") },
	} {
		a := build().SysProcAttr
		if a == nil || !a.HideWindow || a.CreationFlags&createNoWindow == 0 {
			t.Errorf("%s: would open a console window: %+v", name, a)
		}
	}
}

// Historical fixture identity probe; production uses its native ownership path.
func started(pid int) int64 {
	h, err := syscall.OpenProcess(0x1000, false, uint32(pid)) // PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0
	}
	return created.Nanoseconds()
}
