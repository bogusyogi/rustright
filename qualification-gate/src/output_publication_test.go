package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIncompleteOutputReplacementPreservesPreviousEvidence(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	step := planStep{Key: "outputs", Outputs: []string{"first", "second"}}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(target, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("first", "original")
	write("second", "complete")
	if problem := copyOutputs(target, step); problem != "" {
		t.Fatal(problem)
	}
	write("first", "replacement")
	if err := os.Remove(filepath.Join(target, "second")); err != nil {
		t.Fatal(err)
	}
	if problem := copyOutputs(target, step); problem == "" {
		t.Fatal("the incomplete replacement was accepted")
	}
	if !outputsStored(step.Key, step.Outputs) {
		t.Fatal("the failed replacement invalidated the previous complete output set")
	}
	if got, err := os.ReadFile(p("artifacts", step.Key, "first")); err != nil || string(got) != "original" {
		t.Fatalf("the failed replacement changed the original output: %q, %v", got, err)
	}
}

func TestOutputDigestWriteFailureRestoresPreviousArtifacts(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	step := planStep{Key: "output-rollback", Outputs: []string{"app"}}
	product := filepath.Join(target, "app")
	if err := os.WriteFile(product, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problem := copyOutputs(target, step); problem != "" {
		t.Fatal(problem)
	}
	sums := sumsFile(step.Key)
	saved := sums + ".fixture"
	if err := os.Rename(sums, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sums, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problem := copyOutputs(target, step); problem == "" {
		t.Fatal("publication succeeded despite a blocked digest path")
	}
	if err := os.Remove(sums); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, sums); err != nil {
		t.Fatal(err)
	}
	if !outputsStored(step.Key, step.Outputs) {
		t.Fatal("the previous digest does not validate the recovered outputs")
	}
	if got, err := os.ReadFile(p("artifacts", step.Key, "app")); err != nil || string(got) != "old" {
		t.Fatalf("the digest write failure did not restore the prior bytes: %q, %v", got, err)
	}
}
