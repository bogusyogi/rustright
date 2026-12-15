//go:build openfailure

// This file holds a test that FAILS at this commit, on purpose: the failure it replays still happens, and what the
// gate should do instead has not been decided. It is compiled and run only with `-tags openfailure`
// (go test -tags openfailure -run '^TestL155' ./e2e), so the ordinary suite stays usable, and the failure tracker
// lists the row as failing until the behaviour is decided and built. It is not a quarantined test: it has never
// passed, and nothing reads its absence from an ordinary run as a pass.

package e2e_test

import (
	"strings"
	"testing"
)

// L155: the Linux host lacked GTK, and the build failed in `gdk-sys` after 432 crates. A missing host library is
// the machine's limitation, not a failure of the source: the gate's own outcome kinds (broker.go outcomeOf) call
// that "infrastructure" ("the gate, a setup step or the machine failed, not the code") and a failed build step
// "code-failure". The job's outcome must say the machine, not the code, when the library is what is missing.
func TestL155AMissingHostLibraryIsTheMachinesFailureAndNotTheSourcesOutcome(t *testing.T) {
	b := newBox(t)
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	makeCargoWorkspace(b)
	build := "fn main() {\n    eprintln!(\"The system library `gtk+-3.0` required by crate `gdk-sys` was not found.\");\n    std::process::exit(1);\n}\n"

	// Good arm: the same crate with a build script that finds what it needs builds, so the compile really runs.
	b.write("core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n}\n")
	b.commit("a crate whose build script finds what it needs")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the crate with its library present: %d %v", code, reply)
	}

	// Defect arm: the build script reports the system library missing.
	b.write("core/build.rs", build)
	b.commit("a crate whose build script needs a system library the machine lacks")
	code, reply := b.ciJSON("b")
	results, _ := reply["results"].([]any)
	if code != 1 || reply["final"] != "fail" || len(results) != 1 {
		t.Fatalf("the crate with its library missing: %d %v", code, reply)
	}
	result := results[0].(map[string]any)
	step := lastStep(result)
	if !strings.Contains(step["tail"].(string), "was not found") {
		t.Fatalf("the build did not fail for the missing library: %v", step)
	}
	if result["outcome"] != "infrastructure" {
		t.Fatalf("a missing host library is reported as the outcome %q, a failure of the code; it is the machine's (infrastructure)", result["outcome"])
	}
}
