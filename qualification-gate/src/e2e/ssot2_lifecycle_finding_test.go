//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestL203FindingACancelledWaiterIsToldItWaitedForTheWorkspaceRetentionLock(t *testing.T) {
	// The waiting job ended because the cancel reached it at the retention lock, before any step: its reason must
	// say that. broker.go's takeJobLock returns "cancelled by name while it waited for the workspace retention lock",
	// and runJob then overwrites it with "cancelled by name while it was running; the step in progress was stopped",
	// which says a step ran and was stopped, and none did.
	_, job, result, _ := ssot2LifecycleCancelDuringTrim(t)
	reason := fmt.Sprint(result["reason"])
	if !strings.Contains(reason, "waited for the workspace retention lock") {
		t.Fatalf("FINDING L203: job %s was cancelled while it waited for gate trim's lock before any step, and its reason says %q, not that it waited for the workspace retention lock", job, reason)
	}
}

// ssot2LifecycleNumber is the first numeric field of a result whose name has the word in it, and whether there is one.
func ssot2LifecycleNumber(result map[string]any, word string) (string, float64, bool) {
	for key, v := range result {
		if n, ok := v.(float64); ok && strings.Contains(strings.ToLower(key), word) {
			return key, n, true
		}
	}
	return "", 0, false
}

func ssot2LifecycleKeys(result map[string]any) string {
	var keys []string
	for key := range result {
		keys = append(keys, key)
	}
	return strings.Join(keys, ",")
}

func TestL98FindingACancelledRunRecordsWhoAskedForTheCancel(t *testing.T) {
	// 1 December: runs were left with no end and no record of who stopped them (the Pulse chat's stop of a run after
	// 73 minutes was reported only at the next start). The asker of `gate cancel` is a process the gate can see: its
	// id must be in the job's durable record, the result or the cancel request, so that who stopped a run is known.
	b, job, release := ssotLifecycleHeld(t)
	defer release()
	canceller := exec.Command(b.bin, "cancel", job)
	canceller.Dir, canceller.Env = b.repo, b.envList()
	if err := canceller.Start(); err != nil {
		t.Fatal(err)
	}
	asker := canceller.Process.Pid
	if err := canceller.Wait(); err != nil {
		t.Fatalf("gate cancel: %v", err)
	}
	res := resultOf(t, b, job)
	if res["status"] != "cancelled" {
		t.Fatalf("the cancelled job: %v", res)
	}
	raw, _ := json.Marshal(res)
	cancelFile, _ := os.ReadFile(filepath.Join(b.home, "jobs", job, "cancel"))
	if !strings.Contains(string(raw)+string(cancelFile), fmt.Sprint(asker)) {
		t.Fatalf("FINDING L98: job %s was cancelled by process %d (gate cancel) and nothing of its durable record says who asked: result fields %s, cancel file %q", job, asker, ssot2LifecycleKeys(res), cancelFile)
	}
}

func TestL96FindingAJobsResultSeparatesItsNecessaryQueueWaitFromReadyButIdleTime(t *testing.T) {
	// 2 December: gaps between broker jobs (11.6, 3.1, 126.8 s ...) were judged against a 2.0 s limit with no way to
	// tell a wait the lane made necessary from time a job was ready and nothing ran. A job queued behind a held one
	// for longer than a second must come back with its queue wait and its ready-but-idle time as separate numbers.
	b, job, release := ssotLifecycleHeld(t)
	_, after := b.runJSON("b", "--workspace", "other")
	next := jobIDs(after)[0]
	time.Sleep(1500 * time.Millisecond) // the job is queued behind the held one: that wait is necessary
	release()
	for _, id := range []string{job, next} {
		waitFor(t, "job "+id+" to end", func() bool { return jobResult(b, id) != nil })
	}
	res := jobResult(b, next)
	if res["status"] != "pass" {
		t.Fatalf("the job that waited: %v", res)
	}
	qk, queued, hasQueue := ssot2LifecycleNumber(res, "queue")
	ik, idle, hasIdle := ssot2LifecycleNumber(res, "idle")
	if !hasQueue || !hasIdle || queued < 1 || idle < 0 {
		t.Fatalf("FINDING L96: job %s waited 1.5 s or more in the queue and its result has queue wait %s=%v (%v) and idle time %s=%v (%v); result fields: %s", next, qk, queued, hasQueue, ik, idle, hasIdle, ssot2LifecycleKeys(res))
	}
}

func TestL112FindingAJobCancelledWhileQueuedCarriesHowLongItWaited(t *testing.T) {
	// 3 December: ten of eleven calls waited 6 min 13 s behind one compile, were cancelled while queued, and the
	// measurement read their queue as 0 because a job cancelled while queued has no queue duration. The result of
	// such a job must say how long it was queued.
	b, _, release := ssotLifecycleHeld(t)
	defer release()
	_, after := b.runJSON("b", "--workspace", "other")
	queued := jobIDs(after)[0]
	time.Sleep(1500 * time.Millisecond)
	if code, out := ssotLifecycleRun(b, 20*time.Second, "cancel", queued); code != 0 || !strings.Contains(out, "cancelled queued job") {
		t.Fatalf("cancel of a queued job: %d %s", code, out)
	}
	res := jobResult(b, queued)
	if res == nil || res["status"] != "cancelled" {
		t.Fatalf("the job cancelled in the queue: %v", res)
	}
	if k, v, ok := ssot2LifecycleNumber(res, "queue"); !ok || v < 1 {
		t.Fatalf("FINDING L112: job %s waited 1.5 s or more in the queue before it was cancelled, and its result has no queue duration (%s=%v, found %v); result fields: %s", queued, k, v, ok, ssot2LifecycleKeys(res))
	}
}
