package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceRetentionWaitStopsBeforeTrimFinishes(t *testing.T) {
	for _, reason := range []string{"cancelled", "over-deadline"} {
		t.Run(reason, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			ensureHome()
			original := cancelFile
			defer func() { cancelFile = original }()
			cancelFile = p("jobs", "waiting", "cancel")
			base := p("builds", "repo")
			target := outputsDir("repo", "app")
			trim := &OsLock{path: workspaceRetentionLock()}
			if !trim.acquire() {
				t.Fatal("could not take trim's lock")
			}
			defer trim.release()
			job := M{"deadline": now() + 30}
			if reason == "over-deadline" {
				job["deadline"] = now() + 0.3
			}
			result := make(chan string, 1)
			go func() { result <- markWorkspaceUsed(job, base, target) }()
			select {
			case got := <-result:
				t.Fatalf("did not wait for trim: %q", got)
			case <-time.After(100 * time.Millisecond):
			}
			if reason == "cancelled" {
				if err := writeJSON(cancelFile, M{}); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case got := <-result:
				if !strings.HasPrefix(got, reason) || !strings.Contains(got, "retention") {
					t.Fatalf("wrong reason while trim holds the lock: %q", got)
				}
			case <-time.After(5 * time.Second):
				trim.release()
				<-result
				t.Fatal("the job kept waiting after cancellation or expiry")
			}
			if exists(base) {
				t.Fatal("a stopped job touched the workspace")
			}
			trim.release()
			// The same signal must win even on the iteration that gets the lock.
			if got := markWorkspaceUsed(job, base, target); !strings.HasPrefix(got, reason) || exists(base) || lockHeld(trim.path) {
				t.Fatalf("an immediately available lock hid %s, touched the workspace or leaked: %q", reason, got)
			}
			if reason == "cancelled" {
				if err := os.Remove(cancelFile); err != nil {
					t.Fatal(err)
				}
			}
			if got := markWorkspaceUsed(M{}, base, target); got != "" || !isDir(target) || lockHeld(trim.path) {
				t.Fatalf("an ordinary job could not use the workspace after trim: %q", got)
			}
		})
	}
}

func TestTrimPreservesOldTimingRecordsButExpiresOrdinaryCache(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"GATE_HOME", "HOME", "XDG_CACHE_HOME", "LOCALAPPDATA"} {
		t.Setenv(name, root)
	}
	ensureHome()
	const ident = "repo/app/build:1"
	noteSeconds("build", ident, 17)
	times := p("cache", "times")
	ordinary := cacheSlot("build", ident)
	if err := writeJSON(ordinary, M{"seconds": 3}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -30)
	files, err := filepath.Glob(filepath.Join(times, "*.json"))
	if err != nil || len(files) != 2 {
		t.Fatalf("expected a step and a stage timing record, got %v (%v)", files, err)
	}
	for _, path := range append(files, times, ordinary) {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if code := cmdTrim(nil); code != 0 || exists(ordinary) {
		t.Fatalf("trim exited %d, ordinary cache still present: %v", code, exists(ordinary))
	}
	for _, id := range []string{ident, ""} {
		if got, ok := stepSeconds("build", id); !ok || got != 17 {
			t.Fatalf("trim lost the G16 timing for %q: %v, %v", id, got, ok)
		}
	}
}
