package main

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

type nodeManifest struct {
	Name                                                                  string
	Dependencies, DevDependencies, PeerDependencies, OptionalDependencies map[string]string
	Scripts                                                               map[string]string
}
type nodePackageSet struct {
	sha   string
	known bool
	names map[string]bool
	byDir map[string]nodeManifest
}

// pnpm can link a sibling even when the dependency is an ordinary
// version range. Resolve the package names from this exact tree once.
func (r *stageRun) nodePackageSet() *nodePackageSet {
	if r.nodePackages != nil && r.nodePackages.sha == r.sha {
		return r.nodePackages
	}
	set := &nodePackageSet{sha: r.sha, names: map[string]bool{}, byDir: map[string]nodeManifest{}}
	r.nodePackages = set
	files, blobs, err := commitFiles(r.repo, r.sha)
	if err != nil {
		return set
	}
	reader := &blobReader{repo: r.repo, blobs: blobs}
	defer reader.close()
	for _, w := range r.cfg.Workspaces {
		dir := cleanOrDot(w.Dir)
		file := path.Join(dir, "package.json")
		if w.Kind != "node" || !files[file] {
			continue
		}
		var m *nodeManifest
		if json.Unmarshal([]byte(reader.read(file)), &m) != nil || m == nil {
			return set
		}
		set.byDir[dir] = *m
		if m.Name != "" {
			set.names[m.Name] = true
		}
	}
	set.known = reader.err == nil
	return set
}

var testScript = regexp.MustCompile(`\btest\b`)

// A workspace may build a sibling's dist during setup. Keep those setups,
// package jobs, staged inputs and consumers outside the independent sets.
func (r *stageRun) separatePackage(ws *Workspace) bool {
	if ws.Kind != "go" && ws.Kind != "node" || len(ws.Inputs) != 0 || cleanOrDot(ws.Dir) == "." {
		return false
	}
	for _, step := range ws.Setup {
		if ws.Kind != "node" || step.Cmd != "pnpm install --frozen-lockfile --ignore-scripts --offline" {
			return false
		}
	}
	plainNode := true
	for _, list := range [][]Step{ws.B, ws.Build, ws.Tests} {
		for _, step := range list {
			plainNode = plainNode && strings.HasPrefix(step.Cmd, "node ")
			if namesCargo.MatchString(step.Cmd) {
				return false
			}
		}
	}
	if ws.Kind == "go" {
		return true
	}
	for _, list := range [][]Step{ws.B, ws.Build} {
		if slices.ContainsFunc(list, func(s Step) bool { return strings.Contains(s.Cmd, "--test") }) {
			return false
		}
	}
	set := r.nodePackageSet()
	if !set.known {
		return false
	}
	m, ok := set.byDir[cleanOrDot(ws.Dir)]
	if !ok {
		// An explicitly named script folder has no package lifecycle.
		return len(ws.Setup) == 0 && plainNode
	}
	for _, deps := range []map[string]string{m.Dependencies, m.DevDependencies, m.PeerDependencies, m.OptionalDependencies} {
		for name, spec := range deps {
			if set.names[name] || strings.HasPrefix(spec, "npm:") || strings.HasPrefix(spec, "workspace:") || strings.HasPrefix(spec, "link:") || strings.HasPrefix(spec, "file:") || strings.HasPrefix(spec, "portal:") {
				return false
			}
		}
	}
	uncapped := strings.Contains(m.Scripts["test"], "--test")
	if uncapped {
		for _, list := range [][]Step{ws.B, ws.Build} {
			if slices.ContainsFunc(list, func(s Step) bool { return testScript.MatchString(s.Cmd) }) {
				return false
			}
		}
	}
	for name, cmd := range m.Scripts {
		if name != "test" && (strings.Contains(cmd, "--test") || uncapped && testScript.MatchString(cmd)) {
			return false
		}
		if strings.Contains(cmd, "--filter") || strings.Contains(cmd, "../") || strings.Contains(cmd, `..\`) || namesCargo.MatchString(cmd) {
			return false
		}
	}
	return true
}

// Node's built-in test runner ignores the Vitest worker limit, and
// --test-concurrency is not allowed in NODE_OPTIONS. Keep the builds
// parallel but run these test phases alone, without rewriting scripts.
func (r *stageRun) exclusiveNodeTests(w *Workspace) bool {
	if w.Kind != "node" || len(w.Tests) == 0 {
		return false
	}
	if slices.ContainsFunc(w.Tests, func(s Step) bool { return strings.Contains(s.Cmd, "--test") }) {
		return true
	}
	manifest := r.nodePackageSet().byDir[cleanOrDot(w.Dir)]
	return strings.Contains(manifest.Scripts["test"], "--test")
}

func packageConflict(a, b *Workspace) bool {
	overlap := func(x, y string) bool {
		x, y = strings.ToLower(cleanOrDot(x)), strings.ToLower(cleanOrDot(y))
		return x == "." || y == "." || x == y || strings.HasPrefix(x, y+"/") || strings.HasPrefix(y, x+"/")
	}
	reads := func(w *Workspace, d string) bool {
		if slices.ContainsFunc(w.Reads, func(s string) bool { return overlap(s, d) }) {
			return true
		}
		for _, list := range [][]Step{w.Setup, w.B, w.Build, w.Tests} {
			for _, step := range list {
				if slices.ContainsFunc(step.Reads, func(s string) bool { return overlap(s, d) }) {
					return true
				}
			}
		}
		return false
	}
	return overlap(a.Dir, b.Dir) || reads(a, b.Dir) || reads(b, a.Dir)
}

// A wave never jumps over an earlier writer. Setup runs in order before
// the workers resume beyond their first pause. No worker owns a Cargo lane.
func (r *stageRun) packageWidth(list []*Workspace, budget int) int {
	if budget < 2 || len(list) < 2 {
		return 1
	}
	n := 0
	for _, w := range list[:min(len(list), budget, 4)] {
		if !r.separatePackage(w) || slices.ContainsFunc(list[:n], func(v *Workspace) bool { return packageConflict(w, v) }) {
			break
		}
		n++
	}
	return max(1, n)
}

var libraryBuild = regexp.MustCompile(`^cargo build -p ([a-zA-Z0-9_][a-zA-Z0-9_-]*)( --features [a-zA-Z0-9_][a-zA-Z0-9_+./-]*(?:,[a-zA-Z0-9_][a-zA-Z0-9_+./-]*)*)? --locked --release$`)

// Only the native library recipe uses no shared checkout outputs or setup.
// Keep custom scripts, app builds & packages behind the repository lock.
func libraryName(ws *Workspace) string {
	if ws.Kind != "" && ws.Kind != "cargo" || cleanOrDot(ws.Dir) != "." || ws.OnePass || len(ws.Inputs)+len(ws.Setup)+len(ws.Package) != 0 ||
		len(ws.Build) != 1 || len(ws.Build[0].Outputs) != 0 {
		return ""
	}
	match := libraryBuild.FindStringSubmatch(ws.Build[0].Cmd)
	if match == nil || ws.ID != match[1] {
		return ""
	}
	if len(ws.B) > 2 || len(ws.Tests) > 1 {
		return ""
	}
	selection := ws.ID + match[2]
	for i, step := range ws.B {
		if len(step.Outputs) != 0 || i == 0 && step.Cmd != "cargo clippy -p "+selection+" --all-targets --no-deps --locked --release -- -D warnings" ||
			i == 1 && step.Cmd != "cargo test -p "+selection+" --locked --release --no-run --lib --bins --tests" && step.Cmd != "cargo test -p "+selection+" --locked --release --no-run --bins --tests" && step.Cmd != "cargo test -p "+selection+" --locked --release --doc" {
			return ""
		}
	}
	for _, step := range ws.Tests {
		if len(step.Outputs) != 0 || step.Cmd != "cargo test -p "+selection+" --locked --release --no-fail-fast --lib --bins --tests" && step.Cmd != "cargo test -p "+selection+" --locked --release --no-fail-fast --bins --tests" {
			return ""
		}
	}
	return ws.ID
}

// recipeOnly is the workspace without the steps its .gate.toml adds after the native recipe.
func recipeOnly(ws *Workspace) *Workspace {
	own := *ws
	own.B, own.Build, own.Tests = ws.B[:min(2, len(ws.B))], ws.Build[:min(1, len(ws.Build))], ws.Tests[:min(1, len(ws.Tests))]
	return &own
}

// jointName names a crate that may share the joint compile. A step of its own after the recipe (extra_b, extra_build, extra_tests)
// keeps only that step out, not the crate: it still runs by itself, behind the repository lock (GC-A18, rustright#129).
func jointName(ws *Workspace) string { return libraryName(recipeOnly(ws)) }

func ownRecipe(ws *Workspace, cmd string) bool {
	own := recipeOnly(ws)
	return slices.ContainsFunc(slices.Concat(own.B, own.Build), func(s Step) bool { return s.Cmd == cmd })
}

func (r *stageRun) buildLockPaths(selected []*Workspace) []string {
	var paths []string
	shared := false
	for _, ws := range selected {
		// Keep each workspace lock across recipe and parallelism changes.
		prefix := either(ws.Kind == "go", "go-", "part-")
		paths = append(paths, p("builds", r.rkey, prefix+ws.ID+".lock"))
		shared = shared || ws.Kind != "go" && (r.cfg == nil || !r.cfg.Parallel || libraryName(ws) == "")
	}
	slices.Sort(paths)
	if shared {
		paths = append([]string{p("builds", r.rkey, "stage.lock")}, paths...)
	}
	return slices.Compact(paths)
}
