package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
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
	alone, _ := parseCargoTest("cargo test --release --tests") // "all targets that have the test = true manifest flag" (cargo test --help)
	for _, c := range []struct {
		test cargoTest
		exe  testExe
		want bool
	}{{all, lib, true}, {all, bin, true}, {all, bench, false}, {tests, it, true}, {tests, bench, false}, {one, it, true}, {one, lib, false}, {alone, lib, true}, {alone, bin, true}, {alone, it, true}, {alone, bench, false}} {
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

// TestAProgramOfAStep is no test: TestAFailedStepNamesEachProgram starts this program again, and it does what the package it is told to be of does.
func TestAProgramOfAStep(t *testing.T) {
	switch os.Getenv("CARGO_PKG_NAME") {
	case "fails":
		fmt.Println("thread main panicked: the shop is shut")
		os.Exit(7)
	case "fails-loudly":
		for i := range 200 {
			fmt.Println("noise", i, strings.Repeat("x", 100))
		}
		fmt.Println("the last word of the loud one")
		os.Exit(9)
	case "silent":
		os.Exit(3)
	case "passes":
		for i := range 60 {
			fmt.Println("test number", i, "... ok")
		}
		os.Exit(0)
	case "windows-status":
		status := uint32(0xC0000139)
		os.Exit(int(status))
	case "killed":
		self, _ := os.FindProcess(os.Getpid())
		_ = self.Kill()
		time.Sleep(time.Minute)
	case "hangs":
		fmt.Println("waiting for a lock")
		time.Sleep(time.Minute)
	}
}

// A test program that failed was hidden by the output of a later one that passed, and its exit code was kept nowhere (RightKit's hosted Windows, 25 December 2026).
func TestAFailedStepNamesEachProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	step := func(flags string, limit float64, pkgs ...string) (code int, timedOut bool, tail, log string) {
		t.Helper()
		target := t.TempDir()
		var set testSet
		for _, pkg := range pkgs { // each has a path of its own, as Cargo's have
			exe := filepath.Join(folder, pkg+exeSuffix)
			if !isFile(exe) {
				if err := copyFile(self, exe); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(exe, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			set.Exes = append(set.Exes, testExe{Name: pkg, Kind: "test", Exe: exe, Pkg: pkg})
		}
		if err := writeJSON(testExesFile(target), map[string]testSet{"--release": set}); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(target, "log")
		code, _, timedOut, handled := runTestExes("cargo test --release "+flags+"--tests -- -test.run=TestAProgramOfAStep", target, target, Env{}, logPath, limit)
		if !handled {
			t.Fatal("the step was not read")
		}
		return code, timedOut, logTail(logPath), readText(logPath)
	}
	status := func(code uint32) string {
		return either(runtime.GOOS == "windows", fmt.Sprintf("exit status 0x%08X", code), fmt.Sprintf("exit status %d", code))
	}
	named := func(pkg, how string) string {
		return "gate: FAILED " + filepath.Join(folder, pkg+exeSuffix) + ": " + how
	}
	has := func(what, text string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q:\n%s", what, want, text)
			}
		}
	}

	code, timedOut, tail, _ := step("--no-fail-fast ", 60, "fails", "passes")
	if code != 101 || timedOut {
		t.Errorf("a failure and then a pass: exit %d, timed out %v", code, timedOut)
	}
	has("a failure before a program that passes with 60 lines", tail, named("fails", status(7)), "the shop is shut")

	code, _, tail, _ = step("--no-fail-fast ", 60, "fails", "passes", "fails-loudly", "silent", "passes")
	if _, report, _ := strings.Cut(tail, "gate: FAILED "); code != 101 || strings.Contains(report, "... ok") || strings.Contains(report, "noise 100 ") {
		t.Errorf("three failures: exit %d\n%s", code, tail)
	}
	has("three failures", tail, named("fails", status(7)), "the shop is shut", named("fails-loudly", status(9)), "the last word of the loud one", named("silent", status(3)))

	code, _, tail, log := step("", 60, "fails", "passes")
	if code != 101 || strings.Contains(log, "... ok") {
		t.Errorf("without --no-fail-fast the step ends at the first failure: exit %d\n%s", code, log)
	}
	has("a step that ends at its first failure", tail, named("fails", status(7)))

	code, timedOut, tail, log = step("--no-fail-fast ", 3, "fails", "hangs", "passes")
	if code != 124 || !timedOut || strings.Contains(log, "... ok") {
		t.Errorf("a program over the time: exit %d, timed out %v\n%s", code, timedOut, log)
	}
	has("a failure and then a program over the time", tail, named("fails", status(7)), "the shop is shut", named("hangs", "timed out"), "waiting for a lock")
	if strings.Contains(tail, named("hangs", "exit")) {
		t.Errorf("a program that was stopped is told as one that ended:\n%s", tail)
	}

	if code, _, _, log = step("--no-fail-fast ", 60, "passes"); code != 0 || strings.Contains(log, "FAILED") {
		t.Errorf("a step that passes: exit %d\n%s", code, log)
	}
	if runtime.GOOS == "windows" {
		_, _, tail, _ = step("--no-fail-fast ", 60, "windows-status", "passes")
		has("a program Windows could not load", tail, named("windows-status", "exit status 0xC0000139"))
	} else {
		_, _, tail, _ = step("--no-fail-fast ", 60, "killed", "passes")
		has("a program that was killed", tail, named("killed", "signal: killed"))
	}
	for _, n := range []int{27, 45} { // the screen is bounded, the log is not
		_, _, tail, log = step("--no-fail-fast ", 60, append(slices.Repeat([]string{"fails"}, n), "passes")...)
		if saved, shown := strings.Count(log, "gate: FAILED "), strings.Count(tail, "gate: FAILED "); saved != n || shown < min(n, 27) {
			t.Errorf("%d failed, the log names %d and the screen %d:\n%s", n, saved, shown, tail)
		}
		has("the end of a step with many failures", tail, fmt.Sprintf("gate: %d of %d test programs failed", n, n+1), "The log names every one")
	}
}

// The log was read whole before each program, the ones that pass too (floof's review of 25 December 2026). What is read must not grow with it.
func TestALongLogIsNotReadWhole(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	logPath := filepath.Join(target, "log")
	const long = 32 << 20
	if err := os.WriteFile(logPath, bytes.Repeat([]byte("test one of many ... ok, and it says a lot about it\n"), long/52), 0o644); err != nil {
		t.Fatal(err)
	}
	took := func(pkgs ...string) (code int, bytes uint64) {
		var set testSet
		for _, pkg := range pkgs {
			set.Exes = append(set.Exes, testExe{Name: pkg, Kind: "test", Exe: self, Pkg: pkg})
		}
		if err := writeJSON(testExesFile(target), map[string]testSet{"--release": set}); err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		code, _, _, _ = runTestExes("cargo test --release --no-fail-fast --tests -- -test.run=TestAProgramOfAStep", target, target, Env{}, logPath, 60)
		runtime.ReadMemStats(&after)
		return code, after.TotalAlloc - before.TotalAlloc
	}
	if code, used := took("passes", "passes", "passes", "passes"); code != 0 || used > long/8 {
		t.Errorf("four programs that pass: exit %d, %d bytes were used beside a log of %d", code, used, long)
	}
	if code, used := took("passes", "fails", "passes"); code != 101 || used > long/8 {
		t.Errorf("one that fails: exit %d, %d bytes were used beside a log of %d", code, used, long)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	tail := logTail(logPath)
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > long/8 || !strings.Contains(tail, "the shop is shut") {
		t.Errorf("the end of the log: %d bytes were used\n%s", used, tail)
	}
}

// To Cargo a proc-macro crate is a library: `--lib` tests it. Gate built its tests and left them out: no program ran, and that passed (audits of 26 December 2026).
func TestAMacroCratesTestsAreALibrarys(t *testing.T) {
	dir := filepath.ToSlash(t.TempDir())
	all, _ := parseCargoTest("cargo test -p m --release --lib --bins --tests")
	for kind, want := range map[string]string{`"proc-macro"`: "lib", `"lib"`: "lib", `"cdylib","rlib"`: "lib", `"bin"`: "bin", `"test"`: "test", `"bench"`: "bench", `"example"`: "example"} {
		log := filepath.Join(dir, "b.log")
		line := `{"reason":"compiler-artifact","package_id":"path+file:///w/m#0.1.0","manifest_path":"` + dir + `/m/Cargo.toml","executable":"` + dir + `/t/m-1","target":{"name":"m","kind":[` + kind + `]},"profile":{"test":true}}`
		if err := os.WriteFile(log, []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		exes, _, err := readNoRunLog(log, dir)
		if err != nil || len(exes) != 1 || exes[0].Kind != want {
			t.Errorf("%s: %v %v, want %s", kind, exes, err, want)
			continue
		}
		// An example is in the list only when its manifest says test = true, and Cargo's --tests then runs it.
		if ran := all.wanted(exes[0]); ran != (want != "bench") {
			t.Errorf("%s: the derived test step runs it: %v", kind, ran)
		}
	}
}

// Two steps of one selection keep one list. When the last build made fewer kinds of program than the tests ask for, the rest did not run, and that passed.
func TestATestStepAsksForNoMoreThanWasBuilt(t *testing.T) {
	target := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		build, tests string
		pass         bool
	}{
		{"cargo test --release --no-run", "cargo test --release", true},
		{"cargo test --release --no-run", "cargo test --release --lib --bins --tests", true},
		{"cargo test --release --lib --bins --tests --no-run", "cargo test --release --no-fail-fast --lib --bins --tests", true},
		{"cargo test --release --lib --bins --tests --no-run", "cargo test --release", true},
		{"cargo test --release --tests --no-run", "cargo test --release --lib", true}, // Cargo's --tests is the library and the programs too
		{"cargo test --release --all-targets --no-run", "cargo test --release --lib --test it", true},
		{"cargo test --release --lib --no-run", "cargo test --release --lib", true},
		{"cargo test --release --test it --no-run", "cargo test --release --test it", true},
		{"cargo test --release --test it --no-run", "cargo test --release --doc", true}, // the doctests ran as it was built
		{"cargo test --release --bins --no-run", "cargo test --release --bin it", true},
		{"cargo test --release --tests --no-run", "cargo test --release --bins", true},
		{"cargo test --release --tests --no-run", "cargo test --release --test it", true},
		{"cargo test --release --tests --no-run", "cargo test --release --benches", false},
		{"cargo test --release --lib --no-run", "cargo test --release", false},
		{"cargo test --release --test it --no-run", "cargo test --release --lib", false},
		{"cargo test --release --test it --no-run", "cargo test --release", false},
		{"cargo test --release --lib --no-run", "cargo test --release --lib --bins --tests", false},
		{"cargo test --release --lib --no-run", "cargo test --release --tests", false},
	} {
		built, _ := parseCargoTest(c.build)
		if err := writeJSON(testExesFile(target), map[string]testSet{built.selection(): {Asked: built.asked(), Exes: []testExe{{Name: "it", Kind: "test", Exe: self}, {Name: "it", Kind: "bin", Exe: self}}}}); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(target, "log")
		_ = os.Remove(log)
		code, _, _, handled := runTestExes(c.tests+" -- -test.run=NoSuchTest", target, target, Env{}, log, 60)
		if !handled || (code == 0) != c.pass || !c.pass && !strings.Contains(readText(log), "was not built") {
			t.Errorf("built by %q, asked by %q: exit %d, handled %v\n%s", c.build, c.tests, code, handled, readText(log))
		}
	}
}

// The list of programs says what the build was asked for, or the rule above has nothing to go by.
func TestTheKeptProgramsSayWhatWasAskedFor(t *testing.T) {
	target := t.TempDir()
	log := filepath.Join(target, "log")
	for cmd, want := range map[string][]string{
		"cargo test --release --no-run":                           nil,
		"cargo test --release --test it --lib --no-run":           {"test it", "lib"},
		"cargo test -p a --release --lib --bins --tests --no-run": {"lib", "bin", "tests"},
	} {
		if err := os.WriteFile(log, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		c, _ := parseCargoTest(cmd)
		_ = os.Remove(testExesFile(target))
		if why := keepTestExes(c, target, target, log, Env{}, func() float64 { return 60 }); why != "" {
			t.Fatal(why)
		}
		all := map[string]testSet{}
		if _, there := all[c.selection()]; !readJSONInto(testExesFile(target), &all) || there {
			t.Fatalf("%s: no list was written", cmd)
		}
		kept, there := all[c.selection()]
		if got := kept.Asked; !there || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
}
