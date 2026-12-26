package main

import (
	"os"
	"strings"
	"testing"
)

func TestReleasedCargoVerdictCannotStandInForNativePathEvidence(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	alias := strings.ToLower(libraryVariable)
	// On Windows this alias is PATH. Keep Git & the real toolchain reachable.
	t.Setenv(alias, "declared"+string(os.PathListSeparator)+os.Getenv(alias))
	repo := newRepo(t)
	repo.write("fixture", "retained tests")
	sha := repo.commit()
	const producer = "cargo test --release --no-run --lib"
	const consumer = "cargo test --release --lib"
	ws := &Workspace{ID: "release-runtime", Dir: ".", Reads: []string{"fixture"}, Build: []Step{{Cmd: producer}}, Tests: []Step{{Cmd: consumer}}}
	plan := func(runner bool) []planStep {
		t.Helper()
		steps, err := workspacePlan(repo.dir, sha, &Config{Env: []string{alias}}, ws, "build", runner)
		if err != nil || len(steps) != 2 || steps[0].Class != "build" || steps[1].Class != "test" {
			t.Fatalf("workspace plan: %+v, %v", steps, err)
		}
		return steps
	}
	cold := plan(false)
	// Published 0.6.39 retained producer proof did not include the later scope marker.
	oldProducer := producer + "\x00doctests --locked"
	oldTestExtra := cold[1].Extra
	oldTestExtra.Builds = digestOf([]string{oldProducer})
	oldBuild := cacheKey("build", ws.ID, oldProducer, cold[0].Inputs, cold[0].Extra)
	oldTest := cacheKey("test", ws.ID, consumer, cold[1].Inputs, oldTestExtra)
	cachePut(oldBuild, "build", ws.ID, sha, "published-0639-producer", 1, "")
	cachePut(oldTest, "test", ws.ID, sha, "published-0639-test", 1, "")
	if !cacheGet(oldBuild) || !cacheGet(oldTest) {
		t.Fatal("published-key cache fixture did not seed correctly")
	}
	if got := plan(false); got[0].Hit || got[1].Hit || plan(true)[1].Hit {
		t.Error("published older evidence was reused under changed retained runtime semantics")
	}
	for _, step := range cold {
		cachePut(step.Key, step.Class, ws.ID, sha, "current-scope-proof", 1, "")
	}
	if got := plan(false); !got[0].Hit || !got[1].Hit || !plan(true)[1].Hit {
		t.Error("current native-path evidence was made needlessly cold")
	}
}
