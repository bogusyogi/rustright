package main

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// L333: a file that opens and cannot be locked, as on a disk that gives no locks. macOS locks no pipe, which stands for one here.
func TestALockThatADiskDoesNotGiveIsNamed(t *testing.T) {
	was := lockFaultFor
	defer func() { lockFaultFor = was }()
	lockFaultFor = 200 * time.Millisecond
	path := filepath.Join(t.TempDir(), "lane.lock")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if why := takeJobLock(&OsLock{path: path}, M{"deadline": now() + 5}, "the lane", 10*time.Millisecond); !strings.HasPrefix(why, "lock-fault") || !strings.Contains(why, path) {
		t.Errorf("a lock that the disk does not give: %q", why)
	}
}
