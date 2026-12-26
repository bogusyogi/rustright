package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupCanGenerateAnOutputWithoutInvalidatingStagedInputs(t *testing.T) {
	f := newStagedConsumerFixture(t, "go fixture-staged-setup keep")
	got := f.run()
	if readText(filepath.Join(filepath.Dir(f.scratch), "prep-stamp")) != "setup-completed" {
		t.Fatalf("the fixture setup did not actually complete: %v", got)
	}
	if got["status"] != "pass" || strings.TrimSpace(readText(f.runLog)) != "old-generation" {
		t.Fatalf("a setup that preserved the staged inputs should run the consumer under the original proof: %v, log %q", got, readText(f.runLog))
	}
}

func TestSetupOfWorkspaceWithoutInputsDoesNotClaimStagingFolder(t *testing.T) {
	f := newStagedConsumerFixture(t, "go fixture-staged-setup standalone")
	if err := os.Mkdir(f.scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(f.scratch, "unowned")
	if err := os.WriteFile(sentinel, []byte("unowned"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	if got["status"] != "pass" || strings.TrimSpace(readText(f.runLog)) != "standalone" ||
		readText(filepath.Join(filepath.Dir(f.scratch), "prep-stamp")) != "setup-completed" ||
		readText(sentinel) != "unowned" {
		t.Fatalf("ordinary no-input setup or consumer was changed: %v, log %q", got, readText(f.runLog))
	}
}
