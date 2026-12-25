package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	w1BroadProducer  = "cargo test --release --no-run --tests"
	w1NarrowProducer = "cargo test --release --no-run --test passes"
)

func TestW1RetainedScopeProgram(t *testing.T) {
	switch os.Getenv("CARGO_CRATE_NAME") {
	case "rejects":
		fmt.Println("w1 deliberately failing integration target ran")
		os.Exit(7)
	case "passes":
		fmt.Println("w1 deliberately passing integration target ran")
		os.Exit(0)
	}
}

func TestW1NamedCompileCannotNarrowBroadStage3(t *testing.T) {
	target := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	keep := func(cmd string, names ...string) {
		t.Helper()
		var lines []string
		for _, name := range names {
			b, err := json.Marshal(map[string]any{
				"reason": "compiler-artifact", "package_id": "scope-fixture 0.1.0 (fixture)",
				"manifest_path": filepath.Join(target, "Cargo.toml"), "executable": self,
				"target":  map[string]any{"name": name, "kind": []string{"test"}},
				"profile": map[string]bool{"test": true},
			})
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
		c, ok := parseCargoTest(cmd)
		if !ok {
			t.Fatalf("not a recognized Stage 2 producer: %s", cmd)
		}
		if why := keepTestExes(c, target, target, writeLog(t, strings.Join(lines, "\n")+"\n"), Env{}, func() float64 { return 60 }); why != "" {
			t.Fatal(why)
		}
	}
	run := func(flags string) (int, string) {
		t.Helper()
		log := filepath.Join(t.TempDir(), "stage3.log")
		code, _, timedOut, handled := runTestExes("cargo test --release "+flags+" -- -test.run=TestW1RetainedScopeProgram", target, target, Env{}, log, 60)
		if !handled || timedOut {
			t.Fatalf("Stage 3 %q: handled=%v timeout=%v (must use retained programs)", flags, handled, timedOut)
		}
		return code, readText(log)
	}
	keep(w1BroadProducer, "rejects", "passes")
	keep(w1NarrowProducer, "passes")
	const pass = "w1 deliberately passing integration target ran"
	const fail = "w1 deliberately failing integration target ran"
	if code, log := run("--test passes"); code != 0 || !strings.Contains(log, pass) || strings.Contains(log, fail) {
		t.Fatalf("named passing control: exit %d\n%s", code, log)
	}
	if code, log := run("--tests --no-fail-fast"); code != 101 || !strings.Contains(log, fail) || !strings.Contains(log, pass) {
		t.Errorf("broad Stage 3 must run both programs and reject the fixture: exit %d\n%s", code, log)
	}
}

func TestW1FalseBroadVerdictCannotSurviveWarmReuse(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := newRepo(t)
	repo.write("fixture", "same input for both builds and the test\n")
	sha := repo.commit()
	const broadTest = "cargo test --release --tests"
	ws := &Workspace{ID: "scope", Dir: ".", Reads: []string{"fixture"},
		Build: []Step{{Cmd: w1BroadProducer}, {Cmd: w1NarrowProducer}}, Tests: []Step{{Cmd: broadTest}}}
	plan := func(runner bool) planStep {
		t.Helper()
		steps, err := workspacePlan(repo.dir, sha, &Config{}, ws, "test", runner)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range steps {
			if step.Class == "test" {
				return step
			}
		}
		t.Fatal("no test step planned")
		return planStep{}
	}
	cold := plan(true)
	oldExtra := cold.Extra
	oldExtra.Builds = digestOf([]string{w1BroadProducer + "\x00doctests --locked", w1NarrowProducer})
	// The key recipe of 7aef231, pinned here rather than asking new code to key an old bad pass.
	old := digestOf(struct {
		Schema int         `json:"schema"`
		Kind   string      `json:"kind"`
		ID     string      `json:"id"`
		Cmd    string      `json:"cmd"`
		Inputs [][2]string `json:"inputs"`
		Extra  Extra       `json:"extra"`
	}{5, "test", ws.ID, broadTest, sortedPairs(cold.Inputs), oldExtra})
	cachePut(old, "test", ws.ID, sha, "legacy-scope-fixture", 1, broadTest, cold.Inputs, oldExtra)
	if !cacheGet(old) {
		t.Fatal("legacy witness was not seeded")
	}
	for _, runner := range []bool{true, false} {
		if got := plan(runner); got.Hit || !got.Run {
			t.Errorf("runner=%v reused a legacy broad pass that could omit a failing target: %+v", runner, got)
		}
	}
}
