package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetachedLeaseProbeSeparatesNativeOwnershipFromHardFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	holder := &OsLock{path: path}
	if !holder.acquire() {
		t.Fatal("could not obtain actual fixture lease")
	}
	t.Cleanup(holder.release)
	if !lockHeld(path, true) || !lockHeld(path) {
		t.Fatal("actual contention was not positively observed")
	}
	holder.release()
	if lockHeld(path, true) || lockHeld(path) {
		t.Fatal("released fixture lease was not observed as free")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if lockHeld(path, true) || !lockHeld(path) {
		t.Fatal("hard failure was not distinguished from peer contention")
	}
	if !isDir(path) {
		t.Fatal("probe changed unrelated entry")
	}
}
