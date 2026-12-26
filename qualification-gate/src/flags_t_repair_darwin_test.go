package main

import (
	"os"
	"strings"
	"testing"
)

// TestALongFlagReachesTheNotice proves a flag for a long build and a flag for a long wait are each put on Adrian's screen as a
// notification on the Mac, through osascript (OD-30, 26 December 2026). The osascript is a stand-in, so the notices go to the test's ledger.
func TestALongFlagReachesTheNotice(t *testing.T) {
	ledger := flagStandInsT(t)
	for _, row := range []M{
		{"repo": "/work/app", "commit": "abcdef1234567", "worked_seconds": 600.0},
		{"repo": "/work/app", "commit": "abcdef1234567", "in_line_seconds": 1800.0},
	} {
		tellAdrian(flagsOf(row)[0])
	}
	notices, err := os.ReadFile(ledger + ".notices")
	if err != nil {
		t.Fatalf("osascript's stand-in was not called: %v", err)
	}
	for _, want := range []string{"worked over 10 minutes", "waited in line over 30 minutes"} {
		if !strings.Contains(string(notices), want) {
			t.Errorf("the notices do not carry %q: %q", want, notices)
		}
	}
}
