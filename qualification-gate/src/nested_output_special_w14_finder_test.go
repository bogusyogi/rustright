//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPackageOutputRejectsUnsupportedNestedEntry(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	bundle := filepath.Join(target, "bundle")
	if err := os.Mkdir(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(bundle, "payload")
	if err := os.WriteFile(payload, []byte("last good"), 0o644); err != nil {
		t.Fatal(err)
	}
	step := planStep{Name: "package:1", Key: "bundle-special-entry", Outputs: []string{"bundle"}}
	if why := copyOutputs(target, step); why != "" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("ordinary nested package is a verified baseline: %q", why)
	}
	if err := os.WriteFile(payload, []byte("replacement"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(bundle, "not-a-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if why := copyOutputs(target, step); !strings.Contains(why, "not-a-file") {
		t.Fatalf("package publication accepted or misdiagnosed the incomplete bundle: %q", why)
	}
	got, err := os.ReadFile(p("artifacts", step.Key, "bundle", "payload"))
	if err != nil || string(got) != "last good" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("failed replacement changed last-known-good retained bundle: %q, %v", got, err)
	}
}
