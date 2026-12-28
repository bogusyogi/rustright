package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFetchTimeoutDoesNotResolveRemainingLocks(t *testing.T) {
	repo := initFetchRepo(t, map[string]string{
		"ready/pnpm-lock.yaml":     "ready\n",
		"remaining/pnpm-lock.yaml": "remaining\n",
	})
	trace := filepath.Join(t.TempDir(), "git-trace")
	t.Setenv("GIT_TRACE", filepath.ToSlash(trace))
	selected := []*Workspace{
		{ID: "ready", Dir: "ready", Kind: "node"},
		{ID: "expired", Dir: ".", Kind: "go"},
		{ID: "remaining", Dir: "remaining", Kind: "node"},
		{ID: "same-as-ready", Dir: "ready", Kind: "node"},
	}
	var called []string
	reply, code := forEach(repo, "HEAD", "fetch", selected, M{"status": "pass"}, now()+30, func(ws *Workspace, _ string) (M, int) {
		called = append(called, ws.ID)
		if ws.ID == "expired" {
			return M{"workspace": ws.ID, "kind": ws.Kind, "status": "timeout", "log": "synthetic.log"}, exitTimeout
		}
		return M{"workspace": ws.ID, "kind": ws.Kind, "status": "pass"}, exitOK
	})
	if code != exitTimeout || str(reply, "status") != "timeout" || !slices.Equal(called, []string{"ready", "expired"}) {
		t.Fatalf("exit=%d status=%v calls=%v", code, reply["status"], called)
	}
	rows := objs(reply["workspaces"])
	if len(rows) != len(selected) {
		t.Fatalf("rows=%v; want one row for every selected workspace", rows)
	}
	for i, status := range []string{"pass", "timeout", "not-run", "not-run"} {
		row := rows[i]
		if str(row, "workspace") != selected[i].ID || str(row, "kind") != selected[i].Kind || str(row, "status") != status ||
			(status == "not-run" && (row["log"] != nil || row["reason"] != nil || str(row, "tail") != "the time was over before its turn")) {
			t.Errorf("row %d: got %v, want %s %s %s", i, row, selected[i].ID, selected[i].Kind, status)
		}
	}
	run := readText(trace)
	if strings.Count(run, "HEAD:ready/pnpm-lock.yaml") != 1 || strings.Contains(run, "HEAD:remaining/pnpm-lock.yaml") {
		t.Fatalf("only the pre-timeout workspace may resolve its lock; git trace:\n%s", run)
	}
}
