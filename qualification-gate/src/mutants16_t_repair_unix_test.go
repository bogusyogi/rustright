//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// watchSetupT makes a repository with a CI start on GitHub, and a gh stand-in whose look at the run (42) is the shell text look(sha).
func watchSetupT(t *testing.T, look func(sha string) string) *stageRun {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	isolateAccountCache(t)
	r := newRepo(t)
	r.write(".gate.toml", "[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
	r.write("a.txt", "x\n")
	sha := r.commit()
	r.git("remote", "add", "origin", "https://github.com/o/r.git")
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	writeFakeTool(t, bin, "gh", "case \"$*\" in\n"+
		"  *dispatches*) echo '{\"workflow_run_id\": 42}' ;;\n"+
		"  *commits/*) echo "+sha+" ;;\n"+
		"  *actions/runs/42*) "+look(sha)+" ;;\n"+
		"  *repos/o/r*) echo false ;;\n"+
		"  *) exit 1 ;;\nesac\n", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey}
}

// Mutant 2 (broker.go runSteps): a stored answer that cannot be removed fails its step and stops the steps after it; once removable, they pass.
func TestMutant2UnremovableRecordStopsTheLaterSteps(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	ws := Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "echo one"}, {Cmd: "echo two"}}}
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{ws}}
	ws2 := cfg.workspace("app")
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	target := outputsDir(rkey, ws2.ID)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	job := M{"id": "m16t2", "repo": r.dir, "repo_key": rkey, "commit": sha, "workspace": "app", "deadline": now() + 60}
	steps, err := workspacePlan(r.dir, sha, cfg, ws2, "package", true)
	if err != nil {
		t.Fatal(err)
	}
	record := cachePath(steps[0].Key)
	if err := os.MkdirAll(filepath.Join(record, "kept"), 0o755); err != nil { // a record that is a folder with something in it cannot be removed
		t.Fatal(err)
	}
	report := runSteps(job, steps, false, r.dir, stepEnv(nil), t.TempDir(), ws2, sha, target)
	if len(report) != 2 || report[0]["status"] != "fail" || report[1]["status"] != "not-run" {
		t.Fatalf("a stored answer that cannot be removed: %v; want the step failed and the next not run", report)
	}
	if err := os.RemoveAll(record); err != nil {
		t.Fatal(err)
	}
	steps, err = workspacePlan(r.dir, sha, cfg, ws2, "package", true)
	if err != nil {
		t.Fatal(err)
	}
	report = runSteps(job, steps, false, r.dir, stepEnv(nil), t.TempDir(), ws2, sha, target)
	if len(report) != 2 || report[0]["status"] != "pass" || report[1]["status"] != "pass" {
		t.Errorf("with the record removable both steps pass: %v", report)
	}
}

// Mutant 201 (folder.go cancelHeld): a run that still holds its folder when the wait after the kill runs out is not ended.
func TestMutant201AFolderHeldPastTheKillWaitIsNotEnded(t *testing.T) {
	savedStop, savedKill := stopWait, killWait
	t.Cleanup(func() { stopWait, killWait = savedStop, savedKill })
	stopWait = 50 * time.Millisecond
	// heldRunT: a run ignores the stop, is killed, and its folder is released release after the kill.
	heldRunT := func(t *testing.T, kill, release time.Duration) (bool, bool) {
		isolatedGate(t)
		killWait = kill
		const id = "m16t201"
		if err := os.MkdirAll(p("running"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", "-c", "trap '' TERM; exec sleep 30")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		hold := &OsLock{path: p("running", id+".lock")}
		if !hold.acquire() {
			t.Fatal("setup: the folder was not held")
		}
		if err := writeJSON(p("running", id+".json"), M{"run_id": id, "folder": "x", "pid": cmd.Process.Pid}); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait() // the kill ends the process
			time.Sleep(release)
			hold.release()
			close(done)
		}()
		found, ended := cancelHeld(id)
		<-done
		return found, ended
	}
	t.Run("released within the wait", func(t *testing.T) {
		if found, ended := heldRunT(t, 2*time.Second, 300*time.Millisecond); !found || !ended {
			t.Errorf("found %v, ended %v: a folder released in time is the run's end", found, ended)
		}
	})
	t.Run("still held when the wait runs out", func(t *testing.T) {
		if found, ended := heldRunT(t, 100*time.Millisecond, 600*time.Millisecond); !found || ended {
			t.Errorf("found %v, ended %v: a run whose folder is still held after the kill is not ended", found, ended)
		}
	})
}

// Mutant 164 (dispatch.go newestRun): a gh read that outlasts its limit is an error, and a read in time is the answer.
func TestMutant164AGHReadThatOutlastsItsLimitIsNoAnswer(t *testing.T) {
	saved := ghReadWait
	t.Cleanup(func() { ghReadWait = saved })
	const sha = "0123456789abcdef0123456789abcdef01234567"
	bin := t.TempDir()
	writeFakeTool(t, bin, "gh", "sleep 0.1\necho '{\"workflow_runs\":[{\"id\":7,\"head_sha\":\""+sha+"\",\"display_title\":\"x\",\"status\":\"completed\"}]}'\n", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	keep := func(_, _ string) bool { return true }
	ghReadWait = 5 * time.Second
	if id, err := newestRun("o/r", "ci.yml", sha, keep); id != 7 || err != nil {
		t.Fatalf("a read within its limit: run %d, err %v; want run 7", id, err)
	}
	ghReadWait = 50 * time.Millisecond
	if id, err := newestRun("o/r", "ci.yml", sha, keep); id != 0 || err == nil {
		t.Errorf("a read past its limit: run %d, err %v; want no run and an error", id, err)
	}
}

// Mutant 271 (stages.go dispatchAndWatch): a look at the run that outlasts its read limit is a failed look, not a completed run.
func TestMutant271ALookThatOutlastsItsLimitFails(t *testing.T) {
	savedRead, savedFirst, savedMax := ghReadWait, watchFirstPause, watchMaxPause
	t.Cleanup(func() { ghReadWait, watchFirstPause, watchMaxPause = savedRead, savedFirst, savedMax })
	completed := func(sha string) string {
		return fmt.Sprintf("sleep 0.1; printf 'HTTP/2 200\\n\\ncompleted %s success\\n'", sha)
	}
	t.Run("answered within its limit", func(t *testing.T) {
		stage := watchSetupT(t, completed)
		ghReadWait = 5 * time.Second
		if code, ci := stage.dispatchAndWatch("test", "o/r"); code != exitOK || ci["status"] != "completed" {
			t.Errorf("a look within its limit: exit %d, status %v, error %v; want exit %d and completed", code, ci["status"], ci["error"], exitOK)
		}
	})
	t.Run("answered past its limit", func(t *testing.T) {
		stage := watchSetupT(t, completed)
		ghReadWait = 30 * time.Millisecond
		watchFirstPause, watchMaxPause = time.Millisecond, time.Millisecond
		if code, ci := stage.dispatchAndWatch("test", "o/r"); code != exitUsage || !strings.Contains(fmt.Sprint(ci["error"]), "five times running") {
			t.Errorf("looks past their limit: exit %d, error %v; want exit %d and five failed looks", code, ci["error"], exitUsage)
		}
	})
}

// Mutant 273 (stages.go dispatchAndWatch): after five failed looks the refusal says what GitHub answered, not the whole raw answer.
func TestMutant273FiveFailedLooksSayWhatGitHubSaid(t *testing.T) {
	savedFirst, savedMax := watchFirstPause, watchMaxPause
	t.Cleanup(func() { watchFirstPause, watchMaxPause = savedFirst, savedMax })
	watchFirstPause, watchMaxPause = time.Millisecond, time.Millisecond
	stage := watchSetupT(t, func(string) string { return "printf 'HTTP/2 500\\n\\nboom: detail\\n'; exit 1" })
	code, sent := stage.dispatchAndWatch("test", "o/r")
	said := fmt.Sprint(sent["error"])
	if code != exitUsage || !strings.Contains(said, "boom: detail") || strings.Contains(said, "HTTP/2 500") {
		t.Errorf("five failed looks: exit %d, error %q; want exit %d, the answer's text, and no header", code, said, exitUsage)
	}
}

// Mutant 99 (cli.go authenticodeProblem): a PowerShell check that outlasts its wait is a refusal that says so.
func TestMutant99AuthenticodeThatHangsIsARefusal(t *testing.T) {
	savedWait := signatureWait
	t.Cleanup(func() { signatureWait = savedWait })
	root := t.TempDir()
	ps := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if err := os.MkdirAll(filepath.Dir(ps), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SystemRoot", root)
	script := func(body string) {
		if err := os.WriteFile(ps, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	signatureWait = 10 * time.Second
	script("exit 0")
	if said := authenticodeProblem("/usr/bin/true"); said != "" {
		t.Fatalf("a quick answer that is valid was refused: %q", said)
	}
	signatureWait = 200 * time.Millisecond
	script("exec sleep 5")
	if said := authenticodeProblem("/usr/bin/true"); said != "the signature check ran out of time" {
		t.Errorf("a check that hangs: %q; want the timeout named", said)
	}
}
