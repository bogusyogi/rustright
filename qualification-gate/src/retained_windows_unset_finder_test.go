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

// This executable stands in for rustc only when intentionally launched by
// the fixture; unlike cmd's IF DEFINED it can tell empty from absent.
func init() {
	if os.Getenv("GATE_TEST_RUSTC_ENV_LOOKUP") != "fixture" {
		return
	}
	_, found := os.LookupEnv("GATE_UNSET_FIXTURE")
	fmt.Print(either(found, "present", "missing"))
	os.Exit(0)
}

func TestRetainedCargoEmptyAssignmentMatchesNativeShell(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := copyFile(exe, filepath.Join(dir, "rustc"+exeSuffix)); err != nil {
		t.Fatal(err)
	}
	env := stepEnv(nil).with("PATH", dir, "GATE_TEST_RUSTC_ENV_LOOKUP", "fixture", "GATE_UNSET_FIXTURE", "old")
	const log = `{"reason":"compiler-artifact","package_id":"fixture 0.1.0 (path+file:///fixture)","manifest_path":"Cargo.toml","executable":"fixture","target":{"kind":["test"],"name":"fixture"},"profile":{"test":true}}`
	for _, unset := range []bool{false, true} {
		cmd := "cargo test --lib --no-run"
		if unset {
			cmd = either(runtime.GOOS == "windows", "set GaTe_UnSeT_FiXtUrE=&& ", "GATE_UNSET_FIXTURE= ") + cmd
		}
		c, ok := parseCargoTest(cmd)
		if !ok {
			t.Fatalf("fixture did not parse: %s", cmd)
		}
		if why := keepTestExes(c, dir, dir, writeLog(t, log+"\n"+cargoFinishedFixture), env, func() float64 { return 10 }); why != "" {
			t.Fatal(why)
		}
		var sets map[string]testSet
		readJSONInto(testExesFile(dir), &sets)
		if want := either(unset && runtime.GOOS == "windows", "missing", "present"); sets[c.key()].LibDir != want {
			t.Errorf("native subprocess presence of %q: %q want %q", cmd, sets[c.key()].LibDir, want)
		}
	}
	if !slices.ContainsFunc(env.with("RUSTC_WRAPPER", "").list(), func(e string) bool { return strings.EqualFold(e, "RUSTC_WRAPPER=") }) {
		t.Fatal("generic Env.with must keep Gate's explicit empty wrapper override")
	}
}
