package main

import (
	"runtime"
	"testing"
)

func TestExplicitRustcCannotBorrowLegacyRetainedCompilerProof(t *testing.T) {
	for _, mode := range []string{"undeclared", "declared", "inline"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			t.Setenv("RUSTC", "selected-compiler")
			repo := newRepo(t)
			repo.write("fixture", "retained tests")
			sha := repo.commit()
			build, test := "cargo test --release --lib --no-run", "cargo test --release --lib"
			var env []string
			switch mode {
			case "declared":
				env = []string{"RUSTC"}
			case "inline":
				build = either(runtime.GOOS == "windows", "set RUSTC=selected-compiler&& ", "RUSTC=selected-compiler ") + build
			}
			ws := &Workspace{ID: "legacy-rustc", Dir: ".", Reads: []string{"fixture"}, Build: []Step{{Cmd: build}}, Tests: []Step{{Cmd: test}}}
			plan := func(runner bool) []planStep {
				t.Helper()
				steps, err := workspacePlan(repo.dir, sha, &Config{Env: env}, ws, "build", runner)
				if err != nil || len(steps) != 2 || steps[0].Class != "build" || steps[1].Class != "test" {
					t.Fatalf("workspace plan: %+v, %v", steps, err)
				}
				return steps
			}
			cold := plan(false)
			beforeBuild := build + "\x00retained-test-scope\x00doctests --locked"
			oldTestExtra := cold[1].Extra
			oldTestExtra.Builds = digestOf([]string{beforeBuild})
			oldBuildKey := cacheKey("build", ws.ID, beforeBuild, cold[0].Inputs, cold[0].Extra)
			oldTestKey := cacheKey("test", ws.ID, test+"\x00current-retained-test-scope", cold[1].Inputs, oldTestExtra)
			cachePut(oldBuildKey, "build", ws.ID, sha, "legacy-libdir", 1, "")
			cachePut(oldTestKey, "test", ws.ID, sha, "legacy-test-verdict", 1, "")
			if !cacheGet(oldBuildKey) || !cacheGet(oldTestKey) {
				t.Fatal("legacy proof fixture was not seeded")
			}
			want := mode == "undeclared"
			if steps := plan(false); steps[0].Hit != want || steps[1].Hit != want {
				t.Errorf("legacy retained build/test: hit=%v/%v want=%v", steps[0].Hit, steps[1].Hit, want)
			}
			if got := plan(true)[1].Hit; got != want {
				t.Errorf("legacy running verdict: hit=%v want=%v", got, want)
			}
			for _, current := range cold {
				cachePut(current.Key, current.Class, ws.ID, sha, "current-retained-proof", 1, "")
			}
			if steps := plan(false); !steps[0].Hit || !steps[1].Hit || !plan(true)[1].Hit {
				t.Error("matching current retained evidence was not reused")
			}
		})
	}
}
