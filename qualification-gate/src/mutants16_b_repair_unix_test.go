//go:build !windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A test binary started as "trap-stop-16b <lock> <marker>" takes the lock, and on a stop request writes the marker and ends.
// A test binary started as "second-signal-16b <run id>" is a detached run's process: it ends on a second stop request (M16B).
func init() {
	if len(os.Args) == 4 && os.Args[1] == "trap-stop-16b" {
		if !(&OsLock{path: os.Args[2]}).acquire() {
			os.Exit(1)
		}
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM)
		fmt.Println("held")
		<-stop
		_ = os.WriteFile(os.Args[3], []byte("stopped"), 0o644)
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "second-signal-16b" {
		detachedID = os.Args[2]
		watchStopSignals()
		go func() { // the first request is taken once it is set; only then is a second one not lost in the runtime's pending signal
			for !stopping.Load() {
				time.Sleep(10 * time.Millisecond)
			}
			fmt.Println("stopping")
		}()
		fmt.Println("ready")
		time.Sleep(time.Hour)
		os.Exit(0)
	}
}

// trapStopM16B starts a process that holds the lock, and waits until it does.
func trapStopM16B(t *testing.T, lock, marker string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "trap-stop-16b", lock, marker)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "held\n" {
		t.Fatalf("the process did not take its lock: %q", line)
	}
	return cmd
}

// M16B: a cancel asks the run to stop, waits for it to end, and records that it asked (detach.go:282-296).
func TestM16BCancelAsksTheRunToStopAndWaitsForIt(t *testing.T) {
	isolatedGate(t)
	const id = "m16b-cancel"
	if err := os.MkdirAll(p("runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "marker")
	trap := trapStopM16B(t, detachLock(id), marker)
	if err := writeJSON(detachFile(id), M{"run_id": id, "route": "preflight", "state": "running", "status": "running", "pid": trap.Process.Pid, "args": []string{}}); err != nil {
		t.Fatal(err)
	}
	code := make(chan int, 1)
	go func() { code <- cancelRun(id) }()
	select {
	case got := <-code:
		if got != exitOK {
			t.Errorf("cancel exit %d, want %d", got, exitOK)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not return after its run ended on the stop request")
	}
	if !exists(marker) {
		t.Error("the run was killed, not asked to stop")
	}
	if rec := readJSON(detachFile(id)); rec["cancel_requested"] != true {
		t.Errorf("the record says cancel_requested %v: want the stop recorded", rec["cancel_requested"])
	}
}

// M16B: gate cancel of a run asks it to stop before it is killed, and a run that ends on the stop is not killed (folder.go:352).
func TestM16BCancelHeldAsksTheRunToStopBeforeItKillsIt(t *testing.T) {
	isolatedGate(t)
	const id = "m16b-held"
	if err := os.MkdirAll(p("running"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "marker")
	trap := trapStopM16B(t, p("running", id+".lock"), marker)
	if err := writeJSON(p("running", id+".json"), M{"run_id": id, "folder": "x", "pid": trap.Process.Pid}); err != nil {
		t.Fatal(err)
	}
	found, ended := cancelHeld(id)
	if !found || !ended {
		t.Errorf("found %v, ended %v: want the run found and ended by its stop", found, ended)
	}
	if !exists(marker) {
		t.Error("the run was killed, not asked to stop first")
	}
}

// M16B: a second stop request ends the run's process, and the record names who ended it (detach.go:33-36).
func TestM16BASecondStopRequestRecordsWhoEndedTheRun(t *testing.T) {
	isolatedGate(t)
	const id = "m16b-signal"
	if err := os.MkdirAll(p("runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": 0}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "second-signal-16b", id)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	lines := bufio.NewReader(out)
	if line, _ := lines.ReadString('\n'); line != "ready\n" {
		t.Fatalf("the process did not start: %q", line)
	}
	_ = cmd.Process.Signal(os.Interrupt)
	if line, _ := lines.ReadString('\n'); line != "stopping\n" {
		t.Fatalf("the first stop request was not taken: %q", line)
	}
	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("two stop requests did not end the run's process")
	}
	if rec := readJSON(detachFile(id)); rec["cancel_requested"] != true || rec["cancelled_by"] != "a second signal" {
		t.Errorf("the record says cancel_requested %v, cancelled_by %v: want the second signal named", rec["cancel_requested"], rec["cancelled_by"])
	}
}

// M16B: a step that its shell ends by a signal is a failure of exit 1, named in its log as not ending by itself (run.go:213-215).
func TestM16BAStepEndedBySignalIsAFailureAndSaysSo(t *testing.T) {
	isolatedGate(t)
	logPath := filepath.Join(t.TempDir(), "step.log")
	code, _, timedOut, killed := runLoggedEnded("kill -9 $$", false, t.TempDir(), stepEnv(nil), logPath, 30)
	if log := readFileP134(logPath); code != 1 || timedOut || !killed || !strings.Contains(log, endedBySignal) {
		t.Errorf("exit %d, timed out %v, killed %v, log %q: want exit 1, killed, and the log naming the signal", code, timedOut, killed, log)
	}
}

// M16B: a write that the disk refuses is reported, not passed over (run.go:108). Only Linux has /dev/full.
func TestM16BAFullDiskIsReportedByTheStepLine(t *testing.T) {
	if runtime.GOOS != "linux" || !exists("/dev/full") {
		t.Skip("a full disk can be made only on Linux, with /dev/full")
	}
	if err := recordLine("/dev/full", "pending"); err == nil {
		t.Error("a write the disk refused was reported as written")
	}
}
