package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func checkSetupDirectoryTimestamp(t *testing.T, changed bool) {
	t.Helper()
	cwd := t.TempDir()
	dir := filepath.Join(cwd, "generated")
	joined := filepath.Join(dir, "left - right")
	if err := writeBytes(joined, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	old, recent := time.Unix(1_000_000_000, 0), time.Unix(1_100_000_000, 0)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	keep := keptTimes(cwd, []string{"generated"}, os.ReadDir)
	if changed {
		if err := os.Remove(joined); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"left", "right"} {
			if err := writeBytes(filepath.Join(dir, name), []byte("fixture")); err != nil {
				t.Fatal(err)
			}
		}
	} else if err := writeBytes(joined, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, recent, recent); err != nil {
		t.Fatal(err)
	}
	keep()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := either(changed, recent, old)
	if !info.ModTime().Equal(want) {
		t.Fatalf("directory changed=%v: got timestamp %v, want %v", changed, info.ModTime(), want)
	}
}

func TestSetupRestoresDirectoryTimestampForIdenticalMembership(t *testing.T) {
	checkSetupDirectoryTimestamp(t, false)
}
