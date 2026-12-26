//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestJourneyP153InterruptEndsTheCheck: Ctrl-C on a running gate ends it, and the check it started is gone within 5 s.
func TestJourneyP153InterruptEndsTheCheck(t *testing.T) {
	j := newJourney(t)
	j.step("an interrupt ends a running build and its check within 5 s", func(t *testing.T) {
		hold := filepath.Join(j.tmp, "p153-hold")
		_ = j.held(hold)
		j.plan(planOf(nil, map[string]any{"id": "slow", "dir": ".", "build": []string{stepCmd("hold", hold)}}))
		building := j.start(j.repo, "build", "--workspace", "slow")
		var checkPid float64
		until(t, "the check is at work", func() bool {
			at, _ := j.ask(0, "status", "--folder", j.repo)["running"].([]any)
			if len(at) == 1 {
				checkPid, _ = at[0].(map[string]any)["pid"].(float64)
			}
			return len(at) == 1
		})
		if err := building.cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		select {
		case <-building.ended:
		case <-time.After(5 * time.Second):
			t.Fatalf("a build interrupted with Ctrl-C did not end within 5 s\n%s%s", building.out(), building.err())
		}
		if checkPid > 1 {
			for end := time.Now().Add(5 * time.Second); syscall.Kill(int(checkPid), 0) == nil && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			}
			if syscall.Kill(int(checkPid), 0) == nil {
				t.Errorf("the check %d of the interrupted build is still running", int(checkPid))
			}
		}
	})
}
