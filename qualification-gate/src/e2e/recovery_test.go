package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_gate.py (OwnershipAndRecovery, RealCargo), ported 11 December 2026. Runs on Linux, macOS
// and Windows. What owns a step's processes differs: a process group on POSIX, a Job Object on Windows.

func TestRecoveryABuildOutlivesABrokerThatIsKilledAndNothingRunsTwice(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "2.5"
	b.startServices() // the gate service, then the broker
	_, reply := b.runJSON("b")
	if len(jobIDs(reply)) != 2 {
		t.Fatalf("the request: %v", reply)
	}
	laneState(t, b, "running", "")
	broker := b.procs[1]
	_ = broker.Process.Kill()
	_, _ = broker.Process.Wait()
	b.procs = b.procs[:1]
	_ = os.Remove(filepath.Join(b.home, "state", "broker.alive"))
	b.startService("broker")
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" || results[1]["status"] != "pass" {
		t.Fatalf("the two jobs: %d %v", code, results)
	}
	var labels []string
	for _, s := range b.ledgerEvents("step") {
		labels = append(labels, s["label"].(string))
	}
	sort.Strings(labels)
	if fmt.Sprint(labels) != "[ws1-b ws2-b]" {
		t.Fatalf("a step ran twice, or not at all: %v", labels)
	}
}

func TestRecoveryAKilledRunnerIsCleanedUpAndTheNextJobRuns(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "4"
	b.startServices()
	_, reply := b.runJSON("b")
	first, second := jobIDs(reply)[0], jobIDs(reply)[1]
	state := laneState(t, b, "running", first)
	kill(t, state["runner_pid"])
	result := resultOf(t, b, first)
	reason, _ := result["reason"].(string)
	if result["status"] != "interrupted" {
		t.Fatalf("the job whose runner was killed: %v", result)
	}
	if runtime.GOOS == "windows" {
		// Windows ends the step with its runner: the Job Object closes when the runner dies, so the broker
		// finds nothing left to end. The gate must be using one, and say exactly that the runner stopped.
		if _, out, _ := b.gate("doctor"); reason != "the runner stopped while this job was running" || !strings.Contains(out, "process ownership: job object") {
			t.Fatalf("on Windows: %q\n%s", reason, out)
		}
	} else if !strings.Contains(reason, "left running was ended") {
		t.Fatalf("the reason does not say the step was ended: %q", reason)
	}
	// SIGKILL is delivered asynchronously: allow it a second, far less than the step's own sleep, so a step
	// that was not ended still fails.
	pid := int(state["step_pid"].(float64))
	for deadline := time.Now().Add(time.Second); pidAlive(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the step of the killed runner (pid %d) was left running", pid)
		}
	}
	if code, out, errOut := b.gate("wait", second, "--timeout", "60"); code != 0 {
		t.Fatalf("the next job: %d %s%s", code, out, errOut)
	}
	if got := stepLabels(b); got != "[ws2-b]" {
		t.Fatalf("the steps that ran to their end: %s", got)
	}
}

func TestRecoveryNothingAStepStartsOutlivesTheStep(t *testing.T) {
	b := newBox(t)
	stray := filepath.Join(b.tmp, "stray.pid")
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("check", b.ledger, "ok", "ws/src.txt")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "b": []string{stepCmd("spawn", stray, "120")}}},
	})
	b.commit("a step that leaves a process behind")
	b.startServices()
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); code != 0 {
		t.Fatalf("the job: %v", results)
	}
	raw, err := os.ReadFile(stray)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("the step's child never said which process it is: %v %q", err, raw)
	}
	for deadline := time.Now().Add(3 * time.Second); pidAlive(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("what the step started (pid %d) outlived the step", pid)
		}
	}
}

func TestRecoveryCargoRebuildsOnlyTheCrateThatChanged(t *testing.T) {
	// A two-crate workspace built by real cargo through the gate.
	b, cfg := twoCrates(t, false)
	committed(b, cfg, "workspace")
	b.startServices()
	built := func(extra ...string) (string, string) {
		t.Helper()
		_, reply := b.runJSON("build", extra...)
		code, results := b.waitJobs(reply)
		if reply["status"] != "queued" || code != 0 {
			t.Fatalf("building %v: %v %v", extra, reply, results)
		}
		log, err := os.ReadFile(stepNamed(results[0], "build:1")["log"].(string))
		if err != nil {
			t.Fatal(err)
		}
		said, err := exec.Command(filepath.Join(results[0]["target"].(string), "release", "app"+exeExt)).Output()
		if err != nil {
			t.Fatalf("the binary: %v", err)
		}
		return string(log), strings.TrimSpace(string(said))
	}
	if log, said := built(); !strings.Contains(log, "Compiling core_lib") || !strings.Contains(log, "Compiling app") || said != "2" {
		t.Fatalf("the first build says %q:\n%s", said, log)
	}
	// CHANGED on 5 December (review P0, and the frozen assertion A05): the identical request runs nothing at
	// all, not even cargo.
	if code, reply := b.runJSON("build"); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the identical request: %d %v", code, reply)
	}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 1);\n}\n")
	b.commit("change the app only")
	if log, said := built(); !strings.Contains(log, "Compiling app") || strings.Contains(log, "Compiling core_lib") || said != "3" {
		t.Fatalf("after a change to the app only, the build says %q:\n%s", said, log)
	}
	if exists(filepath.Join(b.repo, "target")) {
		t.Fatal("the build wrote a target folder into the developer's repository")
	}
	first := b.git("rev-list", "--max-parents=0", "HEAD")
	if _, said := built("--commit", first); said != "2" {
		t.Fatalf("the first commit built again says %q", said)
	}
}
