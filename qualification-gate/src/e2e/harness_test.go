package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var (
	gateBin     string
	gateAltBin  string
	testStepBin string
	exeExt      string
)

// hangGuard ends a wait for something that must happen however busy the machine is. It is not a speed limit.
const hangGuard = 50 * time.Minute // several builds of apps may be in front

func TestMain(m *testing.M) {
	// A test that compiles Rust stands in the machine's one line. All of them stand there at once, and the others go on meanwhile: nine at a time,
	// each round waited for whole builds of the apps, and nothing else ran.
	flag.Parse()
	if parallel := flag.Lookup("test.parallel"); os.Getenv("GATE_E2E_ALONE") == "" {
		n, _ := strconv.Atoi(parallel.Value.String())
		working = make(chan struct{}, max(n, 1))
		_ = flag.Set("test.parallel", "64")
	}
	if runtime.GOOS == "windows" {
		exeExt = ".exe"
	}
	// The machine's live gate keeps shims in <home>/bin/native: no journey may run them, so Cargo and rustc come from rustup.
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.ToSlash(dir) != "" && !strings.HasSuffix(filepath.ToSlash(dir), "/bin/native") {
			kept = append(kept, dir)
		}
	}
	if found, err := exec.LookPath("git"); err == nil && runtime.GOOS == "windows" { // git itself, not the program in front of it: half the starts
		kept = append([]string{filepath.Join(filepath.Dir(filepath.Dir(found)), "mingw64", "bin")}, kept...)
	}
	sweepLeftPrograms()
	binDir, err := os.MkdirTemp("", "gate-e2e-bins-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkdtemp:", err)
		os.Exit(2)
	}
	_ = os.WriteFile(filepath.Join(binDir, "owner"), []byte(strconv.Itoa(os.Getpid())), 0o644)
	// The notices of a test's gate stay off Adrian's screen: one of a pretend project reached it (22 December 2026).
	quiet, err := os.MkdirTemp("", "gate-e2e-bins-")
	if err == nil {
		err = errors.Join(os.WriteFile(filepath.Join(quiet, "owner"), []byte(strconv.Itoa(os.Getpid())), 0o644),
			os.WriteFile(filepath.Join(quiet, "osascript"), []byte("#!/bin/sh\necho \"$@\" >> \"$GATE_TEST_LEDGER.notices\"\n"), 0o755),
			// The flags' chat stand-in: Pulse's helper is named by its full path, so the test puts this one first on PATH (23 December 2026).
			os.WriteFile(filepath.Join(quiet, "pulse"), []byte("#!/bin/sh\n{ echo \"$@\"; cat; } >> \"$GATE_TEST_LEDGER.chat\"\n"), 0o755),
			os.WriteFile(filepath.Join(quiet, "pulse.bat"), []byte("@(echo %* & more) >> \"%GATE_TEST_LEDGER%.chat\"\r\n"), 0o755))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "the notices' stand-in:", err)
		os.Exit(2)
	}
	_ = os.Setenv("PATH", strings.Join(append([]string{quiet}, kept...), string(os.PathListSeparator)))

	srcDir, err := filepath.Abs("..")
	if err != nil {
		fmt.Fprintln(os.Stderr, "abs:", err)
		os.Exit(2)
	}
	build := func(out string, dir string, args ...string) {
		cmdArgs := append([]string{"build", "-trimpath"}, args...)
		cmdArgs = append(cmdArgs, "-o", out)
		if dir == srcDir {
			cmdArgs = append(cmdArgs, ".")
		} else {
			system := "unix"
			if runtime.GOOS == "windows" {
				system = "windows"
			}
			cmdArgs = append(cmdArgs, filepath.Join("testdata", "teststep", "main.go"), filepath.Join("testdata", "teststep", "priority_"+system+".go"))
		}
		c := fixtureCommand("go", cmdArgs...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
		if raw, err := c.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build %s failed: %v\n%s\n", out, err, raw)
			_ = os.RemoveAll(binDir)
			os.Exit(2)
		}
	}
	gateBin = filepath.Join(binDir, "gate"+exeExt)
	gateAltBin = filepath.Join(binDir, "gate-alt"+exeExt)
	testStepBin = filepath.Join(binDir, "teststep"+exeExt)
	if shared := os.Getenv("GATE_E2E_BINS"); shared != "" { // built once by `selfcheck e2e-local` for its parts
		_ = os.RemoveAll(binDir)
		binDir = ""
		gateBin, gateAltBin = filepath.Join(shared, "gate"+exeExt), filepath.Join(shared, "gate-alt"+exeExt)
		testStepBin = filepath.Join(shared, "teststep"+exeExt)
	} else {
		wd, _ := os.Getwd()
		build(gateBin, srcDir, "-ldflags", "-X main.reposRoot=any")
		build(gateAltBin, srcDir, "-ldflags", "-X main.version=9.9.9 -X main.reposRoot=any")
		build(testStepBin, wd)
	}

	// os.Exit skips deferred calls: the programs are removed here, or every run leaves 13 MB behind (775 runs
	// had left about 10 GB on the cloud machine, 11 December 2026).
	code := m.Run()
	_ = os.RemoveAll(quiet)
	if binDir != "" {
		_ = os.RemoveAll(binDir)
	}
	os.Exit(code)
}

// A run ended by the test timeout, a kill or a crash dies before any code of its own can remove its programs
// (the testing package's timeout panics, and nothing deferred runs). So each run names its owner in its folder,
// and the next run removes every folder whose owner is gone. A folder a live run owns is left alone, and so is
// one without an owner that is under an hour old: its run may not have written the name yet.
func sweepLeftPrograms() {
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), "gate-e2e-bins-*"))
	for _, dir := range left {
		raw, err := os.ReadFile(filepath.Join(dir, "owner"))
		if err != nil {
			if info, statErr := os.Stat(dir); statErr != nil || time.Since(info.ModTime()) < time.Hour {
				continue
			}
		} else if pid, _ := strconv.Atoi(strings.TrimSpace(string(raw))); pidAlive(pid) {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

// letGoOnce makes a way to close an open file safe to ask for twice. A second close of the same number closes
// whatever this process opened under that number in the meantime. With the tests running at once that was the
// pipe another test was reading a gate command's output from, and that test then waited for ever: three
// different tests hung in three runs, each with no pipe left open and no program holding one (14 December 2026).
func letGoOnce(closeIt func()) func() {
	var done sync.Once
	return func() { done.Do(closeIt) }
}

// envBox is a fully isolated test environment (isolated GATE_HOME, CARGO_HOME, repo, and services).
type envBox struct {
	placed         bool // it needs no place among the working gates: it holds something they wait for
	gates          int
	spent, forSlot time.Duration
	clock          sync.Mutex
	t              *testing.T
	tmp            string
	home           string
	cargoHome      string
	repo           string
	ledger         string
	bin            string
	buildDirectory string
	env            map[string]string
}

// The end-to-end tests run at once: each has a folder, a gate home and a Cargo home of its own and shares nothing.
var atOnce sync.Map // the tests already told to run with the others

func newBox(t *testing.T) *envBox {
	t.Helper()
	if _, told := atOnce.LoadOrStore(t.Name(), true); !told && os.Getenv("GATE_E2E_ALONE") == "" {
		t.Parallel()
	}
	// The test's folder is removed here and not by t.TempDir: a runner is a process of its own and may write its
	// last files a moment after the test's last assertion, which t.TempDir calls a failure of the test at once
	// (macOS, 11 December, twice). Removal is tried for a quarter of a minute before it is one.
	tmp, err := os.MkdirTemp("", "gate-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	b := &envBox{
		t:         t,
		tmp:       tmp,
		home:      filepath.Join(tmp, "home"),
		cargoHome: filepath.Join(tmp, "cargo-home"),
		repo:      filepath.Join(tmp, "repo"),
		ledger:    filepath.Join(tmp, "ledger.jsonl"),
		bin:       gateBin,
		env:       map[string]string{},
	}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			b.env[k] = v
		}
	}
	// Nor about disk, except one: a test's gate refuses only below 256 MB free, not 5 GB (11 December: a full
	// run on a machine with 5 GB free had three tests refused by the floor).
	b.env["GATE_DISK_FLOOR_MB"] = "256"
	// Isolate from any live host Gate / Cargo configuration on the machine.
	for _, clear := range []string{
		"GATE_HOME", "GATE_OWNER_KEY", "GATE_OWNER_ONLY",
		"GATE_REFUSE_COLD", "GATE_ALLOW_COLD",
		"GATE_LEASE", "GATE_TRIPWIRE", "GATE_LANE", "GATE_TOKENS", "GATE_JOBS", "GATE_TARGET_DIR", "RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER",
	} {
		delete(b.env, clear)
	}
	b.env["GATE_HOME"] = b.home
	if runtime.GOOS != "linux" { // no test reads or changes the settings of the person whose machine this is
		if b.env["RUSTUP_HOME"] == "" {
			realHome, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			b.env["RUSTUP_HOME"] = filepath.Join(realHome, ".rustup")
		}
		b.env["HOME"] = filepath.Join(tmp, "user-home")
		b.env["USERPROFILE"] = b.env["HOME"]
		if err := os.MkdirAll(b.env["HOME"], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.env["CARGO_HOME"] = b.cargoHome
	b.env["CARGO_NET_OFFLINE"] = "true"
	b.env["GATE_TEST_LEDGER"] = b.ledger

	_ = os.MkdirAll(b.home, 0o755)
	_ = os.MkdirAll(b.cargoHome, 0o755)
	_ = os.MkdirAll(b.repo, 0o755)
	_ = os.WriteFile(b.ledger, nil, 0o644)

	b.initRepo()
	t.Cleanup(func() {
		if t.Failed() { // the box is about to go, and a failed step says why only in its log
			logs, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "*.log"))
			for _, log := range logs {
				raw, _ := os.ReadFile(log)
				t.Logf("%s:\n%s", filepath.Base(log), raw[max(0, len(raw)-1500):])
			}
		}
		var inLine, worked float64
		for _, line := range strings.Split(readOr(filepath.Join(b.home, "logs", "builds.jsonl")), "\n") {
			var row struct{ In_line_seconds, Worked_seconds float64 }
			if json.Unmarshal([]byte(line), &row) == nil {
				inLine, worked = inLine+row.In_line_seconds, worked+row.Worked_seconds
			}
		}
		var steps []string
		_ = filepath.WalkDir(b.home, func(path string, _ os.DirEntry, _ error) error {
			if filepath.Base(path) == "build.json" {
				for _, m := range regexp.MustCompile(`"name": ?"([^"]+)"[^{}]*?"seconds": ?([0-9.]+)`).FindAllStringSubmatch(readOr(path), -1) {
					steps = append(steps, m[1]+" "+m[2])
				}
			}
			return nil
		})
		t.Logf("TIME %s: %d gates %.1f s, %.1f s for a place, builds %.1f s in line and %.1f s at work: %s", t.Name(), b.gates, b.spent.Seconds(), b.forSlot.Seconds(), inLine, worked, strings.Join(steps, ", "))
		var left error
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if left = os.RemoveAll(tmp); left == nil || time.Now().After(deadline) {
				break
			}
		}
		if left != nil {
			t.Errorf("the test's folder was still being written to a quarter of a minute after it ended: %v", left)
		}
	})
	return b
}

// initRepo makes the box's folder a git repository.
func (b *envBox) initRepo() {
	b.t.Helper()
	b.git("init", "-q")
	// One write, not five git processes. A machine that signs every commit must not make a test wait on its signer.
	config, err := os.OpenFile(filepath.Join(b.repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		b.t.Fatal(err)
	}
	defer config.Close()
	if _, err := config.WriteString("[user]\n\temail = e2e@orthic.local\n\tname = E2E\n[core]\n\tautocrlf = false\n[commit]\n\tgpgsign = false\n[tag]\n\tgpgsign = false\n"); err != nil {
		b.t.Fatal(err)
	}
}

func (b *envBox) envList() []string {
	out := make([]string, 0, len(b.env))
	for k, v := range b.env {
		out = append(out, k+"="+v)
	}
	return out
}

func (b *envBox) git(args ...string) string {
	b.t.Helper()
	return b.gitIn(b.repo, args...)
}

func (b *envBox) gitIn(dir string, args ...string) string {
	b.t.Helper()
	c := fixtureCommand("git", args...)
	c.Dir = dir
	c.Env = b.envList()
	raw, err := c.CombinedOutput()
	if err != nil {
		b.t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, raw)
	}
	return strings.TrimSpace(string(raw))
}

// ownCrate is a toy crate's name for this test alone. The build folder is the machine's, and a crate of the same name from another
// repository takes the first one's programs out of it, also while they are tested.
func (b *envBox) ownCrate(name string) string {
	return fmt.Sprintf("%s_%x", name, sha256.Sum256([]byte(strings.Split(b.t.Name(), "/")[0])))[:len(name)+7]
}

var sharedCrates = regexp.MustCompile(`\b(lib)?(stage3|gate_toy_ssot)\b`)

func (b *envBox) write(rel, content string) {
	b.t.Helper()
	content = sharedCrates.ReplaceAllStringFunc(content, func(name string) string { return b.ownCrate(name) })
	full := filepath.Join(b.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

// tomlString is s as a TOML basic string.
func tomlString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(buf.String())
}

func tomlList(v any) string {
	parts := []string{}
	for _, item := range v.([]any) {
		parts = append(parts, tomlString(item.(string)))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func tomlSteps(t *testing.T, v any) string {
	parts := []string{}
	for _, item := range v.([]any) {
		switch s := item.(type) {
		case string:
			parts = append(parts, tomlString(s))
		case map[string]any:
			fields := []string{"cmd = " + tomlString(s["cmd"].(string))}
			for _, key := range []string{"reads", "outputs", "systems"} {
				if s[key] != nil {
					fields = append(fields, key+" = "+tomlList(s[key]))
				}
			}
			parts = append(parts, "{ "+strings.Join(fields, ", ")+" }")
		default:
			t.Fatalf("a step of %T", item)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// planTOML is a step list written as a test thinks of it (the plan's JSON shape) as the .gate.toml that makes it.
// The standard check is the gate's own row and is not written. A workspace is declared by its dir, so the native
// manifests do not also make one; what it reads is named with extra_reads (a Cargo workspace finds its own besides).
func planTOML(t *testing.T, cfg any) string {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var out, tail strings.Builder
	var exclude []string
	for key, v := range m {
		switch key {
		case "env", "fingerprints":
			out.WriteString(key + " = " + tomlList(v) + "\n")
		case "ci":
			ci := v.(map[string]any)
			tail.WriteString("\n[ci]\nworkflow = " + tomlString(ci["workflow"].(string)) + "\n")
			if ref, _ := ci["ref"].(string); ref != "" {
				tail.WriteString("ref = " + tomlString(ref) + "\n")
			}
		case "setup":
			out.WriteString("setup = " + tomlSteps(t, v) + "\n")
		case "checks", "workspaces":
		default:
			t.Fatalf("planTOML: the key %q", key)
		}
	}
	for _, c := range asList(m["checks"]) {
		if c["standard"] == true {
			continue
		}
		tail.WriteString("\n[[check]]\nid = " + tomlString(c["id"].(string)) + "\ncmd = " + tomlString(c["cmd"].(string)) + "\n")
		for _, key := range []string{"dir", "workspace"} {
			if c[key] != nil {
				tail.WriteString(key + " = " + tomlString(c[key].(string)) + "\n")
			}
		}
		for _, key := range []string{"reads", "systems"} {
			if c[key] != nil {
				tail.WriteString(key + " = " + tomlList(c[key]) + "\n")
			}
		}
		if c["reads_commit"] == true {
			tail.WriteString("reads_commit = true\n")
		}
		if c["timeout_s"] != nil {
			tail.WriteString("timeout_s = " + strconv.Itoa(int(c["timeout_s"].(float64))) + "\n")
		}
	}
	for _, w := range asList(m["workspaces"]) {
		id, dir := w["id"].(string), w["dir"].(string)
		exclude = append(exclude, dir)
		kind, _ := w["kind"].(string)
		reads := []any{}
		if w["reads"] != nil {
			reads = w["reads"].([]any)
		}
		if kind == "" && !slices.Contains(reads, any("Cargo.toml")) {
			kind = "node" // no crate to build: the steps are the test's own commands
		}
		tail.WriteString("\n[workspace." + id + "]\ndir = " + tomlString(dir) + "\n")
		if kind != "" {
			tail.WriteString("kind = " + tomlString(kind) + "\n")
		}
		if len(reads) > 0 {
			tail.WriteString("extra_reads = " + tomlList(reads) + "\n")
		}
		if kind == "cargo" && w["b"] != nil && w["tests"] == nil { // else the gate derives `cargo test`, whose programs this `b` does not build
			w["tests"] = []any{stepCmd("pass")}
		}
		for key, v := range w {
			switch key {
			case "id", "dir", "kind", "reads":
			case "toolchain":
				tail.WriteString("toolchain = " + tomlString(v.(string)) + "\n")
			case "systems":
				tail.WriteString("systems = " + tomlList(v) + "\n")
			case "timeout_s":
				tail.WriteString("timeout_s = " + strconv.Itoa(int(v.(float64))) + "\n")
			case "one_pass":
				tail.WriteString("one_pass = " + strconv.FormatBool(v.(bool)) + "\n")
			case "setup", "b", "build", "package", "tests":
				tail.WriteString(key + " = " + tomlSteps(t, v) + "\n")
			default:
				t.Fatalf("planTOML: the workspace key %q", key)
			}
		}
	}
	if len(exclude) > 0 {
		sort.Strings(exclude)
		out.WriteString("exclude = " + tomlList(anyList(exclude)) + "\n")
	}
	return out.String() + tail.String()
}

func asList(v any) []map[string]any {
	var out []map[string]any
	list, _ := v.([]any)
	for _, item := range list {
		out = append(out, item.(map[string]any))
	}
	return out
}

func anyList(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

func (b *envBox) writeConfig(cfg any) {
	b.t.Helper()
	b.write(".gate.toml", planTOML(b.t, cfg))
	// A list that names a CI workflow gets one the gate can start, unless the test wrote its own.
	if m, ok := cfg.(map[string]any); ok {
		if ci, ok := m["ci"].(map[string]any); ok {
			if wf, _ := ci["workflow"].(string); wf != "" && !exists(filepath.Join(b.repo, ".github", "workflows", wf)) {
				b.write(".github/workflows/"+wf, startableWorkflow)
			}
		}
	}
}

// startableWorkflow is a workflow the gate's `--to ci` can start: on request, with its three inputs.
const startableWorkflow = "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n"

// meetStandard lays a test's Rust out as the app standard says, where the test did not: the toolchain pin (P2)
// and the release profile in every Cargo root (P1). The gate runs its standard on every commit; a test of a rule
// writes the fault itself, and what it wrote is left alone.
func (b *envBox) meetStandard() {
	b.t.Helper()
	var manifests []string
	_ = filepath.WalkDir(b.repo, func(at string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		switch name := d.Name(); {
		case d.IsDir() && (name == ".git" || name == "testdata" || name == "fixtures" || name == "vendor" || name == "target"):
			return filepath.SkipDir
		case !d.IsDir() && name == "Cargo.toml":
			manifests = append(manifests, at)
		}
		return nil
	})
	if len(manifests) == 0 {
		return
	}
	pinned := false
	for _, name := range []string{"rust-toolchain.toml", "rust-toolchain"} {
		_, err := os.Stat(filepath.Join(b.repo, name))
		pinned = pinned || err == nil
	}
	if !pinned {
		b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	}
	for _, at := range manifests {
		raw, _ := os.ReadFile(at)
		text, root := string(raw), true
		for dir := filepath.Dir(filepath.Dir(at)); strings.HasPrefix(dir, b.repo); dir = filepath.Dir(dir) {
			if _, err := os.Stat(filepath.Join(dir, "Cargo.toml")); err == nil {
				root = false
			}
		}
		if !(root || strings.Contains(text, "[workspace]")) || strings.Contains(text, "[profile") {
			continue
		}
		if err := os.WriteFile(at, []byte(strings.TrimRight(text, "\n")+"\n\n[profile.release]\nstrip = \"symbols\"\n"), 0o644); err != nil {
			b.t.Fatal(err)
		}
	}
}

func (b *envBox) commit(msg string) string {
	b.t.Helper()
	b.meetStandard()
	b.git("add", "-A")
	b.git("commit", "-q", "-m", msg)
	return b.git("rev-parse", "HEAD")
}

// sharedDir is a path in the machine's one shared folder, as the gate names it: these tests build where every app builds, and wait in
// the same line. Their crates have names no app has.
func (b *envBox) sharedDir(parts ...string) string {
	b.t.Helper()
	_, out, _ := b.gateIn(b.tmp, "doctor")
	_, at, found := strings.Cut(out, "one build folder for this machine: ")
	at, _, _ = strings.Cut(at, "\n")
	if !found {
		b.t.Fatalf("gate doctor names no build folder: %s", out)
	}
	return filepath.Join(append([]string{strings.TrimSpace(at)}, parts...)...)
}

// asProfile is the box's environment in another Claude profile: a home and cache folders of its own, whose .cargo and .rustup lead
// to the account's, and a GATE_CACHE_DIR left over from an older gate.
func (b *envBox) asProfile(name string) []string {
	b.t.Helper()
	home, env := filepath.Join(b.tmp, "profile-"+name), maps.Clone(b.env)
	rustup := env["RUSTUP_HOME"]
	if rustup == "" {
		user, _ := os.UserHomeDir()
		rustup = filepath.Join(user, ".rustup")
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		b.t.Fatal(err)
	}
	for link, folder := range map[string]string{".cargo": env["CARGO_HOME"], ".rustup": rustup} {
		make := fixtureCommand("ln", "-s", folder, filepath.Join(home, link))
		if runtime.GOOS == "windows" { // as the Dell's profiles have it
			make = fixtureCommand("cmd", "/c", "mklink", "/J", filepath.Join(home, link), folder)
		}
		if exists(filepath.Join(home, link)) {
			continue
		}
		if out, err := make.CombinedOutput(); err != nil {
			b.t.Fatalf("linking %s: %v %s", link, err, out)
		}
	}
	for _, own := range []string{"HOME", "USERPROFILE"} {
		env[own] = home
	}
	for _, own := range []string{"LOCALAPPDATA", "XDG_CACHE_HOME", "GATE_CACHE_DIR"} {
		env[own] = filepath.Join(home, "cache")
	}
	delete(env, "CARGO_HOME")
	delete(env, "RUSTUP_HOME")
	out := []string{}
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// The shared Cargo build folder: one for the account, never GATE_HOME.
func (b *envBox) buildDir() string { return b.sharedDir("cargo-build") }

func (b *envBox) gate(args ...string) (int, string, string) {
	return b.gateIn(b.repo, args...)
}

var unnamed = regexp.MustCompile(`name each workspace with --workspace ID.*name all\): ([^"\n]+)`)

// working has a place for each gate the machine's cores are for; one that waits in the compile line needs none.
var working chan struct{}

func takePlace(dir string, args []string) (leave func()) {
	list, _ := os.ReadFile(filepath.Join(dir, ".gate.toml"))
	inLine := len(args) > 0 && args[0] == "build" && (exists(filepath.Join(dir, "Cargo.toml")) || strings.Contains(string(list), "cargo"))
	if working == nil || inLine {
		return func() {}
	}
	select {
	case working <- struct{}{}:
		return func() { <-working }
	case <-time.After(20 * time.Second): // tests whose gates wait for one another hold every place
		return func() {}
	}
}

func (b *envBox) gateIn(dir string, args ...string) (int, string, string) {
	b.t.Helper()
	came := time.Now()
	if !b.placed {
		defer takePlace(dir, args)()
	}
	b.clock.Lock()
	b.forSlot += time.Since(came)
	b.clock.Unlock()
	code, out, errOut := b.gateOnce(dir, args...)
	// A preflight is asked for by name (L296). A test about something else means all of them.
	if said := unnamed.FindStringSubmatch(errOut + out); said != nil && args[0] == "preflight" {
		for _, id := range strings.Split(said[1], ", ") {
			args = append(args, "--workspace", id)
		}
		return b.gateOnce(dir, args...)
	}
	return code, out, errOut
}

func readOr(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

func (b *envBox) gateOnce(dir string, args ...string) (int, string, string) {
	b.t.Helper()
	c := fixtureCommand(b.bin, args...)
	c.Dir = dir
	c.Env = b.envList()
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	began := time.Now()
	err := c.Run()
	b.clock.Lock()
	b.gates, b.spent = b.gates+1, b.spent+time.Since(began)
	b.clock.Unlock()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			b.t.Fatalf("gate %v failed to run: %v", args, err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func (b *envBox) ledgerEvents(kind string) []map[string]any {
	b.t.Helper()
	raw, _ := os.ReadFile(b.ledger)
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) == nil && (kind == "" || ev["kind"] == kind) {
			out = append(out, ev)
		}
	}
	return out
}

func (b *envBox) installMockGH() (binDir, logFile string) {
	b.t.Helper()
	binDir = filepath.Join(b.tmp, "mock-bin")
	_ = os.MkdirAll(binDir, 0o755)
	dst := filepath.Join(binDir, "gh"+exeExt)
	raw, err := os.ReadFile(testStepBin)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o755); err != nil {
		b.t.Fatal(err)
	}
	logFile = filepath.Join(binDir, "gh-calls.log")
	b.env["PATH"] = binDir + string(os.PathListSeparator) + b.env["PATH"]
	return binDir, logFile
}

// held is a file the test step `hold` waits on, made now and removed when the test ends however it ends; the test
// removes it itself to let the step go.
func (b *envBox) held(path string) string {
	b.t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { letGo(b.t, path) })
	return path
}

// letGo removes the file a held step waits for. Its error was dropped, and one delete Windows refused held the Dell's suite for
// 16 minutes (25 December 2026).
func letGo(t testing.TB, path string) {
	t.Helper()
	if err := removeShared(path, 10*time.Second, os.Remove); err != nil {
		t.Fatal(err)
	}
}

// removeShared removes a file, and tries again only while Windows says another process has it: a sharing violation (32), a locked
// part (33), or access denied (5), which it also says of a file that is being removed. A file that is not there is removed.
func removeShared(path string, within time.Duration, remove func(string) error) error {
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		err := remove(path)
		var code syscall.Errno
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		} else if !errors.As(err, &code) || !slices.Contains([]syscall.Errno{5, 32, 33}, code) {
			return fmt.Errorf("%s could not be removed: %w", path, err)
		} else if !time.Now().Before(end) {
			return fmt.Errorf("%s was still held after %s: %w", path, within, err)
		}
	}
}

func TestAHeldFileIsLetGoOrItsErrorIsSaid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hold")
	for _, c := range []struct {
		what   string
		within time.Duration
		said   []error // what each try is told; the last is repeated
		tries  int
		want   error
	}{
		{"held for two tries", time.Hour, []error{syscall.Errno(32), syscall.Errno(33), nil}, 3, nil},
		{"held past the limit", 0, []error{syscall.Errno(32)}, 1, syscall.Errno(32)},
		{"already gone", 0, []error{os.ErrNotExist}, 1, nil},
		{"another error", time.Hour, []error{os.ErrInvalid}, 1, os.ErrInvalid},
	} {
		tries := 0
		err := removeShared(path, c.within, func(asked string) error {
			tries++
			if said := c.said[min(tries, len(c.said))-1]; said != nil {
				return &os.PathError{Op: "remove", Path: asked, Err: said}
			}
			return nil
		})
		if tries != c.tries || !errors.Is(err, c.want) || (err != nil && !strings.Contains(err.Error(), path)) {
			t.Errorf("%s: %d tries, %v; want %d, %v", c.what, tries, err, c.tries, c.want)
		}
	}
}

// standardProgram is a program run as the second program gate-standard was, with the repository as its one
// argument: the gate's own `gate standard`, which took its place.
func standardProgram(t testing.TB, dir string) string {
	t.Helper()
	out, text := filepath.Join(dir, "gate-standard"), "#!/bin/sh\nexec \""+gateBin+"\" standard \"$@\"\n"
	if exeExt != "" {
		out, text = out+".cmd", "@\""+gateBin+"\" standard %*\r\n"
	}
	if err := os.WriteFile(out, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return out
}

func q(s string) string { return fmt.Sprintf("%q", s) }

func either[T any](first bool, a, b T) T {
	if first {
		return a
	}
	return b
}

func stepCmd(args ...string) string {
	parts := []string{q(testStepBin)}
	for _, a := range args {
		parts = append(parts, q(a))
	}
	return strings.Join(parts, " ")
}
