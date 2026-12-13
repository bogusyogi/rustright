package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// RR-4, RR-6 and G12, from acceptance/test_fixes.py (OneAnswer, WaitingNotRefusing), ported 11 December 2026:
// the caller gets one final answer, is told what is wrong with a refused list, is never told to ask twice,
// and a request made while another is in Class A waits and queues.

func TestAnswerGateCIJSONIsOneDocumentGivenWhenEveryJobHasEnded(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	code, out, errOut := b.gate("ci", b.repo, "--to", "build", "--workspace", "ws1", "--json")
	var answer map[string]any
	if err := json.Unmarshal([]byte(out), &answer); err != nil { // one document, nothing before or after it
		t.Fatalf("not one JSON document: %v\n%s%s", err, out, errOut)
	}
	results, _ := answer["results"].([]any)
	jobs, _ := answer["jobs"].([]any)
	if code != 0 || answer["final"] != "pass" || len(results) != 1 || results[0].(map[string]any)["status"] != "pass" ||
		results[0].(map[string]any)["job"] != jobs[0].(map[string]any)["job"] {
		t.Fatalf("the final answer: %d %v", code, answer)
	}
	// a step that fails: the final answer says so, and the exit code agrees
	b.write("ws1/src.txt", "FAILB\n")
	b.commit("fails")
	code, answer = b.ciJSON("build", "--workspace", "ws1")
	results, _ = answer["results"].([]any)
	if code != 1 || answer["final"] != "fail" || len(results) != 1 || results[0].(map[string]any)["status"] != "fail" {
		t.Fatalf("a failing step: %d %v", code, answer)
	}
}

func TestAnswerARefusedListSaysWhatIsWrong(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	cfg := toyConfig(b)
	cfg["workspaces"].([]any)[0].(map[string]any)["b"] = []string{"cargo clippy --workspace"} // not the release profile
	b.writeConfig(cfg)
	b.commit("another profile")
	code, out, errOut := b.gate("ci", b.repo, "--to", "b")
	if code != 2 || !strings.Contains(out, "the step list has problems") || !strings.Contains(strings.SplitN(out, "the step list has problems", 2)[1], "release") {
		t.Fatalf("plain gate ci on a refused list: %d\n%s%s", code, out, errOut)
	}
	code, answer := b.ciJSON("b")
	if problems, _ := answer["problems"].([]any); code != 2 || answer["final"] != "refused" || len(problems) == 0 {
		t.Fatalf("gate ci --json on a refused list: %d %v", code, answer)
	}
}

func TestAnswerARequestThatOutlastsItsAskerIsObservedNotAskedAgain(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	cfg := toyConfig(b)
	cfg["checks"] = append(cfg["checks"].([]map[string]any), map[string]any{"id": "slow", "cmd": stepCmd("sleep", "4")})
	b.writeConfig(cfg)
	b.commit("a slow check")
	b.startServices()
	code, out, errOut := b.gate("run", b.repo, "--to", "check", "--timeout", "2")
	said := out + errOut
	if code != 4 || strings.Contains(said, "again for the result") || !strings.Contains(said, "this request is ") {
		t.Fatalf("a request that outlasts its asker: %d\n%s", code, said)
	}
	request := strings.TrimSpace(strings.SplitN(strings.SplitN(said, "this request is ", 2)[1], ",", 2)[0])
	if out != "" || !strings.HasPrefix(errOut, "gate run --to check: contacting") ||
		!strings.Contains(errOut, "Submitted request "+request+".") ||
		!strings.Contains(errOut, "Request "+request+": waiting for --to check") || !strings.Contains(errOut, " elapsed)") {
		t.Fatalf("missing live progress on stderr for %s: stdout=%q stderr=%q", request, out, errOut)
	}
	status := func() map[string]any {
		var st map[string]any
		_, out, _ := b.gate("status", request, "--json")
		_ = json.Unmarshal([]byte(out), &st)
		return st
	}
	if st := status(); st["status"] != "checking" {
		t.Fatalf("the request, asked about while its checks run: %v", st)
	}
	// asking again meanwhile waits for the first answer and starts nothing a second time
	code, out, errOut = b.gate("run", b.repo, "--to", "check", "--json")
	var again map[string]any
	if err := json.Unmarshal([]byte(out), &again); err != nil || errOut != "" || code != 0 {
		t.Fatalf("JSON run needs a single reply and no progress: exit %d stdout=%q stderr=%q", code, out, errOut)
	}
	if ran := again["class_a"].(map[string]any)["counts"].(map[string]any)["ran"]; again["status"] != "pass" || ran != 0.0 {
		t.Fatalf("asked again meanwhile: %v (ran %v)", again["status"], ran)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if st := status(); st["status"] == "pass" {
			if st["class_a"].(map[string]any)["status"] != "pass" {
				t.Fatalf("the first request's answer: %v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the first request never answered: %v", status())
		}
	}
}

func TestAnswerARequestWriteFailureNeverReportsSubmission(t *testing.T) {
	b := newBox(t)
	// A file in place of the requests directory prevents writing even as root.
	if err := os.WriteFile(filepath.Join(b.home, "requests"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.startService("serve")
	code, out, errOut := b.gate("run", b.repo, "--to", "check")
	if code != 3 || out != "" || !strings.Contains(errOut, "Cannot write gate ping request") ||
		!strings.Contains(errOut, "requests") || strings.Contains(errOut, "Submitted request") {
		t.Fatalf("write failure: exit %d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestAnswerARequestMadeWhileAnotherIsInClassAWaitsAndQueues(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	cfg := toyConfig(b)
	cfg["checks"] = append(cfg["checks"].([]map[string]any), map[string]any{"id": "slow", "cmd": stepCmd("sleep", "2"), "reads": []string{"docs"}})
	b.writeConfig(cfg)
	b.commit("a slow check")
	b.startServices()
	first := exec.Command(b.bin, "run", b.repo, "--to", "build", "--workspace", "ws1", "--json")
	first.Env, first.Dir = b.envList(), b.repo
	answered := make(chan string, 1)
	go func() { out, _ := first.Output(); answered <- string(out) }()
	time.Sleep(800 * time.Millisecond)
	_, second := b.runJSON("build", "--workspace", "ws2")
	var one map[string]any
	select {
	case out := <-answered:
		_ = json.Unmarshal([]byte(out), &one)
	case <-time.After(60 * time.Second):
		t.Fatal("the first request never answered")
	}
	if one["status"] != "queued" || second["status"] != "queued" {
		t.Fatalf("two requests, the second made while the first was in Class A: %v and %v", one["status"], fmt.Sprint(second["status"], second["busy"]))
	}
	b.waitJobs(one)
	b.waitJobs(second)
}
