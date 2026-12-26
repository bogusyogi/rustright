package main

import (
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
