package e2e_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// A resolver-3 cohort can lint successfully and still fail its production
// compile. Cargo's one request must preserve that failure and blocked
// dependents; it must not retry the unaffected member as a second build.
func TestJourneyGCA18FailedProductionCompileStaysOneRequest(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	bad, good, top := j.ownCrate("compile_bad"), j.ownCrate("compile_good"), j.ownCrate("compile_top")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"bad\", \"good\", \"top\"]\n"+release)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	j.write("rust-toolchain.toml", pin)

	j.write("bad/Cargo.toml", crate(bad))
	j.write("good/Cargo.toml", crate(good))
	j.write("top/Cargo.toml", crate(top, bad+" = { path = \"../bad\" }"))
	j.write("bad/src/lib.rs", "#![allow(unexpected_cfgs)]\n#[cfg(not(clippy))]\ncompile_error!(\"GC-A18 production compile sentinel\");\npub fn value() -> u32 {\n    1\n}\n")
	j.write("good/src/lib.rs", "pub fn value() -> u32 {\n    1\n}\n")
	j.write("top/src/lib.rs", "pub fn value() -> u32 {\n    "+bad+"::value()\n}\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	doc := j.ask(1, "build", "--workspace", bad, "--workspace", good, "--workspace", top)

	var builds, lints []string
	for _, line := range strings.Split(readText(t, calls), "\n") {
		if _, args, ok := strings.Cut(line, "|build "); ok {
			builds = append(builds, args)
		}
		if _, args, ok := strings.Cut(line, "|clippy "); ok {
			lints = append(lints, args)
		}
	}
	if len(lints) != 1 || !strings.Contains(lints[0], "-p "+bad+" ") || !strings.Contains(lints[0], "-p "+good+" ") || !strings.Contains(lints[0], "-p "+top+" ") {
		t.Fatalf("GC-A18: lint did not run once for all members: %v", lints)
	}
	if len(builds) != 1 || !strings.Contains(builds[0], "-p "+bad+" ") || !strings.Contains(builds[0], "-p "+good+" ") || !strings.Contains(builds[0], "-p "+top+" ") {
		t.Fatalf("GC-A18: failed production compile was retried or split: %v", builds)
	}
	badSteps, _ := at(doc, "build", "workspaces", bad, "steps").([]any)
	badDiagnostic, topBlocked := false, false
	for _, step := range badSteps {
		tail, _ := at(step, "tail").(string)
		if at(step, "status") == "fail" && !strings.Contains(tail, "blocked:") && strings.Contains(tail, "GC-A18 production compile sentinel") {
			badDiagnostic = true
		}
	}
	topSteps, _ := at(doc, "build", "workspaces", top, "steps").([]any)
	for _, step := range topSteps {
		tail, _ := at(step, "tail").(string)
		topBlocked = topBlocked || at(step, "status") != "pass" && strings.Contains(tail, "blocked")
	}
	if !badDiagnostic || !topBlocked || at(doc, "build", "status") == "pass" || at(doc, "status") == "pass" {
		t.Fatalf("GC-A18: failure was not retained: bad=%v top=%v doc=%v", badSteps, topSteps, doc)
	}
}

// Test compilation has the same no-retry contract. The sentinel is disabled
// for Clippy, so the failure is reached only by the Stage 2 --no-run compile.
func TestJourneyGCA18FailedTestCompileStaysOneRequest(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	bad, good, top := j.ownCrate("test_bad"), j.ownCrate("test_good"), j.ownCrate("test_top")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"bad\", \"good\", \"top\"]\n"+release)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	j.write("rust-toolchain.toml", pin)

	j.write("bad/Cargo.toml", crate(bad))
	j.write("good/Cargo.toml", crate(good))
	j.write("top/Cargo.toml", crate(top, bad+" = { path = \"../bad\" }"))
	j.write("bad/src/lib.rs", "#![allow(unexpected_cfgs)]\n#[cfg(all(test, not(clippy)))]\ncompile_error!(\"GC-A18 test compile sentinel\");\npub fn value() -> u32 {\n    1\n}\n")
	j.write("good/src/lib.rs", "pub fn value() -> u32 {\n    1\n}\n\n#[test]\nfn works() {\n    assert_eq!(value(), 1);\n}\n")
	j.write("top/src/lib.rs", "pub fn value() -> u32 {\n    "+bad+"::value()\n}\n\n#[test]\nfn works() {\n    assert_eq!(value(), 1);\n}\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	doc := j.ask(1, "build", "--workspace", bad, "--workspace", good, "--workspace", top)
	var tests []string
	for _, line := range strings.Split(readText(t, calls), "\n") {
		if _, args, ok := strings.Cut(line, "|test "); ok && strings.Contains(args, "--no-run") {
			tests = append(tests, args)
		}
	}
	if len(tests) != 1 || !strings.Contains(tests[0], "-p "+bad+" ") || !strings.Contains(tests[0], "-p "+good+" ") || !strings.Contains(tests[0], "-p "+top+" ") {
		t.Fatalf("GC-A18: failed test compile was retried or split: %v", tests)
	}
	steps := fmt.Sprint(at(doc, "build", "workspaces", bad, "steps"))
	diagnostic := false
	ownSteps, _ := at(doc, "build", "workspaces", bad, "steps").([]any)
	for _, step := range ownSteps {
		tail, _ := at(step, "tail").(string)
		if at(step, "status") == "fail" && !strings.Contains(tail, "blocked:") && strings.Contains(tail, "GC-A18 test compile sentinel") {
			diagnostic = true
		}
	}
	status := at(doc, "build", "workspaces", bad, "status")
	if !diagnostic || status != "fail" || at(doc, "build", "status") == "pass" || at(doc, "status") == "pass" {
		logs, _ := filepath.Glob(filepath.Join(j.home, "jobs", "*", "cohort-*.log"))
		for _, file := range logs {
			raw := readText(t, file)
			if !strings.Contains(raw, " --no-run") {
				continue
			}
			t.Logf("GC-A18 compile evidence: json=%t bad=%t sentinel=%t diagnostic=%t messages=%d blocked=%t",
				strings.Contains(raw, "--message-format=json"), strings.Contains(raw, bad),
				strings.Contains(raw, "GC-A18 test compile sentinel"), strings.Contains(raw, "compiler-message"),
				strings.Count(raw, "compiler-message"), strings.Contains(steps, "dependency failed"))
			for _, line := range strings.Split(raw, "\n") {
				if strings.HasPrefix(line, "error:") || strings.HasPrefix(line, "$ cargo test ") {
					t.Logf("GC-A18 stage: %s", line)
				}
			}
		}
		t.Fatalf("GC-A18: test compile diagnostic=%t blocked=%t member=%v build=%v aggregate=%v steps=%s",
			diagnostic, strings.Contains(steps, "blocked"), status, at(doc, "build", "status"), at(doc, "status"), steps)
	}
}
