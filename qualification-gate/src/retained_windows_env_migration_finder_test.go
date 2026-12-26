package main

import (
	"runtime"
	"testing"
)

func TestRetainedWindowsEnvironmentDoesNotBorrowLegacyEvidence(t *testing.T) {
	for _, tc := range []struct {
		name             string
		producer, runner bool
	}{
		{"default", false, false},
		{"prefixed-producer", true, false},
		{"prefixed-runtime", false, true},
		{"both-prefixed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			repo := newRepo(t)
			repo.write("fixture", "retained tests")
			sha := repo.commit()
			prefix := either(runtime.GOOS == "windows", "set fixture_value=selected&& ", "fixture_value=selected ")
			producer := either(tc.producer, prefix, "") + "cargo test --release --lib --no-run"
			consumer := either(tc.runner, prefix, "") + "cargo test --release --lib"
			ws := &Workspace{ID: "legacy-env", Dir: ".", Reads: []string{"fixture"}, Build: []Step{{Cmd: producer}}, Tests: []Step{{Cmd: consumer}}}
			plan := func(runner bool) []planStep {
				t.Helper()
				steps, err := workspacePlan(repo.dir, sha, &Config{}, ws, "build", runner)
				if err != nil || len(steps) != 2 || steps[0].Class != "build" || steps[1].Class != "test" {
					t.Fatalf("workspace plan: %+v, %v", steps, err)
				}
				return steps
			}
			cold := plan(false)
			oldProducer := producer + "\x00retained-test-scope\x00doctests --locked"
			oldExtra := cold[1].Extra
			oldExtra.Builds = digestOf([]string{oldProducer})
			oldBuild := cacheKey("build", ws.ID, oldProducer, cold[0].Inputs, cold[0].Extra)
			oldTest := cacheKey("test", ws.ID, consumer+"\x00current-retained-test-scope", cold[1].Inputs, oldExtra)
			cachePut(oldBuild, "build", ws.ID, sha, "legacy-env-producer", 1, "")
			cachePut(oldTest, "test", ws.ID, sha, "legacy-env-runner", 1, "")
			wantBuild := runtime.GOOS != "windows" || !tc.producer
			wantTest := wantBuild && (runtime.GOOS != "windows" || !tc.runner)
			if got := plan(false); got[0].Hit != wantBuild || got[1].Hit != wantTest {
				t.Errorf("legacy stored evidence: build=%t test=%t; want %t/%t", got[0].Hit, got[1].Hit, wantBuild, wantTest)
			}
			if got := plan(true)[1].Hit; got != wantTest {
				t.Errorf("legacy runtime evidence: %t want %t", got, wantTest)
			}
			for _, current := range cold {
				cachePut(current.Key, current.Class, ws.ID, sha, "current-case-proof", 1, "")
			}
			if got := plan(false); !got[0].Hit || !got[1].Hit || !plan(true)[1].Hit {
				t.Error("matching current producer/test evidence was not reusable")
			}
		})
	}
}
