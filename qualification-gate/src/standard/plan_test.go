package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func committedPlan(t *testing.T, a *app) sourceFiles {
	t.Helper()
	a.git("add", "-A")
	a.git("-c", "user.name=SSOT", "-c", "user.email=ssot@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "source")
	head, err := exec.Command("git", "-C", a.repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return sourceFiles{repo: a.repo, sha: strings.TrimSpace(string(head))}
}

func examplePlan(t *testing.T) (*app, sourceFiles, compilePlan) {
	t.Helper()
	a := newApp(t)
	a.write("app/package.json", `{"name":"sample","scripts":{"build":"node build.cjs"}}`)
	a.write("app/build.cjs", "console.log('build')\n")
	a.write("qa/go.mod", "module acceptance.invalid/qa\n\ngo 1.21\n")
	a.write("gate.json", `{
 "checks":[{"id":"standard","standard":true}],
 "workspaces":[
   {"id":"front","kind":"node","dir":"app","reads":["app"],"build":[{"cmd":"npm run build","outputs":["bundle"]}],"tests":["node qa.cjs"]},
   {"id":"consumer","kind":"go","toolchain":"go1.27.5","dir":"qa","reads":["qa"],"tests":["go test ."],"inputs":[{"workspace":"front","output":"bundle"}]}
 ]}`)
	src := committedPlan(t, a)
	p, problem := src.discover(standardPin{Revision: strings.Repeat("a", 40), Identity: strings.Repeat("f", 64)})
	if problem != nil {
		t.Fatal(problem)
	}
	return a, src, p
}

func TestPlanPinsTreeNotWorkingFiles(t *testing.T) {
	a, src, p := examplePlan(t)
	if len(p.Nodes) != 3 || !reflect.DeepEqual(p.Nodes[2].Prerequisites, []string{"product-front"}) ||
		!reflect.DeepEqual(p.outcomes(), []string{"test-consumer", "test-front"}) {
		t.Fatalf("wrong plan: %+v", p)
	}
	a.write("app/package.json", "{}")
	a.write("gate.json", "{}")
	a.git("add", "-A")
	if again, problem := src.discover(p.Standard); problem != nil || !reflect.DeepEqual(again, p) {
		t.Fatalf("staged drift: %+v %v", again, problem)
	}
	other := committedPlan(t, a)
	if _, err := other.discover(p.Standard); err == nil || err.Code != "STANDARD_REQUIRED" {
		t.Fatalf("missing checker accepted: %v", err)
	}
	if _, err := (sourceFiles{repo: a.repo, sha: "HEAD"}).discover(p.Standard); err == nil || err.Code != "SOURCE_MISMATCH" {
		t.Fatalf("mutable ref: %v", err)
	}
}

func TestPlanRejectsSourceFaults(t *testing.T) {
	a, src, p := examplePlan(t)
	original, err := os.ReadFile(filepath.Join(a.repo, "gate.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ from, to, code string }{
		{`"output":"bundle"`, `"output":"absent"`, "INPUT_UNRESOLVED"},
		{`"reads":["app"]`, `"reads":["absent"]`, "INPUT_UNRESOLVED"},
		{`"dir":"qa"`, `"dir":"other"`, "ROOT_UNRESOLVED"},
		{`"bundle"]`, `"../bad"]`, "OUTPUT_ESCAPE"},
		{`"bundle"]`, `"bundle","Bundle"]`, "OUTPUT_COLLISION"},
		{`"tests":["node qa.cjs"]`, `"tests":[]`, "MISSING_REQUIRED_OUTCOME"},
		{`"cmd":"npm run build"`, `"cmd":"npm publish"`, "EFFECT_NOT_ALLOWED"},
		{`"go1.27.5"`, `"latest"`, "INVALID_STEP"},
		{`"go test ."`, `"go vet ./..."`, "MISSING_REQUIRED_OUTCOME"},
		{`"go test ."`, `"go vet .", {"cmd":"go test .","systems":["elsewhere"]}`, "MISSING_REQUIRED_OUTCOME"},
		{`"go test ."`, `"go test -c ."`, "INVALID_STEP"},
	} {
		a.write("gate.json", strings.Replace(string(original), x.from, x.to, 1))
		if _, problem := committedPlan(t, a).discover(p.Standard); problem == nil || problem.Code != x.code {
			t.Errorf("%s: %v", x.to, problem)
		}
	}
	a.write("gate.json", string(original))
	a.write("app/package.json", `{"scripts":{"build":"npm run patch","patch":"npm publish"}}`)
	if _, problem := committedPlan(t, a).discover(p.Standard); problem == nil || problem.Code != "EFFECT_NOT_ALLOWED" {
		t.Fatalf("indirect publish: %v", problem)
	}
	if _, problem := src.discover(p.Standard); problem != nil {
		t.Fatalf("original source is still valid: %v", problem)
	}
}

func TestPlanRoundTripAndDrift(t *testing.T) {
	_, _, p := examplePlan(t)
	file := filepath.Join(t.TempDir(), "plan.json")
	test := func(expected string) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
		original := p
		original.Standard.Identity = strings.Repeat("f", 64)
		problem := readPlan(file, original)
		if expected == "" && problem != nil || expected != "" && (problem == nil || problem.Code != expected) {
			t.Fatalf("wanted %q, got %v", expected, problem)
		}
	}
	test("")
	p.Standard.Identity = strings.Repeat("0", 64)
	test("STANDARD_REQUIRED")
	if err := os.WriteFile(file, []byte(`{}{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if problem := readPlan(file, p); problem == nil || problem.Code != "INVALID_PLAN" {
		t.Fatal(problem)
	}
}

func TestCallerRequiresCanonicalBytes(t *testing.T) {
	_, _, p := examplePlan(t)
	raw := string(p.workflow())
	file := filepath.Join(t.TempDir(), "ci.yml")
	for i := 0; i < 2; i++ {
		if err := p.writeWorkflow(file); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []struct{ from, to, code string }{
		{"on:\n", "on:\n  push:\n", "AUTOMATIC_TRIGGER"},
		{"contents: read", "contents: write", "PERMISSIONS_TOO_BROAD"},
		{"expected_tree: ${{ inputs.expected_tree }}", "expected_tree: ${{ inputs.expected_sha }}", "SOURCE_BINDING_MISSING"},
		{"@" + p.Standard.Revision, "@main", "ENGINE_PIN_MISMATCH"},
		{`["test-consumer","test-front"]`, `["test-consumer","test-consumer"]`, "REQUIRED_ACTION_MISSING"},
		{"name: RustRight", "name: Other", "WORKFLOW_DRIFT"},
		{"jobs:\n", "jobs:\n  another:\n", "WORKFLOW_DRIFT"},
	} {
		changed := strings.Replace(raw, x.from, x.to, 1)
		if err := p.verifyWorkflow([]byte(changed)); err == nil || err.Code != x.code {
			t.Errorf("%s: %v", x.to, err)
		}
	}
	if err := os.WriteFile(file, []byte("hand-maintained\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.writeWorkflow(file); err == nil {
		t.Fatal("overwrote existing caller")
	}
	if kept, err := os.ReadFile(file); err != nil || string(kept) != "hand-maintained\n" {
		t.Fatal("changed the previous file")
	}
}
