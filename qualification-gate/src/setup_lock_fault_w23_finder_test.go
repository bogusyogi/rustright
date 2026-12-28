package main

import (
	"os"
	"strings"
	"testing"
)

func TestSetupNamesAnUnopenableLockWithoutSpendingTheDeadline(t *testing.T) {
	name, product, run := setupLockFixture(t)
	if err := os.Mkdir(name, 0o755); err != nil {
		t.Fatal(err)
	}
	polls := 0
	rows, ok := run(func() float64 {
		polls++
		return either(polls == 1, 30., 0.) // hard upper bound keeps the old failure fast, without sleeps on the corrected path
	})
	if ok || len(rows) != 1 || rows[0]["status"] != "fail" || rows[0]["timed_out"] != false ||
		!strings.HasPrefix(str(rows[0], "tail"), "lock-fault:") || !strings.Contains(str(rows[0], "tail"), name) ||
		polls > 1 || exists(product) {
		t.Fatalf("persistent lock fault was handled as queue contention or setup started: %v, polls=%d", rows, polls)
	}
}
