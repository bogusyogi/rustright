package main

import (
	"slices"
	"testing"
)

func TestDetachedRouteRequiresExactRecordedArgumentShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		args any
		want []string
		ok   bool
	}{
		{"null arguments", nil, nil, true},
		{"explicit empty array", []any{}, nil, true},
		{"valid exact strings", []any{"--workspace", "one", "--commit", "example"}, []string{"--workspace", "one", "--commit", "example"}, true},
		{"mixed arguments", []any{"--workspace", 9, "other"}, nil, false},
		{"wrong argument container", "--workspace other", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, route = "fixture-detached-args", "fixture-exact-argv-route"
			beforeSteps, beforeID, beforePinned := stepsFile, detachedID, pinned
			var seen []string
			calls := 0
			routes[route] = func(args []string) int { seen = slices.Clone(args); calls++; return exitOK }
			t.Cleanup(func() {
				delete(routes, route)
				stepsFile, detachedID, pinned = beforeSteps, beforeID, beforePinned
			})
			path := detachFile(id)
			if err := writeJSON(path, M{"run_id": id, "state": "running", "status": "running", "route": route, "args": tc.args}); err != nil {
				t.Fatal(err)
			}
			before := readText(path)
			got := runDetached(id)
			if tc.ok {
				if got != exitOK || calls != 1 || !slices.Equal(seen, tc.want) {
					t.Fatalf("valid detached arguments changed: exit=%d calls=%d args=%q", got, calls, seen)
				}
			} else if got != exitDown || calls != 0 || readText(path) != before {
				t.Fatalf("malformed arguments reached route or modified prior evidence: exit=%d calls=%d args=%q", got, calls, seen)
			}
		})
	}
}
