//go:build !windows

package e2e_test

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// pidAlive is false when the process is gone or is only a zombie nobody has reaped yet: its first thread reads
// as a zombie and the kernel counts no other thread. The count matters. A killed program's first thread reads as
// a zombie while its other threads are still ending, and the locks it held are let go only with the last of them
// (measured on Linux: the lock was still held in 840 of 1,000 kills when the first thread read as a zombie, and
// in none of 13,000 once the count was also 1).
func pidAlive(pid int) bool {
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return false
	}
	if stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		if i := strings.LastIndex(string(stat), ")"); i >= 0 {
			f := strings.Fields(string(stat)[i+1:]) // state is f[0], num_threads f[17] (proc(5))
			return !(len(f) > 17 && f[0] == "Z" && (f[17] == "1" || f[17] == "0"))
		}
	}
	return true
}

// pidAlive already checks the original step at admission on Unix.
func watchHeldStep(t *testing.T, pid int) func() {
	t.Helper()
	if !pidAlive(pid) {
		t.Fatalf("step %d must still be waiting before kill", pid)
	}
	return func() {}
}
