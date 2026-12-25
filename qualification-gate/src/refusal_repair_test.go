package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// stderrOf is what fn writes to standard error.
func stderrOf(t *testing.T, fn func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = write
	fn()
	os.Stderr = saved
	_ = write.Close()
	out, _ := io.ReadAll(read)
	_ = read.Close()
	return string(out)
}

// P211: a refusal with no reason still says why. The move-retry path refuses with an empty reason once the files are back.
func TestP211RefusalNamesItsReason(t *testing.T) {
	var code int
	out := stderrOf(t, func() { code = refused(&parsed{flag: map[string]bool{}}, refusal{""}) })
	if code != exitUsage {
		t.Errorf("exit = %d, want %d", code, exitUsage)
	}
	if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "refused:")) == "" {
		t.Errorf("the refusal printed no reason: %q", out)
	}
}

// P211: an unknown --to is refused with a message, not with exit 2 alone.
func TestP211UnknownToSaysSo(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	r := newRepo(t)
	r.write("a.txt", "x\n")
	r.commit()
	var code int
	out := stderrOf(t, func() { code = cmdStored([]string{"--to", "bogus", "--workspace", "app", r.dir}) })
	if code != exitUsage {
		t.Errorf("exit = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(out, "bogus") {
		t.Errorf("the refusal does not name the stage it was given: %q", out)
	}
}
