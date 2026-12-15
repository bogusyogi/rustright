//go:build windows

package e2e_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// ssot2LifecycleUndeletable makes an entry of the gate's jobs folder that is old enough for gate trim and that trim
// cannot remove, so that trim spends a second on it (its retry) while it holds the workspace retention lock: a file
// in it is open with no sharing, as another program holding it open is.
func ssot2LifecycleUndeletable(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "result.json")
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
	old := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
}

// ssot2LifecyclePoisonResult makes the result of a past job one that cannot be read: it is open with no sharing, so
// that every attempt to read it is refused and the gate's reader retries it for a second.
func ssot2LifecyclePoisonResult(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "result.json")
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
}

// ssot2LifecyclePoisonBites is the control: asked about one of those past jobs, the gate has to read its result, and
// spends its retries on it (a second), so a gate that read sixty of them could not answer in the time allowed.
func ssot2LifecyclePoisonBites(t *testing.T, b *envBox, id string) {
	t.Helper()
	begun := time.Now()
	ssotLifecycleRun(b, 30*time.Second, "status", id, "--json")
	if took := time.Since(begun); took < 900*time.Millisecond {
		t.Fatalf("the control: asking for a past job whose result cannot be read took %v, so the poison does not hold a reader", took)
	}
}
