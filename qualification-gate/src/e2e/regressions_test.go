package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The reviewer's regression cases, from acceptance/test_review_regressions.py (ported 11 December 2026: the owner,
// "I asked python tests to be replaced by go").

// builtToy is the toy repository built once through the services, and the target folder of ws1.
func builtToy(t *testing.T) (*envBox, string) {
	t.Helper()
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	code, reply := b.runJSON("build")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("first build: %d %v", code, reply)
	}
	wcode, results := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("first build did not pass: %v", results)
	}
	for _, r := range results {
		if r["workspace"] == "ws1" {
			return b, r["target"].(string)
		}
	}
	t.Fatalf("no job for ws1: %v", results)
	return nil, ""
}

func TestRegressionASwallowedCompilerRefusalFailsClassA(t *testing.T) {
	b := newBox(t)
	b.write("code.txt", "ok\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "swallow", "cmd": stepCmd("swallow")}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	b.commit("a check that compiles and hides the refusal")
	if code, _, errOut := b.gate("standin", "install"); code != 0 {
		t.Skipf("the stand-in cannot be built here (no rustc): %s", errOut)
	}
	b.startServices()
	for round := 0; round < 2; round++ { // and again: the failure is not stored as a pass
		code, reply := b.runJSON("build")
		jobs, _ := reply["jobs"].([]any)
		if code != 1 || reply["status"] != "class-a-failed" || len(jobs) != 0 {
			t.Fatalf("a check that swallowed a refused compile: %d %v", code, reply)
		}
		checks, _ := classA(reply)
		if tail, _ := checks[0]["tail"].(string); !strings.Contains(tail, "compiler admission refused") {
			t.Fatalf("the check's failure does not say a compile was refused: %q", tail)
		}
	}
}

func TestRegressionGateCIStartsNoServices(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	code, reply := b.ciJSON("build", "--workspace", "ws1")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("gate ci: %d %v", code, reply)
	}
	for _, name := range []string{"gate.alive", "broker.alive"} {
		if _, err := os.Stat(filepath.Join(b.home, "state", name)); err == nil {
			t.Fatalf("gate ci left %s: it started a service", name)
		}
	}
	if len(b.ledgerEvents("step")) == 0 {
		t.Fatal("gate ci ran no step")
	}
}

func TestRegressionADeletedProgramIsBuiltAgain(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	makeCargoWorkspace(b)
	run := func(why string) string {
		t.Helper()
		code, reply := b.ciJSON("build")
		if code != 0 || reply["final"] != "pass" {
			t.Fatalf("%s: %d %v", why, code, reply)
		}
		results, _ := reply["results"].([]any)
		if len(results) == 0 {
			return ""
		}
		return results[0].(map[string]any)["target"].(string)
	}
	program := filepath.Join(run("the first build"), "release", "app"+exeExt)
	says := func() string {
		out, err := exec.Command(program).Output()
		if err != nil {
			t.Fatalf("the program Cargo built: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if says() != "3" {
		t.Fatalf("the program says %q", says())
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if run("after its program was deleted") == "" {
		t.Fatal("a deleted program was answered from what was stored: nothing was built")
	}
	if says() != "3" {
		t.Fatalf("the program built again says %q", says())
	}
}
