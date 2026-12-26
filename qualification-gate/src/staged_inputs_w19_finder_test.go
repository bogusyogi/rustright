package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupCannotChangeStagedInputAfterAdmission(t *testing.T) {
	f := newStagedConsumerFixture(t, "go fixture-staged-setup rewrite")
	got := f.run()
	if readText(filepath.Join(filepath.Dir(f.scratch), "prep-stamp")) != "setup-completed" {
		t.Fatalf("the drift fixture setup did not actually complete: %v", got)
	}
	if got["status"] != "refused" || readText(f.runLog) != "" || !strings.Contains(str(got, "reason"), "input") {
		t.Fatalf("a changed input was consumed under its earlier admission: %v, log %q", got, readText(f.runLog))
	}
}
