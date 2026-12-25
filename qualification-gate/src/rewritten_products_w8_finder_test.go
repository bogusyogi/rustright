package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Removing part of an earlier step's product is an L176 rewrite even
// though the changed path is no longer a regular file to hash.
func TestLaterBuildStepCannotRemoveAnEarlierProduct(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	product := filepath.Join(target, "bundle", "first.bin")
	if err := os.MkdirAll(filepath.Dir(product), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("unchanged in the store"), 0o644); err != nil {
		t.Fatal(err)
	}
	prior := planStep{Name: "build:1", Class: "build", Key: "bundle-product", Outputs: []string{"bundle"}, Run: true}
	plan := []planStep{prior, {Name: "build:2", Class: "build", Run: true}}
	if problem := copyOutputs(target, prior); problem != "" {
		t.Fatal(problem)
	}
	receipt := cachePath(prior.Key)
	if err := writeJSON(receipt, M{"key": prior.Key, "status": "pass"}); err != nil {
		t.Fatal(err)
	}
	outcomes := []M{{"name": prior.Name, "status": "pass"}, {"name": "build:2", "status": "pass"}}
	rewrittenOutputs(target, plan, outcomes, 0)
	if outcomes[0]["status"] != "pass" || !cacheGet(prior.Key) {
		t.Fatalf("an unchanged product did not keep its positive proof: %v", outcomes)
	}
	if err := os.Remove(product); err != nil {
		t.Fatal(err)
	}
	rewrittenOutputs(target, plan, outcomes, 0)
	if outcomes[0]["status"] != "fail" || outcomes[0]["reason"] != "rewritten-output" || cacheGet(prior.Key) {
		t.Fatalf("lost bundle member kept an earlier build pass: %v, cached=%t", outcomes, cacheGet(prior.Key))
	}
}
