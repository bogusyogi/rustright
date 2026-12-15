//go:build !windows

package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestL38L117AnIdRecordedForADeadRunnersStepThatNamesAnotherProcessIsNeitherEndedNorWaitedFor(t *testing.T) {
	// 25 November: another chat's waiting shell was counted as a running gate and stalled a release; a parent or
	// process id given again to an unrelated process must never be followed or ended (Windows parent tracking,
	// 9 December). Here, on Unix: a runner is killed and the record of the step it started is made to name an
	// unrelated live process, as an id given again does. Recovery closes the job as interrupted, ends nothing of
	// that process, is not held up by it, and the next job runs. The control is a record that names its own step.
	b := newBox(t)
	names := []string{"control", "restart", "boot", "next"}
	holds := map[string]string{}
	for _, name := range names[:3] {
		holds[name] = b.held(filepath.Join(b.tmp, name+"-hold"))
	}
	ssotLifecycleWorkspaces(b, names, holds)
	b.startServices()
	// control: the step this gate started is ended by recovery, as the record says
	_, reply := b.runJSON("b", "--workspace", "control")
	job := jobIDs(reply)[0]
	state := laneState(t, b, "running", job)
	kill(t, state["runner_pid"])
	if res := resultOf(t, b, job); res["status"] != "interrupted" || !strings.Contains(ssotLifecycleText(res["reason"]), "what it left running was ended") {
		t.Fatalf("the control (a record naming its own step): %v", res)
	}
	gone(t, state["step_pid"], "the step of the killed runner")
	for _, variant := range []string{"restart", "boot"} {
		other := filepath.Join(b.tmp, variant+"-unrelated")
		c := exec.Command(testStepBin, "hold", b.held(other))
		apart(c)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { killAll(c); _ = c.Process.Kill(); _, _ = c.Process.Wait() })
		stranger := c.Process.Pid
		_, reply = b.runJSON("b", "--workspace", variant)
		job = jobIDs(reply)[0]
		state = laneState(t, b, "running", job)
		// the broker, then the runner, then the real step are gone; only the record is left
		broker := b.procs[len(b.procs)-1]
		bp := broker.Process.Pid
		_ = broker.Process.Kill()
		_, _ = broker.Process.Wait()
		b.procs = b.procs[:len(b.procs)-1]
		gone(t, float64(bp), "the broker")
		kill(t, state["runner_pid"])
		gone(t, state["runner_pid"], "the runner")
		_ = syscall.Kill(-int(state["step_pid"].(float64)), syscall.SIGKILL)
		gone(t, state["step_pid"], "the real step")
		state["runner_pid"], state["step_pid"] = float64(stranger), float64(stranger)
		switch variant {
		case "restart": // recorded on this boot, but led by a process that started at another time
			state["leader_start"] = "Thu Jan  1 00:00:00 1970"
		case "boot": // led by the very process that started then, but recorded on another boot of the machine
			// Make the boot the only mismatch. Linux identifies the live leader
			// by its kernel start tick, independently of the displayed wall time.
			pid := strconv.Itoa(stranger)
			started, err := exec.Command("ps", "-o", "lstart=", "-p", pid).Output()
			if err != nil || len(started) == 0 {
				t.Fatalf("cannot observe the fixture leader: %v", err)
			}
			identity := strings.TrimSpace(string(started))
			if runtime.GOOS == "linux" {
				raw, err := os.ReadFile("/proc/" + pid + "/stat")
				tail := strings.LastIndex(string(raw), ") ")
				if err != nil || tail < 0 || len(strings.Fields(string(raw[tail+2:]))) < 20 {
					t.Fatalf("cannot observe the fixture start ticks: %q, %v", raw, err)
				}
				identity = "ticks:" + strings.Fields(string(raw[tail+2:]))[19] + "|" + identity
			}
			state["leader_start"], state["boot"] = identity, "a-boot-before-this-one"
		}
		raw, _ := json.Marshal(state)
		if err := os.WriteFile(filepath.Join(b.home, "state", "running", job+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		b.startService("broker")
		res := resultOf(t, b, job)
		if res["status"] != "interrupted" || res["outcome"] != "infrastructure" || res["reason"] != "the runner stopped while this job was running" {
			t.Fatalf("%s: the job whose recorded step is now another process: %v", variant, res)
		}
		if !pidAlive(stranger) || syscall.Kill(-stranger, 0) != nil {
			t.Fatalf("%s: the unrelated process (and its group) %d was ended because its id was in a dead runner's record", variant, stranger)
		}
		_ = os.Remove(other)
	}
	// the unrelated live processes held nothing up: the next job runs and passes
	_, next := b.runJSON("b", "--workspace", "next")
	if code, results := b.waitJobs(next); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the next job beside unrelated live processes: %d %v", code, results)
	}
	for _, name := range names[:3] {
		_ = os.Remove(holds[name])
	}
}

func ssotLifecycleText(v any) string { s, _ := v.(string); return s }

func TestL38ALeaseGivenToAProcessThatEndedIsRefusedWhenItsIdNamesAnotherProcess(t *testing.T) {
	// 25 November: a release counted another process as a running gate because only an id was compared. A lease
	// names the step's process by id and by when it started: an asker that is inside the step's tree but not in its
	// own process group (so the group's id is no witness) is allowed while the start is the one the lease names,
	// and refused, with the reason, once the id names a process that started at another time.
	b := newBox(t)
	answers, tamper := filepath.Join(b.tmp, "answers.jsonl"), b.tmp+"/tampered"
	ask := stepCmd("ask", b.bin, "compile", answers)
	// bash's `set -m` puts each background job in a process group of its own: the asker is in the tree, not in the group
	body := "set -m\n" + ask + " &\nwait\nn=0\nwhile [ ! -e " + q(tamper) + " ] && [ $n -lt 1200 ]; do n=$((n+1)); sleep 0.05; done\n" + ask + " &\nwait\n"
	scriptFile := filepath.Join(b.tmp, "asks.sh")
	if err := os.WriteFile(scriptFile, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "bash " + q(scriptFile)
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{script}}},
	})
	b.commit("a step that asks twice from a group of its own")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	answered := func(n int) []map[string]any {
		var got []map[string]any
		waitFor(t, "the step to have asked", func() bool {
			raw, _ := os.ReadFile(answers)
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
	if first := answered(1)[0]["answer"].(map[string]any); first["allowed"] != true {
		t.Fatalf("the control (an asker in the tree, the lease's start unchanged): %v", first)
	}
	leases := ssotLifecycleGlob(filepath.Join(b.home, "leases", "*"))
	if len(leases) != 1 {
		t.Fatalf("the step's lease: %v", leases)
	}
	var lease map[string]any
	raw, _ := os.ReadFile(leases[0])
	if json.Unmarshal(raw, &lease) != nil || lease["root_started"] == nil || lease["root_started"] == "1" {
		t.Fatalf("the lease names no start for its process: %s", raw)
	}
	lease["root_started"] = "1" // the id now names a process that started at another time
	raw, _ = json.Marshal(lease)
	if err := os.WriteFile(leases[0], raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tamper, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	second := answered(2)[1]["answer"].(map[string]any)
	if second["allowed"] != false || second["reason"] != "the process the lease was given to has ended: its id now names another" {
		t.Fatalf("an id that now names another process kept the lease: %v", second)
	}
	b.waitJobs(reply)
}
