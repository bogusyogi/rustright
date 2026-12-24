//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// freeze stops a process where it is: it answers nothing, and holds what it holds.
func freeze(pid int) error { return syscall.Kill(pid, syscall.SIGSTOP) }

func killGroup(pid int) error {
	if pid <= 1 {
		return syscall.ESRCH // the group of 0 is the tests' own
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// holdLane takes the machine's one compile line, as another project's build would.
func holdLane(t *testing.T, b *envBox) (release func()) {
	t.Helper()
	path := b.sharedDir("compile-lane.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	lane, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lane.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { _ = lane.Close() }
}
