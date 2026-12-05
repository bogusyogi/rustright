package main

import (
	"path/filepath"
	"time"
)

func dirOf(path string) string { return filepath.Dir(path) }

// lockHeld is true when some live process holds that lock.
func lockHeld(path string) bool {
	probe := &OsLock{path: path}
	if probe.acquire() {
		probe.release()
		return false
	}
	return true
}

// acquireSoon takes a lock, allowing for a client that is holding it for an
// instant to ask whether anyone else does.
func acquireSoon(lock *OsLock) bool {
	for attempt := 0; attempt < 10; attempt++ {
		if lock.acquire() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}
