package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRev5StandardFloorAndVerdictTelemetry(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"_no_standard": true,
		"checks": []map[string]any{
			{"id": "custom-1", "cmd": stepCmd("pass"), "reads": []string{"app"}},
			{"id": "custom-2", "cmd": stepCmd("pass"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("missing floor")

	// With a floor pinned on the machine (floor.json), a list without it MUST fail before compile (G10/F3).
	b.pinFloor("pass")
	code, reply := b.ciJSON("compile")
	if code == 0 || reply["status"] != "bad-config" {
		t.Fatalf("missing standard floor must refuse as bad-config, got %d %v", code, reply)
	}

	// A floor entry that brings its own command (a no-op, a renamed or weakened check) MUST also refuse:
	// the list only names the floor, the gate gives its command.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "rightkit-standard-floor", "standard": true, "cmd": "echo ok"},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("noop floor")
	code, reply = b.ciJSON("compile")
	if code == 0 || reply["status"] != "bad-config" {
		t.Fatalf("no-op standard floor must refuse as bad-config, got %d %v", code, reply)
	}

	// Valid standard floor + repo-specific checks pass and emit Rev 5 verdict metadata.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "rightkit-standard-floor", "standard": true},
			{"id": "extra-check", "cmd": stepCmd("pass"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	sha := b.commit("valid floor")
	code, reply = b.ciJSON("compile")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("valid floor should pass: code=%d reply=%v", code, reply)
	}
	ca, _ := reply["class_a"].(map[string]any)
	if ca["budget_s"] != 180.0 || ca["within_budget"] != true {
		t.Fatalf("missing 180s Class A budget telemetry: %v", ca)
	}
	hash, _ := ca["step_list_sha256"].(string)
	if len(hash) != 64 {
		t.Fatalf("missing step_list_sha256 in Class A result: %v", ca)
	}
	if slow, _ := ca["slowest"].([]any); len(slow) == 0 || len(slow) > 3 {
		t.Fatalf("expected 1..3 slowest checks, got %v", ca["slowest"])
	}
	// Verify verdict file persisted on disk carries rule_ids, step_list_sha256, and slowest checks.
	vcode, vout, _ := b.gate("verdict-path", b.repo)
	if vcode != 0 {
		t.Fatalf("verdict-path failed: %d", vcode)
	}
	vpath := strings.ReplaceAll(strings.TrimSpace(vout), "{commit}", sha)
	raw, err := os.ReadFile(vpath)
	if err != nil {
		t.Fatalf("missing verdict file %s: %v", vpath, err)
	}
	var verdict map[string]any
	if err := json.Unmarshal(raw, &verdict); err != nil {
		t.Fatalf("invalid verdict json: %v", err)
	}
	if verdict["step_list_sha256"] != hash || verdict["budget_s"] != 180.0 {
		t.Fatalf("verdict missing Rev 5 fields: %v", verdict)
	}
	if code, out, _ := b.gate("stored", b.repo, "--to", "preflight"); code != 0 {
		t.Fatalf("complete preflight rejected: %s", out)
	}
	scans := verdict["scans"].([]any)
	verdict["scans"], verdict["scanCount"] = scans[1:], len(scans)-1
	altered, err := json.Marshal(verdict)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(vpath, altered, 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := b.gate("stored", b.repo, "--to", "preflight"); code == 0 {
		t.Fatal("stored accepted an incomplete scan list")
	}
}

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
	if _, err := os.Stat(ghLog); err == nil {
		t.Fatal("red compile must never call gh workflow run")
	}
	if code == 0 {
		t.Fatalf("expected failure on red compile, got %v", reply)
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

	// 4. Duplicate --to ci on same commit/tree MUST NOT double-dispatch (reuses recorded dispatch).
	code, reply2 := b.ciJSON("ci")
	if code != 0 {
		t.Fatalf("duplicate --to ci failed: %v", reply2)
	}
	disp2, _ := reply2["dispatch"].(map[string]any)
	if disp2["reused"] != true || disp2["run_id"] != disp["run_id"] {
		t.Fatalf("expected reused dispatch on duplicate --to ci, got %v", disp2)
	}
	ghCalls2, _ := os.ReadFile(ghLog)
	if len(runs()) != 1 {
		t.Fatalf("duplicate --to ci double-dispatched gh: %q", string(ghCalls2))
	}

	code, remote := b.ciJSON("ci-only")
	remoteDispatch, _ := remote["dispatch"].(map[string]any)
	remoteJobs, _ := remote["jobs"].([]any)
	if code != 0 || remote["to"] != "ci-only" || remote["final"] != "dispatched" || len(remoteJobs) != 0 || remoteDispatch["commit"] != sha || remoteDispatch["tree"] != tree || remoteDispatch["reused"] != true || remoteDispatch["run_id"] != disp["run_id"] || len(runs()) != 1 {
		t.Fatalf("ci-only must reuse the exact bound run without local jobs: %d %v", code, remote)
	}
	// 5. Pending (unknown outcome) dispatch refuses blind retry.
	b.write("app/a.txt", "pending-test\n")
	sha2 := b.commit("pending dispatch test")
	tree2 := b.git("rev-parse", "HEAD^{tree}")
	// Seed a pending record in GATE_HOME/dispatches/<rkey>/<sha2>/<tree2>-ci.yml.json
	_, vout, _ := b.gate("verdict-path", b.repo)
	rkey := filepath.Base(filepath.Dir(strings.TrimSpace(vout)))
	pendPath := filepath.Join(b.home, "dispatches", rkey, sha2, tree2+"-ci.yml-0d6e4079.json") // the workflow, and the first of the SHA-256 of its ref, "main"
	_ = os.MkdirAll(filepath.Dir(pendPath), 0o755)
	_ = os.WriteFile(pendPath, []byte(`{"status":"pending","run_id":"prev-unknown","commit":"`+sha2+`","tree":"`+tree2+`","workflow":"ci.yml"}`), 0o644)

	code, reply3 := b.ciJSON("ci")
	if code == 0 || reply3["status"] != "pending" {
		t.Fatalf("pending unknown dispatch must refuse blind retry, got %d %v", code, reply3)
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

	// 7. Private GitHub repository MUST be refused before gh workflow run.
	bPriv := newBox(t)
	privMockDir, privGHLog := bPriv.installMockGH()
	_ = os.WriteFile(filepath.Join(privMockDir, "gh-private"), []byte("1"), 0o644)
	bPriv.write("app/a.txt", "priv\n")
	bPriv.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	bPriv.commit("private repo test")
	bPriv.git("remote", "add", "origin", "https://github.com/bogusyogi/private-app.git")
	code, privReply := bPriv.ciJSON("ci")
	if code == 0 || privReply["status"] != "refused" {
		t.Fatalf("private repo must be refused for --to ci, got code=%d reply=%v", code, privReply)
	}
	if raw, _ := os.ReadFile(privGHLog); strings.Contains(string(raw), "/dispatches") {
		t.Fatalf("private repo called gh workflow run: %q", string(raw))
	}
}

func TestRev5SixtyMinuteCapG16AndFailedFingerprintProbe(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	// G16: no step may run longer than 60 minutes; a list that asks for more is refused, with no override.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"}, "timeout_s": 7200,
			"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")},
		}},
	})
	b.commit("over 60m")
	code, reply := b.ciJSON("build")
	if code == 0 || reply["status"] != "bad-config" || !strings.Contains(fmt.Sprint(reply["problems"]), "G16") {
		t.Fatalf("expected the step list refused for timeout_s=7200 (G16), got %d %v", code, reply)
	}
	if len(b.ledgerEvents("")) != 0 {
		t.Fatalf("a step ran under a list that asks for more than 60 minutes: %v", b.ledgerEvents(""))
	}

	// Failing fingerprint probe MUST fail closed instead of caching under an error string.
	b2 := newBox(t)
	b2.write("app/a.txt", "1\n")
	b2.writeConfig(map[string]any{
		"fingerprints": []string{stepCmd("fail", "1")},
		"checks":       []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces":   []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	b2.commit("broken fingerprint")
	code, reply = b2.ciJSON("build")
	if code == 0 || reply["status"] != "error" || !strings.Contains(reply["error"].(string), "fingerprint") {
		t.Fatalf("expected fail-closed fingerprint error, got %d %v", code, reply)
	}
}

// B3 (orthic#36 7651955997; reviewer O24 7658170753): a CI run the gate cannot bind to its request is never
// answered as dispatched, and however often it is asked again, GitHub is asked to start a run once: an unknown
// outcome waits to be reconciled, a known run that is unbound has only its binding written again, and a record
// from before runs were bound is not taken as a pass.
func TestRev5ACIRunThatCannotBeBoundIsNeverDispatchedTwice(t *testing.T) {
	for _, tc := range []struct{ flag, status, says string }{
		{"gh-ref-exists", "unbound", "was not created"},
		{"gh-no-run-id", "pending", "names no workflow run"},
		{"gh-dispatch-fails", "pending", "whether GitHub started a run is unknown"},
		{"legacy", "pending", "never bound to its request"},
	} {
		b := newBox(t)
		mockDir, ghLog := b.installMockGH()
		if tc.flag != "legacy" {
			if err := os.WriteFile(filepath.Join(mockDir, tc.flag), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		b.write("app/a.txt", tc.flag+"\n")
		b.writeConfig(map[string]any{
			"ci":         map[string]any{"workflow": "ci.yml"},
			"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
			"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
		})
		sha := b.commit(tc.flag)
		b.git("remote", "add", "origin", "https://github.com/example/app.git")
		starts := 0
		if tc.flag == "legacy" { // a dispatch recorded by a gate that did not bind runs
			_, vout, _ := b.gate("verdict-path", b.repo)
			rkey := filepath.Base(filepath.Dir(strings.TrimSpace(vout)))
			tree := b.git("rev-parse", "HEAD^{tree}")
			old := filepath.Join(b.home, "dispatches", rkey, sha, tree+"-ci.yml-0d6e4079.json")
			_ = os.MkdirAll(filepath.Dir(old), 0o755)
			_ = os.WriteFile(old, []byte(`{"status":"dispatched","run_id":"old","commit":"`+sha+`","tree":"`+tree+`","workflow":"ci.yml"}`), 0o644)
		} else {
			starts = 1
		}
		for round := 0; round < 3; round++ {
			code, reply := b.ciJSON("ci")
			disp, _ := reply["dispatch"].(map[string]any)
			raw, _ := os.ReadFile(ghLog)
			if code == 0 || reply["final"] == "dispatched" || disp["status"] != tc.status || !strings.Contains(fmt.Sprint(disp["reason"]), tc.says) && round == 0 ||
				disp["binding"] != nil || strings.Count(string(raw), "/dispatches") != starts {
				t.Fatalf("%s, round %d: %d %v\n%s", tc.flag, round, code, reply, raw)
			}
			if tc.flag == "gh-ref-exists" && strings.Count(string(raw), "/git/refs") != round+1 { // only its binding, again
				t.Fatalf("%s, round %d: the binding was not written again: %s", tc.flag, round, raw)
			}
		}
	}
}

// Reuse the dispatch contract fixture for both routes. A real GitHub run is required for qualification.
// A deliberately broken local build distinguishes the two routes even when neither can publish a run.
func TestPreflightToCIHasNoLocalBuild(t *testing.T) {
	for _, mode := range []string{"resident", "one-shot"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			b := newBox(t)
			b.write("app/a.txt", "one")
			config := func(check string) {
				b.writeConfig(map[string]any{
					"ci":         map[string]any{"workflow": "ci.yml"},
					"checks":     []map[string]any{{"id": "c1", "cmd": check, "reads": []string{"app"}}},
					"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("fail", "1")}}},
				})
				b.commit("preflight " + mode)
			}
			b.installMockGH()
			b.git("remote", "add", "origin", "https://github.com/example/app.git")
			config(stepCmd("fail", "1"))
			run := b.ciJSON
			if mode == "resident" {
				b.startServices()
				run = b.runJSON
			}
			if code, r := run("ci-only"); code == 0 || r["status"] != "class-a-failed" || r["dispatch"] != nil {
				t.Fatalf("red preflight reached dispatch: %d %v", code, r)
			}
			config(stepCmd("pass"))
			if code, r := run("ci-only", "--workspace", "main"); code == 0 || r["status"] != "refused" || r["dispatch"] != nil {
				t.Fatalf("scoped CI request was accepted: %d %v", code, r)
			}
			if code, r := run("preflight"); code != 0 || r["status"] != "pass" || r["dispatch"] != nil {
				t.Fatalf("preflight alone: %d %v", code, r)
			}
			code, r := run("ci-only")
			d, _ := r["dispatch"].(map[string]any)
			jobs, _ := r["jobs"].([]any)
			if code != 0 || r["to"] != "ci-only" || len(jobs) != 0 || d["status"] != "dispatched" || d["commit"] != b.git("rev-parse", "HEAD") || d["tree"] != b.git("rev-parse", "HEAD^{tree}") || d["binding"] == "" {
				t.Fatalf("CI-only must reach dispatch with zero local jobs: %d %v", code, r)
			}
			if code, r = run("ci"); code == 0 || r["dispatch"] != nil || len(r["jobs"].([]any)) != 1 {
				t.Fatalf("normal CI must attempt the local build and stop on failure: %d %v", code, r)
			}
		})
	}
}

func TestPreflightCommitRangeIdentity(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "one")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "range", "cmd": stepCmd("check", b.ledger, "range", "app/a.txt"), "reads": []string{"app"}, "reads_commit": true},
			{"id": "files", "cmd": stepCmd("check", b.ledger, "files", "app/a.txt"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("first tree")
	for i := 0; i < 3; i++ {
		if i == 2 {
			b.git("commit", "--allow-empty", "-qm", "identical tree with a different parent")
		}
		if code, r := b.ciJSON("preflight"); code != 0 {
			t.Fatalf("preflight: %d %v", code, r)
		}
	}
	if got := checksRun(b); got != "[files range range]" {
		t.Fatalf("commit range and file reuse: %s", got)
	}
}
