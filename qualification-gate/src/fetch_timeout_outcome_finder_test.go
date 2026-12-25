package main

import (
	"slices"
	"testing"
)

func TestDependencyTimeoutRemainsVisibleAfterEarlierFailure(t *testing.T) {
	for _, lane := range []string{"fetch", "lock"} {
		t.Run(lane, func(t *testing.T) {
			run := func(secondStatus string, secondExit int) (M, int, []string) {
				selected := []*Workspace{
					{ID: "failed", Dir: "one", Kind: "cargo"},
					{ID: "second", Dir: "two", Kind: "cargo"},
					{ID: "last", Dir: "three", Kind: "cargo"},
				}
				var called []string
				reply, code := forEach(t.TempDir(), "HEAD", lane, selected, M{"status": "pass"}, now()+30, func(ws *Workspace, _ string) (M, int) {
					called = append(called, ws.ID)
					status, exit := "pass", exitOK
					switch ws.ID {
					case "failed":
						status, exit = "fail", exitFailed
					case "second":
						status, exit = secondStatus, secondExit
					}
					return M{"workspace": ws.ID, "kind": ws.Kind, "status": status}, exit
				})
				return reply, code, called
			}
			if reply, code, called := run("pass", exitOK); code != exitFailed || str(reply, "status") != "fail" ||
				!slices.Equal(called, []string{"failed", "second", "last"}) {
				t.Fatalf("ordinary earlier failure must still fail the request without stopping later work: exit=%d reply=%v called=%v", code, reply, called)
			}
			reply, code, called := run("timeout", exitTimeout)
			rows := objs(reply["workspaces"])
			if len(rows) != 3 || str(rows[0], "status") != "fail" || str(rows[1], "status") != "timeout" ||
				str(rows[2], "status") != "not-run" || !slices.Equal(called, []string{"failed", "second"}) {
				t.Fatalf("keep the first failure and report the later timeout and skipped work separately: rows=%v called=%v", rows, called)
			}
			if code != exitTimeout || str(reply, "status") != "timeout" {
				t.Fatalf("request stopped by timeout cannot report only an ordinary failure: exit=%d reply=%v", code, reply)
			}
		})
	}
}
