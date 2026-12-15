//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// ssot2LifecycleUndeletable makes an entry of the gate's jobs folder that is old enough for gate trim and that trim
// cannot remove, so that trim spends a second on it (its retry) while it holds the workspace retention lock.
func ssot2LifecycleUndeletable(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "result.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil { // the file inside cannot be unlinked
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// ssot2LifecyclePoisonResult makes the result of a past job one that blocks any program that opens it: a named pipe
// with no writer.
func ssot2LifecyclePoisonResult(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "result.json"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ssot2LifecyclePoisonBites is the control: asked about one of those past jobs, the gate has to read its result, and
// cannot.
func ssot2LifecyclePoisonBites(t *testing.T, b *envBox, id string) {
	t.Helper()
	if code, out := ssotLifecycleRun(b, 2*time.Second, "status", id, "--json"); code != -1 {
		t.Fatalf("the control: asking for a past job whose result cannot be read answered (%d %s), so the poison does not stop a reader", code, out)
	}
}
