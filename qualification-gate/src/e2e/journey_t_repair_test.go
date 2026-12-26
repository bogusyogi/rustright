package e2e_test

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// T2.2 (Adrian's acceptance rows, 22 December 2026): a Go workspace runs `go vet` as well as its tests, and a vet fault fails the
// build. `go test` runs only a subset of the vet checks, so the fault here is one `go test` does not report. Break that turns it red:
// internal/discover/discover.go:548, `[]any{"go vet ./...", ...}` becomes `[]any{"go test -count=1 -timeout=55m ./..."}`.
func TestJourneyT2GoVetRunsAndItsFaultFailsTheBuild(t *testing.T) {
	j := newJourney(t)
	j.placed = true
	version := goToolchain(t)
	name := "example.org/" + filepath.Base(j.tmp)
	j.step("a Go workspace is held to go vet as well as its tests", func(t *testing.T) {
		j.write("go.mod", "module "+name+"\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
		j.write("main.go", "package main\n\nimport \""+name+"/lib\"\n\nfunc main() { println(lib.One()) }\n")
		j.write("lib/lib.go", "package lib\n\nfunc One() int {\n\tx := 1\n\tx = x // a self-assignment: go vet reports it, go test does not\n\treturn x\n}\n")
		j.write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
		j.git("add", "-A")
		j.write(".gate.toml", "[workspace.probe]\ndir = \".\"\nkind = \"go\"\ntoolchain = \""+version+"\"\n")
		contains(t, "the steps of a Go module", j.say(0, "preflight", "--dry-run"), "go vet ./...")
		said := j.say(1, "build", "--workspace", "probe")
		contains(t, "the vet fault fails the workspace", said, "workspace probe: fail", "go vet ./...")
	})
}

// T5 (Adrian's acceptance rows, 22 December 2026): every build prints the time of each step. A step that has no time in the
// output is not named as it ran. Break that turns it red: cli.go:192, `if s, ok := num(step, "seconds"); ok {` becomes
// `if s, ok := num(step, "seconds"); ok && false {`, so no step line carries its time.
func TestJourneyT5EveryStepPrintsItsTime(t *testing.T) {
	j := newJourney(t)
	timed := regexp.MustCompile(`(?m)^\s*pass\s+\S+\s+\d+\.\d s$`)
	j.step("every step of a build prints its time on its own line", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("ws", map[string]any{"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}})))
		j.commit("two passing steps")
		said := j.say(0, "build", "--workspace", "ws")
		if n := len(timed.FindAllString(said, -1)); n < 2 {
			t.Errorf("%d step lines carry their time, want the two steps of the build:\n%s", n, said)
		}
	})
}

// T2.4 (Adrian's acceptance rows, 22 December 2026): a build and a preflight have zero deployment effects. The stand-in `gh` on
// PATH records every call; none may be made. Break that turns it red: stages.go, in the build step after the product is made, runs
// `exec.Command("gh", "release", "list").Run()`.
func TestJourneyT2BuildAndPreflightCauseNoDeployment(t *testing.T) {
	j := newJourney(t)
	binDir, callLog := j.installMockGH()
	j.step("a build and a preflight call no release or deployment tool", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("ws", map[string]any{"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}})))
		j.commit("two passing steps")
		// The stand-in records every call it gets: one of its own proves the record is there, so an empty record below means no call.
		_ = exec.Command(filepath.Join(binDir, "gh"+exeExt), "probe").Run()
		j.say(0, "preflight")
		j.say(0, "build", "--workspace", "ws")
		calls := readOr(callLog)
		if !strings.Contains(calls, "probe\n") {
			t.Fatalf("the gh stand-in's record does not show its own probe: %q", calls)
		}
		if rest := strings.ReplaceAll(calls, "probe\n", ""); rest != "" {
			t.Errorf("a build or a preflight called a deployment tool:\n%s", rest)
		}
	})
}
