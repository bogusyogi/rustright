package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The sealed product is a whole directory, not just the paths originally inside.
func TestL176LaterStepCannotAddToAnEarlierBundle(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	bundle := filepath.Join(target, "bundle")
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(bundle, "original"))
	prior := planStep{Name: "build:1", Class: "build", Key: "expanded-bundle", Outputs: []string{"bundle"}, Run: true}
	plan := []planStep{prior, {Name: "build:2", Class: "build", Run: true}}
	if problem := copyOutputs(target, prior); problem != "" {
		t.Fatal(problem)
	}
	if err := writeJSON(cachePath(prior.Key), M{"key": prior.Key, "status": "pass"}); err != nil {
		t.Fatal(err)
	}
	rows := []M{{"name": "build:1", "status": "pass"}, {"name": "build:2", "status": "pass"}}
	put(filepath.Join(target, "unrelated"))
	rewrittenOutputs(target, plan, rows, 0)
	if rows[0]["status"] != "pass" || !cacheGet(prior.Key) {
		t.Fatalf("an unrelated sibling invalidated the sealed bundle: %v", rows)
	}
	put(filepath.Join(bundle, "added"))
	rewrittenOutputs(target, plan, rows, 0)
	if rows[0]["status"] != "fail" || rows[0]["reason"] != "rewritten-output" || cacheGet(prior.Key) {
		t.Fatalf("an expanded bundle retained its earlier pass: %v", rows)
	}
}
