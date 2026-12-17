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
