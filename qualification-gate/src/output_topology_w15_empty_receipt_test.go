package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEmptyBundleReceiptIsPresentWithoutSyntheticSHA(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	if err := os.Mkdir(filepath.Join(target, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	step := planStep{Name: "package:1", Class: "package", Key: "empty-receipt", Outputs: []string{"empty"}}
	if why := copyOutputs(target, step); why != "" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("declared empty bundle must store and verify: %q", why)
	}
	receipt := stored(step)
	digests, ok := receipt["sha256"].(M)
	if receipt == nil || !ok || digests == nil || len(digests) != 0 || receipt["folder"] != p("artifacts", step.Key) {
		t.Fatalf("empty bundle must present its artifact location and an empty SHA map: %v", receipt)
	}
	if !outputsStored(step.Key, step.Outputs) {
		t.Fatal("projecting the public SHA map modified the internal artifact seal")
	}
}
