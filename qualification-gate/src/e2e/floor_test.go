package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Rev 5, F3, from acceptance/test_gate.py (TheStandardCheckFloor, TheCommitsStepList), ported 11 December 2026.
// The parse cases (a list without the floor, a renamed one, one with its own command or scope, two floors) are
// held by the unit test TestTheStandardCheckFloorAndTheCommitsOwnStepList.

func floorRuns(b *envBox) int {
	n := 0
	for _, ev := range b.ledgerEvents("check") {
		if ev["name"] == "floor" {
			n++
		}
	}
	return n
}

func TestFloorRunsAsPinnedAndAChangedProgramFailsClassA(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	cfg := toyConfig(b)
	cfg["checks"] = append(cfg["checks"].([]map[string]any), map[string]any{"id": "standard", "standard": true})
	b.writeConfig(cfg)
	b.commit("the list names the standard check")

	// Named, and no floor on this machine: refused before anything runs.
	code, reply := b.ciJSON("build")
	if code == 0 || reply["status"] != "bad-config" || !strings.Contains(fmt.Sprint(reply["problems"]), "pins none") || len(b.ledgerEvents("")) != 0 {
		t.Fatalf("a list that names the floor on a machine that pins none: %d %v, ran %v", code, reply, b.ledgerEvents(""))
	}

	// The floor is a program of the machine's own: a copy of the test step, so that it can be replaced.
	program := filepath.Join(b.tmp, "floor"+exeExt)
	raw0, err := os.ReadFile(testStepBin)
	if err != nil || os.WriteFile(program, raw0, 0o755) != nil {
		t.Fatal("could not make the floor's program")
	}
	pin := func(sum string, args ...string) {
		t.Helper()
		if sum == "" {
			now, _ := os.ReadFile(program)
			digest := sha256.Sum256(now)
			sum = hex.EncodeToString(digest[:])
		}
		raw, _ := json.Marshal(map[string]any{"cmd": append([]string{program}, args...), "sha256": []string{sum}})
		if err := os.WriteFile(filepath.Join(b.home, "floor.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Pinned: the gate runs the pinned words, once, and the build follows.
	pin("", "check", b.ledger, "floor")
	if code, reply = b.ciJSON("build"); code != 0 || reply["final"] != "pass" || floorRuns(b) != 1 || len(b.ledgerEvents("step")) == 0 {
		t.Fatalf("the floor as pinned: %d %v, floor ran %d times", code, reply["final"], floorRuns(b))
	}

	// A new version of the floor's program, pinned, with the same words: the same commit's pass is not taken
	// from the old program's.
	if f, err := os.OpenFile(program, os.O_APPEND|os.O_WRONLY, 0o755); err != nil {
		t.Fatal(err)
	} else {
		_, _ = f.WriteString("a new version")
		_ = f.Close()
	}
	pin("", "check", b.ledger, "floor")
	if code, reply = b.ciJSON("build"); code != 0 || reply["final"] != "pass" || floorRuns(b) != 2 {
		t.Fatalf("after the floor was pinned anew: %d %v, floor ran %d times", code, reply["final"], floorRuns(b))
	}

	// The program on the machine is not the one pinned: Class A fails, the floor does not run, nothing is built.
	pin(strings.Repeat("ab", 32), "check", b.ledger, "floor")
	b.write("ws1/src.txt", "ws1 changed\n")
	b.commit("the next commit")
	steps := len(b.ledgerEvents("step"))
	code, reply = b.ciJSON("build")
	if code == 0 || reply["status"] != "class-a-failed" || floorRuns(b) != 2 || len(b.ledgerEvents("step")) != steps {
		t.Fatalf("a floor program that is not the one pinned: %d %v, floor ran %d times, %d steps then %d", code, reply["status"], floorRuns(b), steps, len(b.ledgerEvents("step")))
	}
	said := ""
	for _, c := range reply["class_a"].(map[string]any)["checks"].([]any) {
		if check := c.(map[string]any); check["id"] == "standard" {
			log, _ := os.ReadFile(fmt.Sprint(check["log"]))
			said = string(log) + fmt.Sprint(check["tail"])
		}
	}
	if !strings.Contains(said, "not the standard check") {
		t.Fatalf("the failure does not say the program is not the one pinned: %q", said)
	}

	// The other way round (Gemini's review of b7fa939): pinned as it is, then its bytes changed on the disk.
	pin("", "check", b.ledger, "floor")
	if code, reply = b.ciJSON("build"); code != 0 || floorRuns(b) != 3 {
		t.Fatalf("pinned as it is: %d %v, floor ran %d times", code, reply["status"], floorRuns(b))
	}
	if f, err := os.OpenFile(program, os.O_APPEND|os.O_WRONLY, 0o755); err != nil {
		t.Fatal(err)
	} else {
		_, _ = f.WriteString("changed after it was pinned")
		_ = f.Close()
	}
	b.write("ws1/src.txt", "ws1 changed again\n")
	b.commit("one more commit")
	steps = len(b.ledgerEvents("step"))
	code, reply = b.ciJSON("build")
	exit := -1.0
	for _, c := range reply["class_a"].(map[string]any)["checks"].([]any) {
		if check := c.(map[string]any); check["id"] == "standard" {
			exit, _ = check["exit"].(float64)
		}
	}
	if code == 0 || reply["status"] != "class-a-failed" || exit != 126 || floorRuns(b) != 3 || len(b.ledgerEvents("step")) != steps {
		t.Fatalf("a floor program changed after it was pinned: %d %v, exit %v, floor ran %d times", code, reply["status"], exit, floorRuns(b))
	}
}

func TestFloorTheCommitsListIsInForceAndACommitWithoutOneIsRefused(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	code, reply := b.ciJSON("check")
	if code != 0 || reply["status"] != "pass" || reply["steps_from"] != "commit: gate.json" {
		t.Fatalf("the commit's own list: %d %v", code, reply)
	}
	b.git("rm", "-q", "gate.json")
	b.commit("no step list")
	ran := len(b.ledgerEvents(""))
	code, reply = b.ciJSON("check")
	if code == 0 || reply["status"] != "no-config" || !strings.Contains(fmt.Sprint(reply["error"]), "no gate.json in the commit") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("a commit with no step list: %d %v", code, reply)
	}
}
