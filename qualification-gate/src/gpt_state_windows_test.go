//go:build windows

package main

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStateReplacementRetriesSharingViolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "running.json")
	if err := writeJSON(path, M{"id": "job", "phase": "queued"}); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(holdUnreadable(t, path))
	defer release()

	result := make(chan error, 1)
	go func() {
		result <- writeJSON(path, M{"id": "job", "phase": "running"})
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
waiting:
	for {
		select {
		case err := <-result:
			t.Fatalf("state replacement returned while old file was held: %v", err)
		case <-deadline.C:
			t.Fatal("writer never prepared the replacement")
		case <-tick.C:
			staged, err := filepath.Glob(path + ".tmp.*")
			if err != nil {
				t.Fatal(err)
			}
			if len(staged) == 1 {
				break waiting
			}
		}
	}
	select {
	case err := <-result:
		t.Fatalf("state replacement never waited for the sharing violation: %v", err)
	case <-time.After(75 * time.Millisecond):
	}
	release()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-deadline.C:
		t.Fatal("state replacement did not complete after release")
	}
	if got := readJSON(path); str(got, "id") != "job" || str(got, "phase") != "running" {
		t.Fatalf("replacement changed job identity or left stale state: %v", got)
	}
}
