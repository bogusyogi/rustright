package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTimingOverlappingJobsAndMissingQueue(t *testing.T) {
	h := t.TempDir()
	dir := filepath.Join(h, "jobs", "known")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(`{"created":100.5}`), 0600); err != nil {
		t.Fatal(err)
	}
	w := window{Millis: 4000, from: time.Unix(100, 0)}
	w.jobs(h, []map[string]any{
		{"job": "known", "started": 101.0, "ended": 103.0},
		{"job": "early", "started": 99.0, "ended": 102.0},
		{"job": "late", "started": 103.5, "ended": 105.0},
	})
	if w.BusyMillis != 3500 || w.Jobs[0].QueueMillis != nil || w.Jobs[1].QueueMillis == nil || *w.Jobs[1].QueueMillis != 500 {
		t.Fatalf("%+v", w)
	}
}

func TestTimingSeparatesRepeatAndNestedGit(t *testing.T) {
	l := lab{timing: true}
	t.Setenv("GIT_TRACE2_PARENT_SID", "ancestor")
	for _, kv := range l.genv() {
		if strings.HasPrefix(strings.ToUpper(kv), "GIT_TRACE2_PARENT_SID=") {
			t.Fatal("inherited session hides top-level calls")
		}
	}
	start := time.Now().UTC()
	l.submitted(start, map[string]any{"class_a": map[string]any{"seconds": 0.125}})
	l.submitted(start, nil)
	if len(l.pending) != 2 || *l.pending[0].ClassAMillis != 125 || l.pending[1].ClassAMillis != nil {
		t.Fatal(l.pending)
	}
	cargo := l.record("cargo", start, 1)
	gate := l.record("gate", start, 1)
	repeat := l.record("repeat", start.Add(time.Second), 1)
	path := filepath.Join(t.TempDir(), "git.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for i, sid := range []string{"a", "a/b", "c"} {
		for _, kind := range []string{"start", "cmd_name", "exit"} {
			if err := enc.Encode(map[string]any{"sid": sid, "time": start.Add(time.Duration(i) * 500 * time.Millisecond), "event": kind, "name": "diff-index", "argv": []string{"private-argument"}, "t_abs": 0.004}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := attributeGit(path, "gate", l.timings); err != nil {
		t.Fatal(err)
	}
	if len(cargo.Git) != 0 || gate.Git["diff-index"] != (gitTime{1, 1, 4}) || repeat.Git["diff-index"].Starts != 1 {
		t.Fatal(cargo, gate, repeat)
	}
	raw, err := json.Marshal(l.timings)
	if err != nil || strings.Contains(string(raw), "private-argument") {
		t.Fatal(err, string(raw))
	}
}
