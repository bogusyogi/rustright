package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutputPublicationRollsBackWhenTargetMarkerCannotBeWritten(t *testing.T) {
	step, target, run := markerRollbackFixture(t)
	seal := readText(sumsFile(step.Key))
	if err := os.Mkdir(filepath.Join(target, ".gate-last-built.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	row := run()
	if row["status"] != "fail" || !strings.Contains(str(row, "tail"), "could not persist target pass") {
		t.Fatalf("expected target marker failure after the command passed: %v", row)
	}
	if got, err := os.ReadFile(filepath.Join(target, "app")); err != nil || !strings.Contains(string(got), "replacement") {
		t.Fatalf("the command did not leave a candidate to publish: %q, %v", got, err)
	}
	if got, err := os.ReadFile(p("artifacts", step.Key, "app")); err != nil || string(got) != "last good" {
		t.Fatalf("failed replacement destroyed the previously sealed bytes: %q, %v", got, err)
	}
	if seal == "" || readText(sumsFile(step.Key)) != seal || !outputsStored(step.Key, step.Outputs) {
		t.Fatal("failed replacement changed or invalidated the previous seal")
	}
}
