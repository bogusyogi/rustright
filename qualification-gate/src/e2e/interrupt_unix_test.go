//go:build !windows

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// From the review of 9c854ca on the Dell, 11 December 2026 (finding 1.9). gate ci watched for an interrupt only
// once Class A was over. Before that, Ctrl-C ended the gate and left the check it had started running on, in a
// session of its own, still writing to the check copy. (On Windows the step's Job Object ends with the gate.)
func TestInterruptGateCIEndsTheCheckItHasRunning(t *testing.T) {
	b := newBox(t)
	pidFile := filepath.Join(b.tmp, "check.pid")
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "slow", "reads": []string{"ws1"}, "cmd": stepCmd("child", pidFile, "60")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("a check that takes a minute")
	c := exec.Command(b.bin, "ci", b.repo, "--to", "check")
	c.Env = b.envList()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	var check int
	waitFor(t, "the check to start", func() bool {
		raw, _ := os.ReadFile(pidFile)
		check, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return check > 0
	})
	if err := c.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("an interrupted gate ci answered as if it had passed")
		}
	case <-time.After(20 * time.Second):
		_ = c.Process.Kill()
		t.Fatal("gate ci was still running 20 s after the interrupt")
	}
	for deadline := time.Now().Add(5 * time.Second); pidAlive(check); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(check, syscall.SIGKILL)
			t.Fatalf("the check (pid %d) was left running after gate ci was interrupted", check)
		}
	}
}
