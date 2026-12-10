//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
	code, _, _ := runLogged("echo ran> ran.txt", false, dir, stepEnv(nil), logPath, 30, nil)
	if code != 127 || exists(filepath.Join(dir, "ran.txt")) {
		t.Fatalf("with no Job Object the command was run: exit %d, ran.txt there: %v", code, exists(filepath.Join(dir, "ran.txt")))
	}
	if log := readText(logPath); !strings.Contains(log, "no Job Object") {
		t.Fatalf("the log does not say why nothing ran: %q", log)
	}
	if ownsTrees() || !strings.HasPrefix(ownershipMode(), "none") {
		t.Fatalf("the gate says it owns process trees: %q", ownershipMode())
	}
	r := newRepo(t)
	r.write("a.txt", "a\n")
	result := execute(M{"id": "0001-job", "repo": r.dir, "commit": r.commit(), "workspace": "ws", "to": "b"}, dir, nil, func() {})
	if str(result, "status") != "refused" || !strings.Contains(str(result, "reason"), "no-process-ownership") {
		t.Fatalf("a job was not refused: %v", result)
	}
	newJob = real
	if code, _, _ := runLogged("echo ran> ran.txt", false, dir, stepEnv(nil), logPath, 30, nil); code != 0 || !exists(filepath.Join(dir, "ran.txt")) {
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
	code, _, _ := runLogged("ping -n 6 127.0.0.1 >nul & echo ran> ran.txt", false, dir, stepEnv(nil), logPath, 30, nil)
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

// 9 December 2026. The walk up the process tree followed the parent id
// Windows recorded when a process started. That id is given to a new process
// once the parent ends, so a process outside a step could seem to be inside
// it. A parent is now believed only if it still runs and started first.
func TestAParentIdTakenByALaterProcessIsNotFollowed(t *testing.T) {
	if got := olderParent(os.Getppid(), os.Getpid()); got != os.Getppid() {
		t.Fatalf("the real parent was not followed: %d", got)
	}
	if parent, _ := procOf(os.Getpid()); parent != os.Getppid() {
		t.Fatalf("procOf gave parent %d, not %d", parent, os.Getppid())
	}
	later := exec.Command("cmd.exe", "/d", "/c", "ping -n 30 127.0.0.1 >nul")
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

// 9 December 2026. A step was put in its Job Object only after it had started, so what
// it started first was outside the job and outlived it. Now it starts
// suspended and runs only once the job owns it.
func TestAStepStartsNothingBeforeItsJobOwnsIt(t *testing.T) {
	dir := t.TempDir()
	c := shellCommand(`echo began> began.txt & start /b cmd /d /c "ping -n 5 127.0.0.1 >nul & echo late> late.txt" & ping -n 30 127.0.0.1 >nul`)
	c.Dir = dir
	tree := ownTree(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // time for the step to start something before it is adopted
	if !tree.adopt(c) {
		t.Fatal("the step could not be put in its job")
	}
	time.Sleep(2 * time.Second)
	if !exists(filepath.Join(dir, "began.txt")) {
		t.Fatal("the step never ran after it was put in its job")
	}
	tree.endAll(c, false)
	_ = c.Wait()
	tree.close()
	time.Sleep(6 * time.Second) // what the process it started needs to get to the end
	if exists(filepath.Join(dir, "late.txt")) {
		t.Fatal("a process the step started before its job owned it outlived the job")
	}
}
