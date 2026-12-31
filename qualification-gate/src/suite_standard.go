package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"gate/internal/discover"
)

var (
	suiteName       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	suiteTest       = regexp.MustCompile(`^Test(?:[A-Z0-9_][A-Za-z0-9_]*)?$`)
	suiteOldCommand = regexp.MustCompile(`rightkit-qa(?:\s|["']|$)|rightkit-gate\.mjs|go-door\.mjs|rightkit_control::pass|rightkit_qa::|qa-native|right-release journeys-build`)
	suiteOldRust    = regexp.MustCompile(`rightkit_control::pass|rightkit_qa::|feature\s*=\s*"qa-native"`)
)

// suiteStandard checks the Gate boundary. RightKit owns selection and verdicts.
// Each declared test must exist and have one executable build on its host.
func suiteStandard(files map[string]bool, read func(string) string, steps stdSteps, say func(string, string, ...any)) map[string][]string {
	manifests := []string{}
	for file := range files {
		if path.Base(file) == "journeys.toml" && !suiteFixture(file) {
			manifests = append(manifests, file)
		}
	}
	slices.Sort(manifests)
	for _, file := range manifests {
		parent := path.Dir(file)
		plan, scopeFiles, scopeRead := steps, files, read
		local := parent != "." && files[path.Join(parent, ".gate.toml")]
		if local {
			scopeFiles = map[string]bool{}
			for name := range files {
				if rel, ok := strings.CutPrefix(name, parent+"/"); ok {
					scopeFiles[rel] = true
				}
			}
			scopeRead = func(name string) string { return read(path.Join(parent, name)) }
			text, _, found, err := discover.Discover(scopeFiles, scopeRead)
			plan = stdSteps{}
			if err != nil || !found || json.Unmarshal([]byte(text), &plan) != nil {
				say("Q1", "%s cannot resolve its local Gate plan: %v", file, err)
				continue
			}
		}
		doc, err := discover.ParseTOML(read(file))
		if err != nil {
			say("Q1", "%s cannot be read: %v", file, err)
			continue
		}
		entries, _ := doc["journey"].([]any)
		if len(entries) == 0 {
			say("Q1", "%s lists no journeys", file)
		}
		for _, old := range []string{"adapter", "bridge", "build"} {
			if doc[old] != nil {
				say("Q1", "%s retains legacy %s alongside Go journeys", file, old)
			}
		}
		seenID, seenTest, outputDir := map[string]string{}, map[string]string{}, map[string]string{}
		for _, entry := range entries {
			j, ok := entry.(map[string]any)
			if !ok {
				say("Q1", "%s has an invalid journey", file)
				continue
			}
			id, _ := j["id"].(string)
			if !suiteName.MatchString(id) {
				say("Q1", "%s has an invalid journey id", file)
				continue
			}
			if other := seenID[strings.ToLower(id)]; other != "" {
				say("Q1", "%s repeats journey %s (%s)", file, id, other)
			}
			seenID[strings.ToLower(id)] = id
			for _, old := range []string{"runner", "entry", "adapter"} {
				if j[old] != nil {
					say("Q1", "%s %s retains legacy %s", file, id, old)
				}
			}
			platforms, _ := j["platforms"].([]any)
			if len(platforms) == 0 {
				say("Q1", "%s %s has no supported host", file, id)
			}
			hosts := map[string]bool{}
			for _, p := range platforms {
				host, _ := p.(string)
				if !slices.Contains([]string{"macos", "windows", "linux", "ios", "android"}, host) || hosts[host] {
					say("Q1", "%s %s has an unknown or repeated host %v", file, id, p)
				}
				hosts[host] = true
			}
			spec, hasGo := j["go"].(map[string]any)
			if !hasGo {
				if j["go"] != nil || j["state"] != "declared" && j["members"] == nil {
					say("Q1", "%s %s has no Go executable or declared state", file, id)
				}
				continue
			}
			ref, _ := spec["output"].(string)
			workspace, output, split := strings.Cut(ref, "/")
			dir, _ := spec["dir"].(string)
			if !split || !suiteName.MatchString(workspace) || !suiteRelative(output) || !(suiteRelative(dir) || dir == ".") {
				say("Q1", "%s %s has an invalid output or package directory", file, id)
				continue
			}
			if !local && parent != "." {
				dir = path.Join(parent, dir)
			}
			var matches []int
			for i, w := range plan.Workspaces {
				if w.ID == workspace && w.Kind == "go" {
					matches = append(matches, i)
				}
			}
			if len(matches) != 1 {
				say("Q1", "%s %s output %s has no unique Go workspace", file, id, ref)
				continue
			}
			w := plan.Workspaces[matches[0]]
			rel, inside := suiteUnder(w.Dir, dir)
			if !inside || !scopeFiles[path.Join(w.Dir, "go.mod")] {
				say("Q1", "%s %s package is outside its Go workspace", file, id)
				continue
			}
			tests := []string{}
			switch v := spec["test"].(type) {
			case string:
				tests = append(tests, v)
			case []any:
				for _, n := range v {
					if s, ok := n.(string); ok {
						tests = append(tests, s)
					} else {
						say("Q1", "%s %s has a non-text test", file, id)
					}
				}
			}
			if len(tests) == 0 {
				say("Q1", "%s %s names no test", file, id)
			}
			for host := range hosts {
				if host == "ios" || host == "android" {
					continue
				}
				key := host + "/" + ref
				if host == "windows" {
					key = strings.ToLower(key)
				}
				if prior := outputDir[key]; prior != "" && prior != dir {
					say("Q1", "%s %s output maps to multiple packages on %s", file, id, host)
				}
				outputDir[key] = dir
				for _, test := range tests {
					testKey := key + "/" + test
					if prior := seenTest[testKey]; prior != "" {
						say("Q1", "%s %s and %s both select %s on %s", file, prior, id, test, host)
					}
					seenTest[testKey] = id
					if !suiteTest.MatchString(test) || test == "TestMain" || !suiteHasTest(scopeFiles, scopeRead, dir, test, host) {
						say("Q1", "%s %s cannot find %s in %s on %s", file, id, test, dir, host)
					}
				}
				count := 0
				for _, raw := range w.Build {
					cmd, outputs := stdStep(raw)
					if suiteStepHost(raw, host) && suiteBuilds(cmd, outputs, output, rel, host) {
						count++
					}
				}
				if count != 1 {
					say("Q1", "%s %s needs one Go test build of %s for %s, found %d", file, id, ref, host, count)
				}
			}
		}
	}
	return suiteRetired(files, read, say)
}

func suiteRelative(s string) bool {
	return s != "" && !strings.ContainsAny(s, "\\:\x00") && !strings.HasPrefix(s, "/") &&
		path.Clean(s) == s && s != "." && s != ".." && !strings.HasPrefix(s, "../")
}

func suiteUnder(root, dir string) (string, bool) {
	if root == "." {
		return dir, dir == "." || suiteRelative(dir)
	}
	if dir == root {
		return ".", true
	}
	return strings.CutPrefix(dir, root+"/")
}

func suiteStepHost(raw []byte, host string) bool {
	var step struct{ Systems []string }
	return json.Unmarshal(raw, &step) == nil && (len(step.Systems) == 0 || slices.Contains(step.Systems, host))
}

func suiteBuilds(cmd string, outputs []string, output, rel, host string) bool {
	want := output + either(host == "windows", ".exe", "")
	found := slices.ContainsFunc(outputs, func(o string) bool {
		return strings.ReplaceAll(o, "{exe}", either(host == "windows", ".exe", "")) == want
	})
	if !found || strings.ContainsAny(cmd, ";|&\r\n") {
		return false
	}
	words := strings.Fields(strings.NewReplacer(`"`, "", "'", "", `\`, "/").Replace(cmd))
	if len(words) < 5 || words[0] != "go" || words[1] != "test" || !slices.Contains(words, "-c") {
		return false
	}
	at := slices.Index(words, "-o")
	if at < 0 || at+1 >= len(words) {
		return false
	}
	out, rooted := words[at+1], false
	for _, prefix := range []string{"$GATE_TARGET_DIR/", "${GATE_TARGET_DIR}/", "%GATE_TARGET_DIR%/"} {
		if tail, ok := strings.CutPrefix(out, prefix); ok {
			out, rooted = tail, true
			break
		}
	}
	if !rooted {
		return false
	}
	pkg := either(rel == ".", ".", "./"+rel)
	if slices.Contains(words, pkg) && out == want {
		return true
	}
	parent := path.Dir(rel)
	all := either(parent == ".", "./...", "./"+parent+"/...")
	if slices.Contains(words, all) {
		return strings.HasSuffix(out, "/") && want == path.Join(strings.TrimSuffix(out, "/"), path.Base(rel)+".test"+either(host == "windows", ".exe", ""))
	}
	return false
}

func suiteHasTest(files map[string]bool, read func(string) string, dir, name, host string) bool {
	for file := range files {
		if path.Dir(file) != dir || !strings.HasSuffix(file, "_test.go") {
			continue
		}
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH = map[string]string{"macos": "darwin", "windows": "windows", "linux": "linux"}[host], "amd64"
		if host == "macos" {
			ctx.GOARCH = "arm64"
		}
		ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(read(file))), nil }
		ok, err := ctx.MatchFile(".", path.Base(file))
		if err != nil || !ok {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, read(file), parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		testingNames := map[string]bool{}
		for _, imp := range f.Imports {
			if imp.Path.Value == `"testing"` {
				alias := "testing"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				testingNames[alias] = true
			}
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || fn.Recv != nil || fn.Type.TypeParams != nil || fn.Type.Results != nil || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
				continue
			}
			ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			sel, ok := ptr.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "T" {
				continue
			}
			ident, ok := sel.X.(*ast.Ident)
			if ok && testingNames[ident.Name] {
				return true
			}
		}
	}
	return false
}

// Only active files count: tests and frozen fixtures may hold retired input to
// prove rejection. It gives each line the pins, commands and bytes behind it.
func suiteRetired(files map[string]bool, read func(string) string, say func(string, string, ...any)) map[string][]string {
	evidence := map[string][]string{}
	found := func(found []string, format, file string) {
		if len(found) == 0 {
			return
		}
		line := "Q1 " + fmt.Sprintf(format, file)
		evidence[line] = append(evidence[line], found...)
		say("Q1", format, file)
	}
	pins := suiteLegacyPins(files, read)
	for _, key := range slices.Sorted(maps.Keys(pins)) {
		found([]string{key}, "%s retains a retired QA pin", pins[key])
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if suiteFixture(file) || stdNotScripts.MatchString(file) {
			continue
		}
		base := path.Base(file)
		if base == "rightkit-gate.mjs" || base == "go-door.mjs" {
			found([]string{sha256Hex([]byte(strings.ReplaceAll(read(file), "\r", "")))}, "%s is a retired launcher", file)
		}
		var commands []string
		var pkg struct{ Scripts map[string]string }
		if base == "package.json" && json.Unmarshal([]byte(read(file)), &pkg) == nil {
			for name, cmd := range pkg.Scripts {
				if suiteOldCommand.MatchString(cmd) {
					commands = append(commands, name+"="+cmd)
				}
			}
		}
		re := either(path.Ext(file) == ".rs", suiteOldRust, suiteOldCommand)
		if (base == ".gate.toml" || re == suiteOldRust || suiteScript(file)) && stdCode(read(file), re) {
			for line := range strings.SplitSeq(codeSource(read(file), re), "\n") {
				if stdCode(line, re) {
					commands = append(commands, strings.TrimSpace(line))
				}
			}
		}
		found(commands, "%s calls a retired QA route", file)
	}
	return evidence
}

func suiteFixture(file string) bool {
	return isFixturePath(file) || strings.HasPrefix(file, "qualification-gate/fixture-app/") ||
		strings.HasPrefix(file, "qualification-gate/sample-app/")
}

func suiteScript(file string) bool {
	return slices.Contains([]string{".sh", ".ps1", ".mjs", ".js", ".cmd", ".bat", ".zsh"}, strings.ToLower(path.Ext(file)))
}
