//go:build windows

package main

import (
	"bufio"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestP050: a stop that cannot be written is not waited for: cancel kills the run at once (P050, 26 December 2026).
func TestP050(t *testing.T) {
	isolatedGate(t)
	if err := os.MkdirAll(p("running"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p("stops")); err != nil { // a file where the stops folder is: no stop can be written
		t.Fatal(err)
	}
	if err := os.WriteFile(p("stops"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	const id = "p050-stuck"
	hold := exec.Command(os.Args[0], "hold-lock-for-p044", p("running", id+".lock"))
	out, err := hold.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Process.Kill(); _ = hold.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "held\n" {
		t.Fatalf("the holder did not take its lock: %q", line)
	}
	if err := writeJSON(p("running", id+".json"), M{"run_id": id, "folder": "x", "pid": hold.Process.Pid}); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_ = cmdCancel([]string{id})
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("cancel waited %.0f s for a stop that could not be written", took.Seconds())
	}
}
