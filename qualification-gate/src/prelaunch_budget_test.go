package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLaunchChecksCancellationAndRemainingBudgetBeforeStarting(t *testing.T) {
	enabled, stopped := endOnStop, stopping.Load()
	t.Cleanup(func() { endOnStop = enabled; stopping.Store(stopped) })
	endOnStop = true
	for _, cancel := range []bool{false, true} {
		stopping.Store(cancel)
		cmd := shellCommand("exit 0")
		if _, _, ok := capture(cmd, either(cancel, time.Second, time.Duration(0))); ok || cmd.Process != nil {
			t.Fatalf("query started with cancel=%v, process=%v", cancel, cmd.Process)
		}
		dir := t.TempDir()
		code, _, expired := runLogged("echo started>marker", false, dir, stepEnv(nil), filepath.Join(dir, "step.log"), either(cancel, 30.0, 1e-12))
		if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) || code != either(cancel, stepCancelExit, 124) || expired == cancel {
			t.Fatalf("cancel=%v, status=%d, expired=%v, marker=%v", cancel, code, expired, err)
		}
	}
}
