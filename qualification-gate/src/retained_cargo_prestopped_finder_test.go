package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRetainedCargoAlreadyStoppedCommandStartsNoChild(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const cmd = "cargo test --no-fail-fast --tests"
	c, ok := parseCargoTest(cmd)
	if !ok {
		t.Fatal("Cargo test fixture did not parse")
	}
	for _, alreadyStopped := range []bool{false, true} {
		t.Run(either(alreadyStopped, "already-observed", "ordinary-no-fail-fast"), func(t *testing.T) {
			dir := t.TempDir()
			set := testSet{Exes: []testExe{
				{Name: "first_cancel_fixture", Kind: "test", Exe: exe, Dir: dir},
				{Name: "second_cancel_fixture", Kind: "test", Exe: exe, Dir: dir},
			}}
			if err := writeJSON(testExesFile(dir), map[string]testSet{c.key(): set}); err != nil {
				t.Fatal(err)
			}
			env := stepEnv(nil).with("GATE_TEST_RETAINED_CANCEL_DIR", dir, "GATE_TEST_RETAINED_CANCEL_MODE", "fail")
			priorEnd, priorStop := endOnStop, stopping.Load()
			endOnStop = true
			stopping.Store(alreadyStopped)
			defer func() { endOnStop = priorEnd; stopping.Store(priorStop) }()
			got, _, timed, handled := runTestExes(cmd, dir, dir, env, filepath.Join(dir, "test.log"), 10)
			first, second := isFile(filepath.Join(dir, "first")), isFile(filepath.Join(dir, "second"))
			want := either(alreadyStopped, stepCancelExit, 101)
			if got != want || timed || !handled || first == alreadyStopped || second == alreadyStopped {
				t.Errorf("prelaunch stop=%t: code=%d want=%d timed=%t handled=%t first=%t second=%t", alreadyStopped, got, want, timed, handled, first, second)
			}
		})
	}
}
