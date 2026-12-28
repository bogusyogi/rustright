package main

import (
	"path/filepath"
	"testing"
)

func TestRetainedAlreadyStoppedCommandsCannotBorrowEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		normal        int
	}{
		{"outputless", "cargo test --lib", 0},
		{"explicit-doctest", "cargo test --doc", 0},
		{"explicit-no-run", "cargo test --no-run", 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c, ok := parseCargoTest(tc.command)
			if !ok {
				t.Fatal("Cargo control was not recognized")
			}
			if err := writeJSON(testExesFile(dir), map[string]testSet{c.key(): {}, c.docKey(): {Lib: true}}); err != nil {
				t.Fatal(err)
			}
			priorEnd, priorStop := endOnStop, stopping.Load()
			defer func() { endOnStop = priorEnd; stopping.Store(priorStop) }()
			endOnStop = true
			for _, stopped := range []bool{false, true} {
				stopping.Store(stopped)
				got, _, timed, handled := runTestExes(tc.command, dir, dir, Env{}, filepath.Join(dir, "test.log"), 10)
				want := either(stopped, stepCancelExit, tc.normal)
				if got != want || timed || !handled {
					t.Errorf("already observed stop=%t: code=%d want=%d timed=%t handled=%t", stopped, got, want, timed, handled)
				}
			}
		})
	}
}
