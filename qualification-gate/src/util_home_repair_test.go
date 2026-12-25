package main

import (
	"os"
	"testing"
)

// TestP187 the account's record of the gate's home is read once, not at every path (P187, 26 December 2026).
func TestP187(t *testing.T) {
	t.Setenv("GATE_HOME", "")
	saved := readHomeRecord
	t.Cleanup(func() {
		readHomeRecord = saved
		homeMemo.Lock()
		homeMemo.key, homeMemo.value = "", ""
		homeMemo.Unlock()
	})
	homeMemo.Lock()
	homeMemo.key, homeMemo.value = "", ""
	homeMemo.Unlock()
	reads := 0
	readHomeRecord = func(string) ([]byte, error) { // the real record is not read
		reads++
		return nil, os.ErrNotExist
	}
	for i := 0; i < 50; i++ {
		_ = p("runs")
	}
	if reads > 1 {
		t.Errorf("the account's record was read %d times for 50 paths", reads)
	}
}
