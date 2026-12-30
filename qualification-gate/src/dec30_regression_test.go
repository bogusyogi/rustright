package main

import (
	"encoding/csv"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDistinctPolicyEvaluations(t *testing.T) {
	r, _ := q1Repo(t)
	for i := range 12 {
		r.write("notes.txt", strconv.Itoa(i))
		r.commit()
	}
	var calls atomic.Int32
	walk := func(want int32) map[string]bool {
		t.Helper()
		calls.Store(0)
		kept := standardKeptImpl(r.dir, "HEAD", func(read func(string) string, slug string, files map[string]bool) map[string]bool {
			calls.Add(1)
			return q1LinesAt(read, slug, files)
		})
		if calls.Load() != want {
			t.Fatalf("Q1 evaluations %d, want %d distinct policy trees", calls.Load(), want)
		}
		return kept
	}
	if len(walk(1)) != 2 {
		t.Fatal("lost continuously present findings")
	}
	r.write("package.json", "{}")
	r.commit()
	r.write("package.json", q1Held)
	r.commit()
	if kept := walk(2); len(kept) != 0 {
		t.Fatalf("restored tree bypassed QA retirement: %v", kept)
	}
}

func TestExitBroadcastToLateObservers(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"--invalid-gate-test-option"}} {
		cmd := exec.Command(gitProgram(), args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var result error
		done := observeExit(cmd, &result)
		select {
		case _, ok := <-done:
			if ok {
				t.Fatal("exit consumed by a single waiter")
			}
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("child exit was lost")
		}
		for range 32 {
			select {
			case _, ok := <-done:
				if ok || (result == nil) != (args[0] == "--version") {
					t.Fatalf("late cleanup saw wrong exit for %v: %v", args, result)
				}
			default:
				t.Fatal("late observer would block")
			}
		}
	}
}

func TestNamedCohortIsolationAtScale(t *testing.T) {
	for _, n := range []int{2, 3, 30, 97, 100} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			var members []int
			var selected []*Workspace
			var graphs []map[string]string
			var names []string
			for i := range n {
				name := fmt.Sprintf("crate-%03d", i)
				names = append(names, name)
				selected = append(selected, &Workspace{ID: name})
				members = append(members, i)
				graphs = append(graphs, map[string]string{"normal,build:shared v1.0.0": "std", name: ""})
			}
			slices.Reverse(members)
			slices.Reverse(names)
			groups := packCohorts(members, selected, graphs)
			if len(groups) != 1 || !slices.Equal(groups[0].names, names) {
				t.Fatalf("compatible selection split, reordered or lost at width %d", n)
			}
			graphs[0]["normal,build:shared v1.0.0"] = "std,extra"
			groups = packCohorts(members, selected, graphs)
			if len(groups) != 2 || !slices.Equal(groups[0].names, names[:n-1]) || !slices.Equal(groups[1].names, names[n-1:]) {
				t.Fatal("widened shared features or lost sibling")
			}
			graphs[0] = nil
			groups = packCohorts(members, selected, graphs)
			if len(groups) != 1 || !slices.Equal(groups[0].names, names[:n-1]) {
				t.Fatal("unresolved member admitted or healthy siblings lost")
			}
		})
	}
}

func TestGraphInputBoundaries(t *testing.T) {
	files := map[string]bool{}
	blobs := map[string]string{}
	for _, k := range []string{"Cargo.toml", "Cargo.lock", "nested/Cargo.toml", ".cargo/config.toml", "config/shared.toml", "nested/src/lib.rs", "nested/tests/parser.rs"} {
		files[k] = true
		blobs[k] = "one"
	}
	base := cargoGraphInputDigest(files, blobs)
	for k := range files {
		changed := maps.Clone(blobs)
		changed[k] = "two"
		if (cargoGraphInputDigest(files, changed) == base) != strings.HasSuffix(k, ".rs") {
			t.Errorf("wrong graph invalidation for content edit to %s", k)
		}
		removed := maps.Clone(files)
		delete(removed, k)
		if cargoGraphInputDigest(removed, blobs) == base {
			t.Errorf("removal of %s kept stale graph", k)
		}
	}
}

func TestForecastSeparatesWaitFailuresAndSelections(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	var log strings.Builder
	for i, work := range []int{999, 5, 2, 4, 1, 3, 800, 900, 700} {
		repo, ws, status := "one", "a b", "pass"
		switch i {
		case 6:
			repo = "two"
		case 7:
			ws = "a"
		case 8:
			status = "fail"
		}
		fmt.Fprintf(&log, "{\"repo\":%q,\"workspaces\":%q,\"status\":%q,\"worked_seconds\":%d,\"in_line_seconds\":1900,\"test_seconds\":{\"unit\":%d}}\n", repo, ws, status, work, work)
	}
	if err := os.WriteFile(p("logs", "builds.jsonl"), []byte(log.String()+"{"), 0600); err != nil {
		t.Fatal(err)
	}
	got, n, tests := forecast("one", "a b")
	if got != 3 || n != 5 || tests["unit"] != 900 {
		t.Fatalf("forecast %v over %d, repo test history %v", got, n, tests)
	}
}

func TestHistoricalWorkAndQueueThresholds(t *testing.T) {
	file, err := os.Open("e2e/testdata/dec30/overruns.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	totals := map[string]int{}
	for i, r := range rows[1:] {
		seconds := func(s string) float64 {
			v, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		wall, wait, work := seconds(r[0]), seconds(r[1]), seconds(r[2])
		if wall < 600 || wall-work-wait > 0.01 || wall-work-wait < -0.01 {
			t.Fatalf("bad timing row %d: %v", i+2, r)
		}
		flags := flagsOf(M{"repo": "example", "commit": "1234567890", "in_line_seconds": wait, "worked_seconds": work})
		var kinds []string
		for _, flag := range flags {
			switch {
			case strings.Contains(flag, " worked over "):
				kinds = append(kinds, "work")
			case strings.Contains(flag, " waited in line "):
				kinds = append(kinds, "queue")
			default:
				t.Fatal(flag)
			}
		}
		if len(kinds) == 0 {
			kinds = []string{"neither"}
		}
		if strings.Join(kinds, " ") != r[3] {
			t.Errorf("row %d, %v produced %v", i+2, r, flags)
		}
		totals[r[3]]++
	}
	if !maps.Equal(totals, map[string]int{"neither": 108, "queue": 16, "work": 188, "work queue": 6}) {
		t.Fatal(totals)
	}
}
