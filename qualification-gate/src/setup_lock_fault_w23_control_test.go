package main

import (
	"os"
	"path/filepath"
	"testing"
)

func setupLockFixture(t *testing.T) (string, string, func(func() float64) ([]M, bool)) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	previous := lockFaultFor
	lockFaultFor = 0 // classify the first durable native error in this controlled fixture
	t.Cleanup(func() { lockFaultFor = previous })
	r := newRepo(t)
	r.write(".gitignore", "/generated.txt\n")
	r.write("input", "selected input")
	sha := r.commit()
	root, logs := t.TempDir(), t.TempDir()
	marks := filepath.Join(root, "marks")
	steps := []Step{{Cmd: "echo setup-ran>generated.txt", Reads: []string{"input"}, Outputs: []string{"generated.txt"}}}
	return filepath.Join(root, "setup.lock"), filepath.Join(r.dir, "generated.txt"), func(left func() float64) ([]M, bool) {
		return setupRun(r.dir, sha, steps, r.dir, marks, stepEnv(nil), logs, left, "checks", Context{})
	}
}

func TestSetupWaitsForAnActuallyHeldLockThenRuns(t *testing.T) {
	name, product, run := setupLockFixture(t)
	lock := &OsLock{path: name}
	if !lock.acquire() {
		t.Fatalf("fixture could not hold a native lock: %v", lock.err)
	}
	defer lock.release()
	polls := 0
	rows, ok := run(func() float64 {
		polls++
		if polls == 1 {
			lock.release()
		}
		return 30
	})
	if !ok || len(rows) != 1 || rows[0]["status"] != "pass" || polls < 2 || readText(product) == "" {
		t.Fatalf("valid held lock did not wait and proceed: rows=%v polls=%d product=%q", rows, polls, readText(product))
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("live-lock implementation changed the lock path unexpectedly: %v", err)
	}
}
