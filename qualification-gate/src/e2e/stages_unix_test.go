//go:build !windows

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A Go workspace takes no compile lane (OD-11): it builds, stores its output and tests while another process holds it.
func TestStagesBuildAGoWorkspaceTakesNoCompileLock(t *testing.T) {
	b := newBox(t)
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.write("go.mod", "module example.org/"+filepath.Base(b.tmp)+"\n\ngo 1.24\n")
	b.write("main.go", "package main\n\nfunc main() {}\n")
	b.write("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "tool", "dir": ".", "reads": []string{"go.mod", "main.go", "main_test.go"}, "kind": "go",
			"toolchain": strings.TrimSpace(string(version)),
			"build":     []map[string]any{{"cmd": `go build -o "$GATE_TARGET_DIR/tool" .`, "outputs": []string{"tool"}}},
			"tests":     []string{"go test -count=1 ."}}},
	})
	sha := b.commit("a Go workspace")
	b.placed = true // it holds the machine's lane: whoever has a place may be waiting for that
	laneLock := b.sharedDir("compile-lane.lock")
	if err := os.MkdirAll(filepath.Dir(laneLock), 0o755); err != nil {
		t.Fatal(err)
	}
	lane, err := os.OpenFile(laneLock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lane.Close()
	if err := syscall.Flock(int(lane.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	code, doc := gateJSON(t, b, "build", "--workspace", "tool", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Fatalf("a Go build with the lane held: %d %v", code, doc)
	}
	space := readResult(t, stageDir(t, b, sha), "build")["workspaces"].(map[string]any)["tool"].(map[string]any)
	steps := space["steps"].([]any)
	if space["kind"] != "go" || steps[len(steps)-1].(map[string]any)["sha256"].(map[string]any)["tool"] == nil {
		t.Fatalf("the Go output was not stored: %v", space)
	}
	if test := readResult(t, stageDir(t, b, sha), "test"); test["status"] != "pass" || test["counts"].(map[string]any)["total"] != float64(1) {
		t.Fatalf("test.json: %v", test)
	}
	// L293: the lock is a Cargo lock: a build with no Rust in it, of whatever kind, runs beside the one that holds it.
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "script", "dir": ".", "reads": []string{"main.go"}, "build": []string{stepCmd("pass")}}}})
	b.commit("a workspace that compiles no Rust")
	if code, out, errOut := b.gate("build", "--workspace", "script"); code != 0 || strings.Contains(errOut, "waiting for") {
		t.Fatalf("a build with no Rust and the lane held: %d %s %s", code, out, errOut)
	}
	// OD-29: preflight comes before every compile, Go too: with a failing check nothing is built.
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("fail")}},
		"workspaces": []map[string]any{{"id": "tool", "dir": ".", "reads": []string{"go.mod", "main.go", "main_test.go"}, "kind": "go",
			"toolchain": strings.TrimSpace(string(version)), "build": []string{stepCmd("step", b.ledger, "built", "main.go", "0")}}},
	})
	b.commit("a check that fails")
	if code, out, errOut := b.gate("build", "--workspace", "tool"); code != 1 || len(b.ledgerEvents("step")) != 0 {
		t.Fatalf("a Go build after a failed preflight: %d %v %s %s", code, b.ledgerEvents("step"), out, errOut)
	}
}
