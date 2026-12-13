//go:build !windows

package testkit

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			if i := strings.LastIndex(string(raw), ") "); i >= 0 && strings.HasPrefix(string(raw)[i+2:], "Z ") {
				return false
			}
		}
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}

// HoldLock takes path's lock as gate trim does and returns how to let it go. The
// descriptor closes in every program this process starts, so no service inherits it.
func HoldLock(t *testing.T, path string) func() {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
		if err != nil {
			continue
		}
		if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { _ = syscall.Close(fd) }
		}
		_ = syscall.Close(fd)
	}
	t.Fatalf("could not take %s", path)
	return nil
}
