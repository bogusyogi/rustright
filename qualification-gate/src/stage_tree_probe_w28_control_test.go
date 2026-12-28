package main

import (
	"path/filepath"
	"testing"
)

func TestStagingRefreshesPriorScratchAfterProvenReservedPath(t *testing.T) {
	root, stage := stageDeadlineFixture(t)
	sentinel := filepath.Join(root, "previous")
	if err := writeBytes(sentinel, []byte("prior scratch")); err != nil {
		t.Fatal(err)
	}
	if owned, why := stage(func() float64 { return 30 }); !owned || why != "" {
		t.Fatalf("proven reserved directory did not stage: owned=%v, why=%q", owned, why)
	}
	if exists(sentinel) || readText(filepath.Join(root, "producer", "payload")) != "sealed bytes" {
		t.Fatal("proven staging did not retire the old copy and restore verified bytes")
	}
}
