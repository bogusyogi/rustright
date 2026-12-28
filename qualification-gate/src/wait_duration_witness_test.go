package main

import (
	"strconv"
	"testing"
)

func TestWaitRefusesAnUnrepresentableTimeBudgetBeforePolling(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "fixture-ready-duration"
	recordEnd(id, M{"run_id": id}, "pass", exitOK, "")
	before := readText(detachFile(id))
	for _, invalid := range []string{"-1", "9223372037"} {
		if got := cmdWait([]string{id, "--timeout", invalid}); got != exitUsage {
			t.Errorf("invalid time budget %s returned %d, expected usage refusal", invalid, got)
		}
	}
	if got := cmdWait([]string{id, "--timeout", "0"}); got != exitTimeout {
		t.Errorf("legacy zero budget changed: exit=%d", got)
	}
	if got := cmdWait([]string{id}); got != exitOK {
		t.Errorf("default budget no longer admits a ready valid receipt: exit=%d", got)
	}
	if strconv.IntSize == 64 {
		if got := cmdWait([]string{id, "--timeout", "9223372036"}); got != exitOK {
			t.Errorf("largest representable whole-second budget lost a ready receipt: exit=%d", got)
		}
	}
	if readText(detachFile(id)) != before {
		t.Fatal("wait changed the prior terminal receipt")
	}
}
