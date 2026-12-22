package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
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

// arrived is when this run came, and turns how often it has waited: the parts of one build keep the build's place in line. Each part
// joined the back of it, and ViewRight's five waited 973 s for 16 s of work (22 December 2026).
var arrived, turns = time.Now(), atomic.Int64{}

// inTurn takes a lock in the order its runs came: each waiter holds a ticket named by its run's arrival beside the lock, and only
// the oldest tries the lock. The ticket of a waiter that died is held by nobody, and is removed. Call leave when done waiting.
// A waiter says on stderr what it waits for and how many are in front, and at the end how long it took.
func (l *OsLock) inTurn(what string) (try func() bool, leave func()) {
	dir, came, told := l.path+".queue", time.Now(), false
	mine := &OsLock{path: filepath.Join(dir, fmt.Sprintf("%020d-%d", arrived.UnixNano()+turns.Add(1), os.Getpid()))}
	acquireSoon(mine)
	return func() bool {
			front, held := 0, false
			waiting, _ := os.ReadDir(dir) // by name
			for _, w := range waiting {
				older := filepath.Join(dir, w.Name())
				if older >= mine.path {
					break
				} else if lockHeld(older) {
					if front, held = front+1, true; told {
						break // how many was said already: one in front is enough to wait
					}
				} else {
					_ = os.Remove(older)
				}
			}
			if !held && l.acquire() {
				return true
			}
			if !told {
				told = true
				eprint(fmt.Sprintf("waiting for %s, %d in front", what, front+1))
			}
			return false
		}, func() {
			mine.release()
			_ = os.Remove(mine.path)
			if told {
				eprint(fmt.Sprintf("waited %.0f s for %s", time.Since(came).Seconds(), what))
			}
		}
}
