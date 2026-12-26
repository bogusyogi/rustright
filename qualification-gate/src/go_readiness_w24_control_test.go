package main

import (
	"os"
	"strings"
	"testing"
)

func TestActualWorkspaceGoVersionMustMatchAfterSelection(t *testing.T) {
	f := newStagedConsumerFixture(t)
	if err := os.WriteFile(f.wrongGoCWD, []byte("different version in the actual checkout"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.goTrace, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	trace := strings.Fields(readText(f.goTrace))
	if got["status"] != "refused" || !strings.Contains(str(got, "reason"), "go1.0.1") || readText(f.runLog) != "" ||
		len(trace) < 2 || trace[len(trace)-1] != "workspace" {
		t.Fatalf("actual workspace version mismatch entered a consumer: result=%v, native queries=%v", got, trace)
	}
}
