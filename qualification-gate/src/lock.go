package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// lockHeld is true when some live process holds that lock.
func lockHeld(path string) bool {
	probe := &OsLock{path: path}
	if probe.acquire() {
		probe.release()
		return false
	}
	return true
}

// acquireSoon takes a lock, allowing for a client that is holding it for an instant to ask whether anyone else does.
func acquireSoon(lock *OsLock) bool {
	for attempt := 0; attempt < 10; attempt++ {
		if lock.acquire() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// inTurn takes a lock in the order its waiters came: each holds a ticket named by its arrival beside the lock, and only
// the oldest tries the lock. The ticket of a waiter that died is held by nobody, and is removed. Call leave when done waiting.
func (l *OsLock) inTurn() (try func() bool, leave func()) {
	dir := l.path + ".queue"
	mine := &OsLock{path: filepath.Join(dir, fmt.Sprintf("%020d-%d", time.Now().UnixNano(), os.Getpid()))}
	acquireSoon(mine)
	return func() bool {
			waiting, _ := os.ReadDir(dir) // by name
			for _, w := range waiting {
				older := filepath.Join(dir, w.Name())
				if older >= mine.path {
					break
				} else if lockHeld(older) {
					return false
				}
				_ = os.Remove(older)
			}
			return l.acquire()
		}, func() {
			mine.release()
			_ = os.Remove(mine.path)
		}
}
