package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 6 December, from acceptance/test_fixes.py (OverWhenTheRunnerHasLetGo, AStateFileThatCouldNotBeRemoved), ported
// 11 December 2026. A job is over when its result is there AND its runner has let go; and a record a live
// runner could not remove is not a dead runner. These tests do not wait for the unlucky moment: they hold one of
// the job's locks, or its record, themselves.

// inTests is the one job, once its tests are running. Only the folder is listed: opening the marker on Windows
// would itself keep the runner from removing it.
func inTests(t *testing.T, b *envBox) string {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		entries, _ := os.ReadDir(filepath.Join(b.home, "state", "testing"))
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				return strings.TrimSuffix(e.Name(), ".json")
			}
		}
	}
	t.Fatal("no job reached its tests")
	return ""
}

func hold(t *testing.T, path string) func() {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if release, ok := holdLock(path); ok {
			return release
		}
		if time.Now().After(deadline) {
			t.Fatalf("could not take %s", path)
		}
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited a minute for %s", what)
		}
	}
}

func nothingLeft(t *testing.T, b *envBox, job string) {
	t.Helper()
	for _, folder := range []string{"queue", "state/running", "state/testing"} {
		if left, _ := os.ReadDir(filepath.Join(b.home, filepath.FromSlash(folder))); len(left) != 0 {
			t.Fatalf("%s is not empty: %v", folder, left)
		}
	}
	for _, name := range []string{"run.lock", "tests.lock"} {
		release, ok := holdLock(filepath.Join(b.home, "jobs", job, name))
		if !ok {
			t.Fatalf("%s of the finished job is still held", name)
		}
		release()
	}
}

func servedWhole(t *testing.T, reply map[string]any) {
	t.Helper()
	if reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || fmt.Sprint(reply["cached"]) != "[ws]" {
		t.Fatalf("the same request again, at once: %v", reply)
	}
}

func TestLetGoGateCIAnswersOnlyWhenItsRunnerHasLetGo(t *testing.T) {
	b := newBox(t)
	withATest(b, "one", "1.5")
	first := exec.Command(b.bin, "ci", b.repo, "--to", "b", "--workspace", "ws", "--json")
	first.Env, first.Dir = b.envList(), b.repo
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- first.Wait() }()
	job := inTests(t, b)
	release := hold(t, filepath.Join(b.home, "jobs", job, "run.lock")) // the runner gave it back for the tests
	result := filepath.Join(b.home, "jobs", job, "result.json")
	waitFor(t, "the job's result", func() bool { _, err := os.Stat(result); return err == nil })
	select {
	case <-ended:
		release()
		t.Fatal("gate ci answered while a lock of its job was still held")
	case <-time.After(1500 * time.Millisecond): // many times the gate's own look every 0.1 s
	}
	release()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("gate ci: %v", err)
		}
	case <-time.After(60 * time.Second):
		_ = first.Process.Kill()
		t.Fatal("gate ci never answered after the lock was let go")
	}
	if res := jobResult(b, job); res == nil || res["status"] != "pass" {
		t.Fatalf("the job: %v", res)
	}
	nothingLeft(t, b, job)
	// What the sample workspace does: the same request again, at once.
	code, reply := b.ciJSON("b", "--workspace", "ws")
	if code != 0 {
		t.Fatalf("asked again at once: %d %v", code, reply)
	}
	servedWhole(t, reply)
	if n := len(b.ledgerEvents("test")); n != 1 {
		t.Fatalf("the tests ran %d times", n)
	}
}

func TestLetGoGateWaitAnswersOnlyWhenTheRunnerHasLetGo(t *testing.T) {
	b := newBox(t)
	withATest(b, "one", "1.5")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := inTests(t, b)
	if reply["status"] != "queued" || jobIDs(reply)[0] != job {
		t.Fatalf("the request: %v, in tests: %s", reply, job)
	}
	release := hold(t, filepath.Join(b.home, "jobs", job, "run.lock"))
	waitFor(t, "the job's result", func() bool { return jobResult(b, job) != nil })
	code, out, errOut := b.gate("wait", job, "--timeout", "2")
	if code != 4 || !strings.Contains(out+errOut, "still waiting on: "+job) { // the result is there; the job is not over
		release()
		t.Fatalf("gate wait while a lock of the job is held: %d %s%s", code, out, errOut)
	}
	release()
	if code, out, errOut = b.gate("wait", job, "--timeout", "30"); code != 0 {
		t.Fatalf("gate wait after the lock was let go: %d %s%s", code, out, errOut)
	}
	nothingLeft(t, b, job)
	_, again := b.runJSON("b", "--workspace", "ws") // asked again at once: not "busy"
	servedWhole(t, again)
}

// recordHeldOrPutBack starts a job whose tests run long enough for the broker to look many times, lets disturb
// act on the runner's record in state/running while the tests run, and holds that the job passes and was never
// called interrupted.
func recordHeldOrPutBack(t *testing.T, disturb func(t *testing.T, b *envBox, job, record string, enterTests func())) {
	b := newBox(t)
	// Hold each real child until the observer sees it. A 50 ms compile
	// could finish between two reads of the running lane.
	building := b.held(filepath.Join(b.tmp, "building"))
	testing := b.held(filepath.Join(b.tmp, "testing"))
	b.write("ws/src.txt", "one")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("hold", building)}, "tests": []string{stepCmd("hold", testing)}}},
	})
	b.commit("synchronize both lanes")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	disturb(t, b, job, filepath.Join(b.home, "state", "running", job+".json"), func() {
		if err := os.Remove(building); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.Remove(testing); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := b.gate("wait", job, "--timeout", "60"); code != 0 {
		t.Fatalf("the job did not pass: %d %s%s", code, out, errOut)
	}
	if res := jobResult(b, job); res == nil || res["status"] != "pass" {
		t.Fatalf("the job: %v", res)
	}
	if log, _ := os.ReadFile(filepath.Join(b.home, "logs", "broker.log")); strings.Contains(string(log), "interrupted") {
		t.Fatalf("the broker called a live job interrupted:\n%s", log)
	}
	nothingLeft(t, b, job)
}

func TestLetGoARecordLeftBehindByALiveRunnerIsNotADeadRunner(t *testing.T) {
	// Every system: the record is put back, as if its removal had failed.
	recordHeldOrPutBack(t, func(t *testing.T, b *envBox, job, record string, enterTests func()) {
		state := laneState(t, b, "running", job) // as the runner last wrote it
		_ = state
		text, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		enterTests()
		if inTests(t, b) != job {
			t.Fatal("another job is in tests")
		}
		if err := os.WriteFile(record, text, 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond) // the broker looks every 0.3 s
		if res := jobResult(b, job); res != nil {
			t.Fatalf("a job whose tests are running was given a result: %v", res)
		}
		if _, err := os.Stat(record); err == nil {
			t.Fatal("the broker left the stale record in place")
		}
	})
}

func TestLetGoARecordSomeoneHasOpenIsNotADeadRunner(t *testing.T) {
	// Windows is where this bites: the record is held open, as by a reader, across the moment the runner removes it.
	recordHeldOrPutBack(t, func(t *testing.T, b *envBox, job, record string, enterTests func()) {
		laneState(t, b, "running", job) // the runner has written all it will
		var closeIt func()
		waitFor(t, "the record to be opened", func() bool {
			c, ok := openAsAReader(record)
			closeIt = c
			return ok
		})
		defer closeIt()
		enterTests()
		if inTests(t, b) != job {
			t.Fatal("another job is in tests")
		}
		time.Sleep(1500 * time.Millisecond)
		if res := jobResult(b, job); res != nil {
			t.Fatalf("a job whose tests are running was given a result: %v", res)
		}
	})
}
