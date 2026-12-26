package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestNativeGoReadinessSelectsOnceAndConfirmsInTheCheckout(t *testing.T) {
	f := newStagedConsumerFixture(t) // Tool identity is independently collected and then memoized during fixture setup.
	if err := os.WriteFile(f.goTrace, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	trace := strings.Fields(readText(f.goTrace))
	if got["status"] != "pass" || !slices.Equal(trace, []string{"selection", "workspace"}) ||
		strings.TrimSpace(readText(f.runLog)) != "old-generation" {
		t.Fatalf("expected one native selector, one workspace check, and the real consumer: %v, queries %v, log %q", got, trace, readText(f.runLog))
	}
}
