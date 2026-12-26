package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeclaredArtifactIncludesEmptyDirectories(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	for _, tc := range []struct {
		name  string
		mixed bool
	}{{"empty root", false}, {"mixed with empty nested folder", true}} {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			step := planStep{Name: "build:1", Key: "topology-empty", Outputs: []string{"bundle"}}
			// Use distinct keys independent of any OS-specific TempDir naming convention.
			if tc.mixed {
				step.Key += "-mixed"
			}
			empty := "bundle"
			if tc.mixed {
				empty = "bundle/empty"
			}
			live := filepath.Join(target, filepath.FromSlash(empty))
			if err := os.MkdirAll(live, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.mixed {
				if err := os.WriteFile(filepath.Join(target, "bundle", "payload"), []byte("present"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if why := copyOutputs(target, step); why != "" || !outputsStored(step.Key, step.Outputs) {
				t.Fatalf("first complete artifact must allow verified reuse: %q", why)
			}
			if err := os.Remove(live); err != nil {
				t.Fatal(err)
			}
			plan := []planStep{step, {Name: "package:1", Run: true}}
			report := []M{{"name": step.Name, "status": "cached"}}
			if !rewrittenOutputs(target, plan, report, 0) || report[0]["status"] != "fail" {
				t.Fatalf("the later consumer retained a pass despite the lost folder: %v", report)
			}
			if err := os.Remove(p("artifacts", step.Key, filepath.FromSlash(empty))); err != nil {
				t.Fatal(err)
			}
			if outputsStored(step.Key, step.Outputs) {
				t.Fatal("the retained artifact passed despite the lost folder")
			}
		})
	}
}
