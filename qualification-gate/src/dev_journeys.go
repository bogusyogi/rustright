package main

import (
	"encoding/json"
	"fmt"
	"gate/internal/discover"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"runtime"
	"slices"
	"strings"
)

// Dev products select their tester alongside the app. Nothing here executes
// a journey, grants a QA pass or changes release admission.
func (c *Config) devTesters(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	app, desktop := "", false
	for _, id := range ids {
		w := c.workspace(id)
		if w == nil {
			continue
		}
		if c.privateEntry(w) || w.DevEntry != "" || strings.HasSuffix(id, "-dev") || c.committed[path.Join(w.Dir, "tauri.conf.json")] {
			app, desktop = id, true
			if w.DevEntry != "" {
				app = w.DevEntry
			}
			break
		}
		if strings.HasSuffix(id, "-cli") || strings.HasSuffix(id, "-service") || strings.HasSuffix(id, "-daemon") || id == "cli" || c.committed[path.Join(w.Dir, "src/main.rs")] || c.committed[path.Join(w.Dir, "main.go")] && w.Kind == "go" && slices.ContainsFunc(w.Build, func(step Step) bool {
			// Hosted bundle verification produces no application executable.
			return w.Dir != "qualification-gate/src" || len(step.Outputs) != 0 ||
				(step.Cmd != "python3 -B ../../tools/qualification/native.py verify" && step.Cmd != "python -B ../../tools/qualification/native.py verify")
		}) {
			app = id
		}
	}
	if app == "" {
		return nil, nil
	}
	const manifest = "journeys.toml"
	if !c.committed[manifest] {
		return nil, refusal{"Q2 " + app + " needs journeys.toml with executable Go journeys for its product surface"}
	}
	reader := &blobReader{repo: c.repo, blobs: c.policyBlobs}
	defer reader.close()
	doc, err := discover.ParseTOML(reader.read(manifest))
	if err != nil {
		return nil, refusal{"Q2 journeys.toml: " + err.Error()}
	}
	host := strings.Replace(runtime.GOOS, "darwin", "macos", 1)
	var plan stdSteps
	if err = json.Unmarshal([]byte(c.qaPlan), &plan); err != nil {
		return nil, err
	}
	var faults []string
	// Use the original cross-host plan. Resolved workspaces have already lost
	// other hosts' outputs. Do not apply the historical Q1 suppression list.
	suiteStandard(c.committed, reader.read, plan, func(rule, format string, args ...any) {
		if len(faults) < 4 {
			faults = append(faults, fmt.Sprintf(format, args...))
		}
	})
	if reader.err != nil {
		return nil, reader.err
	}
	if len(faults) > 0 {
		return nil, refusal{"Q2 " + strings.Join(faults, "; ")}
	}
	if doc["version"] != int64(1) || !suiteName.MatchString(qaText(doc["app"])) {
		return nil, refusal{"Q2 invalid journey app or version"}
	}
	for k := range doc {
		if !slices.Contains([]string{"app", "version", "programs", "tests", "journey"}, k) {
			return nil, refusal{"Q2 unsupported manifest key " + k}
		}
	}
	if x, ok := doc["tests"]; ok {
		v, _ := x.(map[string]any)
		n, valid := v["untagged_baseline"].(int64)
		if !valid || len(v) != 1 || n < 0 {
			return nil, refusal{"Q2 invalid tests baseline"}
		}
	}
	if desktop {
		pg, _ := doc["programs"].(map[string]any)
		ws, out, _ := strings.Cut(qaText(pg["app"]), "/")
		target := c.workspace(ws)
		if len(pg) != 2 || ws != app || target == nil || !suiteRelative(out) || pg["controller"] != "rightkit-agent-tools/release/right-ctl" || !slices.ContainsFunc(target.Build, func(s Step) bool {
			return slices.ContainsFunc(s.Outputs, func(v string) bool {
				return strings.ReplaceAll(v, "{exe}", either(host == "windows", ".exe", "")) == out+either(host == "windows", ".exe", "")
			})
		}) {
			return nil, refusal{"Q2 programs must bind the selected private app output and right-ctl"}
		}
	}
	rows, _ := doc["journey"].([]any)
	leaves := map[string]bool{}
	byDir := map[string]map[string]bool{}
	var testers []string
	matched := false
	for _, v := range rows {
		row, _ := v.(map[string]any)
		id := qaText(row["id"])
		for key := range row {
			if !slices.Contains([]string{"id", "title", "platforms", "go", "state", "surface", "tier", "class", "tokens", "batch", "reset", "members", "release_critical"}, key) {
				return nil, refusal{"Q2 unsupported journey key " + key}
			}
		}
		if _, ok := row["platforms"].([]any); !ok {
			return nil, refusal{"Q2 invalid platforms " + id}
		}
		if row["tier"] != nil && !slices.Contains([]string{"fast", "full", "slow"}, qaText(row["tier"])) {
			return nil, refusal{"Q2 invalid tier " + id}
		}
		if row["class"] != nil && !slices.Contains([]string{"core", "external", "physical", "manual"}, qaText(row["class"])) {
			return nil, refusal{"Q2 invalid class " + id}
		}
		if (row["batch"] == nil) != (row["reset"] == nil) {
			return nil, refusal{"Q2 incomplete batch " + id}
		}
		if strings.TrimSpace(qaText(row["title"])) == "" || row["state"] != nil && row["state"] != "runnable" {
			return nil, refusal{"Q2 " + id + " needs a title and executable coverage"}
		}
		if row["members"] != nil {
			if _, ok := row["members"].([]any); !ok || len(qaList(row["members"])) == 0 || row["go"] != nil || row["surface"] != nil {
				return nil, refusal{"Q2 invalid group " + id}
			}
			continue
		}
		spec, _ := row["go"].(map[string]any)
		surface := qaText(row["surface"])
		if len(spec) != 3 || len(qaList(spec["test"])) == 0 || !slices.Contains([]string{"engine", "sdk", "package", "native", "dev", "mobile", "web"}, surface) {
			return nil, refusal{"Q2 invalid leaf " + id}
		}
		if surface == "dev" && (!suiteName.MatchString(qaText(row["batch"])) || row["reset"] != "verified" && row["reset"] != "restart") {
			return nil, refusal{"Q2 " + id + " needs managed reset"}
		}
		for _, os := range qaList(row["platforms"]) {
			leaves[id+"/"+os] = true
		}
		if !leaves[id+"/"+host] {
			continue
		}
		if desktop && surface == "dev" || !desktop && surface == "engine" {
			matched = true
		}
		tester, _, _ := strings.Cut(qaText(spec["output"]), "/")
		w := c.workspace(tester)
		if w == nil || w.Kind != "go" || !slices.ContainsFunc(w.Tests, func(s Step) bool { return strings.Join(strings.Fields(s.Cmd), " ") == "go vet ./..." }) {
			return nil, refusal{"Q2 " + id + " requires a host Go tester with go vet ./..."}
		}
		if !slices.Contains(testers, tester) {
			testers = append(testers, tester)
		}
		dir := qaText(spec["dir"])
		if byDir[dir] == nil {
			byDir[dir] = map[string]bool{}
		}
		for _, name := range qaList(spec["test"]) {
			byDir[dir][name] = true
		}
	}
	if !matched {
		return nil, refusal{"Q2 " + app + " lacks executable " + either(desktop, "dev", "engine") + " journeys on " + host}
	}
	for _, v := range rows {
		row := v.(map[string]any)
		for _, member := range qaList(row["members"]) {
			for _, os := range qaList(row["platforms"]) {
				if !leaves[member+"/"+os] {
					return nil, refusal{"Q2 group member is not executable: " + member + "/" + os}
				}
			}
		}
	}
	if err := c.requiredJourneyIDs(leaves); err != nil {
		return nil, err
	}
	if err := c.checkJourneyBodies(reader, byDir, host); err != nil {
		return nil, err
	}
	return testers, reader.err
}

func qaText(v any) string { s, _ := v.(string); return s }
func qaList(v any) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	a, _ := v.([]any)
	out := []string{}
	for _, x := range a {
		out = append(out, qaText(x))
	}
	return out
}

// Product scope comes from the product's own tracked mainline manifest.
// A group is never evidence for one of its individual members.
func (c *Config) requiredJourneyIDs(leaves map[string]bool) error {
	base := trunkOf(c.repo)
	if base == "" {
		base, _ = gitLine(c.repo, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/master^{commit}")
	}
	if base == "" {
		return refusal{"Q2 cannot establish product journey scope from origin/main or origin/master"}
	}
	text, err := gitLine(c.repo, "show", base+":journeys.toml")
	if err != nil {
		return refusal{"Q2 product scope missing on mainline; approve the product journey inventory first"}
	}
	doc, err := discover.ParseTOML(text)
	if err != nil {
		return err
	}
	rows, _ := doc["journey"].([]any)
	required := 0
	for _, v := range rows {
		row, _ := v.(map[string]any)
		if row["members"] != nil {
			continue
		}
		for _, host := range qaList(row["platforms"]) {
			key := qaText(row["id"]) + "/" + host
			if !leaves[key] {
				return refusal{"Q2 missing required product journey " + key}
			}
			required++
		}
	}
	if required == 0 {
		return refusal{"Q2 no product journey scope on mainline"}
	}
	return nil
}

func (c *Config) checkJourneyBodies(reader *blobReader, dirs map[string]map[string]bool, host string) error {
	for file := range c.committed {
		dir := path.Dir(file)
		if !strings.HasSuffix(file, "_test.go") || dirs[dir] == nil && !strings.Contains("/"+dir+"/", "/qa/go/journeys/") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, reader.read(file), parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" || !suiteTest.MatchString(fn.Name.Name) {
				continue
			}
			name := fn.Name.Name
			if !suiteHasTest(map[string]bool{file: true}, reader.read, dir, name, host) {
				continue
			}
			if !dirs[dir][name] {
				return refusal{fmt.Sprintf("Q2 undeclared journey %s in %s", name, file)}
			}
			meaningful := false
			if fn.Body != nil {
				for _, stmt := range fn.Body.List {
					if _, early := stmt.(*ast.ReturnStmt); early {
						break
					}
					if e, ok := stmt.(*ast.ExprStmt); ok {
						if call, ok := e.X.(*ast.CallExpr); ok {
							if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"Skip", "SkipNow", "Skipf"}, sel.Sel.Name) {
								return refusal{"Q2 unconditional skip " + name}
							}
						}
					}
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						switch x := call.Fun.(type) {
						case *ast.SelectorExpr:
							if !slices.Contains([]string{"Skip", "Skipf", "SkipNow", "Log", "Logf", "Helper", "Parallel"}, x.Sel.Name) {
								meaningful = true
							}
						case *ast.Ident:
							if x.Name != "println" && x.Name != "print" {
								meaningful = true
							}
						}
					}
					return true
				})
			}
			if !meaningful {
				return refusal{"Q2 empty or placeholder journey " + name}
			}
		}
	}
	return nil
}

func (c *Config) withTesters(ids []string) ([]string, error) {
	testers, err := c.devTesters(ids)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(ids)
	for _, id := range testers {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (c *Config) admitTestPolicy(a *parsed) error {

	if a.flag["release"] || a.one("to", "build") == "package" {
		return nil
	}
	ids := a.val["workspace"]
	if len(ids) == 0 {
		for i := range c.Workspaces {
			w := &c.Workspaces[i]
			if w.DevEntry != "" {
				ids = append(ids, w.DevEntry)
			}
		}
		if len(ids) == 0 && len(c.Workspaces) == 1 {
			ids = []string{c.Workspaces[0].ID}
		}
	}
	_, qa := c.devTesters(ids)
	return qa
}
