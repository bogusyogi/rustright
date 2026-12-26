package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestP048NoAccountHomeReadsNoRecord proves that with no account home a record of the gate's home, in the folder the command runs in,
// is not read: the home is named as none (P048, 26 December 2026).
func TestP048NoAccountHomeReadsNoRecord(t *testing.T) {
	noAccountHomeT(t)
	t.Setenv("GATE_HOME", "")
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	record, err := json.Marshal(M{"home": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	rel := homeFile() // relative, as the account home is empty
	if err := os.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rel, record, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := recordedHome(); got != "" {
		t.Errorf("with no account home, a record in the folder was read: home %q", got)
	}
}

// TestP116DeadHelpersAreNotWritten is a guard, since a deletion has no behaviour to test: the two helpers that nothing read are not
// back in this package's source (P116, 26 December 2026).
func TestP116DeadHelpersAreNotWritten(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	needles := []string{"func " + "cratesOf(", "func " + "captureLockJSON("}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range needles {
			if strings.Contains(string(raw), n) {
				t.Errorf("%s is back in %s", n, f)
			}
		}
	}
}

// TestCargoAbsentCSaysNoCargoWhenNoneIsOnPath proves a step whose Cargo is missing says so, and names no script, when the PATH holds no
// cargo at all (f117440, 26 December 2026). The script branch itself is TestMutantCargoShim, on Windows only.
func TestCargoAbsentCSaysNoCargoWhenNoneIsOnPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if got := cargoAbsentC(); got != "cargo is not installed on this machine" {
		t.Errorf("no cargo on the PATH is said as %q", got)
	}
}
