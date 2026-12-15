//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// FINDING L48 (gate arm): a workspace whose every test step is for another system has no test to run on this one.
// The Dell unit run of 'rightkit-browser 0.3.14' counted zero tests and could not answer the question it was asked
// for; the gate today accepts the same shape and reports a pass. The requirement is that zero applicable tests
// cannot satisfy the workspace's tests: the run is not a pass, and the answer names the workspace. How the gate
// words or classes the refusal is not decided, so this test holds it to neither.
func TestL48AWorkspaceWhoseTestsAreAllForAnotherSystemIsNotAPass(t *testing.T) {
	b := newBox(t)
	here, other := strings.Replace(runtime.GOOS, "darwin", "macos", 1), "windows"
	if here == "windows" {
		other = "linux"
	}
	b.write("src.txt", "ok\n")
	step := func(label string, systems ...string) map[string]any {
		return map[string]any{"cmd": stepCmd("step", b.ledger, label, "src.txt", "0"), "systems": systems}
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []any{map[string]any{"id": "w", "dir": ".", "reads": []string{"src.txt"},
			"b":     []any{step("b-here", here)},
			"tests": []any{step("test-there", other)}}},
	})
	b.commit("tests only for another system")
	b.startServices()
	code, reply := b.runJSON("build")
	if code == 0 && reply["status"] == "queued" { // accepted: the job's own verdict is what counts
		if wcode, results := b.waitJobs(reply); wcode == 0 {
			t.Fatalf("a workspace with no test for %s was accepted and its job passed: %v", here, results)
		}
		return
	}
	said := fmt.Sprint(reply)
	if code == 0 || reply["status"] == "pass" || !strings.Contains(said, `"w"`) && !strings.Contains(said, "workspace w") {
		t.Fatalf("a workspace with no test for %s was not refused by name: exit %d %v", here, code, reply)
	}
	if len(b.ledgerEvents("test")) != 0 {
		t.Fatal("a test ran")
	}
}
