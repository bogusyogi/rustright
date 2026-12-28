package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func init() {
	dir := os.Getenv("GATE_TEST_RETAINED_CANCEL_DIR")
	if dir == "" {
		return
	}
	switch os.Getenv("CARGO_CRATE_NAME") {
	case "first_cancel_fixture":
		if err := os.WriteFile(filepath.Join(dir, "first"), nil, 0o600); err != nil {
			os.Exit(9)
		}
		if os.Getenv("GATE_TEST_RETAINED_CANCEL_MODE") == "stop" {
			time.Sleep(15 * time.Second)
		}
		os.Exit(17)
	case "second_cancel_fixture":
		if err := os.WriteFile(filepath.Join(dir, "second"), nil, 0o600); err != nil {
			os.Exit(9)
		}
		os.Exit(0)
	}
}

func TestRetainedCargoCancellationDoesNotRunNextProgram(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const cmd = "cargo test --no-fail-fast --tests"
	c, ok := parseCargoTest(cmd)
	if !ok {
		t.Fatal("Cargo test fixture did not parse")
	}
	for _, stop := range []bool{false, true} {
		t.Run(either(stop, "cancelled", "ordinary-failure"), func(t *testing.T) {
			dir := t.TempDir()
			set := testSet{Exes: []testExe{
				{Name: "first_cancel_fixture", Kind: "test", Exe: exe, Dir: dir},
				{Name: "second_cancel_fixture", Kind: "test", Exe: exe, Dir: dir},
			}}
			if err := writeJSON(testExesFile(dir), map[string]testSet{c.key(): set}); err != nil {
				t.Fatal(err)
			}
			env := stepEnv(nil).with("GATE_TEST_RETAINED_CANCEL_DIR", dir, "GATE_TEST_RETAINED_CANCEL_MODE", either(stop, "stop", "fail"))
			priorEnd, priorStop := endOnStop, stopping.Load()
			endOnStop = true
			stopping.Store(false)
			defer func() { endOnStop = priorEnd; stopping.Store(priorStop) }()
			done := make(chan struct{})
			if stop {
				go func() {
					defer close(done)
					for limit := time.Now().Add(5 * time.Second); time.Now().Before(limit); time.Sleep(5 * time.Millisecond) {
						if isFile(filepath.Join(dir, "first")) {
							stopping.Store(true)
							return
						}
					}
				}()
			} else {
				close(done)
			}
			got, _, timed, handled := runTestExes(cmd, dir, dir, env, filepath.Join(dir, "test.log"), 7)
			<-done
			want := either(stop, stepCancelExit, 101)
			if got != want || timed || !handled || !isFile(filepath.Join(dir, "first")) || isFile(filepath.Join(dir, "second")) == stop {
				t.Errorf("retained stop=%t: code=%d want=%d timed=%t handled=%t first=%t second=%t", stop, got, want, timed, handled, isFile(filepath.Join(dir, "first")), isFile(filepath.Join(dir, "second")))
			}
		})
	}
}
