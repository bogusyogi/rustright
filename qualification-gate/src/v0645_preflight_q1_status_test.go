package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func captureCLIErr(t *testing.T, args ...string) (int, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	outDone := make(chan struct{})
	var errBuf bytes.Buffer
	errDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, rOut)
		close(outDone)
	}()
	go func() {
		_, _ = io.Copy(&errBuf, rErr)
		close(errDone)
	}()
	code := cliMain(args)
	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	<-outDone
	<-errDone
	_ = rOut.Close()
	_ = rErr.Close()
	leaveLane()
	if held != nil {
		held.leave()
		held = nil
	}
	return code, errBuf.String()
}

func TestQ1RustBranchSkipsUnwatchedBlobs(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()

	r := newRepo(t)
	r.write("package.json", q1Held)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	r.write("crates/c0/Cargo.toml", "[package]\nname = \"c0\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.write("crates/c0/src/lib.rs", "pub fn f0() -> usize { 0 }\n")
	r.write("crates/c1/Cargo.toml", "[package]\nname = \"c1\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.write("crates/c1/src/lib.rs", "pub fn f1() -> usize { 1 }\n")
	r.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"crates/c0\", \"crates/c1\"]\n\n[profile.release]\nstrip = \"symbols\"\n")
	baseLock := "version = 4\n\n[[package]]\nname = \"rightkit-qa\"\nversion = \"0.1.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n\n[[package]]\nname = \"c0\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"c1\"\nversion = \"0.1.0\"\n"
	r.write("Cargo.lock", baseLock)

	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}
	base := r.commit()
	reKey := regexp.MustCompile(`\[q1 ([0-9a-f]{16})\]$`)
	for _, line := range q1Lines(t, r, base) {
		if m := reKey.FindStringSubmatch(line); m != nil && !suiteLegacyBaseline[m[1]] {
			k := m[1]
			suiteLegacyBaseline[k] = true
			t.Cleanup(func() { delete(suiteLegacyBaseline, k) })
		}
	}
	r.git("update-ref", "refs/remotes/origin/main", base)
	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}
	if got := q1Lines(t, r, base); len(got) != 0 {
		t.Fatalf("grandfathered trunk should pass Q1, got %v", got)
	}

	// Build a 20-commit branch where every commit edits .rs files AND Cargo.lock (keptQ1File=true).
	midRSBlob := ""
	tip := base
	for i := 1; i <= 20; i++ {
		r.write("crates/c0/src/lib.rs", fmt.Sprintf("pub fn f0() -> usize { %d }\n", i))
		r.write("Cargo.lock", strings.Replace(baseLock, "name = \"c0\"\nversion = \"0.1.0\"", fmt.Sprintf("name = \"c0\"\nversion = \"0.1.%d\"", i), 1))
		tip = r.commit()
		if i == 10 {
			midRSBlob = strings.TrimSpace(r.git("rev-parse", tip+":crates/c0/src/lib.rs"))
		}
	}
	if midRSBlob == "" {
		t.Fatal("missing mid-branch .rs blob id")
	}

	blobTexts = sync.Map{}
	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}

	start := time.Now()
	kept := standardKept(r.dir, tip)
	elapsed := time.Since(start)
	const lockLine = "Q1 Cargo.lock: rightkit-qa retains a retired QA pin"
	const pkgPinLine = "Q1 package.json: @rightkit/qa retains a retired QA pin"
	const pkgRouteLine = "Q1 package.json calls a retired QA route"
	for _, want := range []string{lockLine, pkgPinLine, pkgRouteLine} {
		if !kept[want] {
			t.Fatalf("expected kept[%q] = true, got %v", want, kept)
		}
	}
	if _, loaded := blobTexts.Load(midRSBlob); loaded {
		t.Fatalf("intermediate unwatched .rs blob %s was read from git during Q1 history walk", midRSBlob)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("20-commit Rust+Cargo.lock standardKept took %v (want < 10s)", elapsed)
	}

	// Removing rightkit-qa mid-branch and restoring it must still drop lockLine while preserving package.json findings.
	cleanLock := strings.Replace(baseLock, "[[package]]\nname = \"rightkit-qa\"\nversion = \"0.1.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n\n", "", 1)
	r.write("Cargo.lock", cleanLock)
	r.commit()
	r.write("Cargo.lock", baseLock)
	restoredTip := r.commit()
	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}
	keptAfterDrop := standardKept(r.dir, restoredTip)
	if keptAfterDrop[lockLine] {
		t.Fatalf("restored Cargo.lock Q1 finding after mid-branch removal must not be kept: %v", keptAfterDrop)
	}
	if !keptAfterDrop[pkgPinLine] || !keptAfterDrop[pkgRouteLine] {
		t.Fatalf("untouched package.json Q1 findings should remain kept: %v", keptAfterDrop)
	}
}

func TestBuildPreflightHoldHelper(t *testing.T) {
	inFile, holdFile := os.Getenv("GATE_TEST_IN_FILE"), os.Getenv("GATE_TEST_HOLD_FILE")
	if inFile == "" {
		return
	}
	_ = os.WriteFile(inFile, []byte("ok"), 0o644)
	for isFile(holdFile) {
		time.Sleep(15 * time.Millisecond)
	}
	fmt.Println("fp-v1")
}

func TestBuildPreflightReportsRunningNotWaitingInFolderStatus(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()

	oldRepos := reposRoot
	reposRoot = "any"
	t.Cleanup(func() {
		reposRoot = oldRepos
		leaveLane()
		if held != nil {
			held.leave()
			held = nil
		}
	})

	tmp := t.TempDir()
	inPreflight := filepath.Join(tmp, "in-preflight")
	holdPreflight := filepath.Join(tmp, "hold-preflight")
	if err := os.WriteFile(holdPreflight, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(holdPreflight)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATE_TEST_IN_FILE", inPreflight)
	t.Setenv("GATE_TEST_HOLD_FILE", holdPreflight)
	fpCmd := fmt.Sprintf("\"%s\" -test.run=TestBuildPreflightHoldHelper", exe)

	r := newRepo(t)
	r.write("package.json", "{\"name\":\"status-probe\",\"version\":\"1.0.0\"}\n")
	r.write(".gate.toml", fmt.Sprintf("env = [\"GATE_TEST_IN_FILE\", \"GATE_TEST_HOLD_FILE\"]\nfingerprints = [%q]\n\n[workspace.app]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\".gate.toml\"]\nbuild = [\"git status --porcelain\"]\ntests = [\"git status --porcelain\"]\n", fpCmd))
	sha := r.commit()

	a, err := parseArgs([]string{r.dir, "--commit", sha, "--workspace", "app"}, []string{"commit", "workspace"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	run, err := beginRun(a)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := run.selected(a.val["workspace"], false)
	if err != nil {
		t.Fatal(err)
	}
	defer holdFolder("build", run.repo, run.sha).leave()
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		t.Fatal(err)
	}
	defer unclaim()

	type pfRes struct {
		pass bool
		err  error
	}
	done := make(chan pfRes, 1)
	go func() {
		pass, pfErr := run.preflightInTurn(false)
		done <- pfRes{pass: pass, err: pfErr}
	}()

	deadline := time.Now().Add(15 * time.Second)
	for !isFile(inPreflight) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !isFile(inPreflight) {
		_ = os.Remove(holdPreflight)
		res := <-done
		t.Fatalf("preflight never reached fingerprint probe (pass=%v err=%v)", res.pass, res.err)
	}

	runs, waiting := runsIn(r.dir)
	_ = os.Remove(holdPreflight)
	res := <-done
	if res.err != nil || !res.pass {
		t.Fatalf("preflightInTurn failed: pass=%v err=%v", res.pass, res.err)
	}
	if len(runs) != 1 || len(waiting) != 0 {
		t.Fatalf("during active Stage 1 preflight/planning, runsIn reported running=%d waiting=%d (falsely reported as waiting in line)", len(runs), len(waiting))
	}

	// Once Stage 1 finishes and before Stage 2 enters the folder, a build waiting on locks must report as waiting, not holding the folder.
	runsAfter, waitingAfter := runsIn(r.dir)
	if len(runsAfter) != 0 || len(waitingAfter) != 1 {
		t.Fatalf("after Stage 1 preflight returns, expected running=0 waiting=1, got running=%d waiting=%d", len(runsAfter), len(waitingAfter))
	}
}

func TestWorkspaceSpaceSeparatedArgsEmitClearDiagnosticAndRepeatableUsage(t *testing.T) {
	if strings.Contains(usage, "--workspace ID...") {
		t.Fatalf("usage still contains misleading '--workspace ID...' syntax:\n%s", usage)
	}
	if !strings.Contains(usage, "[--workspace ID]...") {
		t.Fatalf("usage missing repeatable '[--workspace ID]...' syntax:\n%s", usage)
	}

	r := newRepo(t)
	r.write("package.json", "{\"name\":\"cli-probe\",\"version\":\"1.0.0\"}\n")
	r.commit()

	code, errOut := captureCLIErr(t, "build", r.dir, "--workspace", "a", "b", "c")
	if code != exitUsage {
		t.Fatalf("expected exit %d, got %d (stderr: %s)", exitUsage, code, errOut)
	}
	if !strings.Contains(errOut, "each workspace needs its own --workspace flag") {
		t.Fatalf("missing clear diagnostic for space-separated workspace args, got:\n%s", errOut)
	}
	if !strings.Contains(errOut, "[--workspace ID]...") {
		t.Fatalf("usage line missing repeatable '[--workspace ID]...', got:\n%s", errOut)
	}
}
