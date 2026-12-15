package main

import (
	"os"
	"testing"
)

func TestBrokenLaneDirectoryDefersDispatch(t *testing.T) {
	isolateAccountCache(t)
	for _, lane := range []string{"running", "testing"} {
		t.Run(lane, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			ensureHome()
			state := p("state", lane)
			if err := os.Remove(state); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(state, []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			if code := cmdTrim(nil); code == 0 {
				t.Fatal("trim treated an unreadable lane as idle")
			}
			queue := p("queue", "ready.json")
			if err := writeJSON(queue, M{"repo": "fixture", "repo_key": "repo",
				"commit": "fixture", "workspace": "app", "to": "build"}); err != nil {
				t.Fatal(err)
			}
			if got := nextJob(settle()); got != "" {
				t.Fatalf("admitted %q with an unreadable %s lane", got, lane)
			}
			if err := os.Remove(state); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(state, 0o755); err != nil {
				t.Fatal(err)
			}
			if got := nextJob(settle()); got != queue {
				t.Fatalf("dispatch did not resume after the lane recovered: %q", got)
			}
		})
	}
}

func TestBrokenQueueDirectoryDefersTrim(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	queue := p("queue")
	if err := os.Remove(queue); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(queue, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := cmdTrim(nil); code == 0 {
		t.Fatal("trim treated an unreadable queue as idle")
	}
	if err := os.Remove(queue); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(queue, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := cmdTrim(nil); code != 0 {
		t.Fatalf("trim failed after the empty queue recovered: %d", code)
	}
}
