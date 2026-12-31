package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// Stage 2 retains Cargo artifacts and runs doctests; Stage 3 only runs retained programs.
const messageFormat = "--message-format=json-diagnostic-rendered-ansi"

type testExe struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Test    *bool  `json:"test"`
	Exe     string `json:"exe"`
	Dir     string `json:"dir"`
	Pkg     string `json:"pkg"`
	Version string `json:"version"`
}

type testSet struct {
	Exes   []testExe         `json:"exes"`
	Lib    bool              `json:"lib"` // a library whose doctests there are
	LibDir string            `json:"libdir"`
	Hashes map[string]string `json:"hashes,omitempty"`
	Launch nativeLaunch      `json:"launch"`
}

type cargoTest struct {
	lead, vars                            []string // as written, and as name, value, name, value
	sel, kinds, name                      []string
	filters, tail                         []string
	noRun, doc, fail, offline             bool // fail: --no-fail-fast
	format, target                        string
	head, separator, formatAt, formatLast int // byte offset after environment assignments, and argv index of a real --
}

var (
	selFlags        = map[string]string{"--workspace": "--workspace", "--all": "--all", "--release": "--release", "-r": "--release", "--all-features": "--all-features", "--no-default-features": "--no-default-features"}
	selValues       = map[string]string{"-p": "--package", "--package": "--package", "--exclude": "--exclude", "--manifest-path": "--manifest-path", "--profile": "--profile", "--features": "--features", "-F": "--features", "--target": "--target", "--config": "--config"}
	kindFlags       = map[string]string{"--lib": "lib", "--bins": "bin", "--tests": "test", "--examples": "example", "--benches": "bench", "--all-targets": "all"}
	kindValues      = map[string]string{"--bin": "bin", "--test": "test", "--example": "example", "--bench": "bench"}
	leadWord        = regexp.MustCompile("^\\s*([A-Za-z_][A-Za-z0-9_]*)=('[^'\n]*'|[A-Za-z0-9_./:=,@+-]*)\\s+")
	setWord         = regexp.MustCompile(`^\s*set ([A-Za-z_][A-Za-z0-9_]*)=([^\n&|<>^%!]*)&&\s*`) // the same as Windows' shell has it
	cargoWord       = regexp.MustCompile(`"[^"]*"|[^"\s\p{Z}\x0b\x{85}]+`)
	libraryVariable = either(runtime.GOOS == "darwin", "DYLD_FALLBACK_LIBRARY_PATH", either(runtime.GOOS == "windows", "PATH", "LD_LIBRARY_PATH"))
	ignored         = map[string]bool{"--locked": true, "--timings": true, "-q": true, "--quiet": true}
)

func parseCargoTest(cmd string) (cargoTest, bool) {
	var c cargoTest
	lead := either(runtime.GOOS == "windows", setWord, leadWord)
	for m := lead.FindStringSubmatch(cmd); m != nil; m = lead.FindStringSubmatch(cmd) {
		c.head, c.lead, c.vars, cmd = c.head+len(m[0]), append(c.lead, strings.TrimSpace(m[0])), append(c.vars, m[1], either(runtime.GOOS == "windows", m[2], strings.Trim(m[2], "'"))), cmd[len(m[0]):]
	}
	w := words(cmd)
	if len(w) < 2 || w[0] != "cargo" || w[1] != "test" {
		return c, false
	}
	for _, word := range w {
		if strings.Trim(word, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:=,@+-") != "" {
			return c, false
		}
	}
	args := w[2:]
	for i := 0; i < len(args); i++ {
		a, value, start := args[i], "", i
		if a == "--jobs" || a == "-j" || strings.HasPrefix(a, "--jobs=") || strings.HasPrefix(a, "-j") {
			n := strings.TrimPrefix(strings.TrimPrefix(a, "--jobs="), "-j")
			if a == "--jobs" || a == "-j" {
				if i++; i >= len(args) {
					return c, false
				}
				n = args[i]
			}
			if jobs, err := strconv.Atoi(n); n != "default" && (err != nil || jobs == 0) {
				return c, false
			}
			continue
		}
		flag, joined, has := strings.Cut(a, "=")
		if has && strings.HasPrefix(a, "--") && (selValues[flag] != "" || kindValues[flag] != "" || flag == "--message-format") {
			a, value = flag, joined
		}
		if !has && (selValues[a] != "" || kindValues[a] != "" || a == "--message-format") {
			if i++; i >= len(args) {
				return c, false
			}
			value = args[i]
		}
		switch {
		case a == "--":
			c.separator, c.tail = i+2, args[i+1:]
			return c, true
		case a == "--no-run":
			c.noRun = true
		case a == "--doc":
			c.doc = true
		case a == "--no-fail-fast":
			c.fail = true
		case a == "--offline" || a == "--frozen":
			c.offline = true
		case ignored[a]:
		case a == "--message-format":
			c.formatAt, c.formatLast = start+2, i+2
			c.format = either(c.format == "" && value == "human", "human", "\x00")
		case selFlags[a] != "":
			c.sel = append(c.sel, selFlags[a])
		case a == "--target" && c.target != "" && c.target != value:
			return c, false
		case selValues[a] != "":
			c.target = either(a == "--target", value, c.target)
			c.sel = append(c.sel, selValues[a], value)
		case kindFlags[a] != "" || kindValues[a] != "":
			c.kinds = append(c.kinds, cmp.Or(kindFlags[a], kindValues[a]))
			c.name = append(c.name, value)
		case strings.HasPrefix(a, "-"):
			return c, false
		default:
			c.filters = append(c.filters, a)
		}
	}
	return c, true
}

func (c cargoTest) selection() string { return strings.Join(c.sel, " ") }
func (c cargoTest) docKey() string {
	return "\x00doc\x00" + either(c.offline, "offline\x00", "") + strings.Join(c.lead, "\x00") + "\x00" + c.selection()
}

func (c cargoTest) scope() []string {
	scope := make([]string, len(c.kinds))
	for i, kind := range c.kinds {
		scope[i] = kind + "/" + c.name[i]
	}
	slices.Sort(scope)
	return scope
}

func (c cargoTest) prefix() string {
	// Match recognized build settings; other assignments are runtime overlays.
	var inputs []string
	for i := 0; i < len(c.vars); i += 2 {
		name := c.vars[i]
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		if strings.HasPrefix(name, "CARGO_") || strings.HasPrefix(name, "RUST") || slices.Contains(strings.Fields("CARGO PATH CC CXX AR CFLAGS CXXFLAGS CPPFLAGS LDFLAGS MACOSX_DEPLOYMENT_TARGET"), name) {
			inputs = append(inputs, name+"="+c.vars[i+1])
		}
	}
	return c.selection() + either(len(inputs) != 0, " "+digestOf(inputs), "") + "\x00"
}

func (c cargoTest) key() string { return c.prefix() + strings.Join(c.scope(), " ") }

// Defaults cannot prove complete explicit selection; an implicit benchmark needs matching producer scope because Cargo does not export bench membership.
func coversTestScope(built, want []string) bool {
	built = either(len(built) == 0, []string{"test/"}, built)
	return !slices.Contains(want, "bench/") && (slices.Contains(built, "all/") || len(want) != 0 && !slices.ContainsFunc(want, func(target string) bool {
		kind, _, _ := strings.Cut(target, "/")
		return !slices.Contains(built, target) && !slices.Contains(built, kind+"/")
	}))
}

func (e testExe) cargoKind() string { return either(e.Kind == "proc-macro", "lib", e.Kind) }
func (c cargoTest) wanted(e testExe) bool {
	if len(c.kinds) == 0 {
		return e.Test != nil && *e.Test
	}
	for i, kind := range c.kinds {
		if kind == "all" || kind == "test" && c.name[i] == "" && e.Test != nil && *e.Test || kind == e.cargoKind() && (c.name[i] == "" && kind != "test" || c.name[i] == e.Name) {
			return true
		}
	}
	return false
}

func (c cargoTest) missingNamedTarget(exes []testExe) int {
	for i, name := range c.name {
		if name != "" && !slices.ContainsFunc(exes, func(e testExe) bool { return e.Kind == c.kinds[i] && e.Name == name }) {
			return i
		}
	}
	return -1
}

func (s *testSet) hasDocs() bool { return s != nil && s.Lib }
func hasTestMetadata(set testSet) bool {
	return !slices.ContainsFunc(set.Exes, func(e testExe) bool { return e.Test == nil })
}

func testExesFile(target string) string { return filepath.Join(target, ".gate-test-exes.json") }

func noRunCommand(cmd string) (string, cargoTest, bool) {
	c, ok := parseCargoTest(cmd)
	if !ok || !c.noRun || c.doc || c.format == "\x00" {
		return cmd, c, false
	}
	if c.format == "human" {
		spans := cargoWord.FindAllStringIndex(cmd[c.head:], c.formatLast+1)
		return cmd[:c.head+spans[c.formatAt][0]] + messageFormat + cmd[c.head+spans[c.formatLast][1]:], c, true
	}
	if c.separator != 0 {
		at := c.head + cargoWord.FindAllStringIndex(cmd[c.head:], c.separator+1)[c.separator][0]
		return cmd[:at] + messageFormat + " " + cmd[at:], c, true
	}
	return cmd + " " + messageFormat, c, true
}

type cargoMessage struct {
	Filenames    []string    `json:"filenames"`
	Env          [][2]string `json:"env"`
	Paths        []string    `json:"linked_paths"`
	Reason       string      `json:"reason"`
	Success      bool        `json:"success"`
	PackageID    string      `json:"package_id"`
	ManifestPath string      `json:"manifest_path"`
	Executable   string      `json:"executable"`
	Target       struct {
		Name    string   `json:"name"`
		Kind    []string `json:"kind"`
		Doctest bool     `json:"doctest"`
		Test    *bool    `json:"test"`
	} `json:"target"`
	Profile struct {
		Test bool `json:"test"`
	} `json:"profile"`
	Message struct {
		Level    string `json:"level"`
		Rendered string `json:"rendered"`
	} `json:"message"`
}

func packageOf(id, manifest string) (name, version string) {
	if before, after, ok := strings.Cut(id, "#"); ok { // path+file:///dir/name#name@1.2.3 or …/name#1.2.3
		if n, v, at := strings.Cut(after, "@"); at {
			return n, v
		}
		return filepath.Base(strings.TrimSuffix(before, "/")), after
	}
	if f := strings.Fields(id); len(f) >= 2 { // name 1.2.3 (path+file:///dir)
		return f[0], f[1]
	}
	return filepath.Base(filepath.Dir(manifest)), ""
}

func readNoRunLog(logPath, cwd string, launch ...*nativeLaunch) (exes []testExe, lib bool, err error) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, false, err
	}
	var out strings.Builder
	terminal := 0
	env, artifacts := map[string]map[string]string{}, map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for sc.Scan() {
		line := sc.Bytes()
		var m cargoMessage
		if len(line) == 0 || line[0] != '{' {
			out.WriteString(string(line) + "\n")
			continue
		}
		// A malformed record could hide a selected artifact before build-finished.
		if err := json.Unmarshal(line, &m); err != nil {
			_ = f.Close()
			return nil, false, fmt.Errorf("malformed Cargo message in build-finished transcript")
		}
		if m.Reason == "" {
			out.WriteString(string(line) + "\n")
			continue
		}
		switch {
		case m.Reason == "build-finished" || terminal != 0 && m.Reason == "compiler-artifact" && m.Profile.Test && m.Executable != "":
			terminal = either(terminal == 0 && m.Success, 1, 2)
		case m.Reason == "build-script-executed" && len(launch) > 0:
			values := map[string]string{}
			for _, pair := range m.Env {
				values[pair[0]] = pair[1]
			}
			env[m.PackageID] = values
			for _, path := range m.Paths {
				if _, dir, ok := strings.Cut(path, "="); ok {
					path = dir
				}
				if path != "" {
					launch[0].Paths = append(launch[0].Paths, path)
				}
			}
		case m.Reason == "compiler-message":
			fmt.Fprintln(&out, strings.TrimSuffix(m.Message.Rendered, "\n"))
		case m.Reason == "compiler-artifact" && m.Profile.Test && m.Executable != "":
			artifacts[m.Executable] = m.PackageID
			dir := filepath.Dir(m.ManifestPath)
			if rel, e := filepath.Rel(cwd, dir); e == nil && !strings.HasPrefix(rel, "..") {
				dir = rel
			}
			name, version := packageOf(m.PackageID, m.ManifestPath)
			kind := "test"
			if len(m.Target.Kind) > 0 {
				kind = either(strings.Contains(strings.Join(m.Target.Kind, " "), "lib"), "lib", m.Target.Kind[0])
			}
			lib = lib || m.Target.Doctest
			exes = append(exes, testExe{Name: m.Target.Name, Kind: kind, Test: m.Target.Test, Exe: m.Executable, Dir: filepath.ToSlash(dir), Pkg: name, Version: version})
		}
	}
	_ = f.Close()
	if err := sc.Err(); err != nil || terminal != 1 {
		return nil, false, either(err != nil, err, fmt.Errorf("expected one successful Cargo build-finished message"))
	}
	if len(launch) > 0 {
		launch[0].Env = map[string]map[string]string{}
		for exe, pkg := range artifacts {
			launch[0].Env[exe] = env[pkg]
		}
	}
	return exes, lib, os.WriteFile(logPath, []byte(out.String()), 0o644)
}

// doctestSelection reads library artifacts as well as unit-test artifacts:
// a library can enable doctests while disabling its unit-test harness.
func doctestSelection(logPath, cwd string, c cargoTest) (bool, []string) {
	f, err := os.Open(logPath)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	workspace := slices.Contains(c.sel, "--workspace") || slices.Contains(c.sel, "--all")
	var packages []string
	for i := 0; i+1 < len(c.sel); i++ {
		if c.sel[i] == "--package" {
			packages = append(packages, c.sel[i+1])
		}
	}
	enabled, disabled := false, map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var m cargoMessage
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &m) != nil || m.Reason != "compiler-artifact" {
			continue
		}
		if !slices.Contains(m.Target.Kind, "lib") && !slices.Contains(m.Target.Kind, "proc-macro") {
			continue
		}
		name, _ := packageOf(m.PackageID, m.ManifestPath)
		dir := filepath.Dir(m.ManifestPath)
		rel, err := filepath.Rel(cwd, dir)
		selected := slices.Contains(packages, name)
		if workspace {
			selected = m.Profile.Test || err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		} else if len(packages) == 0 {
			selected = m.Profile.Test || m.ManifestPath == "" || err == nil && rel == "."
		}
		if !selected {
			continue
		}
		enabled = enabled || m.Target.Doctest
		if !m.Target.Doctest && workspace && name != "" {
			disabled[name] = true
		}
	}
	excluded := make([]string, 0, len(disabled))
	for name := range disabled {
		excluded = append(excluded, name)
	}
	slices.Sort(excluded)
	return enabled, excluded
}

func keepTestExes(c cargoTest, target, cwd, logPath string, env Env, left func() float64) string {
	return keepBatchTestExes(c, target, cwd, logPath, env, left, false)
}

type batchProbeResult struct {
	libdir string
	runner []string
}

// A batch owns this cache for one run. It never persists probe results across
// runs or changes the evidence recorded for each package.
type batchProbes struct {
	mu      sync.Mutex
	results map[string]batchProbeResult
}

func (p *batchProbes) get(key string) (batchProbeResult, bool) {
	if p == nil || key == "" {
		return batchProbeResult{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.results[key]
	r.runner = slices.Clone(r.runner)
	return r, ok
}

func (p *batchProbes) put(key string, r batchProbeResult) {
	if p == nil || key == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.results == nil {
		p.results = make(map[string]batchProbeResult)
	}
	r.runner = slices.Clone(r.runner)
	p.results[key] = r
}

// Only the explicit package selector may differ between calls. Fingerprint
// the effective environment, remaining flags and parsed Cargo configuration
// so compiler wrappers, target runners & config overrides cannot cross-hit.
func batchProbeKey(c cargoTest, cwd string, env Env, triple, probe string) (string, error) {
	if !slices.Contains(c.sel, "--package") || !c.singlePackageNamed(cwd) {
		return "", nil
	}
	layers, err := cargoConfigLayers(cwd, env, c.sel)
	if err != nil {
		return "", err
	}
	var config []struct {
		Base string
		Doc  any
	}
	for _, layer := range layers {
		config = append(config, struct {
			Base string
			Doc  any
		}{layer.base, layer.doc})
	}
	var flags []string
	for i := 0; i < len(c.sel); i++ {
		if c.sel[i] == "--package" {
			i++
			continue
		}
		flags = append(flags, c.sel[i])
	}
	// Gate's per-package output routing does not affect rustc's sysroot or
	// Cargo's runner selection. Keep it for explicitly configured compilers,
	// which may be wrappers that inspect those variables.
	keyEnv := env.with()
	if env["RUSTC"] == "" && env["RUSTC_WRAPPER"] == "" && env["RUSTC_WORKSPACE_WRAPPER"] == "" {
		delete(keyEnv, "GATE_WORKSPACE")
		delete(keyEnv, "GATE_TARGET_DIR")
		delete(keyEnv, "CARGO_TARGET_DIR")
	}
	data, err := json.Marshal([]any{cwd, keyEnv, triple, probe, flags, config})
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// docsPassed is valid only after the caller has proved that the matching
// package and feature selection passed in its cohort's doctest command.
func keepBatchTestExes(c cargoTest, target, cwd, logPath string, env Env, left func() float64, docsPassed bool, probes ...*batchProbes) string {
	var launch nativeLaunch
	enabled, excludedDocs := doctestSelection(logPath, cwd, c)
	exes, lib, err := readNoRunLog(logPath, cwd, &launch)
	lib = lib || enabled
	if err != nil {
		return "the gate could not read Cargo's messages: " + err.Error()
	}
	var selectedDocs []string
	if len(c.kinds) == 0 {
		names, known, err := selectedWorkspaceDocs(c, cwd, env, left)
		if err != nil {
			return err.Error()
		}
		if known {
			lib, selectedDocs = len(names) > 0, names
		}
	}
	set := testSet{Exes: exes, Lib: lib, Hashes: make(map[string]string, len(exes))}
	for _, e := range exes {
		set.Hashes[e.Exe] = fileDigest(e.Exe)
	}
	probeEnv := env.overlay(true, c.vars...)
	triple := cmp.Or(c.target, probeEnv["CARGO_BUILD_TARGET"])
	probe := "rustc --print target-libdir"
	compiler := probeEnv["RUSTC"]
	if compiler != "" {
		probe = either(runtime.GOOS == "windows", `"%RUSTC%" --print target-libdir`, `"$RUSTC" --print target-libdir`)
	}
	if triple != "" && triple != "host-tuple" {
		if strings.Trim(triple, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./-") != "" {
			return "cannot prove Rust runtime libraries for this target: " + triple
		}
		probe += " --target " + triple
	}
	var memo *batchProbes
	var key string
	if len(probes) > 0 && probes[0] != nil {
		memo = probes[0]
		key, _ = batchProbeKey(c, cwd, probeEnv, triple, probe)
	}
	if saved, ok := memo.get(key); ok {
		set.LibDir, launch.Runner = saved.libdir, saved.runner
	} else {
		rc := shellCommand(probe)
		rc.Env, rc.Dir = probeEnv.list(), cwd // use the same effective PATH and rustup environment as the build
		remaining := time.Duration(left() * float64(time.Second))
		if remaining <= 0 {
			return "Rust runtime library lookup had no time left"
		}
		if code, out, ok := capture(rc, min(remaining, 30*time.Second)); ok && code == 0 {
			set.LibDir = strings.TrimSpace(out)
		} else if compiler != "" {
			return "could not probe selected RUSTC for Rust runtime libraries"
		}
		if left() <= 0 {
			return "Rust runtime library lookup ran over the step's time"
		}
		launch.Runner, err = cargoNativeRunner(cwd, probeEnv, triple, set.LibDir, probe, left, c.sel...)
		if err != nil {
			return "could not determine Cargo's native runner: " + err.Error()
		}
		if set.LibDir != "" {
			memo.put(key, batchProbeResult{set.LibDir, launch.Runner})
		}
	}
	set.Launch = launch
	all, docKey := readState[map[string]*testSet](testExesFile(target)), c.docKey()
	if all == nil {
		all = map[string]*testSet{}
	}
	all[c.key()] = &set
	maps.DeleteFunc(all, func(k string, s *testSet) bool { return s == nil || k == docKey })
	if err := writeJSON(testExesFile(target), all); err != nil {
		return "could not keep the test executables: " + err.Error()
	}
	if !lib {
		return ""
	}
	flags := slices.Clone(c.sel)
	if len(selectedDocs) > 0 && selectedDocs[0] != "" {
		excludedDocs = nil
		flags = flags[:0]
		for i := 0; i < len(c.sel); i++ {
			switch c.sel[i] {
			case "--workspace", "--all":
			case "--package", "--exclude":
				i++
			default:
				flags = append(flags, c.sel[i])
			}
		}
	}
	for i, flag := range flags {
		if flag == "--package" {
			flags[i] = "-p"
		}
	}
	doc := strings.Join(append(append(append([]string{}, c.lead...), "cargo", "test", "--doc", "--locked"), flags...), " ") + either(c.offline, " --offline", "")
	for _, name := range selectedDocs {
		if name != "" {
			doc += " -p " + name
		}
	}
	for _, name := range excludedDocs {
		if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
			return "invalid package for doctest selection"
		}
		doc += " --exclude " + name
	}
	if !docsPassed {
		if code, _, timedOut := runLogged(doc, false, cwd, env, logPath, left()); code != 0 || timedOut {
			return either(timedOut, "the doctests ran over the step's time", logTail(logPath)+"\nthe doctests failed (exit "+fmt.Sprint(code)+")")
		}
	}
	all[docKey] = &testSet{Lib: true}
	if err := writeJSON(testExesFile(target), all); err != nil {
		return "could not keep the passing doctest result: " + err.Error()
	}
	return ""
}

func runTestExes(cmd, cwd, target string, env Env, logPath string, timeoutS float64, retained ...map[string]bool) (code int, seconds float64, timedOut, handled bool) {
	c, ok := parseCargoTest(cmd)
	if !ok {
		raw := cmd
		lead := either(runtime.GOOS == "windows", setWord, leadWord)
		for m := lead.FindStringSubmatch(raw); m != nil; m = lead.FindStringSubmatch(raw) {
			raw = raw[len(m[0]):]
		}
		if strings.HasPrefix(strings.TrimSpace(raw), "cargo test") {
			appendLine(logPath, "gate: unsupported Cargo test arguments; an exact retained proof is required")
			return 101, 0, false, true
		}
		return 0, 0, false, false
	}
	if endOnStop && stopping.Load() {
		return stepCancelExit, 0, false, true
	}
	all := readState[map[string]*testSet](testExesFile(target))
	// The broker supplies only this plan's admitted Stage 2 producers.
	maps.DeleteFunc(all, func(k string, s *testSet) bool { return s == nil || len(retained) != 0 && !retained[0][k] })
	if unsupported, extraBare := c.format != "" && c.format != "human", len(c.filters) > 1; c.doc || c.noRun || unsupported || extraBare {
		proved := all[c.docKey()].hasDocs() && !c.noRun && !unsupported && len(c.kinds)+len(c.filters)+len(c.tail) == 0
		why := either(extraBare, "Cargo accepts at most one bare TESTNAME; put additional test arguments after --", either(proved, "the matching doctests passed in Stage 2", "no passing Stage 2 doctest evidence for this command"))
		appendLine(logPath, "$ "+cmd+"\ngate: "+either(c.noRun, "Stage 3 must run tests, not use --no-run", either(unsupported, "Stage 3 runs test executables directly and cannot emit this Cargo message format", why)))
		return either(proved, 0, 101), 0, false, true
	}
	set, exact := all[c.key()]
	if !exact {
		best, broad, lib, prefix := "", len(c.kinds) == 0 || slices.Contains(c.scope(), "test/"), slices.Contains(c.kinds, "lib"), c.prefix()
		if slices.ContainsFunc(c.name, func(n string) bool { return n != "" }) && !c.singlePackageNamed(cwd) {
			appendLine(logPath, "$ "+cmd+"\ngate: named tests across packages require an exact Stage 2 --no-run selection")
			return 101, 0, false, true
		}
		for k, candidate := range all {
			scope, same := strings.CutPrefix(k, prefix)

			if same && (best == "" || k < best) && coversTestScope(strings.Fields(scope), c.scope()) && (!broad || hasTestMetadata(*candidate)) && (!lib || slices.ContainsFunc(candidate.Exes, func(e testExe) bool { return e.cargoKind() == "lib" })) {
				best, set = k, candidate
			}
		}
		if best == "" {
			appendLine(logPath, "$ "+cmd+"\ngate: "+either(slices.Contains(c.scope(), "bench/"), "implicit --benches requires an exact Stage 2 --benches --no-run proof; keep the same package, profile, features and target", "a test step compiles no Rust: compilation is refused because the build did not keep a compatible test target scope"))
			return 101, 0, false, true
		}
	}
	if i := c.missingNamedTarget(set.Exes); i >= 0 { // Cargo itself refuses a program it does not know
		appendLine(logPath, fmt.Sprintf("$ %s\ngate: no test program %s (%s) was built, so nothing would be tested", cmd, c.name[i], c.kinds[i]))
		return 101, 0, false, true
	}
	runtimeEnv, err := cargoRuntimeEnv(cwd, env.overlay(true, c.vars...), c.sel)
	if err != nil {
		appendLine(logPath, "gate: could not apply Cargo runtime environment")
		return 101, 0, false, true
	}
	started := time.Now()
	run := slices.DeleteFunc(set.Exes, func(e testExe) bool { return !exact && !c.wanted(e) })
	var failed [][2]string // each program that failed, with how it ended and what it said last
	defer func() {
		for _, f := range failed { // at the log's end, where a later program that passed hid them (RightKit, 25 December 2026), and together no more than logTail shows
			said := strings.Join(lastN(splitLines(f[1]), max(0, 28/len(failed)-1)), "\n")
			appendLine(logPath, strings.TrimSpace(f[0]+"\n"+said[max(0, len(said)-max(0, 7500/len(failed)-300)):]))
		}
		if len(failed) > 0 {
			appendLine(logPath, fmt.Sprintf("gate: %d of %d test programs failed. A screen shows the last lines only. The log names every one: %s", len(failed), len(run), logPath))
		}
	}()
	appendLine(logPath, fmt.Sprintf("$ %s\ngate: %d test executable(s) from the build", cmd, len(run)))
	linked := set.Launch.Paths
	if runtime.GOOS == "windows" {
		linked = windowsDLLDirs(linked)
	}
	for _, e := range run {
		if cancelled := endOnStop && stopping.Load(); cancelled || time.Since(started).Seconds() >= timeoutS {
			appendLine(logPath, either(cancelled, "gate: stopped before the next retained test executable", "gate: no time remained before the next retained test executable"))
			return either(cancelled, stepCancelExit, 124), time.Since(started).Seconds(), !cancelled, true
		}
		dir := either(filepath.IsAbs(e.Dir), e.Dir, filepath.Join(cwd, filepath.FromSlash(e.Dir)))
		if !isFile(e.Exe) || set.Hashes != nil && (set.Hashes[e.Exe] == "" || fileDigest(e.Exe) != set.Hashes[e.Exe]) {
			appendLine(logPath, "gate: the test executable "+e.Exe+" is not there: ask for the build again")
			return 127, time.Since(started).Seconds(), false, true
		}
		// Keep the sealed path as proof. A dot suffix changes current_exe().extension()
		// on Unix, so run those bytes through a temporary sibling with the original ending.
		program := e.Exe
		if hash := set.Hashes[e.Exe]; hash != "" && strings.HasSuffix(program, ".gate-"+hash) {
			src := strings.TrimSuffix(program, ".gate-"+hash)
			program = filepath.Join(filepath.Dir(src), "gate-"+newID()+"-"+filepath.Base(src))
			if err := os.Link(e.Exe, program); err != nil {
				appendLine(logPath, "gate: cannot prepare retained test executable: "+err.Error())
				return 127, time.Since(started).Seconds(), false, true
			}
		}
		args := append(append([]string{program}, c.filters...), c.tail...)
		exeEnv := runtimeEnv.with("CARGO_MANIFEST_DIR", dir, "CARGO_PKG_NAME", e.Pkg, "CARGO_PKG_VERSION", e.Version,
			"CARGO_CRATE_NAME", strings.ReplaceAll(e.Name, "-", "_"))
		for k, v := range set.Launch.Env[e.Exe] {
			exeEnv[k] = v
		}
		dirs := append([]string{filepath.Dir(e.Exe), filepath.Dir(filepath.Dir(e.Exe)), set.LibDir}, linked...)
		exeEnv = withPath(withPath(exeEnv, libraryVariable, dirs...), "PATH", noCargoDir())
		if runtime.GOOS == "windows" {
			n := len(utf16.Encode([]rune(exeEnv["PATH"])))
			appendLine(logPath, fmt.Sprintf("gate: retained PATH length %d UTF-16 units%s", n, either(n > 8191, ", exceeds 8191, cmd.exe may ignore PATH", "")))
		}
		args = append(append([]string{}, set.Launch.Runner...), args...)
		// Runner arguments can come from private Cargo configuration.
		left, display := timeoutS-time.Since(started).Seconds(), strings.Join(args[len(set.Launch.Runner):], " ")
		from := int64(len(display) + len("$ \n")) // what this program says begins after that line
		if info, err := os.Stat(logPath); err == nil {
			from += info.Size()
		}
		c2, binSec, out := runLogged(display, false, dir, exeEnv, logPath, left, args...)
		if program != e.Exe {
			_ = os.Remove(program)
		}
		noteTestBinaryTiming(e.Pkg+"/"+e.Name, binSec)
		switch {
		case stepCancelled(c2):
			return c2, time.Since(started).Seconds(), false, true
		case c2 != 0:
			said := logPart(logPath, from, 28, 7200)
			how := fmt.Sprintf(either(runtime.GOOS == "windows", "exit status 0x%08X", "exit status %d"), uint32(c2))
			if out {
				how = either(stopping.Load(), "stopped with the gate", fmt.Sprintf("timed out after %.0f s", max(0, left)))
			}
			_, signal, killed := strings.Cut(strings.Join(lastN(splitLines(said), 1), ""), "gate: the program did not end by itself: ")
			how = either(killed, signal, how)
			failed = append(failed, [2]string{"gate: FAILED " + e.Exe + ": " + how, said})
			code = either(out, 124, 101)
			if out || !c.fail {
				return code, time.Since(started).Seconds(), out, true
			}
		}
	}
	return code, time.Since(started).Seconds(), false, true
}

func testExesKept(target, cmd string, requireProof ...bool) bool {
	_, c, keeps := noRunCommand(cmd)
	if !keeps {
		return true
	}
	all := readState[map[string]*testSet](testExesFile(target))
	set := all[c.key()]
	if set == nil || len(requireProof) > 0 && requireProof[0] && len(set.Exes) > 0 && set.Hashes == nil {
		return false
	}
	return (len(c.kinds) != 0 && !slices.Contains(c.kinds, "all") || hasTestMetadata(*set)) && (!set.Lib || all[c.docKey()].hasDocs()) && c.missingNamedTarget(set.Exes) == -1 && !slices.ContainsFunc(set.Exes, func(e testExe) bool {
		return !isFile(e.Exe) || set.Hashes != nil && (set.Hashes[e.Exe] == "" || fileDigest(e.Exe) != set.Hashes[e.Exe])
	})
}

// Cargo reports static link directories too. Keep loader order without crowding cmd.exe out of PATH.
func windowsDLLDirs(paths []string) []string {
	var dirs []string
	seen := map[string]bool{}
	for _, dir := range paths {
		key := strings.ToLower(filepath.Clean(dir))
		if seen[key] {
			continue
		}
		seen[key] = true
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".dll") }) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func withPath(env Env, name string, dirs ...string) Env { // env is the caller's private child environment
	env[name] = strings.Join(slices.DeleteFunc(slices.Concat(dirs, []string{env[name]}), func(d string) bool { return d == "" }), string(os.PathListSeparator))
	return env
}

func noCargoDir() string {
	dir := p("state", "no-cargo")
	for _, tool := range []string{"cargo", "rustc"} {
		if path := filepath.Join(dir, tool+exeSuffix); !isFile(path) {
			_ = os.MkdirAll(dir, 0o755)
			_ = os.WriteFile(path, []byte("#!/bin/sh\necho 'gate: "+tool+" is not available to the tests: Stage 3 runs the executables Stage 2 built' >&2\nexit 127\n"), 0o755)
		}
	}
	return dir
}
