package e2e_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestRev5OneDoorToCILinearDispatchAndReconciliation(t *testing.T) {
	b := newBox(t)
	_, ghLog := b.installMockGH()
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("fail", "1"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	b.commit("red class a")
	b.git("remote", "add", "origin", "https://github.com/example/app.git") // CI starts only where public is verifiable

	// Standalone `dispatch` subcommand MUST NOT exist.
	dcode, _, _ := b.gate("dispatch")
	if dcode == 0 {
		t.Fatal("standalone dispatch subcommand must not exist")
	}

	// 1. Red Class A blocks compile AND CI dispatch.
	code, reply := b.ciJSON("ci")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("expected class-a-failed, got %d %v", code, reply)
	}
	if _, err := os.Stat(ghLog); err == nil {
		t.Fatal("red Class A must never call gh workflow run")
	}

	// 2. Green Class A + red compile blocks CI dispatch.
	b.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("fail", "1")}}},
	})
	b.commit("red compile")
	code, reply = b.ciJSON("ci")
	if code == 0 {
		t.Fatalf("expected failure on red compile, got %v", reply)
	}
	if _, err := os.Stat(ghLog); err == nil {
		t.Fatal("red compile must never call gh workflow run")
	}

	// 3. Green Class A + green compile dispatches gh workflow run ONCE with exact SHA & tree.
	b.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	sha := b.commit("green ci")
	tree := b.git("rev-parse", "HEAD^{tree}")
	code, reply = b.ciJSON("ci")
	if code != 0 || reply["final"] != "dispatched" || reply["to"] != "ci" {
		t.Fatalf("expected green --to ci dispatch, got %d %v", code, reply)
	}
	disp, _ := reply["dispatch"].(map[string]any)
	if disp["status"] != "dispatched" || disp["commit"] != sha || disp["tree"] != tree {
		t.Fatalf("unexpected dispatch record: %v", disp)
	}
	runs := func() (lines []string) { // the visibility checks before it are gh api calls, not starts
		raw, _ := os.ReadFile(ghLog)
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if strings.Contains(line, "/dispatches") { // REST dispatch (B3), not `gh workflow run`
				lines = append(lines, line)
			}
		}
		return lines
	}
	ghCalls, _ := os.ReadFile(ghLog)
	lines := runs()
	if len(lines) != 1 || !strings.Contains(lines[0], "inputs[expected_sha]="+sha) || !strings.Contains(lines[0], "inputs[expected_tree]="+tree) ||
		!strings.Contains(lines[0], "X-GitHub-Api-Version: 2026-03-10") || !strings.Contains(lines[0], "inputs[request_id]="+fmt.Sprint(disp["run_id"])) {
		t.Fatalf("unexpected gh calls: %q", string(ghCalls))
	}
	// B3: the run GitHub named is bound to this request by one create-only ref whose commit carries the record,
	// field for field as RightKit reads it.
	bound := "refs/rightkit-gate-starts/" + fmt.Sprint(disp["run_id"])
	record := `{"schema":"rightkit.gate-start/1","repo":"example/app","workflow":".github/workflows/ci.yml","ref":"refs/heads/main","sha":"` + sha +
		`","tree":"` + tree + `","request_id":"` + fmt.Sprint(disp["run_id"]) + `","run":{"id":27100000001,"attempt":1}}`
	if disp["workflow_run_id"] != 27100000001.0 || disp["binding"] != bound || !strings.Contains(string(ghCalls), "git/commits -f message="+record+" -f tree="+tree) ||
		!strings.Contains(string(ghCalls), "git/refs -f ref="+bound+" -f sha=c0ffee0000000000000000000000000000000001") {
		t.Fatalf("the CI run is not bound to the request: %v\n%s", disp, ghCalls)
	}

	// 6. Resident `gate run --to ci` dispatches inside `gate serve` after queued broker jobs pass.
	bSvc := newBox(t)
	_, svcGHLog := bSvc.installMockGH()
	bSvc.write("app/a.txt", "resident-ci\n")
	bSvc.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	svcSHA := bSvc.commit("resident ci dispatch")
	bSvc.git("remote", "add", "origin", "https://github.com/example/app.git")
	bSvc.startServices()
	code, svcReply := bSvc.runJSON("ci")
	if code != 0 || svcReply["status"] != "dispatched" || svcReply["to"] != "ci" {
		t.Fatalf("resident gate run --to ci failed: code=%d reply=%v", code, svcReply)
	}
	svcDisp, _ := svcReply["dispatch"].(map[string]any)
	if svcDisp["status"] != "dispatched" || svcDisp["commit"] != svcSHA {
		t.Fatalf("resident --to ci dispatch record unexpected: %v", svcDisp)
	}
	if raw, err := os.ReadFile(svcGHLog); err != nil || !strings.Contains(string(raw), "inputs[expected_sha]="+svcSHA) {
		t.Fatalf("resident --to ci did not dispatch via gh: %v %q", err, string(raw))
	}

}
