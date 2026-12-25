package main

import "testing"

// P039: a run that timed out is a failed run (exit 1), not a refused request (exit 2); a cancelled run keeps its own exit.
func TestP039TimedOutExitsFailed(t *testing.T) {
	want := map[string]int{"success": exitOK, "failure": exitFailed, "timed_out": exitFailed, "cancelled": exitUsage}
	for conclusion, code := range want {
		if got := ciExit(conclusion); got != code {
			t.Errorf("ciExit(%q) = %d, want %d", conclusion, got, code)
		}
	}
}
