package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// P099 (the proof that TestJourneyOneMachineManyProfiles gave): a program running from the installed file keeps running when a new
// one replaces it, on every system. The running program is a copy of this test binary that sleeps; the replaced file is dst itself.
func TestP099ReplaceWhileRunning(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "gate"+exeSuffix)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	run := exec.Command(dst, "-test.run=^TestP099Sleeper$")
	run.Env = append(os.Environ(), "GATE_P099_SLEEP=1")
	if err := run.Start(); err != nil {
		t.Fatalf("start the installed program: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- run.Wait() }()
	defer func() {
		_ = run.Process.Kill()
		<-done
	}()
	cand := filepath.Join(dir, "candidate")
	if err := os.WriteFile(cand, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp, err := stageBinary(cand, dst)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := replaceBinary(tmp, dst); err != nil {
		t.Fatalf("replace while it runs: %v", err)
	}
	select {
	case <-done:
		t.Fatal("the program running from the replaced file exited")
	case <-time.After(500 * time.Millisecond):
	}
	if got := readText(dst); got != "new program" {
		t.Fatalf("installed bytes are %q, want the candidate's", got)
	}
	if left, _ := filepath.Glob(dst + ".tmp.*"); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

// The program TestP099ReplaceWhileRunning runs from the installed file: it sleeps while asked to, and is a plain pass otherwise.
func TestP099Sleeper(t *testing.T) {
	if os.Getenv("GATE_P099_SLEEP") == "" {
		return
	}
	time.Sleep(120 * time.Second)
}
