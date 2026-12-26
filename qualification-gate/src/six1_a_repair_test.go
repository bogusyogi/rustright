package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeRowsSix1 writes these rows to logs/builds.jsonl, in order, as a build writes them.
func writeRowsSix1(t *testing.T, rows ...M) {
	t.Helper()
	var text []byte
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		text = append(append(text, line...), '\n')
	}
	if err := os.WriteFile(p("logs", "builds.jsonl"), text, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSix1RowsThatRanNothingDoNotCount (six, 26 December 2026): a build answered wholly from the store took seconds, and says so with
// steps_run 0; it is no estimate of a compile. Today the forecast takes it, and reports 3 s for a build that compiles for minutes.
func TestSix1RowsThatRanNothingDoNotCount(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	repo := filepath.Join(t.TempDir(), "repo")
	pass := func(worked float64, ran int) M {
		return M{"at": 1, "repo": repo, "commit": "abc", "status": "pass", "worked_seconds": worked, "in_line_seconds": 0,
			"crates_built": 5, "crates_reused": 0, "steps_stored": 0, "steps_run": ran, "workspaces": "app", "test_seconds": M{}}
	}
	writeRowsSix1(t, pass(400, 2), pass(3, 0), pass(3, 0), pass(3, 0))
	took, n, _ := forecast(repo, "app")
	if n != 1 || took != 400 {
		t.Errorf("the forecast read %v s from %d rows, want 400 s from 1: builds that ran nothing are no estimate", took, n)
	}
}

// TestSix1OldRowsRule (six, 26 December 2026): a row written before steps_run is taken as before, unless it built no crate and worked
// under 5 s: that is a build answered from the store. Rows of that age are the ones this machine already has.
func TestSix1OldRowsRule(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	repo := filepath.Join(t.TempDir(), "repo")
	old := func(worked float64, built int) M {
		return M{"at": 1, "repo": repo, "commit": "abc", "status": "pass", "worked_seconds": worked, "in_line_seconds": 0,
			"crates_built": built, "workspaces": "app", "test_seconds": M{}}
	}
	writeRowsSix1(t, old(3, 0), old(200, 4))
	took, n, _ := forecast(repo, "app")
	if n != 1 || took != 200 {
		t.Errorf("the forecast read %v s from %d old rows, want 200 s from 1", took, n)
	}
}

// TestSix1StoredTestKeepsItsTime (six, 26 December 2026): a test answered from the store has no time of its own, and must not set the
// last real time of that test to 0.
func TestSix1StoredTestKeepsItsTime(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	repo := filepath.Join(t.TempDir(), "repo")
	row := func(tests M, ran int) M {
		return M{"at": 1, "repo": repo, "commit": "abc", "status": "pass", "worked_seconds": 100, "in_line_seconds": 0,
			"crates_built": 1, "steps_run": ran, "workspaces": "app", "test_seconds": tests}
	}
	writeRowsSix1(t, row(M{"app true": 12.0}, 2), row(M{"app true": 0.0}, 1))
	_, _, tests := forecast(repo, "app")
	if tests["app true"] != 12 {
		t.Errorf("the test's time is %v after a build that answered it from the store, want 12", tests["app true"])
	}
}

// TestSix1MedianOfRunsStays (six, a guard): among builds that ran steps, the forecast is still the middle of them.
func TestSix1MedianOfRunsStays(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	repo := filepath.Join(t.TempDir(), "repo")
	run := func(worked float64) M {
		return M{"at": 1, "repo": repo, "commit": "abc", "status": "pass", "worked_seconds": worked, "in_line_seconds": 0,
			"crates_built": 1, "steps_run": 1, "workspaces": "app", "test_seconds": M{}}
	}
	writeRowsSix1(t, run(100), run(200), run(300))
	took, n, _ := forecast(repo, "app")
	if n != 3 || took != 200 {
		t.Errorf("the forecast read %v s from %d rows, want 200 s from 3", took, n)
	}
}
