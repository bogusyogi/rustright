package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// lockFaultFor is how long a lock's file may fail to open before whoever waits for it is told why, and stops waiting.
var lockFaultFor = 10 * time.Second

// lockFault is why a lock's file could not be opened, and since when. That is no other run holding it, and waiting does not mend it.
type lockFault struct {
	err   error
	since time.Time
}

func (f *lockFault) note(err error) {
	if err != nil && f.err == nil {
		f.since = time.Now()
	}
	f.err = err
}

// lasting is a fault that has gone on for too long to be a file about to be removed, or nil.
func (f *lockFault) lasting() error {
	if f.err == nil || time.Since(f.since) < lockFaultFor {
		return nil
	}
	return fmt.Errorf("lock-fault: a lock's file cannot be opened, and no other run holds it: %w", f.err)
}

// OsLock holds one native handle. The kernel releases it if the process dies.
type OsLock struct {
	path    string
	last    bool          // it goes behind everyone who waits, whenever its run came
	yielded time.Duration // time already spent waiting for the single test compile turn
	floor   int64         // an admitted test compiler must stay behind these earlier app tickets
	handle  lockHandle
	lockFault
}

func (l *OsLock) release() {
	var none lockHandle
	if l.handle != none {
		closeLock(l.handle)
		l.handle = none
	}
}

// lockHeld is conservative unless the caller asks for proved peer contention.
func lockHeld(path string, onlyPeer ...bool) bool {
	probe := &OsLock{path: path}
	defer probe.release()
	return !probe.acquire() && (len(onlyPeer) == 0 || !onlyPeer[0] || probe.err == nil)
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
// A build that a test of another run starts comes just after that run, and not behind everyone who came since: Gate's own tests stood behind
// every app for each crate they compile, ran out of their hour twice, and kept a finished fix from the Dell for four hours (23 December 2026).
var arrived, turns = arrival(time.Now(), os.Getenv("GATE_ARRIVED")), atomic.Int64{}

// Only one test compiler may join the compile queue. On admission,
// protect the apps already there: they might have waited behind the
// previous test compiler, even if it died or ran an older Gate. Take one
// snapshot so later arrivals cannot keep pushing back a promoted test.
func afterWaitingApps(dir string, back int64) int64 {
	waiting, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return back // an unreadable queue is no reason to jump ahead
	}
	for i := len(waiting) - 1; i >= 0; i-- {
		name := waiting[i].Name()
		id, _, ok := strings.Cut(name, "-")
		ns, err := strconv.ParseInt(id, 10, 64)
		if ok && err == nil && len(id) == 20 && ns > 0 && ns < 1<<63-1 {
			// The app may be from the same clock tick, plus its turn counter.
			// Only live tickets set the floor, so stale files cannot extend it.
			ticket := &OsLock{path: filepath.Join(dir, name)}
			if ticket.acquire() {
				ticket.discardTicket()
				continue
			}
			return ns + 1
		}
	}
	return 0
}

func arrival(came time.Time, parent string) time.Time {
	ns, err := strconv.ParseInt(parent, 10, 64)
	if since := came.UnixNano() - ns; err != nil || since < 0 || since > int64(2*stepTimeoutS)*1e9 {
		return came
	} else {
		return time.Unix(0, ns+since/1e3) // the runs of one test keep their order
	}
}

// inTurn takes a lock in the order its runs came: each waiter holds a ticket named by its run's arrival beside the lock, and only
// the oldest tries the lock. The ticket of a waiter that died is held by nobody, and is removed. Call leave when done waiting.
// A waiter says on stderr what it waits for and how many are in front, and at the end how long it took.
func (l *OsLock) inTurn(what string) (try func() bool, leave func()) {
	dir, came, said, count := l.path+".queue", time.Now(), 0, time.Time{}
	ticketAt := func(place int64) *OsLock {
		return &OsLock{path: filepath.Join(dir, fmt.Sprintf("%020d-%d", place, os.Getpid()))}
	}
	mine := ticketAt(either(l.last, max(l.floor, came.UnixNano()), arrived.UnixNano()+turns.Add(1)))
	var noTicket lockHandle
	acquireSoon(mine)
	drop := func() {
		if mine.handle != noTicket {
			mine.discardTicket()
		}
	}
	return func() bool {
			if l.last && l.yielded+time.Since(came) >= testsWaitAtMost {
				l.last = false
				drop()
				mine = ticketAt(max(l.floor, arrived.UnixNano()+turns.Add(1)))
				acquireSoon(mine)
			}
			if mine.handle == noTicket && !mine.acquire() {
				l.note(mine.err)
				return false
			}
			waiting, blocked := os.ReadDir(dir) // by name
			if blocked != nil {
				l.note(blocked)
				return false
			}
			front, held, all := 0, false, !time.Now().Before(count) // all are counted every 5 s; between, one in front is enough to wait
			for _, w := range waiting {
				older := filepath.Join(dir, w.Name())
				if older >= mine.path {
					break
				}
				ticket := &OsLock{path: older}
				if ticket.acquire() {
					ticket.discardTicket()
				} else if ticket.err != nil {
					blocked = ticket.err
				} else if front, held = front+1, true; !all {
					break
				}
			}
			if held || blocked != nil {
				l.note(either(held, nil, blocked)) // behind a run that lives the wait is right, whatever else is there
			} else if l.acquire() {
				return true
			}
			if all {
				if count = time.Now().Add(5 * time.Second); front+1 != said {
					said = front + 1
					eprint(fmt.Sprintf("waiting for %s, %d in front", what, said))
				}
			}
			return false
		}, func() {
			drop()
			if said > 0 {
				eprint(fmt.Sprintf("waited %.0f s for %s", time.Since(came).Seconds(), what))
			}
		}
}
