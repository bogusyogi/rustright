//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// TestJourneyP153InterruptEndsTheCheck (26 December 2026): Ctrl-C on a running gate ends it, and the step it had started with it.
func TestJourneyP153InterruptEndsTheCheck(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "x\n")
	hold := j.held(filepath.Join(j.tmp, "hold-build"))
	j.writeConfig(map[string]any{"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("hold", hold)}})}})
	j.commit("a build that is interrupted at its step")
	building := j.start(j.repo, "build", "--workspace", "ws")
	building.reaches("the build is at its step", func() bool { return readOr(hold+".pid") != "" })
	step, err := strconv.Atoi(readOr(hold + ".pid"))
	if err != nil {
		t.Fatal(err)
	}
	if err := building.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if code := building.ends(); code == 0 {
		t.Errorf("an interrupted build passed:\n%s%s", building.out(), building.err())
	}
	until(t, "the step of the interrupted build is gone", func() bool { return syscall.Kill(step, 0) != nil })
}
