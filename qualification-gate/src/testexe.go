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
	"strconv"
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
		if !has && (selValues[a] || kindValues[a] != "" || a == "--message-format") {
			if i++; i >= len(args) {
				return c, false
			}
			value = args[i]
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
			c.hasFormat = true
		case selFlags[a]:
			c.sel = append(c.sel, a)
		case selValues[a]:
			c.sel = append(c.sel, a, value)
		case kindFlags[a] != "":
			c.kinds = append(c.kinds, kindFlags[a])
			c.name = append(c.name, "")
		case kindValues[a] != "":
			c.kinds = append(c.kinds, kindValues[a])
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
		decodeErr := json.Unmarshal([]byte(line), &m)
		if strings.HasPrefix(line, "{") && decodeErr != nil {
			var generic map[string]any
			if json.Unmarshal([]byte(line), &generic) == nil && generic["reason"] == "compiler-artifact" { // attack 20: a message of Cargo this reader cannot read names programs it drops
				f.Close()
				return nil, false, fmt.Errorf("a message of Cargo could not be read (%v), so the test programs it names are unknown", decodeErr)
			}
		}
		if !strings.HasPrefix(line, "{") || decodeErr != nil || m.Reason == "" {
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

// keepTestExes is what the build step does once Cargo has built the tests: keep the executables, and run the
// library's doctests while the compile lane is still held. It returns why the step must fail, or "".
func keepTestExes(c cargoTest, target, cwd, logPath string, env Env, left func() float64) string {
	exes, lib, err := readNoRunLog(logPath, cwd)
	if err != nil {
		return "the gate could not read Cargo's messages: " + err.Error()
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
	if err := writeJSON(testExesFile(target), all); err != nil {
		return "could not keep the test executables: " + err.Error()
	}
	if !lib {
		return ""
	}
	doc := strings.Join(append(append(append([]string{}, c.lead...), "cargo", "test", "--doc", "--locked"), c.sel...), " ")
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
	for i, name := range c.name { // Cargo itself refuses a program it does not know; here nothing ran, and that passed
		if name != "" && !slices.ContainsFunc(set.Exes, func(e testExe) bool { return e.Kind == c.kinds[i] && e.Name == name }) {
			appendLine(logPath, fmt.Sprintf("$ %s\ngate: no test program %s (%s) was built, so nothing would be tested", cmd, name, c.kinds[i]))
			return 101, 0, false, true
		}
	}
	started := time.Now()
	run := slices.DeleteFunc(set.Exes, func(e testExe) bool { return c.doc && len(c.kinds) == 0 || !c.wanted(e) })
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
	appendLine(logPath, fmt.Sprintf("$ %s\ngate: %d test executable(s) from the build; the doctests ran in the build stage", cmd, len(run)))
	for _, e := range run {
		dir := either(filepath.IsAbs(e.Dir), e.Dir, filepath.Join(cwd, filepath.FromSlash(e.Dir)))
		if !isFile(e.Exe) {
			appendLine(logPath, "gate: the test executable "+e.Exe+" is not there: ask for the build again")
			return 127, time.Since(started).Seconds(), false, true
		}
		args := append(append([]string{e.Exe}, c.filters...), c.tail...)
		exeEnv := env.with(c.vars...).with("CARGO_MANIFEST_DIR", dir, "CARGO_PKG_NAME", e.Pkg, "CARGO_PKG_VERSION", e.Version,
			"CARGO_CRATE_NAME", strings.ReplaceAll(e.Name, "-", "_"))
		exeEnv = withPath(withPath(exeEnv, libraryVariable(), filepath.Dir(e.Exe), filepath.Dir(filepath.Dir(e.Exe)), set.LibDir), "PATH", noCargoDir())
		left := timeoutS - time.Since(started).Seconds()
		from := int64(len("$ " + strings.Join(args, " ") + "\n")) // what this program says begins after that line
		if info, err := os.Stat(logPath); err == nil {
			from += info.Size()
		}
		c2, _, out := runLogged(strings.Join(args, " "), false, dir, exeEnv, logPath, left, args...)
		if c2 != 0 {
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

var (
	testTotals   = regexp.MustCompile(`test result: \w+\. (\d+) passed; (\d+) failed; (\d+) ignored; \d+ measured; (\d+) filtered out`)
	ignoredTests = regexp.MustCompile(`(?m)^test (.+?) \.\.\. ignored(?:, ([^\r\n]*))?\r?$`) // #[ignore = "reason"] prints its reason after the comma
)

// testsRan says why a Rust test step's log is no pass, or "": an ignored test with no reason is red and named, and so is a step in which nothing
// ran and nothing was ignored with a reason. The names of the tests ignored with a reason are returned. A crate with no test at all passes (P165, 26 December 2026).
func testsRan(log string) (problem string, reasoned []string) {
	ran, left := 0, 0
	for _, m := range testTotals.FindAllStringSubmatch(log, -1) {
		passed, _ := strconv.Atoi(m[1])
		failed, _ := strconv.Atoi(m[2])
		ignored, _ := strconv.Atoi(m[3])
		filtered, _ := strconv.Atoi(m[4])
		ran, left = ran+passed+failed, left+ignored+filtered
	}
	var bare []string
	for _, m := range ignoredTests.FindAllStringSubmatch(log, -1) {
		if strings.TrimSpace(m[2]) == "" {
			bare = append(bare, m[1])
		} else {
			reasoned = append(reasoned, m[1])
		}
	}
	switch {
	case len(bare) > 0:
		return fmt.Sprintf("%d ignored test(s) give no reason, so they are red: add #[ignore = \"reason\"]: %s", len(bare), strings.Join(bare, ", ")), reasoned
	case ran == 0 && left > 0 && len(reasoned) == 0:
		return fmt.Sprintf("%d test(s) were left out and none ran, and none is ignored with a reason: this step is no pass", left), reasoned
	}
	return "", reasoned
}

// testExesKept says whether the programs this build step made for the tests are still there: a stored compile whose test programs are gone is compiled again.
func testExesKept(target, cmd string) bool {
	_, c, keeps := noRunCommand(cmd)
	if !keeps {
		return true
	}
	all := map[string]testSet{}
	readJSONInto(testExesFile(target), &all)
	set, found := all[c.selection()]
	return found && !slices.ContainsFunc(set.Exes, func(e testExe) bool { return !isFile(e.Exe) })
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
