package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// flagStandInsT isolates the gate's home and puts stand-ins for osascript and Pulse first on the PATH. Their notices and chat go to the
// test's own ledger, never to Adrian's screen or chat, as the e2e harness does. It returns the ledger's path.
func flagStandInsT(t *testing.T) string {
	t.Helper()
	isolatedGate(t)
	t.Setenv("GITHUB_ACTIONS", "")
	dir := t.TempDir()
	ledger := filepath.Join(dir, "ledger")
	t.Setenv("GATE_TEST_LEDGER", ledger)
	writeFakeTool(t, dir, "osascript", `echo "$@" >> "$GATE_TEST_LEDGER.notices"`, `@(echo %*) >> "%GATE_TEST_LEDGER%.notices"`)
	writeFakeTool(t, dir, "pulse", `{ echo "$@"; cat; } >> "$GATE_TEST_LEDGER.chat"`, `@(echo %* & more) >> "%GATE_TEST_LEDGER%.chat"`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return ledger
}

// TestFlagsOfNamesTheLongBuildAndTheLongWait proves a build of ten minutes of work and a wait of thirty minutes in line are each named,
// and a build under both limits is not (OD-30, 26 December 2026).
func TestFlagsOfNamesTheLongBuildAndTheLongWait(t *testing.T) {
	long := flagsOf(M{"repo": "/work/app", "commit": "abcdef1234567", "worked_seconds": 600.0, "in_line_seconds": 1800.0})
	if len(long) != 2 || !strings.Contains(long[0], "worked over 10 minutes") || !strings.Contains(long[1], "waited in line over 30 minutes") {
		t.Errorf("the long build and the long wait are named as %q", long)
	}
	if short := flagsOf(M{"repo": "/work/app", "commit": "abcdef1234567", "worked_seconds": 599.0, "in_line_seconds": 1799.0}); len(short) != 0 {
		t.Errorf("a build under both limits is flagged: %q", short)
	}
}

// TestALongWaitIsToldWhileItWaits proves a wait that passes thirty minutes is told while it is still going, once, and not again on the
// next tick (OD-30, 26 December 2026). The ticks are fractions of a second; the figure comes from the row itself.
func TestALongWaitIsToldWhileItWaits(t *testing.T) {
	told := make(chan string, 8)
	stop := tellFlags(10*time.Millisecond, func() M {
		return M{"repo": "/work/app", "commit": "abcdef1234567", "in_line_seconds": 1800.0}
	}, func(flag string) { told <- flag })
	defer stop()
	select {
	case flag := <-told:
		if !strings.Contains(flag, "waited in line over 30 minutes") {
			t.Errorf("the wait is told as %q", flag)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a wait of thirty minutes was not told while it went on")
	}
	time.Sleep(60 * time.Millisecond)
	if again := len(told); again != 0 {
		t.Errorf("the same wait was told %d more times", again)
	}
}

// TestALongFlagReachesPulse proves a flag for a long build and a flag for a long wait each go to Adrian's watchdog chat through Pulse's
// helper, and are written to logs/flags.log (OD-30, 26 December 2026). The helper is a stand-in first on the PATH.
func TestALongFlagReachesPulse(t *testing.T) {
	ledger := flagStandInsT(t)
	for _, row := range []M{
		{"repo": "/work/app", "commit": "abcdef1234567", "worked_seconds": 600.0},
		{"repo": "/work/app", "commit": "abcdef1234567", "in_line_seconds": 1800.0},
	} {
		tellAdrian(flagsOf(row)[0])
	}
	chat, err := os.ReadFile(ledger + ".chat")
	if err != nil {
		t.Fatalf("Pulse's stand-in was not called: %v", err)
	}
	for _, want := range []string{"watchdog", "worked over 10 minutes", "waited in line over 30 minutes"} {
		if !strings.Contains(string(chat), want) {
			t.Errorf("the flags did not reach the watchdog chat with %q: %q", want, chat)
		}
	}
	logged, _ := os.ReadFile(p("logs", "flags.log"))
	for _, want := range []string{"worked over 10 minutes", "waited in line over 30 minutes"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("the flag %q is not in logs/flags.log: %q", want, logged)
		}
	}
}

// TestDoctorListsOnlyTheDaysFlags proves gate doctor lists the flags of builds from the last 24 hours, and none of an older build
// (cli.go, OD-30, 26 December 2026).
func TestDoctorListsOnlyTheDaysFlags(t *testing.T) {
	isolatedGate(t)
	ensureHome()
	if err := os.MkdirAll(filepath.Dir(p("logs", "builds.jsonl")), 0o755); err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for _, row := range []M{
		{"at": now() - 25*3600, "repo": "/work/old-app", "commit": "aaaaaaaaaaaaaaaa", "worked_seconds": 700.0},
		{"at": now(), "repo": "/work/new-app", "commit": "bbbbbbbbbbbbbbbb", "worked_seconds": 700.0},
	} {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(append(raw, '\n'))
	}
	if err := os.WriteFile(p("logs", "builds.jsonl"), []byte(lines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() { cmdDoctor(nil) })
	if !strings.Contains(out, "FLAG  new-app at") {
		t.Errorf("the flag of today's build is not listed: %q", out)
	}
	if strings.Contains(out, "old-app") {
		t.Errorf("the flag of a build from 25 hours ago is listed: %q", out)
	}
}
