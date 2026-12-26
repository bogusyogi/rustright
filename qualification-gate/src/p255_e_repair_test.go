package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stderrOfP255 is what run writes to standard error.
func stderrOfP255(t *testing.T, run func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	run()
	os.Stderr = saved
	_ = w.Close()
	said, _ := io.ReadAll(r)
	return string(said)
}

// P255: a line for the build log is written when its folder is not there yet, and a line that cannot be written is said once
// and stops nothing (26 December 2026).
func TestP255(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	file := filepath.Join(home(), "logs", "builds.jsonl")
	appendLine(file, `{"row":1}`)
	if raw, err := os.ReadFile(file); err != nil || !strings.Contains(string(raw), `{"row":1}`) {
		t.Fatalf("the build row was not written to a logs folder that was not there: %v %q", err, raw)
	}
	blocked := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cannot := filepath.Join(blocked, "builds.jsonl")
	said := stderrOfP255(t, func() {
		appendLine(cannot, `{"row":2}`)
		appendLine(cannot, `{"row":3}`)
	})
	if n := strings.Count(said, cannot); n != 1 {
		t.Fatalf("a line that cannot be written was said %d times, want once: %q", n, said)
	}
	appendLine(file, `{"row":4}`)
	if raw, _ := os.ReadFile(file); !strings.Contains(string(raw), `{"row":4}`) {
		t.Fatalf("a failed line stopped the next one: %q", raw)
	}
}
