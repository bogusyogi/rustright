//go:build windows

package e2e_test

import (
	"syscall"
	"testing"
)

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

// Keep the original process object across the kill and the next admission.
// A later PID lookup alone cannot distinguish a survivor from PID reuse.
func watchHeldStep(t *testing.T, pid int) func() {
	t.Helper()
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open held step %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
	if state, err := syscall.WaitForSingleObject(h, 0); err != nil || state != syscall.WAIT_TIMEOUT {
		t.Fatalf("step %d must still be waiting before kill: state %d, error %v", pid, state, err)
	}
	return func() {
		if state, err := syscall.WaitForSingleObject(h, 0); err != nil || state != syscall.WAIT_OBJECT_0 {
			t.Errorf("original step %d still active at next admission: state %d, error %v", pid, state, err)
		}
	}
}
