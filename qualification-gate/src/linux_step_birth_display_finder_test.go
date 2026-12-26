//go:build linux

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestLinuxStepStatusUsesBirthTicksNotWallDisplay(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	id, pid := "birth-display-fixture", os.Getpid()
	live := leaderStart(pid)
	birth, display, tagged := strings.Cut(live, "|")
	ticks, err := strconv.ParseUint(strings.TrimPrefix(birth, "ticks:"), 10, 64)
	if !tagged || !strings.HasPrefix(birth, "ticks:") || err != nil || ticks == 0 {
		t.Fatalf("the live Linux fixture needs /proc boot ticks: %q", live)
	}
	for _, tc := range []struct {
		name, recorded string
		listed         bool
	}{
		{"exact record", live, true},
		{"same birth, changed display", birth + "|previous clock display", true},
		{"same birth, missing display", birth + "|", true},
		{"different birth, same display", fmt.Sprintf("ticks:%d|%s", ticks+1, display), false},
		{"malformed birth, same display", "ticks:not-a-number|" + display, false},
		{"unproven birth despite matching display", display, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := writeBytes(stepsOf(id), fmt.Appendf(nil, "%d %s\n", pid, tc.recorded)); err != nil {
				t.Fatal(err)
			}
			want := either(tc.listed, fmt.Sprintf("process %d", pid), "")
			if got := stepsLeft(id); got != want {
				t.Errorf("same live PID with record %q: got %q, want %q", tc.recorded, got, want)
			}
		})
	}
}
