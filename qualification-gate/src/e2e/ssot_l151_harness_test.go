package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestL151TheRunInside is the test the harness runs inside TestL151 below, and nothing in an ordinary run: it
// fails or holds only when that test asks for it.
func TestL151TheRunInside(t *testing.T) {
	switch os.Getenv("GATE_L151_INSIDE") {
	case "fail":
		t.Fatal("asked to fail")
	case "hold":
		time.Sleep(time.Hour)
	}
}

// L151: the harness skipped its cleanup on exit and left 775 program folders, about 10 GB, on the cloud machine.
// The harness is compiled as the test program it is and run with a temporary folder of its own. A run whose test
// fails removes its programs itself. A run ended by the test timeout cannot: the testing package panics and no
// code of the run's own runs again. So the folder it left must be reported here (the control: this test can see
// a leftover), and the next run, an ordinary passing one, must remove it and leave none of its own. A folder a
// live run owns, and a new one whose owner is not named yet, are never removed; an old one without an owner is.
func TestL151ARunLeavesNoProgramsAndTheNextRunRemovesWhatADeadOneLeft(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	bin := filepath.Join(work, "harness"+exeExt)
	env := []string{"GOFLAGS=-buildvcs=false"}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "GATE_E2E_BINS" && name != "GOFLAGS" { // the run builds programs of its own
			env = append(env, kv)
		}
	}
	build := exec.Command("go", "test", "-c", "-trimpath", "-o", bin, ".")
	build.Env = env
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compiling the harness: %v\n%s", err, out)
	}
	tmp := filepath.Join(work, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(inside string, args ...string) (int, string, []string) {
		c := exec.Command(bin, append(args, "-test.run=^TestL151TheRunInside$")...)
		c.Env = append(append([]string{}, env...), "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp, "GATE_L151_INSIDE="+inside)
		out, _ := c.CombinedOutput()
		left, _ := filepath.Glob(filepath.Join(tmp, "gate-e2e-bins-*"))
		for i := range left {
			left[i] = filepath.Base(left[i])
		}
		sort.Strings(left)
		return c.ProcessState.ExitCode(), string(out), left
	}

	// a run whose test fails keeps its exit status and removes its programs itself
	if code, out, left := run("fail"); code != 1 || !strings.Contains(out, "asked to fail") || len(left) != 0 {
		t.Fatalf("a run whose test fails: exit %d, left %v\n%s", code, left, out)
	}

	// three folders stand in the way: one a live run owns (this process), a new one with no owner named yet, and
	// an old one with none
	live, young, old := "gate-e2e-bins-live", "gate-e2e-bins-young", "gate-e2e-bins-old"
	for _, name := range []string{live, young, old} {
		if err := os.MkdirAll(filepath.Join(tmp, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, live, "owner"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(tmp, old), longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	// the run the timeout ends dies with its programs in place: the leftover is seen and named
	code, out, left := run("hold", "-test.timeout=3s")
	if code == 0 || !strings.Contains(out, "panic: test timed out after 3s") {
		t.Fatalf("the run was meant to end by the test timeout: exit %d\n%s", code, out)
	}
	var dead string
	for _, name := range left {
		if name != live && name != young {
			if name == old || dead != "" {
				t.Fatalf("after the run the timeout ended: %v (the old ownerless folder was to go, and one folder of the run's own was to stay)", left)
			}
			dead = name
		}
	}
	if dead == "" || len(left) != 3 {
		t.Fatalf("the run the timeout ended left no folder this test can see, so its check for leftovers proves nothing: %v", left)
	}
	if owner, err := os.ReadFile(filepath.Join(tmp, dead, "owner")); err != nil || strings.TrimSpace(string(owner)) == "" {
		t.Fatalf("the dead run's folder does not name its owner: %q %v", owner, err)
	}

	// the next run removes what the dead one left and leaves nothing of its own; the two that are not its to
	// remove stand
	if code, out, left := run(""); code != 0 || strings.Join(left, " ") != live+" "+young {
		t.Fatalf("the next run after a dead one: exit %d, left %v (want only %s and %s)\n%s", code, left, live, young, out)
	}
}
