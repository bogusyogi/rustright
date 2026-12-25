package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestTestExeOnlyAPlainCargoTestIsRead(t *testing.T) {
	for cmd, ok := range map[string]bool{
		"cargo test --workspace --locked --release --no-run":                               true,
		"TAURI_CONFIG=x cargo test -p a --release --lib -- --nocapture":                    runtime.GOOS != "windows",
		`set TAURI_CONFIG={"bundle":{"resources":null}}&& cargo test -p a --release --lib`: runtime.GOOS == "windows",
		"set A=%B%&& cargo test --release":                                                 false, // only the shell knows its value
		"cargo test --release --bin tool --test-threads":                                   false, // a flag it does not know
		"cargo test --release && echo done":                                                false,
		"cargo test --release --features 'a b'":                                            false,
		"cargo build --release":                                                            false,
		"cargo test --workspace --message-format=json --no-run":                            true,
		"cargo +nightly test --release":                                                    false,
	} {
		if _, got := parseCargoTest(cmd); got != ok {
			t.Errorf("%q: read = %v, want %v", cmd, got, ok)
		}
	}
	if _, _, ok := noRunCommand("cargo test --release --no-run -- --x"); !ok {
		t.Fatal("a plain --no-run build was not asked for Cargo's messages")
	}
	if got, _, _ := noRunCommand("cargo test --release --no-run -- --x"); got != "cargo test --release --no-run "+messageFormat+" -- --x" {
		t.Fatalf("the flag goes before the arguments for the tests: %s", got)
	}
	if _, _, ok := noRunCommand("cargo test --release --no-run --message-format=json"); ok {
		t.Fatal("a build that asks for its own messages is left as it is")
	}
}

func TestTestExeASelectionIsWhatTheBuildAndTheTestsShare(t *testing.T) {
	build, _ := parseCargoTest("cargo test --workspace --locked --offline --release --no-run")
	tests, _ := parseCargoTest("cargo test --workspace --release --locked --lib --bins --tests --no-fail-fast -- --nocapture x")
	if build.selection() != "--workspace --release" || tests.selection() != build.selection() {
		t.Fatalf("selections: %q %q", build.selection(), tests.selection())
	}
	if !reflect.DeepEqual(tests.tail, []string{"--nocapture", "x"}) || !tests.fail {
		t.Fatalf("the arguments for the tests: %v, no-fail-fast %v", tests.tail, tests.fail)
	}
	lib, bin, it, bench := testExe{Name: "a", Kind: "lib"}, testExe{Name: "a", Kind: "bin"}, testExe{Name: "it", Kind: "test"}, testExe{Name: "b", Kind: "bench"}
	all, _ := parseCargoTest("cargo test --release")
	one, _ := parseCargoTest("cargo test --release --test it")
	for _, c := range []struct {
		test cargoTest
		exe  testExe
		want bool
	}{{all, lib, true}, {all, bin, true}, {all, bench, false}, {tests, it, true}, {tests, bench, false}, {one, it, true}, {one, lib, false}} {
		if got := c.test.wanted(c.exe); got != c.want {
			t.Errorf("%v runs %v: %v, want %v", c.test, c.exe, got, c.want)
		}
	}
}

func TestTestExePackagesAreNamedInEitherSpelling(t *testing.T) {
	for id, want := range map[string][2]string{
		"path+file:///w/crates/core#core_lib@0.2.0":   {"core_lib", "0.2.0"},
		"path+file:///w/crates/core#0.2.0":            {"core", "0.2.0"},
		"core_lib 0.2.0 (path+file:///w/crates/core)": {"core_lib", "0.2.0"},
	} {
		if name, version := packageOf(id, "/w/crates/core/Cargo.toml"); name != want[0] || version != want[1] {
			t.Errorf("%s: %s %s, want %v", id, name, version, want)
		}
	}
}

func TestTestExeTheLogIsReadAsAPersonReadsItAndKeepsTheTestExecutables(t *testing.T) {
	dir := filepath.ToSlash(t.TempDir()) // written into JSON below, where a backslash starts an escape
	log := filepath.Join(dir, "b.log")
	lines := []string{
		"$ cargo test --no-run",
		"   Compiling a v0.1.0",
		`{"reason":"compiler-artifact","package_id":"path+file://` + dir + `/a#0.1.0","manifest_path":"` + dir + `/a/Cargo.toml","target":{"name":"a","kind":["lib"],"doctest":true},"profile":{"test":false},"executable":null}`,
		`{"reason":"compiler-artifact","package_id":"path+file://` + dir + `/a#0.1.0","manifest_path":"` + dir + `/a/Cargo.toml","target":{"name":"a","kind":["lib"],"doctest":true},"profile":{"test":true},"executable":"` + dir + `/t/a-1"}`,
		`{"reason":"compiler-message","message":{"rendered":"warning: unused\n"}}`,
		`{"reason":"build-finished","success":true}`,
		"  Executable unittests src/lib.rs",
	}
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exes, lib, err := readNoRunLog(log, dir)
	if err != nil || !lib || len(exes) != 1 {
		t.Fatalf("%v %v %v", exes, lib, err)
	}
	want := testExe{Name: "a", Kind: "lib", Exe: dir + "/t/a-1", Dir: "a", Pkg: "a", Version: "0.1.0"}
	if exes[0] != want {
		t.Fatalf("got %+v, want %+v", exes[0], want)
	}
	text, _ := os.ReadFile(log)
	if string(text) != "$ cargo test --no-run\n   Compiling a v0.1.0\nwarning: unused\n  Executable unittests src/lib.rs\n" {
		t.Fatalf("the log a person reads:\n%s", text)
	}
}

// L335: a test step that names one program by name passed when the build had made no such program: nothing ran.
func TestATestProgramNamedAndNotBuiltIsNoPass(t *testing.T) {
	target := t.TempDir()
	self, err := os.Executable() // this program runs, and has no test of the name asked for below
	if err != nil {
		t.Fatal(err)
	}
	built := testSet{Exes: []testExe{{Name: "there", Kind: "test", Exe: self}}}
	if err := writeJSON(testExesFile(target), map[string]testSet{"--release": built}); err != nil {
		t.Fatal(err)
	}
	run := func(cmd string) (int, string) {
		log := filepath.Join(target, "log")
		_ = os.Remove(log)
		code, _, _, handled := runTestExes(cmd, target, target, Env{}, log, 60)
		if !handled {
			t.Fatalf("%s was not read", cmd)
		}
		return code, readText(log)
	}
	if code, log := run("cargo test --release --test there --test gone -- -test.run=NoSuchTest"); code == 0 || !strings.Contains(log, "gate: no test program gone") {
		t.Errorf("a test program that was never built: exit %d\n%s", code, log)
	}
	if code, log := run("cargo test --release --lib"); code != 0 { // every crate is asked for its library's tests, and one may have none
		t.Errorf("a kind of program that the crate has none of: exit %d\n%s", code, log)
	}
}

// The passes of 0.6.36, whose doctests ran without --locked, are not taken for a test build that may hold a library's; every other step's still are.
func TestTestExeOnlyTestBuildsThatMayHoldALibraryAreKeyedAnew(t *testing.T) {
	for cmd, anew := range map[string]bool{
		"cargo test -p a --locked --release --no-run --lib --bins --tests": true,
		"cargo test -p a --locked --release --no-run":                      true,
		"cargo test -p a --locked --release --no-run --tests":              true, // Cargo builds the library's own tests with these
		"cargo test -p a --locked --release --test it --no-run":            false,
		"cargo test -p a --locked --release --doc":                         false,
		"cargo test -p a --locked --release --no-fail-fast --lib":          false,
		"cargo build -p a --locked --release":                              false,
		"cargo clippy -p a --all-targets --no-deps --locked --release":     false,
	} {
		if got := keyedCmd(cmd, false) != cmd; got != anew {
			t.Errorf("%q is keyed anew: %v, want %v", cmd, got, anew)
		}
	}
}
