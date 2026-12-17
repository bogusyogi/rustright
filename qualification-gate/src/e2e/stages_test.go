package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stageKey is Legion's repository key (A11): the first 16 hex of the SHA-256 of the git common directory's real path.
func stageKey(t *testing.T, b *envBox) string {
	t.Helper()
	common := b.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	real, err := filepath.EvalSymlinks(common)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(strings.TrimRight(filepath.ToSlash(real), "/")))
	return hex.EncodeToString(sum[:])[:16]
}

// stageDir is where a commit's stage results are, by the key Legion derives.
func stageDir(t *testing.T, b *envBox, sha string) string {
	t.Helper()
	return filepath.Join(b.home, "results", stageKey(t, b), sha)
}

func readResult(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Fatalf("no %s.json: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s.json is not JSON: %v\n%s", name, err, raw)
	}
	return doc
}

func gateJSON(t *testing.T, b *envBox, args ...string) (int, map[string]any) {
	t.Helper()
	code, out, errOut := b.gate(args...)
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("gate %v: not JSON (exit %d): %v\nstdout: %s\nstderr: %s", args, code, err, out, errOut)
	}
	return code, doc
}

func checkRows(doc map[string]any) map[string]map[string]any {
	rows := map[string]map[string]any{}
	for _, c := range doc["checks"].([]any) {
		rows[c.(map[string]any)["id"].(string)] = c.(map[string]any)
	}
	return rows
}

// Stage 1 leaves snapshot.json and preflight.json under Legion's key, and today's verdict file beside them; no
// service is running.
func TestStagesPreflightWritesTheStageFiles(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	sha := b.commit("a commit that passes preflight")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || doc["status"] != "pass" || doc["schema"] != "rustright.preflight/1" || doc["commit"] != sha {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	tree := b.git("rev-parse", sha+"^{tree}")
	if doc["tree"] != tree {
		t.Fatalf("the tree: %v, not %s", doc["tree"], tree)
	}
	rows := checkRows(doc)
	if rows["one"]["status"] != "pass" || rows["standard"]["status"] != "pass" {
		t.Fatalf("the checks: %v", rows)
	}
	if counts := doc["counts"].(map[string]any); counts["total"] != float64(2) || counts["pass"] != float64(2) || counts["fail"] != float64(0) {
		t.Fatalf("the counts: %v", counts)
	}
	dir := stageDir(t, b, sha)
	if disk := readResult(t, dir, "preflight"); disk["status"] != "pass" || disk["tree"] != tree {
		t.Fatalf("preflight.json: %v", disk)
	}
	snap := readResult(t, dir, "snapshot")
	if snap["schema"] != "rustright.snapshot/1" || snap["commit"] != sha || snap["tree"] != tree || snap["steps_from"] != "gate.json" ||
		snap["repo_key"] != stageKey(t, b) || snap["recorded_at"] == "" {
		t.Fatalf("snapshot.json: %v", snap)
	}
	if verdict := readResult(t, filepath.Join(b.home, "verdicts", stageKey(t, b)), sha); verdict["status"] != "pass" || verdict["commit"] != sha {
		t.Fatalf("today's verdict file: %v", verdict)
	}
	if _, err := os.Stat(filepath.Join(b.home, "state", "gate.alive")); err == nil {
		t.Fatalf("a service was started")
	}
}

// A failed check is exit 1, a commit the gate cannot read is exit 2.
func TestStagesPreflightExitCodes(t *testing.T) {
	b := newBox(t)
	b.write("README.md", "nothing\n")
	b.git("add", "-A")
	b.git("commit", "-q", "-m", "no step list")
	if code, out, _ := b.gate("preflight", "--json"); code != 2 || !strings.Contains(out, "refused") {
		t.Fatalf("no step list: %d %s", code, out)
	}
	if code, _, _ := b.gate("preflight", "--commit", strings.Repeat("0", 40)); code != 2 {
		t.Fatalf("no such commit: %d", code)
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "bad", "cmd": stepCmd("fail", "3")}}})
	sha := b.commit("a failing check")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 1 || doc["status"] != "fail" || checkRows(doc)["bad"]["status"] != "fail" {
		t.Fatalf("a failing check: %d %v", code, doc)
	}
	if disk := readResult(t, stageDir(t, b, sha), "preflight"); disk["status"] != "fail" {
		t.Fatalf("preflight.json: %v", disk)
	}
}

// A second run of the same commit does not run a check that passed.
func TestStagesPreflightWarmRerunSkipsWhatPassed(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "counted", "cmd": stepCmd("check", b.ledger, "counted")}}})
	b.commit("a counted check")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || checkRows(doc)["counted"]["cached"] != false {
		t.Fatalf("the first run: %d %v", code, doc)
	}
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || checkRows(doc)["counted"]["cached"] != true || doc["status"] != "pass" {
		t.Fatalf("the warm run: %d %v", code, doc)
	}
	if ran := len(b.ledgerEvents("check")); ran != 1 {
		t.Fatalf("the check ran %d times for one commit", ran)
	}
}

// Stage 1 compiles no Rust: a check that tries is stopped by the tripwire, and preflight fails.
func TestStagesPreflightRunsNoRustc(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"trip\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "builds", "cmd": "cargo build --release --locked --offline", "reads": []string{"src", "Cargo.toml", "Cargo.lock"}}}})
	b.commit("a check that compiles")
	code, doc := gateJSON(t, b, "preflight", "--json")
	row := checkRows(doc)["builds"]
	log, _ := os.ReadFile(row["log"].(string))
	if code != 1 || row["status"] != "fail" || !strings.Contains(string(log), "preflight compiles no Rust") {
		t.Fatalf("a compiling check: %d %v\n%s", code, row, log)
	}
}

// --dry-run prints the resolved plan and makes no home.
func TestStagesPreflightDryRunPrintsThePlanAndMakesNoHome(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	b.commit("a plan")
	if err := os.RemoveAll(b.home); err != nil {
		t.Fatal(err)
	}
	code, plan, _ := b.gate("preflight", "--dry-run")
	if code != 0 {
		t.Fatalf("dry run: %d", code)
	}
	if _, inspected, _ := b.gate("_inspect", "--steps"); plan != inspected || !strings.Contains(plan, `"id": "one"`) {
		t.Fatalf("the dry run is not the inspected plan:\n%s\n%s", plan, inspected)
	}
	if _, err := os.Stat(b.home); err == nil {
		t.Fatalf("a dry run made the gate home")
	}
}
