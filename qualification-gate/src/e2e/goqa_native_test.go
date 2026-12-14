package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// One actual Go+cgo fixture crosses the direct-QA native compiler boundary, then attempts a product compile
// from its test binary. The child failure is deliberately swallowed; the per-step refusal must still veto QA.
func TestGoQANativeCompilerAuthority(t *testing.T) {
	compiler := ""
	for _, name := range []string{"gcc", "clang"} {
		if _, err := exec.LookPath(name); err == nil {
			compiler = name
			break
		}
	}
	if compiler == "" {
		t.Skip("this native qualification needs GCC or Clang for actual cgo compilation")
	}
	b := newBox(t)
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.env["CC"], b.env["CGO_ENABLED"] = compiler, "1"
	b.env["GATE_TEST_CGO_DENY"] = ""
	b.write("qa/go.mod", "module example.org/"+filepath.Base(b.tmp)+"\n\ngo 1.21\n")
	b.write("qa/answer.go", "package qa\n\n/*\nint answer(void) { return 42; }\n*/\nimport \"C\"\n\nfunc answer() int { return int(C.answer()) }\n")
	b.write("qa/answer_test.go", `package qa
import ("os"; "os/exec"; "path/filepath"; "strings"; "testing")
func TestCgo(t *testing.T) {
    if answer() != 42 { t.Fatal("actual cgo returned wrong value") }
    t.Log("GOQA_CGO_OK")
    if os.Getenv("GATE_TEST_CGO_DENY") != "1" { return }
    child := exec.Command(os.Getenv("CC"), "-x", "c", "-c", "-o", filepath.Join(t.TempDir(), "denied.o"), "-")
    child.Stdin = strings.NewReader("int denied(void) { return 1; }\n")
    out, err := child.CombinedOutput()
    if err == nil { t.Fatal("test binary acquired native product compile authority") }
    if !strings.Contains(string(out), "not allowed to compile") { t.Fatalf("not a guard refusal: %s (%v)", out, err) }
    t.Log("GOQA_SWALLOWED_GUARD", string(out))
}
`)
	b.writeConfig(map[string]any{
		"env":        []string{"CC", "CGO_ENABLED", "GATE_TEST_CGO_DENY"},
		"checks":     []map[string]any{{"id": "check", "kind": "node", "cmd": stepCmd("pass"), "reads": []string{"qa"}}},
		"workspaces": []map[string]any{{"id": "qa", "dir": "qa", "kind": "go", "toolchain": strings.TrimSpace(string(version)), "reads": []string{"qa"}, "tests": []string{"go test -v -count=1 ."}}},
	})
	b.commit("actual cgo and bounded native authority")
	for _, denied := range []bool{false, true} {
		b.env["GATE_TEST_CGO_DENY"] = map[bool]string{false: "", true: "1"}[denied]
		code, reply := b.ciJSON("compile", "--timeout", "90")
		wantCode, wantStatus := 0, "pass"
		if denied {
			wantCode, wantStatus = 1, "fail"
		}
		if code != wantCode || reply["status"] != wantStatus {
			t.Fatalf("denied %v: exit %d, %v", denied, code, reply)
		}
		rows, _ := reply["go_qa"].([]any)
		if len(rows) != 1 {
			t.Fatalf("Go QA lost its result: %v", reply)
		}
		row := rows[0].(map[string]any)
		raw, err := os.ReadFile(fmt.Sprint(row["log"]))
		if err != nil || !strings.Contains(string(raw), "GOQA_CGO_OK") {
			t.Fatalf("actual cgo did not pass: %s (%v)", raw, err)
		}
		if denied && (!strings.Contains(string(raw), "GOQA_SWALLOWED_GUARD") || !strings.Contains(string(raw), "compiler admission refused")) {
			t.Fatalf("swallowed native refusal did not veto the step: %s", raw)
		}
		if jobs, _ := reply["jobs"].([]any); len(jobs) != 0 {
			t.Fatalf("Go QA entered the product broker: %v", reply)
		}
		if leases, _ := filepath.Glob(filepath.Join(b.home, "leases", "*")); len(leases) != 0 {
			t.Fatalf("Go QA left authority behind: %v", leases)
		}
	}
}

// The resident service starts with no aliases. A harmless opaque Node check can run after provisioning, but
// that same check cannot compile valid C even if it swallows the compiler's exit. No Rust toolchain is needed.
func TestFreshResidentPreflightGuardsOpaqueNativeChildren(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("this preflight qualification needs Node:", err)
	}
	compiler := ""
	for _, name := range []string{"gcc", "clang"} {
		if _, err := exec.LookPath(name); err == nil {
			compiler = name
			break
		}
	}
	if compiler == "" {
		t.Skip("native compiler is required for a sensitive valid-C refusal witness")
	}
	b := newBox(t)
	object := filepath.Join(b.tmp, "must-not-exist.o")
	b.env["CC"], b.env["GATE_TEST_NATIVE_MODE"], b.env["GATE_TEST_NATIVE_OBJECT"] = compiler, "harmless", object
	b.write("checks/opaque.mjs", `import { spawnSync } from 'node:child_process';
if (process.env.GATE_TEST_NATIVE_MODE === 'deny') {
  const child = spawnSync(process.env.CC, ['-x', 'c', '-c', '-o', process.env.GATE_TEST_NATIVE_OBJECT, '-'], {input:'int value(void) { return 42; }\n', encoding:'utf8'});
  console.log('OPAQUE_NATIVE_ATTEMPT', child.status, child.stdout, child.stderr);
}
console.log('OPAQUE_CHECK_RETURNED_SUCCESS');
`)
	b.writeConfig(map[string]any{"env": []string{"CC", "GATE_TEST_NATIVE_MODE", "GATE_TEST_NATIVE_OBJECT"}, "checks": []map[string]any{{"id": "opaque", "kind": "node", "dir": "checks", "cmd": "node opaque.mjs", "reads": []string{"checks"}}}})
	b.commit("compile-free opaque preflight")
	if exists(filepath.Join(b.home, "bin", "native")) {
		t.Fatal("fresh fixture already has native guards")
	}
	b.startServices()
	code, reply := b.runJSON("preflight")
	if code != 0 || reply["status"] != "pass" {
		t.Fatalf("harmless fresh preflight: %d %v", code, reply)
	}
	// The service owns a fixed inherited environment. Change committed source to request the forbidden action.
	raw, err := os.ReadFile(filepath.Join(b.repo, "checks", "opaque.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	b.write("checks/opaque.mjs", strings.Replace(string(raw), "process.env.GATE_TEST_NATIVE_MODE === 'deny'", "true", 1))
	b.commit("opaque check attempts a native compile and ignores its failure")
	code, reply = b.runJSON("preflight")
	if exists(object) {
		t.Fatalf("native compiler produced an object during preflight: exit %d, %v", code, reply)
	}
	if code == 0 || reply["status"] != "class-a-failed" || !strings.Contains(fmt.Sprint(reply), "compiler admission refused") {
		t.Fatalf("opaque native compile did not fail preflight: %d %v", code, reply)
	}
	if exists(object) {
		t.Fatal("native compiler produced an object during preflight")
	}
	if !exists(filepath.Join(b.home, "bin", "native", compiler+exeExt)) {
		t.Fatal("fresh resident preflight did not provision the native compiler guard")
	}
	// Go's direct tool route does not consult GOFLAGS=-toolexec. The driver alias must guard this route too.
	b.write("checks/probe.go", "package probe\nfunc Answer() int { return 42 }\n")
	b.write("checks/opaque.mjs", `import { spawnSync } from 'node:child_process';
const child = spawnSync('go', ['tool', 'compile', '-o', process.env.GATE_TEST_NATIVE_OBJECT, 'probe.go'], {encoding:'utf8'});
console.log('OPAQUE_GO_TOOL_ATTEMPT', child.status, child.stdout, child.stderr);
console.log('OPAQUE_CHECK_RETURNED_SUCCESS');
`)
	b.commit("opaque preflight attempts go tool compile and swallows its result")
	code, reply = b.runJSON("preflight")
	if exists(object) {
		t.Fatalf("Go compiler produced an object during preflight: exit %d, %v", code, reply)
	}
	if code == 0 || reply["status"] != "class-a-failed" || !strings.Contains(fmt.Sprint(reply), "compiler admission refused") {
		t.Fatalf("opaque Go tool compile did not fail preflight: %d %v", code, reply)
	}
}
