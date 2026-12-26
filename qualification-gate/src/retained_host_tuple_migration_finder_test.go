package main

import (
	"runtime"
	"testing"
)

func TestRetainedHostTupleDoesNotBorrowLegacyRuntimeLookup(t *testing.T) {
	for _, mode := range []string{"default", "inherited-but-filtered", "declared-but-filtered", "literal", "inline-environment"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			repo := newRepo(t)
			repo.write("fixture", "retained tests")
			sha := repo.commit()
			producer, consumer := "cargo test --release --lib --no-run", "cargo test --release --lib"
			var declared []string
			switch mode {
			case "inherited-but-filtered", "declared-but-filtered":
				t.Setenv("CARGO_BUILD_TARGET", "host-tuple")
				if mode == "declared-but-filtered" {
					declared = []string{"CARGO_BUILD_TARGET"}
				}
				if got, exists := stepEnv(declared)["CARGO_BUILD_TARGET"]; exists {
					t.Fatalf("caller injected a Gate-owned target: %q", got)
				}
			case "literal":
				producer += " --target=host-tuple"
				consumer += " --target=host-tuple"
			case "inline-environment":
				prefix := either(runtime.GOOS == "windows", "set CARGO_BUILD_TARGET=host-tuple&& ", "CARGO_BUILD_TARGET=host-tuple ")
				producer, consumer = prefix+producer, prefix+consumer
			}
			ws := &Workspace{ID: "legacy-host-library", Dir: ".", Reads: []string{"fixture"}, Build: []Step{{Cmd: producer}}, Tests: []Step{{Cmd: consumer}}}
			plan := func(runner bool) []planStep {
				t.Helper()
				steps, err := workspacePlan(repo.dir, sha, &Config{Env: declared}, ws, "build", runner)
				if err != nil || len(steps) != 2 || steps[0].Class != "build" || steps[1].Class != "test" {
					t.Fatalf("workspace plan: %+v, %v", steps, err)
				}
				return steps
			}
			cold := plan(false)
			winOverlay := runtime.GOOS == "windows" && mode == "inline-environment"
			beforeBuild := producer + either(winOverlay, "\x00retained-native-env", "") + "\x00retained-test-scope\x00doctests --locked"
			extra := cold[1].Extra
			extra.Builds = digestOf([]string{beforeBuild})
			oldBuild := cacheKey("build", ws.ID, beforeBuild, cold[0].Inputs, cold[0].Extra)
			oldTest := cacheKey("test", ws.ID, consumer+either(winOverlay, "\x00retained-native-env", "")+"\x00current-retained-test-scope", cold[1].Inputs, extra)
			cachePut(oldBuild, "build", ws.ID, sha, "legacy-libdir", 1, "")
			cachePut(oldTest, "test", ws.ID, sha, "legacy-test-verdict", 1, "")
			if !cacheGet(oldBuild) || !cacheGet(oldTest) {
				t.Fatal("legacy keys did not seed evidence")
			}
			wantOld := mode != "literal" && mode != "inline-environment"
			if got := plan(false); got[0].Hit != wantOld || got[1].Hit != wantOld || plan(true)[1].Hit != wantOld {
				t.Errorf("legacy evidence has unexpected admission: build=%v test=%v want=%v", got[0].Hit, got[1].Hit, wantOld)
			}
			for _, current := range cold {
				cachePut(current.Key, current.Class, ws.ID, sha, "current-runtime-proof", 1, "")
			}
			if got := plan(false); !got[0].Hit || !got[1].Hit || !plan(true)[1].Hit {
				t.Error("matching current evidence did not remain reusable")
			}
		})
	}
}
