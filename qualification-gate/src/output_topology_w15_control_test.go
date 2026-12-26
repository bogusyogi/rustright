package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactTopologyHasNoSyntheticReceiptDigests(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	nested := filepath.Join(target, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(nested, "payload")
	if err := os.WriteFile(file, []byte("specific bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	step := planStep{Name: "build:1", Key: "ordinary-file-output", Outputs: []string{"nested/payload"}}
	if why := copyOutputs(target, step); why != "" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("ordinary unmodified output must continue to hit: %q", why)
	}
	one, _ := stored(step)["sha256"].(M)
	if len(one) != 1 || one["nested/payload"] != fileDigest(file) {
		t.Fatalf("expected only the actual file digest: %v", one)
	}
}
