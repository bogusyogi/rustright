package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func failingGoBox(t *testing.T, host, slow bool) (*envBox, string) {
	t.Helper()
	b := newBox(t)
	_, ghLog := b.installMockGH()
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.write("qa/go.mod", "module example.org/qa\n\ngo 1.24\n")
	body := `import "testing"
func TestFail(t *testing.T) { t.Fatal("qa deliberately failed") }
`
	if slow {
		body = `import ("testing"; "time")
func TestSlow(t *testing.T) { time.Sleep(25*time.Second) }
`
	}
	b.write("qa/qa_test.go", "package qa\n"+body)
	qa := map[string]any{"id": "qa", "dir": "qa", "reads": []string{"qa"}, "kind": "go", "toolchain": strings.TrimSpace(string(version)), "tests": []string{"go test -count=1 ."}}
	work := []map[string]any{qa}
	if host {
		b.write("host/src.txt", "ok\n")
		work = append(work, map[string]any{"id": "host", "dir": "host", "reads": []string{"host"}, "b": []map[string]any{{"cmd": stepCmd("litter"), "outputs": []string{"bundle.bin"}}}})
		qa["inputs"] = []map[string]string{{"workspace": "host", "output": "bundle.bin"}}
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "vet", "cmd": "go vet ./...", "dir": "qa", "reads": []string{"qa"}}}, "workspaces": work, "ci": map[string]any{"workflow": "ci.yml"}})
	b.commit("Go QA failure path")
	return b, ghLog
}

func TestGoFailureReporting(t *testing.T) {
	for _, mode := range []string{"standalone", "mixed", "resident"} {
		mode := mode // newBox calls t.Parallel, and this module uses Go 1.21 loop semantics.
		t.Run(mode, func(t *testing.T) {
			b, gh := failingGoBox(t, mode != "standalone", false)
			run, key := b.ciJSON, "results"
			if mode == "resident" {
				if code, _, err := b.gate("standin", "install"); code != 0 {
					t.Fatal(err)
				}
				b.startServices()
				run, key = b.runJSON, "job_results"
			}
			for i := 0; i < 2; i++ {
				code, reply := run("ci", "--timeout", "120")
				if code != 1 || reply["status"] != "fail" || mode != "resident" && reply["final"] != "fail" || exists(gh) || reply["dispatch"] != nil {
					t.Fatalf("Go failure, run %d: exit %d, %v", i, code, reply)
				}
				rows, _ := reply["go_qa"].([]any)
				if len(rows) != 1 || rows[0].(map[string]any)["status"] != "fail" {
					t.Fatalf("missing failed Go row: %v", reply)
				}
				log, err := os.ReadFile(fmt.Sprint(rows[0].(map[string]any)["log"]))
				if err != nil || !strings.Contains(string(log), "qa deliberately failed") {
					t.Fatalf("wrong failure: %s (%v)", log, err)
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
				if code != 1 || !strings.Contains(out+stderr, "go test -count=1 .") || !strings.Contains(out+stderr, ".log") {
					t.Fatalf("missing Go command or log: %d %s %s", code, out, stderr)
				}
			}
		})
	}
}

func TestGoTimeoutAfterHost(t *testing.T) {
	b, gh := failingGoBox(t, true, true)
	code, reply := b.ciJSON("ci", "--timeout", "12")
	results, _ := reply["results"].([]any)
	rows, _ := reply["go_qa"].([]any)
	if code != 4 || reply["final"] != "timeout" || len(results) != 1 || results[0].(map[string]any)["status"] != "pass" ||
		len(rows) != 1 || rows[0].(map[string]any)["status"] != "timeout" || exists(gh) || reply["dispatch"] != nil {
		t.Fatalf("Go timeout after completed host: %d %v", code, reply)
	}
}
