//go:build windows

package main

import (
	"os"
	"sync"
	"testing"
	"time"
)

func TestTrimRetriesAnAgedJobWithAnOpenFile(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	job := p("jobs", "aged-job")
	path := p("jobs", "aged-job", "result.json")
	if err := writeJSON(path, M{"status": "pass"}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(job, old, old); err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(holdUnreadable(t, path))
	defer unlock()
	timer := time.AfterFunc(150*time.Millisecond, unlock)
	defer timer.Stop()
	if code := cmdTrim(nil); code != 0 || exists(job) {
		t.Fatalf("trim did not remove the aged job after its file was released: exit=%d", code)
	}
}
