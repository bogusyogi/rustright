package main

import (
	"os"
	"path/filepath"
	"testing"
)

// redirectA21 runs does with one of the process's files sent to a file of the test's, and returns what was written there (attack 21).
func redirectA21(t *testing.T, where **os.File, does func()) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "output")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	saved := *where
	*where = f
	defer func() { *where = saved }()
	does()
	*where = saved
	_ = f.Close()
	raw, _ := os.ReadFile(file)
	return string(raw)
}

// stdoutOfA21 is what does prints to standard output.
func stdoutOfA21(t *testing.T, does func()) string { return redirectA21(t, &os.Stdout, does) }

// stderrOfA21 is what does prints to standard error.
func stderrOfA21(t *testing.T, does func()) string { return redirectA21(t, &os.Stderr, does) }
