package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingProducerDoesNotRemovePriorStaging(t *testing.T) {
	root, stage := stageProofFixture(t, false)
	previous := filepath.Join(root, "previous")
	if err := writeBytes(previous, []byte("old staging")); err != nil {
		t.Fatal(err)
	}
	owned, why := stage(func() float64 { return 30 })
	if !strings.Contains(why, "input payload of producer has not passed and been stored") {
		t.Fatalf("must report the missing verified producer, got %q", why)
	}
	if owned || readText(previous) != "old staging" || exists(filepath.Join(root, "manifest.json")) {
		t.Fatalf("missing producer acquired or modified a prior directory: owned=%v", owned)
	}
}
