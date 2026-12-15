package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a stopped Cargo leaves, found by the lab on 15 December 2026 (seed 2: "edit l1_a, its runner killed in the
// middle of the build, then asked again"). Cargo empties a unit's record before it compiles the unit and writes it
// again once the compile has ended. Stopped after a library's compile has written its files and before Cargo has
// recorded it, it leaves that library built, with an empty record, and older than what was built from it. The next
// Cargo compiles the library again but judges what is built from it by the files as they were: the tests' programs
// stay as they are, now older than the library. The test step then had to compile them, the gate refused it, and the
// job for a commit with nothing wrong in it ended as a failure of the code.
//
// The job is stopped here as the lab stops it, by killing its runner in the middle of a step. Where a kill lands
// inside Cargo is chance, so what Cargo leaves when it lands in that gap is made by hand: the library's record emptied.
func TestAfterARunnerIsKilledInTheMiddleOfABuildTheNextJobsTestsStillRun(t *testing.T) {
	b, cfg := twoCrates(t, true)
	hold := filepath.Join(t.TempDir(), "hold")
	mainWorkspace(cfg)["b"] = []any{"cargo test --workspace --locked --release --no-run && " + stepCmd("hold", hold)}
	mainWorkspace(cfg)["build"] = []any{}
	mainWorkspace(cfg)["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two());\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(core_lib::two(), 2);\n}\n")
	b.write("app/notes.txt", "one\n")
	first := committed(b, cfg, "a program with a test of its library")
	b.write("app/notes.txt", "two\n")
	second := b.commit("a note changed, no source")
	b.startServices()
	if result := runTo(t, b, "b", first); result["status"] != "pass" || stepNamed(result, "test:1")["status"] != "pass" {
		t.Fatalf("the first build and its tests: %v", result)
	}

	// The library's record in Cargo's working folder: the unit whose output is the library itself.
	var records []string
	units, _ := filepath.Glob(filepath.Join(b.buildDir(), "release", "build", "core_lib", "*"))
	for _, unit := range units {
		if built, _ := filepath.Glob(filepath.Join(unit, "out", "*.rlib")); len(built) == 1 {
			records = append(records, filepath.Join(unit, "fingerprint", "lib-core_lib"))
		}
	}
	if len(records) != 1 {
		t.Fatalf("expected one built library core_lib in Cargo's working folder, found %v among %v", records, units)
	}

	// The second commit's build, stopped in the middle: its runner killed while the step still runs.
	if err := os.WriteFile(hold, []byte("held\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, reply := b.runJSON("b", "--commit", second)
	jobs := jobIDs(reply)
	if reply["status"] != "queued" || len(jobs) != 1 {
		t.Fatalf("the second commit: %v", reply)
	}
	state := laneState(t, b, "running", jobs[0])
	log := filepath.Join(b.home, "jobs", jobs[0], "01-b-1.log")
	waitFor(t, "Cargo to finish inside the held step", func() bool {
		text, _ := os.ReadFile(log)
		return strings.Contains(string(text), "Finished `release` profile")
	})
	kill(t, state["runner_pid"])
	if res := resultOf(t, b, jobs[0]); res["status"] != "interrupted" {
		t.Fatalf("a job whose runner was killed in the middle of a step: %v", res)
	}
	gone(t, state["step_pid"], "the step the killed runner had started")
	if was, err := os.ReadFile(records[0]); err != nil || len(was) == 0 {
		t.Fatalf("the library's record before it is emptied: %q %v", was, err)
	}
	if err := os.WriteFile(records[0], nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}

	// The same commit asked again.
	result := runTo(t, b, "b", second)
	built, test := stepNamed(result, "b:1"), stepNamed(result, "test:1")
	if built == nil || test == nil {
		t.Fatalf("the job after the killed one: %v", result)
	}
	if tail, _ := test["tail"].(string); strings.Contains(tail, "tried to compile") {
		t.Fatalf("the tests had to compile what the build step left stale, and the job ended %v (%v): %s", result["status"], result["outcome"], tail)
	}
	if result["status"] != "pass" || built["status"] != "pass" || test["status"] != "pass" {
		t.Fatalf("the job after the killed one: %v", result)
	}
	compiled, _ := os.ReadFile(built["log"].(string))
	for _, crate := range []string{"Compiling core_lib", "Compiling app"} {
		if !strings.Contains(string(compiled), crate) {
			t.Fatalf("the build step did not compile what the killed one left unfinished (%s):\n%s", crate, compiled)
		}
	}
	if ran, _ := os.ReadFile(test["log"].(string)); !strings.Contains(string(ran), "test is_two ... ok") {
		t.Fatalf("the test step passed without running the program's test:\n%s", ran)
	}
	if again, err := os.ReadFile(records[0]); err != nil || len(again) == 0 {
		t.Fatalf("the library is not recorded again after the job: %q %v", again, err)
	}
}
