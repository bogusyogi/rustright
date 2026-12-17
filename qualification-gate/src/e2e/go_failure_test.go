package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func failingGoBox(t *testing.T, host, slow bool, testCmds ...string) (*envBox, string) {
	t.Helper()
	b := newBox(t)
	_, ghLog := b.installMockGH()
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Give this fixture a fresh import path without forcing a cold standard library.
	b.write("qa/go.mod", "module example.org/"+filepath.Base(b.tmp)+"\n\ngo 1.24\n")
	body := `import ("os"; "testing")
func TestFail(t *testing.T) {
    cwd, err := os.Getwd()
    if err != nil { t.Fatal(err) }
    t.Fatal("qa deliberately failed in", cwd)
}
`
	if slow {
		body = `import ("testing"; "time")
func TestSlow(t *testing.T) { time.Sleep(25*time.Second) }
`
	}
	b.write("qa/qa_test.go", "package qa\n"+body)
	qa := map[string]any{"id": "qa", "dir": "qa", "reads": []string{"qa"}, "kind": "go", "toolchain": strings.TrimSpace(string(version)), "tests": testCmds}
	work := []map[string]any{qa}
	if host {
		b.write("host/src.txt", "ok\n")
		work = append(work, map[string]any{"id": "host", "dir": "host", "reads": []string{"host"}, "b": []map[string]any{{"cmd": stepCmd("litter"), "outputs": []string{"bundle.bin"}}}})
		qa["inputs"] = []map[string]string{{"workspace": "host", "output": "bundle.bin"}}
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "check", "cmd": stepCmd("pass"), "kind": "go", "dir": "qa", "reads": []string{"qa"}}}, "workspaces": work, "ci": map[string]any{"workflow": "ci.yml"}})
	b.commit("Go QA failure path")
	return b, ghLog
}

// goResult is the job result of one workspace in a reply, and the report of its step called name.
func goResult(reply map[string]any, key, workspace, name string) (job, step map[string]any) {
	results, _ := reply[key].([]any)
	for _, r := range results {
		if r, _ := r.(map[string]any); r["workspace"] == workspace {
			job = r
			steps, _ := r["steps"].([]any)
			for _, st := range steps {
				if st, _ := st.(map[string]any); st["name"] == name {
					step = st
				}
			}
		}
	}
	return job, step
}

// A Go workspace's tests are ordinary steps: queued, run outside the lane, reported as the job's steps.
func TestGoFailureReporting(t *testing.T) {
	for _, mode := range []string{"standalone", "mixed", "resident"} {
		mode := mode // newBox calls t.Parallel, and this module uses Go 1.21 loop semantics.
		t.Run(mode, func(t *testing.T) {
			const cmd = "go test -x -count=1 ."
			b, gh := failingGoBox(t, mode != "standalone", false, cmd)
			run, key := b.ciJSON, "results"
			if mode == "resident" {
				b.startServices()
				run, key = b.runJSON, "job_results"
			}
			for i := 0; i < 2; i++ {
				code, reply := run("ci", "--timeout", "120")
				if code != 1 || mode != "resident" && reply["final"] != "fail" || unexpectedRemoteCall(t, gh) || reply["dispatch"] != nil {
					t.Fatalf("Go failure, run %d: exit %d, %v", i, code, reply)
				}
				if code, out, _ := b.gate("stored", b.repo, "--to", "build", "--workspace", "qa"); code != 1 || !strings.Contains(out, "test:1") {
					t.Fatalf("failed Go test admitted: %d %s", code, out)
				}
				job, step := goResult(reply, key, "qa", "test:1")
				if job == nil || job["status"] != "fail" || step == nil || step["status"] != "fail" || step["cmd"] != cmd {
					t.Fatalf("missing failed Go test step: %v", reply)
				}
				log, err := os.ReadFile(fmt.Sprint(step["log"]))
				if err != nil || !strings.Contains(string(log), "qa deliberately failed in ") {
					t.Fatalf("the test's own log is missing its failure: %v", err)
				}
				// -count=1 forces the test to execute. Go 1.27's -x trace must show the compiler's -p for our
				// package only on the first request: the Go build cache is shared by the gate's runs.
				if compiled := strings.Contains(string(log), " -p example.org/"+filepath.Base(b.tmp)+" "); compiled != (i == 0) {
					t.Fatalf("QA request %d: package compiled = %v, see %v", i+1, compiled, step["log"])
				}
				jobs, _ := reply["jobs"].([]any)
				results, _ := reply[key].([]any)
				if len(results) != len(jobs) || len(jobs) != 1+either01(mode != "standalone" && i == 0) {
					t.Fatalf("lost a result or missed the cache on run %d: %v", i, reply)
				}
				if host, _ := goResult(reply, key, "host", "b:1"); mode != "standalone" && i == 0 && (host == nil || host["status"] != "pass") {
					t.Fatalf("wrong host result: %v", reply)
				}
			}
			if mode == "standalone" {
				code, out, stderr := b.gate("ci", b.repo, "--to", "b")
				if code != 1 || !strings.Contains(out+stderr, "test:1") || !strings.Contains(out+stderr, ".log") {
					t.Fatalf("missing Go command or log: %d %s %s", code, out, stderr)
				}
			}
		})
	}
}

func either01(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

// A failed vet stops the later test of its job and any dispatch; a Go job takes no compile lane, so a held one
// changes nothing (OD-11).
func TestGoVetThenDirectQAAndDispatch(t *testing.T) {
	for _, mode := range []string{"one-shot", "resident"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			b, gh := failingGoBox(t, false, false, "go vet .", "go test -vet=off -count=1 .")
			run, key := b.ciJSON, "results"
			if mode == "resident" {
				b.startServices()
				run, key = b.runJSON, "job_results"
			}
			// Hold only this box's isolated lane. macOS uses the real user's HOME.
			if runtime.GOOS != "darwin" {
				dir := filepath.Join(b.tmp, "cache", "RustRight")
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				defer hold(t, filepath.Join(dir, "compile-lane.lock"))()
			}
			const prelude = "package qa\nimport \"testing\"\nfunc TestQA(t *testing.T)"
			b.write("qa/qa_test.go", prelude+"{undefinedCall()}\n")
			b.commit("vet must reject undefinedCall")
			code, reply := run("ci", "--timeout", "120")
			classA, _ := reply["class_a"].(map[string]any)
			job, vet := goResult(reply, key, "qa", "test:1")
			_, later := goResult(reply, key, "qa", "test:2")
			if code != 1 || classA["status"] != "pass" || job == nil || job["status"] != "fail" || vet == nil || vet["cmd"] != "go vet ." ||
				vet["status"] != "fail" || later == nil || later["status"] != "not-run" || reply["dispatch"] != nil || unexpectedRemoteCall(t, gh) {
				t.Fatalf("failed vet must prevent later tests and dispatch: %d %v", code, reply)
			}
			vetLog, err := os.ReadFile(fmt.Sprint(vet["log"]))
			if err != nil || !strings.Contains(string(vetLog), "undefinedCall") {
				t.Fatalf("vet did not diagnose the actual source error: %s %v", vetLog, err)
			}
			b.write("qa/qa_test.go", prelude+"{}\n")
			sha := b.commit("vet and test pass")
			code, reply = run("ci", "--timeout", "120")
			disp, _ := reply["dispatch"].(map[string]any)
			job, vet = goResult(reply, key, "qa", "test:1")
			_, test := goResult(reply, key, "qa", "test:2")
			log, err := os.ReadFile(gh)
			if code != 0 || job == nil || job["status"] != "pass" || vet["status"] != "pass" || test["status"] != "pass" ||
				disp["status"] != "dispatched" || disp["commit"] != sha || err != nil || strings.Count(string(log), "/dispatches") != 1 ||
				mode == "one-shot" && reply["final"] != "dispatched" {
				t.Fatalf("expected the Go steps to pass and one fixture dispatch: %d %v %s %v", code, reply, log, err)
			}
			if code, out, _ := b.gate("stored", b.repo, "--to", "build", "--workspace", "qa"); code != 0 {
				t.Fatalf("completed output-free Go tests lost their admission record: %d %s", code, out)
			}
		})
	}
}

// The request's time ends while a Go test is still running: it is ended, and nothing is dispatched.
func TestGoTimeoutAfterHost(t *testing.T) {
	b, gh := failingGoBox(t, true, true, "go test -count=1 .")
	code, reply := b.ciJSON("ci", "--timeout", "12")
	if host, _ := goResult(reply, "results", "host", "b:1"); code != 4 || reply["final"] != "timeout" || host == nil || host["status"] != "pass" ||
		unexpectedRemoteCall(t, gh) || reply["dispatch"] != nil {
		t.Fatalf("Go timeout after completed host: %d %v", code, reply)
	}
}

// Local CI verifies visibility and the exact source before compiling. The
// only permitted calls before a failed local run ends are these two reads.
func unexpectedRemoteCall(t *testing.T, log string) bool {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if !strings.HasPrefix(line, "api repos/example/app") || !(strings.HasSuffix(line, "--jq .private") || strings.HasSuffix(line, "--jq .sha")) || strings.Contains(line, "POST") {
			t.Logf("unexpected remote call %q", line)
			return true
		}
	}
	return false
}
