package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func change(t *testing.T, changes string) mutation {
	t.Helper()
	var m mutation
	if err := json.Unmarshal([]byte(`{"file": "x.go", "changes": `+changes+`}`), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEveryMutationChangesTheSourceItNamesAndNamesItsTests(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range mutations() {
		raw, err := os.ReadFile(filepath.Join("..", m.File))
		if err != nil {
			t.Fatalf("%s: %v", m.Name, err)
		}
		changed, err := m.apply(string(raw))
		if err != nil || changed == string(raw) {
			t.Fatalf("%s does not change %s: %v", m.Name, m.File, err)
		}
		if seen[m.Name] || len(m.Tests) == 0 || (m.Where != "unit" && m.Where != "e2e") {
			t.Fatalf("%s: named twice, or names no test, or does not say where its tests are", m.Name)
		}
		for _, test := range m.Tests { // found 11 December: a test was renamed and its mutation still named the old one
			files, _ := filepath.Glob(filepath.Join("..", map[string]string{"unit": "", "e2e": "e2e"}[m.Where], "*_test.go"))
			found := false
			for _, file := range files {
				text, _ := os.ReadFile(file)
				found = found || strings.Contains(string(text), "\nfunc "+test+"(")
			}
			if !found {
				t.Fatalf("%s names the test %s, and there is none of that name", m.Name, test)
			}
		}
		seen[m.Name] = true
	}
	if len(seen) < 148 {
		t.Fatalf("%d mutations; there were 148 on 11 December 2026, and a fix that goes takes its mutation with it by an edit here", len(seen))
	}
}

func TestAChangeOfOneLineIsMadeToEveryLineThatIsExactlyThatLine(t *testing.T) {
	m := change(t, `[{"old": "\ta := 1", "new": "\ta := 2"}]`)
	got, err := m.apply("func f() {\n\ta := 1\n}\n\nfunc g() {\n\ta := 1\n\ta := 10\n}\n")
	if err != nil || got != "func f() {\n\ta := 2\n}\n\nfunc g() {\n\ta := 2\n\ta := 10\n}\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := m.apply("func f() {\n\ta := 10\n}\n"); err == nil {
		t.Fatal("a line that is only part of another was taken for it")
	}
}

func TestAChangeOfSeveralLinesMustFindThemOnce(t *testing.T) {
	m := change(t, `[{"old": "\tif x {\n\t\treturn\n\t}", "new": "\treturn"}]`)
	if got, err := m.apply("func f() {\n\tif x {\n\t\treturn\n\t}\n}\n"); err != nil || got != "func f() {\n\treturn\n}\n" {
		t.Fatalf("%q %v", got, err)
	}
	twice := "func f() {\n\tif x {\n\t\treturn\n\t}\n\tif x {\n\t\treturn\n\t}\n}\n"
	if _, err := m.apply(twice); err == nil {
		t.Fatal("lines that are there twice were changed")
	}
}
