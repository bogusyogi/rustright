package main

// Revision 3 (12 December 2026): one machine-wide Cargo build folder, one outputs folder per workspace, one copy of
// the commit per repository, one compile at a time on the machine, and one deadline per request (RR-02 to RR-05).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// RR-03: one compile at a time. Nothing starts while a job of the gate runs; the oldest queued job starts otherwise.
func TestOneCompileAtATime(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	_ = writeJSON(p("queue", "01-a.json"), M{"id": "01-a", "repo_key": "k", "workspace": "w", "commit": "c"})
	_ = writeJSON(p("queue", "02-b.json"), M{"id": "02-b", "repo_key": "j", "workspace": "w", "commit": "c"})
	if got := nextJob([]M{{"id": "x", "repo_key": "other", "workspace": "v"}}); got != "" {
		t.Fatalf("a second job was started beside a running one: %s", got)
	}
	if got := nextJob(nil); filepath.Base(got) != "01-a.json" {
		t.Fatalf("the lane took %q, not the oldest queued job", got)
	}
}

// RR-02: tests read the repository's one copy and their workspace's outputs. While they run, a job of the same
// workspace, or one that would move the copy to another commit, waits; a job of another workspace at the same
// commit, or of another repository, does not.
func TestTestsHoldTheirWorkspaceAndTheirRepositorysCopy(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	_ = writeJSON(testingPath("t1"), M{"id": "t1", "repo_key": "k", "workspace": "w1", "commit": "c1"})
	_ = os.MkdirAll(p("jobs", "t1"), 0o755)
	live := &OsLock{path: testsLock("t1")}
	if !live.acquire() {
		t.Fatal("could not hold the test lock")
	}
	defer live.release()
	queue := func(id, ws, commit string) {
		_ = writeJSON(p("queue", id+".json"), M{"id": id, "repo_key": "k", "workspace": ws, "commit": commit})
	}
	queue("01-same-ws", "w1", "c1")
	queue("02-other-commit", "w2", "c2")
	if got := nextJob(nil); got != "" {
		t.Fatalf("%s started while tests held what it would change", got)
	}
	queue("03-same-commit", "w2", "c1")
	if got := nextJob(nil); filepath.Base(got) != "03-same-commit.json" {
		t.Fatalf("got %q: a workspace at the tests' own commit was held back", got)
	}
}

// RR-03: the lane is the machine's, not the gate home's: a gate with another GATE_HOME finds it taken.
func TestTheCompileLaneIsTheMachinesWhateverTheHome(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	first := laneLock()
	if !first.acquire() {
		t.Skip("the machine's compile lane is in use now")
	}
	defer first.release()
	t.Setenv("GATE_HOME", t.TempDir())
	second := laneLock()
	if second.path != first.path {
		t.Fatalf("another home has another lane: %s and %s", first.path, second.path)
	}
	if second.acquire() {
		second.release()
		t.Fatal("a second gate home opened a second compile lane")
	}
	// A job waiting for the lane stops when its request's time is used up (G16) or it is cancelled.
	if why := takeLane(second, M{"deadline": now() - 1}); !strings.HasPrefix(why, "over-deadline") {
		t.Fatalf("a job waited past its deadline: %q", why)
	}
}

// RR-02, cargo#12516: one local package identity, one source. The same folder is fine; another folder that still
// exists is refused; when the first is gone, the package's units leave the build folder before the new one is kept.
func TestALocalPackageIdentityHasOneSource(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	one, two := t.TempDir(), t.TempDir()
	known := M{}
	const id = "app@0.1.0 at ."
	if moved, why := ownIdentity(known, "app", id, one); !moved || why != "" {
		t.Fatalf("the first source was not recorded: %v %q", moved, why)
	}
	if moved, why := ownIdentity(known, "app", id, one); moved || why != "" {
		t.Fatalf("the same source again: %v %q", moved, why)
	}
	if _, why := ownIdentity(known, "app", id, two); !strings.HasPrefix(why, "local-identity") || str(known, id) != one {
		t.Fatalf("a second source of the same identity was not refused: %q", why)
	}
	units := filepath.Join(buildDir(), "release", "build", "app", "0123abcd")
	registry := filepath.Join(buildDir(), "release", "build", "app", "89abcdef") // a registry crate of the same name
	other := filepath.Join(buildDir(), "release", "build", "serde", "4567ef01")
	for dir, read := range map[string]string{units: filepath.Join(one, "src", "lib.rs"), registry: "/registry/app-1.0.0/src/lib.rs", other: "/registry/serde/src/lib.rs"} {
		_ = os.MkdirAll(filepath.Join(dir, "deps"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "deps", "x.d"), []byte("x.rlib: "+strings.ReplaceAll(read, " ", `\ `)+"\n"), 0o644)
	}
	_ = os.RemoveAll(one) // the first is retired
	if moved, why := ownIdentity(known, "app", id, two); !moved || why != "" || str(known, id) != two {
		t.Fatalf("a moved package was not taken over: %v %q", moved, why)
	}
	if exists(units) || !exists(other) || !exists(registry) {
		t.Fatal("the moved package's units were not removed, or another source's were (reviewer 7650614004 (2))")
	}
	// A unit whose dep-info names no source cannot be placed: the package is not reassigned (reviewer 7655098027).
	three := t.TempDir()
	_ = os.MkdirAll(filepath.Join(buildDir(), "release", "build", "app", "cafe0000"), 0o755)
	_ = os.RemoveAll(two)
	if moved, why := ownIdentity(known, "app", id, three); moved || !strings.Contains(why, "cannot be told apart") || str(known, id) != two {
		t.Fatalf("a unit with no dep-info let the package move: %v %q", moved, why)
	}
	for v, want := range map[string]bool{"cargo 1.100.1 (3acc79c0c 2026-11-05)": true, "cargo 1.97.0 (x)": false, "cargo 2.0.0": true, "": false} {
		if cargoAtLeast(v, 100) != want {
			t.Errorf("cargoAtLeast(%q)", v)
		}
	}
}

// RR-04 (G16): a request is estimated from each step's longest time, or the longest of its stage elsewhere in the
// repository, then on the machine; a step with none is named. Every step is held to the request's deadline.
func TestARequestIsEstimatedAndHeldToItsDeadline(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	cfg := &Config{Workspaces: []Workspace{
		{ID: "root", TimeoutS: 3600, B: []Step{{Cmd: "cargo clippy --release"}}, Build: []Step{{Cmd: "cargo build --release"}}},
		{ID: "engine", TimeoutS: 3600, B: []Step{{Cmd: "cargo clippy --release"}}, Build: []Step{{Cmd: "cargo build --release"}}},
	}}
	cacheNote("b", stepIdent("k", "root", "b:1"), "x", nil, nil, 300)
	cacheNote("build", stepIdent("k", "root", "build:1"), "x", nil, nil, 1300)
	cacheNote("build", stepIdent("other-repo", "engine", "build:1"), "x", nil, nil, 9999) // another repository's: not counted
	plans := map[string][]planStep{
		"root":   {{Name: "b:1", Class: "b", Run: true}, {Name: "build:1", Class: "build", Run: false}},
		"engine": {{Name: "b:1", Class: "b", Run: true}, {Name: "build:1", Class: "build", Run: true}},
	}
	seconds, unknown := estimate("k", cfg, plans)
	if seconds != 300+300+1300 || len(unknown) != 0 {
		t.Fatalf("estimate %v s, never timed %v; want 1900 s, none", seconds, unknown)
	}
	seconds, unknown = estimate("k", cfg, map[string][]planStep{"engine": {{Name: "package:1", Class: "package", Run: true}}})
	if seconds != 0 || len(unknown) != 1 {
		t.Fatalf("a step never timed: %v s, %v", seconds, unknown)
	}
	// Reviewer 7650614004 (1): a run that failed or was ended at its cap counts, so a cold or killed run is not
	// estimated at an old warm pass; a stage never timed in the repository takes the machine's longest.
	noteSeconds("b", stepIdent("k", "root", "b:1"), 2000)
	if seconds, _ = estimate("k", cfg, map[string][]planStep{"root": {{Name: "b:1", Class: "b", Run: true}}}); seconds != 2000 {
		t.Fatalf("a longer failed run was not counted: %v s", seconds)
	}
	noteSeconds("package", stepIdent("other-repo", "app", "package:1"), 700)
	if seconds, unknown = estimate("k", cfg, map[string][]planStep{"engine": {{Name: "package:1", Class: "package", Run: true}}}); seconds != 700 || len(unknown) != 0 {
		t.Fatalf("the machine's longest of the stage was not used: %v s, %v", seconds, unknown)
	}
	ws := &cfg.Workspaces[0]
	if left := capFor(M{"deadline": now() + 10}, ws); left > 10 || left < 9 {
		t.Fatalf("a step may run %v s with 10 s of its request left", left)
	}
	if capFor(M{"deadline": now() - 5}, ws) != 0 || capFor(M{}, ws) != 3600 {
		t.Fatal("the deadline was not applied")
	}
	// A queued job whose request's time is used up never starts.
	_ = writeJSON(p("queue", "late.json"), M{"id": "late", "deadline": now() - 1})
	expireQueued()
	if exists(p("queue", "late.json")) || !strings.HasPrefix(str(readJSON(p("jobs", "late", "result.json")), "reason"), "over-deadline") {
		t.Fatal("a queued job past its deadline stayed queued")
	}
}

// RR-05: a step's last pass is recorded under its repository, workspace and step, so two repositories' or two
// steps' records never answer for each other.
func TestAMissIsExplainedFromTheSameStepOnly(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	inputs := [][2]string{{"src/lib.rs", "aaa"}}
	cacheNote("build", stepIdent("one", "app", "build:1"), "cargo build --release", inputs, Extra{}, 12)
	if why := whyMissed("build", stepIdent("two", "app", "build:1"), "cargo build --release", inputs, Extra{}); why != "first run of this step" {
		t.Fatalf("another repository's record answered: %q", why)
	}
	if why := whyMissed("build", stepIdent("one", "app", "build:1"), keyedCmd("cargo build --release", nil, true), inputs, Extra{}); why != "its command changed" {
		t.Fatalf("one pass turned on was not named: %q", why)
	}
	if s, ok := lastSeconds("build", stepIdent("one", "app", "build:1")); !ok || s != 12 {
		t.Fatalf("the step's time was not kept: %v %v", s, ok)
	}
}

// RR-03: a step may not clean the machine's build folder or use Cargo's unstable options; a compile may write into
// the build folder, in the release profile only.
func TestTheSharedBuildFolderIsTheGates(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	for cmd, refused := range map[string]bool{
		"cargo clean":                                true,
		"cargo clean -p app":                         true,
		"cargo build --release -Zbuild-std":          true,
		"cargo test --release -- -Zunstable":         false, // after "--", the test's own words
		"cargo build --release --locked":             false,
		"CARGO_BUILD_BUILD_DIR=/x cargo build":       true,
		"cargo build --release --config x=1":         true,
		"cargo build --release --target-dir /x":      true,
		"cargo build --release && cargo clean":       true, // reviewer 7650614004 (3)
		"cargo build --release; cargo clean":         true,
		"cargo build --release\ncargo clean":         true,
		"cargo build --release || cargo build":       true, // the second has no --release
		"cargo build --release && echo ok":           false,
		"env cargo clean":                            true, // reviewer 7655098027: a wrapper is the command it runs
		"env -i CARGO_X=1 cargo clean":               true,
		"cmd /c cargo clean":                         true,
		`sh -c "cargo build --release; cargo clean"`: true,
		"pwsh -Command cargo clean":                  true,
		"env cargo build --release":                  false,
	} {
		if got := cargoPolicy(cmd); (got != "") != refused {
			t.Errorf("%s: %q", cmd, got)
		}
	}
	target := t.TempDir()
	lease := M{"target": target, "build_dir": buildDir()}
	t.Setenv("CARGO_TARGET_DIR", target)
	t.Setenv("CARGO_BUILD_BUILD_DIR", buildDir())
	line := func(dir string) []string { return []string{"rustc", "--crate-name", "x", "--out-dir", dir} }
	if why := offPolicy(line(filepath.Join(buildDir(), "release", "build", "x", "0123")), lease, false); why != "" {
		t.Fatalf("a compile into the build folder was refused: %s", why)
	}
	if why := offPolicy(line(filepath.Join(buildDir(), "debug", "build", "x", "0123")), lease, false); why == "" {
		t.Fatal("a debug compile into the build folder was let through")
	}
	if why := offPolicy(line(t.TempDir()), lease, false); why == "" {
		t.Fatal("a compile outside both folders was let through")
	}
	// Gate boss, 12 December: intermediates under the target folder, a nested change or unset of either folder,
	// and a lease with no folders on record are all refused; documentation into target/doc and a question are not.
	if why := offPolicy(line(filepath.Join(target, "release", "build", "x-1")), lease, false); why == "" {
		t.Fatal("an intermediate written under the target folder was let through")
	}
	if why := offPolicy([]string{"--out-dir", filepath.Join(target, "doc")}, lease, true); why != "" {
		t.Fatalf("rustdoc writing the documentation was refused: %s", why)
	}
	if why := offPolicy([]string{"rustc", "-", "--crate-name", "doctest"}, M{}, false); why == "" {
		t.Fatal("a compile with no output folder and no lease folders was let through")
	}
	if why := offPolicy([]string{"rustc", "-", "--crate-name", "doctest"}, lease, false); why != "" {
		t.Fatalf("a doctest's compile, which names no output folder, was refused: %s", why)
	}
	if why := offPolicy([]string{"rustc", "--crate-name", "x", "--out-dir=" + filepath.Join(target, "release", "deps")}, lease, false); why == "" {
		t.Fatal("--out-dir= into the target folder was let through")
	}
	if why := offPolicy([]string{"rustc", "--crate-name", "x", "-o", filepath.Join(target, "release", "x.exe")}, lease, false); why == "" {
		t.Fatal("-o into the target folder was let through")
	}
	if why := offPolicy([]string{"rustc", "--crate-name", "x", "-o", filepath.Join(buildDir(), "release", "deps", "x.exe")}, lease, false); why != "" {
		t.Fatalf("-o into the build folder was refused: %s", why)
	}
	if why := offPolicy(line(filepath.Join(buildDir(), "release", "deps")), M{"target": target}, false); why == "" {
		t.Fatal("a lease with no build folder on record let a compile through")
	}
	t.Setenv("CARGO_BUILD_BUILD_DIR", filepath.Join(target, "mine"))
	if why := offPolicy(line(filepath.Join(buildDir(), "release", "deps")), lease, false); why == "" {
		t.Fatal("a nested script's own build folder was let through")
	}
	t.Setenv("CARGO_BUILD_BUILD_DIR", "")
	if why := offPolicy(line(filepath.Join(buildDir(), "release", "deps")), lease, false); why == "" {
		t.Fatal("a nested script that unset the build folder was let through")
	}
}

// B2 under one lane: a job compiles alone, but tests may run beside it; it then starts only if what its workspace was
// seen to need fits, with a fifth of the memory left free.
func TestAJobBesideRunningTestsIsAdmittedOnMemory(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	saved := memoryNow
	defer func() { memoryNow = saved }()
	memoryNow = func() (float64, float64, bool) { return 16000, 6000, true }
	q := p("queue", "b.json")
	_ = writeJSON(q, M{"id": "b", "repo_key": "k", "workspace": "big"})
	_ = writeJSON(memoryFile("k", "big"), M{"grew_mb": 4000.0})
	if !roomFor(q) {
		t.Fatal("a job with nothing beside it was held back")
	}
	_ = writeJSON(testingPath("t"), M{"id": "t", "repo_key": "j", "workspace": "w"})
	if roomFor(q) { // 6,000 - 4,000 = 2,000 < 3,200
		t.Fatal("a large job was started beside tests on memory that is not there")
	}
	_ = writeJSON(memoryFile("k", "big"), M{"grew_mb": 1000.0})
	if !roomFor(q) {
		t.Fatal("a small job was held back beside tests")
	}
}
