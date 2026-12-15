package e2e_test

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// Both the resident broker and the one-shot dispatcher must build a missing
// input before its Go consumer starts, without a second request.
func TestGoQAColdHost(t *testing.T) {
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"resident", "one-shot"} {
		mode := mode // newBox calls t.Parallel, and this module uses Go 1.21 loop semantics.
		t.Run(mode, func(t *testing.T) {
			b := newBox(t)
			b.write("host/src.txt", "ok\n")
			b.write("qa/go.mod", "module qa\n\ngo 1.24\n")
			b.write("qa/host_test.go", `package qa
import ("os";"testing")
func TestInput(t *testing.T) {
    data,err:=os.ReadFile(".gate-inputs/host/bundle.bin")
    if err!=nil || string(data)!="app" {t.Fatalf("host: %q %v",data,err)}
}
`)
			b.writeConfig(map[string]any{
				"checks": []map[string]any{{"id": "src", "cmd": stepCmd("check", b.ledger, "src", "host/src.txt"), "reads": []string{"host"}}},
				"workspaces": []map[string]any{
					{"id": "host", "dir": "host", "reads": []string{"host"}, "b": []map[string]any{{"cmd": stepCmd("litter"), "outputs": []string{"bundle.bin"}}}},
					{"id": "qa", "dir": "qa", "kind": "go", "reads": []string{"qa"}, "toolchain": strings.TrimSpace(string(version)), "inputs": []map[string]string{{"workspace": "host", "output": "bundle.bin"}}, "tests": []string{"go test ."}},
				},
			})
			b.commit("cold host")
			run := b.ciJSON
			if mode == "resident" {
				b.startServices()
				run = b.runJSON
			}
			code, reply := run("b", "--timeout", "100")
			tests, _ := reply["go_qa"].([]any)
			_, oneShot := reply["final"]
			if oneShot != (mode == "one-shot") || code != 0 || len(tests) != 1 || fmt.Sprint(tests[0].(map[string]any)["status"]) != "pass" {
				t.Fatalf("code %d, reply %v", code, reply)
			}
			if code, out, _ := b.gate("stored", b.repo, "--to", "b", "--workspace", "qa"); code != 0 {
				t.Fatalf("successful Go QA refused: %d %s", code, out)
			}
		})
	}
}
