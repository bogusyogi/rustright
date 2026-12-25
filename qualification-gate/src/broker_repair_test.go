package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// A copy of the test binary named rustc is the rustc a step finds on PATH: run under that name it is the real tripwire, which refuses the compile (P120).
func init() {
	// cmd starts a program with the name as typed, so on Windows it is "rustc", not "rustc.exe": the extension is set aside, as tripwireCalled does.
	// A stand-in of writeFakeTool has its script beside it and answers by that.
	self, _ := os.Executable()
	if strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe") == "rustc" && !isFile(strings.TrimSuffix(self, ".exe")+fakeScript) {
		os.Exit(tripwireMain(append([]string{"rustc"}, os.Args[1:]...)))
	}
	if len(os.Args) > 2 && os.Args[1] == "lanecheck" { // P185: exit 0 when a separate process can take the compile lane now
		lane := &OsLock{path: os.Args[2]}
		if lane.acquire() {
			lane.release()
			os.Exit(0)
		}
		os.Exit(1)
	}
}

// TestP120: a test step whose refused compile its shell swallows is red, and a step that compiles nothing still passes.
func TestP120(t *testing.T) {
	binary, err := os.ReadFile(exePath(t))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
	saved := stepsFile // a run points it into this test's home, which is gone afterwards
	t.Cleanup(func() { stepsFile = saved })
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "rustc"+exeSuffix), binary, 0o755); err != nil {
		t.Fatal(err)
	}
	refusedCmd, cleanCmd := "rustc --crate-name x src/lib.rs || true", "echo nothing compiled" // the step swallows the refusal
	if runtime.GOOS == "windows" {
		refusedCmd = `rustc --crate-name x src\lib.rs || exit /b 0`
	}
	r := newRepo(t)
	r.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	sha := r.commit()
	env := stepEnv(nil).with("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GATE_TRIPWIRE", "test")
	ws := &Workspace{ID: "ws", Kind: "cargo", TimeoutS: 60}
	run := func(key, cmd string) []M {
		return runSteps(M{"id": "0001-job", "repo": r.dir}, []planStep{{Name: "test:1", Class: "test", Key: key, Cmd: cmd, Run: true}},
			false, r.dir, env, t.TempDir(), ws, sha, t.TempDir())
	}
	refused := run("aa11", refusedCmd)
	if len(refused) != 1 || refused[0]["status"] != "fail" || !strings.Contains(str(refused[0], "tail"), "compiles no Rust") {
		t.Fatalf("a compile refused in a test step, swallowed by its shell, was reported as %v", refused)
	}
	clean := run("bb22", cleanCmd)
	if len(clean) != 1 || clean[0]["status"] != "pass" {
		t.Fatalf("a test step that compiles nothing was reported as %v", clean)
	}
}

// exePath is this test binary's path.
func exePath(t *testing.T) string {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// TestP165: an ignored test with no reason is red; a step in which nothing ran and nothing is ignored with a reason is red; a crate with no test passes.
func TestP165(t *testing.T) {
	root := t.TempDir()
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
	saved := stepsFile // a run points it into this test's home, which is gone afterwards
	t.Cleanup(func() { stepsFile = saved })
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	r := newRepo(t)
	r.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	sha := r.commit()
	env := stepEnv(nil)
	ws := &Workspace{ID: "ws", Kind: "cargo", TimeoutS: 60}
	run := func(key, libtest string) []M {
		out := filepath.Join(t.TempDir(), "out.txt")
		if err := os.WriteFile(out, []byte(libtest), 0o644); err != nil {
			t.Fatal(err)
		}
		show := "cat " + out // the step prints the prepared output: type on Windows, which has no cat
		if runtime.GOOS == "windows" {
			show = "type " + out
		}
		return runSteps(M{"id": "0001-job", "repo": r.dir}, []planStep{{Name: "test:1", Class: "test", Key: key, Cmd: show, Run: true}},
			false, r.dir, env, t.TempDir(), ws, sha, t.TempDir())
	}
	const ran = "running 1 test\ntest tests::one ... ok\n"
	const summary = "\ntest result: ok. %d passed; %d failed; %d ignored; 0 measured; %d filtered out; finished in 0.00s\n"
	bare := run("a1", ran+"test tests::other ... ignored\n"+fmt.Sprintf(summary, 1, 0, 1, 0))
	if len(bare) != 1 || bare[0]["status"] != "fail" || !strings.Contains(str(bare[0], "tail"), "tests::other") {
		t.Fatalf("an ignored test with no reason was reported as %v", bare)
	}
	reasoned := run("b2", ran+"test tests::slow ... ignored, needs the network\n"+fmt.Sprintf(summary, 1, 0, 1, 0))
	var named []string
	if len(reasoned) == 1 {
		named, _ = reasoned[0]["ignored"].([]string)
	}
	if len(reasoned) != 1 || reasoned[0]["status"] != "pass" || !slices.Equal(named, []string{"tests::slow"}) {
		t.Fatalf("an ignored test with its reason was reported as %v", reasoned)
	}
	onlyReasoned := run("e5", "running 1 test\ntest tests::slow ... ignored, needs the network\n"+fmt.Sprintf(summary, 0, 0, 1, 0))
	if len(onlyReasoned) != 1 || onlyReasoned[0]["status"] != "pass" {
		t.Fatalf("a step with nothing run and an ignored test with its reason was reported as %v", onlyReasoned)
	}
	nothing := run("c3", "running 0 tests\n"+fmt.Sprintf(summary, 0, 0, 0, 3))
	if len(nothing) != 1 || nothing[0]["status"] != "fail" {
		t.Fatalf("a test step in which no test ran was reported as %v", nothing)
	}
	noTests := run("d4", "running 0 tests\n"+fmt.Sprintf(summary, 0, 0, 0, 0))
	if len(noTests) != 1 || noTests[0]["status"] != "pass" {
		t.Fatalf("a crate with no test in its source was reported as %v", noTests)
	}
}

// TestP185: the compile lane is given back before the tests, which compile nothing, so a test step finds it free (P185, 26 December 2026).
func TestP185(t *testing.T) {
	root := t.TempDir()
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	writeFakeTool(t, fakeBin, "cargo", "exit 0\n", "exit /b 0\r\n")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := newRepo(t)
	r.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[profile.release]\npanic = \"unwind\"\nstrip = \"symbols\"\n")
	r.write("app/Cargo.lock", "version = 4\n")
	r.write("app/src/lib.rs", "")
	noop := "true" // a check that passes and says nothing
	if runtime.GOOS == "windows" {
		noop = "exit /b 0"
	}
	// The paths are quoted for the shell, and written as literal TOML strings so their backslashes stay.
	r.write(".gate.toml", fmt.Sprintf("[workspace.app]\ndir = \"app\"\nbuild = [\"cargo build --locked --release\"]\ntests = ['\"%s\" lanecheck \"%s\"']\n\n[[check]]\nid = \"app-check\"\nworkspace = \"app\"\ncmd = \"%s\"\nreads = [\".\"]\n", self, laneLock().path, noop))
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	sha := r.commit()
	// execute asks for a Class A pass of the workspace's checks, and the job's step list as it was checked: the same as a build's own preflight leaves.
	cfg, _, err := readOnce(r.dir, sha)()
	if err != nil {
		t.Fatal(err)
	}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if doc, err := classARun(r.dir, sha, cfg, []string{"app"}, false, rkey, t.TempDir(), now()+60); err != nil || doc["status"] != "pass" {
		t.Fatalf("the checks did not pass: %v %v", doc, err)
	}
	result := execute(M{"id": "0001-job", "repo": r.dir, "commit": sha, "workspace": "app", "to": "build", "named": "app",
		"steps_digest": cfg.digest()}, t.TempDir(), func() {})
	steps := map[string]M{}
	for _, s := range objs(result["steps"]) {
		steps[str(s, "name")] = s
	}
	if str(steps["build:1"], "status") != "pass" {
		t.Fatalf("the build did not pass, so there is no compile to give back: %v", result)
	}
	if str(steps["test:1"], "status") != "pass" {
		t.Fatalf("a test step that compiles nothing found the compile lane held: %v", steps["test:1"])
	}
}

// isolatedGate points the gate's home and shared folder at folders of this test, so a run writes nothing elsewhere.
func isolatedGate(t *testing.T) {
	root := t.TempDir()
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
}

// leaveFolder ends this process's claim on a folder with the test: Windows removes no file that is still locked. Call it after GATE_HOME is set.
// The file of its steps lies in that home too, so the next test must not find its path.
func leaveFolder(t *testing.T) {
	saved := stepsFile
	t.Cleanup(func() {
		stepsFile = saved
		if held != nil {
			held.leave()
			held = nil
		}
	})
}
