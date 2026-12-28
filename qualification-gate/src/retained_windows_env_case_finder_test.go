package main

import (
	"runtime"
	"strings"
	"testing"
)

func TestRetainedCargoCaseVaryingAssignmentsMatchNativeEnvironment(t *testing.T) {
	env := Env{"GATE_CASE_FIXTURE": "inherited", "GATE_UNRELATED_FIXTURE": "keep"}
	cmd := "gate_case_fixture=first Gate_Case_Fixture=last cargo test --lib"
	if runtime.GOOS == "windows" {
		env["PATH"], env["Path"] = "old", "alias"
		cmd = "set gate_case_fixture=first&& set Gate_Case_Fixture=last&& set Path=chosen&& set cargo_build_target=chosen-target&& cargo test --lib"
	}
	c, ok := parseCargoTest(cmd)
	if !ok {
		t.Fatalf("fixture command was not recognized: %s", cmd)
	}
	effective := env.with(c.vars...)
	want := map[string]string{"GATE_CASE_FIXTURE": "inherited", "gate_case_fixture": "first", "Gate_Case_Fixture": "last"}
	if runtime.GOOS == "windows" {
		want = map[string]string{"GATE_CASE_FIXTURE": "last", "PATH": "chosen", "CARGO_BUILD_TARGET": "chosen-target"}
		if effective["PATH"] != "chosen" || effective["CARGO_BUILD_TARGET"] != "chosen-target" {
			t.Errorf("direct lookup cannot see effective native overrides: %v", effective)
		}
	}
	for _, assignment := range effective.list() {
		name, value, _ := strings.Cut(assignment, "=")
		if name == "GATE_UNRELATED_FIXTURE" {
			if value != "keep" {
				t.Errorf("unrelated input changed: %q", assignment)
			}
			continue
		}
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		if expected, ok := want[name]; !ok || value != expected {
			t.Errorf("retained subprocess gets unexpected or duplicate assignment %q", assignment)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Errorf("retained subprocess lacks effective entries: %v", want)
	}
}
