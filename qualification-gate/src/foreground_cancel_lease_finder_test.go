package main

import "testing"

// Exercise the same platform-neutral observer both cancel routes use, with
// real leases and no process capable of receiving a signal.
func TestCancelObserverNeedsBothForegroundLeasesReleased(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "foreground-held"
	asked := &OsLock{path: p("asked", id+".lock")}
	running := &OsLock{path: p("running", id+".lock")}
	for _, lease := range []*OsLock{asked, running} {
		if !lease.acquire() {
			t.Fatal("could not obtain fixture lease")
		}
		t.Cleanup(lease.release)
	}
	held := func() bool { return holdsIn("asked", id) || holdsIn("running", id) }
	if cancelProcess(1, held) {
		t.Fatal("both held leases falsely confirmed stopped")
	}
	running.release()
	if cancelProcess(1, held) {
		t.Fatal("the queued lease alone still prevents confirming the stop")
	}
	asked.release()
	if !cancelProcess(1, held) {
		t.Fatal("both released leases must confirm the stop")
	}
}
