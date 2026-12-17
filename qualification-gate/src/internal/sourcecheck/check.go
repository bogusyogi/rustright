// Package sourcecheck contains the prebuilt gate's noncompiling source checks.
package sourcecheck

import (
	"bytes"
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

// Check reads source without starting a tool or compiling anything: every Go file is formatted.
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
	return ok
}
