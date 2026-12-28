package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetainedCargoExpiredBudgetDoesNotInvokeTestProgram(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const cmd = "cargo test --no-fail-fast --tests"
	c, ok := parseCargoTest(cmd)
	if !ok {
		t.Fatal("Cargo test fixture did not parse")
	}
	for _, expired := range []bool{false, true} {
		t.Run(either(expired, "already-expired", "live-budget"), func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("GATE_HOME", filepath.Join(dir, "gate-home"))
			set := testSet{Exes: []testExe{
				{Name: "second_cancel_fixture", Kind: "test", Exe: exe, Dir: dir},
			}}
			if err := writeJSON(testExesFile(dir), map[string]testSet{c.key(): set}); err != nil {
				t.Fatal(err)
			}
			env, log := stepEnv(nil).with("GATE_TEST_RETAINED_CANCEL_DIR", dir), filepath.Join(dir, "test.log")
			pathBefore := env["PATH"]
			code, _, timed, handled := runTestExes(cmd, dir, dir, env, log, either(expired, 0.0, 10.0))
			if env["PATH"] != pathBefore {
				t.Errorf("a private per-executable path escaped into the caller environment")
			}
			text := readText(log)
			invoked := strings.Contains(text, "\n$ "+exe+"\n")
			marked := isFile(filepath.Join(dir, "second"))
			if expired && !strings.Contains(text, "no time remained before the next retained test executable") {
				t.Errorf("prelaunch timeout lacks its cause: %q", text)
			}
			if !handled || timed != expired || code != either(expired, 124, 0) || invoked == expired || marked == expired {
				t.Errorf("expired=%t: code=%d timed=%t handled=%t launcher called=%t child ran=%t", expired, code, timed, handled, invoked, marked)
			}
		})
	}
}
