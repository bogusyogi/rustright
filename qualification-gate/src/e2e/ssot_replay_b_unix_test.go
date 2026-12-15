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

// L165: a destination not made yet below an alias was taken for one outside the target. The gate's build folder is
// reached through a link: a compile into a folder not made yet inside it is let through (and really compiles), and a
// compile into a folder not made yet outside it is refused.
func TestL165ACompileIntoAFolderNotMadeYetBelowAnAliasIsLetThroughInsideTheRootAndRefusedOutsideIt(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	// the gate's build folder, spelled through a link
	real := b.buildDir()
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(b.tmp, "alias-of-the-build-folder")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	b.write("app/lib.rs", "pub fn f() -> u32 { 1 }\n")
	compile := func(out string) string {
		return `"$RUSTC_WRAPPER" rustc --crate-name made --edition 2021 --crate-type lib lib.rs --out-dir "` + out + `"`
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "inside", "dir": "app", "reads": []string{"app"}, "b": []string{compile(alias + "/release/deps/not-made-yet/below")}},
			{"id": "outside", "dir": "app", "reads": []string{"app"}, "b": []string{compile(alias + "/../escaped/not-made-yet")}},
		},
	})
	b.commit("two compiles into folders not made yet")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "inside")
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("a compile into a missing folder inside the build folder, reached through a link: %d %v", code, lastStep(results[0]))
	}
	var made []string
	_ = filepath.Walk(real, func(p string, i os.FileInfo, err error) error {
		if err == nil && !i.IsDir() && strings.Contains(p, filepath.Join("not-made-yet", "below")) && strings.Contains(i.Name(), "made") {
			made = append(made, p)
		}
		return nil
	})
	if len(made) == 0 {
		t.Fatal("the compile that was let through produced nothing")
	}
	_, reply = b.runJSON("b", "--workspace", "outside")
	code, results = b.waitJobs(reply)
	if code == 0 || results[0]["status"] != "fail" || !strings.Contains(lastStep(results[0])["tail"].(string), "writes outside the machine's build folder") {
		t.Fatalf("a compile into a missing folder outside the build folder: %d %v", code, lastStep(results[0]))
	}
}
