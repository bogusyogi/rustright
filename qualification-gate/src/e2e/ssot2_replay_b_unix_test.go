//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// L179, the handoff made deterministic. A job moves from the queue to the running lane by writing its running record
// first and then removing its queue record, so that it is never without a file that says where it is. Polling cannot
// be trusted to land in that window; here each half of the handoff is made to fail, by a folder the gate cannot
// write to, for as long as the test likes, and the job's ID is asked for over and over meanwhile.
func TestL179AJobWhoseHandoffCannotBeCompletedIsStillQueuedAndNeverUnknown(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b": []string{stepCmd("step", b.ledger, "one-b", "src.txt", "0")}}},
	})
	b.commit("one workspace")
	b.startService("serve") // no broker yet: the job is accepted and waits in the queue
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	job := jobIDs(reply)[0]
	queueDir, runningDir := filepath.Join(b.home, "queue"), filepath.Join(b.home, "state", "running")
	if err := os.MkdirAll(runningDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(queueDir, 0o755); _ = os.Chmod(runningDir, 0o755) })
	asked := 0
	ask := func(what string, also ...string) {
		t.Helper()
		st := ssotLifecycleJob(t, b, job)
		asked++
		if ok := st["status"] == "queued" || len(also) > 0 && st["status"] == also[0]; !ok || ran(b, "step", "one-b") != 0 {
			t.Fatalf("%s: the accepted job was reported %v (ran %d times)", what, st, ran(b, "step", "one-b"))
		}
		if left, _ := os.ReadDir(runningDir); len(left) != 0 && strings.HasSuffix(left[0].Name(), ".json") && !ssot2ReplayBFileExists(filepath.Join(queueDir, job+".json")) {
			t.Fatalf("%s: the job has a running record and no queue record while its handoff cannot complete: %v", what, left)
		}
	}
	// Half one: the running record cannot be written.
	if err := os.Chmod(runningDir, 0o555); err != nil {
		t.Fatal(err)
	}
	b.startService("broker")
	for begun := time.Now(); time.Since(begun) < 2*time.Second; time.Sleep(40 * time.Millisecond) {
		ask("with the running lane's folder unwritable")
	}
	// Half two: the running record can be written but the queue record cannot be removed.
	if err := os.Chmod(queueDir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runningDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for begun := time.Now(); time.Since(begun) < 2*time.Second; time.Sleep(40 * time.Millisecond) {
		ask("with the queue's folder unwritable", "running") // the record of the lane is there while the queue's is being retried
	}
	if asked < 20 {
		t.Fatalf("the job's ID was asked for only %d times", asked)
	}
	// Control: the handoff can be made, and the job runs and passes.
	if err := os.Chmod(queueDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" || ran(b, "step", "one-b") != 1 {
		t.Fatalf("the job once its handoff could be made: %d %v", code, results)
	}
}

func ssot2ReplayBFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
