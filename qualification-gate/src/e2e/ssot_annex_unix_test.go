//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// LR10-4 / AN02: one failed process listing locked the Mac broker and the documented restart refused. Here every
// `ps` the gate asks fails (prints nothing, exits 1), a runner is killed, and the gate must still end what the
// runner left, record the job as interrupted, and run the next ordinary job. A good control with a working `ps`
// is the existing TestRecoveryAKilledRunnerIsCleanedUpAndTheNextJobRuns; this arm adds the failed listing.
func TestAnnexLR104AFailedProcessListingDoesNotStrandARecoveredLane(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	shim := t.TempDir()
	if err := os.WriteFile(filepath.Join(shim, "ps"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.env["PATH"] = shim + string(os.PathListSeparator) + b.env["PATH"]
	b.env["GATE_TEST_SLEEP"] = "4"
	b.startServices()
	_, reply := b.runJSON("b")
	first, second := jobIDs(reply)[0], jobIDs(reply)[1]
	state := laneState(t, b, "running", first)
	kill(t, state["runner_pid"])
	result := resultOf(t, b, first)
	if result["status"] != "interrupted" {
		t.Fatalf("the job whose runner was killed, with no process listing: %v", result)
	}
	pid := int(state["step_pid"].(float64))
	for deadline := time.Now().Add(time.Second); pidAlive(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the step of the killed runner (pid %d) was left running", pid)
		}
	}
	if code, out, errOut := b.gate("wait", second, "--timeout", "60"); code != 0 {
		t.Fatalf("the next job after the failed listing: %d %s%s", code, out, errOut)
	}
	if got := stepLabels(b); got != "[ws2-b]" {
		t.Fatalf("the steps that ran to their end: %s", got)
	}
	// the service still answers and takes an ordinary request afterwards
	if code, out, errOut := b.gate("status", second); code != 0 || !strings.Contains(out, "pass") {
		t.Fatalf("gate status after recovery: %d %s%s", code, out, errOut)
	}
}
