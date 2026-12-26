package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagingPreservesPriorScratchIfReservedPathCannotBeRead(t *testing.T) {
	root, stage := stageDeadlineFixture(t)
	sentinel := filepath.Join(root, "previous")
	if err := writeBytes(sentinel, []byte("prior scratch")); err != nil {
		t.Fatal(err)
	}

	// The fixture warmed the immutable producer planning reads, but has never
	// asked Git if this particular reserved path exists in the consumer tree.
	// An absent fake executable makes that unproven read fail without launching
	// anything, and the exact diagnostic proves which read was reached.
	saved := gitProgram
	unavailable := filepath.Join(t.TempDir(), "missing-git"+exeSuffix)
	gitProgram = func() string { return unavailable }
	t.Cleanup(func() { gitProgram = saved })

	owned, why := stage(func() float64 { return 30 })
	if owned || !strings.Contains(why, "could not check the reserved folder in the commit: git could not be started:") {
		t.Fatalf("unverified working-copy ownership: owned=%v, why=%q", owned, why)
	}
	if got := readText(sentinel); got != "prior scratch" {
		t.Fatalf("Git read error discarded prior scratch: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("Git read error changed staged manifest: %v", err)
	}
}
