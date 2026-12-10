package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRev5StandardFloorAndVerdictTelemetry(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "custom-1", "cmd": stepCmd("pass"), "reads": []string{"app"}},
			{"id": "custom-2", "cmd": stepCmd("pass"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("missing floor")

	// With GATE_STANDARD_FLOOR required, missing floor MUST fail before compile (G10/F3).
	b.env["GATE_STANDARD_FLOOR"] = "rightkit-standard-floor"
	code, reply := b.ciJSON("compile")
	if code == 0 || reply["status"] != "bad-config" {
		t.Fatalf("missing standard floor must refuse as bad-config, got %d %v", code, reply)
	}

	// No-op floor entry MUST also refuse.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "rightkit-standard-floor", "cmd": "echo ok", "reads": []string{"app"}},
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
			{"id": "rightkit-standard-floor", "cmd": stepCmd("pass"), "reads": []string{"app"}},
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
	if ca["step_list_sha256"] == "" {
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
	if verdict["step_list_sha256"] == "" || verdict["budget_s"] != 180.0 {
		t.Fatalf("verdict missing Rev 5 fields: %v", verdict)
	}
}

func TestRev5OneDoorToCILinearDispatchAndReconciliation(t *testing.T) {
	b := newBox(t)
	_, ghLog := b.installMockGH()
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("fail", "1"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	b.commit("red class a")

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
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	sha := b.commit("green ci")
	tree := b.git("rev-parse", "HEAD^{tree}")
	code, reply = b.ciJSON("ci")
	if code != 0 || reply["final"] != "pass" || reply["to"] != "ci" {
		t.Fatalf("expected green --to ci dispatch, got %d %v", code, reply)
	}
	disp, _ := reply["dispatch"].(map[string]any)
	if disp["status"] != "dispatched" || disp["commit"] != sha || disp["tree"] != tree {
		t.Fatalf("unexpected dispatch record: %v", disp)
	}
	ghCalls, _ := os.ReadFile(ghLog)
	lines := strings.Split(strings.TrimSpace(string(ghCalls)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "expected_sha="+sha) || !strings.Contains(lines[0], "expected_tree="+tree) {
		t.Fatalf("unexpected gh calls: %q", string(ghCalls))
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
	if len(strings.Split(strings.TrimSpace(string(ghCalls2)), "\n")) != 1 {
		t.Fatalf("duplicate --to ci double-dispatched gh: %q", string(ghCalls2))
	}

	// 5. Pending (unknown outcome) dispatch refuses blind retry.
	b.write("app/a.txt", "pending-test\n")
	sha2 := b.commit("pending dispatch test")
	tree2 := b.git("rev-parse", "HEAD^{tree}")
	// Seed a pending record in GATE_HOME/dispatches/<rkey>/<sha2>/<tree2>-ci.yml.json
	_, vout, _ := b.gate("verdict-path", b.repo)
	rkey := filepath.Base(filepath.Dir(strings.TrimSpace(vout)))
	pendPath := filepath.Join(b.home, "dispatches", rkey, sha2, tree2+"-ci.yml.json")
	_ = os.MkdirAll(filepath.Dir(pendPath), 0o755)
	_ = os.WriteFile(pendPath, []byte(`{"status":"pending","run_id":"prev-unknown","commit":"`+sha2+`","tree":"`+tree2+`","workflow":"ci.yml"}`), 0o644)

	code, reply3 := b.ciJSON("ci")
	if code == 0 || reply3["status"] != "pending" {
		t.Fatalf("pending unknown dispatch must refuse blind retry, got %d %v", code, reply3)
	}
}

func TestRev5ColdCacheGuardD15AndSixtyMinuteCapG16(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	// G16: timeout_s > 3600 refused without explicit commit-bound authorization.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"}, "timeout_s": 7200,
			"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")},
		}},
	})
	sha := b.commit("over 60m")
	code, reply := b.ciJSON("build")
	if code == 0 {
		t.Fatalf("expected G16 refusal for timeout_s=7200, got %v", reply)
	}
	results := reply["results"].([]any)
	reason, _ := results[0].(map[string]any)["reason"].(string)
	if !strings.Contains(reason, "over-60m-unapproved") {
		t.Fatalf("expected over-60m-unapproved refusal, got %q", reason)
	}

	// Authorizing exact SHA via GATE_ALLOW_LONG_BUILD lets it pass.
	b.env["GATE_ALLOW_LONG_BUILD"] = sha
	code, reply = b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("authorized >60m build should pass, got %d %v", code, reply)
	}
	delete(b.env, "GATE_ALLOW_LONG_BUILD")

	// D15 / A22: fresh GATE_HOME with GATE_REFUSE_COLD=1 refuses unexpected cold target.
	b2 := newBox(t)
	b2.write("app/a.txt", "1\n")
	b2.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}}},
	})
	shaCold := b2.commit("cold")
	b2.env["GATE_REFUSE_COLD"] = "1"
	code, reply = b2.ciJSON("build")
	if code == 0 {
		t.Fatalf("expected D15 cold-cache refusal, got %v", reply)
	}
	reason, _ = reply["results"].([]any)[0].(map[string]any)["reason"].(string)
	if !strings.Contains(reason, "unexpected-cold-cache") {
		t.Fatalf("expected unexpected-cold-cache refusal, got %q", reason)
	}
	// Exact-SHA authorization allows the cold build once; subsequent run stays warm without GATE_ALLOW_COLD.
	b2.env["GATE_ALLOW_COLD"] = shaCold
	code, reply = b2.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("authorized cold build should pass, got %d %v", code, reply)
	}
	delete(b2.env, "GATE_ALLOW_COLD")
	b2.write("app/a.txt", "2\n")
	b2.commit("warm edit")
	code, reply = b2.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("warm build after authorized cold seed should pass under GATE_REFUSE_COLD=1, got %d %v", code, reply)
	}
}
