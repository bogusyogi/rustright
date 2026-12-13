//go:build windows

package testkit

import (
	"encoding/csv"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output()
	if err != nil {
		return true
	}
	rows, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	if err != nil {
		return true
	}
	for _, row := range rows {
		if len(row) > 1 && row[1] == strconv.Itoa(pid) {
			return true
		}
	}
	return false
}

// HoldLock opens path with no sharing, as gate trim holds it, and returns how to let it go.
func HoldLock(t *testing.T, path string) func() {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	Assert(t, err == nil, "lock path %s: %v", path, err)
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0); err == nil {
			return func() { _ = syscall.CloseHandle(h) }
		}
	}
	t.Fatalf("could not take %s", path)
	return nil
}
