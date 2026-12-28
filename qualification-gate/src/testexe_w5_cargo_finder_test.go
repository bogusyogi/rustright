package main

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultCargoScopeDoesNotRunUnselectedExamples(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	producer, ok := parseCargoTest("cargo test --release --all-targets --no-run")
	if !ok {
		t.Fatal("producer must be recognized")
	}
	for _, exampleTests := range []bool{false, true} {
		target := t.TempDir()
		lib := true
		if err := writeJSON(testExesFile(target), map[string]testSet{producer.key(): {
			Exes: []testExe{
				{Name: "lib", Kind: "lib", Test: &lib, Exe: self, Dir: ".", Pkg: "passes"},
				{Name: "example", Kind: "example", Test: &exampleTests, Exe: self, Dir: ".", Pkg: "fails"},
			},
		}}); err != nil {
			t.Fatal(err)
		}
		code, log := runW3CargoFixture(t, target, "cargo test --release")
		if !strings.Contains(log, "test number") {
			t.Fatalf("default Cargo scope must run its admitted library: exit %d\n%s", code, log)
		}
		if !exampleTests && (code != 0 || strings.Contains(log, "the shop is shut")) {
			t.Errorf("default Cargo scope ran an example with test=false from an all-targets superset: exit %d\n%s", code, log)
		}
		if exampleTests && (code != 101 || !strings.Contains(log, "the shop is shut")) {
			t.Errorf("default Cargo scope lost the explicitly enabled example: exit %d\n%s", code, log)
		}
	}
}

func TestDeploymentTargetIsPartOfRetainedCargoIdentity(t *testing.T) {
	assignment := func(v string) string {
		return either(runtime.GOOS == "windows", "set MACOSX_DEPLOYMENT_TARGET="+v+"&& ", "MACOSX_DEPLOYMENT_TARGET="+v+" ")
	}
	target := t.TempDir()
	// A test executable built with one deployment target does not qualify another.
	retainW3CargoFixture(t, target, assignment("13.0")+"cargo test --release --test fixture --no-run", "test", "passes")
	if code, log := runW3CargoFixture(t, target, assignment("13.0")+"cargo test --release --test fixture"); code != 0 || !strings.Contains(log, "test number") {
		t.Fatalf("unchanged deployment target lost usable executable: exit %d\n%s", code, log)
	}
	if code, log := runW3CargoFixture(t, target, assignment("14.0")+"cargo test --release --test fixture"); code == 0 || strings.Contains(log, "test number") {
		t.Errorf("a mismatched deployment target was qualified by the old executable: exit %d\n%s", code, log)
	}
}

func TestExplicitLibraryScopeDoesNotPassOnDefaultIntegrationOnlyEvidence(t *testing.T) {
	target := t.TempDir()
	// Cargo defaults can omit library tests when the manifest sets [lib]
	// test=false. Explicit --lib can test that library regardless.
	retainW3CargoFixture(t, target, "cargo test --release --no-run", "test", "passes")
	if code, log := runW3CargoFixture(t, target, "cargo test --release --lib"); code == 0 || strings.Contains(log, "test number") {
		t.Errorf("integration-only evidence certified an explicit library selection: exit %d\n%s", code, log)
	}
	// Exact producer and consumer witness genuine library coverage.
	retainW3CargoFixture(t, target, "cargo test --release --lib --no-run", "lib", "fails")
	if code, log := runW3CargoFixture(t, target, "cargo test --release --lib"); code != 101 || !strings.Contains(log, "the shop is shut") {
		t.Fatalf("explicit library control omitted its failing executable: exit %d\n%s", code, log)
	}
}
