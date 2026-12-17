//go:build !windows

package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// L148: cleanup of a dead runner's step targeted a process group recorded on another boot, or one now led by another
// process. The gate ends a dead runner's group only while it is still the gate's own.
func TestL148ADeadRunnersStepGroupIsEndedOnlyWhileItIsStillTheGatesOwn(t *testing.T) {
	b := newBox(t)
	holds := map[string]string{}
	var workspaces []map[string]any
	for _, id := range []string{"own", "otherboot", "otherleader"} {
		holds[id] = b.held(filepath.Join(b.tmp, "hold-"+id))
		b.write(id+"/a.txt", id+"\n")
		workspaces = append(workspaces, map[string]any{"id": id, "dir": id, "reads": []string{id}, "b": []string{stepCmd("hold", holds[id])}})
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
	b.commit("three workspaces that hold their step")
	b.startServices()

	// each kills its runner while the step runs, with the record of the step as it is given, and says what became of the step
	killRunner := func(id string, edit func(rec map[string]any)) (stepPid int, result map[string]any) {
		t.Helper()
		_, reply := b.runJSON("b", "--workspace", id)
		job := jobIDs(reply)[0]
		state := laneState(t, b, "running", job)
		if edit != nil {
			edit(state)
			raw, _ := json.Marshal(state)
			if err := os.WriteFile(filepath.Join(b.home, "state", "running", job+".json"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		stepPid = int(state["step_pid"].(float64))
		t.Cleanup(func() { _ = syscall.Kill(-stepPid, syscall.SIGKILL) })
		kill(t, state["runner_pid"])
		return stepPid, resultOf(t, b, job)
	}

	// control: the record as the runner wrote it. The group is the gate's own and is ended.
	pid, result := killRunner("own", nil)
	if result["status"] != "interrupted" || !strings.Contains(result["reason"].(string), "left running was ended") {
		t.Fatalf("the gate's own group was not reported ended: %v", result)
	}
	gone(t, float64(pid), "the step of the killed runner")

	for _, c := range []struct {
		id, what string
		edit     func(map[string]any)
	}{
		{"otherboot", "recorded on another boot", func(r map[string]any) { r["boot"] = "another-boot" }},
		{"otherleader", "now led by a process that started at another time", func(r map[string]any) { r["leader_start"] = "Thu Jan  1 00:00:00 1970" }},
	} {
		pid, result := killRunner(c.id, c.edit)
		if result["status"] != "interrupted" || strings.Contains(result["reason"].(string), "left running was ended") {
			t.Fatalf("a group %s was reported ended: %v", c.what, result)
		}
		// the broker has settled the job; what is not the gate's own must still be alive after the time the
		// control's group needed to go
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if !pidAlive(pid) {
				t.Fatalf("the gate ended a process group %s (step pid %d)", c.what, pid)
			}
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		gone(t, float64(pid), "the group the test ended itself")
	}
}
