package main

import (
	"regexp"
	"slices"
	"testing"
)

// TestMutantStdCodeComments proves a comment line, a line of a block comment and a line of code are told apart: only the code matches.
func TestMutantStdCodeComments(t *testing.T) {
	re := regexp.MustCompile("needle")
	for _, row := range []struct {
		when, text string
		want       bool
	}{
		{"a line comment", "// needle\n", false},
		{"a block comment", "/*\nneedle\n*/\nlet x = 1;\n", false},
		{"code", "let x = 1; // ok\nneedle\n", true},
	} {
		if got := stdCode("x.go", row.text, re); got != row.want {
			t.Errorf("%s: stdCode = %v, want %v", row.when, got, row.want)
		}
	}
}

// TestMutantWorkflowCall proves a reusable workflow (on: workflow_call) that compiles is not C2: only what starts a compile unasked is.
func TestMutantWorkflowCall(t *testing.T) {
	r := stdApp(t)
	r.write(".github/workflows/reuse.yml", "name: reuse\non:\n  workflow_call:\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n"+
		"      - run: cargo build --release\n")
	stdExpect(t, r, "[]", "a reusable workflow that compiles")
}

// TestMutantAliasVerb proves an alias given as a one-word list names its Cargo verb, as a list of two words does.
func TestMutantAliasVerb(t *testing.T) {
	if got := aliasVerb([]any{"publish"}); got != "publish" {
		t.Errorf("aliasVerb([publish]) = %q", got)
	}
	if got := aliasVerb([]any{"clippy", "--workspace"}); got != "clippy" {
		t.Errorf("aliasVerb([clippy --workspace]) = %q", got)
	}
}

// TestMutantFlowKeys proves a flow mapping's values are not triggers: only the keys of on: {...} and the words of on: [...] are.
func TestMutantFlowKeys(t *testing.T) {
	for _, row := range []struct {
		when, on string
		want     []string
	}{
		{"a flow mapping with a plain value", "on: {push: main, workflow_dispatch: }", []string{"push", "workflow_dispatch"}},
		{"a flow mapping with a nested value", "on: {push: {branches: [main]}, workflow_dispatch: }", []string{"push", "workflow_dispatch"}},
		{"a flow list", "on: [push, workflow_dispatch]", []string{"push", "workflow_dispatch"}},
	} {
		on, _ := stdTriggers(row.on + "\njobs:\n  a:\n    runs-on: x\n")
		if got := stdSorted(on); !slices.Equal(got, row.want) {
			t.Errorf("%s: triggers %v, want %v", row.when, got, row.want)
		}
	}
}

// TestMutantShellProgramFolder proves a program named by its folder is read by its name: C:\tools\cargo.exe and /usr/bin/cargo are cargo.
func TestMutantShellProgramFolder(t *testing.T) {
	for _, row := range []struct{ when, cmd, want string }{
		{"a Windows folder and .exe", `C:\tools\cargo.exe build --locked`, "cargo build --locked"},
		{"a Unix folder", "/usr/bin/cargo build --locked", "cargo build --locked"},
	} {
		if got := shellRead(row.cmd); got != row.want {
			t.Errorf("%s: shellRead = %q, want %q", row.when, got, row.want)
		}
	}
}
