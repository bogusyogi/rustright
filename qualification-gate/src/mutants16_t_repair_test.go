package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// noAccountHomeT makes the account have no home, as a user missing from the system's records has none, until the test ends.
func noAccountHomeT(t *testing.T) {
	t.Helper()
	saved := accountHome
	t.Cleanup(func() { accountHome = saved })
	accountHome = func() string { return "" }
}

// Mutant 78 (cli.go installSelf): a gate whose own path cannot be read, as without /proc, is an error, and installs nothing.
func TestMutant78InstallSelfWithoutItsPathIsAnError(t *testing.T) {
	saved := executableOf
	t.Cleanup(func() { executableOf = saved })
	executableOf = func() (string, error) { return "", errors.New("no /proc/self/exe") }
	dst := filepath.Join(t.TempDir(), "gate")
	if refused, err := installSelf(dst); err == nil || refused != "" {
		t.Fatalf("an install whose own path is unknown: refused %q, err %v; want an error", refused, err)
	}
	if exists(dst) {
		t.Error("an install whose own path is unknown put a file in place")
	}
	executableOf = saved
	if refused, err := installSelf(dst); err != nil || (refused == "" && !exists(dst)) {
		t.Fatalf("the same install with the path known: refused %q, err %v, installed %v", refused, err, exists(dst))
	}
}

// Mutant 105 (cli.go cliMain): a refused account is named on stderr with exit 1, not refused silently.
func TestMutant105NoAccountHomeSaysWhyAndExits(t *testing.T) {
	noAccountHomeT(t)
	t.Setenv("GATE_HOME", "")
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("HOME", t.TempDir())
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = write
	code := cliMain([]string{"version"})
	os.Stderr = saved
	_ = write.Close()
	out, _ := io.ReadAll(read)
	_ = read.Close()
	if code != exitFailed || !strings.Contains(string(out), "no home folder") {
		t.Errorf("no account home: exit %d, stderr %q; want exit %d and the reason", code, out, exitFailed)
	}
}

// Mutant 394 (util.go accountProblem): GATE_HOME alone is enough for the gate to run without an account home, and without it the gate refuses.
func TestMutant394GateHomeAloneNeedsNoAccountHome(t *testing.T) {
	noAccountHomeT(t)
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GATE_HOME", t.TempDir())
	if why := accountProblem(); why != "" {
		t.Fatalf("GATE_HOME is set and the gate still refused: %s", why)
	}
	t.Setenv("GATE_HOME", "")
	if why := accountProblem(); why == "" {
		t.Error("no account home and no GATE_HOME: the gate did not refuse")
	}
}

// Mutant 170 (dispatch.go pollRun): a run GitHub shows after its window is not found, so a second start is not taken for it.
func TestMutant170ARunShownAfterItsWindowIsNotFound(t *testing.T) {
	savedWait, savedEvery := runAppearWait, runLookEvery
	t.Cleanup(func() { runAppearWait, runLookEvery = savedWait, savedEvery })
	runLookEvery = 5 * time.Millisecond
	shownAt := func(d time.Duration) func() (int64, error) {
		start := time.Now()
		return func() (int64, error) {
			if time.Since(start) < d {
				return 0, nil
			}
			return 9, nil
		}
	}
	runAppearWait = 500 * time.Millisecond
	if id, err := pollRun(shownAt(150 * time.Millisecond)); id != 9 || err != nil {
		t.Fatalf("a run shown within its window: %d, %v; want run 9", id, err)
	}
	runAppearWait = 100 * time.Millisecond
	if id, _ := pollRun(shownAt(300 * time.Millisecond)); id != 0 {
		t.Errorf("a run shown after its window was found: %d", id)
	}
}
