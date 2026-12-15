//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FINDINGS of round 2, batch preflight-a. Each test is the faithful form of a clause the first round could not observe
// because the candidate does not do it. Each fails on the candidate today; none is weakened to pass.

// L6: "eight attempts before one run worked: wrong arguments twice, Class A red on three unformatted files, stale
// fixture notices". The required observation is that invalid flags and stale generated inputs are rejected together,
// before a compiler starts: one request that carries both a wrong flag and a generated step list that is stale (it
// has lost its standard check) gets one answer that names both, so the second attempt is not spent on the second fault.
func TestL6AnInvalidFlagAndAStaleGeneratedStepListAreRefusedTogetherInOneAnswer(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.write("gate.json", `{"checks": [{"id": "docs", "cmd": `+q(stepCmd("check", b.ledger, "docs", "docs/readme.txt"))+`, "reads": ["docs"]}],
 "workspaces": [{"id": "ws1", "dir": "ws1", "reads": ["ws1"], "b": [`+q(stepCmd("step", b.ledger, "ws1-b", "src.txt"))+`]}]}`)
	b.commit("a generated step list that has lost its standard check")
	b.startServices()

	// Each fault alone is refused, with its own text: these are the two single answers the first round observed.
	code, _, errOut := b.gate("run", "--to", "build", "--bogus")
	if code != 2 || !strings.Contains(errOut, "usage: gate run [path]") {
		t.Fatalf("the wrong flag alone: %d %s", code, errOut)
	}
	code, reply := b.runJSON("build")
	if code != 2 || reply["status"] != "bad-config" || !strings.Contains(strings.Join(problemsOf(reply), " "), "no standard check") {
		t.Fatalf("the stale step list alone: %d %v", code, reply)
	}

	// Both in one request: the answer must name the flag and the missing standard check.
	code, out, errOut := b.gate("run", "--to", "build", "--bogus", "--json")
	said := out + errOut
	if code != 2 || !strings.Contains(said, "--bogus") || !strings.Contains(said, "no standard check") {
		t.Fatalf("a wrong flag and a stale step list in one request, exit %d, answered: %q (it names the flag and not the stale list, so the second fault costs a second attempt)", code, said)
	}
	ssotPreflightANothingRan(t, b, "a request with a wrong flag and a stale step list")
}

// L105: "no zero-build check before a build ... static errors met while compiling, one fix after each failed run".
// Failures of different kinds that a request can refuse for without compiling (a program this machine lacks, and a
// check that fails) are named together: the answer to one request carries both, so one fix does not uncover the next.
func TestL105AMissingProgramAndAFailingCheckAreNamedInOneAnswer(t *testing.T) {
	b := newBox(t)
	b.write("ws1/src.txt", "ws1 ok\n")
	b.write("docs/readme.txt", "BAD\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "docs", "cmd": stepCmd("check", b.ledger, "docs", "docs/readme.txt"), "reads": []string{"docs"}}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
			"b": []string{"gate-missing-tsc --noEmit"}}},
	})
	b.commit("a check that fails and a program that is not here")
	b.startServices()

	code, reply := b.runJSON("build")
	said := fmt.Sprint(reply)
	if code == 0 || !strings.Contains(said, "gate-missing-tsc") || !strings.Contains(said, "docs") {
		t.Fatalf("a missing program and a failing check in one request, exit %d, answered: %v (one kind hides the other until the first is fixed)", code, reply)
	}
	// Owner ruling A1 (15 Dec 2026): compile-free Class A checks run so both problems are named in one answer,
	// while zero compile/build/package/test steps or jobs run and no Class A verdict is persisted.
	if steps := b.ledgerEvents("step"); len(steps) != 0 {
		t.Fatalf("a request with a missing program and a failing check: a build step ran: %v", steps)
	}
	for _, folder := range []string{"queue", "jobs", "state/running", "state/testing"} {
		if left, _ := os.ReadDir(filepath.Join(b.home, filepath.FromSlash(folder))); len(left) != 0 {
			t.Fatalf("a request with a missing program and a failing check: %s is not empty: %d entries", folder, len(left))
		}
	}
	for _, pat := range []string{"verdicts/*/*.json", "verdicts/*/*/*.json"} {
		if found, _ := filepath.Glob(filepath.Join(b.home, filepath.FromSlash(pat))); len(found) != 0 {
			t.Fatalf("a request with a missing program and a failing check: a Class A verdict was written: %v", found)
		}
	}
}
