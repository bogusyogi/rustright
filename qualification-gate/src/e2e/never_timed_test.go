package e2e_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// G16, Gate boss's ruling of 12 December (reviewer O24, 7659011894): work never timed on this machine runs only
// alone, in either order. Queued or running first, nothing is admitted behind it however long it has been there
// and however cheap the request (a time charge alone let a cheap one fit once time had passed); arriving second,
// behind timed work, it is refused. Nothing of a refused request is queued.
func TestNeverTimedWorkRunsOnlyAloneInEitherOrder(t *testing.T) {
	for _, untimedFirst := range []bool{true, false} {
		b := newBox(t)
		for _, stage := range []string{"setup", "b", "build", "test", "package"} {
			b.timed(stage, -1) // a machine with no record of any stage
		}
		hold := b.held(filepath.Join(b.tmp, "hold"))
		b.write("w0/a.txt", "0\n")
		b.write("w1/a.txt", "1\n")
		// A step never timed is estimated by its stage's longest in the repository's other workspaces, so w0's b
		// borrows w1's time; w0's setup, which no workspace has timed, is what it has never been timed for.
		ws := func(id string) map[string]any {
			return map[string]any{"id": id, "dir": id, "reads": []string{id}, "b": []string{stepCmd("hold", hold)}}
		}
		w0 := ws("w0")
		w0["setup"] = []string{stepCmd("pass")}
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"w0"}}},
			"workspaces": []any{w0, ws("w1")}})
		b.commit("two workspaces")
		_, vout, _ := b.gate("verdict-path", b.repo)
		b.timed("b", 60, filepath.Base(filepath.Dir(strings.TrimSpace(vout)))+"/w1/b:1") // w1 has been timed; w0 never
		b.startServices()
		first, second := "w0", "w1"
		if !untimedFirst {
			first, second = "w1", "w0"
		}
		if _, reply := b.runJSON("b", "--workspace", first); reply["status"] != "queued" {
			t.Fatalf("untimed first %v: %s alone: %v", untimedFirst, first, reply)
		}
		jobs := func() int { // queued or started: the first may already run
			q, _ := filepath.Glob(filepath.Join(b.home, "queue", "*.json"))
			j, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "job.json"))
			return len(q) + len(j)
		}
		code, reply := b.runJSON("b", "--workspace", second)
		time.Sleep(2 * time.Second) // a later arrival, the first job still queued or running (it holds)
		want := map[bool]string{true: "never-timed: 1 job(s) of work never timed", false: "never-timed: w0 setup:1 has never been timed"}[untimedFirst]
		if code == 0 || reply["status"] != "refused" || !strings.HasPrefix(fmt.Sprint(reply["error"]), want) || jobs() != 1 {
			t.Fatalf("untimed first %v: %s after %s: %d %v; jobs %d", untimedFirst, second, first, code, reply, jobs())
		}
	}
}

// Fresh resident preflight provisions only prebuilt guards, then refuses an actual Go compile. A harmless
// prebuilt check still passes; Go workspace compilation is reserved for direct QA after preflight.
func TestAGoRepositorysClassARunsOnlyWithGosStandIn(t *testing.T) {
	b := newBox(t)
	b.write("app/go.mod", "module example.com/app\n\ngo 1.24\n")
	b.write("app/main.go", "package main\n\nfunc main() {}\n")
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	goWS := []map[string]any{{"id": "app", "dir": "app", "kind": "go", "toolchain": strings.TrimSpace(string(version)), "reads": []string{"app"}, "tests": []string{"go test ./..."}}}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "vet", "dir": "app", "cmd": "go vet ./...", "reads": []string{"app"}}}, "workspaces": goWS})
	b.commit("a check that runs go")
	b.startServices() // the resident gate: `gate ci` installs the stand-ins in its private home itself
	code, reply := b.runJSON("check")
	if code == 0 || reply["status"] != "class-a-failed" || !strings.Contains(fmt.Sprint(reply), "compiler admission refused") {
		t.Fatalf("fresh resident preflight compiled Go: %d %v", code, reply)
	}
	if !exists(filepath.Join(b.home, "bin", "gate-gotool"+exeExt)) {
		t.Fatal("resident preflight did not provision its Go guard")
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("check", b.ledger, "c1", "app/main.go"), "reads": []string{"app"}}}, "workspaces": goWS})
	b.commit("a Go workspace and a check that runs no go")
	if code, reply = b.runJSON("check"); code != 0 || reply["status"] != "pass" || len(b.ledgerEvents("check")) == 0 {
		t.Fatalf("Class A of a repository with a Go workspace and no stand-in: %d %v", code, reply)
	}
}
