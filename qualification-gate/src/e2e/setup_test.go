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
	if err := os.Remove(filepath.Join(builds, "ws", "ws1", "src", "ws1", "ws-installed.txt")); err != nil {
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
	path := filepath.Join(builds, "ws", "ws1", "src", "ws1", "ws-installed.txt")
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
	classA := reply["class_a"].(map[string]any)
	if classA["status"] != "pass" || classA["counts"].(map[string]any)["cached"] != 0.0 || setupsRun(b) != "deps ws deps" {
		t.Fatalf("after the checks' setup output was removed: %v; setup ran: %s", classA, setupsRun(b))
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
