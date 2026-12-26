package main

// Revision 3 (12 December 2026): one machine-wide Cargo build folder, one outputs folder per workspace, one copy of
// the commit per repository, one compile at a time on the machine, and one deadline per request (RR-02 to RR-05).

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// RR-03: the lane is the machine's, not the gate home's: a gate with another GATE_HOME finds it taken.
func TestTheCompileLaneIsTheMachinesWhateverTheHome(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	first := laneLock()
	for !first.acquire() { // an app may be compiling, or the journeys beside this
		time.Sleep(10 * time.Millisecond)
	}
	defer first.release()
	t.Setenv("GATE_HOME", t.TempDir())
	second := laneLock()
	if second.path != first.path {
		t.Fatalf("another home has another lane: %s and %s", first.path, second.path)
	}
	if second.acquire() {
		second.release()
		t.Fatal("a second gate home opened a second compile lane")
	}
	// Time in line is not the request's (Prana's hub build, stopped on 22 December 2026 because another build ran first).
	left := 0.2
	job := M{"deadline": now() + left}
	time.AfterFunc(700*time.Millisecond, first.release)
	if why := takeLane(second, job); why != "" {
		t.Fatalf("a job was stopped for the time it waited in line: %q", why)
	}
	defer second.release()
	if d, _ := num(job, "deadline"); d-now() < left/2 || d-now() > left+0.1 {
		t.Fatalf("after its wait the job has %.2f s, want the %.2f s it had", d-now(), left)
	}
	// A step the clock left no time to start is not a failure of the code, and the run is still no pass (CodeRight, 22 December 2026).
	late := runSteps(M{"id": "late", "repo": t.TempDir(), "deadline": now() - 1}, []planStep{{Name: "test:1", Class: "test", Key: "late", Run: true}}, false, t.TempDir(), Env{}, t.TempDir(), &Workspace{ID: "ws", TimeoutS: 60}, "", t.TempDir())
	if len(late) != 1 || late[0]["status"] != "not-run" || late[0]["reason"] != "over-deadline" || !stopped(late[0]) {
		t.Fatalf("a step that never started was reported as %v", late)
	}
}

// L292: Adrian hears of a build when it passes 10 minutes of work or 30 in line, while it still runs, and once for each.
func TestABuildPastALimitIsFlaggedWhileItRuns(t *testing.T) {
	var worked, waited atomic.Int64
	told := make(chan string, 9)
	stop := tellFlags(time.Millisecond, func() M {
		return M{"repo": "/x/app", "commit": "aaaaaaaaaaaa", "worked_seconds": float64(worked.Load()), "in_line_seconds": float64(waited.Load())}
	}, func(flag string) { told <- flag })
	worked.Store(599)
	waited.Store(1799)
	time.Sleep(20 * time.Millisecond)
	if len(told) != 0 {
		t.Fatalf("flagged inside the limits: %s", <-told)
	}
	worked.Store(601)
	if flag := <-told; !strings.Contains(flag, "app at aaaaaaaaaa worked over 10 minutes") {
		t.Fatal(flag)
	}
	waited.Store(1801)
	if flag := <-told; !strings.Contains(flag, "waited in line over 30 minutes") {
		t.Fatal(flag)
	}
	worked.Store(1300)
	stop()
	if got := flagsOf(M{"repo": "/x/app", "commit": "a", "preflight_seconds": 121.0}); len(got) != 1 || !strings.Contains(got[0], "the preflight of app at a took over 2 minutes") {
		t.Fatalf("a long preflight: %v", got)
	}
	if len(told) != 0 {
		t.Fatalf("told twice: %s", <-told)
	}
}

func TestAStepSaysWhatItBuiltAndWhatItReused(t *testing.T) {
	log := filepath.Join(t.TempDir(), "b.log")
	_ = writeBytes(log, []byte("$ cargo build\n       Fresh a v1.0.0\n       Fresh b v1.0.0\n       Fresh c v1.0.0\n       Dirty d v1.0.0: the file changed\n   Compiling d v1.0.0\n"))
	if got := crateCount(readText(log)); got != "  crates: 1 built, 3 reused (75%)" {
		t.Fatalf("the crates of a step: %q", got)
	}
	_ = writeBytes(log, []byte("$ go test ./...\nok\n"))
	if got := crateCount(readText(log)); got != "" {
		t.Fatalf("a step without Cargo counted crates: %q", got)
	}
}

func TestCargoTelemetryMatchesOnlyLiteralRowPrefixes(t *testing.T) {
	log := "\tFresh not-indented-by-spaces\n Fresh\tmissing-literal-space\n not a Fresh row\n" +
		strings.Repeat(" ", 70000) + "Compiling large indentation" + strings.Repeat("x", 70000) + "\r\n" +
		"Checking compiled\n  Fresh crate-with-no-final-newline"
	if got := crateCount(log); got != "  crates: 2 built, 1 reused (33%)" {
		t.Fatalf("incorrect literal Cargo row count: %q", got)
	}
}

// L333: a lock whose file cannot be opened was taken for one another build holds, and a build waited for ever for nobody.
func TestALockThatCannotBeOpenedIsNamedAndNotWaitedFor(t *testing.T) {
	was := lockFaultFor
	defer func() { lockFaultFor = was }()
	lockFaultFor = 200 * time.Millisecond
	file := filepath.Join(t.TempDir(), "a-file")
	_ = writeBytes(file, nil)
	path := filepath.Join(file, "lane.lock") // below a file: it can never be made
	if why := takeJobLock(&OsLock{path: path}, M{"deadline": now() + 5}, "the lane", 10*time.Millisecond); !strings.Contains(why, path) {
		t.Errorf("the lane's lock cannot be opened, and the build was told %q", why)
	}
	// One that is held is waited for, however long.
	held := &OsLock{path: filepath.Join(t.TempDir(), "held.lock")}
	if !held.acquire() {
		t.Fatal("no lock")
	}
	defer held.release()
	if why := takeJobLock(&OsLock{path: held.path}, M{"deadline": now() + 1}, "the lane", 10*time.Millisecond); !strings.HasPrefix(why, "over-deadline") {
		t.Errorf("a lock that another holds: %q", why)
	}
}

// L334: the time behind another build of the same repository counted as work, so a build that had only waited was flagged as slow.
func TestTheWaitBehindABuildOfTheSameRepositoryIsNoWork(t *testing.T) {
	r := &stageRun{repo: "/x/app", sha: "aaaaaaaaaaaa", began: now() - 1900, waited: 1850}
	if got := flagsOf(r.soFar()); len(got) != 1 || !strings.Contains(got[0], "waited in line over 30 minutes") {
		t.Errorf("a build that waited 1850 s of its 1900: %v", got)
	}
}
