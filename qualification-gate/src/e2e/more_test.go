package e2e_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// From acceptance/test_gate.py (MoreBehaviour), ported 11 December 2026.

func toyServed(t *testing.T) *envBox {
	t.Helper()
	b := newBox(t)
	seedToyRepo(b)
	b.startService("serve")
	return b
}

func queued(t *testing.T, b *envBox) []string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(b.home, "queue"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestMoreOnlyTheTimeCapStopsACheck(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "timeout_s": 1, "cmd": stepCmd("sleep", "30")}}})
	b.commit("a slow check")
	b.startService("serve")
	started := time.Now()
	_, reply := b.runJSON("check")
	checks, _ := classA(reply)
	// The cap is on the check: its own seconds are present and under the 30 s it would sleep. The whole request
	// (admission, Class A) has its own bound, and its wall clock is logged apart.
	whole := time.Since(started)
	t.Logf("the whole request took %s", whole.Round(time.Millisecond))
	if took, ok := checks[0]["seconds"].(float64); !ok || took <= 0 || took >= 15 || checks[0]["status"] != "fail" || checks[0]["timed_out"] != true {
		t.Fatalf("a check past its cap: %v", reply)
	}
	if whole > time.Minute {
		t.Fatalf("a request whose only check is capped at 1 s took %s", whole)
	}
}

func TestMoreARequestWaitingWhenTheServiceRestartsIsStillAnswered(t *testing.T) {
	// coderight job 01796761994642236000-61ee92 (orthic#17): a `--to check` got no answer for its whole 3,600 s
	// and `gate status` said unknown, while the Mac's service ran under a loop that restarts it. A started
	// service deleted every request it found, a waiting one included.
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("sleep", "4")}}})
	b.commit("a check that takes four seconds")
	b.startService("serve")
	started := time.Now()
	asker := exec.Command(b.bin, "run", "--to", "check", "--json", "--timeout", "60")
	asker.Env, asker.Dir = b.envList(), b.repo
	var out bytes.Buffer
	asker.Stdout = &out
	if err := asker.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the request to be waiting", func() bool {
		waiting, _ := filepath.Glob(filepath.Join(b.home, "requests", "*.req.json"))
		return len(waiting) > 0
	})
	time.Sleep(time.Second) // the check is running
	b.stopServices()
	b.startService("serve")
	ended := make(chan error, 1)
	go func() { ended <- asker.Wait() }()
	select {
	case <-ended:
	case <-time.After(90 * time.Second):
		_ = asker.Process.Kill()
		t.Fatal("the asker was never answered")
	}
	var reply map[string]any
	_ = json.Unmarshal(out.Bytes(), &reply)
	if asker.ProcessState.ExitCode() != 0 || reply["status"] != "pass" {
		t.Fatalf("the request that was waiting when the service restarted: %d %s", asker.ProcessState.ExitCode(), out.String())
	}
	if time.Since(started) > 40*time.Second {
		t.Fatalf("the asker waited for its time-out: %s", time.Since(started))
	}
}

func TestMoreABrokerRestartReportsTheInterruptedJobAndKeepsTheQueue(t *testing.T) {
	b := toyServed(t)
	_, reply := b.runJSON("b")
	if len(queued(t, b)) != 2 {
		t.Fatalf("the queue: %v", queued(t, b))
	}
	_ = os.MkdirAll(filepath.Join(b.home, "state", "running"), 0o755)
	_ = os.WriteFile(filepath.Join(b.home, "state", "running", "0000-was-running.json"), []byte(`{"id": "0000-was-running", "workspace": "ws1"}`), 0o644)
	b.startService("broker")
	if code, results := b.waitJobs(reply); code != 0 {
		t.Fatalf("the queued jobs: %v", results)
	}
	if old := resultOf(t, b, "0000-was-running"); old["status"] != "interrupted" {
		t.Fatalf("the job that was running when the broker stopped: %v", old)
	}
}
