package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func pendingObserver() *historyWriter {
	return &historyWriter{native: "00000000000000000001-abcdef", route: "preflight", started: time.Unix(1, 0), enrolling: true, frames: make(chan []byte, 256), done: make(chan bool, 1)}
}

func TestLateEnrollmentPreservesEarlyEvents(t *testing.T) {
	h := pendingObserver()
	at := h.started
	h.emit("gate.execution.open", at, M{"detached": true}, "")
	h.repoKey = "repo"
	h.sha = strings.Repeat("a", 40)
	h.emit("gate.stage.open", at.Add(time.Second), M{"class": "preflight"}, "")
	h.sha = strings.Repeat("b", 40)
	h.emit("gate.stage.close", at.Add(2*time.Second), M{"class": "preflight"}, "fail")
	h.terminal(h.native, "fail", 1, M{"status": "fail"})
	if len(h.frames) != 0 {
		t.Fatal("unvalidated frame")
	}
	origin := strings.Repeat("c", 32)
	h.enroll(true, origin, strings.Repeat("d", 32), map[string]string{"repo": "github.com/example/product"})
	if len(h.frames) != 4 {
		t.Fatalf("got %d frames", len(h.frames))
	}
	for i, kind := range []string{"gate.execution.open", "gate.stage.open", "gate.stage.close", "gate.terminal.observed"} {
		var e historyEvent
		if err := json.Unmarshal(<-h.frames, &e); err != nil {
			t.Fatal(err)
		}
		if e.Kind != kind || e.Seq != int64(i+1) || e.Origin != origin || e.Run != "gate:v1:"+origin+":"+h.native {
			t.Fatalf("wrong identity at %d", i)
		}
		if i == 0 && e.Repo != "" || i == 1 && (e.Commit != strings.Repeat("a", 40) || e.Repo != "github.com/example/product" || e.At != historyStamp(at.Add(time.Second))) || i == 3 && e.Outcome != "fail" {
			t.Fatalf("changed context at %d", i)
		}
	}
}

func TestPendingEnrollmentRefusalAndBound(t *testing.T) {
	h := pendingObserver()
	for i := 0; i < 300; i++ {
		h.emit("gate.input.observed", h.started, M{}, "")
	}
	h.terminal(h.native, "fail", 1, M{})
	if len(h.pending) != 256 || h.lost != 45 || h.pending[255].kind != "gate.terminal.observed" {
		t.Fatal("lost terminal or exceeded limit")
	}
	h.enroll(false, "", "", nil)
	if len(h.frames) != 0 || h.pending != nil || !h.disabled {
		t.Fatal("invalid enrollment retained frames")
	}
}

func TestDesktopRequestAndEffectiveHistory(t *testing.T) {
	cfg := &Config{Workspaces: []Workspace{{ID: "shell", DevEntry: "example-dev"}, {ID: "example-dev", PrivateDesktop: true}}}
	for _, tc := range []struct {
		release bool
		want    string
	}{{false, "example-dev"}, {true, "shell"}} {
		h := pendingObserver()
		h.route = "build"
		h.enroll(true, strings.Repeat("c", 32), strings.Repeat("d", 32), nil)
		requested := []string{"shell"}
		h.snapshot(&stageRun{cfg: cfg}, requested)
		ids, err := cfg.buildIDs(requested, tc.release, false, "windows")
		if err != nil || len(ids) != 1 {
			t.Fatal(ids, err)
		}
		h.selection([]*Workspace{cfg.workspace(ids[0])})
		h.terminal(h.native, "pass", 0, M{})
		if len(h.frames) != 4 {
			t.Fatalf("expected snapshot, request, selection and terminal, got %d", len(h.frames))
		}
		for i, want := range []string{"", "shell", tc.want, ""} {
			var e historyEvent
			if err := json.Unmarshal(<-h.frames, &e); err != nil {
				t.Fatal(err)
			}
			if e.Run != h.request || e.Seq != int64(i+1) || str(e.Data, "workspace") != want ||
				i == 1 && e.Data["selection"] != "requested" || i == 2 && e.Data["selection"] != "effective" ||
				i == 3 && e.Kind != "gate.terminal.observed" {
				t.Fatal(e)
			}
		}
	}
}
