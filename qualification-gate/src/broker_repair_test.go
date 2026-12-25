package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The test binary is the rustc a step finds on PATH: as rustc it runs the real tripwire, which refuses the compile (P120).
func init() {
	if len(os.Args) > 1 && os.Args[1] == "rustc" {
		os.Exit(tripwireMain(os.Args[1:]))
	}
}

// TestP120: a test step whose refused compile its shell swallows is red, and a step that compiles nothing still passes.
func TestP120(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the step runs through a shell script: not applicable on Windows")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
	t.Setenv("GATE_HOME", t.TempDir())
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "rustc"), []byte(fmt.Sprintf("#!/bin/sh\nexec %q rustc \"$@\"\n", self)), 0o755); err != nil {
		t.Fatal(err)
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
	refused := run("aa11", "rustc --crate-name x src/lib.rs || true")
	if len(refused) != 1 || refused[0]["status"] != "fail" || !strings.Contains(str(refused[0], "tail"), "compiles no Rust") {
		t.Fatalf("a compile refused in a test step, swallowed by its shell, was reported as %v", refused)
	}
	clean := run("bb22", "echo nothing compiled")
	if len(clean) != 1 || clean[0]["status"] != "pass" {
		t.Fatalf("a test step that compiles nothing was reported as %v", clean)
	}
}

// TestP165: a Rust test step in which no test ran is red, and so is an ignored test the repository does not list with a reason; a crate with no test passes.
func TestP165(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the step runs through a shell command: not applicable on Windows")
	}
	root := t.TempDir()
	sharedRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { sharedRoot = fixedRoot })
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write(ignoredTestsFile, "tests::slow | needs the network\n")
	r.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	sha := r.commit()
	env := stepEnv(nil)
	ws := &Workspace{ID: "ws", Kind: "cargo", TimeoutS: 60}
	run := func(key, libtest string) []M {
		out := filepath.Join(t.TempDir(), "out.txt")
		if err := os.WriteFile(out, []byte(libtest), 0o644); err != nil {
			t.Fatal(err)
		}
		return runSteps(M{"id": "0001-job", "repo": r.dir}, []planStep{{Name: "test:1", Class: "test", Key: key, Cmd: "cat " + out, Run: true}},
			false, r.dir, env, t.TempDir(), ws, sha, t.TempDir())
	}
	const ran = "running 1 test\ntest tests::one ... ok\n"
	const summary = "\ntest result: ok. %d passed; %d failed; %d ignored; 0 measured; %d filtered out; finished in 0.00s\n"
	unlisted := run("a1", ran+"test tests::other ... ignored, no reason\n"+fmt.Sprintf(summary, 1, 0, 1, 0))
	if len(unlisted) != 1 || unlisted[0]["status"] != "fail" {
		t.Fatalf("an ignored test that no list gives a reason for was reported as %v", unlisted)
	}
	listed := run("b2", ran+"test tests::slow ... ignored, needs the network\n"+fmt.Sprintf(summary, 1, 0, 1, 0))
	if len(listed) != 1 || listed[0]["status"] != "pass" {
		t.Fatalf("an ignored test listed with its reason was reported as %v", listed)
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
