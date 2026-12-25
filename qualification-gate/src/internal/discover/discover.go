// Package discover synthesizes the gate's step list from a commit's native manifests and an optional .gate.toml.
//
// One package serves both the gate (resolveConfig) and gate-standard (check, plan), so the two read the same plan from the same files and cannot disagree on it. It only
// reads text it is given: it never starts cargo, rustc, go, node, pnpm or swift (OD-03).
package discover

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

var (
	ignored     = map[string]bool{".git": true, ".cache": true, "target": true, "node_modules": true, "vendor": true, "dist": true, "testdata": true, "fixtures": true, "probes": true, "third_party": true, "dogfood": true, ".venv": true, ".venv-tools": true}
	idPattern   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	featValue   = regexp.MustCompile(`^[A-Za-z0-9_./+,-]+$`)
	pathValue   = regexp.MustCompile(`\bpath\s*=\s*"([^"]+)"`)
	included    = regexp.MustCompile(`(?:\binclude(?:_str|_bytes)?!\s*\(\s*|(?:#\[|,\s*)path ?= ?)(?:r#*)?"([^"]+)"`)
	fromCrate   = regexp.MustCompile(`\binclude(?:_str|_bytes)?!\s*\(\s*concat!\s*\(\s*env!\s*\(\s*"CARGO_MANIFEST_DIR"\s*\)\s*,\s*"/([^"]+)"`)
	childModule = regexp.MustCompile(`(?m)^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+(\w+)\s*;`)
	rerunPath   = regexp.MustCompile(`cargo::?rerun-if-changed=([^"{}\s)]+)`)
	memberList  = regexp.MustCompile(`(?s)\bmembers\s*=\s*\[(.*?)\]`)
	excludeList = regexp.MustCompile(`(?s)\bexclude\s*=\s*\[(.*?)\]`)
	quoted      = regexp.MustCompile(`"([^"]+)"`)
	rustRoot    = regexp.MustCompile(`(?m)^\s*\[\s*(package|workspace)\s*\]\s*$`)
	goVersion   = regexp.MustCompile(`(?m)^go\s+(1\.\d+\.\d+)\s*$`)
	goFolder    = regexp.MustCompile(`(?m)(?:=>|^\s*use|^)\s*(\.\.?/[^\s/][^\s]*)`)
	forbidden   = regexp.MustCompile(`(?i)^(CARGO_TARGET_DIR|CARGO_BUILD_BUILD_DIR|CARGO_BUILD_TARGET_DIR|GATE_TARGET_DIR|GATE_BUILD_DIR|RUSTC_WRAPPER|RUSTC_WORKSPACE_WRAPPER|SCCACHE_.*)$`)
)

// Naming is every word by which a Rust file names another file: one that holds none of them is not read for that.
var Naming = []string{"include!", "include_str!", "include_bytes!", "rerun-if-changed", `path = "`, `path="`, `path ="`, `path= "`, `path = r`, `path=r`, `path =r`, `path= r`}

type outStep struct {
	Cmd     string   `json:"cmd"`
	Reads   []string `json:"reads,omitempty"`
	Outputs []string `json:"outputs,omitempty"`
	Systems []string `json:"systems,omitempty"`
}

type outCheck struct {
	ID        string   `json:"id"`
	Workspace string   `json:"workspace,omitempty"` // the one workspace it is about: run only when that one is named
	Standard  bool     `json:"standard,omitempty"`
	Cmd       string   `json:"cmd,omitempty"`
	Dir       string   `json:"dir,omitempty"`
	Reads     []string `json:"reads,omitempty"`
	Systems   []string `json:"systems,omitempty"`
	TimeoutS  int      `json:"timeout_s,omitempty"`
	Lint      bool     `json:"lint,omitempty"` // Class B: it runs first in a build, and never in preflight

	ReadsCommit bool `json:"reads_commit,omitempty"`
	Named       bool `json:"named,omitempty"` // it reads GATE_WORKSPACES and checks only what those workspaces need
}

type outWS struct {
	ID         string   `json:"id"`
	Dir        string   `json:"dir"`
	Kind       string   `json:"kind,omitempty"`
	Toolchain  string   `json:"toolchain,omitempty"`
	OnePass    bool     `json:"one_pass,omitempty"`
	HostTarget bool     `json:"host_target,omitempty"`
	TimeoutS   int      `json:"timeout_s,omitempty"`
	Systems    []string `json:"systems,omitempty"`
	Reads      []string `json:"reads"`
	Setup      []any    `json:"setup,omitempty"`
	B          []any    `json:"b,omitempty"`
	Build      []any    `json:"build,omitempty"`
	Package    []any    `json:"package,omitempty"`
	Tests      []any    `json:"tests"`
}

type outCI struct {
	Workflow string `json:"workflow"`
	Ref      string `json:"ref,omitempty"`
}

type document struct {
	Checks       []outCheck `json:"checks"`
	Workspaces   []outWS    `json:"workspaces"`
	Fingerprints []string   `json:"fingerprints,omitempty"`
	Env          []string   `json:"env,omitempty"`
	CI           *outCI     `json:"ci,omitempty"`
	Setup        []any      `json:"setup,omitempty"`
	LintSetup    []any      `json:"lint_setup,omitempty"`
	Parallel     bool       `json:"parallel_tests,omitempty"`
}

type finder struct {
	files  map[string]bool
	read   func(string) string
	dirs   map[string]bool // every folder that holds a committed file
	cfg    *gateConfig
	used   map[string]bool
	all    []string               // every committed file, sorted
	names  map[string][]string    // a crate's named files (named), once
	naming func() map[string]bool // the Rust files that may name another; nil: any may
	apps   map[string][]string    // each folder whose right-release.config builds an app, and the workspaces that build it (releaseSteps)

	installs []any // what the lints need installed first (lintChecks)
	unread   error // a file that says what to build and could not be read: the repository is refused
}

// Discover reads the committed files (paths from the repository's root, with '/') and gives the step list as JSON. A commit with neither .gate.toml nor a native manifest
// is not found: there is nothing to run. gate.json is retired and is refused by the callers.
//
// naming, when it is given, answers which Rust files hold one of the words of Naming, or nil when that is not known: the others are not read.
func Discover(files map[string]bool, read func(rel string) string, naming ...func() map[string]bool) (planJSON, source string, found bool, err error) {
	hasTOML := files[".gate.toml"]
	source = "native-manifests"
	var cfg *gateConfig
	text := ""
	if hasTOML {
		source, text = ".gate.toml", read(".gate.toml")
	}
	cfg, err = parseGateConfig(text)
	if err != nil {
		return "", "", false, fmt.Errorf("%s: %v", source, err)
	}
	texts := map[string]string{} // a manifest or source is read once, however many crates reach it
	cached := func(rel string) string {
		if text, ok := texts[rel]; ok {
			return text
		}
		texts[rel] = read(rel)
		return texts[rel]
	}
	f := &finder{files: files, read: cached, cfg: cfg, dirs: map[string]bool{}, used: map[string]bool{}, all: sortedKeys(files),
		names: map[string][]string{}, naming: func() map[string]bool { return nil }}
	if len(naming) > 0 {
		f.naming = sync.OnceValue(naming[0])
	}
	for name := range files {
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			f.dirs[d] = true
		}
	}
	workspaces, checks, err := f.build()
	if err != nil {
		return "", "", false, fmt.Errorf("%s: %v", source, err)
	}
	if len(workspaces) == 0 && !hasTOML && len(cfg.checks) == 0 {
		return "", "", false, nil
	}
	for _, c := range cfg.checks { // a misspelt workspace would leave its check out of every run
		if c.Workspace != "" && !slices.ContainsFunc(workspaces, func(w outWS) bool { return w.ID == c.Workspace }) {
			return "", "", false, fmt.Errorf("%s: [[check]] %q names the workspace %q, which this repository does not have", source, c.ID, c.Workspace)
		}
	}
	doc := document{Checks: append([]outCheck{{ID: "standard", Standard: true}}, checks...), Workspaces: workspaces,
		Fingerprints: cfg.fingerprints, Env: cfg.env, Setup: cfg.setup, LintSetup: f.installs, Parallel: cfg.parallelTests}
	doc.Checks = append(doc.Checks, cfg.checks...)
	if cfg.ci != nil {
		doc.CI = cfg.ci
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return "", "", false, err
	}
	return string(out), source, true, nil
}

func (f *finder) committed(p string) bool { return f.files[p] || f.dirs[p] }

func (f *finder) ignored(dir string) bool {
	for _, seg := range strings.Split(dir, "/") {
		if ignored[seg] {
			return true
		}
	}
	return false
}

func (f *finder) excluded(dir, id string) bool {
	for _, ex := range f.cfg.exclude {
		if ex = strings.Trim(path.Clean(ex), "/"); ex == id || ex == dir || ex != "." && strings.HasPrefix(dir, ex+"/") {
			return true
		}
	}
	return false
}

func (f *finder) unique(id string) string {
	id = regexp.MustCompile(`[^a-zA-Z0-9_.-]`).ReplaceAllString(id, "-")
	if !idPattern.MatchString(id) {
		id = "w" + id
	}
	for base, n := id, 2; f.used[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	f.used[id] = true
	return id
}

func cargoID(dir string) string {
	if dir == "." {
		return "root"
	}
	if strings.HasSuffix(dir, "/src-tauri") {
		dir = strings.TrimSuffix(dir, "/src-tauri")
	}
	return strings.ReplaceAll(dir, "/", "-")
}

// tomlText reads a manifest as Cargo does: comments dropped, literal strings written as double-quoted ones, and a
// quoted "path" key as path. Quotes are tracked, so a # or an apostrophe inside a string is left alone.
func tomlText(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case strings.HasPrefix(text[i:], `"""`) || strings.HasPrefix(text[i:], `'''`):
			q := text[i : i+3]
			end := strings.Index(text[i+3:], q)
			if end < 0 {
				end = len(text) - i - 3
			}
			out.WriteString(text[i : i+3+end])
			i += 3 + end
			if i < len(text) {
				out.WriteString(q)
				i += 3
			}
		case c == '"':
			j := i + 1
			for j < len(text) && text[j] != '"' && text[j] != '\n' {
				if text[j] == '\\' && j+1 < len(text) {
					j++
				}
				j++
			}
			end := min(j+1, len(text))
			if text[i:end] == `"path"` && strings.HasPrefix(strings.TrimLeft(text[end:], " \t"), "=") {
				out.WriteString("path")
			} else {
				out.WriteString(text[i:end])
			}
			i = end
		case c == '\'':
			j := i + 1
			for j < len(text) && text[j] != '\'' && text[j] != '\n' {
				j++
			}
			out.WriteString(`"` + strings.ReplaceAll(text[i+1:j], `"`, `\"`) + `"`)
			i = min(j+1, len(text))
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

// owner is the crate a file belongs to: the nearest folder above it with a manifest.
func (f *finder) owner(file string) string {
	for d := path.Dir(file); ; d = path.Dir(d) {
		if f.files[path.Join(d, "Cargo.toml")] {
			return d
		}
		if d == "." {
			return "-"
		}
	}
}

// relative is the path from folder from to target, both from the repository's root.
func relative(from, to string) string {
	a, b := strings.Split(from, "/"), strings.Split(to, "/")
	if from == "." {
		a = nil
	}
	if to == "." {
		b = nil
	}
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	parts := append([]string{}, b[n:]...)
	for i := n; i < len(a); i++ {
		parts = append([]string{".."}, parts...)
	}
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

// collapse sorts reads, drops a duplicate and a path under another read, and refuses the whole repository.
func collapse(reads []string) []string {
	sort.Strings(reads)
	var out []string
	for _, r := range slices.Compact(reads) {
		if r == "" || r == "." || slices.ContainsFunc(out, func(o string) bool { return strings.HasPrefix(r, o+"/") }) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (f *finder) build() ([]outWS, []outCheck, error) {
	var roots []string
	for name := range f.files {
		dir := path.Dir(name)
		if path.Base(name) == "Cargo.lock" && f.files[path.Join(dir, "Cargo.toml")] && !f.ignored(dir) &&
			rustRoot.MatchString(tomlText(f.read(path.Join(dir, "Cargo.toml")))) {
			roots = append(roots, dir)
		}
	}
	sort.Strings(roots)
	type auto struct {
		ws    outWS
		crate string // a discovered crate's folder; ws.Dir is its Cargo workspace's
	}
	autos := map[string]*auto{}
	var order []string
	byDir := map[string]string{}
	crates := map[string][]string{} // a Cargo workspace with no package of its own: the ids of its crates
	for _, dir := range roots {
		if id := cargoID(dir); f.excluded(dir, id) {
			continue
		}
		for _, crate := range f.packages(dir) {
			id := either(crate[0] == dir, cargoID(dir), crate[1])
			if crate[0] != dir && f.excluded(crate[0], id) {
				continue
			}
			id = f.unique(id)
			if crate[0] == dir {
				byDir[dir] = id
			} else if byDir[dir] == "" {
				crates[cargoID(dir)] = append(crates[cargoID(dir)], id)
			}
			autos[id] = &auto{ws: outWS{ID: id, Dir: dir}, crate: crate[0]}
			order = append(order, id)
		}
	}
	if f.cfg.includeGo {
		var mods []string
		for name := range f.files {
			if path.Base(name) == "go.mod" {
				mods = append(mods, path.Dir(name))
			}
		}
		sort.Strings(mods)
		for _, dir := range mods {
			if f.ignored(dir) || !f.hasGoTests(dir) {
				continue
			}
			base := cargoID(dir)
			if f.excluded(dir, base) {
				continue
			}
			id := f.unique(base)
			ws := outWS{ID: id, Dir: dir, Kind: "go"}
			if m := goVersion.FindStringSubmatch(f.read(path.Join(dir, "go.mod"))); m != nil {
				ws.Toolchain = "go" + m[1]
			}
			if over := f.cfg.ws[id]; over != nil && over.toolchain != "" {
				ws.Toolchain = over.toolchain
			}
			if ws.Toolchain == "" {
				continue // go.mod names no exact patch version, and .gate.toml pins none
			}
			autos[id] = &auto{ws: ws}
			order = append(order, id)
		}
	}
	for _, id := range sortedKeys(f.cfg.ws) {
		over := f.cfg.ws[id]
		if _, known := autos[id]; known {
			if over.dir != "" && over.dir != autos[id].ws.Dir {
				return nil, nil, fmt.Errorf("workspace %q: dir %q is not where it was found (%s)", id, over.dir, autos[id].ws.Dir)
			}
			continue
		}
		if over.dir == "" {
			if f.excluded("", id) {
				continue
			}
			if ids := crates[id]; len(ids) > 0 {
				return nil, nil, fmt.Errorf("workspace %q is a Cargo workspace with no package of its own: each crate is its own workspace, so name the crate (%s)", id, strings.Join(ids, ", "))
			}
			return nil, nil, fmt.Errorf("workspace %q matches no discovered workspace: name its 'dir' to define one", id)
		}
		if other, taken := byDir[over.dir]; taken && len(over.set) == 0 && over.kind != "node" {
			return nil, nil, fmt.Errorf("workspace %q: dir %q is already workspace %q: configure that one", id, over.dir, other)
		}
		if f.used[id] || !idPattern.MatchString(id) {
			return nil, nil, fmt.Errorf("workspace %q: the id is taken or not a valid id", id)
		}
		f.used[id] = true
		autos[id] = &auto{ws: outWS{ID: id, Dir: path.Clean(over.dir), Kind: either(over.kind != "", over.kind, "cargo")}}
		order = append(order, id)
	}
	sort.Strings(order)
	var workspaces []outWS
	var checks []outCheck
	lockOf, systemsOf := map[string][]string{}, map[string][]string{}
	for _, id := range order {
		a := autos[id]
		over := f.cfg.ws[id]
		if over == nil {
			over = &wsConf{}
		}
		if over.kind != "" && over.kind != a.ws.Kind && !(over.kind == "cargo" && a.ws.Kind == "") {
			return nil, nil, fmt.Errorf("workspace %q is %s, not %s", id, either(a.ws.Kind != "", a.ws.Kind, "cargo"), over.kind)
		}
		var err error
		for _, r := range over.extraReads {
			if !f.committed(path.Clean(r)) {
				return nil, nil, fmt.Errorf("workspace %q: extra_reads names %q, which the commit does not have", id, r)
			}
		}
		switch a.ws.Kind {
		case "go":
			err = f.goWorkspace(&a.ws, over)
		case "node":
			err = f.nodeWorkspace(&a.ws, over)
		default:
			a.ws.Kind = ""
			var fmtReads, lockReads []string
			var pkg string
			fmtReads, lockReads, pkg, err = f.cargoWorkspace(&a.ws, over, either(a.crate != "", a.crate, a.ws.Dir))
			if err == nil && a.crate != "" && pkg != "" {
				// One fmt check per crate: `cargo fmt --all` over a large workspace passes every file on one command line,
				// past Windows' limit (os error 206), and one crate's change reran the format check of all of them.
				checks = append(checks, outCheck{ID: "fmt-" + id, Workspace: a.ws.ID, Cmd: "cargo fmt -p " + pkg + " -- --check", Dir: dirOf(a.ws.Dir), Reads: fmtReads, Systems: over.systems})
			}
			if a.crate != "" { // one lock check for each Cargo workspace, reading all of its crates
				lockOf[a.ws.Dir] = append(lockOf[a.ws.Dir], lockReads...)
				if a.crate == a.ws.Dir || systemsOf[a.ws.Dir] == nil {
					systemsOf[a.ws.Dir] = over.systems
				}
			}
		}
		if err != nil {
			return nil, nil, fmt.Errorf("workspace %q: %v", id, err)
		}
		a.ws.Systems, a.ws.TimeoutS = over.systems, over.timeoutS
		workspaces = append(workspaces, a.ws)
	}
	for _, dir := range sortedKeys(lockOf) {
		checks = append(checks, outCheck{ID: f.unique("lock-" + cargoID(dir)), Cmd: "cargo metadata --locked --offline --format-version 1", Dir: dirOf(dir), Reads: collapse(lockOf[dir]), Systems: systemsOf[dir]})
	}
	checks = append(checks, f.releaseChecks()...)
	lints, installs := f.lintChecks()
	checks, f.installs = append(checks, lints...), installs
	if workspaces == nil {
		workspaces = []outWS{}
	}
	return workspaces, checks, f.unread
}

func dirOf(dir string) string {
	if dir == "." {
		return ""
	}
	return dir
}

func either[T any](ok bool, a, b T) T {
	if ok {
		return a
	}
	return b
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// stage is the steps of a stage: what the config says outright, or else the discovered ones, and then the extras.
func stage(over *wsConf, name string, found []any) []any {
	steps := found
	if set, ok := over.set[name]; ok {
		steps = set
	}
	steps = append(slices.Clone(steps), over.extra[name]...)
	if steps == nil {
		steps = []any{}
	}
	return steps
}

func (f *finder) hasGoTests(dir string) bool {
	for name := range f.files {
		if strings.HasSuffix(name, "_test.go") && (dir == "." || strings.HasPrefix(name, dir+"/")) && !f.ignored(path.Dir(name)) && f.goOwner(name) == dir {
			return true
		}
	}
	return false
}

func (f *finder) goOwner(file string) string {
	for d := path.Dir(file); ; d = path.Dir(d) {
		if f.files[path.Join(d, "go.mod")] || d == "." {
			return d
		}
	}
}

// topLevel is the committed entries directly inside dir that a Go or frontend build may read.
func (f *finder) topLevel(dir string, skip func(name string) bool) []string {
	seen := map[string]bool{}
	for name := range f.files {
		rest := name
		if dir != "." {
			var ok bool
			if rest, ok = strings.CutPrefix(name, dir+"/"); !ok {
				continue
			}
		}
		first, _, _ := strings.Cut(rest, "/")
		if !skip(first) {
			seen[path.Join(dir, first)] = true
		}
	}
	return sortedKeys(seen)
}

func (f *finder) goWorkspace(ws *outWS, over *wsConf) error {
	if over.toolchain != "" {
		ws.Toolchain = over.toolchain
	}
	if !regexp.MustCompile(`^go1\.\d+\.\d+$`).MatchString(ws.Toolchain) {
		return fmt.Errorf("a Go workspace pins its toolchain exactly: 'toolchain = \"go1.X.Y\"'")
	}
	var reads []string
	if ws.Dir != "." {
		reads = []string{ws.Dir}
	} else {
		reads = f.topLevel(".", func(n string) bool {
			return strings.HasPrefix(n, ".") || n == "docs" || n == "target" || n == "node_modules" || strings.HasSuffix(n, ".md")
		})
	}
	for _, name := range []string{path.Join(ws.Dir, "go.mod"), "go.work"} { // the folders beside it that are compiled into it
		for _, m := range goFolder.FindAllStringSubmatch(f.read(name), -1) {
			if at := f.inside(path.Join(path.Dir(name), m[1])); at != nil {
				reads = append(append(reads, at...), name)
			}
		}
	}
	reads = collapse(append(reads, over.extraReads...))
	if len(reads) == 0 {
		return fmt.Errorf("it names nothing to read")
	}
	ws.Reads = reads
	ws.Setup, ws.B, ws.Package = stage(over, "setup", nil), stage(over, "b", nil), stage(over, "package", nil)
	ws.Build = stage(over, "build", nil)
	ws.Tests = stage(over, "tests", []any{"go vet ./...", "go test -count=1 -timeout=55m ./..."})
	return nil
}

func (f *finder) nodeWorkspace(ws *outWS, over *wsConf) error {
	reads := over.extraReads
	if ws.Dir != "." {
		reads = append(reads, ws.Dir)
	}
	if ws.Reads = collapse(reads); len(ws.Reads) == 0 {
		return fmt.Errorf("a Node workspace at the repository's root names its 'extra_reads'")
	}
	ws.Setup, ws.B, ws.Build = stage(over, "setup", nil), stage(over, "b", nil), stage(over, "build", nil)
	ws.Package, ws.Tests = stage(over, "package", nil), stage(over, "tests", nil)
	return nil
}
