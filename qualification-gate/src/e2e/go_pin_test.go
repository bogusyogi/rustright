package e2e_test

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// Exercise the resident gate with a real module. Changing only the pin
// must invalidate a warm prebuilt check pass before any of the module's checks run.
func TestClassAGoPin(t *testing.T) {
	b := newBox(t)
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.write("qa/go.mod", "module example.org/qa\n\ngo 1.24\n")
	b.write("qa/qa.go", "package qa\n")
	pin := func(v string) {
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": "vet", "dir": "qa", "cmd": stepCmd("pass"), "kind": "go", "reads": []string{"qa"}}},
			"workspaces": []map[string]any{{
				"id": "qa", "kind": "go", "toolchain": v, "dir": "qa", "reads": []string{"qa"}, "tests": []string{"go test ."},
			}},
		})
		b.commit("pin " + v)
	}
	pin(strings.TrimSpace(string(version)))
	if code, out, stderr := b.gate("standin", "install"); code != 0 {
		t.Fatalf("isolated stand-ins: %s %s", out, stderr)
	}
	b.startServices()
	for run := 0; run < 2; run++ {
		code, reply := b.runJSON("check")
		if code != 0 || reply["status"] != "pass" {
			t.Fatalf("matching Go, run %d: %v", run, reply)
		}
		checks, counts := classA(reply)
		if len(checks) == 0 || counts["ran"] != float64(2*(1-run)) { // the standard row and the check
			t.Fatalf("expected the check to run once then be cached: %v", reply)
		}
	}
	pin("go1.0.0")
	code, reply := b.runJSON("check")
	if code == 0 || reply["class_a"] != nil || !strings.Contains(fmt.Sprint(reply["error"]), "pins Go go1.0.0") {
		t.Fatalf("wrong pin after a cached pass: %d %v", code, reply)
	}
}
