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

	record := coreLibRecord(t, b)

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
	emptyRecord(t, record)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}

	// The same commit asked again.
	rebuiltAndTested(t, b, second, record)
}

// A build step that does not pass after Cargo has stopped (a compiler killed for its memory, a step that fails after
// its compile) leaves the same unfinished unit as a killed runner. The next job's tests still run.
func TestAfterABuildStepFailsInTheMiddleOfItsCompileTheNextJobsTestsStillRun(t *testing.T) {
	b, cfg := twoCrates(t, true)
	ok := filepath.Join(t.TempDir(), "ok")
	if err := os.WriteFile(ok, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainWorkspace(cfg)["b"] = []any{"cargo test --workspace --locked --release --no-run && " + stepCmd("needs", ok)}
	mainWorkspace(cfg)["build"] = []any{}
	mainWorkspace(cfg)["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two());\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(core_lib::two(), 2);\n}\n")
	b.write("app/notes.txt", "one\n")
	first := committed(b, cfg, "a program with a test of its library")
	b.startServices()
	if result := runTo(t, b, "b", first); result["status"] != "pass" || stepNamed(result, "test:1")["status"] != "pass" {
		t.Fatalf("the first build and its tests: %v", result)
	}
	record := coreLibRecord(t, b)

	// The second commit's build step fails once its Cargo has ended, as one whose compiler was stopped does.
	if err := os.Remove(ok); err != nil {
		t.Fatal(err)
	}
	b.write("app/notes.txt", "two\n")
	second := b.commit("a note changed, no source")
	if result := runTo(t, b, "b", second); result["status"] == "pass" || stepNamed(result, "b:1")["status"] != "fail" {
		t.Fatalf("a build step that does not pass: %v", result)
	}
	emptyRecord(t, record)
	if err := os.WriteFile(ok, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The next commit.
	b.write("app/notes.txt", "three\n")
	rebuiltAndTested(t, b, b.commit("another note"), record)
}

// A workspace setup step that does not pass ends its job before the build step, and says, as a failed build step
// does, that a Cargo may have stopped unfinished. The next job's tests still run.
func TestAfterASetupStepFailsTheNextJobsTestsStillRun(t *testing.T) {
	b, cfg := twoCrates(t, true)
	ok := filepath.Join(t.TempDir(), "ok")
	if err := os.WriteFile(ok, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainWorkspace(cfg)["setup"] = []map[string]any{{"cmd": stepCmd("needs", ok), "reads": []string{"app/notes.txt"}}}
	mainWorkspace(cfg)["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	mainWorkspace(cfg)["build"] = []any{}
	mainWorkspace(cfg)["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two());\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(core_lib::two(), 2);\n}\n")
	b.write("app/notes.txt", "one\n")
	first := committed(b, cfg, "a program with a test of its library")
	b.startServices()
	if result := runTo(t, b, "b", first); result["status"] != "pass" || stepNamed(result, "test:1")["status"] != "pass" {
		t.Fatalf("the first build and its tests: %v", result)
	}
	record := coreLibRecord(t, b)

	if err := os.Remove(ok); err != nil {
		t.Fatal(err)
	}
	b.write("app/notes.txt", "two\n")
	if result := runTo(t, b, "b", b.commit("a note changed, no source")); result["status"] == "pass" {
		t.Fatalf("a setup step that does not pass: %v", result)
	}
	emptyRecord(t, record)
	if err := os.WriteFile(ok, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.write("app/notes.txt", "three\n")
	rebuiltAndTested(t, b, b.commit("another note"), record)
}

// A runner killed while a job's tests run is settled by the next runner, which says that a Cargo may have stopped
// unfinished. The next job's tests still run.
func TestAfterARunnerIsKilledWhileItsTestsRunTheNextJobsTestsStillRun(t *testing.T) {
	b, cfg := twoCrates(t, true)
	hold := filepath.Join(t.TempDir(), "hold")
	mainWorkspace(cfg)["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	mainWorkspace(cfg)["build"] = []any{}
	mainWorkspace(cfg)["tests"] = []any{stepCmd("hold", hold) + " && cargo test --workspace --locked --release --lib --bins --tests"}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two());\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(core_lib::two(), 2);\n}\n")
	b.write("app/notes.txt", "one\n")
	first := committed(b, cfg, "a program with a test of its library")
	b.write("app/notes.txt", "two\n")
	second := b.commit("a note changed, no source")
	b.startServices()
	if result := runTo(t, b, "b", first); result["status"] != "pass" || stepNamed(result, "test:1")["status"] != "pass" {
		t.Fatalf("the first build and its tests: %v", result)
	}
	record := coreLibRecord(t, b)

	if err := os.WriteFile(hold, []byte("held\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, reply := b.runJSON("b", "--commit", second)
	jobs := jobIDs(reply)
	if reply["status"] != "queued" || len(jobs) != 1 {
		t.Fatalf("the second commit: %v", reply)
	}
	marker := laneState(t, b, "testing", jobs[0])
	kill(t, marker["runner_pid"])
	if res := resultOf(t, b, jobs[0]); res["status"] != "interrupted" {
		t.Fatalf("a job whose runner was killed while its tests ran: %v", res)
	}
	gone(t, marker["step_pid"], "the tests the killed runner had started")
	emptyRecord(t, record)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	b.write("app/notes.txt", "three\n")
	rebuiltAndTested(t, b, b.commit("another note"), record)
}

// coreLibRecord is the library's record in Cargo's working folder: the unit whose output is the library itself.
func coreLibRecord(t *testing.T, b *envBox) string {
	t.Helper()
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
	return records[0]
}

// emptyRecord leaves the library as a Cargo stopped between its compile and its record leaves it.
func emptyRecord(t *testing.T, record string) {
	t.Helper()
	if was, err := os.ReadFile(record); err != nil || len(was) == 0 {
		t.Fatalf("the library's record before it is emptied: %q %v", was, err)
	}
	if err := os.WriteFile(record, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// rebuiltAndTested asks for a commit after a stopped Cargo: its build compiles again what was left unfinished, and
// its tests run without compiling anything.
func rebuiltAndTested(t *testing.T, b *envBox, sha, record string) {
	t.Helper()
	result := runTo(t, b, "b", sha)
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
	if again, err := os.ReadFile(record); err != nil || len(again) == 0 {
		t.Fatalf("the library is not recorded again after the job: %q %v", again, err)
	}
}
