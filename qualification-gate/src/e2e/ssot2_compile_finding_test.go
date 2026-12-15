//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// L129 (SSOT 18973, round 2): a generate-then-compile step failed once and the report could not place the write.
// The register requires the exact output path and its declared owner to be traced before a cause is assigned, so
// the failure of a generator that wrote somewhere else must itself name the declared output that is missing and
// the step that was to make it. This is a FINDING: the gate fails at the generator's setup step (correct) but its
// message says only "setup did not produce every declared output, or an output could not be read" and names no path.
func TestL129TheFailureOfAGeneratorThatWroteElsewhereNamesTheDeclaredOutputPath(t *testing.T) {
	ssotCompileNeedsCargo(t)
	bad := ssotCompileGenerated(t, "elsewhere") // writes elsewhere-installed.txt, not the declared generated-installed.txt
	_, reply := bad.runJSON("b")
	code, results := bad.waitJobs(reply)
	setup := stepNamed(results[0], "setup:1")
	if code != 1 || setup == nil || setup["status"] != "fail" || !strings.Contains(fmt.Sprint(setup["cmd"]), "elsewhere") {
		t.Fatalf("the control (the generator's own step fails, with its command) did not hold: %d %v", code, results)
	}
	tail := fmt.Sprint(setup["tail"])
	if !strings.Contains(tail, "generated-installed.txt") {
		t.Fatalf("the failure does not name the declared output path generated-installed.txt (owner setup:1, command %v); it says: %q", setup["cmd"], tail)
	}
}
