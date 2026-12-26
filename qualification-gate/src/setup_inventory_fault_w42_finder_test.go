package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailedSetupInventoryDoesNotStandInForEmptyInventory(t *testing.T) {
	for _, tc := range []struct {
		fail, where string
		started     bool
	}{{"1", "before launch", false}, {"2", "after launch", true}} {
		t.Run(tc.where, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			r := newRepo(t)
			r.write(".gitignore", "older\nstarted\n")
			sha := r.commit()
			r.write("older", "older file not made by setup")
			dir := t.TempDir()
			trace := filepath.Join(dir, "fallback-git")
			t.Setenv("FINDER_SETUP_GIT_TRACE", trace)
			t.Setenv("FINDER_SETUP_GIT_REAL", gitProgram())
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			saved := gitProgram
			gitProgram = func() string { return exe }
			t.Cleanup(func() { gitProgram = saved })
			marks, logs := filepath.Join(dir, "marks"), filepath.Join(dir, "logs")
			run := func() ([]M, bool) {
				return setupRun(r.dir, sha, []Step{{Cmd: "echo started>started", Reads: []string{".gitignore"}}},
					r.dir, marks, stepEnv(nil), logs, func() float64 { return 30 }, "setup-inventory-fixture", Context{})
			}
			mark, log := filepath.Join(marks, "1.json"), filepath.Join(logs, "setup-1.log")
			priorMark, priorLog := "", ""
			if !tc.started {
				if initial, ok := run(); !ok || len(initial) != 1 || str(initial[0], "status") != "pass" {
					t.Fatalf("fixture must produce genuine earlier proof: %v", initial)
				}
				priorMark, priorLog = readText(mark), readText(log)
				if priorMark == "" || priorLog == "" {
					t.Fatal("earlier generation lacks expected physical proof")
				}
				if err := os.Remove(filepath.Join(r.dir, "started")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(trace, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("FINDER_SETUP_GIT_FAIL_CALL", tc.fail)
			rows, ok := run()
			if ok || len(rows) != 1 || str(rows[0], "status") != "fail" || str(rows[0], "reason") != "setup-inventory-failed" ||
				!strings.Contains(str(rows[0], "tail"), tc.where) || !strings.Contains(str(rows[0], "tail"), "synthetic inventory read failure") {
				t.Fatalf("unknown inventory was not diagnosed exactly: ok=%v rows=%v", ok, rows)
			}
			if readText(mark) != priorMark || !tc.started && readText(log) != priorLog ||
				exists(filepath.Join(r.dir, "started")) != tc.started || readText(filepath.Join(r.dir, "older")) != "older file not made by setup" {
				t.Fatal("unknown setup inventory granted evidence or changed an unrelated file")
			}
		})
	}
}
