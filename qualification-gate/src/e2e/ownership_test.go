package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOwnershipDescendantKilledWhenStepEnds(t *testing.T) {
	// Native cross-platform test (Windows Job Objects + Unix process groups), ZERO skips.
	b := newBox(t)
	pidFile := filepath.Join(b.tmp, "descendant.pid")
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("spawn", pidFile, "30")},
		}},
	})
	b.commit("spawn descendant")
	code, reply := b.ciJSON("b")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("spawn step failed: code=%d reply=%v", code, reply)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("descendant never wrote pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid descendant pid %q", string(raw))
	}
	// Give OS a brief moment to finalize process termination after Job Object / process group close.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !pidAlive(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("descendant pid %d outlived its step!", pid)
}

func TestOwnershipKilledRunnerRecoveredAndNextJobRuns(t *testing.T) {
	// Native cross-platform test: kill the runner mid-step, verify broker marks it interrupted and runs the next job.
	b := newBox(t)
	b.write("ws1/src.txt", "1\n")
	b.write("ws2/src.txt", "2\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1", "ws2"}}},
		"workspaces": []map[string]any{
			{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("step", b.ledger, "ws1-b", "src.txt", "20.0")}},
			{"id": "ws2", "dir": "ws2", "reads": []string{"ws2"}, "b": []string{stepCmd("step", b.ledger, "ws2-b", "src.txt", "0.05")}},
		},
	})
	b.commit("killed runner test")
	b.startServices()

	c1, r1 := b.runJSON("b", "--workspace", "ws1")
	if c1 != 0 {
		t.Fatalf("ws1 queue failed: %v", r1)
	}
	ws1Job := r1["jobs"].([]any)[0].(map[string]any)["job"].(string)

	// Wait until runner writes state/running/<job>.json with its runner PID.
	runStatePath := filepath.Join(b.home, "state", "running", ws1Job+".json")
	var runnerPID int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(runStatePath); err == nil {
			var st map[string]any
			if json.Unmarshal(raw, &st) == nil {
				if p, ok := st["runner_pid"].(float64); ok && int(p) > 0 {
					runnerPID = int(p)
					break
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if runnerPID == 0 {
		t.Fatal("runner_pid never appeared in state/running")
	}
	proc, err := os.FindProcess(runnerPID)
	if err != nil {
		t.Fatalf("FindProcess(%d): %v", runnerPID, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("kill runner %d: %v", runnerPID, err)
	}

	// Broker should settle ws1 as interrupted, and ws2 should queue and pass cleanly.
	w1, res1 := b.waitJobs(r1)
	if w1 == 0 || res1[0]["status"] != "interrupted" {
		t.Fatalf("expected interrupted job after killed runner, got w1=%d res=%v", w1, res1)
	}
	c2, r2 := b.runJSON("b", "--workspace", "ws2")
	if c2 != 0 {
		t.Fatalf("ws2 after recovery failed to queue: %v", r2)
	}
	w2, res2 := b.waitJobs(r2)
	if w2 != 0 || res2[0]["status"] != "pass" {
		t.Fatalf("ws2 after recovery did not pass: w2=%d res=%v", w2, res2)
	}
}
