package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExplicitStepStopIsNotAWallClockTimeout(t *testing.T) {
	const child = "GATE_FIXTURE_STOP_STEP"
	if os.Getenv(child) == "1" {
		time.Sleep(30 * time.Second)
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := stepEnv(nil).with(child, "1")
	args := []string{self, "-test.run=^TestExplicitStepStopIsNotAWallClockTimeout$"}
	wasEnabled, wasStopping := endOnStop, stopping.Swap(false)
	endOnStop = true
	t.Cleanup(func() {
		endOnStop = wasEnabled
		stopping.Store(wasStopping)
	})

	log := filepath.Join(dir, "clock.log")
	code, _, timedOut := runLogged("timeout control", true, dir, env, log, 1, args...)
	if code == 0 || !timedOut || !strings.Contains(readText(log), "wall-clock cap") {
		t.Fatalf("the same command must really hit the clock when not cancelled: code=%d timeout=%t log=%q", code, timedOut, readText(log))
	}

	stopping.Store(true)
	log = filepath.Join(dir, "cancel.log")
	code, _, timedOut = runLogged("explicit stop", true, dir, env, log, 20, args...)
	tail := readText(log)
	if code == 0 || !strings.Contains(tail, "the gate was told to stop") {
		t.Fatalf("expected an explicit stop, not natural completion or a failed child start: code=%d log=%q", code, tail)
	}
	if timedOut || strings.Contains(tail, "wall-clock cap") {
		t.Fatalf("an explicit stop before the deadline is not a timeout: code=%d timeout=%t log=%q", code, timedOut, tail)
	}
}

func TestCancelledDependencyStepDoesNotStartTheNextWorkspace(t *testing.T) {
	wasStopping := stopping.Swap(false)
	t.Cleanup(func() { stopping.Store(wasStopping) })
	dir := t.TempDir()
	log := filepath.Join(dir, "dependency.log")
	if err := os.WriteFile(log, []byte("stopped: the gate was told to stop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, lane := range []string{"fetch", "lock"} {
		t.Run(lane, func(t *testing.T) {
			stopping.Store(false)
			selected := []*Workspace{{ID: "active", Kind: "go"}, {ID: "later", Kind: "go"}}
			var calls []string
			doc, code := forEach(dir, "HEAD", lane, selected, M{"status": "pass"}, now()+10, func(ws *Workspace, _ string) (M, int) {
				calls = append(calls, ws.ID)
				stopping.Store(true)
				return endRow(M{"workspace": ws.ID}, log, 130, false)
			})
			rows := objs(doc["workspaces"])
			if code != exitUsage || doc["status"] != "cancelled" || len(rows) != 2 ||
				rows[0]["status"] != "cancelled" || rows[1]["status"] != "not-run" || len(calls) != 1 || calls[0] != "active" {
				t.Errorf("a dependency stop must fence later work and remain cancellation: code=%d rows=%v commands=%v", code, doc, calls)
			}
		})
	}
}
