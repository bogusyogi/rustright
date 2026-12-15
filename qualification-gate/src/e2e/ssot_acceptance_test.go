package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The owner is the OS lock, even when the status marker cannot be parsed.
// Keep real work in flight across the corruption and observe the queued successor.
func TestCorruptHeartbeatWithLiveOwner(t *testing.T) {
	b, first, release := ssotLifecycleHeld(t)
	defer release()
	for _, name := range []string{"broker", "gate"} {
		path := filepath.Join(b.home, "state", name+".alive")
		if raw, err := os.ReadFile(path); err != nil || len(raw) == 0 {
			t.Fatalf("no original heartbeat: %v", err)
		}
		if err := os.WriteFile(path, []byte("{bad json"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	status := ssotLifecycleStatus(t, b)
	if status["gate"] != true || status["broker"] != true {
		t.Fatalf("lost a live owner: %v", status)
	}
	code, queued := b.runJSON("b", "--workspace", "other")
	if code != 0 || queued["status"] != "queued" || len(jobIDs(queued)) != 1 {
		t.Fatalf("successor was not queued: %v", queued)
	}
	if jobResult(b, first) != nil || jobResult(b, jobIDs(queued)[0]) != nil {
		t.Fatal("owner or successor finished under the hold")
	}
	release()
	if code, results := b.waitJobs(queued); code != 0 || len(results) != 1 || results[0]["status"] != "pass" || len(b.ledgerEvents("step")) != 1 {
		t.Fatalf("successor did not run once: %v", results)
	}
}

// Expose an authentic returned ID while withholding its queue record, before
// starting a broker. The same observer must see the fault, then resolve the
// very same ID after persistence is restored. Never invent an accepted ID.
func TestQueueObserverDetectsMissingPersistence(t *testing.T) {
	b := newBox(t)
	ssotLifecycleWorkspaces(b, []string{"ws"}, nil)
	b.startService("serve")
	code, reply := b.runJSON("b")
	if code != 0 || reply["status"] != "queued" || len(jobIDs(reply)) != 1 {
		t.Fatalf("no job: %v", reply)
	}
	id := jobIDs(reply)[0]
	where := func() string { _, out, errOut := b.gate("status", id); return strings.ToLower(out + errOut) }
	if text := where(); !strings.Contains(text, "queued") || strings.Contains(text, "unknown") {
		t.Fatal(text)
	}
	record := filepath.Join(b.home, "queue", id+".json")
	paused := filepath.Join(b.tmp, "not-persisted.json")
	if err := os.Rename(record, paused); err != nil {
		t.Fatal(err)
	}
	if text := where(); !strings.Contains(text, "unknown") {
		t.Fatalf("observer missed the visibility gap: %q", text)
	}
	if err := os.Rename(paused, record); err != nil {
		t.Fatal(err)
	}
	if text := where(); !strings.Contains(text, "queued") || strings.Contains(text, "unknown") {
		t.Fatal(text)
	}
	b.startService("broker")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" || len(b.ledgerEvents("step")) != 1 {
		t.Fatalf("resumed job: %v", results)
	}
}

func TestGitObserverDetectsPerFileLookup(t *testing.T) {
	_, perFile := ssotCompileGitWork(t, 4, true)
	if len(perFile) != 1 || !strings.Contains(perFile[0], "ls-tree HEAD -- data/file-000.txt") {
		t.Fatalf("missed real extra Git process: %v", perFile)
	}
	t.Log(perFile[0])
}
