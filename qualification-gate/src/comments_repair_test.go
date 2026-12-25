package main

import (
	"os"
	"strings"
	"testing"
)

// P113 (26 December 2026): the comments of the CI and step-list code name .gate.toml, not the retired gate.json or an owner override.
func TestP113(t *testing.T) {
	stale := map[string][]string{
		"dispatch.go":  {"the commit's own gate.json"},
		"config.go":    {"Repositories own gate.json", "owner/<repo>.json"},
		"discovery.go": {"without a gate.json"},
	}
	for file, phrases := range stale {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range phrases {
			if strings.Contains(string(raw), phrase) {
				t.Errorf("%s still says %q", file, phrase)
			}
		}
	}
}
