//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// treeBox is a detached build whose one step starts two long-running programs, and the files they name themselves in.
func treeBox(t *testing.T) (*envBox, string, []string) {
	t.Helper()
	b := newBox(t)
	b.write("src.txt", "x\n")
	pids := []string{filepath.Join(b.tmp, "one.pid"), filepath.Join(b.tmp, "two.pid")}
	two := stepCmd("child", pids[0], "60") + " & " + stepCmd("child", pids[1], "60") + " & wait"
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"}, "b": []string{two}}},
	})
	b.commit("a step that starts two programs")
	id := detached(t, b, "build", "--workspace", "ws")
	for _, file := range pids {
		for end := time.Now().Add(60 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if _, err := os.Stat(file); err == nil {
				break
			} else if time.Now().After(end) {
				t.Fatalf("the step never started %s", file)
			}
		}
	}
	return b, id, pids
}

func pidsGone(t *testing.T, files []string, extra ...int) {
	t.Helper()
	pids := append([]int{}, extra...)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		pids = append(pids, n)
	}
	for _, pid := range pids {
		for end := time.Now().Add(15 * time.Second); pidAlive(pid); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("process %d is still running", pid)
			}
		}
	}
}

// Cancelling a detached run ends the run's process and every program its step started: no orphan is left.
func TestDetachCancelEndsTheWholeProcessTree(t *testing.T) {
	b, id, pidFiles := treeBox(t)
	pid := int(runStatusOf(t, b, id)["pid"].(float64))
	if code, out, errOut := b.gate("cancel", id); code != 0 {
		t.Fatalf("gate cancel: %d %s %s", code, out, errOut)
	}
	pidsGone(t, pidFiles, pid)
	doc := runStatusOf(t, b, id)
	if doc["state"] != "cancelled" || doc["exit_code"] != float64(2) {
		t.Fatalf("the cancelled run: %v", doc)
	}
	if code, _, _ := b.gate("wait", id, "--timeout", "10"); code != 2 {
		t.Fatalf("gate wait on a cancelled run: exit %d", code)
	}
	if code, _, _ := b.gate("cancel", id); code != 1 {
		t.Fatalf("a second cancel: exit %d", code)
	}
}

// A detached run killed outright, its whole group, is found dead by the next status or wait: it is cancelled, and the
// programs its step started, which lead sessions of their own, are ended.
func TestDetachKillingTheGroupLeavesNoChildProcess(t *testing.T) {
	b, id, pidFiles := treeBox(t)
	pid := int(runStatusOf(t, b, id)["pid"].(float64))
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := b.gate("wait", id, "--timeout", "60"); code != 2 {
		t.Fatalf("gate wait on a killed run: %d %s %s", code, out, errOut)
	}
	pidsGone(t, pidFiles, pid)
	if doc := runStatusOf(t, b, id); doc["state"] != "cancelled" || doc["exit_code"] != float64(2) {
		t.Fatalf("the killed run: %v", doc)
	}
}
