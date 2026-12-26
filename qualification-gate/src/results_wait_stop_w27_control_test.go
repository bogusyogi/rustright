package main

import (
	"os"
	"testing"
	"time"
)

// This fixture starts at the final receipt boundary, with no commands to run.
// A real temporary Git tree and native repository lock drive the actual writer.
func checkReceiptLockWait(t *testing.T, want string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("seed", "seed")
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	run := &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: "fixture", cfg: &Config{}}
	build, test := resultFile(run.rkey, tree, "build"), resultFile(run.rkey, tree, "test")
	for _, path := range []string{build, test} {
		if err := writeBytes(path, []byte("previous receipt")); err != nil {
			t.Fatal(err)
		}
	}
	lock := &OsLock{path: p("builds", run.rkey, "results.lock")}
	if want == "fail" {
		if err := os.MkdirAll(lock.path, 0o755); err != nil {
			t.Fatal(err)
		}
		was := lockFaultFor
		lockFaultFor = 0
		defer func() { lockFaultFor = was }()
	} else if !lock.acquire() {
		t.Fatal("could not hold fixture receipt lock")
	}
	before := stopping.Swap(false)
	defer stopping.Store(before)
	type reply struct {
		code int
		doc  M
	}
	done := make(chan reply, 1)
	go func() {
		code, doc := run.buildAndTest("build", nil, false)
		done <- reply{code, doc}
	}()
	waiting := false
	for deadline := time.Now().Add(5 * time.Second); want != "fail" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if entries, err := os.ReadDir(lock.path + ".queue"); err == nil && len(entries) != 0 {
			waiting = true
			break
		}
	}
	if waiting && want == "cancelled" {
		stopping.Store(true)
	} else {
		lock.release()
	}
	got := <-done
	lock.release()
	if !waiting && want != "fail" {
		t.Fatal("request did not reach the receipt lock while it was held")
	}
	wantExit := map[string]int{"pass": exitOK, "cancelled": exitFailed, "fail": exitUsage}[want]
	if str(got.doc, "status") != want || got.code != wantExit {
		t.Fatalf("receipt lock terminal result: status=%q exit=%d, want %q/%d", str(got.doc, "status"), got.code, want, wantExit)
	}
	if log := readJSON(p("logs", "builds.jsonl")); str(log, "status") != want {
		t.Fatalf("build history disagrees with answer: %v", log)
	}
	for _, path := range []string{build, test} {
		if want != "pass" && readText(path) != "previous receipt" {
			t.Fatalf("nonpassing terminal result replaced previous receipt %s", path)
		}
		if want == "pass" && str(readJSON(path), "status") != "pass" {
			t.Fatalf("released lock did not admit a passing receipt %s", path)
		}
	}
}

func TestReceiptLockCanWaitAndPublish(t *testing.T) {
	checkReceiptLockWait(t, "pass")
}

func TestReceiptLockHardFaultIsStillAWriteFailure(t *testing.T) {
	checkReceiptLockWait(t, "fail")
}
