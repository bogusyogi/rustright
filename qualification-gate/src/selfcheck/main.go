// Command selfcheck is the gate's checks on its own source.
//
//	go run ./selfcheck                  Class A, run by the gate on its own repository (gate.json at the root):
//	                                    every Go file is formatted, the source passes go vet, and every mutation
//	                                    below still changes the source it names. Nothing here builds the gate.
//	go run ./selfcheck mutations        Show that the tests have teeth: break each fix in a copy of the source,
//	                                    build it, and expect that fix's test to fail. All of them take about
//	                                    forty minutes on two cores.
//	go run ./selfcheck mutations a b    Only the mutations named.
//
// Run from the src folder. mutations.json lists each mutation: the file, the lines to change and what to put,
// the tests that must then fail (Go tests of src, "unit", or of src/e2e), and for some the words the failure
// must say. A mutation whose lines are no longer in the source fails Class A: the fix moved and its mutation
// must move with it.
package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed mutations.json
var mutationsJSON []byte

type mutation struct {
	Name    string `json:"name"`
	File    string `json:"file"`
	Changes []struct {
		Old string `json:"old"`
		New string `json:"new"`
	} `json:"changes"`
	Where  string   `json:"where"`  // "unit": tests of src; "e2e": tests of src/e2e
	Tests  []string `json:"tests"`  // any of them failing catches the mutation
	Expect string   `json:"expect"` // words the failing test must say, where any failure would not do
	Why    string   `json:"why"`
}

func mutations() []mutation {
	var all []mutation
	if err := json.Unmarshal(mutationsJSON, &all); err != nil {
		fmt.Fprintln(os.Stderr, "mutations.json:", err)
		os.Exit(2)
	}
	return all
}

// apply makes a mutation's changes to its file's text. A change of one line is made to every line that is exactly
// that line; a change of several lines must find them once.
func (m mutation) apply(text string) (string, error) {
	for _, c := range m.Changes {
		if strings.Contains(c.Old, "\n") {
			if n := strings.Count(text, c.Old); n != 1 {
				return "", fmt.Errorf("these lines are in %s %d times, not once:\n%s", m.File, n, c.Old)
			}
			text = strings.Replace(text, c.Old, c.New, 1)
			continue
		}
		lines, found := strings.Split(text, "\n"), false
		for i, line := range lines {
			if line == c.Old {
				lines[i], found = c.New, true
			}
		}
		if !found {
			return "", fmt.Errorf("this line is no longer in %s:\n%s", m.File, c.Old)
		}
		text = strings.Join(lines, "\n")
	}
	return text, nil
}

func run(dir string, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, err := c.CombinedOutput()
	return string(out), err
}

// classA is the checks that build nothing of the gate.
func classA(src string) bool {
	ok := true
	say := func(name string, pass bool, detail string) {
		if pass {
			fmt.Printf("%-10s pass\n", name)
		} else {
			fmt.Printf("%-10s FAIL: %s\n", name, strings.TrimSpace(detail))
			ok = false
		}
	}
	out, err := run(src, "gofmt", "-l", ".")
	say("gofmt", err == nil && strings.TrimSpace(out) == "", "not formatted: "+out)
	out, err = run(src, "go", "vet", "./...")
	say("go vet", err == nil, out)
	// the tests there are, by where they are: a mutation that names one that has gone would never be caught
	tests := map[string]string{}
	for where, pattern := range map[string]string{"unit": "*_test.go", "e2e": filepath.Join("e2e", "*_test.go")} {
		files, _ := filepath.Glob(filepath.Join(src, pattern))
		for _, file := range files {
			raw, _ := os.ReadFile(file)
			tests[where] += string(raw)
		}
	}
	var stale []string
	for _, m := range mutations() {
		raw, err := os.ReadFile(filepath.Join(src, m.File))
		if err == nil {
			_, err = m.apply(string(raw))
		}
		named := len(m.Tests) > 0
		for _, test := range m.Tests {
			named = named && strings.Contains(tests[m.Where], "\nfunc "+test+"(")
		}
		if err != nil || !named {
			stale = append(stale, m.Name)
		}
	}
	say("mutations", len(stale) == 0, "these no longer change the source they name, or name a test that is not there: "+strings.Join(stale, ", "))
	return ok
}

// copyTree copies a folder, leaving out build folders and what git keeps.
func copyTree(from, to string) error {
	return filepath.Walk(from, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		if info.IsDir() {
			if name := info.Name(); name == "target" || name == ".git" || name == "__pycache__" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), raw, info.Mode().Perm())
	})
}

// caught breaks one fix in a copy of the source and says whether its tests failed for it: a word for the list,
// whether that is a catch, and what to show if it is not.
func caught(src string, m mutation) (verdict string, ok bool, detail string) {
	work, err := os.MkdirTemp("", "gate-mutation-")
	if err != nil {
		return "NO COPY", false, err.Error()
	}
	defer os.RemoveAll(work)
	// the copy is laid out as the repository is, so a test that reads the sample app beside src finds it
	copySrc := filepath.Join(work, "qualification-gate", "src")
	for _, folder := range []string{"src", "sample-app"} {
		if err := copyTree(filepath.Join(src, "..", folder), filepath.Join(work, "qualification-gate", folder)); err != nil {
			return "NO COPY", false, err.Error()
		}
	}
	raw, err := os.ReadFile(filepath.Join(copySrc, m.File))
	if err != nil {
		return "NOT APPLIED", false, err.Error()
	}
	changed, err := m.apply(string(raw))
	if err != nil {
		return "NOT APPLIED", false, "the source moved; update mutations.json\n" + err.Error()
	}
	if err := os.WriteFile(filepath.Join(copySrc, m.File), []byte(changed), 0o644); err != nil {
		return "NOT APPLIED", false, err.Error()
	}
	exe := "gate"
	if os.PathSeparator == '\\' {
		exe += ".exe"
	}
	if out, err := run(copySrc, "go", "build", "-o", filepath.Join(work, exe), "."); err != nil {
		return "NO BUILD", false, out
	}
	pkg := map[string]string{"unit": ".", "e2e": "./e2e"}[m.Where]
	if pkg == "" {
		return "NOT CAUGHT", false, "it does not say where its tests are (unit or e2e)"
	}
	out, err := run(copySrc, "go", "test", "-count=1", "-timeout", "30m", "-run", "^("+strings.Join(m.Tests, "|")+")$", pkg)
	switch {
	case err == nil && strings.Contains(out, "no tests to run"):
		return "NOT CAUGHT", false, "no test is named: " + strings.Join(m.Tests, ", ")
	case err == nil:
		return "NOT CAUGHT", false, "its tests passed: " + strings.Join(m.Tests, ", ")
	case strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]"):
		return "NO BUILD", false, "the tests did not build\n" + out
	case m.Expect != "" && !strings.Contains(out, m.Expect):
		return "NOT CAUGHT", false, "the test failed, but not with: " + m.Expect + "\n" + out
	}
	return "caught", true, ""
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func main() {
	src, err := os.Getwd()
	if err != nil || !isFile(filepath.Join(src, "go.mod")) || !isFile(filepath.Join(src, "selfcheck", "mutations.json")) {
		fmt.Fprintln(os.Stderr, "selfcheck: run from the gate's src folder")
		os.Exit(2)
	}
	if len(os.Args) < 2 {
		if !classA(src) {
			os.Exit(1)
		}
		return
	}
	if os.Args[1] != "mutations" {
		fmt.Fprintln(os.Stderr, "usage: go run ./selfcheck [mutations [name...]]")
		os.Exit(2)
	}
	only, known, bad := map[string]bool{}, map[string]bool{}, 0
	for _, name := range os.Args[2:] {
		only[name] = true
	}
	for _, m := range mutations() {
		known[m.Name] = true
		if len(only) > 0 && !only[m.Name] {
			continue
		}
		verdict, ok, detail := caught(src, m)
		fmt.Printf("%-12s %s\n", verdict, m.Name)
		if !ok {
			bad++
			fmt.Printf("  %s\n", strings.ReplaceAll(strings.TrimSpace(detail), "\n", "\n  "))
		}
	}
	for name := range only {
		if !known[name] {
			fmt.Printf("%-12s %s\n", "NO SUCH", name)
			bad++
		}
	}
	if bad > 0 {
		fmt.Printf("%d mutation(s) not caught\n", bad)
		os.Exit(1)
	}
	fmt.Println("every fix and ruling is held by its test")
}
