package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Reviewer 7650614004 (5) and the owner's review of 12 December: setup and Class A run under the request's one
// deadline. A setup step that would start after it is not started; a check is given only what is left.
func TestSetupAndClassAAreHeldToTheRequestsDeadline(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "hi\n")
	sha := r.commit()
	ran := filepath.Join(t.TempDir(), "ran")
	steps := []Step{{Cmd: "echo one > " + filepath.ToSlash(ran)}, {Cmd: "echo two > " + filepath.ToSlash(ran)}}
	left := []float64{30, 0} // the second step finds the deadline passed
	calls := 0
	report, ok := setupRun(r.dir, sha, steps, r.dir, t.TempDir(), stepEnv(nil), t.TempDir(), func() float64 {
		calls++
		return left[min(calls-1, 1)]
	}, "checks", Context{}, nil, nil)
	if ok || len(report) != 2 || report[1]["reason"] != "over-deadline" {
		t.Fatalf("setup past its deadline: ok=%v %v", ok, report)
	}
	if !strings.Contains(readText(ran), "one") {
		t.Fatal("the first setup step did not run")
	}
	// A check with an hour of its own and one second of the request left is ended at that second.
	sleep := "sleep 5"
	if runtime.GOOS == "windows" {
		sleep = "ping -n 6 127.0.0.1 > NUL"
	}
	item := &planItem{check: &Check{ID: "slow", Cmd: sleep, TimeoutS: 3600}, mode: "whole"}
	if got := runCheck(t.TempDir(), item, t.TempDir(), stepEnv(nil), now()+1); !got.timedOut {
		t.Fatalf("a check outlived its request's deadline: %+v", got)
	}
}

// The owner's review of 12 December (4) and IF-1: CI qualifies the whole repository, and is started only where the
// gate can verify that the repository is public.
func TestCIIsRefusedForAPartOrAnUnverifiableOrigin(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	pinTestFloor(t)
	r.write(configFile, `{"ci":{"workflow":"ci.yml"},"checks":[`+standardCheck+`,{"id":"ok","cmd":"echo ok"}],"workspaces":[{"id":"main","dir":".","b":["echo b"]}]}`)
	const workflow = "on:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n      expected_tree:\n      request_id:\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n"
	const direct = "run-name: ci ${{ inputs.request_id }}\n"
	r.write(".github/workflows/ci.yml", direct+strings.Replace(workflow, "      request_id:\n", "", 1))
	if why := ciStartable(r.dir, r.commit()); !strings.Contains(why, "the input request_id") {
		t.Fatalf("a display name cannot supply a missing dispatch input: %q", why)
	}
	for _, misplaced := range []string{
		"    metadata:\n      request_id:",
		"  workflow_call:\n    inputs:\n      request_id:",
		"env:\n  build:\n    vars:\n      request_id:",
		"        request_id:",
		"      # request_id:",
	} {
		r.write(".github/workflows/ci.yml", direct+strings.Replace(workflow, "      request_id:", misplaced, 1))
		if why := ciStartable(r.dir, r.commit()); !strings.Contains(why, "the input request_id") {
			t.Fatalf("misplaced input %q: %q", misplaced, why)
		}
	}
	for _, title := range []string{"", "run-name: ci # ${{ inputs.request_id }}\n", "run-name: ci ${{ inputs.request_idx }}\n", "# run-name: ci ${{ inputs.request_id }}\n"} {
		r.write(".github/workflows/ci.yml", title+workflow)
		if why := ciStartable(r.dir, r.commit()); !strings.Contains(why, "run-name") {
			t.Fatalf("a run RightKit could never find by its name was startable (title %q): %q", title, why)
		}
	}
	var sha string
	for _, title := range []string{"run-name: rightkit-shared-ci ${{ inputs.request_id || github.event_name }}\n", direct,
		"run-name: Gate qualification of ${{ inputs.expected_sha }} (request ${{ inputs.request_id }})\n"} {
		r.write(".github/workflows/ci.yml", title+workflow)
		sha = r.commit()
		if why := ciStartable(r.dir, sha); !strings.Contains(why, "GitHub repository") {
			t.Fatalf("workflow with title %q should reach origin check: %q", title, why)
		}
	}
	if got := ciRefused(r.dir, sha, []string{"main"}); got == nil || !strings.Contains(str(got, "error"), "whole repository") {
		t.Fatalf("a request for one workspace was sent to CI: %v", got)
	}
	if rec := ciDispatch(r.dir, sha, "", []string{"main"}, now()+600); rec.Status != "refused" {
		t.Fatalf("a dispatch for one workspace: %+v", rec)
	}
	if rec := ciDispatch(r.dir, sha, "", nil, now()+600); rec.Status != "refused" || !strings.Contains(rec.Reason, "public") {
		t.Fatalf("a dispatch with no GitHub origin: %+v", rec)
	}
}

// Reviewer 7650614004 (2): a workspace below its Cargo workspace's root is guarded by that root, not skipped.
func TestAWorkspaceBelowItsCargoRootIsGuarded(t *testing.T) {
	r := newRepo(t)
	r.write("Cargo.lock", "# root\n")
	r.write("crates/app/src.txt", "x\n")
	sha := r.commit()
	src := t.TempDir()
	if roots := cargoRoots(r.dir, sha, src, "crates/app"); len(roots) != 1 || roots[0] != src {
		t.Fatalf("roots of a nested workspace: %v", roots)
	}
	r.write("crates/app/Cargo.lock", "# the app's own\n") // reviewer 7655098027: its own lock does not hide the root
	sha = r.commit()
	if roots := cargoRoots(r.dir, sha, src, "crates/app"); len(roots) != 2 {
		t.Fatalf("a nested workspace with its own lock: %v", roots)
	}
	if roots := cargoRoots(r.dir, sha, src, "."); len(roots) != 2 {
		t.Fatalf("roots at the top: %v", roots)
	}
}

// Reviewer 7650614004 (1): the work already queued or running counts toward a new request's estimate, since one
// compile runs at a time.
func TestQueuedWorkCountsTowardANewRequestsEstimate(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	if total, jobs, untimed := queuedSeconds(); total != 0 || jobs != 0 || untimed != 0 {
		t.Fatal("an empty queue has work in it")
	}
	_ = writeJSON(p("queue", "a.json"), M{"id": "a", "estimate": 600})
	_ = os.MkdirAll(p("state", "running"), 0o755)
	_ = writeJSON(p("state", "running", "b.json"), M{})
	_ = writeJSON(p("jobs", "b", "job.json"), M{"id": "b", "estimate": 300})
	if got, jobs, untimed := queuedSeconds(); got != 900 || jobs != 2 || untimed != 0 {
		t.Fatalf("queued and running work: %v s in %d jobs, want 900 in 2", got, jobs)
	}
	// Never-timed work counts at all its request has left, queued or running (G16, Gate boss, 12 December).
	_ = writeJSON(p("queue", "c.json"), M{"id": "c", "estimate": 0, "never_timed": true, "deadline": now() + 3000})
	if got, jobs, untimed := queuedSeconds(); got < 3890 || got > 3900 || jobs != 3 || untimed != 1 {
		t.Fatalf("with never-timed work queued: %v s in %d jobs (%d untimed), want about 3900 in 3 (1)", got, jobs, untimed)
	}
}

// Reviewer 7650614004 (5) and Revision 3 §3: the build folder is trimmed, but only of packages Cargo is on record as
// not building or reusing in N days; a package with no record, however old its files, is kept.
func TestTrimTakesOnlyUnitsOnRecordAsUnused(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	unit := func(name string) string {
		dir := filepath.Join(buildDir(), "release", "build", name, "0123")
		_ = os.MkdirAll(dir, 0o755)
		return dir
	}
	stale, used, unknown := unit("stale"), unit("used"), unit("unknown")
	noteUse(cargoSeen{fresh: map[string]bool{"used v1.0.0": true}, compiled: []string{"stale v0.1.0"}})
	_ = writeJSON(unitUseFile("stale"), M{"name": "stale", "at": now() - 30*86400})
	if code := cmdTrim([]string{"--days", "14"}); code != 0 {
		t.Fatalf("trim: %d", code)
	}
	if exists(stale) || !exists(used) || !exists(unknown) {
		t.Fatalf("trim took the wrong units: stale %v, used %v, unknown %v", exists(stale), exists(used), exists(unknown))
	}
	if exists(unitUseFile("stale")) {
		t.Fatal("the record of a trimmed package stayed")
	}
}

// The owner, 12 December: an app never chooses Cargo's folders. A committed .cargo/config(.toml) that sets them,
// the job count or the compiler wrapper, directly or through [env], is refused before anything is scheduled.
func TestAnAppThatChoosesCargosFoldersIsRefusedBeforeScheduling(t *testing.T) {
	for config, refused := range map[string]bool{
		"[build]\ntarget-dir = \"out\"\n":                 true,
		"[build]\nbuild-dir = \"{cargo-cache-home}/b\"\n": true,
		"[build]\njobs = 4\n":                             true,
		"[env]\nCARGO_TARGET_DIR = \"x\"\n":               true,
		"[env]\nCARGO_BUILD_BUILD_DIR = \"x\"\n":          true,
		"[build]\nrustflags = [\"-Dwarnings\"]\n":         false,
		"# build-dir = \"x\"\n[net]\noffline = true\n":    false,
	} {
		r := newRepo(t)
		r.write("app/.cargo/config.toml", config)
		sha := r.commit()
		if err := cargoOverrides(r.dir, sha); (err != nil) != refused {
			t.Errorf("%q: %v", config, err)
		}
	}
}

// pinTestFloor pins this test program as the machine's standard check, as an installed gate's floor.json would.
func pinTestFloor(t *testing.T) {
	t.Helper()
	exe, _ := os.Executable()
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	_ = writeJSON(p("floor.json"), M{"cmd": []string{exe}, "sha256": []string{sha256Hex(raw)}})
}

const standardCheck = `{"id": "standard", "standard": true}`

// The floor's files (a generator's import closure and its policy, agreed with RightKit 12 December) are pinned as
// its words are: each re-hashed on every request, a changed one refused before anything runs, in the cache key.
func TestTheFloorsFilesArePinnedAndAChangedOneIsNotAdmitted(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	exe, _ := os.Executable()
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(policy, []byte(`{"rule": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	floor := func(files M) {
		_ = writeJSON(p("floor.json"), M{"cmd": []string{exe}, "sha256": []string{sha256Hex(raw)}, "files": files})
	}
	cfgWith := func() (*Config, error) {
		cfg := &Config{Checks: []Check{{ID: "standard", Standard: true}}}
		return cfg, applyFloor(cfg)
	}
	floor(M{"policy.json": sha256Hex([]byte(`{"rule": 1}`))})
	if _, err := cfgWith(); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("a relative pinned file: %v", err)
	}
	floor(M{policy: "abc"})
	if _, err := cfgWith(); err == nil {
		t.Fatal("a pinned file without a SHA-256 was taken")
	}
	floor(M{policy: sha256Hex([]byte(`{"rule": 1}`))})
	cfg, err := cfgWith()
	if err != nil || fmt.Sprint(cfg.Checks[0].Pins) != fmt.Sprint([]string{exe, sha256Hex(raw), policy, sha256Hex([]byte(`{"rule": 1}`))}) {
		t.Fatalf("the floor's pins: %v %v", cfg.Checks[0].Pins, err)
	}
	if err := os.WriteFile(policy, []byte(`{"rule": 2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	why, adm, err := standardAdmission(t.TempDir(), "0", cfg, "r", t.TempDir(), now()+60)
	if err != nil || adm != nil || !strings.Contains(why, "not-admitted") || !strings.Contains(why, policy) {
		t.Fatalf("a changed pinned file: %q %v %v", why, adm, err)
	}
}

// G16 (reviewer O24): a check that waits for a place while every place is taken stops waiting at its request's
// deadline, and is given no place and no time after it.
func TestASlotWaitEndsAtTheDeadline(t *testing.T) {
	slotMu.Lock()
	held := slotActive
	slotActive = budgetNow() // every place taken, past the deadline
	slotMu.Unlock()
	defer func() { slotMu.Lock(); slotActive = held; slotMu.Unlock() }()
	began := now()
	if takeSlot(began + 0.3) {
		t.Fatal("a place was given while all were taken")
	}
	if waited := now() - began; waited < 0.3 || waited > 2 {
		t.Fatalf("the wait ended after %.2f s, not at its deadline", waited)
	}
	if takeSlot(now() - 1) {
		t.Fatal("a request past its deadline was given a place")
	}
}

// Reviewer O24: a Cargo configuration's folder, job and compiler keys are found in every form TOML writes them.
func TestCargoConfigurationKeysAreReadInEveryTOMLForm(t *testing.T) {
	for _, text := range []string{
		"[build]\ntarget-dir = \"x\"",
		"[ build ]\n\"target-dir\" = 'x'",
		"build.target-dir = \"x\"",
		"build . \"build-dir\" = \"x\"",
		"build = { jobs = 64 }",
		"build = { rustflags = [\"a\", \"b\"], rustc-wrapper = \"w\" }",
		"[env]\nCARGO_TARGET_DIR = { value = \"x\", relative = true }",
		"env = { CARGO_HOME = \"h\" }",
		"env.RUSTUP_TOOLCHAIN = \"nightly\"",
		// reviewer 7659011894: a # or a bracket inside a quoted value is not a comment or nesting
		"build = { rustflags = \"-C link-arg=#x\", target-dir = \"t\" }",
		"build = { rustflags = [\"]\", \"{\"], jobs = 2 }",
		"build = { linker = 'a}b', rustc-wrapper = \"w\" }",
		"[build]\nrustflags = \"a#b\" \ntarget-dir = \"t\" # a comment",
	} {
		keys := strings.Join(cargoKeys(text), " ")
		if !strings.Contains(" "+keys+" ", " build.target-dir ") && !strings.Contains(keys, "build.build-dir") && !strings.Contains(keys, "build.jobs") &&
			!strings.Contains(keys, "build.rustc-wrapper") && !strings.Contains(keys, "env.CARGO_TARGET_DIR") && !strings.Contains(keys, "env.CARGO_HOME") &&
			!strings.Contains(keys, "env.RUSTUP_TOOLCHAIN") {
			t.Errorf("%q: keys %q name no override", text, keys)
		}
	}
	if keys := cargoKeys("[build]\nrustflags = [\"-C\", \"target-dir\"]\n[target.x]\nlinker = \"l\""); strings.Contains(strings.Join(keys, " "), "target-dir") {
		t.Errorf("a value was read as a key: %q", keys)
	}
	if keys := cargoKeys("[env]\nX = \"\"\"\nCARGO_HOME = \"h\"\n\"\"\""); fmt.Sprint(keys) != "[?]" {
		t.Errorf("a multi-line string was read: %q", keys)
	}
}

// Go, as Cargo (Adrian, 12 December: tests and QA in Go): the caches and share are the gate's. A step that
// chooses them, cleans them or writes Go's settings is refused; a plain go test or go vet is not.
func TestAGoStepDoesNotChooseOrCleanTheMachinesGoCaches(t *testing.T) {
	for cmd, refused := range map[string]bool{
		"go test ./...": false, "go vet ./...": false, "go build -o out/app ./cmd/app": false, "go test -run TestX -count=1 ./pkg": false,
		"GOCACHE=/tmp/x go test ./...": true, "GOFLAGS=-p=64 go build ./...": true, "GOTOOLCHAIN=go1.99 go test ./...": true,
		"go clean -cache": true, "go clean -modcache": true, "go clean -testcache": true, "go env -w GOFLAGS=-p=1": true,
		"go test -p 64 ./...": true, "go test -parallel=32 ./...": true, "go build -toolexec=x ./...": true,
		"sh -c \"go clean -cache\"": true, "go test ./... && go clean -cache": true, "go clean ./...": false,
		"go -C sub clean -cache": true, "go -C=sub clean -modcache": true, "go -C sub env -w GOFLAGS=x": true, "go -C sub test -p 8 ./...": true,
		"go -C sub test ./...": false, "go -C=sub vet ./...": false,
	} {
		if why := cargoPolicy(cmd); (why != "") != refused {
			t.Errorf("%q: refused %v (%q), want %v", cmd, why != "", why, refused)
		}
	}
	t.Setenv("GATE_HOME", t.TempDir()) // a home of the test's own: no stand-in installed in it
	ensureHome()
	env := Env{}.with(goEnv("4")...)
	if env["GOFLAGS"] != "-p=4 -parallel=4 -toolexec="+gotoolInstalled() || env["GOTOOLCHAIN"] != "local" || env["GOCACHE"] != p("go-build") || env["GOMODCACHE"] != p("go-mod") {
		t.Fatalf("the Go environment the gate gives with no stand-in: %v", env)
	}
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOFLAGS", "GOTOOLCHAIN", "GOENV"} {
		if !ownEnv[name] {
			t.Errorf("%s is taken from the caller", name)
		}
	}
}

// A Go workspace (agreed with RightKit, 13 December) pins its toolchain exactly; a kind that is neither cargo nor
// go, or a toolchain on a workspace that is not Go, is refused.
func TestAGoWorkspacePinsItsToolchainExactly(t *testing.T) {
	for ws, ok := range map[string]bool{
		`{"id": "w", "dir": "qa/go", "kind": "go", "toolchain": "go1.24.4", "tests": ["go test ./gateoutput"]}`: true,
		`{"id": "w", "dir": "qa/go", "kind": "go", "toolchain": "go1.24", "tests": ["go test ./..."]}`:          false,
		`{"id": "w", "dir": "qa/go", "kind": "go", "tests": ["go test ./..."]}`:                                 false,
		`{"id": "w", "dir": "qa/go", "kind": "python", "b": ["x"]}`:                                             false,
		`{"id": "w", "dir": "app", "toolchain": "go1.24.4", "b": ["cargo check --release"]}`:                    false,
		`{"id": "w", "dir": "app", "kind": "cargo", "b": ["cargo check --release"]}`:                            true,
	} {
		_, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+ws+`]}`, "gate.json")
		if (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", ws, err, ok)
		}
	}
}

// leaseFor makes GATE_LEASE name a lease of this kind for the test: "" none; "check" or "compile", live and bound to
// this process's tree; "stale", named but gone; "foreign", a check lease bound to a process this one is not inside.
func leaseFor(t *testing.T, kind string) {
	t.Helper()
	name := randomHex(16)
	t.Setenv("GATE_LEASE", either(kind == "", "", name))
	root := os.Getpid()
	switch kind {
	case "", "stale":
		return
	case "foreign":
		kind, root = "check", 2147480000 // no process: this one is inside no such tree
	}
	if err := writeJSON(p("leases", name), M{"job": "t", "stage": kind, "ops": []string{kind}, "root": root,
		"root_started": strconv.FormatInt(started(root), 10)}); err != nil {
		t.Fatal(err)
	}
}

// Go's one door (gate-gotool, -toolexec), Gate boss 13 December: a compile or link is let through under a running
// step's compile lease. Preflight's check lease, no lease, a stale lease, or a foreign process's lease permit
// only version questions and tools that do not build. The lane variable proves nothing.
func TestGoToolsCompileAndLinkOnlyUnderALease(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GATE_LANE", "check") // claimed by every case: it is not proof of Class A
	ensureHome()
	tool := func(name string) string { return filepath.Join(t.TempDir(), name) } // never there: let through fails at exec
	refusals := func() int {
		raw, _ := os.ReadFile(p("logs", "refused.log"))
		return strings.Count(string(raw), "without a lease")
	}
	for _, c := range []struct {
		lease, tool string
		args        []string
		refused     bool
	}{
		{"", "link", []string{"-o", "selfcheck.exe"}, true},
		{"", "compile", []string{"-p", "main"}, true},
		{"", "compile", []string{"-V=full"}, false},
		{"", "vet", []string{"cfg.json"}, false},
		{"check", "compile", []string{"-p", "main"}, true},
		{"check", "link", []string{"-o", "selfcheck.exe"}, true}, // even a helper must be prebuilt
		{"check", "link", []string{"-o", "pkg.test.exe"}, true},  // a test binary: never under a check lease
		{"stale", "compile", []string{"-p", "main"}, true},
		{"foreign", "compile", []string{"-p", "main"}, true}, // a copied lease name, outside the check's tree
		{"foreign", "link", []string{"-o", "selfcheck.exe"}, true},
		{"compile", "link", []string{"-o", "x"}, false}, // a build step's lease
	} {
		leaseFor(t, c.lease)
		before := refusals()
		gotoolMain(append([]string{tool(c.tool)}, c.args...))
		if got := refusals() > before; got != c.refused {
			t.Errorf("go %s %v with lease %q: refused %v, want %v", c.tool, c.args, c.lease, got, c.refused)
		}
	}
}

// Reviewer 7660580379: a Go workspace's job starts only with Go's door in place. Missing, or on a path GOFLAGS
// cannot carry, the job is refused before anything runs; installed, GOFLAGS names it and the pinned toolchain is
// asked, within the request's time and never after it.
func TestAGoJobStartsOnlyWithGosStandInInPlace(t *testing.T) {
	ws := &Workspace{ID: "w", Kind: "go", Toolchain: "go1.0.0"} // no machine has it: the question is reached, and fails
	for _, c := range []struct {
		home, want string
		install    bool
		left       float64
	}{
		{t.TempDir(), "this machine's go is", false, 60}, // G20: Go QA needs no stand-in, only the pinned go
		{t.TempDir(), "this machine's go is", true, 60},
		{t.TempDir(), "deadline has passed", true, 0},
	} {
		t.Setenv("GATE_HOME", c.home)
		ensureHome()
		if c.install {
			_ = os.MkdirAll(filepath.Dir(gotoolInstalled()), 0o755)
			_ = os.WriteFile(gotoolInstalled(), []byte("stand-in"), 0o755)
		}
		env := Env{"PATH": os.Getenv("PATH")}.with(goEnv("2")...)
		if named := strings.Contains(env["GOFLAGS"], "-toolexec="); !named {
			t.Errorf("%s: GOFLAGS names the stand-in %v, usable %q", c.home, named, gotoolUsable())
		}
		if why := goReady(ws, c.home, env, c.left); !strings.Contains(why, c.want) {
			t.Errorf("%s (installed %v, %v s left): %q, want %q", c.home, c.install, c.left, why, c.want)
		}
	}
}

// The owner's four-route contract supersedes the earlier checker-compilation exception:
// preflight starts prebuilt checks and never compiles or links even a helper program.
func TestAClassACheckRunsGoProgramsButBuildsAndTestsNothing(t *testing.T) {
	for cmd, refused := range map[string]bool{"go run -buildvcs=false ./selfcheck": false, "go vet ./...": false, "gofmt -l .": false,
		"go test ./...": true, "go -C sub build ./cmd": true, "x=1 go install ./...": true, "go vet ./... && go test ./pkg": true,
		"go clean -cache": true, "cargo clippy --all-targets": false} {
		if why, _ := checkGoPolicy(cmd); (why != "") != refused {
			t.Errorf("check %q: refused %v (%q), want %v", cmd, why != "", why, refused)
		}
	}
	for cmd, runs := range map[string]bool{"go run -buildvcs=false ./selfcheck": true, "gofmt -l .": true, "X=1 go vet ./...": true,
		"cargo fmt --check": false, "echo go": false, "node lint.mjs && go vet ./...": true} { // reviewer 7662564854: the root gate.json's check
		if _, got := checkGoPolicy(cmd); got != runs {
			t.Errorf("check %q runs Go %v, want %v", cmd, got, runs)
		}
	}
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GATE_LANE", "check")
	ensureHome()
	leaseFor(t, "check") // as Class A runs a check: its own lease, bound to its tree
	missing := filepath.Join(t.TempDir(), "link")
	refused := func() bool {
		raw, _ := os.ReadFile(p("logs", "refused.log"))
		return strings.Contains(string(raw), "without a lease")
	}
	for _, output := range []string{"$WORK/b001/exe/selfcheck.exe", "$WORK/b001/pkg.test.exe"} {
		remove(p("logs", "refused.log"))
		if code := gotoolMain([]string{missing, "-o", output, "a.o"}); code != 1 || !refused() {
			t.Fatalf("preflight linked %s without compile authority: exit %d", output, code)
		}
	}
}

// Inputs (agreed with RightKit, 13 December): a Go workspace names another workspace's declared output, its {exe}
// suffix expanded as the producer's is; anything else (no such output, a producer with inputs of its own, itself,
// a workspace that is not Go, a malformed entry) is refused before anything runs.
func TestAWorkspacesInputsAreOutputsAnotherDeclares(t *testing.T) {
	hosts := `{"id": "qa-hosts", "dir": "qa/hosts", "b": ["cargo build --release"], "package": [{"cmd": "x", "outputs": ["release/host{exe}"]}]}`
	goWS := func(inputs string) string {
		return `{"id": "qa-go", "dir": "qa/go", "kind": "go", "toolchain": "go1.27.5", "inputs": ` + inputs +
			`, "tests": ["go test ./a"]}`
	}
	twice := `{"id": "qa-hosts", "dir": "qa/hosts", "b": [{"cmd": "x", "outputs": ["release/host{exe}"]}], "package": [{"cmd": "x", "outputs": ["release/host{exe}"]}]}`
	if _, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+twice+`, `+goWS(`[{"workspace": "qa-hosts", "output": "release/host{exe}"}]`)+`]}`, "gate.json"); err == nil || !strings.Contains(err.Error(), "declared by 2") {
		t.Errorf("an input two of its producer's steps declare: %v", err)
	}
	for ws, ok := range map[string]bool{
		goWS(`[{"workspace": "qa-hosts", "output": "release/host{exe}"}]`):                                          true,
		goWS(`[{"workspace": "qa-hosts", "output": "release/host` + exeSuffix + `"}]`):                              true,
		goWS(`[{"workspace": "qa-hosts", "output": "release/other"}]`):                                              false,
		goWS(`[{"workspace": "nobody", "output": "x"}]`):                                                            false,
		goWS(`[{"workspace": "../qa-hosts", "output": "release/host{exe}"}]`):                                       false,
		goWS(`[{"workspace": "qa/hosts", "output": "release/host{exe}"}]`):                                          false,
		goWS(`[{"workspace": "qa-hosts", "output": "../escape"}]`):                                                  false,
		goWS(`[{"workspace": "qa-hosts", "output": "release/host{exe}", "path": "/x"}]`):                            false,
		`{"id": "w", "dir": "w", "b": ["x"], "inputs": [{"workspace": "qa-hosts", "output": "release/host{exe}"}]}`: false,
	} {
		_, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+hosts+`, `+ws+`]}`, "gate.json")
		if (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", ws, err, ok)
		}
	}
}

// A producer's job counts as pending only while it is queued or running, never from the history of jobs.
func TestAProducerIsPendingOnlyWhileQueuedOrRunning(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	job := M{"repo_key": "r", "workspace": "qa-hosts", "commit": "c"}
	writeJSON(p("jobs", "done", "job.json"), job)
	if jobPending("r", "qa-hosts", "c") {
		t.Fatal("a finished job was taken as pending")
	}
	writeJSON(p("queue", "q.json"), job)
	if !jobPending("r", "qa-hosts", "c") || jobPending("r", "qa-hosts", "other") {
		t.Fatal("a queued job of the producer was not, or another commit's was, taken as pending")
	}
	os.Remove(p("queue", "q.json"))
	writeJSON(p("jobs", "run", "job.json"), job)
	writeJSON(p("state", "running", "run.json"), M{})
	if !jobPending("r", "qa-hosts", "c") {
		t.Fatal("a running job of the producer was not taken as pending")
	}
}

// The independent Oracle on e1191cce: a lease names its process by id and start, so an id given again to another
// process once the step's ended is refused; a Go workspace's pass is keyed on the go and the stand-in it ran with,
// so a cached one never answers for another; an input is one stored file, never a folder read as "not stored".
func TestALeaseNamesItsProcessByStartAndGoByIdentity(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	name := randomHex(16)
	t.Setenv("GATE_LEASE", name)
	_ = writeJSON(p("leases", name), M{"job": "t", "stage": "check", "ops": []string{"check"}, "root": os.Getpid(), "root_started": "1"})
	if _, why := liveLease("check"); !inSession(os.Getpid()) && !strings.Contains(why, "has ended") {
		t.Fatalf("a lease whose process ended was taken by the process given its id: %q", why)
	}
	config, pipeline := readText("config.go"), readText("pipeline.go")
	if !strings.Contains(config, `ctx.Go = c.goIdentity(ws.Toolchain, where, env)`) || !strings.Contains(config, `fileDigest(gotoolInstalled())`) {
		t.Error("a Go workspace's key lost the go or the stand-in it ran with")
	}
	if !strings.Contains(pipeline, `is a folder or a link: an input is one file`) {
		t.Error("a folder input is no longer refused as one")
	}
}

// Gate boss, 13 December: RightKit's qa/journeys-go needs only qa/go of the same commit, which needs nothing, and so
// has no go.sum. Such a workspace is built; a replacement outside the commit, or any module not a folder of it
// without a go.sum, is refused before anything runs.
func TestAGoWorkspaceNeedingOnlyItsOwnCommitNeedsNoSum(t *testing.T) {
	r := newRepo(t)
	r.write("qa/go/go.mod", "module github.com/x/qa/go\n\ngo 1.24\n")
	r.write("qa/far/go.mod", "module github.com/x/far\n\ngo 1.24\n\nrequire golang.org/x/text v0.1.0\n")
	sha := r.commit()
	for mod, ok := range map[string]bool{
		"module j\n\ngo 1.24\n": true,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => ../../qa/go\n":                          true,
		"module j\n\nrequire (\n\tgithub.com/x/qa/go v0.0.0 // local\n)\n\nreplace (\n\tgithub.com/x/qa/go => ../../qa/go\n)\n": true,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n":                                                                       false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => ../../../outside\n":                     false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => /abs/qa/go\n":                           false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => ../../qa/none\n":                        false,
		"module j\n\nrequire github.com/x/far v0.0.0\n\nreplace github.com/x/far => ../../qa/far\n":                             false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => \"../../qa/go\"\n":                      false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => ..\\..\\qa\\go\n":                       false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go v0.0.0 => ../../qa/go\n":                   false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0\n\nreplace github.com/x/qa/go => C:/qa/go\n":                             false,
		"module j\n\nrequire x v0.0.0\n\nreplace (\n\tx => ../../qa/go\n\tx v1.0.0 => y v1.0.0\n)\n":                            false,
		"module j\n\nrequire github.com/x/qa/go v0.0.0 // \"a comment\"\n\nreplace github.com/x/qa/go => ../../qa/go\n":         true,
	} {
		if why := goLocalOnly(r.dir, sha, "app/j", mod); (why == "") != ok {
			t.Errorf("%q: %q, want accepted %v", mod, why, ok)
		}
	}
}

// The Oracle on c3f1a492: Go reads require( and replace( as a block; a replacement outside the commit is refused
// in that form too, go.sum or not.
func TestACompactGoBlockIsReadAsGoReadsIt(t *testing.T) {
	r := newRepo(t)
	r.write("qa/go/go.mod", "module github.com/x/qa/go\n")
	r.write("app/s/go.sum", "")
	sha := r.commit()
	for _, dir := range []string{"app/j", "app/s"} {
		if why := goLocalOnly(r.dir, sha, dir, "module j\n\nrequire(\n\tgithub.com/x/qa/go v0.0.0\n)\n\nreplace(\n\tgithub.com/x/qa/go => ../../../outside\n)\n"); !strings.Contains(why, "outside the commit") {
			t.Errorf("%s: a compact block's outside replacement: %q", dir, why)
		}
	}
	if why := goLocalOnly(r.dir, sha, "app/j", "module j\nrequire(\n\tgithub.com/x/qa/go v0.0.0\n)\nreplace(\n\tgithub.com/x/qa/go => ../../qa/go\n)\n"); why != "" {
		t.Errorf("a compact block of the commit's own folder: %q", why)
	}
	if why := goLocalOnly(r.dir, sha, "app/j", "module j\nrequire(github.com/x/qa/go v0.0.0)\n"); !strings.Contains(why, "more on its line") {
		t.Errorf("a block on one line was read one way: %q", why)
	}
}

// Mandate RR-04 (Pi's review of 64d95f0e): hosted CI keeps native timeout-minutes of 60 or less on every job, and
// the gate records the workflow's critical path by those limits; it runs no remote cancellation of its own.
func TestAWorkflowIsStartedOnlyWithNativeLimitsAndItsBoundIsKnown(t *testing.T) {
	const w = "jobs:\n  plan:\n    timeout-minutes: 4\n  build:\n    needs: [plan]\n    timeout-minutes: ${{ inputs.x && 20 || 60 }}\n  sum:\n    needs:\n      - build\n      - plan\n    timeout-minutes: 5 # minutes\n"
	if bound, why := workflowBound(w); why != "" || bound != 69 {
		t.Fatalf("the bound of plan 4, build 60, sum 5 in a chain: %d %q", bound, why)
	}
	for _, bad := range []string{"jobs:\n  a:\n    runs-on: x\n", "jobs:\n  a:\n    timeout-minutes: 61\n", "jobs: {}\n", "jobs:\n  a:\n    steps:\n      - timeout-minutes: 5\n"} {
		if _, why := workflowBound(bad); why == "" {
			t.Errorf("startable without native limits: %q", bad)
		}
	}
}

// G20 (Adrian, 13 December: "tests don't block compile and are supposed to run outside the comile limts"): a Go
// workspace is its tests alone, plain go test, run directly once Class A has passed, with Go's own caches.
func TestGoQAIsPlainGoTestRunDirectlyAfterClassA(t *testing.T) {
	for ws, ok := range map[string]bool{
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": ["go vet ./...", "go test ./..."]}`:               true,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": ["go vet -vettool=./link ./...", "go test ."]}`:   false,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": ["go vet -vettool ./cgo ./...", "go test ."]}`:    false,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": [{"cmd": "go test -count=1 ./a"}]}`:               true,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "b": ["go vet ./..."], "tests": ["go test ./..."]}`:        false,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": ["go test -c -o x.test ./a"]}`:                    false,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": ["go test -toolexec=x ./a"]}`:                     false,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "tests": ["make test"]}`:                                   false,
		`{"id": "q", "dir": "qa", "kind": "go", "toolchain": "go1.27.5", "setup": ["go mod download"], "tests": ["go test ./..."]}`: false,
	} {
		if _, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+ws+`]}`, "gate.json"); (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", ws, err, ok)
		}
	}
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatalf("go env GOVERSION: %v", err)
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("qa/go.mod", "module q\n\ngo 1.21\n")
	r.write("qa/pass/pass_test.go", "package pass\n\nimport \"testing\"\n\nfunc TestPass(t *testing.T) {}\n")
	r.write("qa/fail/fail_test.go", "package fail\n\nimport \"testing\"\n\nfunc TestFail(t *testing.T) { t.Fatal(\"fails\") }\n")
	sha := r.commit()
	ws := func(id, pkg string, inputs ...WorkspaceInput) *Workspace {
		return &Workspace{ID: id, Dir: "qa", Kind: "go", Toolchain: strings.TrimSpace(string(version)), Tests: []Step{{Cmd: "go test -count=1 " + pkg}}, Inputs: inputs}
	}
	cfg := &Config{Workspaces: []Workspace{{ID: "hosts", Dir: "hosts", B: []Step{{Cmd: "x", Outputs: []string{"host"}}}}}}
	if refused := goQA(r.dir, sha, cfg, "rk", []*Workspace{ws("ok", "./pass")}, now()+300, nil); len(refused) != 1 || !strings.Contains(str(refused[0], "reason"), "gate standin install") {
		t.Fatalf("Go QA without compiler guards was not refused: %v", refused)
	}
	if _, err := standinInstall(""); err != nil {
		t.Fatal(err)
	}
	got := goQA(r.dir, sha, cfg, "rk", []*Workspace{ws("ok", "./pass"), ws("bad", "./fail"), ws("needs", "./pass", WorkspaceInput{"hosts", "host"})}, now()+300, nil)
	if len(got) != 3 || got[0]["status"] != "pass" || got[1]["status"] != "fail" || got[2]["status"] != "fail" ||
		!strings.Contains(fmt.Sprint(got[2]["reason"]), "has not passed and been stored") {
		t.Fatalf("Go QA: %v", got)
	}
	if left, _ := filepath.Glob(p("builds", "rk", "goqa", "*")); len(left) != 0 {
		t.Errorf("Go QA left its copy behind: %v", left)
	}
	pipeline := readText("pipeline.go")
	if !strings.Contains(pipeline, "release()\n\tif len(goWanted) > 0 && stageIndex(to) > stageIndex(\"check\") {") {
		t.Error("Go QA runs holding the admission lock, or for --to check")
	}
}

func TestGoQARequiresTheRequestedProducersPass(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	ws := &Workspace{ID: "qa", Inputs: []WorkspaceInput{{"host", "bundle.bin"}}}
	queued := map[string]string{"host": "requested-job"}
	left := func() float64 { return 10 }
	if why := waitForGoInputs(ws, "rev", nil, left); why != "" {
		t.Fatal("a cached output goes straight to verification:", why)
	}
	if why := waitForGoInputs(ws, "rev", queued, func() float64 { return 0 }); !strings.Contains(why, "deadline") {
		t.Fatalf("expired request: %q", why)
	}
	for _, tc := range []struct {
		job, workspace, commit, status string
		ok                             bool
	}{
		{"other", "host", "rev", "pass", false},
		{"requested-job", "other", "rev", "pass", false},
		{"requested-job", "host", "other", "pass", false},
		{"requested-job", "host", "rev", "fail", false},
		{"requested-job", "host", "rev", "cancelled", false},
		{"requested-job", "host", "rev", "pass", true},
	} {
		if err := writeJSON(p("jobs", "requested-job", "result.json"), M{"job": tc.job, "workspace": tc.workspace, "commit": tc.commit, "status": tc.status}); err != nil {
			t.Fatal(err)
		}
		if why := waitForGoInputs(ws, "rev", queued, left); (why == "") != tc.ok {
			t.Errorf("%+v: %q", tc, why)
		}
	}
}

func TestGoQARequiresRunnableTests(t *testing.T) {
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	for _, tests := range []string{"", `, "tests":[]`, `, "tests":["go vet ./..."]`, `, "tests":["go vet ./...",{"cmd":"go test .","systems":["` + other + `"]}]`, `, "tests":[{"cmd":"go test .","systems":["` + other + `"]}]`} {
		if _, err := parseConfig(`{"checks":[`+standardCheck+`],"workspaces":[{"id":"qa","dir":"qa","kind":"go","toolchain":"go1.27.5"`+tests+`}]}`, "gate.json"); err == nil || !strings.Contains(err.Error(), "at least one test on this system") {
			t.Errorf("empty Go QA accepted: %s %v", tests, err)
		}
	}
}
