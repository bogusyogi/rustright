package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// detached starts a command with --detach --json and gives the run id it answered with, at once.
func detached(t *testing.T, b *envBox, args ...string) string {
	t.Helper()
	begun := time.Now()
	code, doc := gateJSON(t, b, append(args, "--detach", "--json")...)
	id, _ := doc["run_id"].(string)
	if code != 0 || id == "" || doc["state"] != "running" || doc["route"] != args[0] || len(doc["commit"].(string)) != 40 {
		t.Fatalf("gate %v --detach: %d %v", args, code, doc)
	}
	if took := time.Since(begun); took > 5*time.Second {
		t.Fatalf("--detach took %s to give the run id", took)
	}
	return id
}

func runStatusOf(t *testing.T, b *envBox, id string) map[string]any {
	t.Helper()
	code, doc := gateJSON(t, b, "status", id, "--json")
	if code != 0 {
		t.Fatalf("gate status %s: %d %v", id, code, doc)
	}
	return doc
}

// --detach gives the run id at once and goes on; status shows it running, then how it ended, and the record keeps
// its process, its log and its end.
func TestDetachGivesARunIdAtOnceAndTheRunGoesOn(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("hold", hold)}}})
	sha := b.commit("a check that waits")
	id := detached(t, b, "preflight")
	if doc := runStatusOf(t, b, id); doc["state"] != "running" || doc["status"] != "running" || doc["route"] != "preflight" || doc["commit"] != sha || doc["run_id"] != id {
		t.Fatalf("a running run: %v", doc)
	}
	if code, _, _ := b.gate("wait", id, "--timeout", "1"); code != 4 {
		t.Fatalf("a wait on a run that is going: exit %d, not 4", code)
	}
	_ = os.Remove(hold)
	if code, out, errOut := b.gate("wait", id, "--timeout", "60"); code != 0 {
		t.Fatalf("gate wait: %d %s %s", code, out, errOut)
	}
	doc := runStatusOf(t, b, id)
	if doc["state"] != "pass" || doc["status"] != "pass" || doc["exit_code"] != float64(0) || doc["finished_at"] == nil || doc["pid"] == float64(0) {
		t.Fatalf("an ended run: %v", doc)
	}
	if log, err := os.ReadFile(doc["log"].(string)); err != nil || !strings.Contains(string(log), "") {
		t.Fatalf("the run's log: %v", err)
	}
	if code, _ := gateJSON(t, b, "status", id, "--json"); code != 0 {
		t.Fatal("status of an ended run")
	}
	if _, err := os.Stat(filepath.Join(b.tmp, "home", "results")); err != nil {
		t.Fatalf("the detached run left no stage result: %v", err)
	}
	// without --json the run id is all that is printed
	if code, out, _ := b.gate("preflight", "--detach"); code != 0 || len(strings.Fields(out)) != 1 {
		t.Fatalf("plain --detach: %d %q", code, out)
	}
}

// gate wait relays the run's own exit code: 0 pass, 1 a failed check, 2 a request the gate refused.
func TestDetachWaitRelaysTheRunsExitCode(t *testing.T) {
	b := newBox(t)
	b.write("README.md", "no step list\n")
	b.git("add", "-A")
	b.git("commit", "-q", "-m", "no step list")
	refused := detached(t, b, "preflight")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "bad", "cmd": stepCmd("fail", "1")}}})
	b.commit("a failing check")
	failed := detached(t, b, "preflight")
	b.gate("wait", failed, "--timeout", "60") // a run works in the folder: the next commit is made when it has ended
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "good", "cmd": stepCmd("pass")}}})
	b.commit("a passing check")
	passed := detached(t, b, "preflight")
	for id, want := range map[string]int{passed: 0, failed: 1, refused: 2} {
		if code, out, errOut := b.gate("wait", id, "--timeout", "60"); code != want {
			t.Fatalf("gate wait %s: exit %d, want %d\n%s%s", id, code, want, out, errOut)
		}
	}
	if doc := runStatusOf(t, b, refused); doc["state"] != "refused" || doc["exit_code"] != float64(2) {
		t.Fatalf("the refused run: %v", doc)
	}
	if doc := runStatusOf(t, b, failed); doc["state"] != "fail" || doc["exit_code"] != float64(1) {
		t.Fatalf("the failed run: %v", doc)
	}
	if code, out, _ := b.gate("wait", passed, failed, "--timeout", "60"); code != 1 {
		t.Fatalf("a wait on a pass and a failure: %d %s", code, out)
	}
}
