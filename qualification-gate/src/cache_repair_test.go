package main

import "testing"

// A pass of a check or a test that Gate 0.6.39 stored does not count: it was judged less strictly (P120, P165). A build's and a setup's do.
func TestOlderPassesOfChecksAndTestsDoNotCount(t *testing.T) {
	old := func(kind string, schema int) string {
		return digestOf(struct {
			Schema int         `json:"schema"`
			Kind   string      `json:"kind"`
			ID     string      `json:"id"`
			Cmd    string      `json:"cmd"`
			Inputs [][2]string `json:"inputs"`
			Extra  any         `json:"extra"`
		}{schema, kind, "id", "cmd", sortedPairs([][2]string{{"a", "1"}}), nil})
	}
	for _, row := range []struct {
		kind   string
		schema int // what 0.6.39 used
		counts bool
	}{{"check", 5, false}, {"test", 5, false}, {"setup", 5, true}, {"build", 3, true}} {
		if got := cacheKey(row.kind, "id", "cmd", [][2]string{{"a", "1"}}, nil) == old(row.kind, row.schema); got != row.counts {
			t.Errorf("a %s that 0.6.39 passed counts: %v, want %v", row.kind, got, row.counts)
		}
	}
}
