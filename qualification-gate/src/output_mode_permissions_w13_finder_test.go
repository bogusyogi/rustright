//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestArtifactCopyHonorsUmaskAndSealsActualProducerMode(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	src := filepath.Join(target, "program")
	if err := os.WriteFile(src, []byte("unchanged bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0o755); err != nil {
		t.Fatal(err)
	}
	step := planStep{Name: "build:1", Key: "mode-copy", Outputs: []string{"program"}, Run: true}
	old := syscall.Umask(0o077)
	problem := copyOutputs(target, step)
	syscall.Umask(old)
	if problem != "" {
		t.Fatal(problem)
	}
	info, err := os.Stat(p("artifacts", step.Key, "program"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("retained copy did not respect umask: %v, %v", info, err)
	}
	plan := []planStep{step, {Name: "package:1", Run: true}}
	report := []M{{"name": step.Name, "status": "pass"}}
	rewrittenOutputs(target, plan, report, 0)
	if report[0]["status"] != "pass" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("the expected difference between producer and retained copy invalidated a valid seal: %v", report)
	}
	if err = os.Chmod(src, 0o700); err != nil {
		t.Fatal(err)
	}
	rewrittenOutputs(target, plan, report, 0)
	if report[0]["reason"] != "rewritten-output" {
		t.Fatalf("live mode now matches the stored copy but not the producer seal: %v", report)
	}
}
