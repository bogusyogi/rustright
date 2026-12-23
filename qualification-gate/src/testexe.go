package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Stage 2 builds the test executables and Stage 3 runs them. A plain `cargo test … --no-run` build step is asked for Cargo's JSON messages; the test executables they name are kept beside the build, with each package's folder,
// name and version, and a test step of the same package selection runs them directly: no Cargo, no compiler. The doctests run in Stage 2, once the build has passed, because rustdoc compiles.

const messageFormat = "--message-format=json-diagnostic-rendered-ansi"

// testExe is one test executable as Cargo reported it. Dir is the package's folder, relative to the workspace when it is in it.
type testExe struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Exe     string `json:"exe"`
	Dir     string `json:"dir"`
	Pkg     string `json:"pkg"`
	Version string `json:"version"`
	Kept    string `json:"kept"` // this build's own name for the file: another checkout's build takes Exe away, or puts its own there
}

// testSet is what one `cargo test --no-run` selection built.
type testSet struct {
	Exes   []testExe `json:"exes"`
	Lib    bool      `json:"lib"` // a library whose doctests there are
	LibDir string    `json:"libdir"`
}

// cargoTest is a plain `cargo test` command: its settings, what selects what is built and which test targets run, the test-name filters, and what follows `--`.
type cargoTest struct {
	lead, vars       []string // as written, and as name, value, name, value
	sel, kinds, name []string
	filters, tail    []string
	noRun, doc, fail bool // fail: --no-fail-fast
	hasFormat        bool
}

var (
	selFlags   = map[string]bool{"--workspace": true, "--all": true, "--release": true, "-r": true, "--all-features": true, "--no-default-features": true}
	selValues  = map[string]bool{"-p": true, "--package": true, "--exclude": true, "--manifest-path": true, "--profile": true, "--features": true, "-F": true, "--target": true, "--config": true}
	kindFlags  = map[string]string{"--lib": "lib", "--bins": "bin", "--tests": "test", "--examples": "example", "--benches": "bench", "--all-targets": "all"}
	kindValues = map[string]string{"--bin": "bin", "--test": "test", "--example": "example", "--bench": "bench"}
	leadWord   = regexp.MustCompile("^\\s*([A-Za-z_][A-Za-z0-9_]*)=('[^'\n]*'|[A-Za-z0-9_./:=,@+-]*)\\s+")
	setWord    = regexp.MustCompile(`^\s*set ([A-Za-z_][A-Za-z0-9_]*)=([^\n&|<>^%!]*)&&\s*`) // the same as Windows' shell has it
	ignored    = map[string]bool{"--locked": true, "--offline": true, "--frozen": true, "--timings": true, "-q": true, "--quiet": true}
)

// parseCargoTest reads a command that is `[NAME=value… | NAME='value'… | set NAME=value&&…] cargo test …` in plain words, and no other: no character a shell reads, no flag it does not know, no toolchain override.
func parseCargoTest(cmd string) (cargoTest, bool) {
	var c cargoTest
	lead := either(runtime.GOOS == "windows", setWord, leadWord)
	for m := lead.FindStringSubmatch(cmd); m != nil; m = lead.FindStringSubmatch(cmd) {
		c.lead, c.vars, cmd = append(c.lead, strings.TrimSpace(m[0])), append(c.vars, m[1], strings.Trim(m[2], "'")), cmd[len(m[0]):]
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
		a, value := args[i], ""
		flag, joined, has := strings.Cut(a, "=")
		if has && strings.HasPrefix(a, "--") {
			a, value = flag, joined
		}
		next := func() (string, bool) {
			if value != "" || has {
				return value, true
			}
			if i+1 < len(args) {
				i++
				return args[i], true
			}
			return "", false
		}
		switch {
		case a == "--":
			c.tail = args[i+1:]
			return c, true
		case a == "--no-run":
			c.noRun = true
		case a == "--doc":
			c.doc = true
		case a == "--no-fail-fast":
			c.fail = true
		case ignored[a]:
		case a == "--message-format":
			if _, ok := next(); !ok {
				return c, false
			}
			c.hasFormat = true
		case selFlags[a]:
			c.sel = append(c.sel, a)
		case selValues[a]:
			v, ok := next()
			if !ok {
				return c, false
			}
			c.sel = append(c.sel, a, v)
		case kindFlags[a] != "":
			c.kinds = append(c.kinds, kindFlags[a])
			c.name = append(c.name, "")
		case kindValues[a] != "":
			v, ok := next()
			if !ok {
				return c, false
			}
			c.kinds = append(c.kinds, kindValues[a])
			c.name = append(c.name, v)
		case strings.HasPrefix(a, "-"):
			return c, false
		default:
			c.filters = append(c.filters, a)
		}
	}
	return c, true
}

func (c cargoTest) selection() string { return strings.Join(c.sel, " ") }

// wanted says whether `cargo test` with these target flags runs this executable: no flag runs every kind but benchmarks.
func (c cargoTest) wanted(e testExe) bool {
	if len(c.kinds) == 0 {
		return e.Kind != "bench"
	}
	for i, kind := range c.kinds {
		if (kind == "all" || kind == e.Kind) && (c.name[i] == "" || c.name[i] == e.Name) {
			return true
		}
	}
	return false
}

func testExesFile(target string) string { return filepath.Join(target, ".gate-test-exes.json") }

// noRunCommand is the command with Cargo's JSON messages asked for, when it is a plain `cargo test … --no-run`.
func noRunCommand(cmd string) (string, cargoTest, bool) {
	c, ok := parseCargoTest(cmd)
	if !ok || !c.noRun || c.doc || c.hasFormat {
		return cmd, c, false
	}
	if head, tail, found := strings.Cut(cmd, " -- "); found {
		return head + " " + messageFormat + " -- " + tail, c, true
	}
	return cmd + " " + messageFormat, c, true
}

// cargoMessage is the part of a line of Cargo's JSON the gate reads.
type cargoMessage struct {
	Reason       string `json:"reason"`
	PackageID    string `json:"package_id"`
	ManifestPath string `json:"manifest_path"`
	Executable   string `json:"executable"`
	Target       struct {
		Name    string   `json:"name"`
		Kind    []string `json:"kind"`
		Doctest bool     `json:"doctest"`
	} `json:"target"`
	Profile struct {
		Test bool `json:"test"`
	} `json:"profile"`
	Message struct {
		Level    string `json:"level"`
		Rendered string `json:"rendered"`
	} `json:"message"`
}

// packageOf is a package's name and version from its package id, in either of Cargo's spellings.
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

// readNoRunLog turns the log of a build step run with Cargo's JSON messages back into what a person reads (each compiler
// message as rendered, the rest of Cargo's lines dropped) and returns the test executables it named.
func readNoRunLog(logPath, cwd string) (exes []testExe, lib bool, err error) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, false, err
	}
	var out strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for sc.Scan() {
		line := sc.Text()
		var m cargoMessage
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &m) != nil || m.Reason == "" {
			out.WriteString(line + "\n")
			continue
		}
		switch {
		case m.Reason == "compiler-message":
			out.WriteString(m.Message.Rendered)
			if !strings.HasSuffix(m.Message.Rendered, "\n") {
				out.WriteString("\n")
			}
		case m.Reason == "compiler-artifact" && m.Profile.Test && m.Executable != "":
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
			exes = append(exes, testExe{Name: m.Target.Name, Kind: kind, Exe: m.Executable, Dir: filepath.ToSlash(dir), Pkg: name, Version: version})
		}
	}
	f.Close()
	if sc.Err() != nil {
		return nil, false, sc.Err()
	}
	return exes, lib, os.WriteFile(logPath, []byte(out.String()), 0o644)
}

func appendLog(path, text string) {
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(f, text)
		f.Close()
	}
}

// keepTestExes is what the build step does once Cargo has built the tests: keep the executables, and run the
// library's doctests while the compile lane is still held. It returns why the step must fail, or "".
func keepTestExes(ws *Workspace, c cargoTest, target, cwd, logPath string, env Env, left func() float64) string {
	exes, lib, err := readNoRunLog(logPath, cwd)
	if err != nil {
		return "the gate could not read Cargo's messages: " + err.Error()
	}
	if err := keepFiles(filepath.Join(target, ".gate-tests", digestOf(c.selection())), exes); err != nil {
		return "could not keep the test executables: " + err.Error()
	}
	set := testSet{Exes: exes, Lib: lib}
	rc := shellCommand("rustc --print target-libdir")
	rc.Env, rc.Dir = env.list(), cwd // under the build's environment, so the build's toolchain
	if code, out, ok := capture(rc, 30*time.Second); ok && code == 0 {
		set.LibDir = strings.TrimSpace(out)
	}
	all := map[string]testSet{}
	readJSONInto(testExesFile(target), &all)
	all[c.selection()] = set
	for old := range all { // of a step the workspace no longer has
		if !slices.ContainsFunc(slices.Concat(ws.steps("b"), ws.steps("build")), func(s Step) bool {
			_, c, keeps := noRunCommand(s.Cmd)
			return keeps && c.selection() == old
		}) {
			delete(all, old)
			_ = os.RemoveAll(filepath.Join(target, ".gate-tests", digestOf(old)))
		}
	}
	if err := writeJSON(testExesFile(target), all); err != nil {
		return "could not keep the test executables: " + err.Error()
	}
	if !lib {
		return ""
	}
	doc := strings.Join(append(append(append([]string{}, c.lead...), "cargo", "test", "--doc"), c.sel...), " ")
	if code, _, timedOut := runLogged(doc, false, cwd, env, logPath, left()); code != 0 {
		return either(timedOut, "the doctests ran over the step's time", "the doctests failed (exit "+fmt.Sprint(code)+"):\n"+logTail(logPath))
	}
	return ""
}

// runTestExes runs a test step as Stage 3: each executable its `cargo test` would run, with the package's folder as the working directory and Cargo's variables set, and
// neither Cargo nor rustc on PATH. handled is false when no build step of the same selection kept its executables, and the step then runs as written.
func runTestExes(cmd, cwd, target string, env Env, logPath string, timeoutS float64) (code int, seconds float64, timedOut, handled bool) {
	c, ok := parseCargoTest(cmd)
	if !ok || c.noRun {
		return 0, 0, false, false
	}
	all := map[string]testSet{}
	readJSONInto(testExesFile(target), &all)
	set, found := all[c.selection()]
	if !found {
		return 0, 0, false, false
	}
	started := time.Now()
	var run []testExe
	for _, e := range set.Exes {
		if (!c.doc || len(c.kinds) > 0) && c.wanted(e) {
			run = append(run, e)
		}
	}
	appendLog(logPath, fmt.Sprintf("$ %s\ngate: %d test executable(s) from the build; the doctests ran in the build stage", cmd, len(run)))
	for _, e := range run {
		dir := filepath.Join(cwd, filepath.FromSlash(e.Dir))
		if filepath.IsAbs(e.Dir) {
			dir = e.Dir
		}
		if !isFile(e.Kept) {
			appendLog(logPath, "gate: the test executable "+e.Kept+" is not there: ask for the build again")
			return 127, time.Since(started).Seconds(), false, true
		}
		args := append(append([]string{e.Kept}, c.filters...), c.tail...)
		exeEnv := env.with(c.vars...).with("CARGO_MANIFEST_DIR", dir, "CARGO_PKG_NAME", e.Pkg, "CARGO_PKG_VERSION", e.Version,
			"CARGO_CRATE_NAME", strings.ReplaceAll(e.Name, "-", "_"))
		exeEnv = withPath(exeEnv, libraryVariable(), filepath.Dir(e.Kept), filepath.Dir(e.Exe), filepath.Dir(filepath.Dir(e.Exe)), set.LibDir)
		exeEnv = withPath(exeEnv, "PATH", noCargoDir())
		left := timeoutS - time.Since(started).Seconds()
		c2, _, out := runLogged(strings.Join(args, " "), false, dir, exeEnv, logPath, left, args...)
		if c2 != 0 && !isFile(e.Kept) { // macOS kills a program whose file goes away as it starts, without a word (RightKit, 23 December 2026)
			appendLog(logPath, "gate: the test executable "+e.Kept+" was taken away while it ran: ask for the build again")
			return 127, time.Since(started).Seconds(), false, true
		}
		if c2 != 0 {
			code = either(out, 124, 101)
			if out || !c.fail {
				return code, time.Since(started).Seconds(), out, true
			}
		}
	}
	return code, time.Since(started).Seconds(), false, true
}

// keepFiles gives the test executables, and the libraries that lie beside them, a second name in this build's own folder while the compile lane is
// held. The machine's one build folder holds a package for one checkout at a time (members.go): the next build in line took away the programs a
// build was still testing, and could have put its own there (RightKit, 23 December 2026). The files of the build before go.
func keepFiles(root string, exes []testExe) error {
	before, _ := os.ReadDir(root)
	dir := filepath.Join(root, fmt.Sprint(time.Now().UnixNano()))
	keep := func(from, to string) error {
		if runtime.GOOS != "windows" && os.Link(from, to) == nil {
			return nil
		}
		return copyFile(from, to) // another disk; and Windows lets nobody take away a file that runs, under any of its names
	}
	for i := range exes {
		from := filepath.Dir(exes[i].Exe)
		own := filepath.Join(dir, fmt.Sprint(i))
		if err := os.MkdirAll(own, 0o755); err != nil {
			return err
		}
		exes[i].Kept = filepath.Join(own, filepath.Base(exes[i].Exe))
		if err := keep(exes[i].Exe, exes[i].Kept); err != nil {
			return err
		}
		beside, _ := os.ReadDir(from)
		for _, e := range beside {
			if ext := filepath.Ext(e.Name()); e.Type().IsRegular() && (ext == ".dll" || ext == ".dylib" || ext == ".so") {
				if err := keep(filepath.Join(from, e.Name()), filepath.Join(own, e.Name())); err != nil {
					return err
				}
			}
		}
	}
	for _, e := range before {
		_ = os.RemoveAll(filepath.Join(root, e.Name())) // one that still runs stays until the next build
	}
	return nil
}

// testExesKept says whether what this build step made for the tests is still there: a stored compile whose test programs are gone is compiled again.
func testExesKept(target, cmd string) bool {
	_, c, keeps := noRunCommand(cmd)
	if !keeps {
		return true
	}
	all := map[string]testSet{}
	readJSONInto(testExesFile(target), &all)
	set, found := all[c.selection()]
	return found && !slices.ContainsFunc(set.Exes, func(e testExe) bool { return !isFile(e.Kept) })
}

// libraryVariable is where the platform's loader looks for the libraries a test executable links.
func libraryVariable() string {
	switch runtime.GOOS {
	case "darwin":
		return "DYLD_FALLBACK_LIBRARY_PATH"
	case "windows":
		return "PATH"
	}
	return "LD_LIBRARY_PATH"
}

// withPath puts directories in front of a path variable, as Cargo does for the tests it runs.
func withPath(env Env, name string, dirs ...string) Env {
	out := env.with()
	key := name
	for k := range out {
		if strings.EqualFold(k, name) {
			key = k
		}
	}
	list := []string{}
	for _, d := range dirs {
		if d != "" {
			list = append(list, d)
		}
	}
	if old := out[key]; old != "" {
		list = append(list, old)
	}
	out[key] = strings.Join(list, string(os.PathListSeparator))
	return out
}

// noCargoDir holds a cargo and a rustc that refuse to run, put first on PATH for the tests: a test stage that
// reaches for the compiler fails. On Windows they are named .exe, the one name Rust's Command looks for: Windows refuses to start the text, and a .cmd is passed over.
func noCargoDir() string {
	dir := p("state", "no-cargo")
	for _, tool := range []string{"cargo", "rustc"} {
		path, body, mode := filepath.Join(dir, tool+exeSuffix), "#!/bin/sh\necho 'gate: "+tool+" is not available to the tests: Stage 3 runs the executables Stage 2 built' >&2\nexit 127\n", os.FileMode(0o755)
		if !isFile(path) {
			_ = os.MkdirAll(dir, 0o755)
			_ = os.WriteFile(path, []byte(body), mode)
		}
	}
	return dir
}
