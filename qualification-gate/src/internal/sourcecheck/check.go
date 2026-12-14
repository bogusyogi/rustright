// Package sourcecheck contains the prebuilt gate's noncompiling source checks.
package sourcecheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Mutation struct {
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

// Read declarations, never a test program embedded in fixture text.
func DeclaredTests(pattern string) (map[string]bool, error) {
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

// Apply makes a mutation's changes to its file's text. A change of one line is made to every line that is exactly
// that line; a change of several lines must find them once.
func (m Mutation) Apply(text string) (string, error) {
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

// Check reads source and the candidate's mutation catalog without starting a tool or compiling anything.
func Check(src string, out io.Writer) bool {
	ok := true
	say := func(name string, pass bool, detail string) {
		if pass {
			fmt.Fprintf(out, "%-10s pass\n", name)
		} else {
			fmt.Fprintf(out, "%-10s FAIL: %s\n", name, strings.TrimSpace(detail))
			ok = false
		}
	}
	var unformatted []string
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != src && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		formatted, err := format.Source(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if !bytes.Equal(raw, formatted) {
			unformatted = append(unformatted, path)
		}
		return nil
	})
	say("gofmt", err == nil && len(unformatted) == 0, fmt.Sprintf("%v %s", err, strings.Join(unformatted, ", ")))
	raw, err := os.ReadFile(filepath.Join(src, "selfcheck", "mutations.json"))
	var all []Mutation
	if err == nil {
		err = json.Unmarshal(raw, &all)
	}
	if err != nil || len(all) == 0 {
		say("mutations", false, fmt.Sprintf("cannot read a nonempty mutation catalog: %v", err))
		return false
	}
	tests := map[string]map[string]bool{}
	for where, pattern := range map[string]string{"unit": "*_test.go", "e2e": filepath.Join("e2e", "*_test.go"), "standard": filepath.Join("standard", "*_test.go")} {
		tests[where], err = DeclaredTests(filepath.Join(src, pattern))
		if err != nil {
			say("mutations", false, err.Error())
			return false
		}
	}
	var stale []string
	for _, m := range all {
		raw, err := os.ReadFile(filepath.Join(src, m.File))
		if err == nil {
			_, err = m.Apply(string(raw))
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
