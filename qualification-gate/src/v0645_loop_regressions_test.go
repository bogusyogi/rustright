package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func captureCLIJSON(t *testing.T, args ...string) (int, M) {
	t.Helper()
	oldStdout := os.Stdout
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wPipe
	outCh := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(rPipe)
		outCh <- raw
	}()
	code := cliMain(args)
	_ = wPipe.Close()
	os.Stdout = oldStdout
	raw := <-outCh
	_ = rPipe.Close()
	leaveLane()
	if held != nil {
		held.leave()
		held = nil
	}
	var doc M
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("cliMain(%v) invalid JSON (exit %d): %v\nraw: %s", args, code, err, raw)
		}
	}
	return code, doc
}

// Loop Issue 1 (L317 test-compile gap):
// A child Gate build spawned under GATE_ARRIVED (e.g. Gate's own e2e suite) must
// keep its parent's arrival place in compile-lane.lock across BOTH ordinary build
// steps AND `cargo test --no-run` (compilesTests / last=true), never dropping the
// lane mid-workspace to wait 30+ minutes behind later app/RightKit arrivals.
func TestLoop01_NestedTestCompileKeepsInheritedArrivalAheadOfLaterApps(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()

	oldRepos, oldArrived, oldLimit, oldWait := reposRoot, arrived, testsWaitAtMost, inLine.Load()
	reposRoot = "any"
	testsWaitAtMost = 10 * time.Second
	t.Cleanup(func() {
		reposRoot = oldRepos
		arrived = oldArrived
		testsWaitAtMost = oldLimit
		inLine.Store(oldWait)
		leaveLane()
		if held != nil {
			held.leave()
			held = nil
		}
	})

	base := time.Now()
	parentNs := base.Add(-20 * time.Second).UnixNano()
	laterAppNs := base.Add(-5 * time.Second).UnixNano()
	parentStr := strconv.FormatInt(parentNs, 10)
	t.Setenv("GATE_ARRIVED", parentStr)
	arrived = arrival(base, parentStr)

	eventsFile := filepath.Join(t.TempDir(), "lane-order.log")
	slashEvents := filepath.ToSlash(eventsFile)
	appendEvent := func(ev string) {
		f, err := os.OpenFile(eventsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			_, _ = f.WriteString(ev + "\n")
			_ = f.Close()
		}
	}
	unixB1, _ := json.Marshal(fmt.Sprintf("sh -c 'echo child-build >> %q; true cargo build --release'", slashEvents))
	winB1, _ := json.Marshal(fmt.Sprintf("cmd /c \"echo child-build>> \"%s\" & rem cargo build --release\"", eventsFile))
	unixB2, _ := json.Marshal(fmt.Sprintf("sh -c 'echo child-test-compile >> %q; true cargo test --release --no-run'", slashEvents))
	winB2, _ := json.Marshal(fmt.Sprintf("cmd /c \"echo child-test-compile>> \"%s\" & rem cargo test --release --no-run\"", eventsFile))

	r := newRepo(t)
	r.write(".gate.toml", fmt.Sprintf(`[[check]]
id = "ok"
cmd = "git status --porcelain"
reads = [".gate.toml"]

[workspace.child]
dir = "."
kind = "node"
extra_reads = [".gate.toml"]
b = [
  { systems = ["macos", "linux"], cmd = %s },
  { systems = ["windows"], cmd = %s },
  { systems = ["macos", "linux"], cmd = %s },
  { systems = ["windows"], cmd = %s },
]
tests = ["git status --porcelain"]
`, unixB1, winB1, unixB2, winB2))
	sha := r.commit()

	// Pre-pass preflight so build enters Stage 2 compile directly.
	if code, _ := captureCLIJSON(t, "preflight", r.dir, "--commit", sha, "--workspace", "child", "--json"); code != exitOK {
		t.Fatalf("preflight failed: exit %d", code)
	}

	// Hold compile-lane.lock initially while queuing a later app arrival (laterAppNs > parentNs).
	holder := laneLock()
	if !holder.acquire() {
		t.Fatal("could not acquire initial compile-lane holder")
	}
	heldInitial := true
	defer func() {
		if heldInitial {
			holder.release()
		}
	}()

	queueDir := holder.path + ".queue"
	_ = os.MkdirAll(queueDir, 0o755)
	laterTicket := &OsLock{path: filepath.Join(queueDir, fmt.Sprintf("%020d-999999", laterAppNs))}
	if !laterTicket.acquire() {
		t.Fatal("could not reserve later app ticket")
	}
	laterTicketHeld := true
	defer func() {
		if laterTicketHeld {
			laterTicket.discardTicket()
		}
	}()

	// Background goroutine simulating the later app waiting for its ticket turn on compile-lane.lock.
	laterDone := make(chan struct{})
	go func() {
		defer close(laterDone)
		appLane := laneLock()
		for {
			entries, _ := os.ReadDir(queueDir)
			olderWaiting := false
			for _, e := range entries {
				if e.Name() < filepath.Base(laterTicket.path) {
					olderWaiting = true
					break
				}
			}
			if !olderWaiting && appLane.acquire() {
				appendEvent("later-app")
				laterTicket.discardTicket()
				laterTicketHeld = false
				time.Sleep(80 * time.Millisecond)
				appLane.release()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	// Start child build under inherited GATE_ARRIVED=parentNs (< laterAppNs), wait until its ticket joins the queue, then release initial holder.
	buildDone := make(chan int, 1)
	go func() {
		buildDone <- cliMain([]string{"build", r.dir, "--commit", sha, "--workspace", "child"})
	}()

	joinDeadline := time.Now().Add(10 * time.Second)
	for {
		if entries, err := os.ReadDir(queueDir); err == nil && len(entries) >= 2 {
			break
		}
		if time.Now().After(joinDeadline) {
			heldInitial = false
			holder.release()
			t.Fatal("child build did not join compile-lane queue within 10s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	heldInitial = false
	holder.release()

	code := <-buildDone
	<-laterDone
	if code != exitOK {
		t.Fatalf("child build failed with exit %d", code)
	}
	events := strings.Fields(readText(eventsFile))
	if !slices.Equal(events, []string{"child-build", "child-test-compile", "later-app"}) {
		t.Fatalf("nested test-compile lost inherited GATE_ARRIVED queue place to a later app arrival: order=%v (want [child-build child-test-compile later-app])", events)
	}
}

// Loop Issue 2:
// Installing a newer Gate release binary changes ownDigest(). While Stage 1 preflight
// must re-evaluate standard rules when ownDigest() changes (L36), read-only `gate stored --to package`
// on an already-sealed commit (even after the working tree checkout has moved to a newer commit!)
// must NOT report "class_a": "none" / "not-stored" when the commit's bound verifiedPreflight is valid
// and standardCommit(repo, sha) still passes under the upgraded Gate binary. Conversely, if the commit
// violates a newly enforced standard rule, `gate stored` must reject it.
func TestLoop02_StoredPackageSurvivesGateBinaryUpgradeWhileRejectingRuleBreak(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()

	oldRepos, oldOwn := reposRoot, ownDigest
	reposRoot = "any"
	currentGateDigest := "gate-binary-0.6.43"
	ownDigest = func() string { return currentGateDigest }
	t.Cleanup(func() {
		reposRoot = oldRepos
		ownDigest = oldOwn
		leaveLane()
		if held != nil {
			held.leave()
			held = nil
		}
	})

	r := newRepo(t)
	r.write("src.txt", "release payload\n")
	r.write(".gate.toml", `[[check]]
id = "fast-check"
cmd = "git status --porcelain"
reads = ["src.txt"]

[workspace.pkg]
dir = "."
kind = "node"
extra_reads = ["src.txt", ".gate.toml"]
b = ["git status --porcelain"]
build = [
  { systems = ["macos", "linux"], cmd = "sh -c 'echo built > \"$GATE_TARGET_DIR/pkg.txt\"'", outputs = ["pkg.txt"] },
  { systems = ["windows"], cmd = "cmd /c \"echo built> \"%GATE_TARGET_DIR%\\pkg.txt\"\"", outputs = ["pkg.txt"] },
]
tests = ["git rev-parse HEAD"]
`)
	sha1 := r.commit()

	if code := cliMain([]string{"build", r.dir, "--commit", sha1, "--workspace", "pkg", "--to", "package"}); code != exitOK {
		t.Fatalf("initial build under gate v1 failed: exit %d", code)
	}
	if code, doc := captureCLIJSON(t, "stored", r.dir, "--commit", sha1, "--to", "package", "--workspace", "pkg"); code != exitOK || str(doc, "status") != "pass" {
		t.Fatalf("baseline stored check failed: exit=%d doc=%v", code, doc)
	}

	// Move the repository checkout ahead to sha2 (as RightKit moved ahead of r2-upload-go's commit),
	// and upgrade the Gate binary (changing ownDigest()). Verify read-only `gate stored` creates no new cache files.
	r.write("unrelated.md", "later work on main\n")
	_ = r.commit()
	currentGateDigest = "gate-binary-0.6.44"
	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}
	_ = os.Remove(p("cache", "standard-rs.json"))

	code, doc := captureCLIJSON(t, "stored", r.dir, "--commit", sha1, "--to", "package", "--workspace", "pkg")
	if code != exitOK || str(doc, "class_a") != "pass" || str(doc, "status") != "pass" {
		t.Fatalf("upgrading Gate binary invalidated already-stored package receipt at earlier commit %s: exit=%d doc=%v", sha1[:10], code, doc)
	}
	if exists(p("cache", "standard-rs.json")) {
		t.Fatal("read-only `gate stored` wrote standard-rs.json to disk")
	}

	// Negative control (L36): if a commit actually fails the current Gate's standardCommit rules,
	// `gate stored` after a binary upgrade must refuse to certify `class_a: pass`.
	currentGateDigest = "gate-binary-0.6.43"
	rBad := newRepo(t)
	rBad.write("src.txt", "payload\n")
	rBad.write("scripts/bad.sh", "cp target/release/app dist/\n") // violates R3 in standard.go
	rBad.write(".gate.toml", `[[check]]
id = "fast-check"
cmd = "git status --porcelain"
reads = ["src.txt"]

[workspace.pkg]
dir = "."
kind = "node"
extra_reads = ["src.txt", ".gate.toml"]
b = ["git status --porcelain"]
tests = ["git rev-parse HEAD"]
`)
	badSHA := rBad.commit()
	badTree, _ := treeOf(rBad.dir, badSHA)
	badKey, _ := repoKey(rBad.dir)
	cfgBad, _, err := resolveConfig(rBad.dir, badSHA)
	if err != nil {
		t.Fatal(err)
	}
	plannedBad, err := planChecks(rBad.dir, badSHA, cfgBad, []string{"pkg"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range plannedBad {
		cachePut(item.key, "check", badKey+"/"+item.check.ID, badSHA, "", 0.01, "")
	}
	preRaw := encodeJSON(M{"schema": "rustright.preflight/1", "commit": badSHA, "tree": badTree, "status": "pass", "named": []string{"pkg"}})
	_ = writeBytes(resultFile(badKey, badTree, "preflight"), preRaw)
	buildRaw := encodeJSON(M{
		"schema": "rustright.build/1", "run_id": "synthetic", "commit": badSHA, "tree": badTree,
		"preflight_digest": sha256Hex(preRaw), "preflight_receipt": string(preRaw), "status": "pass",
		"workspaces": M{"pkg": M{"kind": "node", "status": "pass", "steps": []M{}, "context_digest": "ctx"}},
	})
	_ = writeBytes(resultFile(badKey, badTree, "build"), buildRaw)

	currentGateDigest = "gate-binary-0.6.44"
	if badCode, badDoc := captureCLIJSON(t, "stored", rBad.dir, "--commit", badSHA, "--to", "build", "--workspace", "pkg"); badCode == exitOK || str(badDoc, "class_a") == "pass" {
		t.Fatalf("L36 regression: commit violating R3 passed stored check after Gate binary upgrade: exit=%d doc=%v", badCode, badDoc)
	}
}

// Loop Issue 3:
// In resolver-3 Cargo workspaces (RightKit), target feature projection in cargo_cohort.go
// ran `cargo tree --prefix none --edges normal,no-proc-macro` (omitting `no-build`).
// Whenever a target dependency enabled feature F on `shared` while a `[build-dependencies]`
// script in the graph depended on `shared` without F, Cargo emitted two feature lines for
// `shared v0.1.0`, causing readFeatureTree to return nil and dropping 12/28 crates out of batching.
func TestLoop03_CargoCohortTargetQueryExcludesHostBuildDepFeatureSplit(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("cargo required on PATH for qualification tests: %v", err)
	}
	realRustup := os.Getenv("RUSTUP_HOME")
	if realRustup == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			realRustup = filepath.Join(userHome, ".rustup")
		}
	}
	isolateAccountCache(t)
	if realRustup != "" {
		t.Setenv("RUSTUP_HOME", realRustup)
	}
	t.Setenv("GATE_HOME", t.TempDir())

	wsDir := t.TempDir()
	write := func(rel, body string) {
		full := filepath.Join(wsDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	write("Cargo.toml", `[workspace]
resolver = "3"
members = ["crates/shared", "crates/helper", "crates/alpha", "crates/beta", "crates/incompat"]

[profile.release]
strip = "symbols"
`)
	write("crates/shared/Cargo.toml", `[package]
name = "shared"
version = "0.1.0"
edition = "2021"

[features]
default = []
target_feat = []
dev_feat = []
extra_feat = []
`)
	write("crates/shared/src/lib.rs", "pub fn s() -> u32 { 1 }\n")

	// helper has a build.rs depending on `shared` WITHOUT `target_feat` (host build edge),
	// while its normal target dependency enables `shared/target_feat`.
	write("crates/helper/Cargo.toml", `[package]
name = "helper"
version = "0.1.0"
edition = "2021"

[dependencies]
shared = { path = "../shared", features = ["target_feat"] }

[build-dependencies]
shared = { path = "../shared", default-features = false }
`)
	write("crates/helper/build.rs", "fn main() { let _ = shared::s(); }\n")
	write("crates/helper/src/lib.rs", "pub fn h() -> u32 { shared::s() }\n")

	for _, leaf := range []string{"alpha", "beta"} {
		write("crates/"+leaf+"/Cargo.toml", fmt.Sprintf(`[package]
name = %q
version = "0.1.0"
edition = "2021"

[dependencies]
helper = { path = "../helper" }
shared = { path = "../shared", features = ["target_feat"] }

[dev-dependencies]
shared = { path = "../shared", features = ["target_feat", "dev_feat"] }
`, leaf))
		write("crates/"+leaf+"/src/lib.rs", "pub fn run() -> u32 { helper::h() }\n")
	}

	// incompat enables `shared/extra_feat`, so it MUST NOT share a cohort with alpha/beta.
	write("crates/incompat/Cargo.toml", `[package]
name = "incompat"
version = "0.1.0"
edition = "2021"

[dependencies]
helper = { path = "../helper" }
shared = { path = "../shared", features = ["target_feat", "extra_feat"] }
`)
	write("crates/incompat/src/lib.rs", "pub fn run() -> u32 { helper::h() }\n")

	genLock := exec.Command("cargo", "generate-lockfile", "--offline")
	genLock.Dir = wsDir
	if out, err := genLock.CombinedOutput(); err != nil {
		t.Fatalf("cargo generate-lockfile failed: %v\n%s", err, out)
	}

	features := cargoFeatures{"alpha": "", "beta": "", "incompat": ""}
	env := stepEnv(nil).with("CARGO_TERM_COLOR", "never")
	logDir := t.TempDir()
	deadline := now() + 120

	alphaTree := features.featureTree(wsDir, env, []string{"alpha"}, logDir, deadline)
	betaTree := features.featureTree(wsDir, env, []string{"beta"}, logDir, deadline)
	incompatTree := features.featureTree(wsDir, env, []string{"incompat"}, logDir, deadline)
	if len(alphaTree) == 0 || len(betaTree) == 0 || len(incompatTree) == 0 {
		t.Fatalf("standalone featureTree returned nil on valid crate with host/target feature split: alpha=%d beta=%d incompat=%d",
			len(alphaTree), len(betaTree), len(incompatTree))
	}

	selected := []*Workspace{{ID: "alpha"}, {ID: "beta"}, {ID: "incompat"}}
	cohorts := packCohorts([]int{0, 1, 2}, selected, []map[string]string{alphaTree, betaTree, incompatTree})
	if len(cohorts) != 2 || !slices.Equal(cohorts[0].names, []string{"alpha", "beta"}) || !slices.Equal(cohorts[1].names, []string{"incompat"}) {
		var got [][]string
		for _, c := range cohorts {
			got = append(got, c.names)
		}
		t.Fatalf("expected [[alpha beta] [incompat]], got %v", got)
	}
	jointAB := features.featureTree(wsDir, env, []string{"alpha", "beta"}, logDir, deadline)
	if len(jointAB) == 0 {
		t.Fatal("joint featureTree([alpha, beta]) returned nil")
	}
}

// Loop Issue 4:
// During a multi-workspace build (e.g. 97 RightKit crates), Stage 1 preflight already
// verified Class A once for the batch, yet broker.go execute() re-ran classAPassed ->
// planChecks -> objectIDs (spawning git subprocesses) once per workspace for the same
// (repo, sha, cfg.digest(), asked).
func TestLoop04_MultiWorkspaceExecuteAdmitsClassAOncePerBatch(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()

	r := newRepo(t)
	var toml strings.Builder
	toml.WriteString("[[check]]\nid = \"chk\"\ncmd = \"git status --porcelain\"\nreads = [\"shared.txt\"]\n\n")
	const count = 20
	var names []string
	for i := range count {
		id := fmt.Sprintf("ws%02d", i)
		names = append(names, id)
		fmt.Fprintf(&toml, "[workspace.%s]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\"shared.txt\"]\nb = [\"git status --porcelain\"]\n\n", id)
	}
	r.write("shared.txt", "batch input\n")
	r.write(".gate.toml", toml.String())
	sha := r.commit()

	cfg, _, err := resolveConfig(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	planned, err := planChecks(r.dir, sha, cfg, names, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range planned {
		cachePut(item.key, "check", rkey+"/"+item.check.ID, sha, "", 0.001, "")
	}

	// Count actual planChecks executions across a 20-workspace cliMain("build") batch
	// by instrumenting the existing ownDigest variable read once per Stage 1 planChecks call.
	oldRepos, oldOwn := reposRoot, ownDigest
	reposRoot = "any"
	planCalls := 0
	baseDigest := oldOwn()
	ownDigest = func() string {
		planCalls++
		return baseDigest
	}
	t.Cleanup(func() {
		reposRoot = oldRepos
		ownDigest = oldOwn
		leaveLane()
		if held != nil {
			held.leave()
			held = nil
		}
	})

	buildArgs := []string{"build", r.dir, "--commit", sha}
	for _, id := range names {
		buildArgs = append(buildArgs, "--workspace", id)
	}
	if code := cliMain(buildArgs); code != exitOK {
		t.Fatalf("20-workspace build failed: exit %d", code)
	}
	if planCalls > 3 {
		t.Fatalf("20-workspace build executed Stage 1 planChecks %d times (want <= 3, O(1) per batch regardless of workspace count)", planCalls)
	}
}

// Loop Issue 5:
// Because `gate` has no resident daemon, in-memory `blobTexts` starts empty on every CLI run.
// Editing 1 `.rs` file in a 3,000-file repository caused the next `gate preflight` / `gate standard`
// process to re-fetch via `git cat-file` and re-run `stdCode` regexes over all 2,999 unchanged `.rs` blobs.
func TestLoop05_StandardCommitPersistsSourceBlobVerdictsAcrossProcesses(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()

	r := newRepo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	const fileCount = 60
	var members []string
	var lock strings.Builder
	lock.WriteString("version = 4\n")
	for i := range fileCount {
		name := fmt.Sprintf("c%02d", i)
		dir := "crates/" + name
		members = append(members, fmt.Sprintf("%q", dir))
		fmt.Fprintf(&lock, "\n[[package]]\nname = %q\nversion = \"0.1.0\"\n", name)
		r.write(dir+"/Cargo.toml", fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2021\"\n", name))
		r.write(dir+"/src/lib.rs", fmt.Sprintf("pub fn val_%02d() -> usize { %d }\n", i, i))
	}
	r.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = ["+strings.Join(members, ", ")+"]\n\n[profile.release]\nstrip = \"symbols\"\n")
	r.write("Cargo.lock", lock.String())
	c1 := r.commit()

	if broken, err := standardCommit(r.dir, c1); err != nil || len(broken) != 0 {
		t.Fatalf("c1 standardCommit failed: broken=%v err=%v", broken, err)
	}

	// Edit ONLY 1 of the 60 .rs files in commit c2, then clear in-memory caches to simulate a fresh CLI process.
	r.write("crates/c00/src/lib.rs", "pub fn val_00() -> usize { 999 }\n")
	c2 := r.commit()
	blobTexts = sync.Map{}
	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}

	if broken, err := standardCommit(r.dir, c2); err != nil || len(broken) != 0 {
		t.Fatalf("c2 standardCommit failed: broken=%v err=%v", broken, err)
	}

	_, c2Blobs, err := commitFiles(r.dir, c2)
	if err != nil {
		t.Fatal(err)
	}
	loadedRS := 0
	for rel, id := range c2Blobs {
		if strings.HasSuffix(rel, ".rs") {
			if _, ok := blobTexts.Load(id); ok {
				loadedRS++
			}
		}
	}
	if loadedRS > 3 {
		t.Fatalf("fresh-process standardCommit after 1-file edit re-fetched and re-scanned %d/%d .rs blobs (want <= 3 via persistent per-blob cache)", loadedRS, fileCount)
	}

	// Integrity control: an unchanged .rs file that holds a violation (e.g. P7 non-OUT_DIR include!)
	// must STILL be reported on subsequent commits even when its blob hash did not change.
	r.write("crates/c01/src/lib.rs", "include!(\"piece.rs\");\npub fn val_01() -> usize { 1 }\n")
	c3 := r.commit()
	blobTexts = sync.Map{}
	broken3, err := standardCommit(r.dir, c3)
	if err != nil || !slices.ContainsFunc(broken3, func(s string) bool { return strings.HasPrefix(s, "P7 crates/c01/src/lib.rs") }) {
		t.Fatalf("c3 expected P7 violation, got %v (err=%v)", broken3, err)
	}
	r.write("crates/c00/src/lib.rs", "pub fn val_00() -> usize { 1000 }\n")
	c4 := r.commit()
	blobTexts = sync.Map{}
	broken4, err := standardCommit(r.dir, c4)
	if err != nil || !slices.ContainsFunc(broken4, func(s string) bool { return strings.HasPrefix(s, "P7 crates/c01/src/lib.rs") }) {
		t.Fatalf("c4 lost unchanged-blob P7 violation across process restart: got %v (err=%v)", broken4, err)
	}
}

// Loop Issue 6:
// Full end-to-end receipt chain across an identical-tree rebase / PR merge (`commit A` -> `commit B`
// where `tree(A) == tree(B)`):
// 1. Before building B, `gate stored --commit B --to package` must NOT accept A's commit-bound receipts.
// 2. Building B rebinds `preflight.json`, `build.json` (`preflight_digest` + `preflight_receipt`), and `test.json`
//    to B WITHOUT recompiling revision-independent `build:1` artifacts, and `gate stored --commit B --to package` passes.
func TestLoop06_IdenticalTreeRebaseRebindsFullReceiptChainWithoutRecompiling(t *testing.T) {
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

	r := newRepo(t)
	marker := filepath.Join(t.TempDir(), "compile-count.log")
	slashMarker := filepath.ToSlash(marker)
	r.write("payload.txt", "same tree bytes\n")
	unixCmd := fmt.Sprintf("sh -c 'echo compiled >> \"%s\" && echo bin > \"$GATE_TARGET_DIR/app.bin\"'", slashMarker)
	winCmd := fmt.Sprintf("cmd /c \"echo compiled>> \"%s\" && echo bin> \"%%GATE_TARGET_DIR%%\\app.bin\"\"", marker)
	unixJSON, _ := json.Marshal(unixCmd)
	winJSON, _ := json.Marshal(winCmd)
	r.write(".gate.toml", fmt.Sprintf(`[[check]]
id = "ok"
cmd = "git status --porcelain"
reads = ["payload.txt"]

[workspace.app]
dir = "."
kind = "node"
extra_reads = ["payload.txt", ".gate.toml"]
b = ["git status --porcelain"]
build = [
  { systems = ["macos", "linux"], cmd = %s, outputs = ["app.bin"] },
  { systems = ["windows"], cmd = %s, outputs = ["app.bin"] },
]
tests = ["git status --porcelain"]
`, unixJSON, winJSON))
	shaA := r.commit()

	if code := cliMain([]string{"build", r.dir, "--commit", shaA, "--workspace", "app", "--to", "package"}); code != exitOK {
		t.Fatalf("build on commit A failed: exit %d", code)
	}
	if got := strings.Count(readText(marker), "compiled"); got != 1 {
		t.Fatalf("expected 1 compile on commit A, got %d", got)
	}

	treeA, err := treeOf(r.dir, shaA)
	if err != nil {
		t.Fatal(err)
	}
	shaB := strings.TrimSpace(r.git("commit-tree", treeA, "-p", shaA, "-m", "rebased identical tree"))
	r.git("reset", "--hard", shaB)

	if code, doc := captureCLIJSON(t, "stored", r.dir, "--commit", shaB, "--to", "package", "--workspace", "app"); code == exitOK {
		t.Fatalf("commit B falsely inherited un-rebound package receipt from commit A: %v", doc)
	}

	if code := cliMain([]string{"build", r.dir, "--commit", shaB, "--workspace", "app", "--to", "package"}); code != exitOK {
		t.Fatalf("build on identical-tree commit B failed: exit %d", code)
	}
	if got := strings.Count(readText(marker), "compiled"); got != 1 {
		t.Fatalf("identical-tree rebase recompiled revision-independent build artifact (%d compiles, want 1)", got)
	}

	codeB, docB := captureCLIJSON(t, "stored", r.dir, "--commit", shaB, "--to", "package", "--workspace", "app")
	if codeB != exitOK || str(docB, "status") != "pass" || str(docB, "preflight_digest") == "" || str(docB, "build_digest") == "" || str(docB, "test_digest") == "" {
		t.Fatalf("rebound stored package receipt invalid on commit B: exit=%d doc=%v", codeB, docB)
	}
	rkey, _ := repoKey(r.dir)
	buildOnDisk := readJSON(resultFile(rkey, treeA, "build"))
	if _, admitted, valid := verifiedPreflight(buildOnDisk, "app", treeA); !valid || str(admitted, "commit") != shaB {
		t.Fatalf("build.json verifiedPreflight did not rebind to commit B (%s): valid=%v admitted=%v", shaB, valid, admitted)
	}
}

func checkJourneyVersionSync(cliVer, journeySrc string) error {
	re := regexp.MustCompile(`strings\.HasPrefix\(out,\s*"simple-gate ([^" ]+) "\)`)
	m := re.FindStringSubmatch(journeySrc)
	if m == nil {
		return fmt.Errorf("missing `strings.HasPrefix(out, \"simple-gate <ver> \")` in e2e/journey_machine_test.go")
	}
	if m[1] != cliVer {
		return fmt.Errorf("cli.go version is %q, but e2e/journey_machine_test.go expects %q", cliVer, m[1])
	}
	return nil
}

// Loop Issue 7:
// Bumping `version` in cli.go without updating e2e/journey_machine_test.go burned
// full 15–45 minute qualification runs before failing at `simple-gate X.Y.Z`.
func TestLoop07_CLIVersionMatchesJourneyMachineVersionAssertion(t *testing.T) {
	journeySrc := readText(filepath.Join("e2e", "journey_machine_test.go"))
	if err := checkJourneyVersionSync(version, journeySrc); err != nil {
		t.Fatal(err)
	}
	if err := checkJourneyVersionSync("0.0.0-mismatch", journeySrc); err == nil {
		t.Fatal("checkJourneyVersionSync failed to catch a mismatched CLI version")
	}
}

// Loop Issue 8:
// pnpm v11 writes `node_modules/.package-map.json` and `node_modules/.pnpm-workspace-state-v1.json`
// even during `pnpm run build` on an empty lockfile. Without `node_modules/` in `.gitignore`
// (as in e2e/web_build_l171_test.go), `folderDiffers` aborts with exit 5 (`changed`).
func TestLoop08_WebWorkspaceGitignoreIsolatesPnpm11WorkspaceStateFiles(t *testing.T) {
	r := newRepo(t)
	r.write("package.json", "{\"name\":\"web\",\"private\":true}\n")
	shaNoIgnore := r.commit()
	treeNoIgnore, _ := treeOf(r.dir, shaNoIgnore)

	r.write("node_modules/.package-map.json", "{}\n")
	r.write("node_modules/.pnpm-workspace-state-v1.json", "{}\n")
	diff, err := folderDiffers(r.dir, treeNoIgnore, 0)
	if err != nil || len(diff) == 0 {
		t.Fatalf("expected untracked node_modules without .gitignore to be flagged by folderDiffers, got %v (%v)", diff, err)
	}

	r.write(".gitignore", "node_modules/\n")
	shaIgnored := r.commit()
	treeIgnored, _ := treeOf(r.dir, shaIgnored)
	r.write("node_modules/.package-map.json", "{\"pnpm\":11}\n")
	diffClean, err := folderDiffers(r.dir, treeIgnored, 0)
	if err != nil || len(diffClean) != 0 {
		t.Fatalf("ignored node_modules state files dirtied folderDiffers: %v (%v)", diffClean, err)
	}

	l171Src := readText(filepath.Join("e2e", "web_build_l171_test.go"))
	if !strings.Contains(l171Src, ".gitignore") || !strings.Contains(l171Src, "node_modules") {
		t.Fatal("e2e/web_build_l171_test.go lacks `.gitignore` for `node_modules/`, causing exit 5 (`changed`) under pnpm v11")
	}
}

// Loop Issue 9 (M2 — asked 39 times):
// Naming `--workspace crate-a` in preflight or check must strictly exclude sibling
// Cargo format checks, sibling web package lints/typechecks/setup, and sibling workspace
// checks, while passing `GATE_WORKSPACES="crate-a"` to Named checks.
func TestLoop09_ScopedPreflightAndCheckIsolateUntouchedSiblings(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	r.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"crates/crate-a\", \"crates/crate-b\"]\n\n[profile.release]\nstrip = \"symbols\"\n")
	r.write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"crate-a\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"crate-b\"\nversion = \"0.1.0\"\n")
	r.write("crates/crate-a/Cargo.toml", "[package]\nname = \"crate-a\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.write("crates/crate-a/src/lib.rs", "pub fn a() -> u32 { 1 }\n")
	r.write("crates/crate-b/Cargo.toml", "[package]\nname = \"crate-b\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.write("crates/crate-b/src/lib.rs", "pub fn b() -> u32 { 2 }\n")
	r.write("packages/web-a/package.json", "{\"name\":\"web-a\",\"private\":true,\"scripts\":{\"lint\":\"echo lint-a\",\"typecheck\":\"echo types-a\"}}\n")
	r.write("packages/web-b/package.json", "{\"name\":\"web-b\",\"private\":true,\"scripts\":{\"lint\":\"echo lint-b\",\"typecheck\":\"echo types-b\"}}\n")
	r.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	r.write("tools/go-tool/go.mod", "module example.com/gotool\n\ngo 1.27.5\n")
	r.write("tools/go-tool/main.go", "package main\nfunc main() {}\n")
	r.write(".gate.toml", `[[check]]
id = "only-b"
workspace = "crate-b"
cmd = "exit 1"
reads = ["crates/crate-b"]

[[check]]
id = "named-audit"
named = true
cmd = "git status --porcelain"
reads = ["Cargo.toml"]

[workspace.crate-a]
extra_reads = ["packages/web-a"]

[workspace.go-tool]
dir = "tools/go-tool"
kind = "go"
toolchain = "go1.27.5"
b = ["go vet ./..."]
`)
	sha := r.commit()
	cfg, _, err := resolveConfig(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}

	stage1A, err := planChecks(r.dir, sha, cfg, []string{"crate-a"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var ids1 []string
	namedArg := ""
	for _, item := range stage1A {
		ids1 = append(ids1, item.check.ID)
		if item.check.ID == "named-audit" {
			namedArg = item.names
		}
	}
	for _, forbidden := range []string{"only-b", "fmt-crate-b"} {
		if slices.Contains(ids1, forbidden) {
			t.Fatalf("Stage 1 for crate-a leaked sibling check %q in %v", forbidden, ids1)
		}
	}
	if !slices.Contains(ids1, "fmt-crate-a") || namedArg != "crate-a" {
		t.Fatalf("Stage 1 for crate-a missing fmt-crate-a or wrong GATE_WORKSPACES=%q: %v", namedArg, ids1)
	}

	lintA, err := planChecks(r.dir, sha, cfg, []string{"crate-a"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var lintIDs []string
	for _, item := range lintA {
		lintIDs = append(lintIDs, item.check.ID)
	}
	for _, id := range lintIDs {
		if strings.Contains(id, "web-b") {
			t.Fatalf("Class B lints for crate-a scheduled untouched sibling web-b check %q: %v", id, lintIDs)
		}
	}

	stage1Go, err := planChecks(r.dir, sha, cfg, []string{"go-tool"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range stage1Go {
		if strings.HasPrefix(item.check.ID, "lock-") || strings.HasPrefix(item.check.ID, "fmt-") {
			t.Fatalf("Go-only preflight scheduled Cargo check %q", item.check.ID)
		}
		if item.check.Standard && !item.noCargo {
			t.Fatal("Go-only preflight did not mark standard row noCargo=true")
		}
	}
}

// Loop Issue 10:
// 1. `gate standard --commit SHA` must evaluate the git commit tree even when the checkout on disk
//    contains uncommitted standard violations (P7) and untracked notes (`GATE-SSOT.md`), whereas plain
//    `gate standard` on disk must fail on that dirty checkout.
// 2. A 100-commit branch history walk (`standardKept`) must memoize identical Q1 trees without per-commit
//    Q1 re-evaluation, while `keptQ1File` tracks `.go`, `.json`, and `pnpm-lock.yaml` changes.
func TestLoop10_StandardCommitIgnoresDirtyWorktreeAndScalesHistory(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	for _, q1Path := range []string{"qa/journey_test.go", "src-tauri/tauri.conf.json", "pnpm-lock.yaml"} {
		if !keptQ1File(q1Path) {
			t.Fatalf("keptQ1File(%q) = false; Q1 history walk would miss changes to %s", q1Path, q1Path)
		}
	}

	r, cleanSHA := q1Repo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	r.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"crates/core\"]\n\n[profile.release]\nstrip = \"symbols\"\n")
	r.write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"core\"\nversion = \"0.1.0\"\n")
	r.write("crates/core/Cargo.toml", "[package]\nname = \"core\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	r.write("crates/core/src/lib.rs", "pub fn ok() -> u32 { 1 }\n")
	cleanSHA = r.commit()

	for i := range 100 {
		r.write("docs/changelog.txt", fmt.Sprintf("entry %d\n", i))
		cleanSHA = r.commit()
	}

	r.write("crates/core/src/lib.rs", "include!(\"bad_fragment.rs\");\npub fn broken() {}\n")
	r.write("GATE-SSOT-2026-12-30.md", "untracked report in repo root\n")

	keptProcessCache = sync.Map{}
	historyProcessCache = sync.Map{}
	start := time.Now()
	if code := cmdStandard([]string{r.dir, "--commit", cleanSHA}); code != exitOK {
		t.Fatalf("cmdStandard --commit %s failed despite clean commit tree (dirty disk leaked into --commit): exit %d", cleanSHA[:10], code)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("100-commit standard --commit took %v (want < 15s)", elapsed)
	}
	if codeDisk := cmdStandard([]string{r.dir}); codeDisk == exitOK {
		t.Fatal("cmdStandard on dirty disk with P7 include! violation unexpectedly passed")
	}
}
