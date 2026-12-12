package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
		if seen[m.Name] || len(m.Tests) == 0 || (m.Where != "unit" && m.Where != "e2e" && m.Where != "standard") {
			t.Fatalf("%s: named twice, or names no test, or does not say where its tests are", m.Name)
		}
		if strings.TrimSpace(m.Expect) == "" { // Q5, 11 December: any failure of its tests did, unrelated or not
			t.Fatalf("%s does not say what its test must say when it fails ('expect')", m.Name)
		}
		for _, test := range m.Tests { // found 11 December: a test was renamed and its mutation still named the old one
			files, _ := filepath.Glob(filepath.Join("..", map[string]string{"unit": "", "e2e": "e2e", "standard": "standard"}[m.Where], "*_test.go"))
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

// A list run in parts on several machines: every item is in exactly one part, whatever the number of parts.
func TestEveryMutationIsInExactlyOnePart(t *testing.T) {
	for n := 1; n <= 12; n++ {
		for i := range mutations() {
			in := 0
			for k := 1; k <= n; k++ {
				if yes, err := part(fmt.Sprintf("%d/%d", k, n), i); err != nil {
					t.Fatal(err)
				} else if yes {
					in++
				}
			}
			if in != 1 {
				t.Fatalf("mutation %d is in %d of %d parts", i, in, n)
			}
		}
	}
	for _, bad := range []string{"0/3", "4/3", "1/0", "x", "1/3 ", "01/3"} {
		if _, err := part(bad, 0); err == nil {
			t.Errorf("%q was taken as a part", bad)
		}
	}
}

func TestEveryEndToEndTestIsInExactlyOnePart(t *testing.T) {
	declared := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join("..", "e2e", "*_test.go"))
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		for _, m := range regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`).FindAllStringSubmatch(string(raw), -1) {
			declared[m[1]] = true
		}
	}
	if len(declared) < 100 {
		t.Fatalf("only %d end-to-end tests were found", len(declared))
	}
	for n := 1; n <= 6; n++ {
		parts, err := e2eParts("..", n)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]int{}
		for _, names := range parts {
			if len(names) == 0 {
				t.Fatalf("a part of %d is empty", n)
			}
			for _, name := range names {
				seen[name]++
			}
		}
		for name := range declared {
			if seen[name] != 1 {
				t.Fatalf("%s is in %d of %d parts", name, seen[name], n)
			}
		}
		if len(seen) != len(declared) {
			t.Fatalf("%d parts hold %d tests; %d are declared", n, len(seen), len(declared))
		}
	}
}

// The heavy lane is the named tests, each declared once, and no part of the others holds one.
func TestTheHeavyLaneIsItsNamedTestsAndNoPartHoldsOne(t *testing.T) {
	heavy := map[string]bool{}
	for _, name := range e2eHeavy {
		heavy[name] = true
	}
	all, err := e2eParts("..", 1)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, name := range all[0] {
		if heavy[name] {
			found++
		}
	}
	if found != len(e2eHeavy) || len(heavy) != len(e2eHeavy) {
		t.Fatalf("the heavy lane %v: %d of them are declared tests", e2eHeavy, found)
	}
	rest, err := e2eDeal("..", 2, heavy)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest[0])+len(rest[1])+len(e2eHeavy) != len(all[0]) {
		t.Fatalf("the lane and the two groups hold %d+%d+%d of %d tests", len(e2eHeavy), len(rest[0]), len(rest[1]), len(all[0]))
	}
	for _, part := range rest {
		for _, name := range part {
			if heavy[name] {
				t.Fatalf("%s is in the lane and a group", name)
			}
		}
	}
}
