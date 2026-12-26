package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func checkSetupDirectoryReadEvidence(t *testing.T, fault int, partial bool) {
	t.Helper()
	cwd := t.TempDir()
	dir := filepath.Join(cwd, "generated")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	member := filepath.Join(dir, "ordinary.txt")
	if partial {
		if err := writeBytes(filepath.Join(dir, "always-here"), []byte("a real visible first entry")); err != nil {
			t.Fatal(err)
		}
	}
	if fault == 1 {
		if err := writeBytes(member, []byte("before enumeration failed")); err != nil {
			t.Fatal(err)
		}
	}
	nowRead := 0
	read := func(path string) ([]os.DirEntry, error) {
		if path == dir {
			nowRead++
			if nowRead == fault {
				failure := errors.New("synthetic directory enumeration fault")
				if partial {
					all, err := os.ReadDir(path)
					if err != nil || len(all) != 2 || all[0].Name() != "always-here" {
						t.Fatalf("fixture needs two actual members and an allocated partial subset: %v (%v)", all, err)
					}
					return all[:1], failure
				}
				return nil, failure
			}
		}
		return os.ReadDir(path)
	}
	old, recent := time.Unix(1_000_000_000, 0), time.Unix(1_100_000_000, 0)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	keep := keptTimes(cwd, []string{"generated"}, read)
	switch fault {
	case 1:
		if err := os.Remove(member); err != nil {
			t.Fatal(err)
		}
	case 2:
		if err := writeBytes(member, []byte("after enumeration failed")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(dir, recent, recent); err != nil {
		t.Fatal(err)
	}
	keep()
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := either(fault != 0, recent, old); nowRead != 2 || !st.ModTime().Equal(want) {
		t.Fatalf("failed sample=%d, reads=%d, directory mtime=%v, want %v", fault, nowRead, st.ModTime(), want)
	}
}

func TestTwoSuccessfulEmptyDirectoryReadsStillRestoreSetupTimestamp(t *testing.T) {
	checkSetupDirectoryReadEvidence(t, 0, false)
}
