package main

import (
	"os"
	"strings"
	"testing"
)

// TestP114 proves no comment of the gate's source names a feature that was deleted: floor pins, per-file checks, GitHub anomaly notes.
func TestP114(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	stale := []string{"floor pins", "binds per-file checks", "GitHub anomaly"}
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range stale {
			if strings.Contains(string(text), phrase) {
				t.Errorf("%s names %q, which the gate no longer has", name, phrase)
			}
		}
	}
}
