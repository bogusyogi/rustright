package main

import (
	"testing"

	"gate/internal/discover"
)

// TestP227 proves a release pin that does not parse to three numbers (0.5, latest) is not ready for the derived app build, while
// a pin of 0.6.120 and a workspace, link or file spec are.
func TestP227(t *testing.T) {
	for _, row := range []struct {
		when, version string
		want          bool
	}{
		{"a pin of 0.5", "0.5", false},
		{"a pin of latest", "latest", false},
		{"a pin of 0.6.120", "0.6.120", true},
		{"a workspace spec", "workspace:*", true},
		{"a link spec", "link:../release", true},
		{"a file spec", "file:../release", true},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			read := func(string) string { return `{"devDependencies":{"@rightkit/release":"` + row.version + `"}}` }
			if got := discover.RightKitReady(read, "app"); got != row.want {
				t.Fatalf("%s: RightKitReady = %v, want %v", row.when, got, row.want)
			}
		})
	}
}
