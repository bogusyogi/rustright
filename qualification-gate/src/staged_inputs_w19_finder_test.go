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
	assertSetupDriftBlocked(t, f, got)
}

func TestRepeatedSetupCannotChangeAnAdmittedInputBeforeTheNextPhase(t *testing.T) {
	f := newStagedConsumerFixture(t, "go fixture-staged-setup late")
	got := f.run()
	if readText(filepath.Join(filepath.Dir(f.scratch), "prep-stamp")) != "setup-repeated" {
		t.Fatalf("the fixture did not actually re-run setup after the synthetic lint: %v", got)
	}
	assertSetupDriftBlocked(t, f, got)
}

func assertSetupDriftBlocked(t *testing.T, f stagedConsumerFixture, got M) {
	t.Helper()
	var drift, skipped bool
	for _, row := range objs(got["steps"]) {
		switch row["name"] {
		case "setup:staged-inputs":
			drift = row["status"] == "fail" && row["reason"] == "staged-inputs-unverified" && strings.Contains(str(row, "tail"), "setup")
		case "build:1":
			skipped = row["status"] == "not-run"
		}
	}
	if got["status"] != "fail" || !drift || !skipped || readText(f.runLog) != "" {
		t.Fatalf("staged input drift did not stop the consumer before it started: %v, log %q", got, readText(f.runLog))
	}
}
