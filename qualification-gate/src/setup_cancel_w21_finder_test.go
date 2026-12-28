package main

import (
	"os"
	"testing"
)

func TestSetupDoesNotLaunchOrRetireEvidenceOnceStopped(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(either(late, "stop while checking launch budget", "stop already requested"), func(t *testing.T) {
			f := newSetupStopFixture(t)
			stopping.Store(!late)
			rows, ok := f.run(func() float64 {
				if late {
					stopping.Store(true) // deterministic stop delivered while this admitted launch is being checked
				}
				return 30
			})
			if ok || len(rows) != 1 || rows[0]["status"] != "not-run" || rows[0]["reason"] != "cancelled" || rows[0]["timed_out"] == true {
				t.Fatalf("setup must record a real pre-launch stop, not execution or timeout: %v, %v", ok, rows)
			}
			if _, err := os.Stat(f.product); !os.IsNotExist(err) || readText(f.mark) != f.markBytes || readText(f.logPath) != f.logBytes {
				t.Fatalf("unstarted setup touched generated output, prior mark or log: %v, %q, %q", err, readText(f.mark), readText(f.logPath))
			}
		})
	}
}
