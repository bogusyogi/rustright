package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Go product is an optional build. Its QA must still run once directly and the
// old QA-only form must not gain either a Class B requirement or a product job.
func TestGoOnlyBuildRequiresStoredExecutableAndDirectQA(t *testing.T) {
	b := newBox(t)
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	if code, out, e := b.gate("standin", "install"); code != 0 {
		t.Fatalf("install guards %s %s", out, e)
	}
	b.write("product/go.mod", "module example.invalid/test\n\ngo 1.21\n")
	b.write("product/main.go", "package main\nimport \"fmt\"\nfunc main(){fmt.Println(32*7)}\n")
	b.write("product/main_test.go", "package main\nimport \"testing\"\nfunc TestNamed(t *testing.T){main()}\n")
	build := map[string]any{"cmd": "go build .", "outputs": []string{"entry{exe}"}}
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
			Steps []struct{ Name, Status, Artifacts string }
		}
		QA []struct{ Status, Log string } `json:"go_qa"`
	}
	raw, _ := json.Marshal(reply)
	if err := json.Unmarshal(raw, &observed); err != nil {
		t.Fatal(err)
	}
	if len(observed.Jobs) != 1 || len(observed.QA) != 1 || observed.QA[0].Status != "pass" || len(observed.Results) != 1 || len(observed.Results[0].Steps) != 1 {
		t.Fatalf("expected one product job and one direct QA result: %v", reply)
	}
	qa, err := os.ReadFile(observed.QA[0].Log)
	if err != nil || !strings.Contains(string(qa), `"Action":"pass"`) || !strings.Contains(string(qa), `"Test":"TestNamed"`) {
		t.Fatalf("required QA did not pass: %s %v", qa, err)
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
	if rc, text := stored(); rc == 0 || !strings.Contains(text, "build:1") || strings.Contains(text, "go-qa") {
		t.Fatalf("missing Go executable did not invalidate product admission: %d %s", rc, text)
	}
	for _, invalid := range []any{
		"go build .", map[string]any{"cmd": "go build -o elsewhere .", "outputs": []string{"entry{exe}"}},
		map[string]any{"cmd": "go build .", "outputs": []string{"one{exe}", "two{exe}"}},
	} {
		declare(invalid)
		rc, out, e := b.gate("ci", b.repo, "--to", "compile")
		if rc == 0 || !strings.Contains(out+e, "a Go product requires") {
			t.Fatalf("invalid Go product accepted or misdiagnosed: %v %d %s", invalid, rc, out+e)
		}
	}
	b.write("product/main.go", "package library\nfunc Value() int{return 224}\n")
	b.write("product/main_test.go", "package library\nimport \"testing\"\nfunc TestNamed(t *testing.T){if Value()!=224{t.Fail()}}\n")
	declare(build)
	code, reply = b.ciJSON("compile")
	if code == 0 || !strings.Contains(fmt.Sprint(reply), "missing Go executable") {
		t.Fatalf("a Go archive was admitted as an executable or failed for another reason: %v", reply)
	}
}
