//go:build !windows

package main

import "testing"

// TestP188: a step ended by a signal from outside is infrastructure, not a failure of its code (P188, 26 December 2026).
// Unix only: Windows gives no signal as a wait status (ExitCode is never below zero), so there is no such end to test there.
func TestP188(t *testing.T) {
	isolatedGate(t)
	r := newRepo(t)
	r.write("a.txt", "a\n")
	sha := r.commit()
	report := runSteps(M{"id": "0001-job", "repo": r.dir}, []planStep{{Name: "build:1", Class: "build", Key: "cc33", Cmd: "kill -9 $$", Run: true}},
		false, r.dir, stepEnv(nil), t.TempDir(), &Workspace{ID: "ws", Kind: "go", TimeoutS: 60}, sha, t.TempDir())
	if outcome := outcomeOf(M{"status": "fail", "steps": report}); len(report) != 1 || outcome != "infrastructure" {
		t.Fatalf("a step ended by a signal was reported as %v, outcome %q", report, outcome)
	}
}
