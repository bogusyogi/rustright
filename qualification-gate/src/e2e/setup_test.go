package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// RR-5, from acceptance/test_fixes.py (WhatSetupLeftIsChecked, TheCopyIsTheCommit), ported 11 December 2026: a
// matching key is not proof that the files are there. What a setup step declared it leaves is looked at before
// anything is reused, also when the whole request would be reused; and the files the checks and builds see are
// the commit's.

func setupConfig(b *envBox) map[string]any {
	return map[string]any{
		"setup":  []map[string]any{{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"deps-installed.txt"}}},
		"checks": []map[string]any{{"id": "needs-deps", "reads": []string{"ws1"}, "cmd": stepCmd("needs", "deps-installed.txt")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1", "lock.txt"},
			"setup": []map[string]any{{"cmd": stepCmd("setup", b.ledger, "ws", "../lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"ws-installed.txt"}}},
			"b":     []string{stepCmd("needs", "ws-installed.txt"), stepCmd("step", b.ledger, "ws1-b", "src.txt")},
		}},
	}
}

func setupsRun(b *envBox) string {
	var names []string
	for _, ev := range b.ledgerEvents("setup") {
		names = append(names, fmt.Sprint(ev["name"]))
	}
	return strings.Join(names, " ")
}

// setupPassedOnce is a repository with setup steps, built once and then answered whole from what is stored. It
// returns the gate's folder of that repository's copies.
func setupPassedOnce(t *testing.T) (*envBox, string) {
	t.Helper()
	b := newBox(t)
	b.write("lock.txt", "v1\n")
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(setupConfig(b))
	b.commit("setup steps that say what they leave")
	b.startServices()
	_, reply := b.runJSON("b")
	if wcode, results := b.waitJobs(reply); wcode != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first build: %v", results)
	}
	if _, again := b.runJSON("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 || setupsRun(b) != "deps ws" {
		t.Fatalf("the same request again: %v; setup ran: %s", again["status"], setupsRun(b))
	}
	builds, _ := filepath.Glob(filepath.Join(b.home, "builds", "*"))
	if len(builds) != 1 {
		t.Fatalf("the gate's copies: %v", builds)
	}
	return b, builds[0]
}

func TestSetupARemovedOutputStopsTheWholeRequestBeingReused(t *testing.T) {
	b, builds := setupPassedOnce(t)
	if err := os.Remove(filepath.Join(builds, "src", "ws1", "ws-installed.txt")); err != nil {
		t.Fatal(err)
	}
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" { // not "pass" on the strength of a key
		t.Fatalf("a setup output was removed: %v", reply)
	}
	wcode, results := b.waitJobs(reply)
	ranAgain := ""
	for _, s := range results[0]["steps"].([]any) {
		if step := s.(map[string]any); strings.HasPrefix(fmt.Sprint(step["name"]), "setup") {
			ranAgain += fmt.Sprint(step["status"]) + " "
		}
	}
	if wcode != 0 || setupsRun(b) != "deps ws ws" || ranAgain != "pass " {
		t.Fatalf("after a setup output was removed: %d, setup ran: %s, the job's setup steps: %s", wcode, setupsRun(b), ranAgain)
	}
}

func TestSetupAnOutputWithOtherContentIsNotWhatWasLeft(t *testing.T) {
	b, builds := setupPassedOnce(t)
	path := filepath.Join(builds, "src", "ws1", "ws-installed.txt")
	stamp, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(path, []byte("v2\n"), stamp.Mode())   // the same size
	_ = os.Chtimes(path, stamp.ModTime(), stamp.ModTime()) // and the same time
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("a setup output with other content, its size and time kept: %v", reply)
	}
	if b.waitJobs(reply); setupsRun(b) != "deps ws ws" {
		t.Fatalf("setup ran: %s", setupsRun(b))
	}
}

func TestSetupARemovedOutputOfTheChecksSetupRunsTheChecksAgain(t *testing.T) {
	b, builds := setupPassedOnce(t)
	if err := os.Remove(filepath.Join(builds, "check-src", "deps-installed.txt")); err != nil {
		t.Fatal(err)
	}
	_, reply := b.runJSON("check")
	// The app's checks run again; the standard check, which never stands on the app's setup, is answered.
	if _, counts := classA(reply); reply["class_a"].(map[string]any)["status"] != "pass" || counts["cached"] != 0.0 || setupsRun(b) != "deps ws deps" {
		t.Fatalf("after the checks' setup output was removed: %v; setup ran: %s", reply["class_a"], setupsRun(b))
	}
}

func TestSetupAPerFileCheckRunsOnEveryFileAgainWhenItsSetupRunsAgain(t *testing.T) {
	b := newBox(t)
	b.write("lock.txt", "v1\n")
	b.write("ws1/src.txt", "one\n")
	cfg := setupConfig(b)
	cfg["checks"] = append(cfg["checks"].([]map[string]any), map[string]any{"id": "each", "reads": []string{"ws1"}, "files": []string{"*.txt"}, "cmd": stepCmd("check", b.ledger, "each")})
	b.writeConfig(cfg)
	b.commit("a per-file check")
	b.startService("serve")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" {
		t.Fatalf("the first check: %v", reply)
	}
	builds, _ := filepath.Glob(filepath.Join(b.home, "builds", "*"))
	if err := os.Remove(filepath.Join(builds[0], "check-src", "deps-installed.txt")); err != nil {
		t.Fatal(err)
	}
	_, reply := b.runJSON("check")
	each := 0
	for _, ev := range b.ledgerEvents("check") {
		if ev["name"] == "each" {
			each++
		}
	}
	if reply["status"] != "pass" || setupsRun(b) != "deps deps" || each != 2 {
		t.Fatalf("after the setup ran again: %v; setup ran: %s; the per-file check ran %d times, want 2", reply["status"], setupsRun(b), each)
	}
}

func TestSetupAStepThatChangesACommittedFileFailsClassA(t *testing.T) {
	b := newBox(t)
	b.write("data.txt", "BAD\n")
	b.writeConfig(map[string]any{
		"setup":  []map[string]any{{"cmd": stepCmd("edit", "data.txt", "fine"), "reads": []string{"data.txt"}}},
		"checks": []map[string]any{{"id": "no-bad", "reads": []string{"data.txt"}, "cmd": stepCmd("check", b.ledger, "no-bad", "data.txt")}},
	})
	b.commit("a setup step that rewrites data.txt")
	b.startServices()
	code, reply := b.runJSON("check")
	said, _ := json.Marshal(reply)
	if (code == 0 && reply["status"] == "pass") || !strings.Contains(string(said), "a setup step changed the commit's files") || !strings.Contains(string(said), "data.txt") {
		t.Fatalf("a setup step rewrote a committed file so that the check would pass: %d %s", code, said)
	}
}

// Found by the lab on 11 December 2026 (seed 5 of the Go lab). A setup step ran again for a reason that is not
// its inputs (a declared variable changed) on a commit the copy had to move to. The gate removed what the step
// had left before it ran, so a careful tool wrote the same bytes again with a new time, and Cargo compiled every
// crate that embeds the file. Plain Cargo, in a checkout that keeps its files, compiled nothing. What a step left
// is removed on a move only when its inputs differ.
func TestSetupThatRunsAgainForAVariableRunsOverWhatItLeft(t *testing.T) {
	b := newBox(t)
	b.write("web.txt", "the bundle\n")
	b.write("ws1/src.txt", "one\n")
	b.write("notes.md", "one\n")
	b.writeConfig(map[string]any{
		"env":    []string{"FLAVOUR"},
		"checks": []map[string]any{{"id": "ok", "reads": []string{"ws1"}, "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1", "web.txt"},
			"setup": []map[string]any{{"cmd": stepCmd("bundle", b.ledger, "../web.txt", "dist.txt"), "reads": []string{"web.txt"}, "outputs": []string{"dist.txt"}}},
			"b":     []string{stepCmd("needs", "dist.txt"), stepCmd("step", b.ledger, "ws1-b", "src.txt")},
		}},
	})
	b.commit("a setup step that writes only what changed")
	b.env["FLAVOUR"] = "a"
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the first build: %v", reply)
	}
	found, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "src", "ws1", "dist.txt"))
	if len(found) != 1 {
		t.Fatalf("what the setup step left: %v", found)
	}
	left, _ := os.Stat(found[0])
	stamp := func() string { info, _ := os.Stat(found[0]); return fmt.Sprint(info.ModTime().UnixNano()) }

	// another commit, nothing the step reads changed, and the declared variable differs: the step runs again
	b.write("notes.md", "two\n")
	b.commit("documents")
	b.env["FLAVOUR"] = "b"
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the variable changed on a new commit: %v", reply)
	}
	if got := setupsRun(b); got != "bundle bundle" {
		t.Fatalf("the setup step must run again for the variable; it ran: %s", got)
	}
	if got := stamp(); got != fmt.Sprint(left.ModTime().UnixNano()) {
		t.Fatalf("the step ran over nothing: what it left was removed first, and the same bytes have a new time")
	}

	// a commit that changes what the step reads: what it left goes, and the new bundle is the commit's
	b.write("web.txt", "another bundle\n")
	b.commit("the bundle's source")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the step's input changed: %v", reply)
	}
	if raw, _ := os.ReadFile(found[0]); string(raw) != "another bundle\n" || stamp() == fmt.Sprint(left.ModTime().UnixNano()) {
		t.Fatalf("after its input changed the step left %q", raw)
	}
}

// G2, 11 December: a Tauri app's frontend sits above src-tauri, so its setup's outputs are above the workspace's
// folder. The gate refused `..` there, and pulse's hub and coderight's desktop could keep nothing: setup and the
// Tauri crate ran again on every commit. Outputs above the folder are kept now, inside the repository.
func TestSetupAFrontendAboveTheWorkspaceFolderIsKeptBetweenCommits(t *testing.T) {
	b := newBox(t)
	b.write("app/frontend.txt", "ui v1\n")
	b.write("app/src-tauri/main.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "reads": []string{"app"}, "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "tauri", "dir": "app/src-tauri", "reads": []string{"app"},
			"setup": []map[string]any{{"cmd": stepCmd("setup", b.ledger, "../front", "../frontend.txt"), "reads": []string{"app/frontend.txt"}, "outputs": []string{"../front-installed.txt"}}},
			"b":     []string{stepCmd("needs", "../front-installed.txt"), stepCmd("step", b.ledger, "tauri-b", "main.txt")},
		}},
	})
	b.commit("a frontend above src-tauri")
	b.startServices()
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first build: %v %v", reply, results)
	}
	b.write("app/src-tauri/main.txt", "two\n")
	b.commit("an edit to the Rust side only")
	_, reply = b.runJSON("b")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("after an edit to the Rust side: %v %v", reply, results)
	}
	if got := setupsRun(b); got != "../front" {
		t.Fatalf("the frontend's setup ran %q: it was not kept above the workspace folder", got)
	}
}

// G10, 11 December: a setup step that declares no outputs was taken as done on its mark alone, and a file it
// made, removed since, was not missed. It is held to what it made.
func TestSetupAStepWithNoOutputsIsHeldToWhatItMade(t *testing.T) {
	b := newBox(t)
	b.write("lock.txt", "v1\n")
	b.write("ws1/src.txt", "one\n")
	cfg := setupConfig(b)
	ws := cfg["workspaces"].([]map[string]any)[0]
	ws["setup"] = []map[string]any{{"cmd": stepCmd("setup", b.ledger, "ws", "../lock.txt"), "reads": []string{"lock.txt"}}}
	b.writeConfig(cfg)
	b.commit("a setup step that declares no outputs")
	b.startServices()
	if code, results := b.waitJobs(second(b.runJSON("b"))); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first build: %v", results)
	}
	builds, _ := filepath.Glob(filepath.Join(b.home, "builds", "*"))
	if len(builds) != 1 {
		t.Fatalf("the gate's copies: %v", builds)
	}
	if err := os.Remove(filepath.Join(builds[0], "src", "ws1", "ws-installed.txt")); err != nil {
		t.Fatal(err)
	}
	b.write("ws1/src.txt", "two\n")
	b.commit("an edit the setup step does not read")
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" || setupsRun(b) != "deps ws deps ws" && setupsRun(b) != "deps ws ws" {
		t.Fatalf("after what the setup step made was removed: %v; setup ran: %s", results, setupsRun(b))
	}
}

func second(_ int, m map[string]any) map[string]any { return m }
