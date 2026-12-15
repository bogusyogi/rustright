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

func TestGoFailureReporting(t *testing.T) {
	for _, mode := range []string{"standalone", "mixed", "resident"} {
		mode := mode // newBox calls t.Parallel, and this module uses Go 1.21 loop semantics.
		t.Run(mode, func(t *testing.T) {
			const cmd = "go test -x -count=1 ."
			b, gh := failingGoBox(t, mode != "standalone", false, cmd)
			run, key := b.ciJSON, "results"
			if mode == "resident" {
				if code, _, err := b.gate("standin", "install"); code != 0 {
					t.Fatal(err)
				}
				b.startServices()
				run, key = b.runJSON, "job_results"
			}
			var firstDir string
			for i := 0; i < 2; i++ {
				code, reply := run("ci", "--timeout", "120")
				if code != 1 || reply["status"] != "fail" || mode != "resident" && reply["final"] != "fail" || unexpectedRemoteCall(t, gh) || reply["dispatch"] != nil {
					t.Fatalf("Go failure, run %d: exit %d, %v", i, code, reply)
				}
				if code, out, _ := b.gate("stored", b.repo, "--to", "build", "--workspace", "qa"); code != 1 || !strings.Contains(out, "go-qa") {
					t.Fatalf("failed Go QA admitted: %d %s", code, out)
				}
				rows, _ := reply["go_qa"].([]any)
				if len(rows) != 1 || rows[0].(map[string]any)["status"] != "fail" {
					t.Fatalf("missing failed Go row: %v", reply)
				}
				log, err := os.ReadFile(fmt.Sprint(rows[0].(map[string]any)["log"]))
				_, tail, failed := strings.Cut(string(log), "qa deliberately failed in ")
				dir, _, _ := strings.Cut(tail, "\n")
				if err != nil || !failed || dir == "" || dir == firstDir {
					t.Fatalf("expected a fresh failing QA run in its own copy, previous %q, got %q (%v)", firstDir, dir, err)
				}
				firstDir = dir
				// -count=1 forces both tests to execute. Go 1.27's -x trace must show
				// the compiler's -p for our package only on the first request.
				if compiled := strings.Contains(string(log), " -p example.org/"+filepath.Base(b.tmp)+" "); compiled != (i == 0) {
					t.Fatalf("QA request %d: package compiled = %v, see %v", i+1, compiled, rows[0].(map[string]any)["log"])
				}
				jobs, _ := reply["jobs"].([]any)
				results, _ := reply[key].([]any)
				if len(results) != len(jobs) || (mode != "standalone" && i == 0) != (len(jobs) == 1) {
					t.Fatalf("lost host result or missed cache on run %d: %v", i, reply)
				}
				if len(jobs) == 1 && (results[0].(map[string]any)["job"] != jobs[0].(map[string]any)["job"] || results[0].(map[string]any)["status"] != "pass") {
					t.Fatalf("wrong host result: %v", reply)
				}
			}
			if mode == "standalone" {
				code, out, stderr := b.gate("ci", b.repo, "--to", "b")
				if code != 1 || !strings.Contains(out+stderr, cmd) || !strings.Contains(out+stderr, ".log") {
					t.Fatalf("missing Go command or log: %d %s %s", code, out, stderr)
				}
			}
		})
	}
}

func TestGoVetThenDirectQAAndDispatch(t *testing.T) {
	for _, mode := range []string{"one-shot", "resident"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			b, gh := failingGoBox(t, false, false, "go vet .", "go test -vet=off -count=1 .")
			run := b.ciJSON
			if mode == "resident" {
				if code, _, err := b.gate("standin", "install"); code != 0 {
					t.Fatal(err)
				}
				b.startServices()
				run = b.runJSON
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
			rows, _ := reply["go_qa"].([]any)
			classA, _ := reply["class_a"].(map[string]any)
			if code != 1 || reply["status"] != "fail" || classA["status"] != "pass" || len(rows) != 1 || rows[0].(map[string]any)["cmd"] != "go vet ." ||
				rows[0].(map[string]any)["status"] != "fail" || reply["dispatch"] != nil || unexpectedRemoteCall(t, gh) {
				t.Fatalf("failed admitted vet must prevent later tests and dispatch: %d %v", code, reply)
			}
			vetLog, err := os.ReadFile(fmt.Sprint(rows[0].(map[string]any)["log"]))
			if err != nil || !strings.Contains(string(vetLog), "undefinedCall") {
				t.Fatalf("vet did not diagnose the actual source error: %s %v", vetLog, err)
			}
			b.write("qa/qa_test.go", prelude+"{}\n")
			sha := b.commit("vet and test pass")
			code, reply = run("ci", "--timeout", "120")
			disp, _ := reply["dispatch"].(map[string]any)
			rows, _ = reply["go_qa"].([]any)
			log, err := os.ReadFile(gh)
			if code != 0 || len(jobIDs(reply)) != 0 || len(rows) != 2 || rows[0].(map[string]any)["status"] != "pass" || rows[1].(map[string]any)["status"] != "pass" ||
				disp["status"] != "dispatched" || disp["commit"] != sha || err != nil || strings.Count(string(log), "/dispatches") != 1 ||
				mode == "one-shot" && reply["final"] != "dispatched" {
				t.Fatalf("expected direct QA and one fixture dispatch: %d %v %s %v", code, reply, log, err)
			}
			if code, out, _ := b.gate("stored", b.repo, "--to", "build", "--workspace", "qa"); code != 0 {
				t.Fatalf("completed output-free Go QA lost its admission record: %d %s", code, out)
			}
		})
	}
}

func TestGoTimeoutAfterHost(t *testing.T) {
	b, gh := failingGoBox(t, true, true, "go test -count=1 .")
	code, reply := b.ciJSON("ci", "--timeout", "12")
	results, _ := reply["results"].([]any)
	rows, _ := reply["go_qa"].([]any)
	if code != 4 || reply["final"] != "timeout" || len(results) != 1 || results[0].(map[string]any)["status"] != "pass" ||
		len(rows) != 1 || rows[0].(map[string]any)["status"] != "timeout" || unexpectedRemoteCall(t, gh) || reply["dispatch"] != nil {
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
