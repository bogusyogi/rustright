package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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

func TestMain(m *testing.M) {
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
	_ = os.Setenv("PATH", strings.Join(kept, string(os.PathListSeparator)))
	sweepLeftPrograms()
	binDir, err := os.MkdirTemp("", "gate-e2e-bins-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkdtemp:", err)
		os.Exit(2)
	}
	_ = os.WriteFile(filepath.Join(binDir, "owner"), []byte(strconv.Itoa(os.Getpid())), 0o644)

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
			cmdArgs = append(cmdArgs, filepath.Join("testdata", "teststep", "main.go"))
		}
		c := exec.Command("go", cmdArgs...)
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
		build(gateBin, srcDir)
		build(gateAltBin, srcDir, "-ldflags", "-X main.version=9.9.9")
		build(testStepBin, wd)
	}

	// os.Exit skips deferred calls: the programs are removed here, or every run leaves 13 MB behind (775 runs
	// had left about 10 GB on the cloud machine, 11 December 2026).
	code := m.Run()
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
	t              *testing.T
	tmp            string
	home           string
	cargoHome      string
	repo           string
	ledger         string
	bin            string
	buildDirectory string
	env            map[string]string
	procs          []*exec.Cmd
}

// The end-to-end tests run at once, as many as the machine has cores: each has a folder, a gate home, a Cargo
// home and services of its own, and shares nothing with another. A test runs alone only when it measures the
// machine itself: how many compiles or native tools run at once from one pool, which job starts first, or whether
// one job compiles while another is held. Another test's work would be inside that measurement. Real Cargo
// building tiny crates measures nothing of the machine: it counts what was compiled, which is the same however
// busy the machine is. (Until 11 December every test that wrote a Cargo command ran alone: 46 tests and three
// minutes of the suite one after another. GATE_E2E_ALONE=1 runs every test alone still.)
var alone = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range strings.Fields(`
		TestGoTimeoutAfterHost
		TestSampleTestsHoldUpNoOtherCompileAndTheTwoWorkspacesBuildAtOnce
		TestFive5WorkspacesCompileOneAtATimeInOneBuildFolder
		TestNativeAToolRunsOnABudgetOfOne TestNativeToolsOfTwoJobsTakeTurnsInTheOneLane
		TestOnceTwoFirstBuildsTakeTurnsAndTheSecondReusesTheFirst TestConsolidationTwoRealBuildsTakeTurnsInOneBuildFolder`) {
		names[name] = true
	}
	return names
}()

var atOnce sync.Map // the tests already told to run with the others

// runsAlone says whether a test is one of those that measure the machine.
func runsAlone(t *testing.T) bool {
	return alone[strings.SplitN(t.Name(), "/", 2)[0]] || os.Getenv("GATE_E2E_ALONE") != ""
}

// leftForS34 is the journeys the v0.6 migration left without their ground, each with why. They are skipped, by
// name, until S34 rewrites the suite as stage-contract journeys; a journey whose mechanism a slice deletes is
// deleted with it and is not listed here.
var leftForS34 = map[string]string{}

func init() {
	for why, names := range map[string]string{
		// S8: the gate runs its real standard on every commit, where these boxes pinned a test step that passed.
		"its fixture breaks a rule the standard keeps (P1/P2/P6/R1/B1/B2/W1), so the commit is refused in preflight": `
			TestAnnexLR19N2AnEqualCountOfRecompiledCratesWithTheWrongIdentityIsNamed
			TestConsolidationTwoRealBuildsTakeTurnsInOneBuildFolder
			TestFixesStepsDoNotInheritCompilerSettingsUnlessDeclared
			TestIdentityAChangedToolchainFileRunsTheStepsBelowItAgain
			TestL119ADebugBundleLinkBesideTheBinariesDoesNotRerunTheBuild
			TestL149ARealCargoResponseFileIsReadAndHeldToTheRules
			TestL150AnAllowedMissingToolchainRequestedAtOnceIsInstalledOnceAndNoStepInstallsOne
			TestL150AnInstallationCutShortIsRecoveredOnceUnderTheLockAndNoStepInstallsOne
			TestL153AnOffPolicyArgumentInsideAResponseFileIsRefusedWithItsOwnReason
			TestL153ARustdocLineLongerThanTheOSTakesReachesTheRealRustdocAsAResponseFileWithEveryArgument
			TestL193AnInterruptedInstallationIsRecoveredByExactlyOneInstallerUnderTheLock
			TestL193TwoConsumersOfOneMissingToolchainPinHaveExactlyOneInstaller
			TestL200TwelveLockChecksThatSkipResolutionAreRefusedAndTheResolvingOnesRun
			TestL31ANestedCargoWorkspaceIsBuiltFromItsFolderAndGuardedByItsRoot
			TestRebuildsABuildScriptNamingDotGitHeadByPathRebuildsOnlyOnANewCommit
			TestStandInACommentInADependencyRebuildsItsDependentsInAnIncrementalBuild
			TestStandInDebugInfoSplitOutOfTheBinariesDoesNotRerunTheBuild
			TestACompileGoesOnWhileAnotherRepositorysCargoTestRuns`,
		"it counts the checks, cache keys or git calls of a request, and the standard is now a row that reads the whole commit": `
			TestL196GitProcessStartsPerRequestDoNotGrowWithDeclaredInputsOrRepeats
			TestL94AStoreMadeUnderAnyEarlierKeySchemeIsASafeMissForChecksAndStepsAlike
			TestL94AStoreTheKeysNoLongerMatchIsASafeMissThatExplainsItself
			TestSetupRerunsOnlyWhenWhatItReadsChanges`,
		"it asserts the local-identity refusal of a second checkout of one package, which the member registry (S18) replaced by evicting its units once": `
			TestL131AReleaseProfileVerificationOfTheUnpackedPackageCompilesOnlyItsOwnUnit
			TestL194TheRepositoryAndTheHomeBelowALinkAreTheSameForEveryCaller`,
		"it builds an installed gate of an earlier commit, which wants the floor.json this gate no longer writes": `
			TestL1L99L178ACandidateParserQualifiesWhatTheInstalledGateRefusesAndTheInstalledGateIsLeftIntact`,
	} {
		for _, name := range strings.Fields(names) {
			leftForS34[name] = why
		}
	}
}

func newBox(t *testing.T) *envBox {
	if why := leftForS34[t.Name()]; why != "" {
		t.Skip("left for S34: " + why)
	}
	t.Helper()
	if _, told := atOnce.LoadOrStore(t.Name(), true); !told && !runsAlone(t) {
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
	// A test's gate has a home of its own, so it shares no compile budget with a gate installed on the machine:
	// on a machine with many cores each would take most of them (the Dell, 11 December: these tests beside a
	// Membrane build). A test's gate is held to about four compiles unless the test sets its own share or the
	// machine is small. GATE_E2E_FULL_BUDGET=1 gives the gate's own default back.
	if n := runtime.NumCPU(); n > 5 && os.Getenv("GATE_E2E_FULL_BUDGET") == "" {
		b.env["GATE_CORE_SHARE"] = fmt.Sprint(4.01 / float64(n))
	}
	// The tests' workspaces are tiny, and only a unit test is about memory: a workspace never measured
	// is taken to need 2% of the machine here, not a quarter, so a runner short of memory still runs two at once.
	b.env["GATE_UNKNOWN_MEMORY_SHARE"] = "0.02"
	// Nor about disk, except one: a test's gate refuses only below 256 MB free, not 5 GB (11 December: a full
	// run on a machine with 5 GB free had three tests refused by the floor).
	b.env["GATE_DISK_FLOOR_MB"] = "256"
	// Isolate from any live host Gate / Cargo configuration on the machine.
	for _, clear := range []string{
		"GATE_HOME", "GATE_OWNER_KEY", "GATE_OWNER_ONLY",
		"GATE_REFUSE_COLD", "GATE_ALLOW_COLD",
		"GATE_LEASE", "GATE_LANE", "GATE_TOKENS", "GATE_REFUSAL_WITNESS", "GATE_JOBS", "GATE_TARGET_DIR", "RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER",
	} {
		delete(b.env, clear)
	}
	b.env["GATE_HOME"] = b.home
	// The compile lane is the user account's (Revision 3, RR-03), found in its cache folder: a test's gate gets a
	// cache folder of its own, so independent fixture machines neither share package identities nor hold up an installed gate.
	b.env["LOCALAPPDATA"], b.env["XDG_CACHE_HOME"] = filepath.Join(tmp, "cache"), filepath.Join(tmp, "cache")
	if runtime.GOOS == "darwin" {
		if b.env["RUSTUP_HOME"] == "" {
			realHome, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			b.env["RUSTUP_HOME"] = filepath.Join(realHome, ".rustup")
		}
		b.env["HOME"] = filepath.Join(tmp, "user-home")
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
	// and has built before: each stage has a time on record, so no test's work is never-timed, which runs only
	// alone (G16); a test of a machine with no record takes them away (b.timed).
	for _, stage := range []string{"setup", "b", "build", "test", "package"} {
		b.timed(stage, 1)
	}

	b.git("init", "-q")
	b.git("config", "user.email", "e2e@orthic.local")
	b.git("config", "user.name", "E2E")
	b.git("config", "core.autocrlf", "false")
	b.git("config", "commit.gpgsign", "false") // a machine that signs every commit must not make a test wait on its signer
	b.git("config", "tag.gpgsign", "false")
	t.Cleanup(func() {
		b.stopServices()
		b.settle()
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

// settle waits, at the end of a test, for the runners it left to end: a runner is its own process, and one that
// is still writing its job's files makes the removal of the test's folder fail (macOS, 11 December: "directory
// not empty" after every assertion had passed). A record with no live runner is not waited for.
func (b *envBox) settle() {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		live := false
		for _, lane := range []string{"running", "testing"} {
			records, _ := filepath.Glob(filepath.Join(b.home, "state", lane, "*.json"))
			for _, record := range records {
				var st map[string]any
				if raw, err := os.ReadFile(record); err == nil && json.Unmarshal(raw, &st) == nil {
					pid, _ := st["runner_pid"].(float64)
					live = live || pidAlive(int(pid))
				}
			}
		}
		if !live {
			return
		}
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
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = b.envList()
	raw, err := c.CombinedOutput()
	if err != nil {
		b.t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, raw)
	}
	return strings.TrimSpace(string(raw))
}

func (b *envBox) write(rel, content string) {
	b.t.Helper()
	full := filepath.Join(b.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

// withStandard is a step list as a migrated app's is: its checks name the machine's standard check first, unless
// the test wrote its own marker or means a list without one (key "_no_standard").
func withStandard(cfg any) any {
	in, ok := cfg.(map[string]any)
	if !ok {
		return cfg
	}
	m := map[string]any{} // the test's own map is left as it is: it may change a check in it and write it again
	for k, v := range in {
		m[k] = v
	}
	if _, without := m["_no_standard"]; without {
		delete(m, "_no_standard")
		return m
	}
	raw, _ := json.Marshal(m["checks"])
	if strings.Contains(string(raw), `"standard":true`) {
		return m
	}
	checks := []any{map[string]any{"id": "standard", "standard": true}}
	if list := reflect.ValueOf(m["checks"]); list.Kind() == reflect.Slice {
		for i := 0; i < list.Len(); i++ {
			checks = append(checks, list.Index(i).Interface())
		}
	}
	m["checks"] = checks
	return m
}

func (b *envBox) writeConfig(cfg any) {
	b.t.Helper()
	raw, err := json.MarshalIndent(withStandard(cfg), "", "  ")
	if err != nil {
		b.t.Fatal(err)
	}
	b.write("gate.json", string(raw))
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

// sharedDir is a path in the account's shared folder, where the gate keeps the compile lane, the shared build folder and the
// member registry: os.UserCacheDir of the box's own environment, then "RustRight".
func (b *envBox) sharedDir(parts ...string) string {
	root := b.env["XDG_CACHE_HOME"]
	switch runtime.GOOS {
	case "darwin":
		root = filepath.Join(b.env["HOME"], "Library", "Caches")
	case "windows":
		root = b.env["LOCALAPPDATA"]
	}
	return filepath.Join(append([]string{root, "RustRight"}, parts...)...)
}

// The shared Cargo build folder: one for the account, never GATE_HOME.
func (b *envBox) buildDir() string { return b.sharedDir("cargo-build") }

func (b *envBox) gate(args ...string) (int, string, string) {
	return b.gateIn(b.repo, args...)
}

func (b *envBox) gateIn(dir string, args ...string) (int, string, string) {
	b.t.Helper()
	c := exec.Command(b.bin, args...)
	c.Dir = dir
	c.Env = b.envList()
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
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

// A concurrent fork can briefly hold a writable descriptor for a just-copied
// executable (L130). ETXTBSY means the OS never started the service.
func (b *envBox) launchService(svc string) {
	b.t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		c := exec.Command(b.bin, svc)
		c.Env = b.envList()
		err := c.Start()
		if err == nil {
			b.procs = append(b.procs, c)
			return
		}
		if !errors.Is(err, syscall.ETXTBSY) || time.Now().After(deadline) {
			b.t.Fatalf("start %s: %v", svc, err)
		}
		b.t.Logf("waiting for busy executable before starting %s: %v", svc, err)
		time.Sleep(25 * time.Millisecond)
	}
}

func (b *envBox) startServices() {
	b.t.Helper()
	for _, svc := range []string{"serve", "broker"} {
		b.launchService(svc)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		code, out, _ := b.gate("status", "--json")
		if code == 0 {
			var st map[string]any
			if json.Unmarshal([]byte(out), &st) == nil && st["gate"] == true && st["broker"] == true {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.t.Fatal("gate serve / broker did not become ready")
}

// startService starts one of the two services, for a test that needs a request taken while nothing builds.
func (b *envBox) startService(svc string) {
	b.t.Helper()
	b.launchService(svc)
	key := map[string]string{"serve": "gate", "broker": "broker"}[svc]
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var st map[string]any
		if code, out, _ := b.gate("status", "--json"); code == 0 && json.Unmarshal([]byte(out), &st) == nil && st[key] == true {
			return
		}
	}
	b.t.Fatalf("gate %s did not become ready", svc)
}

func (b *envBox) stopServices() {
	for _, p := range b.procs {
		if p.Process != nil {
			_ = p.Process.Kill()
			_, _ = p.Process.Wait()
		}
	}
	b.procs = nil
}

func (b *envBox) runJSON(to string, extra ...string) (int, map[string]any) {
	b.t.Helper()
	args := append([]string{"run", "--to", to, "--json"}, extra...)
	code, out, errOut := b.gate(args...)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		b.t.Fatalf("gate %v bad JSON (code %d): %v\nstdout: %s\nstderr: %s", args, code, err, out, errOut)
	}
	return code, m
}

func (b *envBox) ciJSON(to string, extra ...string) (int, map[string]any) {
	b.t.Helper()
	args := append([]string{"ci", b.repo, "--to", to, "--json"}, extra...)
	code, out, errOut := b.gate(args...)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		b.t.Fatalf("gate %v bad JSON (code %d): %v\nstdout: %s\nstderr: %s", args, code, err, out, errOut)
	}
	return code, m
}

func (b *envBox) waitJobs(reply map[string]any) (int, []map[string]any) {
	b.t.Helper()
	jobs, _ := reply["jobs"].([]any)
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.(map[string]any)["job"].(string))
	}
	if len(ids) == 0 {
		return 0, nil
	}
	args := append([]string{"wait"}, ids...)
	args = append(args, "--timeout", "120")
	begun := time.Now()
	code, out, errOut := b.gate(args...)
	var results []map[string]any
	for _, id := range ids {
		raw, err := os.ReadFile(filepath.Join(b.home, "jobs", id, "result.json"))
		if err != nil { // say where the job was when the wait gave up: queued, running which step, or gone
			_, status, statusErr := b.gate("status", id)
			_, qerr := os.Stat(filepath.Join(b.home, "queue", id+".json"))
			queued := qerr == nil
			b.t.Fatalf("no result for %s after %s: the wait exited %d (%s%s); queued=%v; gate status: %s%s",
				id, time.Since(begun).Round(time.Second), code, strings.TrimSpace(out), strings.TrimSpace(errOut), queued, status, statusErr)
		}
		var res map[string]any
		if err := json.Unmarshal(raw, &res); err != nil {
			b.t.Fatalf("corrupt result.json for %s: %v", id, err)
		}
		results = append(results, res)
	}
	return code, results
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
	b.t.Cleanup(func() { _ = os.Remove(path) })
	return path
}

// timed records seconds for a stage on this machine (ident ""), or for one step (ident: repo key/workspace/step),
// as the gate keeps the longest time it has seen; seconds below zero takes the record away.
func (b *envBox) timed(stage string, seconds float64, ident ...string) {
	b.t.Helper()
	key, _ := json.Marshal([]string{strings.TrimSuffix(stage+"/"+strings.Join(ident, ""), "/")})
	sum := sha256.Sum256(key)
	path := filepath.Join(b.home, "cache", "times", hex.EncodeToString(sum[:])+".json")
	if seconds < 0 {
		_ = os.Remove(path)
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"seconds": %g}`, seconds)), 0o644); err != nil {
		b.t.Fatal(err)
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

func stepCmd(args ...string) string {
	parts := []string{q(testStepBin)}
	for _, a := range args {
		parts = append(parts, q(a))
	}
	return strings.Join(parts, " ")
}

// everyCore is the gate's rule for a machine it may use every core of (cloud in util.go): a GitHub-hosted runner,
// or Linux that is not WSL. Elsewhere it keeps 80% (D41).
func everyCore() bool {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return os.Getenv("RUNNER_ENVIRONMENT") == "github-hosted"
	}
	raw, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return runtime.GOOS == "linux" && !strings.Contains(strings.ToLower(string(raw)), "microsoft")
}
