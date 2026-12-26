package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPackageOutputReplacesSupportedNestedFiles(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	bundle := filepath.Join(target, "bundle", "sub")
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	step := planStep{Name: "package:1", Key: "bundle-normal-replace", Outputs: []string{"bundle"}}
	for _, content := range []string{"start bytes", "replacement"} {
		if err := os.WriteFile(filepath.Join(bundle, "payload"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if why := copyOutputs(target, step); why != "" || !outputsStored(step.Key, step.Outputs) {
			t.Fatalf("normal nested package did not seal: %q", why)
		}
		got, err := os.ReadFile(p("artifacts", step.Key, "bundle", "sub", "payload"))
		if err != nil || string(got) != content {
			t.Fatalf("retained nested payload = %q, %v; want %q", got, err, content)
		}
	}
}
