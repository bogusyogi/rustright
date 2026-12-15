//go:build windows

package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ssot2LifecycleAnswers waits until the step has noted n answers of the gate to its asks, and returns them.
func ssot2LifecycleAnswers(t *testing.T, path string, n int) []map[string]any {
	t.Helper()
	var got []map[string]any
	waitFor(t, "the step to have asked", func() bool {
		raw, _ := os.ReadFile(path)
		got = nil
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil {
				got = append(got, m)
			}
		}
		return len(got) >= n
	})
	return got
}

func TestL38WindowsALeaseGivenToAProcessThatEndedIsRefusedWhenItsIdNamesAnotherProcess(t *testing.T) {
	// 25 November: a release counted another process as a running gate because only an id was compared. On Windows
	// a lease names the step's process by its id and its creation time. An asker inside the step's tree is allowed
	// while the creation time is the one the lease names, and refused, with the reason, once the id names a process
	// created at another time (an id Windows gave again). Windows has no process groups to witness it.
	b := newBox(t)
	answers, release := filepath.Join(b.tmp, "answers.jsonl"), b.held(filepath.Join(b.tmp, "between"))
	ask := stepCmd("ask", b.bin, "compile", answers)
	script := ask + " & " + stepCmd("hold", release) + " & " + ask
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{script}}},
	})
	b.commit("a step that asks twice with a hold between")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	if first := ssot2LifecycleAnswers(t, answers, 1)[0]["answer"].(map[string]any); first["allowed"] != true {
		t.Fatalf("the control (an asker in the tree, the lease's creation time unchanged): %v", first)
	}
	leases := ssotLifecycleGlob(filepath.Join(b.home, "leases", "*"))
	if len(leases) != 1 {
		t.Fatalf("the step's lease: %v", leases)
	}
	var lease map[string]any
	raw, _ := os.ReadFile(leases[0])
	if json.Unmarshal(raw, &lease) != nil || lease["root_started"] == nil || lease["root_started"] == "1" {
		t.Fatalf("the lease names no creation time for its process: %s", raw)
	}
	lease["root_started"] = "1" // the id now names a process created at another time
	raw, _ = json.Marshal(lease)
	if err := os.WriteFile(leases[0], raw, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(release)
	second := ssot2LifecycleAnswers(t, answers, 2)[1]["answer"].(map[string]any)
	if second["allowed"] != false || second["reason"] != "the process the lease was given to has ended: its id now names another" {
		t.Fatalf("an id that now names another process kept the lease: %v", second)
	}
	b.waitJobs(reply)
}

func TestL117WindowsAnIdRecordedForADeadRunnersStepThatNamesAnotherLiveProcessIsNeitherEndedNorWaitedFor(t *testing.T) {
	// 9 December: Windows parent tracking could follow a process id that had been given to an unrelated process.
	// Here the runner and the broker of a running job are ended and the record of the job's step is made to name an
	// unrelated live process, as an id given again does. Recovery closes the job as interrupted, ends nothing of that
	// process, is held up by nothing, and the next job runs. The control is a record that names its own step.
	// (Windows will not hand out a chosen id again, so the id is made to name the live process by editing the record,
	// and the walk up the tree is held by proc_windows_test.go.)
	b := newBox(t)
	names := []string{"control", "stranger", "next"}
	holds := map[string]string{}
	for _, name := range names[:2] {
		holds[name] = b.held(filepath.Join(b.tmp, name+"-hold"))
	}
	ssotLifecycleWorkspaces(b, names, holds)
	b.startServices()
	endBroker := func() {
		broker := b.procs[len(b.procs)-1]
		pid := broker.Process.Pid
		_ = broker.Process.Kill()
		_, _ = broker.Process.Wait()
		b.procs = b.procs[:len(b.procs)-1]
		gone(t, float64(pid), "the broker")
	}
	// control: the runner is ended; the job is closed as interrupted and the step it started is gone
	_, reply := b.runJSON("b", "--workspace", "control")
	job := jobIDs(reply)[0]
	state := laneState(t, b, "running", job)
	kill(t, state["runner_pid"])
	if res := resultOf(t, b, job); res["status"] != "interrupted" {
		t.Fatalf("the control (a record naming its own step): %v", res)
	}
	gone(t, state["step_pid"], "the step of the ended runner")
	// the record names a stranger
	other := b.held(filepath.Join(b.tmp, "unrelated"))
	c := exec.Command(testStepBin, "hold", other)
	apart(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killAll(c); _ = c.Process.Kill(); _, _ = c.Process.Wait() })
	stranger := c.Process.Pid
	_, reply = b.runJSON("b", "--workspace", "stranger")
	job = jobIDs(reply)[0]
	state = laneState(t, b, "running", job)
	endBroker()
	kill(t, state["runner_pid"])
	gone(t, state["runner_pid"], "the runner")
	gone(t, state["step_pid"], "the real step")
	state["runner_pid"], state["step_pid"] = float64(stranger), float64(stranger)
	raw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(b.home, "state", "running", job+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	b.startService("broker")
	res := resultOf(t, b, job)
	if res["status"] != "interrupted" || res["outcome"] != "infrastructure" || res["reason"] != "the runner stopped while this job was running" {
		t.Fatalf("the job whose recorded step is now another process: %v", res)
	}
	if !pidAlive(stranger) {
		t.Fatalf("the unrelated process %d was ended because its id was in a dead runner's record", stranger)
	}
	_ = os.Remove(other)
	_, next := b.runJSON("b", "--workspace", "next")
	if code, results := b.waitJobs(next); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the next job beside an unrelated live process: %d %v", code, results)
	}
	for _, name := range names[:2] {
		_ = os.Remove(holds[name])
	}
}
