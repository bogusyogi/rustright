package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Go product is an ordinary build step: it is stored under artifacts/<key>/, and the tests beside it run in
// the same job. A workspace of tests alone gains neither a Class B requirement nor a product.
func TestGoOnlyBuildStoresItsExecutableAndRunsItsTests(t *testing.T) {
	b := newBox(t)
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.write("product/go.mod", "module example.invalid/test\n\ngo 1.21\n")
	b.write("product/main.go", "package main\nimport \"fmt\"\nfunc main(){fmt.Println(32*7)}\n")
	b.write("product/main_test.go", "package main\nimport \"testing\"\nfunc TestNamed(t *testing.T){main()}\n")
	into := `"$GATE_TARGET_DIR/entry"` // a build step writes its outputs into the gate's target folder
	if os.PathSeparator == '\\' {
		into = `"%GATE_TARGET_DIR%\entry.exe"`
	}
	build := map[string]any{"cmd": "go build -o " + into + " .", "outputs": []string{"entry{exe}"}}
	ws := map[string]any{"id": "app", "kind": "go", "dir": "product", "reads": []string{"product"}, "toolchain": strings.TrimSpace(string(version)), "tests": []string{"go test -count=1 -v ."}}
	declare := func(spec ...any) {
		ws["build"] = spec
		b.writeConfig(map[string]any{"workspaces": []any{ws}})
		b.commit("Go product request")
	}
	declare(build)
	code, reply := b.ciJSON("compile")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("Go-only product build failed: %d %v", code, reply)
	}
	var observed struct {
		Jobs    []any
		Results []struct {
			Steps []struct{ Name, Status, Artifacts, Log string }
		}
	}
	raw, _ := json.Marshal(reply)
	if err := json.Unmarshal(raw, &observed); err != nil {
		t.Fatal(err)
	}
	if len(observed.Jobs) != 1 || len(observed.Results) != 1 || len(observed.Results[0].Steps) != 2 {
		t.Fatalf("expected one job of a build and a test: %v", reply)
	}
	qa, err := os.ReadFile(observed.Results[0].Steps[1].Log)
	if err != nil || observed.Results[0].Steps[1].Name != "test:1" || observed.Results[0].Steps[1].Status != "pass" || !strings.Contains(string(qa), "--- PASS: TestNamed") {
		t.Fatalf("required test did not pass: %s %v", qa, err)
	}
	step := observed.Results[0].Steps[0]
	if step.Name != "build:1" || step.Status != "pass" {
		t.Fatalf("missing actual product build: %v", step)
	}
	name := "entry"
	if os.PathSeparator == '\\' {
		name += ".exe"
	}
	file := filepath.Join(step.Artifacts, name)
	out, err := exec.Command(file).Output()
	if err != nil || strings.TrimSpace(string(out)) != "224" {
		t.Fatalf("stored executable failed: %v %s", err, out)
	}
	stored := func() (int, string) {
		rc, text, e := b.gate("stored", b.repo, "--to", "compile", "--workspace", "app")
		return rc, text + e
	}
	if rc, text := stored(); rc != 0 || !strings.Contains(text, name) {
		t.Fatalf("expected stored Go product: %d %s", rc, text)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if rc, text := stored(); rc == 0 || !strings.Contains(text, "build:1") {
		t.Fatalf("missing Go executable did not invalidate product admission: %d %s", rc, text)
	}
}
