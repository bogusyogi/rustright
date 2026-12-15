package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SSOT round 2, lifecycle rows. Every test drives the built gate binary and its two services as processes.

// ssot2LifecycleCancelDuringTrim is the scene of L203 with a real `gate trim` and no simulated lock: trim is
// started on a home with undeletable old jobs, so it holds the workspace retention lock for as long as it retries
// them; a job asked for meanwhile waits for that lock and is cancelled by name; trim lets go; the next request runs.
// It returns the cancelled job's result and what trim said, after checking everything the row requires.
func ssot2LifecycleCancelDuringTrim(t *testing.T) (b *envBox, job string, result map[string]any, trimSaid string) {
	t.Helper()
	b = newBox(t)
	ssotLifecycleWorkspaces(b, []string{"keep", "waiter", "next"}, nil)
	b.startServices()
	_, first := b.runJSON("b", "--workspace", "keep")
	if code, results := b.waitJobs(first); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the earlier job: %d %v", code, results)
	}
	for i := 0; i < 15; i++ { // 15 entries trim cannot remove: it retries each for about a second
		ssot2LifecycleUndeletable(t, filepath.Join(b.home, "jobs", fmt.Sprintf("00000000000000000000-old-%02d", i)))
	}
	trim := exec.Command(b.bin, "trim", "--days", "1")
	trim.Dir, trim.Env = b.repo, b.envList()
	var said bytes.Buffer
	trim.Stdout, trim.Stderr = &said, &said
	if err := trim.Start(); err != nil {
		t.Fatal(err)
	}
	trimEnded := make(chan error, 1)
	go func() { trimEnded <- trim.Wait() }()
	t.Cleanup(func() { _ = trim.Process.Kill() })
	// trim is in its work when the retention lock is held by it
	waitFor(t, "gate trim to hold the workspace retention lock", func() bool {
		release, ok := holdLock(filepath.Join(b.home, "state", "workspace-retention.lock"))
		if ok {
			release()
		}
		return !ok
	})
	_, reply := b.runJSON("b", "--workspace", "waiter")
	job = jobIDs(reply)[0]
	waitFor(t, "the job to be on record as running", func() bool {
		_, err := os.Stat(filepath.Join(b.home, "state", "running", job+".json"))
		return err == nil
	})
	_, nextReply := b.runJSON("b", "--workspace", "next")
	if n := ran(b, "step", "waiter-b"); n != 0 {
		t.Fatalf("the job ran %d steps while trim held the folders", n)
	}
	code, out := ssotLifecycleRun(b, 15*time.Second, "cancel", job)
	if code != 0 || !strings.Contains(out, "cancelled running job") {
		t.Fatalf("the job waiting for a real trim was not released by cancel: %d %s", code, out)
	}
	select {
	case err := <-trimEnded:
		t.Fatalf("gate trim ended (%v) before the cancel was answered, so the cancel was not made during trim: %s", err, said.String())
	default:
	}
	result = resultOf(t, b, job)
	if result["status"] != "cancelled" || result["outcome"] != "cancelled" {
		t.Fatalf("the cancelled waiter's result: %v", result)
	}
	if n := ran(b, "step", "waiter-b"); n != 0 {
		t.Fatalf("the cancelled job ran %d steps", n)
	}
	select {
	case <-trimEnded:
	case <-time.After(60 * time.Second):
		t.Fatalf("gate trim did not end: %s", said.String())
	}
	if !strings.Contains(said.String(), "could not trim") {
		t.Fatalf("trim did not do the work that holds its lock (the control): %q", said.String())
	}
	if code, results := b.waitJobs(nextReply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the next request after trim let go: %d %v", code, results)
	}
	// what the earlier job made is still valid: asked again it is served whole and nothing runs
	if _, again := b.runJSON("b", "--workspace", "keep"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 || ran(b, "step", "keep-b") != 1 {
		t.Fatalf("the earlier job's product was not preserved by a trim that took nothing of it: %v", again)
	}
	// the cancelled commit has no stored pass
	if _, again := b.runJSON("b", "--workspace", "waiter"); again["status"] != "queued" {
		t.Fatalf("the cancelled job was taken for a pass: %v", again)
	} else {
		b.waitJobs(again)
	}
	return b, job, result, said.String()
}

func TestL203ARealTrimRunningWhileARequestWaitsIsStoppedByCancelAndTheNextRequestRuns(t *testing.T) {
	// 14 December: cancellation while a job waited for gate trim left work blocked (issue 28). The round-1 test holds
	// trim's lock by hand; here gate trim runs, for as long as it takes to retry what it cannot remove.
	ssot2LifecycleCancelDuringTrim(t)
}

func TestL214TheGatesOwnReadersOverlapTheRunnersReplacementOfItsRecordWithoutARefusedWriteOrAnUnknownJob(t *testing.T) {
	// 14 December, Windows: a state-file replacement conflicted with readers again (issue 27). The readers here are
	// the gate's own: three loops of `gate status <job>` (a new process each time, which opens the record the way
	// the product does) run while the runner replaces the job's record at each of ten steps. The writer is never
	// refused (the job passes, every step ran once) and no read, at any instant of the replacements, says the live
	// job is unknown. On Windows this is the overlap of the product's reader and the product's replacement.
	b := newBox(t)
	b.write("ws/src.txt", "x\n")
	var steps []string
	for i := 0; i < 10; i++ {
		steps = append(steps, stepCmd("step", b.ledger, fmt.Sprintf("s%02d", i), "src.txt", "0.3"))
	}
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": steps}},
	})
	b.commit("ten steps")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	type seen struct {
		reads   int
		unknown []string
		states  map[string]int
	}
	results := make(chan seen, 3)
	for r := 0; r < 3; r++ {
		go func() {
			s := seen{states: map[string]int{}}
			for {
				code, out, _ := b.gateIn(b.repo, "status", job, "--json")
				var st map[string]any
				if code != 0 || json.Unmarshal([]byte(out), &st) != nil {
					s.unknown = append(s.unknown, "unreadable answer: "+out)
					break
				}
				s.reads++
				// and the whole picture, whose list of running jobs is read from the same record
				if code, all, _ := b.gateIn(b.repo, "status", "--json"); code == 0 && strings.Contains(all, `"_unreadable"`) {
					s.unknown = append(s.unknown, "a live job's record was read as unreadable while the runner replaced its record: "+all)
					break
				}
				status := fmt.Sprint(st["status"])
				s.states[status]++
				if status == "unknown" {
					s.unknown = append(s.unknown, out)
				}
				if status == "pass" || status == "fail" || status == "cancelled" || status == "interrupted" {
					break
				}
			}
			results <- s
		}()
	}
	total, running := 0, 0
	for r := 0; r < 3; r++ {
		s := <-results
		total += s.reads
		running += s.states["running"]
		if len(s.unknown) != 0 {
			t.Fatalf("a live job was read as unknown or unreadable while the runner replaced its record (after %d reads): %v", s.reads, s.unknown[0])
		}
	}
	if total < 30 || running < 10 {
		t.Fatalf("the readers did not overlap the job: %d reads, %d of them while it ran", total, running)
	}
	if res := resultOf(t, b, job); res["status"] != "pass" {
		t.Fatalf("the job whose record was replaced under readers: %v", res)
	}
	for i := 0; i < 10; i++ {
		if n := ran(b, "step", fmt.Sprintf("s%02d", i)); n != 1 {
			t.Fatalf("step s%02d ran %d times", i, n)
		}
	}
}

func TestL20L100AStatusAndANewRequestNeverReadThePastResultsOfAGateWithAThousandOfThem(t *testing.T) {
	// 1 and 2 December: the broker took over 60 s to say it was idle because it read every receipt it had ever
	// written, and a busy broker was read as silent. Observable without a clock of the gate's: every older past job's
	// result here is one that cannot be read (a named pipe with no writer on Unix, a file open with no sharing on
	// Windows, where each try costs a second), so a gate that reads past results to say what is busy cannot answer in
	// the time allowed, and one that asks the lock and the lanes does. The control is the gate asked for one of those
	// very results: it must be held up by it, or the poison proves nothing.
	b, job, release := ssotLifecycleHeld(t)
	defer release()
	// status lists the five newest jobs, so plain past jobs stand between the poisoned ones and the real ones
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("01000000000000000000-plain-%03d", i)
		raw, _ := json.Marshal(map[string]any{"status": "pass", "job": id, "id": id})
		if err := os.MkdirAll(filepath.Join(b.home, "jobs", id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b.home, "jobs", id, "result.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var poisoned []string
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("00000000000000000000-past-%03d", i)
		ssot2LifecyclePoisonResult(t, filepath.Join(b.home, "jobs", id))
		poisoned = append(poisoned, id)
	}
	ssot2LifecyclePoisonBites(t, b, poisoned[0])
	// the busy broker's lock answers; nothing of the 60 past results is opened
	code, out := ssotLifecycleRun(b, 30*time.Second, "status", "--json")
	if code != 0 {
		t.Fatalf("gate status --json did not answer (%d): it reads past results. output: %s", code, out)
	}
	for _, want := range []string{`"gate": true`, `"broker": true`, job} {
		if !strings.Contains(out, want) {
			t.Fatalf("status of a busy gate with past results: missing %q in %s", want, out)
		}
	}
	if code, out = ssotLifecycleRun(b, 30*time.Second, "status"); code != 0 || !strings.Contains(out, "broker: up") {
		t.Fatalf("gate status (text) did not answer or did not say the broker is up (%d): %s", code, out)
	}
	// a new request is admitted behind the busy job, and a check is answered, with those results in the store
	code, out = ssotLifecycleRun(b, 60*time.Second, "run", "--to", "b", "--json", "--workspace", "other")
	var queued map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &queued) != nil || queued["status"] != "queued" || len(jobIDs(queued)) != 1 {
		t.Fatalf("a request made while past results are unreadable was not queued (%d): %s", code, out)
	}
	next := jobIDs(queued)[0]
	if code, out = ssotLifecycleRun(b, 60*time.Second, "run", "--to", "check", "--json"); code != 0 || !strings.Contains(out, `"status": "pass"`) {
		t.Fatalf("a check made while past results are unreadable (%d): %s", code, out)
	}
	// the services have gone round their own loops, and the queue moves when the held job ends
	time.Sleep(1500 * time.Millisecond) // only gives the services' own scans a turn; nothing is judged by it
	release()
	for _, id := range []string{job, next} {
		waitFor(t, "job "+id+" to end", func() bool { return jobResult(b, id) != nil })
		if res := jobResult(b, id); res["status"] != "pass" {
			t.Fatalf("job %s ended %v, want pass: %v", id, res["status"], res)
		}
	}
}
