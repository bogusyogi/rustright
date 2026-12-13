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
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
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
	Where  string   `json:"where"`  // "unit": tests of src; "e2e": tests of src/e2e; "standard": of src/standard
	Tests  []string `json:"tests"`  // any of them failing catches the mutation
	Expect string   `json:"expect"` // words the failing test must say; " | " between the ways it may fail
	Why    string   `json:"why"`
}

// part says whether item i of n items falls in the part named "k/n": every item is in exactly one of the n parts.
// "" is everything. The parts are for running one list on several machines at once.
func part(spec string, i int) (bool, error) {
	if spec == "" {
		return true, nil
	}
	var k, n int
	if c, err := fmt.Sscanf(spec, "%d/%d", &k, &n); c != 2 || err != nil || n < 1 || k < 1 || k > n || fmt.Sprintf("%d/%d", k, n) != spec {
		return false, fmt.Errorf("a part is k/n with 1 <= k <= n, not %q", spec)
	}
	return i%n == k-1, nil
}

// e2ePart is the end-to-end tests of one part, as a pattern for go test -run. The tests are those the test files
// declare; each has a weight in e2e/weights.json (the seconds it adds to a run, measured), the median where it
// has none. The heaviest goes first to the lightest part, so the parts take about as long as each other, and
// every test is in exactly one.
func e2eParts(src string, n int) ([][]string, error) {
	return e2eDeal(src, n, nil)
}

// e2eHeavy is the end-to-end tests that compile a real workspace with every core of the machine, so that on one
// machine they run one at a time, in a lane of their own, with nothing else in it (Gate boss, 12 December: shape
// (a'), from the measured run of 3db7eb3a: 326 s and 160 s, under contention, of 2382 s in all).
var e2eHeavy = []string{"TestSampleQualifiesColdThenTheSameAgainThenSixEdits", "TestSampleTestsHoldUpNoOtherCompileAndTheTwoWorkspacesBuildAtOnce"}

// Read declarations, never a test program embedded in fixture text.
func declaredTests(pattern string) (map[string]bool, error) {
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			if fn.Type.Params.NumFields() != 1 || fn.Type.Results != nil {
				continue
			}
			if ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr); ok {
				if typ, ok := ptr.X.(*ast.SelectorExpr); ok && typ.Sel.Name == "T" {
					names[fn.Name.Name] = true
				}
			}
		}
	}
	return names, nil
}

// e2eDeal deals the tests, but those left out, into n parts by weight.
func e2eDeal(src string, n int, leave map[string]bool) ([][]string, error) {
	declared, err := declaredTests(filepath.Join(src, "e2e", "*_test.go"))
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range declared {
		if !leave[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	weights := map[string]float64{}
	raw, err := os.ReadFile(filepath.Join(src, "e2e", "weights.json"))
	if err == nil {
		err = json.Unmarshal(raw, &weights)
	}
	if err != nil || len(names) == 0 {
		return nil, fmt.Errorf("e2e/weights.json or the tests could not be read: %v", err)
	}
	var known []float64
	for _, w := range weights {
		known = append(known, w)
	}
	sort.Float64s(known)
	weight := func(name string) float64 {
		if w, ok := weights[name]; ok {
			return w
		} else if len(known) == 0 {
			return 1
		}
		return known[len(known)/2]
	}
	sort.SliceStable(names, func(a, b int) bool {
		if weight(names[a]) != weight(names[b]) {
			return weight(names[a]) > weight(names[b])
		}
		return names[a] < names[b]
	})
	parts, load := make([][]string, n), make([]float64, n)
	for _, name := range names {
		least := 0
		for i := range load {
			if load[i] < load[least] {
				least = i
			}
		}
		parts[least], load[least] = append(parts[least], name), load[least]+weight(name)
	}
	return parts, nil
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
	tests := map[string]map[string]bool{}
	for where, pattern := range map[string]string{"unit": "*_test.go", "e2e": filepath.Join("e2e", "*_test.go"), "standard": filepath.Join("standard", "*_test.go")} {
		tests[where], err = declaredTests(filepath.Join(src, pattern))
		if err != nil {
			say("mutations", false, err.Error())
			return false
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
			named = named && tests[m.Where][test]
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
	pkg := map[string]string{"unit": ".", "e2e": "./e2e", "standard": "./standard"}[m.Where]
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
	case !failedNamed(out, m.Tests):
		return "NOT CAUGHT", false, "no test it names failed (a panic, or another test): " + strings.Join(m.Tests, ", ") + "\n" + out
	case !slices.ContainsFunc(strings.Split(m.Expect, " | "), func(said string) bool { return strings.Contains(out, said) }):
		return "NOT CAUGHT", false, "the test failed, but not with: " + m.Expect + "\n" + out
	}
	return "caught", true, firstSaid(out)
}

// failedNamed is whether one of the tests a mutation names failed (Q5, 11 December: a failure of anything else,
// a panic or a timeout, is not its catch).
func failedNamed(out string, tests []string) bool {
	for _, test := range tests {
		if strings.Contains(out, "--- FAIL: "+test+" ") {
			return true
		}
	}
	return false
}

// firstSaid is the first thing a failing test said: what a mutation's `expect` is taken from.
func firstSaid(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "_test.go:") {
			return strings.TrimSpace(line)
		}
	}
	return ""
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
	if os.Args[1] == "e2e-part" && len(os.Args) == 3 { // go test -run "$(go run ./selfcheck e2e-part 2/3)" ./e2e
		var k, n int
		_, _ = fmt.Sscanf(os.Args[2], "%d/%d", &k, &n)
		parts, err := e2eParts(src, max(n, 1))
		if _, bad := part(os.Args[2], 0); bad != nil || err != nil {
			fmt.Fprintln(os.Stderr, "selfcheck:", bad, err)
			os.Exit(2)
		}
		fmt.Println("^(" + strings.Join(parts[k-1], "|") + ")$")
		return
	}
	if os.Args[1] == "e2e-local" { // the e2e parts on this machine at once, timed against CI (local.go)
		os.Exit(e2eLocal(src, os.Args[2:]))
	}
	if os.Args[1] != "mutations" {
		fmt.Fprintln(os.Stderr, "usage: go run ./selfcheck [mutations [--part k/n] [name...] | e2e-part k/n | e2e-local [--parts n] [--limit 20m] [--out dir]]")
		os.Exit(2)
	}
	only, known, bad, spec := map[string]bool{}, map[string]bool{}, 0, ""
	names := os.Args[2:]
	if len(names) >= 2 && names[0] == "--part" {
		spec, names = names[1], names[2:]
	}
	for _, name := range names {
		only[name] = true
	}
	var chosen []mutation
	for i, m := range mutations() {
		known[m.Name] = true
		if in, err := part(spec, i); err != nil {
			fmt.Fprintln(os.Stderr, "selfcheck:", err)
			os.Exit(2)
		} else if in && (len(only) == 0 || only[m.Name]) {
			chosen = append(chosen, m)
		}
	}
	// Several at once, each in its own copy (Q5): half the cores, as each builds the gate and runs its tests.
	type outcome struct {
		verdict, detail string
		ok              bool
		done            chan struct{}
	}
	outcomes, slots := make([]outcome, len(chosen)), make(chan struct{}, max(1, runtime.NumCPU()/2))
	for i := range chosen {
		outcomes[i].done = make(chan struct{})
		go func(i int) {
			slots <- struct{}{}
			defer func() { <-slots; close(outcomes[i].done) }()
			outcomes[i].verdict, outcomes[i].ok, outcomes[i].detail = caught(src, chosen[i])
		}(i)
	}
	for i, m := range chosen {
		<-outcomes[i].done
		fmt.Printf("%-12s %s\n", outcomes[i].verdict, m.Name)
		if !outcomes[i].ok {
			bad++
			fmt.Printf("  %s\n", strings.ReplaceAll(strings.TrimSpace(outcomes[i].detail), "\n", "\n  "))
		} else if m.Expect == "" {
			fmt.Printf("  says: %s\n", outcomes[i].detail)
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
